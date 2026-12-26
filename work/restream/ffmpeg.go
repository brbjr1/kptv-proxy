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
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// clockJumps recognises an FFmpeg that corrects the source's clock without end. That can happen when
// the provider starts its clock again: the picture then plays with a hole every sixth of a second.
// A normal jump is one or two corrections.
type clockJumps [12]time.Time

func (j *clockJumps) stuck(now time.Time) bool {
	copy(j[:], j[1:])
	j[len(j)-1] = now
	return !j[0].IsZero() && now.Sub(j[0]) < 3*time.Second
}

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
	// Start with base args to suppress banner
	// (level+info also reports the source's first timestamp, see below)
	args := []string{"-hide_banner", "-nostats", "-loglevel", "level+info"}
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

	// Copied streams can leave out what the provider sends again after a reconnect
	canSkip := false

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
		if slices.Contains(args, "copy") && slices.Contains(args, "mpegts") {
			canSkip = true
			args = append(args, "-pes_payload_size", "0") // one audio frame per timestamp
		}
	}

	// Keep output time = source time - start, so the clock below can tell what was already sent
	args = append(args, "-avoid_negative_ts", "disabled")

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

	// Start the FFmpeg process
	if err := cmd.Start(); err != nil {
		logger.Error("{restream/ffmpeg - streamWithFFmpeg} Failed to start FFmpeg for channel %s: %v", r.Channel.Name, err)
		return false, 0
	}

	logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Process started for channel %s with PID: %d", r.Channel.Name, cmd.Process.Pid)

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
	sourceStart := make(chan float64, 1)
	started := time.Now()
	var stuck atomic.Bool
	defer func() {
		if stuck.Load() {
			r.Clock.Forget()
		}
	}()
	go func() {
		var jumps clockJumps
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			// Log FFmpeg errors/warnings as debug since we already log major errors separately
			line := scanner.Text()
			if strings.Contains(line, "[info]") {
				if _, rest, found := strings.Cut(line, ", start: "); found {
					value, _, _ := strings.Cut(rest, ",")
					if start, err := strconv.ParseFloat(value, 64); err == nil {
						select {
						case sourceStart <- start:
						default:
						}
					}
				}
				continue // the rest is noise, and has the source URL
			}
			logger.Debug("{restream/ffmpeg - streamWithFFmpeg} Channel %s: %s", r.Channel.Name, line)

			if strings.Contains(line, "timestamp discontinuity") && !stuck.Load() && jumps.stuck(time.Now()) && r.Clock.MayRestart(time.Since(started)) {
				logger.Warn("{restream/ffmpeg - streamWithFFmpeg} FFmpeg is stuck after the source's clock jumped on channel %s, starting it again", r.Channel.Name)
				stuck.Store(true)
				cancel()
			}
		}
		if err := scanner.Err(); err != nil {
			logger.Error("{restream/ffmpeg - streamWithFFmpeg} reading stderr for channel %s: %v", r.Channel.Name, err)
		}
	}()

	// Initialize stream processing variables
	var clock *types.ClockRun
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
		data := buf[:n]
		if n > 0 {
			if clock == nil {
				start := -1.0
				if streamURL != constants.Internal.FallbackVideoPath {
					select {
					case start = <-sourceStart:
					case <-time.After(2 * time.Second):
					}
				}
				clock = r.Clock.Start(start, canSkip)
			}
			data = clock.Process(data)
		}
		if len(data) > 0 {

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
