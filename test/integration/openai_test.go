package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
)

type chatCompletion struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Role             string  `json:"role"`
			Content          *string `json:"content"`
			ReasoningContent *string `json:"reasoning_content"`
			ToolCalls        []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

type chatChunk struct {
	Object  string `json:"object"`
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Role             string `json:"role"`
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string  `json:"message"`
		Type    string  `json:"type"`
		Code    *string `json:"code"`
	} `json:"error"`
}

// chunks decodes an OpenAI stream, which must end with [DONE].
func chunks(t *testing.T, resp *http.Response) []chatChunk {
	t.Helper()
	events := readSSE(t, resp)
	if len(events) == 0 || events[len(events)-1].data != "[DONE]" {
		t.Fatalf("stream does not end with [DONE]: %+v", events)
	}
	var out []chatChunk
	for _, ev := range events[:len(events)-1] {
		var c chatChunk
		if err := json.Unmarshal([]byte(ev.data), &c); err != nil {
			t.Fatalf("chunk %q: %v", ev.data, err)
		}
		out = append(out, c)
	}
	return out
}

func TestOpenAI_ChatNonStreaming(t *testing.T) {
	e := newEnv(t)
	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","messages":[{"role":"system","content":"Be brief."},{"role":"user","content":"Hi"}],"temperature":0.2}`), 200, &c)

	if c.Object != "chat.completion" || c.Model != "gpt-chat" || !strings.HasPrefix(c.ID, "chatcmpl-") || len(c.Choices) != 1 {
		t.Fatalf("response = %+v", c)
	}
	ch := c.Choices[0]
	if ch.Message.Role != "assistant" || ch.Message.Content == nil || *ch.Message.Content != "Hello from chat" || ch.FinishReason != "stop" {
		t.Fatalf("choice = %+v", ch)
	}
	if c.Usage == nil || c.Usage.PromptTokens != 11 || c.Usage.CompletionTokens != 3 || c.Usage.TotalTokens != 14 {
		t.Fatalf("usage = %+v", c.Usage)
	}

	// Forwarded natively: same messages and options, always streamed upstream.
	up := e.lastUpstream()
	if up.Path != "/chat/completions" || up.Body["model"] != "gpt-chat" || up.Body["stream"] != true || up.Body["temperature"] != 0.2 ||
		up.Header.Get("X-Initiator") != "user" || up.Header.Get("User-Agent") != "copilot-model-bridge/it" {
		t.Fatalf("upstream = %s %v %v", up.Path, up.Body, up.Header)
	}
	if opts, _ := up.Body["stream_options"].(map[string]any); opts["include_usage"] != true {
		t.Fatalf("stream_options = %v", up.Body["stream_options"])
	}
	if msgs, _ := up.Body["messages"].([]any); len(msgs) != 2 {
		t.Fatalf("messages = %v", up.Body["messages"])
	}

	rec := e.records(1)[0]
	if rec.API != "openai" || rec.Model != "gpt-chat" || rec.Stream || rec.Status != 200 || rec.Usage == nil || rec.Usage.InputTokens != 11 {
		t.Fatalf("activity record = %+v", rec)
	}
}

func TestOpenAI_ChatStreaming(t *testing.T) {
	e := newEnv(t)
	got := chunks(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"Hi"}]}`))

	var text strings.Builder
	var finish string
	var usageChunks int
	for i, c := range got {
		if c.Object != "chat.completion.chunk" || c.Model != "gpt-chat" {
			t.Fatalf("chunk %d = %+v", i, c)
		}
		if c.Usage != nil {
			usageChunks++
			if len(c.Choices) != 0 || c.Usage.PromptTokens != 11 || c.Usage.CompletionTokens != 3 {
				t.Fatalf("usage chunk = %+v", c)
			}
			continue
		}
		for _, ch := range c.Choices {
			text.WriteString(ch.Delta.Content)
			if ch.FinishReason != nil {
				finish = *ch.FinishReason
			}
		}
	}
	if got[0].Choices[0].Delta.Role != "assistant" || text.String() != "Hello from chat" || finish != "stop" || usageChunks != 1 {
		t.Fatalf("stream text %q finish %q usage chunks %d: %+v", text.String(), finish, usageChunks, got)
	}
	// Without include_usage the client gets no usage chunk.
	for _, c := range chunks(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","stream":true,"messages":[{"role":"user","content":"Hi"}]}`)) {
		if c.Usage != nil {
			t.Fatalf("unrequested usage chunk %+v", c)
		}
	}
	if rec := e.records(2)[1]; rec.API != "openai" || !rec.Stream || rec.FirstTokenMs == nil {
		t.Fatalf("activity record = %+v", rec)
	}
}

