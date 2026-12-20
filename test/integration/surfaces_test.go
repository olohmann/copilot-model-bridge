package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/admin"
	"github.com/olohmann/copilot-model-bridge/internal/config"
	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
	"github.com/olohmann/copilot-model-bridge/internal/server"
)

// routePaths turns every registered route into a concrete method and path.
func routePaths() map[string]string {
	paths := map[string]string{}
	for _, r := range server.Routes(nil, &config.Config{}, "it", discard) {
		method, path, found := strings.Cut(r.Pattern, " ")
		if !found {
			method, path = http.MethodGet, method
		}
		path = strings.ReplaceAll(strings.TrimSuffix(path, "{$}"), "{id}", "gpt-chat")
		paths[path] = method
	}
	return paths
}

func isPublic(path string) bool {
	for _, p := range server.PublicPaths {
		if p == path {
			return true
		}
	}
	return false
}

func TestAuth_EveryRoute(t *testing.T) {
	e := newEnv(t)
	for path, method := range routePaths() {
		t.Run(path, func(t *testing.T) {
			for _, c := range []struct {
				name   string
				header http.Header
			}{
				{"no key", nil},
				{"wrong bearer", http.Header{"Authorization": {"Bearer wrong"}}},
				{"wrong x-api-key", http.Header{"X-Api-Key": {"wrong"}}},
				{"key in query string", nil},
			} {
				p := path
				if c.name == "key in query string" {
					p += "?api_key=" + apiKey
				}
				resp := e.send(request{method: method, path: p, noAuth: true, header: c.header})
				body := readAll(t, resp)
				if isPublic(path) {
					if resp.StatusCode == http.StatusUnauthorized {
						t.Fatalf("%s: public path rejected: %s", c.name, body)
					}
					continue
				}
				if resp.StatusCode != http.StatusUnauthorized {
					t.Fatalf("%s: %s %s = %d, want 401: %s", c.name, method, p, resp.StatusCode, body)
				}
				openAIError(t, body)
			}
			// Both ways clients send the key are accepted.
			for _, h := range []http.Header{{"Authorization": {"Bearer " + apiKey}}, {"X-Api-Key": {apiKey}}} {
				if resp := e.send(request{method: method, path: path, noAuth: true, header: h}); resp.StatusCode == http.StatusUnauthorized {
					t.Fatalf("valid key rejected with %v: %s", h, readAll(t, resp))
				}
			}
		})
	}
	if reqs := e.upstreamRequests(); len(reqs) != 0 {
		t.Fatalf("unauthenticated requests reached Copilot: %d", len(reqs))
	}
	// Rejected requests still show up in the activity log.
	found := false
	for _, rec := range e.recorder.Recent(100) {
		found = found || rec.Status == http.StatusUnauthorized && rec.Endpoint == "/v1/chat/completions"
	}
	if !found {
		t.Fatal("rejected completion request not recorded")
	}
}

func TestAuth_DisabledWithoutAPIKey(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.APIKey = "" })
	var c chatCompletion
	decode(t, e.send(request{method: "POST", path: "/v1/chat/completions", noAuth: true,
		body: `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`}), 200, &c)
	e.upstreamRequests()
}

func TestPublicPaths_ServeWithoutKey(t *testing.T) {
	e := newEnv(t)
	get := func(path string) (*http.Response, string) {
		resp := e.send(request{method: "GET", path: path, noAuth: true})
		return resp, readAll(t, resp)
	}

	if resp, body := get("/healthz"); resp.StatusCode != 200 || !strings.Contains(body, "ok") {
		t.Fatalf("healthz = %d %s", resp.StatusCode, body)
	}

	resp, body := get("/models")
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("/models = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, id := range []string{"gpt-chat", "gpt-resp", "claude-test-5.5"} {
		if !strings.Contains(body, id) {
			t.Errorf("/models lacks %s", id)
		}
	}

	resp, body = get("/openapi.json")
	var spec struct {
		OpenAPI string `json:"openapi"`
		Info    struct {
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]any `json:"paths"`
	}
	if err := json.Unmarshal([]byte(body), &spec); err != nil || resp.StatusCode != 200 {
		t.Fatalf("/openapi.json = %d %v", resp.StatusCode, err)
	}
	if spec.OpenAPI != "3.1.0" || spec.Info.Version != "it" {
		t.Fatalf("spec header = %+v", spec)
	}
	for path := range routePaths() {
		if path == "/v1/models/gpt-chat" {
			path = "/v1/models/{id}"
		}
		if _, ok := spec.Paths[path]; !ok {
			t.Errorf("spec lacks %s", path)
		}
	}
}

