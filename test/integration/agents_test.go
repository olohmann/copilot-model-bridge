package integration

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestResponses_StreamRelayedByteForByte(t *testing.T) {
	e := newEnv(t)
	upstream := ": upstream comment\n\n" + sse(
		"response.created", `{"type":"response.created","response":{"id":"resp_7","status":"in_progress"}}`,
		"response.output_item.added", `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"shell","arguments":""}}`,
		"response.function_call_arguments.delta", `{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"cmd\":\"ls\"}"}`,
		"response.completed", `{"type":"response.completed","response":{"id":"resp_7","status":"completed","usage":{"input_tokens":50,"output_tokens":9}},"copilot_usage":{"total_nano_aiu":3000000000}}`,
	)
	e.upstream("/responses", func(w http.ResponseWriter, r *http.Request) { writeSSE(w, upstream) })

	// Codex continues a turn with the tool output: an agent request.
	resp := e.post("/v1/responses", `{"model":"gpt-resp","stream":true,"reasoning":{"effort":"medium"},"input":[
		{"type":"message","role":"user","content":"list files"},
		{"type":"function_call","call_id":"call_0","name":"shell","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_0","output":"a.txt"}]}`)
	if got := readAll(t, resp); resp.StatusCode != 200 || got != upstream || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("relayed %d %q:\n%s", resp.StatusCode, resp.Header.Get("Content-Type"), got)
	}
	up := e.lastUpstream()
	if up.Path != "/responses" || up.Body["model"] != "gpt-resp" || up.Header.Get("X-Initiator") != "agent" || up.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("upstream = %s %v %v", up.Path, up.Body["model"], up.Header)
	}
	rec := e.records(1)[0]
	if rec.API != "responses" || rec.Model != "gpt-resp" || !rec.ToolResume || rec.ReasoningEffort != "medium" ||
		strings.Join(rec.ToolCalls, ",") != "shell" || rec.Usage == nil || rec.Usage.InputTokens != 50 || rec.Usage.Cost != 3 {
		t.Fatalf("activity record = %+v usage %+v", rec, rec.Usage)
	}
}

func TestResponses_Buffered(t *testing.T) {
	e := newEnv(t)
	const upstream = `{"id":"resp_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":3,"output_tokens":1}}`
	e.upstream("/responses", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstream)
	})
	resp := e.post("/v1/responses", `{"model":"gpt-resp","input":"hi"}`)
	if got := readAll(t, resp); resp.StatusCode != 200 || got != upstream {
		t.Fatalf("relayed %d: %s", resp.StatusCode, got)
	}
	if up := e.lastUpstream(); up.Header.Get("X-Initiator") != "user" || up.Header.Get("Accept") != "application/json" {
		t.Fatalf("upstream headers = %v", up.Header)
	}
}

func TestMessages_ClaudeCodeStream(t *testing.T) {
	e := newEnv(t)
	upstream := messagesText("Done.", 20, 4)
	e.upstream("/v1/messages", func(w http.ResponseWriter, r *http.Request) { writeSSE(w, upstream) })

	// Claude Code authenticates with x-api-key and sends Anthropic headers and
	// a dated model ID.
	resp := e.send(request{method: "POST", path: "/v1/messages", noAuth: true,
		header: http.Header{
			"X-Api-Key":         {apiKey},
			"Anthropic-Version": {"2023-06-01"},
			"Anthropic-Beta":    {"interleaved-thinking-2025-05-14"},
			"X-Unrelated":       {"not forwarded"},
		},
		body: `{"model":"claude-test-5-5-20261201","max_tokens":1000,"stream":true,"messages":[{"role":"user","content":"Fix the bug"}]}`})
	if got := readAll(t, resp); resp.StatusCode != 200 || got != upstream {
		t.Fatalf("relayed %d:\n%s", resp.StatusCode, got)
	}
	up := e.lastUpstream()
	if up.Path != "/v1/messages" || up.Body["model"] != "claude-test-5.5" || up.Header.Get("X-Initiator") != "user" ||
		up.Header.Get("Anthropic-Version") != "2023-06-01" || up.Header.Get("Anthropic-Beta") != "interleaved-thinking-2025-05-14" ||
		up.Header.Get("X-Unrelated") != "" {
		t.Fatalf("upstream = %s %v %v", up.Path, up.Body["model"], up.Header)
	}
	rec := e.records(1)[0]
	if rec.API != "anthropic" || rec.Model != "claude-test-5.5" || rec.Usage == nil || rec.Usage.InputTokens != 20 || rec.Usage.OutputTokens != 4 {
		t.Fatalf("activity record = %+v usage %+v", rec, rec.Usage)
	}
}