func TestOpenAI_DefaultModel(t *testing.T) {
	e := newEnv(t)
	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", `{"messages":[{"role":"user","content":"Hi"}]}`), 200, &c)
	if up := e.lastUpstream(); up.Body["model"] != "gpt-chat" || c.Model != "gpt-chat" {
		t.Fatalf("model: upstream %v, response %q", up.Body["model"], c.Model)
	}
}

func TestOpenAI_ToolRoundTrip(t *testing.T) {
	e := newEnv(t)
	tools := `[{"type":"function","function":{"name":"get_weather","description":"Weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]`
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, chatToolCall("call_1", "get_weather", `{"city":"Berlin"}`)...)
	})

	// Buffered: fragments are assembled into one call.
	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","tools":`+tools+`,"messages":[{"role":"user","content":"Weather in Berlin?"}]}`), 200, &c)
	ch := c.Choices[0]
	if ch.FinishReason != "tool_calls" || len(ch.Message.ToolCalls) != 1 || ch.Message.ToolCalls[0].ID != "call_1" ||
		ch.Message.ToolCalls[0].Type != "function" || ch.Message.ToolCalls[0].Function.Name != "get_weather" ||
		ch.Message.ToolCalls[0].Function.Arguments != `{"city":"Berlin"}` {
		t.Fatalf("tool call = %+v", ch)
	}
	if up := e.lastUpstream(); up.Header.Get("X-Initiator") != "user" || up.Body["tools"] == nil {
		t.Fatalf("first upstream = %v %v", up.Header, up.Body)
	}

	// Streaming: the client receives the fragments with a stable index.
	var args strings.Builder
	var name, finish string
	for _, k := range chunks(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","stream":true,"tools":`+tools+`,"messages":[{"role":"user","content":"Weather in Berlin?"}]}`)) {
		for _, ch := range k.Choices {
			for _, tc := range ch.Delta.ToolCalls {
				if tc.Index != 0 {
					t.Fatalf("tool call index %d", tc.Index)
				}
				name += tc.Function.Name
				args.WriteString(tc.Function.Arguments)
			}
			if ch.FinishReason != nil {
				finish = *ch.FinishReason
			}
		}
	}
	if name != "get_weather" || args.String() != `{"city":"Berlin"}` || finish != "tool_calls" {
		t.Fatalf("streamed tool call %q %q %q", name, args.String(), finish)
	}
	e.upstreamRequests()

	// The client sends the whole conversation back with the tool result: an
	// agent continuation, which Copilot does not bill as a new prompt.
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("It is sunny in Berlin.", 40, 6)...)
	})
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","tools":`+tools+`,"messages":[
		{"role":"user","content":"Weather in Berlin?"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Berlin\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"sunny"}]}`), 200, &c)
	if *c.Choices[0].Message.Content != "It is sunny in Berlin." {
		t.Fatalf("final answer = %+v", c.Choices[0])
	}
	up := e.lastUpstream()
	msgs, _ := up.Body["messages"].([]any)
	if up.Header.Get("X-Initiator") != "agent" || len(msgs) != 3 {
		t.Fatalf("continuation upstream = %v %v", up.Header.Get("X-Initiator"), up.Body["messages"])
	}
	if last, _ := msgs[2].(map[string]any); last["role"] != "tool" || last["tool_call_id"] != "call_1" {
		t.Fatalf("tool result = %v", msgs[2])
	}
	if rec := e.records(3)[0]; !rec.ToolResume {
		t.Fatalf("continuation not recorded as tool resume: %+v", rec)
	}
	if rec := e.records(3)[2]; strings.Join(rec.ToolCalls, ",") != "get_weather" {
		t.Fatalf("tool call not recorded: %+v", rec)
	}
}

func TestOpenAI_ResponsesOnlyModelIsTranslated(t *testing.T) {
	e := newEnv(t)
	e.upstream("/responses", func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, sse("response.reasoning_summary_text.delta", `{"type":"response.reasoning_summary_text.delta","delta":"Thinking."}`)+
			responsesText("Hello from responses", 12, 4))
	})
	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-resp","reasoning_effort":"high","messages":[{"role":"system","content":"Sys"},{"role":"user","content":"Hi"}]}`), 200, &c)
	m := c.Choices[0].Message
	if *m.Content != "Hello from responses" || m.ReasoningContent == nil || *m.ReasoningContent != "Thinking." || c.Usage.PromptTokens != 12 || c.Usage.CompletionTokens != 4 {
		t.Fatalf("response = %+v usage %+v", m, c.Usage)
	}
	up := e.lastUpstream()
	if up.Path != "/responses" || up.Body["model"] != "gpt-resp" || up.Body["stream"] != true || up.Body["messages"] != nil || up.Body["input"] == nil {
		t.Fatalf("upstream = %s %v", up.Path, up.Body)
	}
	if r, _ := up.Body["reasoning"].(map[string]any); r["effort"] != "high" {
		t.Fatalf("reasoning = %v", up.Body["reasoning"])
	}
}

