package copilot_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
)

func body(t *testing.T, s string) map[string]json.RawMessage {
	t.Helper()
	var b map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func collect(t *testing.T, s *copilot.Stream) []copilot.Chunk {
	t.Helper()
	defer s.Close()
	var chunks []copilot.Chunk
	for {
		c, err := s.Recv()
		if errors.Is(err, io.EOF) {
			return chunks
		}
		if err != nil {
			t.Fatalf("Recv: %v", err)
		}
		chunks = append(chunks, c)
	}
}

func TestChatCompletion_ChatRouteForwardsNatively(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("chat-model")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":""}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":1}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4}},`+
				`"copilot_usage":{"token_details":[{"token_type":"input","token_count":4},{"token_type":"cache_read","token_count":4},{"token_type":"cache_write","token_count":2}],"total_nano_aiu":1500}}`,
			"[DONE]")
	})
	stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t,
		`{"model":"chat-model","messages":[{"role":"user","content":"hi"}],"temperature":0.2,"tool_choice":"auto","x_extension":{"a":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	chunks := collect(t, stream)

	req := srv.LastRequest(t)
	if req.Path != "/chat/completions" || req.Body["stream"] != true || req.Body["temperature"] != 0.2 ||
		req.Body["tool_choice"] != "auto" || req.Body["x_extension"] == nil {
		t.Fatalf("request not forwarded natively: %+v", req)
	}
	if opts, _ := req.Body["stream_options"].(map[string]any); opts["include_usage"] != true {
		t.Fatalf("usage not requested upstream: %v", req.Body)
	}
	want := []copilot.Chunk{
		{ToolCalls: []copilot.ToolCallDelta{{Index: 0, ID: "call_1", Name: "lookup"}}},
		{ToolCalls: []copilot.ToolCallDelta{{Index: 0, Arguments: `{"q":1}`}}},
		{FinishReason: "tool_calls", Usage: &copilot.Usage{InputTokens: 10, OutputTokens: 3, CacheReadTokens: 4, CacheWriteTokens: 2, NanoAIU: 1500}},
	}
	if !reflect.DeepEqual(chunks, want) {
		t.Fatalf("chunks = %+v", chunks)
	}
}

func TestChatCompletion_ResponsesRoute(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ResponsesModel("resp-model")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"type":"response.created","response":{}}`,
			`{"type":"response.output_text.delta","output_index":0,"delta":"Checking"}`,
			`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call_9","name":"lookup","arguments":""}}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"opaque-1","delta":"{\"q\":"}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"item_id":"opaque-2","delta":"2}"}`,
			`{"type":"response.completed","copilot_usage":{"total_nano_aiu":900},"response":{"usage":{"input_tokens":20,"output_tokens":7,"input_tokens_details":{"cached_tokens":5,"cache_write_tokens":1},"output_tokens_details":{"reasoning_tokens":2}}}}`)
	})
	stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t, `{
		"model":"resp-model","reasoning_effort":"low","max_tokens":99,
		"messages":[
			{"role":"system","content":"Be brief."},
			{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]},
			{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"result"}],
		"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],
		"tool_choice":{"type":"function","function":{"name":"lookup"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	chunks := collect(t, stream)

	req := srv.LastRequest(t)
	got, _ := json.Marshal(req.Body)
	for _, want := range []string{
		`"reasoning":{"effort":"low"}`, `"max_output_tokens":99`, `"store":false`, // no summary: catalog lists no levels
		`{"content":[{"text":"Be brief.","type":"input_text"}],"role":"system","type":"message"}`,
		`{"detail":"auto","image_url":"data:image/png;base64,AAAA","type":"input_image"}`,
		`{"arguments":"{}","call_id":"call_1","name":"lookup","type":"function_call"}`,
		`{"call_id":"call_1","output":"result","type":"function_call_output"}`,
		`"tools":[{"name":"lookup","parameters":{"type":"object"},"type":"function"}]`,
		`"tool_choice":{"name":"lookup","type":"function"}`,
	} {
		if req.Path != "/responses" || !strings.Contains(string(got), want) {
			t.Fatalf("%s request lacks %s:\n%s", req.Path, want, got)
		}
	}
	want := []copilot.Chunk{
		{Content: "Checking"},
		{ToolCalls: []copilot.ToolCallDelta{{Index: 0, ID: "call_9", Name: "lookup"}}},
		{ToolCalls: []copilot.ToolCallDelta{{Index: 0, Arguments: `{"q":`}}},
		{ToolCalls: []copilot.ToolCallDelta{{Index: 0, Arguments: `2}`}}},
		{FinishReason: "tool_calls", Usage: &copilot.Usage{InputTokens: 20, OutputTokens: 7, CacheReadTokens: 5, CacheWriteTokens: 1, ReasoningTokens: 2, NanoAIU: 900}},
	}
	if !reflect.DeepEqual(chunks, want) {
		t.Fatalf("chunks = %+v", chunks)
	}
}

func TestChatCompletion_FilesUseMessagesAPI(t *testing.T) {
	model := copilottest.Model{ID: "claude-like", Endpoints: []string{"/chat/completions", "/v1/messages"}}
	srv := copilottest.NewServer(t, []copilottest.Model{model}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":30,"cache_read_input_tokens":10,"cache_creation_input_tokens":5,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Code: 42"}}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9,"output_tokens_details":{"thinking_tokens":3}},"copilot_usage":{"total_nano_aiu":700}}`,
			`{"type":"message_stop"}`)
	})
	stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t, `{
		"model":"claude-like","reasoning_effort":"high","stop":"END",
		"messages":[
			{"role":"system","content":"Be brief."},
			{"role":"user","content":[{"type":"text","text":"read"},
				{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg==","filename":"a.pdf"}},
				{"type":"file","file":{"file_data":"data:text/plain;base64,aGVsbG8=","filename":"b.txt"}}]}],
		"tools":[{"type":"function","function":{"name":"lookup","strict":true}}],"parallel_tool_calls":false}`))
	if err != nil {
		t.Fatal(err)
	}
	chunks := collect(t, stream)

	req := srv.LastRequest(t)
	got, _ := json.Marshal(req.Body)
	for _, want := range []string{
		`"system":"Be brief."`, `"output_config":{"effort":"high"}`, `"stop_sequences":["END"]`, `"max_tokens":100`,
		`{"source":{"data":"JVBERg==","media_type":"application/pdf","type":"base64"},"title":"a.pdf","type":"document"}`,
		`{"text":"\u003cfile name=\"b.txt\"\u003e\nhello\n\u003c/file\u003e","type":"text"}`,
		`"tools":[{"input_schema":{"type":"object"},"name":"lookup","strict":true}]`,
		`"tool_choice":{"disable_parallel_tool_use":true,"type":"auto"}`,
	} {
		if req.Path != "/v1/messages" || !strings.Contains(string(got), want) {
			t.Fatalf("%s request lacks %s:\n%s", req.Path, want, got)
		}
	}
	var content, callID string
	for _, c := range chunks {
		content += c.Content
		for _, tc := range c.ToolCalls {
			callID += tc.ID
		}
	}
	last := chunks[len(chunks)-1]
	if content != "Code: 42" || callID != "toolu_1" || last.FinishReason != "tool_calls" ||
		*last.Usage != (copilot.Usage{InputTokens: 45, OutputTokens: 9, CacheReadTokens: 10, CacheWriteTokens: 5, ReasoningTokens: 3, NanoAIU: 700}) {
		t.Fatalf("chunks = %+v", chunks)
	}
}

func TestChatCompletion_Errors(t *testing.T) {
	models := []copilottest.Model{copilottest.ChatModel("chat-model"), copilottest.ResponsesModel("resp-model")}
	tests := []struct {
		name, body string
		respond    http.HandlerFunc
		status     int
		code       string
	}{
		{
			name: "upstream rejection keeps status and code",
			body: `{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`,
			respond: func(w http.ResponseWriter, r *http.Request) {
				copilottest.Error(w, http.StatusTooManyRequests, "rate_limited", "slow down")
			},
			status: http.StatusTooManyRequests, code: "rate_limited",
		},
		{
			name:   "option without Responses equivalent",
			body:   `{"model":"resp-model","presence_penalty":0.5,"messages":[{"role":"user","content":"hi"}]}`,
			status: http.StatusBadRequest,
		},
		{
			name:   "more than one choice",
			body:   `{"model":"chat-model","n":2,"messages":[{"role":"user","content":"hi"}]}`,
			status: http.StatusBadRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			srv := copilottest.NewServer(t, models, func(w http.ResponseWriter, r *http.Request) {
				called = true
				tt.respond(w, r)
			})
			_, err := srv.Client(t).ChatCompletion(context.Background(), body(t, tt.body))
			e, ok := copilot.AsError(err)
			if !ok || e.Status != tt.status || e.Code != tt.code {
				t.Fatalf("err = %v", err)
			}
			if tt.respond == nil && called {
				t.Fatal("rejected request reached Copilot")
			}
		})
	}
}

func TestStream_FailuresAreErrors(t *testing.T) {
	for name, payloads := range map[string][]string{
		"truncated":                  {`{"choices":[{"index":0,"delta":{"content":"par"}}]}`},
		"done marker without finish": {`{"choices":[{"index":0,"delta":{"content":"par"}}]}`, "[DONE]"},
		"error event":                {`{"choices":[{"index":0,"delta":{"content":"par"}}]}`, `{"error":{"message":"boom","code":"upstream"}}`},
		"invalid stream":             {`not json`},
	} {
		t.Run(name, func(t *testing.T) {
			srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
				copilottest.SSE(w, payloads...)
			})
			stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t, `{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			for {
				_, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					t.Fatal("failed stream ended successfully")
				}
				if err != nil {
					if _, ok := copilot.AsError(err); !ok {
						t.Fatalf("err = %T %v", err, err)
					}
					return
				}
			}
		})
	}
}

