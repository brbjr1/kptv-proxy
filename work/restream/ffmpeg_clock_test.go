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

type packet struct {
	at   float64
	key  bool
	hash string
}

func (c *recorder) packets(t *testing.T, stream string) []packet {
	t.Helper()
	file := filepath.Join(t.TempDir(), "saved.ts")
	c.mu.Lock()
	os.WriteFile(file, c.data.Bytes(), 0o600)
	c.mu.Unlock()
	return readPackets(t, file, stream)
}

func readPackets(t *testing.T, file, stream string) []packet {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", stream, "-show_data_hash", "MD5",
		"-show_entries", "packet=dts_time,flags,data_hash", "-of", "csv=p=0", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	var packets []packet
	for _, line := range strings.Fields(string(out)) {
		f := strings.Split(line, ",")
		if at, err := strconv.ParseFloat(f[0], 64); err == nil && len(f) >= 3 {
			packets = append(packets, packet{at, strings.HasPrefix(f[1], "K"), f[2]})
		}
	}
	return packets
}

func ffmpeg(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("ffmpeg", append([]string{"-loglevel", "error"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
}

// provider serves parts of one broadcast, a part per connection, with the broadcast's timestamps.
// Each part starts before the last one ended. An empty part refuses the connection.
type part struct {
	from, to float64
	stall    bool // then the connection stays open without data; otherwise it breaks
	stuck    bool // then a short piece comes again and again, which FFmpeg corrects each time
}

func provider(t *testing.T, parts []part) (r *Restream, feed string, requests *atomic.Int32) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	dir := t.TempDir()
	feed = filepath.Join(dir, "feed.ts")
	ffmpeg(t, "-f", "lavfi", "-i", "testsrc2=r=30:s=640x360", "-f", "lavfi", "-i", "sine", "-t", "24",
		"-c:v", "libx264", "-g", "30", "-b:v", "3M", "-c:a", "aac", "-output_ts_offset", "12700", feed)
	loading := filepath.Join(dir, "loading.ts")
	ffmpeg(t, "-f", "lavfi", "-i", "color=red:r=30:s=640x360", "-t", "3", "-c:v", "libx264", loading)
	old := constants.Internal.FallbackVideoPath
	constants.Internal.FallbackVideoPath = loading

	data, err := os.ReadFile(feed)
	if err != nil {
		t.Fatal(err)
	}
	at := func(share float64) int { return int(share*float64(len(data)/188)) * 188 }
	requests = new(atomic.Int32)
	hold := make(chan struct{})
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := int(requests.Add(1))
		if n > len(parts) || parts[n-1].to == 0 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write(data[at(parts[n-1].from):at(parts[n-1].to)])
		for i := 0; parts[n-1].stuck && i < 40; i++ {
			w.Write(data[at(parts[n-1].to-0.03):at(parts[n-1].to)])
		}
		w.(http.Flusher).Flush()
		if !parts[n-1].stall {
			panic(http.ErrAbortHandler) // the connection breaks, as the provider's does
		}
		<-hold
	}))
	t.Cleanup(func() {
		close(hold)
		source.Close()
		constants.Internal.FallbackVideoPath = old
	})

	cfg := &config.Config{FFmpegMode: true, BufferSizePerStream: 8,
		FFmpegPreOutput: []string{"-c", "copy", "-f", "mpegts", "-mpegts_flags", "+resend_headers", "-max_interleave_delta", "0"}}
	channel := &types.Channel{Name: "test", Streams: []*types.Stream{{URL: source.URL + "/live.ts",
		Source: &config.SourceConfig{Name: "test", URL: source.URL, MaxConnections: 3}}}}
	return NewRestreamer(channel, 8<<20, nil, cfg, nil), feed, requests
}

func waitQuiet(c *recorder) {
	for size, quiet := -1, 0; quiet < 25; time.Sleep(100 * time.Millisecond) {
		c.mu.Lock()
		now := c.data.Len()
		c.mu.Unlock()
		if now == size && now > 0 {
			quiet++
		} else {
			size, quiet = now, 0
		}
	}
}

func checkClock(t *testing.T, packets []packet, maxGap float64) {
	t.Helper()
	for i := 1; i < len(packets); i++ {
		if d := packets[i].at - packets[i-1].at; d <= 0 || d > maxGap {
			t.Errorf("clock jumps from %.3f to %.3f s", packets[i-1].at, packets[i].at)
		}
	}
}

