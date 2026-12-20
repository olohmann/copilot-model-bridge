//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// pickModel returns a model that serves endpoint: $envVar if set, else the
// first catalog model whose ID contains one of prefer (cheap models first),
// else any. The test is skipped when the account has none.
func pickModel(t *testing.T, endpoint, envVar string, prefer ...string) string {
	t.Helper()
	if m := os.Getenv(envVar); m != "" {
		return m
	}
	resp, err := doRequest(t, "GET", "/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)
	var list struct {
		Data []struct {
			ID        string   `json:"id"`
			Endpoints []string `json:"endpoints"`
		} `json:"data"`
	}
	decodeJSON(t, resp.Body, &list)
	var ids []string
	for _, m := range list.Data {
		if slices.Contains(m.Endpoints, endpoint) {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		t.Skipf("no model available for %s; set %s", endpoint, envVar)
	}
	for _, p := range prefer {
		for _, id := range ids {
			if strings.Contains(id, p) {
				t.Logf("using %s for %s", id, endpoint)
				return id
			}
		}
	}
	t.Logf("using %s for %s", ids[0], endpoint)
	return ids[0]
}

// send posts body with extra headers; auth uses x-api-key when anthropic is
// set, as Claude Code does.
func send(t *testing.T, path, body string, anthropic bool) *http.Response {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "POST", serverURL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if anthropic {
		req.Header.Set("X-Api-Key", apiKey)
		req.Header.Set("Anthropic-Version", "2023-06-01")
	} else {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

type sseEvent struct {
	Name string
	Data map[string]any
}

func readEvents(t *testing.T, r io.Reader) []sseEvent {
	t.Helper()
	var events []sseEvent
	var name string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			var data map[string]any
			if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &data); err != nil {
				t.Fatalf("event data %q: %v", line, err)
			}
			events = append(events, sseEvent{name, data})
		}
	}
	return events
}

const pong = "Reply with exactly the word PONG and nothing else."

// --- Responses API (Codex) --------------------------------------------------

func TestResponses_Streaming(t *testing.T) {
	model := pickModel(t, "/responses", "E2E_RESPONSES_MODEL", "mini", "codex")
	resp := send(t, "/v1/responses", fmt.Sprintf(`{"model":%q,"stream":true,"input":%q}`, model, pong), false)
	assertStatus(t, resp, http.StatusOK)
	assertContentType(t, resp, "text/event-stream")

	var text strings.Builder
	var completed bool
	for _, ev := range readEvents(t, resp.Body) {
		switch ev.Name {
		case "response.output_text.delta":
			text.WriteString(ev.Data["delta"].(string))
		case "response.completed":
			completed = true
		case "response.failed", "error":
			t.Fatalf("stream failed: %v", ev.Data)
		}
	}
	if !completed || !strings.Contains(strings.ToUpper(text.String()), "PONG") {
		t.Fatalf("completed %t, text %q", completed, text.String())
	}
}

func TestResponses_ToolRoundTrip(t *testing.T) {
	model := pickModel(t, "/responses", "E2E_RESPONSES_MODEL", "mini", "codex")
	tools := `[{"type":"function","name":"get_weather","description":"Get the weather for a city.","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"],"additionalProperties":false},"strict":true}]`
	resp := send(t, "/v1/responses", fmt.Sprintf(`{"model":%q,"tools":%s,"tool_choice":"required","input":"What is the weather in Paris?"}`, model, tools), false)
	assertStatus(t, resp, http.StatusOK)
	var first struct {
		Output []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"output"`
	}
	decodeJSON(t, resp.Body, &first)
	var callID, args string
	for _, o := range first.Output {
		if o.Type == "function_call" && o.Name == "get_weather" {
			callID, args = o.CallID, o.Arguments
		}
	}
	if callID == "" || !strings.Contains(args, "Paris") {
		t.Fatalf("no get_weather call: %+v", first)
	}

	resp = send(t, "/v1/responses", fmt.Sprintf(`{"model":%q,"tools":%s,"input":[
		{"type":"message","role":"user","content":"What is the weather in Paris?"},
		{"type":"function_call","call_id":%q,"name":"get_weather","arguments":%q},
		{"type":"function_call_output","call_id":%q,"output":"Sunny, 24 degrees"}]}`, model, tools, callID, args, callID), false)
	assertStatus(t, resp, http.StatusOK)
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "24") {
		t.Fatalf("answer ignores the tool result: %s", body)
	}
}

// --- Messages API (Claude Code) -----------------------------------------------

func TestMessages_Streaming(t *testing.T) {
	model := pickModel(t, "/v1/messages", "E2E_CLAUDE_MODEL", "haiku", "sonnet")
	resp := send(t, "/v1/messages", fmt.Sprintf(`{"model":%q,"max_tokens":50,"stream":true,"messages":[{"role":"user","content":%q}]}`, model, pong), true)
	assertStatus(t, resp, http.StatusOK)
	assertContentType(t, resp, "text/event-stream")

	var text strings.Builder
	var names []string
	for _, ev := range readEvents(t, resp.Body) {
		names = append(names, ev.Name)
		if ev.Name == "error" {
			t.Fatalf("stream failed: %v", ev.Data)
		}
		if d, ok := ev.Data["delta"].(map[string]any); ok && d["type"] == "text_delta" {
			text.WriteString(d["text"].(string))
		}
	}
	if names[0] != "message_start" || names[len(names)-1] != "message_stop" || !strings.Contains(strings.ToUpper(text.String()), "PONG") {
		t.Fatalf("events %v, text %q", names, text.String())
	}
}

func TestMessages_ToolRoundTrip(t *testing.T) {
	model := pickModel(t, "/v1/messages", "E2E_CLAUDE_MODEL", "haiku", "sonnet")
	tools := `[{"name":"get_weather","description":"Get the weather for a city.","input_schema":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}]`
	resp := send(t, "/v1/messages", fmt.Sprintf(`{"model":%q,"max_tokens":200,"tools":%s,"tool_choice":{"type":"tool","name":"get_weather"},
		"messages":[{"role":"user","content":"What is the weather in Paris?"}]}`, model, tools), true)
	assertStatus(t, resp, http.StatusOK)
	var first struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type  string         `json:"type"`
			ID    string         `json:"id"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		} `json:"content"`
	}
	decodeJSON(t, resp.Body, &first)
	var call string
	for _, c := range first.Content {
		if c.Type == "tool_use" && c.Name == "get_weather" {
			call = c.ID
		}
	}
	if call == "" || first.StopReason != "tool_use" {
		t.Fatalf("no tool_use: %+v", first)
	}

	resp = send(t, "/v1/messages", fmt.Sprintf(`{"model":%q,"max_tokens":200,"tools":%s,"messages":[
		{"role":"user","content":"What is the weather in Paris?"},
		{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"get_weather","input":{"city":"Paris"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"Sunny, 24 degrees"}]}]}`, model, tools, call, call), true)
	assertStatus(t, resp, http.StatusOK)
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "24") {
		t.Fatalf("answer ignores the tool result: %s", body)
	}
}

func TestMessages_CountTokens(t *testing.T) {
	model := pickModel(t, "/v1/messages", "E2E_CLAUDE_MODEL", "haiku", "sonnet")
	resp := send(t, "/v1/messages/count_tokens", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Hello there"}]}`, model), true)
	assertStatus(t, resp, http.StatusOK)
	var body struct {
		InputTokens int `json:"input_tokens"`
	}
	decodeJSON(t, resp.Body, &body)
	if body.InputTokens <= 0 {
		t.Fatalf("input_tokens = %d", body.InputTokens)
	}
}

func TestMessages_WrongModelFamily(t *testing.T) {
	model := pickModel(t, "/responses", "E2E_RESPONSES_MODEL", "mini", "codex")
	if strings.Contains(model, "claude") {
		t.Skip("Responses model is a Claude model")
	}
	resp := send(t, "/v1/messages", fmt.Sprintf(`{"model":%q,"max_tokens":5,"messages":[{"role":"user","content":"Hi"}]}`, model), true)
	assertStatus(t, resp, http.StatusBadRequest)
	var body struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	decodeJSON(t, resp.Body, &body)
	if body.Type != "error" || body.Error.Type != "invalid_request_error" {
		t.Fatalf("error = %+v", body)
	}
}
