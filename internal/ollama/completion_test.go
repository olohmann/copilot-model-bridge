package ollama

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

func silentLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func ndjsonLines(t *testing.T, body string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		var v map[string]any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		lines = append(lines, v)
	}
	return lines
}

func serveOllama(t *testing.T, srv *copilottest.Server, path, body string, opts HandlerOptions) *httptest.ResponseRecorder {
	t.Helper()
	h := Chat(srv.Client(t), silentLogger(), opts)
	if path == "/api/generate" {
		h = Generate(srv.Client(t), silentLogger(), opts)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	return rec
}

func textServer(t *testing.T) *copilottest.Server {
	return copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("Hello", 12, 3)...)
	})
}

func TestChat_StreamingReportsUsage(t *testing.T) {
	rec := serveOllama(t, textServer(t), "/api/chat", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`, HandlerOptions{})
	lines := ndjsonLines(t, rec.Body.String())
	last := lines[len(lines)-1]
	if rec.Code != http.StatusOK || lines[0]["message"].(map[string]any)["content"] != "Hello" ||
		last["done"] != true || last["prompt_eval_count"] != float64(12) || last["eval_count"] != float64(3) {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestChat_ForwardsHistoryOptionsAndImages(t *testing.T) {
	srv := textServer(t)
	rec := serveOllama(t, srv, "/api/chat", `{"model":"m","stream":false,"format":"json",
		"options":{"temperature":0.1,"num_predict":64,"stop":["END"]},
		"messages":[{"role":"system","content":"terse"},{"role":"user","content":"look","images":["iVBORw0KGgo="]},
			{"role":"assistant","content":"ok"},{"role":"user","content":"again"}]}`, HandlerOptions{})
	var resp ChatResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Message.Content != "Hello" || resp.EvalCount != 3 {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	got, _ := json.Marshal(srv.LastRequest(t).Body)
	for _, want := range []string{
		`"temperature":0.1`, `"max_tokens":64`, `"stop":["END"]`, `"response_format":{"type":"json_object"}`,
		`{"content":"terse","role":"system"}`, `{"content":"ok","role":"assistant"}`,
		`"url":"data:image/png;base64,iVBORw0KGgo="`,
	} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("request lacks %s: %s", want, got)
		}
	}
}

func TestGenerate_SystemAndPrompt(t *testing.T) {
	srv := textServer(t)
	rec := serveOllama(t, srv, "/api/generate", `{"model":"m","stream":false,"system":"terse","prompt":"hi"}`, HandlerOptions{})
	var resp GenerateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Response != "Hello" || resp.PromptEvalCount != 12 {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	got, _ := json.Marshal(srv.LastRequest(t).Body["messages"])
	if string(got) != `[{"content":"terse","role":"system"},{"content":"hi","role":"user"}]` {
		t.Fatalf("messages = %s", got)
	}
}

func TestOllama_Failures(t *testing.T) {
	tests := []struct {
		name, path, body string
		respond          http.HandlerFunc
		status           int
		errLine          string
	}{
		{
			name: "rejection before output uses HTTP status", path: "/api/chat",
			body: `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.Error(w, http.StatusTooManyRequests, "rate_limited", "slow down")
			},
			status: http.StatusTooManyRequests,
		},
		{
			name: "failure after output ends stream", path: "/api/chat",
			body: `{"model":"m","messages":[{"role":"user","content":"hi"}]}`,
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.SSE(w, `{"choices":[{"index":0,"delta":{"content":"par"}}]}`, `{"error":{"message":"upstream broke"}}`)
			},
			status: http.StatusOK, errLine: "upstream broke",
		},
		{
			name: "buffered timeout", path: "/api/generate",
			body: `{"model":"m","prompt":"hi","stream":false}`,
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.SSE(w, `{"choices":[{"index":0,"delta":{"content":"slow"}}]}`)
				<-r.Context().Done()
			},
			status: http.StatusGatewayTimeout,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, tt.respond)
			rec := serveOllama(t, srv, tt.path, tt.body, HandlerOptions{CompletionTimeout: 200 * time.Millisecond})
			if rec.Code != tt.status || strings.Contains(rec.Body.String(), `"done":true`) {
				t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
			}
			if tt.errLine != "" {
				lines := ndjsonLines(t, rec.Body.String())
				if msg, _ := lines[len(lines)-1]["error"].(string); !strings.Contains(msg, tt.errLine) {
					t.Fatalf("last line = %v", lines[len(lines)-1])
				}
			}
		})
	}
}

type failingWriter struct{ header http.Header }

