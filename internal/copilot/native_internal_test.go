package copilot

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// Anthropic-style IDs match the cached catalog; they must not force the
// catalog refetch that unknown models trigger.
func TestResolveModelID_UsesCachedCatalog(t *testing.T) {
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/models" {
			fetches.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{
				"id": "claude-x-5.5", "name": "Claude X", "model_picker_enabled": true,
				"supported_endpoints": []string{"/v1/messages"}, "capabilities": map[string]any{"type": "chat"},
			}}})
			return
		}
		_, _ = io.WriteString(w, `{"login":"u"}`)
	}))
	t.Cleanup(srv.Close)
	c := NewClient(Options{GitHubToken: "t", APIURL: srv.URL, GitHubAPIURL: srv.URL, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ctx := context.Background()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, listed, err := c.ResolveModelID(ctx, "claude-x-5.5"); !listed || err != nil {
		t.Fatalf("exact id: %v %v", listed, err)
	}
	before := fetches.Load()
	// The retry window has passed, as it has a minute after the last fetch.
	c.catalogMu.Lock()
	c.catalogTried = time.Time{}
	c.catalogMu.Unlock()
	if m, listed, err := c.ResolveModelID(ctx, "claude-x-5-5"); !listed || err != nil || m.ID != "claude-x-5.5" {
		t.Fatalf("dashed id: %v %v %v", m.ID, listed, err)
	}
	if n := fetches.Load() - before; n != 0 {
		t.Fatalf("catalog fetched %d times for a known model", n)
	}
}