func TestListModelsAndHealth(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{{ID: "m", Endpoints: []string{"/chat/completions"}, Efforts: []string{"low", "high"}, Vision: true}}, nil)
	c := srv.Client(t)
	models, err := c.ListModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "m" || !models[0].Vision ||
		!reflect.DeepEqual(models[0].ReasoningEfforts, []string{"low", "high"}) || *models[0].ContextWindow != 1000 {
		t.Fatalf("models = %+v, %v", models, err)
	}
	h := c.Health(context.Background(), false)
	q := h.Quota["premium_interactions"]
	if !h.Authenticated || h.Login != "test-user" || h.ModelCount != 1 || q.Entitlement != 300 || q.Used != 100 {
		t.Fatalf("health = %+v", h)
	}
}

func TestChatCompletion_InitiatorHeader(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ChatModel("m")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("ok", 1, 1)...)
	})
	c := srv.Client(t)
	for last, want := range map[string]string{
		`{"role":"user","content":"hi"}`:                         "user",
		`{"role":"tool","tool_call_id":"call_1","content":"42"}`: "agent",
	} {
		stream, err := c.ChatCompletion(context.Background(), body(t, `{"model":"m","messages":[
			{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},`+last+`]}`))
		if err != nil {
			t.Fatal(err)
		}
		collect(t, stream)
		if got := srv.LastRequest(t).Header.Get("X-Initiator"); got != want {
			t.Errorf("last message %s: X-Initiator = %q, want %q", last, got, want)
		}
	}
}

