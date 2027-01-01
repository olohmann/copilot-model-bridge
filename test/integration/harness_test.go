// Package integration tests the complete server (every route behind the
// production middleware) against a fake Copilot API. The tests need no
// network access or GitHub token and run with go test ./...
package integration

import (
	"bufio"
	"bytes"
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
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/config"
	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
	"github.com/olohmann/copilot-model-bridge/internal/server"
)

const (
	apiKey      = "it-client-key"
	githubToken = "it-github-token"
)

// catalog covers each routing case: native chat, Responses-only, chat plus
// Messages (Claude), no structured outputs, and a policy-disabled model.
var catalog = []copilottest.Model{
	{ID: "gpt-chat", Endpoints: []string{"/chat/completions"}, Efforts: []string{"low", "medium", "high"}, Vision: true},
	{ID: "gpt-resp", Endpoints: []string{"/responses"}, Efforts: []string{"low", "medium", "high"}},
	{ID: "claude-test-5.5", Endpoints: []string{"/chat/completions", "/v1/messages"}, Vision: true},
	{ID: "gemini-noschema", Endpoints: []string{"/chat/completions"}, NoSchema: true},
	{ID: "retired-model", Endpoints: []string{"/chat/completions"}, Disabled: true},
	// Copilot lists some older models without supported_endpoints.
	{ID: "legacy-gpt", Hidden: true},
	{ID: "embed-test", Hidden: true, Embedding: true},
}

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// env is one server under test with its fake upstream.
type env struct {
	t        *testing.T
	up       *copilottest.Server
	client   *copilot.Client
	recorder *observe.Recorder
	url      string
	logs     *lockedBuffer // server and client logs, at debug level

	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newEnv(t *testing.T, configure ...func(*config.Config)) *env {
	t.Helper()
	e := &env{t: t, handlers: map[string]http.HandlerFunc{}, logs: &lockedBuffer{}}
	logger := slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.up = copilottest.NewServer(t, catalog, e.dispatch)
	cfg := &config.Config{
		APIKey:                 apiKey,
		DefaultModel:           "gpt-chat",
		CompletionTimeout:      30 * time.Second,
		AgentCompletionTimeout: 30 * time.Second,
	}
	for _, c := range configure {
		c(cfg)
	}
	e.client = copilot.NewClient(copilot.Options{
		GitHubToken: githubToken, DefaultModel: cfg.DefaultModel, Version: "it",
		APIURL: e.up.URL, GitHubAPIURL: e.up.URL, Logger: logger,
	})
	if err := e.client.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.recorder = observe.NewRecorder(100)
	srv := httptest.NewServer(server.Handler(e.client, cfg, "it", e.recorder, logger))
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

// upstream replaces the fake Copilot response for one path.
func (e *env) upstream(path string, h http.HandlerFunc) {
	e.mu.Lock()
	e.handlers[path] = h
	e.mu.Unlock()
}

func (e *env) dispatch(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	h := e.handlers[r.URL.Path]
	e.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	switch r.URL.Path {
	case "/chat/completions":
		copilottest.SSE(w, copilottest.ChatText("Hello from chat", 11, 3)...)
	case "/embeddings":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"object":"embedding","index":0,"embedding":[0.5,-1.25]},{"object":"embedding","index":1,"embedding":[1,2]}],"usage":{"prompt_tokens":7,"total_tokens":7}}`)
	case "/responses":
		writeSSE(w, responsesText("Hello from responses", 12, 4))
	case "/v1/messages":
		writeSSE(w, messagesText("Hello from messages", 13, 5))
	case "/v1/messages/count_tokens":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":42}`)
	default:
		http.NotFound(w, r)
	}
}

// upstreamRequests returns the completion requests Copilot received since
// the last call. Every one must carry the server's GitHub identity and never
// the client's API key.
func (e *env) upstreamRequests() []copilottest.Request {
	e.t.Helper()
	reqs := e.up.Requests()
	for _, r := range reqs {
		if got := r.Header.Get("Authorization"); got != "Bearer "+githubToken {
			e.t.Errorf("upstream %s Authorization = %q", r.Path, got)
		}
		if got := r.Header.Get("Copilot-Integration-Id"); got != "copilot-developer-cli" {
			e.t.Errorf("upstream %s Copilot-Integration-Id = %q", r.Path, got)
		}
		if got := r.Header.Get("X-Api-Key"); got != "" {
			e.t.Errorf("upstream %s received X-Api-Key %q", r.Path, got)
		}
		for k, vs := range r.Header {
			for _, v := range vs {
				if strings.Contains(v, apiKey) {
					e.t.Errorf("upstream %s header %s leaks the client API key", r.Path, k)
				}
			}
		}
		if strings.Contains(string(r.Raw), apiKey) {
			e.t.Errorf("upstream %s body leaks the client API key", r.Path)
		}
	}
	return reqs
}

