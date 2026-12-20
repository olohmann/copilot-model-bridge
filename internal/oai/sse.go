package oai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// SSEWriter writes Server-Sent Events to an http.ResponseWriter.
type SSEWriter struct {
	w         http.ResponseWriter
	flusher   http.Flusher
	mu        sync.Mutex
	done      bool
	lastWrite time.Time
	stop      chan struct{}
}

// NewSSEWriter creates a new SSE writer and sets appropriate headers.
// Returns an error if the ResponseWriter does not support flushing.
func NewSSEWriter(w http.ResponseWriter) (*SSEWriter, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, fmt.Errorf("streaming not supported")
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	return &SSEWriter{w: w, flusher: flusher, lastWrite: time.Now(), stop: make(chan struct{})}, nil
}

// StartKeepAlive writes an SSE comment line whenever the stream has been
// silent for interval, until the stream completes or is closed. Comment lines
// are ignored by SSE parsers; they keep proxies and idle-connection timers
// from dropping a stream while the model is still thinking. A non-positive
// interval disables keepalives.
func (s *SSEWriter) StartKeepAlive(interval time.Duration) {
	if interval <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(max(interval/2, time.Millisecond))
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				if !s.keepAlive(interval) {
					return
				}
			}
		}
	}()
}

// keepAlive writes a comment if the stream has been idle for interval. It
// reports whether the stream is still writable.
func (s *SSEWriter) keepAlive(interval time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return false
	}
	if time.Since(s.lastWrite) < interval {
		return true
	}
	if _, err := fmt.Fprint(s.w, ": keepalive\n\n"); err != nil {
		return false
	}
	s.flusher.Flush()
	s.lastWrite = time.Now()
	return true
}

// finishLocked marks the stream done and stops keepalives. Caller holds s.mu.
func (s *SSEWriter) finishLocked() {
	if !s.done {
		s.done = true
		close(s.stop)
	}
}

// WriteEvent writes a single SSE data event with JSON payload.
func (s *SSEWriter) WriteEvent(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return fmt.Errorf("SSE stream already completed")
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal SSE event: %w", err)
	}

	_, err = fmt.Fprintf(s.w, "data: %s\n\n", data)
	if err != nil {
		return fmt.Errorf("write SSE event: %w", err)
	}

	s.flusher.Flush()
	s.lastWrite = time.Now()
	return nil
}

// WriteDone writes the final [DONE] marker.
func (s *SSEWriter) WriteDone() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return nil
	}
	s.finishLocked()
	_, err := fmt.Fprint(s.w, "data: [DONE]\n\n")
	if err != nil {
		return fmt.Errorf("write SSE done: %w", err)
	}

	s.flusher.Flush()
	return nil
}

// Close marks the stream finished without writing anything. Handlers defer it
// so SDK callbacks that fire after the handler returns (unsubscribing does not
// wait for in-flight callbacks) cannot touch a recycled ResponseWriter.
func (s *SSEWriter) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finishLocked()
}

// WriteError writes an error as a JSON response (non-SSE).
func WriteError(w http.ResponseWriter, status int, message, errType string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ErrorResponse{
		Error: ErrorDetail{
			Message: message,
			Type:    errType,
		},
	})
}

// WriteJSON writes a JSON response.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
