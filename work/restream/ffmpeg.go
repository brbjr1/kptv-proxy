package restream

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"kptv-proxy/work/config"
	"kptv-proxy/work/constants"
	"kptv-proxy/work/logger"
	"kptv-proxy/work/metrics"
	"kptv-proxy/work/types"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

/**
 * streamWithFFmpeg uses ffmpeg to proxy the stream instead of Go-based restreaming
 *
 * This method handles the entire lifecycle of an FFmpeg-based stream proxy:
 * - Configures FFmpeg with appropriate headers and options from source config
 * - Manages process lifecycle with context cancellation and cleanup
 * - Reads stream data from FFmpeg stdout and distributes to connected clients
 * - Tracks metrics and activity timestamps
 * - Handles errors with exponential backoff and retry logic
 *
 * @param streamURL The source stream URL to proxy
 * @return (success bool, totalBytes int64) - success indicates if stream was healthy, totalBytes is data transferred
 */
func (r *Restream) streamWithFFmpeg(streamURL string) (bool, int64) {
	// Find the source config for this stream URL to get custom headers/user-agent
	var source *config.SourceConfig
	r.Channel.Mu.RLock()
	for _, stream := range r.Channel.Streams {
		if stream.URL == streamURL || strings.Contains(streamURL, stream.Source.URL) {
			source = stream.Source
			break
		}
	}
	r.Channel.Mu.RUnlock()

	logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Starting FFmpeg for channel %s with URL: %s", r.Channel.Name, streamURL)

	// Build FFmpeg command arguments
	// Start with base args to suppress banner and set error-only logging
	// Progress goes to fd 3 (see followClock)
	args := []string{"-hide_banner", "-loglevel", "error", "-progress", "pipe:3", "-stats_period", "0.5"}
	if streamURL == constants.Internal.FallbackVideoPath {
		args = append(args, "-re") // a local file: play it at normal speed
	} else {
		args = append(args, r.Config.FFmpegPreInput...)
	}

	// Add custom User-Agent if configured for this source
	if source != nil && source.UserAgent != "" {
		logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Using custom User-Agent for channel %s: %s", r.Channel.Name, source.UserAgent)
		args = append(args, "-user_agent", source.UserAgent)
	}

	// Add Referer header if configured for this source
	if source != nil && source.ReqReferrer != "" {
		logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Using custom Referer for channel %s: %s", r.Channel.Name, source.ReqReferrer)
		args = append(args, "-headers", fmt.Sprintf("Referer: %s\r\n", source.ReqReferrer))
	}

	// Add input URL and output format args
	args = append(args, "-i", streamURL)

	// Per-source transcoding profile has highest priority.
	if source != nil && source.TranscodeEnabled {
		args = append(args, buildSourceTranscodeArgs(source)...)
		logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Applying source transcode profile for source %s on channel %s", source.Name, r.Channel.Name)
	} else if r.hasJellyfinClients() {
		// For Jellyfin clients, normalize output to stable H264/AAC with regular keyframes.
		// This reduces Jellyfin's repeated fallback attempts on problematic live channels.
		jellyfinArgs := []string{
			"-c:v", "libx264",
			"-preset", "veryfast",
			"-tune", "zerolatency",
			"-profile:v", "main",
			"-level:v", "4.0",
			"-pix_fmt", "yuv420p",
			"-g", "120",
			"-keyint_min", "120",
			"-sc_threshold", "0",
			"-c:a", "aac",
			"-ac", "2",
			"-ar", "48000",
			"-b:a", "128k",
			"-f", "mpegts",
			"-mpegts_flags", "+resend_headers",
			"-max_interleave_delta", "0",
		}
		logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Applying Jellyfin-normalized FFmpeg output args for channel %s", r.Channel.Name)
		args = append(args, jellyfinArgs...)
	} else {
		args = append(args, r.Config.FFmpegPreOutput...)
	}

	// Clients stay connected while a dropped source is reconnected or switched, but every FFmpeg
	// starts its timestamps at zero. A recording that saves such a jump back shows the wrong
	// length and can't be seeked, so continue where the last FFmpeg stopped.
	clockStart := r.OutputClockUs.Load()
	if clockStart > 0 {
		clockStart += clockGapUs
		args = append(args, "-output_ts_offset", fmt.Sprintf("%dus", clockStart))
	}

	args = append(args, "pipe:1")

	logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Command args for channel %s: %v", r.Channel.Name, args)

	// Create cancellable context for FFmpeg process
	ctx, cancel := context.WithCancel(r.Ctx)
	defer cancel()

	// Setup FFmpeg command with process group for clean termination
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	// Create stdout pipe to read stream data
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		logger.Error("{restream/ffmpeg - streamWithFFmpeg} Failed to create stdout pipe for channel %s: %v", r.Channel.Name, err)
		return false, 0
	}

	// Create stderr pipe to capture FFmpeg errors/warnings
	stderr, err := cmd.StderrPipe()
	if err != nil {
		logger.Error("[FFMPEG] Failed to create stderr pipe for channel %s: %v", r.Channel.Name, err)
		return false, 0
	}

	// FFmpeg reports how far its output has got on this pipe
	progressRead, progressWrite, err := os.Pipe()
	if err != nil {
		logger.Error("{restream/ffmpeg - streamWithFFmpeg} Failed to create progress pipe for channel %s: %v", r.Channel.Name, err)
		return false, 0
	}
	cmd.ExtraFiles = []*os.File{progressWrite}

	// Start the FFmpeg process
	err = cmd.Start()
	progressWrite.Close()
	if err != nil {
		progressRead.Close()
		logger.Error("{restream/ffmpeg - streamWithFFmpeg} Failed to start FFmpeg for channel %s: %v", r.Channel.Name, err)
		return false, 0
	}

	logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Process started for channel %s with PID: %d", r.Channel.Name, cmd.Process.Pid)

	clockDone := make(chan struct{})
	go func() {
		defer close(clockDone)
		defer progressRead.Close()
		followClock(progressRead, clockStart, &r.OutputClockUs)
	}()
	// Runs after the kill below, so the next FFmpeg starts from this one's last timestamp
	defer func() { <-clockDone }()

	// Ensure FFmpeg process is killed on exit (even if goroutine panics)
	// Using negative PID kills the entire process group
	defer func() {
		if cmd.Process != nil {
			logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Killing process group for channel %s (PID: %d)", r.Channel.Name, cmd.Process.Pid)
			// Try graceful termination first
			syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			// Wait up to 3 seconds for graceful exit
			done := make(chan error, 1)
			go func() {
				done <- cmd.Wait()
			}()
			select {
			case <-done:
				// Process exited gracefully
			case <-time.After(constants.Internal.FFmpegGracefulTermTimeout):
				// Timeout - force kill
				syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				cmd.Wait()
			}
		}
	}()

	// Goroutine to capture and log FFmpeg stderr output
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			// Log FFmpeg errors/warnings as debug since we already log major errors separately
			logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Channel %s: %s", r.Channel.Name, scanner.Text())
		}
		if err := scanner.Err(); err != nil {
			logger.Error("{restream/ffmpeg - streamWithFFmpeg} reading stderr for channel %s: %v", r.Channel.Name, err)
		}
	}()

	// Initialize stream processing variables
	var totalBytes int64
	bufPtr := getStreamBuffer()
	buf := *bufPtr
	defer putStreamBuffer(bufPtr)
	lastActivityUpdate := time.Now()
	lastMetricUpdate := time.Now()
	consecutiveErrors := 0
	maxConsecutiveErrors := constants.Internal.FFmpegMaxConsecutiveErrors

	logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Starting stream loop for channel %s", r.Channel.Name)

	// Main stream processing loop
	for {
		// Check if context was cancelled (shutdown or manual switch)
		select {
		case <-r.Ctx.Done():
			logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Context cancelled for channel %s (manual switch: %v, total bytes: %d)",
				r.Channel.Name, r.ManualSwitch.Load(), totalBytes)
			if r.ManualSwitch.Load() {
				return true, totalBytes
			}
			return totalBytes > constants.Internal.StreamMinViableBytes, totalBytes
		default:
		}

		// Count active clients - if none, stop streaming
		clientCount := 0
		r.Clients.Range(func(key string, value *types.RestreamClient) bool {
			clientCount++
			return true
		})

		if clientCount == 0 {
			nowUnix := time.Now().Unix()
			graceUntil := r.NoClientGraceUntilUnix.Load()
			if graceUntil > nowUnix {
				logger.Debug("{restream/ffmpeg - streamWithFFmpeg} No clients for channel %s, holding stream during Jellyfin reconnect grace (%ds remaining)",
					r.Channel.Name, graceUntil-nowUnix)
				time.Sleep(100 * time.Millisecond)
				continue
			}

			logger.Debug("{restream/ffmpeg - streamWithFFmpeg} No clients remaining for channel %s, stopping (total bytes: %d)",
				r.Channel.Name, totalBytes)
			return totalBytes > constants.Internal.StreamMinViableBytes, totalBytes
		}

		// Read data from FFmpeg stdout
		n, err := stdout.Read(buf)
		if n > 0 {
			data := buf[:n]

			// Attempt to write data to ring buffer
			if !r.SafeBufferWrite(data) {
				consecutiveErrors++
				logger.Warn("{restream/ffmpeg - streamWithFFmpeg} Buffer write failed for channel %s (consecutive errors: %d)",
					r.Channel.Name, consecutiveErrors)
				if consecutiveErrors >= maxConsecutiveErrors {
					logger.Error("{restream/ffmpeg - streamWithFFmpeg} Max consecutive buffer errors reached for channel %s, stopping",
						r.Channel.Name)
					return false, totalBytes
				}
				time.Sleep(10 * time.Millisecond)
				continue
			}

			// Reset error counter on successful write
			consecutiveErrors = 0

			// Distribute data to all connected clients
			activeClients := r.DistributeToClients(data)
			if activeClients == 0 {
				nowUnix := time.Now().Unix()
				graceUntil := r.NoClientGraceUntilUnix.Load()
				if graceUntil > nowUnix {
					logger.Debug("{restream/ffmpeg - streamWithFFmpeg} No active clients after distribution for channel %s, holding during Jellyfin reconnect grace (%ds remaining)",
						r.Channel.Name, graceUntil-nowUnix)
					time.Sleep(100 * time.Millisecond)
					continue
				}

				logger.Debug("{restream/ffmpeg - streamWithFFmpeg} No active clients after distribution for channel %s", r.Channel.Name)
				return totalBytes > constants.Internal.StreamMinViableBytes, totalBytes
			}

			totalBytes += int64(n)
			metrics.TotalBytesTransferred.Add(int64(n))

			// Update activity timestamp every 5 seconds
			now := time.Now()
			if now.Sub(lastActivityUpdate) > constants.Internal.FFmpegActivityUpdateInterval {
				r.LastActivity.Store(now.Unix())
				lastActivityUpdate = now
			}

			// Update Prometheus metrics every 10 seconds
			if now.Sub(lastMetricUpdate) > constants.Internal.FFmpegMetricUpdateInterval {
				metrics.BytesTransferred.WithLabelValues(r.Channel.Name, "downstream").Add(float64(n))
				lastMetricUpdate = now
			}

			// Log progress every 20MB transferred
			if totalBytes%(constants.Internal.FFmpegLogProgressInterval) < int64(n) {
				logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Channel %s: Streamed %d MB (clients: %d)",
					r.Channel.Name, totalBytes/(1024*1024), activeClients)
			}
		}

		// Handle read errors
		if err != nil {
			if err == io.EOF {
				// Stream ended normally
				success := totalBytes > constants.Internal.StreamMinViableBytes
				logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Stream ended for channel %s: %d bytes transferred (success: %v)",
					r.Channel.Name, totalBytes, success)
				return success, totalBytes
			}

			// Transient error - retry with backoff
			consecutiveErrors++
			if consecutiveErrors >= maxConsecutiveErrors {
				logger.Error("{restream/ffmpeg - streamWithFFmpeg} Max consecutive read errors for channel %s: %v (count: %d)",
					r.Channel.Name, err, consecutiveErrors)
				return false, totalBytes
			}

			logger.Warn("{restream/ffmpeg - streamWithFFmpeg} Read error for channel %s: %v (consecutive: %d, retrying...)",
				r.Channel.Name, err, consecutiveErrors)
			time.Sleep(100 * time.Millisecond)
			continue
		}

		// Successful read with no errors - reset counter
		consecutiveErrors = 0
	}
}