// lastUpstream returns the only completion request since the last call.
func (e *env) lastUpstream() copilottest.Request {
	e.t.Helper()
	reqs := e.upstreamRequests()
	if len(reqs) != 1 {
		e.t.Fatalf("want 1 upstream request, got %d", len(reqs))
	}
	return reqs[0]
}

// request is a call to the server under test.
type request struct {
	method, path, body string
	header             http.Header
	noAuth             bool
}

func (e *env) send(r request) *http.Response {
	e.t.Helper()
	req, err := http.NewRequest(r.method, e.url+r.path, strings.NewReader(r.body))
	if err != nil {
		e.t.Fatal(err)
	}
	if r.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if !r.noAuth {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for k, vs := range r.header {
		req.Header[k] = vs
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (e *env) post(path, body string) *http.Response {
	e.t.Helper()
	return e.send(request{method: http.MethodPost, path: path, body: body})
}

func (e *env) get(path string) *http.Response {
	e.t.Helper()
	return e.send(request{method: http.MethodGet, path: path})
}

// records waits for n finished activity records, newest first.
func (e *env) records(n int) []observe.Record {
	e.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		recs := e.recorder.Recent(100)
		if len(recs) >= n || time.Now().After(deadline) {
			if len(recs) < n {
				e.t.Fatalf("want %d activity records, got %d", n, len(recs))
			}
			return recs
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// decode checks the status and JSON content type and decodes the body.
func decode(t *testing.T, resp *http.Response, status int, v any) {
	t.Helper()
	body := readAll(t, resp)
	if resp.StatusCode != status {
		t.Fatalf("status %d, want %d: %s", resp.StatusCode, status, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type %q: %s", ct, body)
	}
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
}

// event is a Server-Sent Event; comments are dropped.
type event struct{ name, data string }

func readSSE(t *testing.T, resp *http.Response) []event {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, readAll(t, resp))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type %q", ct)
	}
	var events []event
	var cur event
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur.data != "" || cur.name != "" {
				events = append(events, cur)
			}
			cur = event{}
		case strings.HasPrefix(line, "event:"):
			cur.name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			cur.data += strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

func readNDJSON(t *testing.T, resp *http.Response) []map[string]any {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, readAll(t, resp))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-ndjson") {
		t.Fatalf("Content-Type %q", ct)
	}
	var lines []map[string]any
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		lines = append(lines, m)
	}
	return lines
}

// sse renders name/data pairs as an event stream.
func sse(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", pairs[i], pairs[i+1])
	}
	return b.String()
}

func writeSSE(w http.ResponseWriter, stream string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, stream)
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// responsesText is a Responses API stream that answers text.
func responsesText(text string, in, out int) string {
	return sse(
		"response.created", `{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`,
		"response.output_text.delta", `{"type":"response.output_text.delta","output_index":0,"delta":`+jsonString(text)+`}`,
		"response.completed", fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_1","status":"completed",`+
			`"usage":{"input_tokens":%d,"output_tokens":%d,"input_tokens_details":{"cached_tokens":2},"output_tokens_details":{"reasoning_tokens":1}}},`+
			`"copilot_usage":{"total_nano_aiu":2000000000}}`, in, out),
	)
}

// messagesText is a Messages API stream that answers text.
func messagesText(text string, in, out int) string {
	return sse(
		"message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test-5.5","content":[],"usage":{"input_tokens":%d,"output_tokens":1}}}`, in),
		"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+jsonString(text)+`}}`,
		"content_block_stop", `{"type":"content_block_stop","index":0}`,
		"message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":%d}}`, out),
		"message_stop", `{"type":"message_stop"}`,
	)
}

// chatToolCall is a /chat/completions stream that calls one tool, with the
// arguments split across chunks.
func chatToolCall(id, name, args string) []string {
	half := len(args) / 2
	return []string{
		fmt.Sprintf(`{"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%q,"arguments":""}}]}}]}`, id, name),
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":` + jsonString(args[:half]) + `}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":` + jsonString(args[half:]) + `}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":8,"total_tokens":28}}`,
		"[DONE]",
	}
}

// blockUntilCanceled is an upstream that starts a stream and then waits for
// the server to hang up; canceled is closed when it does.
func blockUntilCanceled(first string, canceled chan<- struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-time.After(10 * time.Second):
		}
	}
}
