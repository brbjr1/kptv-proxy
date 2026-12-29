package proxy

import (
	"net/http"
	"testing"
	"time"
)

type slowWriter struct {
	started, finish chan struct{}
	writes          int
}

func (w *slowWriter) Header() http.Header { return http.Header{} }
func (w *slowWriter) WriteHeader(int)     {}
func (w *slowWriter) Flush()              {}
func (w *slowWriter) Write(p []byte) (int, error) {
	w.writes++
	close(w.started)
	<-w.finish
	return len(p), nil
}

// The server takes the response back when the handler returns. A write that still runs or comes later
// broke it and stopped the whole program (2026-12-28).
func TestClientWriterEndsBeforeTheHandler(t *testing.T) {
	slow := &slowWriter{started: make(chan struct{}), finish: make(chan struct{})}
	w := &clientWriter{ResponseWriter: slow, flusher: slow}
	go w.Write([]byte("video"))
	<-slow.started

	closed := make(chan struct{})
	go func() { w.close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("closed while a write was running")
	case <-time.After(100 * time.Millisecond):
	}
	close(slow.finish)
	<-closed

	if _, err := w.Write([]byte("more")); err == nil || slow.writes != 1 {
		t.Errorf("wrote after close: %d writes, %v", slow.writes, err)
	}
}