// clockGapUs keeps the first frames of the next FFmpeg after the last ones of the one before.
const clockGapUs = 200_000

// followClock reads FFmpeg's -progress output until it ends and moves clock on to
// start + out_time_us (which FFmpeg reports without -output_ts_offset). It never goes back.
func followClock(progress io.Reader, start int64, clock *atomic.Int64) {
	scanner := bufio.NewScanner(progress)
	for scanner.Scan() {
		value, found := strings.CutPrefix(scanner.Text(), "out_time_us=")
		if !found {
			continue
		}
		us, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || us <= 0 { // "N/A" before the first packet
			continue
		}
		if now := start + us; now > clock.Load() {
			clock.Store(now)
		}
	}
}

func buildSourceTranscodeArgs(source *config.SourceConfig) []string {
	args := []string{
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-tune", "zerolatency",
		"-profile:v", "high",
		"-level:v", "4.2",
		"-pix_fmt", "yuv420p",
		"-b:v", "6M",
		"-maxrate", "7M",
		"-bufsize", "12M",
		"-g", "120",
		"-keyint_min", "120",
		"-sc_threshold", "0",
	}

	switch strings.TrimSpace(strings.ToLower(source.TranscodeResolution)) {
	case "1080", "1080p":
		args = append(args, "-vf", "scale=1920:1080:force_original_aspect_ratio=decrease")
	case "720", "720p":
		args = append(args, "-vf", "scale=1280:720:force_original_aspect_ratio=decrease")
	}

	args = append(args,
		"-c:a", "aac",
		"-ac", "2",
		"-ar", "48000",
		"-b:a", "128k",
		"-f", "mpegts",
		"-mpegts_flags", "+resend_headers",
		"-max_interleave_delta", "0",
	)
	return args
}