func TestOpenAI_StructuredOutput(t *testing.T) {
	e := newEnv(t)
	schema := `{"type":"json_schema","json_schema":{"name":"city","schema":{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}}`

	// Claude: sent to the Messages API, which enforces the (closed) schema.
	e.upstream("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, messagesText(`{"name":"Berlin"}`, 10, 5))
	})
	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", `{"model":"claude-test-5.5","response_format":`+schema+`,"messages":[{"role":"user","content":"A city"}]}`), 200, &c)
	if *c.Choices[0].Message.Content != `{"name":"Berlin"}` {
		t.Fatalf("content = %q", *c.Choices[0].Message.Content)
	}
	up := e.lastUpstream()
	format := up.Body["output_config"].(map[string]any)["format"].(map[string]any)
	if up.Path != "/v1/messages" || format["type"] != "json_schema" || format["schema"].(map[string]any)["additionalProperties"] != false {
		t.Fatalf("upstream = %s %v", up.Path, up.Body)
	}

	// A model without structured outputs is rejected instead of answering
	// free text.
	var errResp struct {
		Error struct{ Message, Type string } `json:"error"`
	}
	decode(t, e.post("/v1/chat/completions", `{"model":"gemini-noschema","response_format":`+schema+`,"messages":[{"role":"user","content":"A city"}]}`), 400, &errResp)
	if errResp.Error.Type != "invalid_request_error" || !strings.Contains(errResp.Error.Message, "structured outputs") {
		t.Fatalf("error = %+v", errResp)
	}
	if reqs := e.upstreamRequests(); len(reqs) != 0 {
		t.Fatalf("rejected request reached Copilot: %v", reqs)
	}
}

func TestOpenAI_Attachments(t *testing.T) {
	e := newEnv(t)
	image := `{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}`
	pdf := `{"type":"file","file":{"filename":"a.pdf","file_data":"data:application/pdf;base64,JVBERi0xLjQK"}}`

	// Images go natively to /chat/completions.
	var c chatCompletion
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","messages":[{"role":"user","content":[{"type":"text","text":"What is this?"},`+image+`]}]}`), 200, &c)
	if up := e.lastUpstream(); up.Path != "/chat/completions" || !strings.Contains(string(up.Raw), "iVBORw0KGgo=") {
		t.Fatalf("image upstream = %s %s", up.Path, up.Raw)
	}

	// Files need an API that takes documents: the Messages API for Claude.
	decode(t, e.post("/v1/chat/completions", `{"model":"claude-test-5.5","messages":[{"role":"user","content":[{"type":"text","text":"Summarize"},`+pdf+`]}]}`), 200, &c)
	up := e.lastUpstream()
	if up.Path != "/v1/messages" || !strings.Contains(string(up.Raw), `"type":"document"`) || !strings.Contains(string(up.Raw), "JVBERi0xLjQK") {
		t.Fatalf("file upstream = %s %s", up.Path, up.Raw)
	}

	// A chat-only model can't take files.
	var errResp struct {
		Error struct{ Message string } `json:"error"`
	}
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","messages":[{"role":"user","content":[`+pdf+`]}]}`), 400, &errResp)
	if !strings.Contains(errResp.Error.Message, "file content parts are not supported") {
		t.Fatalf("error = %+v", errResp)
	}
	if rec := e.records(3)[1]; rec.Attachments == 0 {
		t.Fatalf("attachment not recorded: %+v", rec)
	}
}

