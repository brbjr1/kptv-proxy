package restream

import (
	"bytes"
	"kptv-proxy/work/config"
	"kptv-proxy/work/constants"
	"kptv-proxy/work/types"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFollowClock(t *testing.T) {
	var clock atomic.Int64
	followClock(strings.NewReader("out_time_us=N/A\nout_time_us=4000000\nout_time=00:00:04\nout_time_us=3000000\nprogress=end\n"), 1_000_000, &clock)
	if got := clock.Load(); got != 5_000_000 {
		t.Fatalf("clock = %d, want 5000000", got)
	}
}

// recorder is a client that saves what it gets, as a DVR does.
type recorder struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (c *recorder) Header() http.Header { return http.Header{} }
func (c *recorder) WriteHeader(int)     {}
func (c *recorder) Flush()              {}
func (c *recorder) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Write(p)
}

// The source drops twice and then refuses connections while a client records. The client must get
// the loading clip only until the source is back, and its timestamps must never jump back.
func TestClockContinuesAfterSourceDrops(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.ts")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=r=30:s=640x360", "-f", "lavfi", "-i", "sine",
		"-t", "8", "-c:v", "libx264", "-g", "30", "-b:v", "3M", "-c:a", "aac", clip).CombinedOutput(); err != nil {
		t.Fatalf("clip: %v %s", err, out)
	}
	feed, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal(err)
	}

	loading := filepath.Join(dir, "loading.ts")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-i", clip, "-t", "3", "-c", "copy", loading).CombinedOutput(); err != nil {
		t.Fatalf("loading clip: %v %s", err, out)
	}
	defer func(path string) { constants.Internal.FallbackVideoPath = path }(constants.Internal.FallbackVideoPath)
	constants.Internal.FallbackVideoPath = loading

	var requests atomic.Int32
	hold := make(chan struct{})
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := requests.Add(1)
		if n == 3 || n == 4 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write(feed)
		w.(http.Flusher).Flush()
		if n < 3 {
			panic(http.ErrAbortHandler) // the connection breaks, as the provider's does
		}
		<-hold
	}))
	defer source.Close()
	defer close(hold)

	cfg := &config.Config{FFmpegMode: true, BufferSizePerStream: 8,
		FFmpegPreOutput: []string{"-c", "copy", "-f", "mpegts", "-mpegts_flags", "+resend_headers", "-max_interleave_delta", "0"}}
	channel := &types.Channel{Name: "test", Streams: []*types.Stream{{URL: source.URL + "/live.ts",
		Source: &config.SourceConfig{Name: "test", URL: source.URL, MaxConnections: 3}}}}
	r := NewRestreamer(channel, 8<<20, nil, cfg, nil)
	client := &recorder{}
	r.AddClient("dvr", client, client, false)

	deadline := time.Now().Add(40 * time.Second)
	for r.OutputClockUs.Load() < 27_000_000 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)
	r.RemoveClient("dvr")

	saved := filepath.Join(dir, "saved.ts")
	client.mu.Lock()
	os.WriteFile(saved, client.data.Bytes(), 0o600)
	client.mu.Unlock()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=dts_time", "-of", "csv=p=0", saved).Output()
	if err != nil {
		t.Fatal(err)
	}
	last, frames := -1.0, 0
	for _, line := range strings.Fields(string(out)) {
		at, err := strconv.ParseFloat(strings.Trim(line, ","), 64)
		if err != nil {
			continue
		}
		if last >= 0 && (at < last || at > last+1) {
			t.Errorf("clock jumps from %.2f to %.2f s", last, at)
		}
		last = at
		frames++
	}
	if requests.Load() != 5 || frames < 780 || last < 25 {
		t.Fatalf("%d connections, %d frames, last at %.1f s: want 5, 780+ and 25+", requests.Load(), frames, last)
	}
	t.Logf("%d connections, %d frames, last at %.1f s", requests.Load(), frames, last)

	// A new viewer starts at zero again
	r.AddClient("tv", &recorder{}, &recorder{}, false)
	defer r.RemoveClient("tv")
	if got := r.OutputClockUs.Load(); got > 15_000_000 {
		t.Errorf("clock for a new viewer starts at %d", got)
	}
}