func (f *failingWriter) Header() http.Header       { return f.header }
func (f *failingWriter) WriteHeader(int)           {}
func (f *failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (f *failingWriter) Flush()                    {}

func TestChat_FailedClientWriteIsNotSuccess(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("ollama-write-fail")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("Hello", 1, 1)...)
	})
	counter := func(status string) float64 {
		return testutil.ToFloat64(metrics.ChatCompletionsTotal.WithLabelValues("ollama-write-fail", "true", status))
	}
	okBefore, errBefore := counter("success"), counter("error")
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"model":"ollama-write-fail","messages":[{"role":"user","content":"hi"}]}`))
	Chat(srv.Client(t), silentLogger(), HandlerOptions{}).ServeHTTP(&failingWriter{header: http.Header{}}, req)
	if counter("success") != okBefore || counter("error") != errBefore+1 {
		t.Fatalf("success %v→%v, error %v→%v", okBefore, counter("success"), errBefore, counter("error"))
	}
}

func TestOllama_EarlyFailureKeepsErrorType(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.Error(w, http.StatusTooManyRequests, "rate_limited", "slow down")
	})
	recorder := observe.NewRecorder(10)
	h := observe.Middleware(recorder, map[string]string{"/api/chat": "ollama"})(Chat(srv.Client(t), silentLogger(), HandlerOptions{}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi","images":["iVBORw0KGgo="]}]}`)))
	rec := recorder.Recent(1)[0]
	if rec.ErrorType != "rate_limited" || rec.Status != http.StatusTooManyRequests || rec.Attachments != 1 {
		t.Fatalf("record = %+v", rec)
	}
}

func TestChat_ToolsThinkAndSchema(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{
		{ID: "m", Endpoints: []string{"/chat/completions"}, Efforts: []string{"none", "low", "high"}},
	}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"choices":[{"index":0,"delta":{"reasoning_text":"pondering"}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_x","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Paris\"}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, "[DONE]")
	})
	body := `{"model":"m","think":"high","format":{"type":"object","properties":{"a":{"type":"string"}}},
		"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}],
		"messages":[{"role":"user","content":"weather?"},
			{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Rome"}}}]},
			{"role":"tool","tool_name":"get_weather","content":"sunny"},
			{"role":"user","content":"and Paris?"}]}`
	for _, stream := range []bool{false, true} {
		b := body
		if !stream {
			b = strings.Replace(body, `"model":"m"`, `"model":"m","stream":false`, 1)
		}
		rec := serveOllama(t, srv, "/api/chat", b, HandlerOptions{})
		if rec.Code != http.StatusOK {
			t.Fatalf("stream=%t: %d %s", stream, rec.Code, rec.Body.String())
		}
		out := rec.Body.String()
		for _, want := range []string{`"thinking":"pondering"`, `"tool_calls":[{"id":"call_x","function":{"index":0,"name":"get_weather","arguments":{"city":"Paris"}}}]`} {
			if !strings.Contains(out, want) {
				t.Fatalf("stream=%t: response lacks %s: %s", stream, want, out)
			}
		}
	}
	got, _ := json.Marshal(srv.LastRequest(t).Body)
	for _, want := range []string{
		`"reasoning_effort":"high"`,
		`"response_format":{"json_schema":{"name":"response","schema":{"properties":{"a":{"type":"string"}},"type":"object"}},"type":"json_schema"}`,
		`"tool_calls":[{"function":{"arguments":"{\"city\":\"Rome\"}","name":"get_weather"},"id":"call_1_0","type":"function"}]`,
		`{"content":"sunny","role":"tool","tool_call_id":"call_1_0"}`,
		`"tools":[{"function":{"name":"get_weather","parameters":{"type":"object"}},"type":"function"}]`,
	} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("upstream request lacks %s:\n%s", want, got)
		}
	}
}

func TestChat_ThinkValidation(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("plain")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("ok", 1, 1)...)
	})
	rec := serveOllama(t, srv, "/api/chat", `{"model":"plain","think":true,"messages":[{"role":"user","content":"hi"}]}`, HandlerOptions{})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "does not support thinking") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	rec = serveOllama(t, srv, "/api/chat", `{"model":"plain","think":false,"messages":[{"role":"user","content":"hi"}]}`, HandlerOptions{})
	if rec.Code != http.StatusOK {
		t.Fatalf("think:false on a non-reasoning model: %d %s", rec.Code, rec.Body.String())
	}
	rec = serveOllama(t, srv, "/api/chat", `{"model":"plain","messages":[{"role":"tool","content":"x"}]}`, HandlerOptions{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unmatched tool result: %d %s", rec.Code, rec.Body.String())
	}
}

func TestShowAndTags(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{
		{ID: "m", Endpoints: []string{"/chat/completions"}, Efforts: []string{"low"}, Vision: true},
	}, nil)
	client := srv.Client(t)
	rec := httptest.NewRecorder()
	Show(client, silentLogger()).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/show", strings.NewReader(`{"model":"m"}`)))
	var show ShowResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &show); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if strings.Join(show.Capabilities, ",") != "completion,tools,vision,thinking" || show.ModelInfo["test.context_length"] != float64(1000) || show.Details.Family != "test" {
		t.Fatalf("show = %+v", show)
	}
	rec = httptest.NewRecorder()
	Show(client, silentLogger()).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/show", strings.NewReader(`{"model":"nope"}`)))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not found") {
		t.Fatalf("unknown: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	Tags(client, silentLogger()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/tags", nil))
	if !strings.Contains(rec.Body.String(), `"family":"test"`) {
		t.Fatalf("tags: %s", rec.Body.String())
	}
}
