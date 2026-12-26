package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/olohmann/copilot-model-bridge/internal/config"
	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
)

func TestOriginGuard_WithoutAPIKey(t *testing.T) {
	const body = `{"model":"gpt-chat","messages":[{"role":"user","content":"hi"}]}`
	for _, c := range []struct {
		name, origin, host string
		key                string
		want               int
	}{
		{name: "no origin", want: 200},
		{name: "foreign", origin: "https://evil.example", want: 403},
		{name: "opaque", origin: "null", want: 403},
		{name: "rebinding", origin: "http://evil.example:8080", host: "evil.example:8080", want: 403},
		{name: "loopback lookalike", origin: "http://localhost.evil.example", want: 403},
		{name: "localhost", origin: "http://localhost:3000", want: 200},
		{name: "loopback IPv6", origin: "http://[::1]:3000", want: 200},
		{name: "allowlisted", origin: "https://app.example", want: 200},
		{name: "foreign with key", origin: "https://evil.example", key: apiKey, want: 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, func(cfg *config.Config) {
				cfg.APIKey = c.key
				cfg.AllowedOrigins = []string{"https://app.example"}
			})
			req, _ := http.NewRequest(http.MethodPost, e.url+"/v1/chat/completions", strings.NewReader(body))
			// text/plain needs no CORS preflight, so any page can send it.
			req.Header.Set("Content-Type", "text/plain")
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			if c.key != "" {
				req.Header.Set("Authorization", "Bearer "+c.key)
			}
			req.Host = c.host
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != c.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, c.want)
			}
			if n := len(e.up.Requests()); (n > 0) != (c.want == 200) {
				t.Errorf("upstream requests = %d with status %d", n, c.want)
			}
		})
	}
}

func TestUnauthenticatedInputIsBounded(t *testing.T) {
	e := newEnv(t)
	for i := range 300 {
		resp := e.send(request{
			method: fmt.Sprintf("ZZ%d", i), path: "/v1/chat/completions", noAuth: true,
			header: http.Header{"User-Agent": {fmt.Sprintf("agent%d", i)}},
		})
		resp.Body.Close()
	}
	if text := readAll(t, e.get("/metrics")); strings.Contains(text, `method="ZZ`) {
		t.Error("request methods create metric series")
	}
	if n := len(e.recorder.Stats().Clients); n > 101 {
		t.Errorf("%d distinct clients retained", n)
	}
}

func TestOversizedBody(t *testing.T) {
	e := newEnv(t)
	body := `{"model":"` + strings.Repeat("a", 50<<20) + `"}`
	for _, path := range []string{"/v1/chat/completions", "/v1/responses", "/api/chat"} {
		if resp := e.post(path, body); resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: status = %d, want 413", path, resp.StatusCode)
		}
	}
}

func TestUpstreamErrorsAreNotLoggedInFull(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("quoted prompt ", 1000) + "end"
	refuse := func(w http.ResponseWriter, r *http.Request) { copilottest.Error(w, 400, "bad", long) }
	e.upstream("/chat/completions", refuse)
	e.upstream("/responses", refuse)
	for path, body := range map[string]string{
		"/v1/chat/completions": `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`,
		"/v1/responses":        `{"model":"gpt-resp","input":"Hi"}`,
	} {
		if got := readAll(t, e.post(path, body)); !strings.Contains(got, long) {
			t.Errorf("%s: the client must get the full message", path)
		}
	}
	if n := strings.Count(e.logs.String(), "quoted prompt"); n > 60 {
		t.Errorf("logs repeat the upstream message %d times", n)
	}
}

func TestOversizedFieldsAreNotRetained(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("a", 1<<20)
	e.post("/v1/chat/completions", `{"model":"`+long+`","reasoning_effort":"`+long+`","messages":[{"role":"user","content":"hi"}]}`)
	rec := e.records(1)[0]
	if len(rec.Model) > 256 || len(rec.ReasoningEffort) > 256 {
		t.Errorf("retained model %d bytes, effort %d bytes", len(rec.Model), len(rec.ReasoningEffort))
	}
	for _, m := range e.recorder.Stats().Models {
		if len(m.Model) > 256 {
			t.Errorf("stats retain a %d byte model name", len(m.Model))
		}
	}
}
