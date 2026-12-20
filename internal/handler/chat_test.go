package handler

import (
	"bytes"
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
	"github.com/olohmann/copilot-model-bridge/internal/oai"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

func silentLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func serve(t *testing.T, srv *copilottest.Server, opts Options, payload string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader([]byte(payload)))
	ChatCompletions(srv.Client(t), silentLogger(), opts).ServeHTTP(rec, req)
	return rec
}

// sseData returns the data payloads of an SSE body.
func sseData(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			out = append(out, data)
		}
	}
	return out
}

var toolAnswer = []string{
	`{"choices":[{"index":0,"delta":{"content":"Let me check."}}]}`,
	`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"lookup","arguments":"{\"q\""}}]}}]}`,
	`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}},{"index":1,"id":"call_b","type":"function","function":{"name":"other","arguments":"{}"}}]}}]}`,
	`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":5}}`,
	"[DONE]",
}

func TestChatCompletions_BufferedAssemblesStream(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, toolAnswer...)
	})
	rec := serve(t, srv, Options{}, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	var resp oai.ChatCompletionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	msg := resp.Choices[0].Message
	if msg.Content.Text != "Let me check." || *resp.Choices[0].FinishReason != "tool_calls" || len(msg.ToolCalls) != 2 ||
		msg.ToolCalls[0] != (oai.ToolCall{ID: "call_a", Type: "function", Function: oai.FunctionCall{Name: "lookup", Arguments: `{"q":1}`}}) ||
		msg.ToolCalls[1].ID != "call_b" || resp.Usage == nil || resp.Usage.TotalTokens != 17 {
		t.Fatalf("response = %s", rec.Body.String())
	}
}

func TestChatCompletions_StreamingUsageChunk(t *testing.T) {
	for _, include := range []bool{false, true} {
		srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
			copilottest.SSE(w, copilottest.ChatText("Hi", 9, 2)...)
		})
		payload := `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`
		if include {
			payload = `{"model":"m","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`
		}
		events := sseData(serve(t, srv, Options{}, payload).Body.String())
		finish := len(events) - 2 // the usage chunk, when requested, follows the finish chunk
		if include {
			finish--
		}
		if events[len(events)-1] != "[DONE]" || !strings.Contains(events[finish], `"finish_reason":"stop"`) {
			t.Fatalf("include=%t events: %v", include, events)
		}
		hasUsage := strings.Contains(strings.Join(events, ""), `"usage"`)
		if hasUsage != include || include && !strings.Contains(events[len(events)-2], `"choices":[],"usage":{"prompt_tokens":9`) {
			t.Fatalf("include=%t events: %v", include, events)
		}
	}
}

func TestChatCompletions_Failures(t *testing.T) {
	tests := []struct {
		name       string
		stream     bool
		respond    http.HandlerFunc
		status     int
		wantInBody string
	}{
		{
			name: "rejection before streaming keeps status", stream: true,
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.Error(w, http.StatusBadRequest, "invalid_reasoning_effort", "bad effort")
			},
			status: http.StatusBadRequest, wantInBody: `"code":"invalid_reasoning_effort"`,
		},
		{
			name: "failure after streaming started", stream: true,
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.SSE(w, `{"choices":[{"index":0,"delta":{"content":"par"}}]}`, `{"error":{"message":"upstream broke"}}`)
			},
			status: http.StatusOK, wantInBody: `"message":"upstream broke"`,
		},
		{
			name: "truncated buffered response",
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.SSE(w, `{"choices":[{"index":0,"delta":{"content":"par"}}]}`)
			},
			status: http.StatusBadGateway, wantInBody: "ended before",
		},
		{
			name: "timeout", stream: true,
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.SSE(w, `{"choices":[{"index":0,"delta":{"content":"slow"}}]}`)
				<-r.Context().Done()
			},
			status: http.StatusOK, wantInBody: `"code":"completion_timeout"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, tt.respond)
			payload := `{"model":"m","stream":` + map[bool]string{true: "true", false: "false"}[tt.stream] + `,"messages":[{"role":"user","content":"hi"}]}`
			rec := serve(t, srv, Options{CompletionTimeout: 200 * time.Millisecond}, payload)
			body := rec.Body.String()
			if rec.Code != tt.status || !strings.Contains(body, tt.wantInBody) || strings.Contains(body, `"finish_reason":"stop"`) {
				t.Fatalf("status %d body %s", rec.Code, body)
			}
			if tt.status == http.StatusOK && !strings.HasSuffix(body, "data: [DONE]\n\n") {
				t.Fatalf("stream not terminated: %s", body)
			}
		})
	}
}

func TestChatCompletions_RejectsBareToolResults(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached Copilot")
	})
	rec := serve(t, srv, Options{}, `{"model":"m","messages":[{"role":"tool","tool_call_id":"call_x","content":"42"}]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "full conversation history") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestModels_CatalogForOpenAIAndAnthropicClients(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{
		{ID: "vision-reasoner", Endpoints: []string{"/chat/completions", "/v1/messages"}, Efforts: []string{"low", "high"}, Vision: true},
		copilottest.ChatModel("plain"),
		{ID: "hidden", Endpoints: []string{"/responses"}, Hidden: true},
	}, nil)
	client := srv.Client(t)
	get := func(path string, header ...string) (int, oai.ModelListResponse, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		rec := httptest.NewRecorder()
		mux := http.NewServeMux()
		mux.HandleFunc("/v1/models", Models(client, silentLogger()))
		mux.HandleFunc("GET /v1/models/{id}", Model(client, silentLogger()))
		mux.ServeHTTP(rec, req)
		var resp oai.ModelListResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return rec.Code, resp, rec.Body.String()
	}

	_, list, body := get("/v1/models")
	if len(list.Data) != 2 || list.Object != "list" || list.HasMore || *list.FirstID != "vision-reasoner" || *list.LastID != "plain" {
		t.Fatalf("default list: %s", body)
	}
	m := list.Data[0]
	if m.Object != "model" || m.Type != "model" || m.Created == 0 || m.CreatedAt == "" || m.DisplayName != "VISION-REASONER" ||
		!m.SupportsVision || !m.SupportsFiles || m.API != "chat_completions" || *m.MaxOutputTokens != 100 || m.Status != "available" {
		t.Fatalf("model = %+v", m)
	}

	if _, all, _ := get("/v1/models?all=true"); len(all.Data) != 3 || all.Data[2].Status != "hidden" || all.Data[2].API != "responses" {
		t.Fatalf("all = %+v", all.Data)
	}
	if _, anth, _ := get("/v1/models", "anthropic-version", "2023-06-01"); len(anth.Data) != 1 || anth.Data[0].ID != "vision-reasoner" {
		t.Fatalf("anthropic list = %+v", anth.Data)
	}
	if code, _, body := get("/v1/models/hidden"); code != 200 || !strings.Contains(body, `"id":"hidden"`) {
		t.Fatalf("retrieve: %d %s", code, body)
	}
	if code, _, body := get("/v1/models/nope"); code != 404 || !strings.Contains(body, `"type":"not_found_error"`) || !strings.Contains(body, `"message"`) {
		t.Fatalf("retrieve unknown: %d %s", code, body)
	}
}