// metric returns the value of one Prometheus sample; 0 when absent.
func metric(t *testing.T, e *env, name string, labels ...string) float64 {
	t.Helper()
	resp := e.send(request{method: "GET", path: "/metrics", noAuth: true})
	body := readAll(t, resp)
	sel := name
	if len(labels) > 0 {
		sel += "{" + strings.Join(labels, ",") + "}"
	}
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(sel) + ` (\S+)$`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMetrics_CountTrafficAndUsage(t *testing.T) {
	e := newEnv(t)
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107,"prompt_tokens_details":{"cached_tokens":60}},"copilot_usage":{"total_nano_aiu":4000000000}}`,
			"[DONE]")
	})
	input := `model="gpt-chat",type="input"`
	before := map[string]float64{
		"input":  metric(t, e, "copilot_tokens_total", input),
		"output": metric(t, e, "copilot_tokens_total", `model="gpt-chat"`, `type="output"`),
		"aiu":    metric(t, e, "copilot_ai_units_total", `model="gpt-chat"`),
		"ok":     metric(t, e, "copilot_chat_completions_total", `model="gpt-chat"`, `status="success"`, `stream="false"`),
	}
	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`), 200, &c)
	e.upstreamRequests()

	after := map[string]float64{
		"input":  metric(t, e, "copilot_tokens_total", input),
		"output": metric(t, e, "copilot_tokens_total", `model="gpt-chat"`, `type="output"`),
		"aiu":    metric(t, e, "copilot_ai_units_total", `model="gpt-chat"`),
		"ok":     metric(t, e, "copilot_chat_completions_total", `model="gpt-chat"`, `status="success"`, `stream="false"`),
	}
	// Input excludes the 60 cache reads, which are their own type.
	want := map[string]float64{"input": 40, "output": 7, "aiu": 4, "ok": 1}
	for k, d := range want {
		if got := after[k] - before[k]; got != d {
			t.Errorf("%s grew by %v, want %v (before %v after %v)", k, got, d, before[k], after[k])
		}
	}
	if metric(t, e, "copilot_models", `status="available"`) < 4 {
		t.Error("copilot_models does not report the catalog")
	}
}