// The source drops, refuses connections, and sends old video again every time it is back. The
// recording must have every frame once, the loading clip only while the source was away, and a clock
// that never jumps.
func TestDropsAreSeamless(t *testing.T) {
	r, feed, requests := provider(t, []part{{from: 0, to: 0.4, stall: false}, {from: 0.25, to: 0.6, stall: false}, {}, {}, {from: 0.45, to: 1, stall: true}})
	client := &recorder{}
	r.AddClient("dvr", client, client, false, "dvr")
	for requests.Load() < 5 {
		time.Sleep(100 * time.Millisecond)
	}
	waitQuiet(client)
	r.RemoveClient("dvr")

	for _, stream := range []string{"v:0", "a:0"} {
		got, want := client.packets(t, stream), readPackets(t, feed, stream)
		maxGap, maxMissing := 1.0, 4 // frames are cut in two where the connection breaks
		if stream == "a:0" {
			maxGap, maxMissing = 4.5, 8 // the loading clip has no sound
		}
		checkClock(t, got, maxGap)
		count := map[string]int{}
		for _, p := range got {
			count[p.hash]++
		}
		missing, repeated := 0, 0
		for _, p := range want {
			if count[p.hash] == 0 {
				missing++
			}
		}
		if stream == "v:0" {
			for _, p := range want {
				if count[p.hash] > 1 {
					repeated++
				}
			}
			if extra := len(got) - len(want); extra < 85 || extra > 95 {
				t.Errorf("%d frames more than the feed: want the loading clip once (90)", extra)
			}
		} else if len(got) > len(want) {
			repeated = len(got) - len(want)
		}
		t.Logf("%s: %d packets, feed has %d, missing %d, repeated %d", stream, len(got), len(want), missing, repeated)
		if missing > maxMissing || repeated > 0 {
			t.Errorf("%s: missing %d, repeated %d", stream, missing, repeated)
		}
	}
}

// The feed stalls, the recorder reconnects, and the provider sends old video again: the recorder
// continues at the last full picture it got. Somebody else gets everything.
func TestReconnectingRecorderContinues(t *testing.T) {
	for _, viewer := range []string{"dvr", "tv"} {
		r, _, _ := provider(t, []part{{from: 0, to: 0.5, stall: true}, {from: 0.2, to: 1, stall: true}})
		first, second := &recorder{}, &recorder{}
		r.AddClient("1", first, first, false, "dvr")
		waitQuiet(first)
		r.RemoveClient("1")
		time.Sleep(300 * time.Millisecond)
		r.AddClient("2", second, second, false, viewer)
		waitQuiet(second)
		r.RemoveClient("2")

		a, b := first.packets(t, "v:0"), second.packets(t, "v:0")
		checkClock(t, b, 0.1)
		seen := map[string]bool{}
		for _, p := range a {
			seen[p.hash] = true
		}
		again := 0
		for _, p := range b {
			if seen[p.hash] {
				again++
			}
		}
		t.Logf("%s: first %d frames, then %d, %d of them again, starts with a full picture: %v at %.2f s", viewer, len(a), len(b), again, b[0].key, b[0].at)
		if viewer == "dvr" && (again > 31 || !b[0].key || b[0].at > 3) {
			t.Errorf("the recorder got %d frames again", again)
		}
		if viewer == "tv" && again < 60 {
			t.Errorf("a new viewer lost the start: only %d frames", again)
		}
	}
}

// FFmpeg keeps correcting the clock: it is started again on the same connection to the client, the
// clock runs on, and nothing of the new start is left out.
func TestStuckClockRestarts(t *testing.T) {
	r, _, requests := provider(t, []part{{from: 0, to: 0.4, stall: true, stuck: true}, {from: 0.5, to: 1, stall: true}})
	client := &recorder{}
	r.AddClient("dvr", client, client, false, "dvr")
	for wait := 0; requests.Load() < 2; wait++ {
		if wait > 100 {
			t.Fatal("FFmpeg was not started again")
		}
		time.Sleep(100 * time.Millisecond)
	}
	waitQuiet(client)
	r.RemoveClient("dvr")
	if n := requests.Load(); n != 2 {
		t.Errorf("%d connections, want 2", n)
	}
	got := client.packets(t, "v:0")
	clean := 0 // frames in a row at normal speed, at the end
	for i := len(got) - 1; i > 0; i-- {
		if d := got[i].at - got[i-1].at; d < 0.01 || d > 0.1 {
			break
		}
		clean++
	}
	t.Logf("%d frames, the last %d without a hole", len(got), clean)
	if clean < 300 { // half the feed is about 360 frames; up to a group is cut at each end
		t.Errorf("only %d clean frames after the restart", clean)
	}
}

func TestClockJumps(t *testing.T) {
	now := time.Now()
	var normal, broken clockJumps
	for i := range 40 {
		if normal.stuck(now.Add(time.Duration(i) * time.Second)) {
			t.Fatal("a jump each second is not a stuck FFmpeg")
		}
	}
	for i := range 12 {
		if got := broken.stuck(now.Add(time.Duration(i) * 170 * time.Millisecond)); got != (i == 11) {
			t.Fatalf("jump %d: stuck %v", i+1, got)
		}
	}
	var c types.StreamClock
	for _, x := range []struct {
		ran time.Duration
		may bool
	}{{time.Second, true}, {5 * time.Second, false}, {11 * time.Second, true}, {15 * time.Second, false}, {21 * time.Second, true}, {6 * time.Minute, true}, {11 * time.Second, true}} {
		if got := c.MayRestart(x.ran); got != x.may {
			t.Errorf("after %v: %v", x.ran, got)
		}
	}
}
