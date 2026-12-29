package proxy

import (
	"net/http"
	"sync"
	"time"
)

// clientWriter is a client's response as the streaming loop writes to it. The server takes the
// response back when the handler returns; a write after that, or beside another one, breaks it and
// can stop the whole program.
type clientWriter struct {
	http.ResponseWriter
	flusher http.Flusher
	mu      sync.Mutex
	closed  bool
}

func (w *clientWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, http.ErrHandlerTimeout
	}
	return w.ResponseWriter.Write(p)
}

func (w *clientWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.flusher.Flush()
	}
}

// close waits for a running write, at most two seconds if the client takes nothing, and refuses the rest.
func (w *clientWriter) close() {
	conn := http.NewResponseController(w.ResponseWriter)
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	conn.SetWriteDeadline(time.Time{})
}