func TestOpenAI_Models(t *testing.T) {
	e := newEnv(t)
	type model struct {
		ID                        string `json:"id"`
		Object                    string `json:"object"`
		Type                      string `json:"type"`
		Status                    string `json:"status"`
		SupportsVision            bool   `json:"supports_vision"`
		SupportsStructuredOutputs bool   `json:"supports_structured_outputs"`
		SupportsReasoningEffort   bool   `json:"supports_reasoning_effort"`
		SupportsFiles             bool   `json:"supports_files"`
	}
	var list struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}
	ids := func() string {
		var out []string
		for _, m := range list.Data {
			out = append(out, m.ID)
		}
		return strings.Join(out, ",")
	}

	decode(t, e.get("/v1/models"), 200, &list)
	if list.Object != "list" || strings.Contains(ids(), "retired-model") || !strings.Contains(ids(), "gpt-chat") || !strings.Contains(ids(), "claude-test-5.5") {
		t.Fatalf("available models = %s", ids())
	}
	decode(t, e.get("/v1/models?all=true"), 200, &list)
	if !strings.Contains(ids(), "retired-model") {
		t.Fatalf("all models = %s", ids())
	}

	// One model, for OpenAI and Anthropic clients alike.
	var m model
	decode(t, e.get("/v1/models/claude-test-5.5"), 200, &m)
	if m.Object != "model" || m.Type != "model" || !m.SupportsVision || !m.SupportsFiles || m.SupportsReasoningEffort {
		t.Fatalf("model = %+v", m)
	}
	decode(t, e.get("/v1/models/gpt-resp"), 200, &m)
	if !m.SupportsReasoningEffort || !m.SupportsStructuredOutputs {
		t.Fatalf("model = %+v", m)
	}
	var notFound struct {
		Type  string                         `json:"type"`
		Error struct{ Type, Message string } `json:"error"`
	}
	decode(t, e.get("/v1/models/nope"), 404, &notFound)
	if notFound.Type != "error" || notFound.Error.Type != "not_found_error" || !strings.Contains(notFound.Error.Message, "nope") {
		t.Fatalf("404 = %+v", notFound)
	}
}

func TestOpenAI_RequestValidation(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct {
		name, method, body, want string
		status                   int
	}{
		{"no messages", "POST", `{"model":"gpt-chat"}`, "messages is required", 400},
		{"invalid JSON", "POST", `{"model":`, "invalid request body", 400},
		{"n>1", "POST", `{"model":"gpt-chat","n":2,"messages":[{"role":"user","content":"Hi"}]}`, "n must be 1", 400},
		{"bare tool result", "POST", `{"model":"gpt-chat","messages":[{"role":"tool","tool_call_id":"x","content":"r"}]}`, "", 400},
		{"GET", "GET", "", "method not allowed", 405},
	} {
		t.Run(c.name, func(t *testing.T) {
			var errResp struct {
				Error struct{ Message, Type string } `json:"error"`
			}
			decode(t, e.send(request{method: c.method, path: "/v1/chat/completions", body: c.body}), c.status, &errResp)
			if errResp.Error.Type != "invalid_request_error" || !strings.Contains(errResp.Error.Message, c.want) {
				t.Fatalf("error = %+v", errResp)
			}
		})
	}
	if reqs := e.upstreamRequests(); len(reqs) != 0 {
		t.Fatalf("invalid requests reached Copilot: %d", len(reqs))
	}
}