func TestMessages_ToolResultContinuationAndBuffered(t *testing.T) {
	e := newEnv(t)
	const upstream = `{"id":"msg_2","type":"message","role":"assistant","model":"claude-test-5.5","content":[{"type":"tool_use","id":"toolu_2","name":"Edit","input":{"file":"a.go"}}],"stop_reason":"tool_use","usage":{"input_tokens":30,"output_tokens":12}}`
	e.upstream("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstream)
	})
	resp := e.post("/v1/messages", `{"model":"claude-test-5.5","max_tokens":100,"messages":[
		{"role":"user","content":"Edit a.go"},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file":"a.go"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"package a"}]}]}`)
	if got := readAll(t, resp); resp.StatusCode != 200 || got != upstream {
		t.Fatalf("relayed %d: %s", resp.StatusCode, got)
	}
	if up := e.lastUpstream(); up.Header.Get("X-Initiator") != "agent" {
		t.Fatalf("X-Initiator = %q", up.Header.Get("X-Initiator"))
	}
	if rec := e.records(1)[0]; !rec.ToolResume || strings.Join(rec.ToolCalls, ",") != "Edit" {
		t.Fatalf("activity record = %+v", rec)
	}
}

func TestMessages_CountTokens(t *testing.T) {
	e := newEnv(t)
	var count struct {
		InputTokens int `json:"input_tokens"`
	}
	decode(t, e.post("/v1/messages/count_tokens", `{"model":"claude-test-5.5","messages":[{"role":"user","content":"Hi"}]}`), 200, &count)
	up := e.lastUpstream()
	if count.InputTokens != 42 || up.Path != "/v1/messages/count_tokens" || up.Header.Get("X-Initiator") != "" {
		t.Fatalf("count %d, upstream %s %v", count.InputTokens, up.Path, up.Header)
	}
}

func TestAgents_ModelMustSpeakTheAPI(t *testing.T) {
	e := newEnv(t)
	var openai struct {
		Error struct{ Message, Type string } `json:"error"`
	}
	decode(t, e.post("/v1/responses", `{"model":"claude-test-5.5","input":"hi"}`), 400, &openai)
	if openai.Error.Type != "invalid_request_error" || !strings.Contains(openai.Error.Message, "use one of: gpt-resp") {
		t.Fatalf("responses error = %+v", openai)
	}
	var anthropic struct {
		Type  string                         `json:"type"`
		Error struct{ Type, Message string } `json:"error"`
	}
	decode(t, e.post("/v1/messages", `{"model":"gpt-resp","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`), 400, &anthropic)
	if anthropic.Type != "error" || anthropic.Error.Type != "invalid_request_error" || !strings.Contains(anthropic.Error.Message, "use one of: claude-test-5.5") {
		t.Fatalf("messages error = %+v", anthropic)
	}
	decode(t, e.post("/v1/messages/count_tokens", `{"model":"gpt-chat","messages":[]}`), 400, &anthropic)
	if anthropic.Error.Type != "invalid_request_error" {
		t.Fatalf("count_tokens error = %+v", anthropic)
	}
	if reqs := e.upstreamRequests(); len(reqs) != 0 {
		t.Fatalf("rejected requests reached Copilot: %d", len(reqs))
	}

	// Models missing from the catalog are forwarded so Copilot reports the
	// error itself.
	e.upstream("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"model not supported"}}`)
	})
	decode(t, e.post("/v1/messages", `{"model":"claude-future-9","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`), 400, &anthropic)
	if anthropic.Error.Message != "model not supported" || e.lastUpstream().Body["model"] != "claude-future-9" {
		t.Fatalf("unlisted model error = %+v", anthropic)
	}
}
