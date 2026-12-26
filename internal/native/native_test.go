package native

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

var models = []copilottest.Model{
	{ID: "claude-x-5.5", Endpoints: []string{"/chat/completions", "/v1/messages"}},
	{ID: "gpt-x", Endpoints: []string{"/responses"}},
}

// serve runs h for one request and returns the response and the activity
// record it produced.
func serve(t *testing.T, h http.HandlerFunc, path, body string, header http.Header) (*httptest.ResponseRecorder, observe.Record) {
	t.Helper()
	rec := observe.NewRecorder(10)
	tr := rec.Start("test", path, "test")
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	for k, vs := range header {
		req.Header[k] = vs
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req.WithContext(observe.WithTracker(req.Context(), tr)))
	tr.Finish(w.Code, false)
	return w, rec.Recent(1)[0]
}

func logger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestMessages_RelaysUnchangedAndMeters(t *testing.T) {
	upstream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":90,\"output_tokens\":1}}}\n\n" +
		": comment\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"Read\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"a\\\"}\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":7},\"copilot_usage\":{\"total_nano_aiu\":5000000000}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	srv := copilottest.NewServer(t, models, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, upstream)
	})
	h := Messages(srv.Client(t), logger(), Options{})
	body := `{"model":"claude-x-5-5-20261201","max_tokens":100,"stream":true,"output_config":{"effort":"high"},
		"messages":[{"role":"user","content":"read a"},{"role":"assistant","content":[{"type":"tool_use","id":"t0","name":"Read","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"t0","content":"x"}]},{"role":"system","content":"reminder"}]}`
	w, record := serve(t, h, "/v1/messages", body, http.Header{"Anthropic-Beta": {"context-management-2025-06-27"}, "Anthropic-Version": {"2023-06-01"}})

	if w.Code != 200 || w.Body.String() != upstream {
		t.Fatalf("relayed %d:\n%s", w.Code, w.Body.String())
	}
	req := srv.LastRequest(t)
	if req.Path != "/v1/messages" || req.Body["model"] != "claude-x-5.5" || req.Header.Get("X-Initiator") != "agent" ||
		req.Header.Get("Anthropic-Beta") != "context-management-2025-06-27" || req.Header.Get("Anthropic-Version") != "2023-06-01" {
		t.Fatalf("upstream request %s %v %v", req.Path, req.Body["model"], req.Header)
	}
	if record.Model != "claude-x-5.5" || record.ReasoningEffort != "high" || !record.ToolResume || strings.Join(record.ToolCalls, ",") != "Read" ||
		record.FirstTokenMs == nil || record.Usage == nil || record.Usage.InputTokens != 100 || record.Usage.OutputTokens != 7 || record.Usage.Cost != 5 ||
		record.Outcome != observe.OutcomeToolCalls {
		t.Fatalf("record = %+v usage %+v", record, record.Usage)
	}
}

func TestRelay_WrongFamilyAndUpstreamErrors(t *testing.T) {
	status, payload := http.StatusBadRequest, `{"error":{"message":"bad thing","code":"invalid_value"}}`
	srv := copilottest.NewServer(t, models, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, payload)
	})
	client := srv.Client(t)
	for _, c := range []struct {
		h          http.HandlerFunc
		path, body string
		status     int
		want       string
	}{
		{Responses(client, logger(), Options{}), "/v1/responses", `{"model":"claude-x-5.5","input":"hi"}`, 400,
			`{"error":{"code":null,"message":"model \"claude-x-5.5\" does not support the Responses API; use one of: gpt-x","param":null,"type":"invalid_request_error"}}`},
		{Messages(client, logger(), Options{}), "/v1/messages", `{"model":"gpt-x","max_tokens":5,"messages":[]}`, 400,
			`{"error":{"message":"model \"gpt-x\" does not support the Messages API; use one of: claude-x-5.5","type":"invalid_request_error"},"type":"error"}`},
		// Copilot's OpenAI-shaped errors reach Claude Code in Anthropic's shape.
		{Messages(client, logger(), Options{}), "/v1/messages", `{"model":"claude-x-5.5","max_tokens":5,"messages":[]}`, 400,
			`{"error":{"message":"bad thing","type":"invalid_request_error"},"type":"error"}`},
		{Responses(client, logger(), Options{}), "/v1/responses", `{"model":"gpt-x","input":"hi"}`, 400, payload},
		{Messages(client, logger(), Options{}), "/v1/messages", `{"model":`, 400,
			`{"error":{"message":"request body must be a JSON object","type":"invalid_request_error"},"type":"error"}`},
	} {
		w, _ := serve(t, c.h, c.path, c.body, nil)
		if w.Code != c.status || strings.TrimSpace(w.Body.String()) != c.want {
			t.Errorf("%s %s: %d %s", c.path, c.body, w.Code, w.Body.String())
		}
	}
}

