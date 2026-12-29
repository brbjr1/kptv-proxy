package restream

import (
	"testing"
	"time"
)

// The recorder reconnects while the loading clip plays: the download that was playing the clip must
// end. When it went on beside the new one, both wrote into the same recording (2026-12-28).
func TestReconnectDuringLoadingClipKeepsOneDownload(t *testing.T) {
	on := part{from: 0.45, to: 1, stall: true}
	r, _, requests := provider(t, []part{{from: 0, to: 0.4}, {}, {}, on, on, on})
	first, second := &recorder{}, &recorder{}
	r.AddClient("1", first, first, false, "dvr")
	for deadline := time.Now().Add(20 * time.Second); requests.Load() < 3; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the source was not tried again")
		}
	}
	time.Sleep(1500 * time.Millisecond) // the clip plays now
	before := requests.Load()
	r.RemoveClient("1")
	time.Sleep(50 * time.Millisecond)
	r.AddClient("2", second, second, false, "dvr")
	time.Sleep(4 * time.Second)
	if n := requests.Load() - before; n != 1 {
		t.Errorf("%d downloads started for one viewer", n)
	}
	if !r.Running.Load() {
		t.Error("the channel counts as stopped while it plays")
	}
	checkClock(t, second.packets(t, "v:0"), 0.1)
	r.RemoveClient("2")
}
