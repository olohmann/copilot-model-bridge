package admin

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

const testToken = "s3cr3t-admin-token"

func testServer(t *testing.T) (*httptest.Server, *observe.Recorder) {
	t.Helper()
	rec := observe.NewRecorder(10)
	h := Handler(testToken, Deps{
		Version: "1.2.3", ListenAddr: "127.0.0.1:8080",
		StartedAt: time.Now().Add(-time.Minute), Recorder: rec,
		Health: func(_ context.Context, refresh bool) copilot.Health {
			return copilot.Health{Authenticated: true, Login: "octocat", Host: map[bool]string{true: "refreshed", false: "cached"}[refresh]}
		},
		ParkedSessions: func() int { return 2 },
		Catalog:        &fakeCatalog{},
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, rec
}

func do(t *testing.T, srv *httptest.Server, method, path, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestValidateAddr(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:9000": true, "[::1]:9000": true, "localhost:9000": true, "127.0.0.2:1": true,
		"0.0.0.0:9000": false, ":9000": false, "192.168.1.5:9000": false, "example.com:9000": false,
		"127.0.0.1": false, "127.0.0.1:99999": false,
	} {
		if err := ValidateAddr(addr); (err == nil) != ok {
			t.Errorf("ValidateAddr(%q) err=%v, want ok=%t", addr, err, ok)
		}
	}
}

func TestAuthRequired(t *testing.T) {
	srv, _ := testServer(t)
	for _, token := range []string{"", "wrong", testToken + "x"} {
		if resp := do(t, srv, http.MethodGet, "/admin/v1/status", token); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", token, resp.StatusCode)
		}
	}
	if resp := do(t, srv, http.MethodGet, "/admin/v1/status", testToken); resp.StatusCode != http.StatusOK {
		t.Fatalf("valid token: status %d", resp.StatusCode)
	}
}

func TestNonLoopbackHostRejected(t *testing.T) {
	srv, _ := testServer(t)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/admin/v1/status", nil)
	req.Host = "evil.example.com"
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("rebinding host: status %d, want 403", resp.StatusCode)
	}
}

func TestStatusAndRefresh(t *testing.T) {
	srv, _ := testServer(t)
	var s Status
	_ = json.NewDecoder(do(t, srv, http.MethodGet, "/admin/v1/status", testToken).Body).Decode(&s)
	if s.Version != "1.2.3" || s.ParkedSessions != 2 || s.Health.Login != "octocat" || s.Health.Host != "cached" || s.UptimeSeconds < 59 || s.PID == 0 {
		t.Fatalf("status = %+v", s)
	}
	_ = json.NewDecoder(do(t, srv, http.MethodPost, "/admin/v1/health/refresh", testToken).Body).Decode(&s)
	if s.Health.Host != "refreshed" {
		t.Fatalf("refresh did not force a health refresh: %+v", s.Health)
	}
	if resp := do(t, srv, http.MethodPost, "/admin/v1/status", testToken); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status: %d", resp.StatusCode)
	}
}

func TestRequestsAndStats(t *testing.T) {
	srv, rec := testServer(t)
	for i := 0; i < 3; i++ {
		tr := rec.Start("openai", "/v1/chat/completions", "Raycast")
		tr.SetRequest("claude-sonnet-5.5", true, "")
		tr.Finish(200, false)
	}
	var body struct {
		Requests []observe.Record `json:"requests"`
	}
	_ = json.NewDecoder(do(t, srv, http.MethodGet, "/admin/v1/requests?limit=2", testToken).Body).Decode(&body)
	if len(body.Requests) != 2 || body.Requests[0].Client != "Raycast" {
		t.Fatalf("requests = %+v", body.Requests)
	}
	if resp := do(t, srv, http.MethodGet, "/admin/v1/requests?limit=0", testToken); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid limit: %d", resp.StatusCode)
	}
	var stats observe.Stats
	_ = json.NewDecoder(do(t, srv, http.MethodGet, "/admin/v1/stats", testToken).Body).Decode(&stats)
	if stats.Requests != 3 || len(stats.Models) != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestEventsStream(t *testing.T) {
	srv, rec := testServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/admin/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	if !sc.Scan() || sc.Text() != ": connected" {
		t.Fatalf("missing connect comment: %q", sc.Text())
	}
	go func() {
		tr := rec.Start("openai", "/v1/chat/completions", "curl")
		tr.Finish(200, false)
	}()
	var types []string
	for sc.Scan() && len(types) < 2 {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var e observe.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e); err != nil {
			t.Fatalf("bad event %q: %v", line, err)
		}
		types = append(types, e.Type)
	}
	if strings.Join(types, ",") != "started,finished" {
		t.Fatalf("event types = %v", types)
	}
}

type fakeCatalog struct{ refreshed bool }

func (f *fakeCatalog) ListAllModels(context.Context) ([]copilot.Model, error) {
	ctx := 1000
	return []copilot.Model{{ID: "m", Name: "M", Vendor: "v", Status: copilot.StatusHidden, ContextWindow: &ctx,
		ToolCalls: true, Endpoints: []string{"/responses"}, FirstSeen: time.Unix(0, 0).UTC()}}, nil
}

func (f *fakeCatalog) ModelChanges() []copilot.ModelChange {
	return []copilot.ModelChange{{Model: "m", Change: "added", Status: copilot.StatusHidden, Time: time.Unix(0, 0).UTC()}}
}

func (f *fakeCatalog) RefreshModels(context.Context) error {
	f.refreshed = true
	return &copilot.Error{Status: http.StatusBadGateway, Message: "catalog down"}
}

func TestModels(t *testing.T) {
	srv, _ := testServer(t)
	resp := do(t, srv, http.MethodGet, "/admin/v1/models", testToken)
	body, _ := io.ReadAll(resp.Body)
	want := `{"models":[{"id":"m","name":"M","vendor":"v","preview":false,"status":"hidden","api":"responses","endpoints":["/responses"],` +
		`"context_window":1000,"vision":false,"tools":true,"parallel_tool_calls":false,"structured_outputs":false,"files":true,` +
		`"reasoning_efforts":[],"first_seen":"1970-01-01T00:00:00Z"}],` +
		`"changes":[{"time":"1970-01-01T00:00:00Z","model":"m","change":"added","status":"hidden"}]}`
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != want {
		t.Fatalf("%d\n got %s\nwant %s", resp.StatusCode, body, want)
	}
	resp = do(t, srv, http.MethodPost, "/admin/v1/models/refresh", testToken)
	var m Models
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || m.Error != "catalog down" || len(m.Models) != 1 {
		t.Fatalf("refresh = %+v, %v", m, err)
	}
}