func TestRelay_KeepAliveTruncationAndTimeout(t *testing.T) {
	srv := copilottest.NewServer(t, models, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\"}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-time.After(150 * time.Millisecond):
		case <-r.Context().Done():
		}
	})
	client := srv.Client(t)
	body := `{"model":"gpt-x","input":"hi","stream":true}`

	w, record := serve(t, Responses(client, logger(), Options{KeepAlive: 20 * time.Millisecond}), "/v1/responses", body, nil)
	out := w.Body.String()
	if !strings.Contains(out, ": keepalive\n\n") || !strings.HasSuffix(out, "event: response.failed\ndata: {\"response\":{\"error\":{\"code\":\"api_error\",\"message\":\"Copilot stream ended before the response finished\"},\"status\":\"failed\"},\"type\":\"response.failed\"}\n\n") ||
		record.Outcome != observe.OutcomeError {
		t.Fatalf("truncated stream:\n%s\nrecord %+v", out, record)
	}

	w, record = serve(t, Messages(client, logger(), Options{Timeout: 50 * time.Millisecond, KeepAlive: 20 * time.Millisecond}), "/v1/messages",
		`{"model":"claude-x-5.5","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
	out = w.Body.String()
	if !strings.Contains(out, "event: ping\ndata: {\"type\": \"ping\"}\n\n") ||
		!strings.HasSuffix(out, "event: error\ndata: {\"error\":{\"message\":\"completion timed out\",\"type\":\"timeout_error\"},\"type\":\"error\"}\n\n") ||
		record.Outcome != observe.OutcomeTimeout {
		t.Fatalf("timed out stream:\n%s\nrecord %+v", out, record)
	}
}

// slowWriter delivers the first event only after the request timed out.
type slowWriter struct {
	*httptest.ResponseRecorder
	ctx context.Context
}

func (w *slowWriter) Write(b []byte) (int, error) {
	<-w.ctx.Done()
	time.Sleep(time.Millisecond) // lets the reader report its failure
	return w.ResponseRecorder.Write(b)
}

type timedOutClient struct {
	Client
	w *slowWriter
}

func (c timedOutClient) Forward(ctx context.Context, _ string, _ []byte, _ bool, _ http.Header, _ string) (*http.Response, error) {
	c.w.ctx = ctx
	body := io.MultiReader(strings.NewReader("data: {\"type\":\"message_start\"}\n\n"), readerFunc(func([]byte) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}))
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body)}, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// The timeout also fails the upstream read; whichever is seen first, the
// client must get a timeout.
func TestRelay_TimeoutIsNotReportedAsTruncation(t *testing.T) {
	client := copilottest.NewServer(t, models, nil).Client(t)
	for range 20 {
		w := &slowWriter{ResponseRecorder: httptest.NewRecorder()}
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-x-5.5","stream":true}`))
		Messages(timedOutClient{client, w}, logger(), Options{Timeout: time.Millisecond})(w, r)
		if out := w.Body.String(); !strings.Contains(out, "completion timed out") {
			t.Fatalf("stream:\n%s", out)
		}
	}
}

