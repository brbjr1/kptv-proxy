package proxy

import (
	"kptv-proxy/work/config"
	"kptv-proxy/work/constants"
	"kptv-proxy/work/restream"
	"kptv-proxy/work/types"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.uber.org/ratelimit"
)

// Two sources on one account that allows three feeds. The provider, which counts a closed feed for
// another second, must never see a fourth.
func TestFeedLimit(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	restream.FeedWait, restream.FeedRest = 4*time.Second, 1500*time.Millisecond

	file := filepath.Join(t.TempDir(), "feed.ts")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=r=30:s=320x180", "-t", "20",
		"-c:v", "libx264", "-g", "30", "-b:v", "1M", file).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	data, _ := os.ReadFile(file)
	var mu sync.Mutex
	open, most, total := 0, 0, 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		open++
		total++
		most = max(most, open)
		mu.Unlock()
		defer time.AfterFunc(time.Second, func() { mu.Lock(); open--; mu.Unlock() })
		for i := 0; r.Context().Err() == nil; i++ { // in real time, for as long as somebody reads
			at := i % 100 * len(data) / 100
			if _, err := w.Write(data[at : at+len(data)/100]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	defer provider.Close()

	sources := []*config.SourceConfig{
		{Name: "A", URL: provider.URL, Username: "u", Password: "p", MaxConnections: 3},
		{Name: "B", URL: provider.URL + "/", Username: "u", Password: "p", MaxConnections: 3},
	}
	cfg := &config.Config{FFmpegMode: true, BufferSizePerStream: 1, MaxConnectionsToApp: 100, Sources: nil,
		FFmpegPreOutput: []string{"-c", "copy", "-f", "mpegts"}}
	constants.Internal.DatabasePath = filepath.Join(t.TempDir(), "test.db")
	globalClientSemaphore = make(chan struct{}, 100)
	sp := &StreamProxy{Config: cfg, SourceRateLimiters: map[string]ratelimit.Limiter{}}
	channels := map[string]*types.Channel{}
	for i, name := range []string{"/1", "/2", "/3", "/4"} {
		channels[name] = &types.Channel{Name: name, Streams: []*types.Stream{{URL: provider.URL + name + ".ts", Source: sources[i%2]}}}
	}
	kptv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sp.HandleRestreamingClient(w, r, channels[r.URL.Path])
	}))
	defer kptv.Close()

	// watch opens a channel and says how long it took to get video
	watch := func(name string, want int) (stop func(), took time.Duration) {
		t.Helper()
		start := time.Now()
		resp, err := (&http.Client{Transport: &http.Transport{}, Timeout: 60 * time.Second}).Get(kptv.URL + name)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s: status %d, want %d", name, resp.StatusCode, want)
		}
		if want == http.StatusOK {
			if n, err := resp.Body.Read(make([]byte, 188)); n == 0 {
				t.Fatalf("%s: no video: %v", name, err)
			}
		}
		go func() { // keep reading
			for buf := make([]byte, 65536); ; {
				if _, err := resp.Body.Read(buf); err != nil {
					return
				}
			}
		}()
		return func() { resp.Body.Close() }, time.Since(start)
	}

	stop1, took := watch("/1", 200)
	t.Logf("first channel after %v", took)
	stop2, _ := watch("/2", 200)
	stop3, _ := watch("/3", 200)
	_, took = watch("/4", 503)
	t.Logf("the fourth is refused after %v", took)
	stopShared, _ := watch("/1", 200) // somebody else on the same channel shares its feed
	stop1()
	time.Sleep(300 * time.Millisecond)
	watch("/4", 503) // still watched by the other one

	stopShared()
	stop4, took := watch("/4", 200) // change of channel: waits for the old feed
	t.Logf("another channel after %v", took)
	stop4()
	stop4, took = watch("/4", 200) // closed and opened again at once
	t.Logf("the same channel again after %v", took)

	mu.Lock()
	if most != 3 {
		t.Errorf("the provider saw %d feeds at once, want 3", most)
	}
	if total != 5 {
		t.Errorf("%d connections, want 5", total)
	}
	mu.Unlock()
	stop2()
	stop3()
	stop4()
}
