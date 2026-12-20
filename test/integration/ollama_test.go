package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
)

func TestOllama_ChatStreaming(t *testing.T) {
	e := newEnv(t)
	lines := readNDJSON(t, e.post("/api/chat", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}],"options":{"temperature":0.1,"num_predict":50,"stop":["END"]}}`))

	var text strings.Builder
	for _, l := range lines[:len(lines)-1] {
		if l["done"] != false || l["model"] != "gpt-chat" || l["created_at"] == "" {
			t.Fatalf("line = %v", l)
		}
		text.WriteString(l["message"].(map[string]any)["content"].(string))
	}
	last := lines[len(lines)-1]
	if text.String() != "Hello from chat" || last["done"] != true || last["done_reason"] != "stop" ||
		last["prompt_eval_count"] != 11.0 || last["eval_count"] != 3.0 || last["total_duration"] == nil {
		t.Fatalf("text %q, final line %v", text.String(), last)
	}

	// Ollama options become OpenAI parameters.
	up := e.lastUpstream()
	if up.Path != "/chat/completions" || up.Body["temperature"] != 0.1 || up.Body["max_tokens"] != 50.0 || up.Body["stop"].([]any)[0] != "END" {
		t.Fatalf("upstream = %v", up.Body)
	}
	if rec := e.records(1)[0]; rec.API != "ollama" || rec.Endpoint != "/api/chat" || !rec.Stream || rec.Usage == nil {
		t.Fatalf("activity record = %+v", rec)
	}
}

func TestOllama_ChatNonStreamingAndGenerate(t *testing.T) {
	e := newEnv(t)
	var chat struct {
		Model   string `json:"model"`
		Message struct{ Role, Content string }
		Done    bool   `json:"done"`
		Reason  string `json:"done_reason"`
	}
	decode(t, e.post("/api/chat", `{"model":"gpt-chat","stream":false,"messages":[{"role":"user","content":"Hi"}]}`), 200, &chat)
	if chat.Message.Role != "assistant" || chat.Message.Content != "Hello from chat" || !chat.Done || chat.Reason != "stop" {
		t.Fatalf("chat = %+v", chat)
	}
	e.upstreamRequests()

	// /api/generate: system and prompt become messages.
	var gen struct {
		Response string `json:"response"`
		Done     bool   `json:"done"`
	}
	decode(t, e.post("/api/generate", `{"model":"gpt-chat","system":"Be brief.","prompt":"Hi","stream":false}`), 200, &gen)
	if gen.Response != "Hello from chat" || !gen.Done {
		t.Fatalf("generate = %+v", gen)
	}
	msgs := e.lastUpstream().Body["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[1].(map[string]any)["content"] != "Hi" {
		t.Fatalf("generate messages = %v", msgs)
	}

	lines := readNDJSON(t, e.post("/api/generate", `{"model":"gpt-chat","prompt":"Hi"}`))
	var text strings.Builder
	for _, l := range lines {
		text.WriteString(l["response"].(string))
	}
	if text.String() != "Hello from chat" || lines[len(lines)-1]["done"] != true {
		t.Fatalf("generate stream = %v", lines)
	}
	if rec := e.records(3)[0]; rec.API != "ollama" || rec.Endpoint != "/api/generate" {
		t.Fatalf("activity record = %+v", rec)
	}
}

func TestOllama_ToolRoundTrip(t *testing.T) {
	e := newEnv(t)
	tools := `[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, chatToolCall("call_9", "get_weather", `{"city":"Paris"}`)...)
	})
	var first struct {
		Message struct {
			ToolCalls []struct {
				Function struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		Reason string `json:"done_reason"`
	}
	decode(t, e.post("/api/chat", `{"model":"gpt-chat","stream":false,"tools":`+tools+`,"messages":[{"role":"user","content":"Weather in Paris?"}]}`), 200, &first)
	calls := first.Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Name != "get_weather" || calls[0].Function.Arguments["city"] != "Paris" {
		t.Fatalf("tool calls = %+v", first)
	}
	e.upstreamRequests()

	// Ollama clients send calls back without IDs and name the tool in the
	// result; the server pairs them for Copilot.
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, copilottest.ChatText("Rainy.", 30, 2)...)
	})
	var final struct {
		Message struct{ Content string }
	}
	decode(t, e.post("/api/chat", `{"model":"gpt-chat","stream":false,"tools":`+tools+`,"messages":[
		{"role":"user","content":"Weather in Paris?"},
		{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}}]},
		{"role":"tool","tool_name":"get_weather","content":"rainy"}]}`), 200, &final)
	if final.Message.Content != "Rainy." {
		t.Fatalf("final = %+v", final)
	}
	up := e.lastUpstream()
	msgs := up.Body["messages"].([]any)
	call := msgs[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	result := msgs[2].(map[string]any)
	if up.Header.Get("X-Initiator") != "agent" || call["id"] == "" || result["tool_call_id"] != call["id"] {
		t.Fatalf("continuation = %v %v", up.Header.Get("X-Initiator"), msgs)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(call["function"].(map[string]any)["arguments"].(string)), &args); err != nil || args["city"] != "Paris" {
		t.Fatalf("arguments sent as %v", call["function"])
	}
}

