package types

import (
	"sync"
	"time"
)

// MPEG-TS time runs at 90 kHz.
const (
	tsSecond    = 90_000
	tsMuxDelay  = 126_000        // FFmpeg's MPEG-TS output starts at 1.4 s
	tsGap       = tsSecond / 5   // between the last frame of one FFmpeg and the first of the next
	tsTolerance = 450            // 5 ms: less than any frame, more than rounding
	tsMaxResent = 120 * tsSecond // providers resend 20-45 s; more than this is another feed
	tsMask      = int64(1)<<33 - 1
	rejoinTime  = 60 * time.Second
)

// StreamClock keeps the timestamps clients see running on when FFmpeg is restarted, and leaves out
// video that the provider sends again after a reconnect. The provider's own timestamps are the same
// on every connection, so what was already sent is recognised exactly.
// ponytail: a feed watched past the 26.5-hour timestamp wrap may repeat once at the next drop.
type StreamClock struct {
	mu       sync.Mutex
	now      int64            // latest timestamp sent; 0 = nothing yet
	offset   int64            // sent timestamp = provider timestamp + offset
	offsetOK bool             // offset still fits: nothing else was sent since
	last     map[uint16]int64 // provider timestamp last sent, per audio and video stream
	key      int64            // provider timestamp of the last full picture sent
	run      *ClockRun
	viewer   string
	left     time.Time
	wait     time.Duration // how long an FFmpeg must have run before it is restarted for a stuck clock
}

// ClockRun is the output of one FFmpeg.
type ClockRun struct {
	clock  *StreamClock
	start  int64 // provider timestamp of FFmpeg's zero
	offset int64
	record bool             // a provider feed with known timestamps
	skip   map[uint16]int64 // streams that still repeat, up to this provider timestamp
	rest   []byte
	raw    bool // not MPEG-TS: pass on as it is
}

// Join is called for the first viewer. The clock starts again, but a viewer who left moments ago
// (a recorder that reconnects) gets the feed from the last full picture it was sent.
func (c *StreamClock) Join(viewer string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if viewer == "" || viewer != c.viewer || time.Since(c.left) > rejoinTime || c.key == 0 {
		c.last = nil
	}
	for pid, at := range c.last {
		c.last[pid] = min(at, c.key-2*tsTolerance)
	}
	c.now, c.key, c.offsetOK, c.run = 0, 0, false, nil
}

// Leave is called when the last viewer is gone.
func (c *StreamClock) Leave(viewer string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.viewer, c.left = viewer, time.Now()
}

// Forget is called when the provider's clock started again: what was sent can't be recognised any more.
func (c *StreamClock) Forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last, c.key, c.offsetOK = nil, 0, false
}

// MayRestart says if an FFmpeg with a stuck clock that ran this long may be started again. The wait
// doubles each time, so a feed that is always like this doesn't make the provider see constant reconnects.
func (c *StreamClock) MayRestart(ran time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ran > 5*time.Minute {
		c.wait = 0
	}
	if ran < c.wait {
		return false
	}
	c.wait = max(10*time.Second, 2*c.wait)
	return true
}

// Start begins the output of a new FFmpeg. start is the provider timestamp of its zero in seconds,
// negative if unknown or not a provider. canSkip is false for transcoded video, which can't be cut.
func (c *StreamClock) Start(start float64, canSkip bool) *ClockRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &ClockRun{clock: c, record: start >= 0}
	if r.record {
		r.start = int64(start*tsSecond + 0.5)
	}
	first := r.start + tsMuxDelay
	next := c.now + tsGap
	if c.now == 0 {
		next = tsMuxDelay
	}

	sent := int64(-1)
	for _, at := range c.last {
		if sent < 0 || at < sent {
			sent = at
		}
	}
	if r.record && canSkip && sent >= first && sent-first <= tsMaxResent {
		r.skip = make(map[uint16]int64, len(c.last))
		for pid, at := range c.last {
			r.skip[pid] = at
		}
		r.offset = next - sent
		if c.offsetOK {
			r.offset = c.offset
		}
	} else {
		r.offset = next - first
		if r.record {
			c.last = nil
		}
	}
	c.offset, c.offsetOK, c.run = r.offset, r.record, r
	return r
}

// Process returns what to send of FFmpeg's output.
func (r *ClockRun) Process(data []byte) []byte {
	if r.raw {
		return data
	}
	r.clock.mu.Lock()
	defer r.clock.mu.Unlock()
	in := append(r.rest, data...)
	out := make([]byte, 0, len(in))
	for len(in) >= 188 {
		if in[0] != 0x47 {
			r.raw = true
			r.rest = nil
			return append(out, in...)
		}
		if r.packet(in[:188]) {
			out = append(out, in[:188]...)
		}
		in = in[188:]
	}
	r.rest = append([]byte(nil), in...)
	return out
}

// packet moves the timestamps in one packet; false means it was sent before.
func (r *ClockRun) packet(p []byte) bool {
	pid := uint16(p[1]&0x1f)<<8 | uint16(p[2])
	payload := 4
	random := false
	if p[3]&0x20 != 0 {
		payload = 5 + int(p[4])
		if p[4] > 0 {
			random = p[5]&0x40 != 0
		}
		if p[4] >= 7 && p[5]&0x10 != 0 { // PCR: 33 bits, 6 reserved, 9 extension
			pcr := int64(p[6])<<25 | int64(p[7])<<17 | int64(p[8])<<9 | int64(p[9])<<1 | int64(p[10])>>7
			pcr = (pcr + r.start + r.offset) & tsMask
			p[6], p[7], p[8], p[9] = byte(pcr>>25), byte(pcr>>17), byte(pcr>>9), byte(pcr>>1)
			p[10] = p[10]&0x7f | byte(pcr&1)<<7
		}
	}
	_, skipping := r.skip[pid]
	if p[1]&0x40 == 0 || p[3]&0x10 == 0 || payload+14 > len(p) {
		return !skipping
	}
	b := p[payload:]
	if b[0] != 0 || b[1] != 0 || b[2] != 1 || b[6]&0xc0 != 0x80 || b[7]&0x80 == 0 {
		return !skipping
	}

	pts := readTime(b[9:])
	dts := pts
	if b[7]&0x40 != 0 && len(b) >= 19 {
		dts = readTime(b[14:])
		writeTime(b[14:], dts+r.start+r.offset)
	}
	writeTime(b[9:], pts+r.start+r.offset)
	dts += r.start

	if skipping {
		if dts <= r.skip[pid]+tsTolerance {
			return false
		}
		delete(r.skip, pid)
	}
	c := r.clock
	if c.run != r { // a newer FFmpeg took over
		return true
	}
	c.now = max(c.now, pts+r.start+r.offset)
	video := b[3]&0xf0 == 0xe0
	if r.record && (video || b[3]&0xe0 == 0xc0 || b[3] == 0xbd) {
		if c.last == nil {
			c.last = make(map[uint16]int64)
		}
		c.last[pid] = dts
		if video && random {
			c.key = dts
		}
	}
	return true
}

func readTime(b []byte) int64 {
	return int64(b[0]>>1&7)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
}

func writeTime(b []byte, t int64) {
	t &= tsMask
	b[0] = b[0]&0xf1 | byte(t>>30)<<1
	b[1] = byte(t >> 22)
	b[2] = byte(t>>15)<<1 | 1
	b[3] = byte(t >> 7)
	b[4] = byte(t)<<1 | 1
}