// failingWriter accepts the response headers and fails every body write, like
// a client that disconnected without the request context noticing yet.
type failingWriter struct{ header http.Header }

func (f *failingWriter) Header() http.Header       { return f.header }
func (f *failingWriter) WriteHeader(int)           {}
func (f *failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (f *failingWriter) Flush()                    {}

func TestChatCompletions_FailedClientWriteIsNotSuccess(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("write-fail-model")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("Hi", 1, 1)...)
	})
	client := srv.Client(t)
	counter := func(status string) float64 {
		return testutil.ToFloat64(metrics.ChatCompletionsTotal.WithLabelValues("write-fail-model", "true", status))
	}
	okBefore, errBefore := counter("success"), counter("error")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"write-fail-model","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	ChatCompletions(client, silentLogger(), Options{}).ServeHTTP(&failingWriter{header: http.Header{}}, req)
	if counter("success") != okBefore || counter("error") != errBefore+1 {
		t.Fatalf("success %v→%v, error %v→%v", okBefore, counter("success"), errBefore, counter("error"))
	}
}

func TestChatCompletions_ToolNameFragments(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_","arguments":""}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"{}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, "[DONE]")
	})
	rec := httptest.NewRecorder()
	recorder := observe.NewRecorder(10)
	h := observe.Middleware(recorder, map[string]string{"/v1/chat/completions": "openai"})(ChatCompletions(srv.Client(t), silentLogger(), Options{}))
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)))
	var resp oai.ChatCompletionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if name := resp.Choices[0].Message.ToolCalls[0].Function.Name; name != "get_weather" {
		t.Fatalf("assembled name = %q", name)
	}
	if calls := recorder.Recent(1)[0].ToolCalls; len(calls) != 1 || calls[0] != "get_weather" {
		t.Fatalf("recorded tool calls = %v, want one record per call", calls)
	}
}

func TestChatCompletions_UsageReportedTwiceIsMeteredOnce(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"choices":[{"index":0,"delta":{"content":"ok"}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
			`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`, "[DONE]")
	})
	recorder := observe.NewRecorder(10)
	h := observe.Middleware(recorder, map[string]string{"/v1/chat/completions": "openai"})(ChatCompletions(srv.Client(t), silentLogger(), Options{}))
	for _, stream := range []string{"true", "false"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"m","stream":`+stream+`,"messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":"x"}]}`)))
		rec := recorder.Recent(1)[0]
		if rec.Usage == nil || rec.Usage.InputTokens != 10 || rec.Usage.OutputTokens != 5 || !rec.ToolResume {
			t.Fatalf("stream=%s record = %+v usage %+v", stream, rec, rec.Usage)
		}
	}
}