func TestResponses_BufferedAndCountTokens(t *testing.T) {
	srv := copilottest.NewServer(t, models, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages/count_tokens" {
			_, _ = io.WriteString(w, `{"input_tokens":11}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"r","output":[{"type":"custom_tool_call","name":"apply_patch","input":"x"}],
			"usage":{"input_tokens":20,"output_tokens":3,"input_tokens_details":{"cached_tokens":8}}}`)
	})
	client := srv.Client(t)
	w, record := serve(t, Responses(client, logger(), Options{}), "/v1/responses",
		`{"model":"gpt-x","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"ok"}]}`, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"apply_patch"`) || srv.LastRequest(t).Header.Get("X-Initiator") != "agent" ||
		strings.Join(record.ToolCalls, ",") != "apply_patch" || record.Usage == nil || record.Usage.InputTokens != 20 || record.Usage.CacheReadTokens != 8 {
		t.Fatalf("%d %s record %+v", w.Code, w.Body.String(), record)
	}

	w, _ = serve(t, CountTokens(client, logger()), "/v1/messages/count_tokens", `{"model":"claude-x-5-5","messages":[{"role":"user","content":"hi"}]}`, nil)
	if w.Code != 200 || w.Body.String() != `{"input_tokens":11}` || srv.LastRequest(t).Body["model"] != "claude-x-5.5" {
		t.Fatalf("count_tokens: %d %s", w.Code, w.Body.String())
	}
}

func TestInitiators(t *testing.T) {
	parse := func(s string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	for body, want := range map[string]string{
		`{"input":"hi"}`: "user",
		`{"input":[{"role":"user","content":"hi"}]}`:                                                         "user",
		`{"input":[{"role":"user","content":"hi"},{"type":"custom_tool_call_output","call_id":"c"}]}`:        "agent",
		`{"input":[{"type":"function_call_output","call_id":"c"},{"role":"developer","content":"note"}]}`:    "agent",
		`{"input":[{"type":"function_call_output","call_id":"c"},{"role":"user","content":"and now this"}]}`: "user",
	} {
		if got := responsesInitiator(parse(body)); got != want {
			t.Errorf("responses %s = %s, want %s", body, got, want)
		}
	}
	for body, want := range map[string]string{
		`{"messages":[{"role":"user","content":"hi"}]}`:                                                     "user",
		`{"messages":[{"role":"user","content":[{"type":"tool_result"}]},{"role":"system","content":"r"}]}`: "agent",
		`{"messages":[{"role":"user","content":[{"type":"tool_result"},{"type":"text","text":"also"}]}]}`:   "user",
		`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"prefill"}]}`:            "agent",
	} {
		if got := messagesInitiator(parse(body)); got != want {
			t.Errorf("messages %s = %s, want %s", body, got, want)
		}
	}
}

func TestRelay_EndsAtTerminalEvent(t *testing.T) {
	srv := copilottest.NewServer(t, models, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done() // Copilot keeps the connection open a little longer
	})
	start := time.Now()
	w, record := serve(t, Responses(srv.Client(t), logger(), Options{}), "/v1/responses", `{"model":"gpt-x","input":"hi","stream":true}`, nil)
	if w.Code != 200 || record.Outcome != observe.OutcomeSuccess || record.Usage == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("%d %s record %+v", w.Code, w.Body.String(), record)
	}
}

func TestResolveModelID_AnthropicSpellings(t *testing.T) {
	client := copilottest.NewServer(t, models, nil).Client(t)
	for _, id := range []string{"claude-x-5.5", "claude-x-5-5", "claude-x-5-5-20261201", "claude-x-5-5[1m]", "CLAUDE-X-5-5"} {
		m, listed, err := client.ResolveModelID(t.Context(), id)
		if err != nil || !listed || m.ID != "claude-x-5.5" {
			t.Fatalf("%s: %v %v %v", id, m.ID, listed, err)
		}
	}
	if _, listed, _ := client.ResolveModelID(t.Context(), "claude-y-5-5"); listed {
		t.Fatal("unknown model matched")
	}
}