func TestChatCompletion_MessagesPartialUsageKeepsCacheCounts(t *testing.T) {
	model := copilottest.Model{ID: "claude-like", Endpoints: []string{"/v1/messages"}}
	srv := copilottest.NewServer(t, []copilottest.Model{model}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":1000,"output_tokens":1}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"output_tokens":50}}`,
			`{"type":"message_stop"}`)
	})
	stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t,
		`{"model":"claude-like","messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg=="}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	chunks := collect(t, stream)
	if u := chunks[len(chunks)-1].Usage; u == nil || *u != (copilot.Usage{InputTokens: 1010, CacheReadTokens: 1000, OutputTokens: 50}) {
		t.Fatalf("usage = %+v", u)
	}
}

func TestStream_FailureKeepsReportedUsage(t *testing.T) {
	models := []copilottest.Model{
		{ID: "claude-like", Endpoints: []string{"/v1/messages"}},
		copilottest.ResponsesModel("resp-model"),
	}
	tests := map[string][]string{
		"claude-like": {
			`{"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":1}}}`,
			`{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`,
		},
		"resp-model": {
			`{"type":"response.failed","copilot_usage":{"total_nano_aiu":50},"response":{"usage":{"input_tokens":30,"output_tokens":4},"error":{"message":"boom","code":"server_error"}}}`,
		},
	}
	for model, payloads := range tests {
		t.Run(model, func(t *testing.T) {
			srv := copilottest.NewServer(t, models, func(w http.ResponseWriter, r *http.Request) { copilottest.SSE(w, payloads...) })
			stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t,
				`{"model":"`+model+`","messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg=="}}]}]}`))
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			var usage *copilot.Usage
			for {
				chunk, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					t.Fatal("failure not reported")
				}
				if err != nil {
					break
				}
				if chunk.Usage != nil {
					usage = chunk.Usage
				}
			}
			if usage == nil || usage.InputTokens == 0 {
				t.Fatalf("usage not delivered before the failure: %+v", usage)
			}
		})
	}
}

func TestChatCompletion_MessagesParameterlessToolCall(t *testing.T) {
	model := copilottest.Model{ID: "claude-like", Endpoints: []string{"/v1/messages"}}
	srv := copilottest.NewServer(t, []copilottest.Model{model}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":5,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"now","input":{}}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":""}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":4}}`,
			`{"type":"message_stop"}`)
	})
	stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t,
		`{"model":"claude-like","messages":[{"role":"user","content":[{"type":"text","text":""},{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg=="}}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	args := ""
	for _, c := range collect(t, stream) {
		for _, tc := range c.ToolCalls {
			args += tc.Arguments
		}
	}
	if args != "{}" {
		t.Fatalf("arguments = %q, want {}", args)
	}
	if got, _ := json.Marshal(srv.LastRequest(t).Body["messages"]); strings.Contains(string(got), `"text":""`) {
		t.Fatalf("empty text block forwarded: %s", got)
	}
}

func TestChatCompletion_ResponsesRejectsFileID(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ResponsesModel("resp-model")}, func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached Copilot")
	})
	_, err := srv.Client(t).ChatCompletion(context.Background(), body(t,
		`{"model":"resp-model","messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file-abc"}}]}]}`))
	if e, ok := copilot.AsError(err); !ok || e.Status != http.StatusBadRequest || !strings.Contains(e.Message, "file_id is not supported") {
		t.Fatalf("err = %v", err)
	}
}

func TestChatCompletion_ResponsesNestedErrorEvent(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{copilottest.ResponsesModel("resp-model")}, func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, `{"type":"error","error":{"message":"rate limit exceeded","type":"rate_limit_error","code":"rate_limited"}}`)
	})
	stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t, `{"model":"resp-model","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	_, err = stream.Recv()
	if e, ok := copilot.AsError(err); !ok || e.Code != "rate_limited" || e.Message != "rate limit exceeded" {
		t.Fatalf("err = %v", err)
	}
}

