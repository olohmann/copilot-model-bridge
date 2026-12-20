package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/olohmann/copilot-model-bridge/internal/config"
	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
	"github.com/olohmann/copilot-model-bridge/internal/discovery"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

func TestRoutes_AllSurfacesOnOnePort(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("ok", 1, 1)...)
	})
	cfg := &config.Config{APIKey: "key"}
	h := Handler(srv.Client(t), cfg, "test", observe.NewRecorder(0), slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, c := range []struct {
		method, path, body string
		auth               bool
		status             int
		contains           string
	}{
		{"GET", "/", "", false, 200, "Ollama is running"},
		{"GET", "/healthz", "", false, 200, "ok"},
		{"GET", "/api/version", "", false, 200, "version"},
		{"GET", "/models", "", false, 200, "<code>m</code>"},
		{"GET", "/openapi.json", "", false, 200, `"openapi": "3.1.0"`},
		{"GET", "/nope", "", true, 404, ""},
		{"GET", "/v1/models", "", false, 401, ""},
		{"GET", "/v1/models", "", true, 200, `"id":"m"`},
		{"GET", "/api/tags", "", true, 200, `"name":"m"`},
		{"POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, true, 200, `"content":"ok"`},
		{"POST", "/api/chat", `{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`, true, 200, `"content":"ok"`},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		if c.auth {
			req.Header.Set("Authorization", "Bearer key")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.contains) {
			t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
}

// Every route is described in the OpenAPI spec, every described path is
// served, and the spec marks exactly the public paths as needing no key.
func TestRoutes_DescribedInOpenAPI(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			Security *[]any `json:"security"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(discovery.OpenAPISpec("test"), &spec); err != nil {
		t.Fatal(err)
	}
	served := map[string]bool{}
	for _, r := range Routes(nil, &config.Config{}, "test", slog.New(slog.NewTextHandler(io.Discard, nil))) {
		method, path, found := strings.Cut(r.Pattern, " ")
		if !found {
			method, path = "", method
		}
		path = strings.TrimSuffix(path, "{$}")
		served[path] = true
		ops, ok := spec.Paths[path]
		if !ok {
			t.Errorf("route %s is not in the OpenAPI spec", r.Pattern)
			continue
		}
		if _, ok := ops[strings.ToLower(method)]; method != "" && !ok {
			t.Errorf("route %s: spec lacks %s", r.Pattern, method)
		}
		public := false
		for _, p := range PublicPaths {
			public = public || p == path
		}
		for m, op := range ops {
			if specPublic := op.Security != nil && len(*op.Security) == 0; specPublic != public {
				t.Errorf("%s %s: spec public = %t, server public = %t", m, path, specPublic, public)
			}
		}
	}
	for path := range spec.Paths {
		if !served[path] {
			t.Errorf("spec path %s is not served", path)
		}
	}
}