// The activity log, admin API and logs record metadata only: no prompts,
// answers or tool arguments.
func TestPrivacy_NoContentRecorded(t *testing.T) {
	e := newEnv(t)
	const prompt, answer, toolArg, system = "SECRET-PROMPT-7f3a", "SECRET-ANSWER-91bc", "SECRET-TOOLARG-55de", "SECRET-SYSTEM-0c1d"
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText(answer, 5, 5)...)
	})
	e.upstream("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, messagesText(answer, 5, 5))
	})

	adm := httptest.NewServer(admin.Handler("admin-token", admin.Deps{
		Version: "it", ListenAddr: e.url, StartedAt: time.Now(),
		Recorder: e.recorder, Health: e.client.Health, Catalog: e.client, Logger: discard,
	}))
	defer adm.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan string, 100)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "GET", adm.URL+"/admin/v1/events", nil)
		req.Header.Set("Authorization", "Bearer admin-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			events <- sc.Text()
		}
	}()
	time.Sleep(50 * time.Millisecond)

	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", fmt.Sprintf(`{"model":"gpt-chat","messages":[{"role":"system","content":%q},{"role":"user","content":%q},
		{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"%s\"}"}}]},
		{"role":"tool","tool_call_id":"c1","content":%q}]}`, system, prompt, toolArg, toolArg)), 200, &c)
	readNDJSON(t, e.post("/api/chat", fmt.Sprintf(`{"model":"gpt-chat","messages":[{"role":"user","content":%q}]}`, prompt)))
	readAll(t, e.post("/v1/messages", fmt.Sprintf(`{"model":"claude-test-5.5","max_tokens":5,"stream":true,"system":%q,"messages":[{"role":"user","content":%q}]}`, system, prompt)))
	e.upstreamRequests()

	var stored strings.Builder
	recs, _ := json.Marshal(e.records(3))
	stored.Write(recs)
	for _, path := range []string{"/admin/v1/requests", "/admin/v1/stats", "/admin/v1/status", "/admin/v1/models"} {
		req, _ := http.NewRequest("GET", adm.URL+path, nil)
		req.Header.Set("Authorization", "Bearer admin-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
		stored.WriteString(readAll(t, resp))
		resp.Body.Close()
	}
	deadline := time.After(2 * time.Second)
	for n := 0; n < 6; {
		select {
		case line := <-events:
			stored.WriteString(line)
			if strings.HasPrefix(line, "data:") {
				n++
			}
		case <-deadline:
			t.Fatalf("got %d admin events, want 6 (start and finish of 3 requests)", n)
		}
	}
	stored.WriteString(e.logs.String())

	all := stored.String()
	if !strings.Contains(all, `"model":"gpt-chat"`) || !strings.Contains(all, `"model":"claude-test-5.5"`) {
		t.Fatalf("records lack the metadata they should have:\n%s", all)
	}
	for _, secret := range []string{prompt, answer, toolArg, system} {
		if strings.Contains(all, secret) {
			t.Errorf("%s was recorded", secret)
		}
	}
}

func TestAdmin_TokenAndLoopbackHost(t *testing.T) {
	e := newEnv(t)
	adm := httptest.NewServer(admin.Handler("admin-token", admin.Deps{
		Version: "it", StartedAt: time.Now(), Recorder: e.recorder, Health: e.client.Health, Catalog: e.client, Logger: discard,
	}))
	defer adm.Close()
	for _, c := range []struct {
		name, token, host string
		status            int
	}{
		{"no token", "", "", 401},
		{"API key is not the admin token", "Bearer " + apiKey, "", 401},
		{"foreign host (DNS rebinding)", "Bearer admin-token", "evil.example:80", 403},
		{"ok", "Bearer admin-token", "", 200},
	} {
		req, _ := http.NewRequest("GET", adm.URL+"/admin/v1/status", nil)
		if c.token != "" {
			req.Header.Set("Authorization", c.token)
		}
		if c.host != "" {
			req.Host = c.host
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Errorf("%s: status %d, want %d", c.name, resp.StatusCode, c.status)
		}
	}
	// Catalog entries Copilot lists without endpoints or reasoning levels
	// arrive as empty lists: the Mac app can't decode null there.
	req, _ := http.NewRequest("GET", adm.URL+"/admin/v1/models", nil)
	req.Header.Set("Authorization", "Bearer admin-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Models []map[string]any `json:"models"`
	}
	decode(t, resp, 200, &catalog)
	found := false
	for _, m := range catalog.Models {
		found = found || m["id"] == "legacy-gpt"
		for _, field := range []string{"endpoints", "reasoning_efforts"} {
			if _, ok := m[field].([]any); !ok {
				t.Errorf("model %v: %s = %v, want a list", m["id"], field, m[field])
			}
		}
	}
	if !found {
		t.Fatal("legacy-gpt missing from the admin catalog")
	}

	// The admin API is not reachable through the public server.
	if resp := e.get("/admin/v1/status"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("public /admin/v1/status = %d", resp.StatusCode)
	}
}