func TestChatCompletion_MessagesInterruptedKeepsUsageAndCost(t *testing.T) {
	model := copilottest.Model{ID: "claude-like", Endpoints: []string{"/v1/messages"}}
	for name, tail := range map[string][]string{
		"truncated":         nil,
		"error after delta": {`{"type":"message_delta","delta":{},"usage":{"output_tokens":7},"copilot_usage":{"total_nano_aiu":500}}`, `{"type":"error","error":{"message":"overloaded"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			srv := copilottest.NewServer(t, []copilottest.Model{model}, func(w http.ResponseWriter, r *http.Request) {
				copilottest.SSE(w, append([]string{`{"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":1}}}`}, tail...)...)
			})
			stream, err := srv.Client(t).ChatCompletion(context.Background(), body(t,
				`{"model":"claude-like","messages":[{"role":"user","content":[{"type":"file","file":{"file_data":"data:application/pdf;base64,JVBERg=="}}]}]}`))
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			var last *copilot.Usage
			for {
				chunk, err := stream.Recv()
				if err != nil {
					break
				}
				if chunk.Usage != nil {
					last = chunk.Usage
				}
			}
			if last == nil || last.InputTokens != 100 {
				t.Fatalf("usage lost: %+v", last)
			}
			if tail != nil && (last.OutputTokens != 7 || last.NanoAIU != 500) {
				t.Fatalf("later usage or cost overwritten: %+v", last)
			}
		})
	}
}

func TestCatalog_StatusAndChanges(t *testing.T) {
	srv := copilottest.NewServer(t, []copilottest.Model{
		copilottest.ChatModel("a"),
		{ID: "hidden", Endpoints: []string{"/responses"}, Hidden: true},
		{ID: "off", Endpoints: []string{"/chat/completions"}, Disabled: true},
	}, nil)
	c := srv.Client(t)
	ctx := context.Background()
	visible, _ := c.ListModels(ctx)
	all, _ := c.ListAllModels(ctx)
	if len(visible) != 1 || visible[0].ID != "a" || len(all) != 3 || len(c.ModelChanges()) != 0 {
		t.Fatalf("visible %v, all %v, changes %v", visible, all, c.ModelChanges())
	}
	status := map[string]copilot.ModelStatus{}
	for _, m := range all {
		status[m.ID] = m.Status
		if m.FirstSeen.IsZero() {
			t.Errorf("%s has no first-seen time", m.ID)
		}
	}
	if status["hidden"] != copilot.StatusHidden || status["off"] != copilot.StatusDisabled || all[1].API() != "responses" {
		t.Fatalf("status = %v", status)
	}

	// A hidden model is still routed by its catalog entry.
	if _, listed, _ := c.LookupModel(ctx, "hidden"); !listed {
		t.Fatal("hidden model not found for routing")
	}

	srv.SetModels([]copilottest.Model{copilottest.ChatModel("a"), copilottest.ChatModel("new"), {ID: "off", Endpoints: []string{"/chat/completions"}}})
	if err := c.RefreshModels(ctx); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, ch := range c.ModelChanges() {
		got[ch.Model] = ch.Change
	}
	want := map[string]string{"new": "added", "hidden": "removed", "off": "status"}
	if len(got) != 3 || got["new"] != want["new"] || got["hidden"] != want["hidden"] || got["off"] != want["off"] {
		t.Fatalf("changes = %v", got)
	}
}

func TestChatCompletion_JSONSchemaUsesEnforcingAPI(t *testing.T) {
	const format = `"response_format":{"type":"json_schema","json_schema":{"name":"r","schema":{"type":"object",
		"properties":{"a":{"type":"object","properties":{"properties":{"type":"string"}}},"b":{"type":"array","items":{"type":"object"}}},
		"$defs":{"d":{"anyOf":[{"type":"object","additionalProperties":true},{"type":"string"}]}}}}}`
	cases := []struct {
		model copilottest.Model
		path  string
		want  string
	}{
		{copilottest.Model{ID: "claude", Endpoints: []string{"/chat/completions", "/v1/messages"}}, "/v1/messages",
			`"output_config":{"format":{"schema":{"$defs":{"d":{"anyOf":[{"additionalProperties":true,"type":"object"},{"type":"string"}]}},"additionalProperties":false,` +
				`"properties":{"a":{"additionalProperties":false,"properties":{"properties":{"type":"string"}},"type":"object"},"b":{"items":{"additionalProperties":false,"type":"object"},"type":"array"}},"type":"object"},"type":"json_schema"}}`},
		{copilottest.Model{ID: "mai", Endpoints: []string{"/chat/completions", "/responses"}}, "/responses", `"strict":false`},
		{copilottest.ChatModel("chat"), "/chat/completions", `"response_format":{"json_schema"`},
	}
	for _, tc := range cases {
		srv := copilottest.NewServer(t, []copilottest.Model{tc.model}, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTeapot)
		})
		_, _ = srv.Client(t).ChatCompletion(context.Background(), body(t, `{"model":"`+tc.model.ID+`",`+format+`,"messages":[{"role":"user","content":"hi"}]}`))
		req := srv.LastRequest(t)
		got, _ := json.Marshal(req.Body)
		if req.Path != tc.path || !strings.Contains(string(got), tc.want) {
			t.Fatalf("%s: %s request lacks %s:\n%s", tc.model.ID, req.Path, tc.want, got)
		}
	}

	srv := copilottest.NewServer(t, []copilottest.Model{{ID: "gem", Endpoints: []string{"/chat/completions"}, NoSchema: true}}, nil)
	_, err := srv.Client(t).ChatCompletion(context.Background(), body(t, `{"model":"gem",`+format+`,"messages":[{"role":"user","content":"hi"}]}`))
	if e, ok := copilot.AsError(err); !ok || e.Status != http.StatusBadRequest || !strings.Contains(e.Message, "structured outputs") {
		t.Fatalf("err = %v", err)
	}
}