func TestOllama_ThinkFormatAndImages(t *testing.T) {
	e := newEnv(t)
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"choices":[{"index":0,"delta":{"role":"assistant","reasoning_text":"Hmm."}}]}`,
			`{"choices":[{"index":0,"delta":{"content":"{\"n\":1}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":5,"total_tokens":10}}`,
			"[DONE]")
	})
	var resp struct {
		Message struct{ Content, Thinking string }
	}
	decode(t, e.post("/api/chat", `{"model":"gpt-chat","stream":false,"think":"high","format":{"type":"object","properties":{"n":{"type":"integer"}}},
		"messages":[{"role":"user","content":"Count","images":["iVBORw0KGgo="]}]}`), 200, &resp)
	if resp.Message.Thinking != "Hmm." || resp.Message.Content != `{"n":1}` {
		t.Fatalf("response = %+v", resp)
	}
	up := e.lastUpstream()
	rf := up.Body["response_format"].(map[string]any)
	if up.Body["reasoning_effort"] != "high" || rf["type"] != "json_schema" || !strings.Contains(string(up.Raw), "data:image/png;base64,iVBORw0KGgo=") {
		t.Fatalf("upstream = %s", up.Raw)
	}
	if rec := e.records(1)[0]; rec.ReasoningEffort != "high" || rec.Attachments != 1 {
		t.Fatalf("activity record = %+v", rec)
	}

	// Thinking text is only returned when requested, and only models that
	// reason accept think.
	var plain struct {
		Message map[string]any `json:"message"`
	}
	decode(t, e.post("/api/chat", `{"model":"gpt-chat","stream":false,"messages":[{"role":"user","content":"Count"}]}`), 200, &plain)
	if _, ok := plain.Message["thinking"]; ok || plain.Message["content"] != `{"n":1}` {
		t.Fatalf("unrequested thinking: %v", plain.Message)
	}
	var errResp struct {
		Error string `json:"error"`
	}
	decode(t, e.post("/api/chat", `{"model":"claude-test-5.5","stream":false,"think":true,"messages":[{"role":"user","content":"Hi"}]}`), 400, &errResp)
	if !strings.Contains(errResp.Error, "does not support thinking") {
		t.Fatalf("error = %+v", errResp)
	}
}

func TestOllama_ModelEndpoints(t *testing.T) {
	e := newEnv(t)
	var tags struct {
		Models []struct {
			Name, Model string
			Details     struct {
				Family string `json:"family"`
			} `json:"details"`
		} `json:"models"`
	}
	decode(t, e.get("/api/tags"), 200, &tags)
	var names []string
	for _, m := range tags.Models {
		names = append(names, m.Name)
		if m.Model != m.Name || m.Details.Family == "" {
			t.Errorf("tag = %+v", m)
		}
	}
	if all := strings.Join(names, ","); !strings.Contains(all, "gpt-chat") || strings.Contains(all, "retired-model") {
		t.Fatalf("tags = %s", all)
	}

	var show struct {
		Capabilities []string       `json:"capabilities"`
		ModelInfo    map[string]any `json:"model_info"`
	}
	decode(t, e.post("/api/show", `{"model":"gpt-chat"}`), 200, &show)
	caps := strings.Join(show.Capabilities, ",")
	for _, want := range []string{"completion", "tools", "thinking", "vision"} {
		if !strings.Contains(caps, want) {
			t.Errorf("capabilities %s lack %s", caps, want)
		}
	}
	var errResp struct {
		Error string `json:"error"`
	}
	decode(t, e.post("/api/show", `{"model":"nope"}`), 404, &errResp)
	if !strings.Contains(errResp.Error, "nope") {
		t.Fatalf("show 404 = %+v", errResp)
	}

	var ps struct {
		Models []any `json:"models"`
	}
	decode(t, e.get("/api/ps"), 200, &ps)
	if ps.Models == nil {
		t.Fatal("ps returns null models")
	}

	// Version and root are public: Ollama clients probe them without a key.
	var version struct {
		Version string `json:"version"`
	}
	decode(t, e.send(request{method: "GET", path: "/api/version", noAuth: true}), 200, &version)
	if version.Version == "" {
		t.Fatal("empty version")
	}
	resp := e.send(request{method: "GET", path: "/", noAuth: true})
	if body := readAll(t, resp); resp.StatusCode != 200 || body != "Ollama is running" {
		t.Fatalf("root = %d %q", resp.StatusCode, body)
	}
}

func TestOllama_RequestValidation(t *testing.T) {
	e := newEnv(t)
	// Like the OpenAI API, a request without a model uses the default.
	readNDJSON(t, e.post("/api/chat", `{"messages":[{"role":"user","content":"Hi"}]}`))
	if up := e.lastUpstream(); up.Body["model"] != "gpt-chat" {
		t.Fatalf("default model: upstream got %v", up.Body["model"])
	}
	for _, c := range []struct {
		name, path, body, want string
	}{
		{"generate without prompt", "/api/generate", `{"model":"gpt-chat"}`, "prompt"},
		{"bad format", "/api/chat", `{"model":"gpt-chat","format":"xml","messages":[{"role":"user","content":"Hi"}]}`, "format must be"},
		{"bad think", "/api/chat", `{"model":"gpt-chat","think":5,"messages":[{"role":"user","content":"Hi"}]}`, "think must be"},
		{"invalid JSON", "/api/chat", `{"model":`, "invalid request body"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var errResp struct {
				Error string `json:"error"`
			}
			decode(t, e.post(c.path, c.body), 400, &errResp)
			if !strings.Contains(errResp.Error, c.want) {
				t.Fatalf("error = %q", errResp.Error)
			}
		})
	}
	if reqs := e.upstreamRequests(); len(reqs) != 0 {
		t.Fatalf("invalid requests reached Copilot: %d", len(reqs))
	}
}
