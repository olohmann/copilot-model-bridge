// Package copilottest provides a fake Copilot HTTP API for tests.
package copilottest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
)

// Model is a catalog entry of the fake API.
type Model struct {
	ID        string
	Endpoints []string
	Efforts   []string
	Vision    bool
	Hidden    bool // not in the model picker
	Disabled  bool // policy not enabled
	NoSchema  bool // no structured outputs
	Embedding bool // an embedding model, not a chat model
}

// ChatModel is a model served by /chat/completions.
func ChatModel(id string) Model { return Model{ID: id, Endpoints: []string{"/chat/completions"}} }

// ResponsesModel is a model served only by /responses.
func ResponsesModel(id string) Model { return Model{ID: id, Endpoints: []string{"/responses"}} }

// Request is a completion request received by the fake API.
type Request struct {
	Path   string
	Header http.Header
	Body   map[string]any
	Raw    []byte
}

// Server is a fake Copilot API.
type Server struct {
	*httptest.Server
	requests chan Request
	mu       sync.Mutex
	models   []Model
}

// SetModels replaces the catalog served by GET /models.
func (s *Server) SetModels(models []Model) {
	s.mu.Lock()
	s.models = models
	s.mu.Unlock()
}

// NewServer starts a fake API that lists models and answers POST
// /chat/completions, /embeddings, /responses and /v1/messages with respond.
func NewServer(t testing.TB, models []Model, respond http.HandlerFunc) *Server {
	t.Helper()
	s := &Server{requests: make(chan Request, 64), models: models}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /models", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		current := s.models
		s.mu.Unlock()
		data := make([]map[string]any, 0, len(current))
		for _, m := range current {
			entry := map[string]any{
				"id": m.ID, "name": strings.ToUpper(m.ID), "vendor": "Test", "version": m.ID + "-2026",
				"model_picker_enabled": !m.Hidden, "supported_endpoints": m.Endpoints,
				"capabilities": map[string]any{
					"type":   "chat",
					"limits": map[string]any{"max_context_window_tokens": 1000, "max_output_tokens": 100},
					"supports": map[string]any{"vision": m.Vision, "tool_calls": true, "parallel_tool_calls": true,
						"structured_outputs": !m.NoSchema, "reasoning_effort": m.Efforts},
				},
			}
			if m.Embedding {
				entry["capabilities"] = map[string]any{"type": "embeddings"}
			}
			if m.Disabled {
				entry["policy"] = map[string]any{"state": "unconfigured"}
			}
			data = append(data, entry)
		}
		writeJSON(w, map[string]any{"data": data})
	})
	mux.HandleFunc("GET /copilot_internal/user", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"login": "test-user",
			"quota_snapshots": map[string]any{
				"premium_interactions": map[string]any{"entitlement": 300, "remaining": 200, "percent_remaining": 66.7},
			},
		})
	})
	completion := func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		data, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(data, &body); err != nil {
			t.Errorf("invalid request body: %v", err)
		}
		select {
		case s.requests <- Request{Path: r.URL.Path, Header: r.Header.Clone(), Body: body, Raw: data}:
		default:
		}
		respond(w, r)
	}
	mux.HandleFunc("POST /chat/completions", completion)
	mux.HandleFunc("POST /embeddings", completion)
	mux.HandleFunc("POST /responses", completion)
	mux.HandleFunc("POST /v1/messages", completion)
	mux.HandleFunc("POST /v1/messages/count_tokens", completion)
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// LastRequest returns the most recent completion request.
func (s *Server) LastRequest(t testing.TB) Request {
	t.Helper()
	all := s.Requests()
	if len(all) == 0 {
		t.Fatal("no completion request received")
	}
	return all[len(all)-1]
}

// Requests returns the completion requests received since the last call, in
// order, and forgets them.
func (s *Server) Requests() []Request {
	var all []Request
	for {
		select {
		case r := <-s.requests:
			all = append(all, r)
		default:
			return all
		}
	}
}

// Client returns a started client for the fake API.
func (s *Server) Client(t testing.TB) *copilot.Client {
	t.Helper()
	c := copilot.NewClient(copilot.Options{
		GitHubToken: "test-token", DefaultModel: "test-model",
		APIURL: s.URL, GitHubAPIURL: s.URL,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

// SSE writes each payload as a Server-Sent Event.
func SSE(w http.ResponseWriter, payloads ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, p := range payloads {
		fmt.Fprintf(w, "data: %s\n\n", p)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// ChatText returns /chat/completions stream payloads for a text answer with
// usage, ending with [DONE].
func ChatText(text string, prompt, completion int) []string {
	return []string{
		fmt.Sprintf(`{"choices":[{"index":0,"delta":{"role":"assistant","content":%q}}]}`, text),
		fmt.Sprintf(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}}`, prompt, completion, prompt+completion),
		"[DONE]",
	}
}

// Error writes an OpenAI-style error response.
func Error(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message, "code": code}})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
