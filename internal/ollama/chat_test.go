package ollama

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	wrapper "github.com/olohmann/copilot-model-bridge/internal/copilot"
)

func TestChat_MethodNotAllowed(t *testing.T) {
	h := Chat(nilClient, nil, HandlerOptions{})
	req := httptest.NewRequest(http.MethodGet, "/api/chat", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405, got %d", rec.Code)
	}
}

func TestChat_MissingModel(t *testing.T) {
	h := Chat(nilClient, nil, HandlerOptions{})
	body := `{"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

func TestChat_MissingMessages(t *testing.T) {
	h := Chat(nilClient, nil, HandlerOptions{})
	body := `{"model":"test"}`
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", rec.Code)
	}
}

// nilClient resolves models without a backend; handlers reject the request
// before any completion is started.
var nilClient chatClient = (*wrapper.Client)(nil)
