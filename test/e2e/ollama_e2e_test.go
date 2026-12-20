//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func ndjson(t *testing.T, r io.Reader) []map[string]any {
	t.Helper()
	var lines []map[string]any
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		if e, ok := m["error"]; ok {
			t.Fatalf("stream error: %v", e)
		}
		lines = append(lines, m)
	}
	return lines
}

// --- Ollama API -------------------------------------------------------------

func TestOllama_ChatStreaming(t *testing.T) {
	resp := send(t, "/api/chat", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}]}`, testModel, pong), false)
	assertStatus(t, resp, http.StatusOK)
	assertContentType(t, resp, "application/x-ndjson")
	lines := ndjson(t, resp.Body)
	var text strings.Builder
	for _, l := range lines {
		text.WriteString(l["message"].(map[string]any)["content"].(string))
	}
	last := lines[len(lines)-1]
	if last["done"] != true || last["eval_count"] == nil || !strings.Contains(strings.ToUpper(text.String()), "PONG") {
		t.Fatalf("text %q, final %v", text.String(), last)
	}
}

func TestOllama_Generate(t *testing.T) {
	resp := send(t, "/api/generate", fmt.Sprintf(`{"model":%q,"stream":false,"system":"Answer in one word.","prompt":%q}`, testModel, pong), false)
	assertStatus(t, resp, http.StatusOK)
	var body struct {
		Response string `json:"response"`
		Done     bool   `json:"done"`
	}
	decodeJSON(t, resp.Body, &body)
	if !body.Done || !strings.Contains(strings.ToUpper(body.Response), "PONG") {
		t.Fatalf("generate = %+v", body)
	}
}

func TestOllama_ToolRoundTrip(t *testing.T) {
	tools := `[{"type":"function","function":{"name":"get_weather","description":"Get the weather for a city.","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}]`
	resp := send(t, "/api/chat", fmt.Sprintf(`{"model":%q,"stream":false,"tools":%s,"messages":[{"role":"user","content":"Use the tool: what is the weather in Paris?"}]}`, testModel, tools), false)
	assertStatus(t, resp, http.StatusOK)
	var first struct {
		Message struct {
			ToolCalls []struct {
				Function struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	}
	decodeJSON(t, resp.Body, &first)
	if len(first.Message.ToolCalls) == 0 || first.Message.ToolCalls[0].Function.Name != "get_weather" {
		t.Fatalf("no tool call: %+v", first)
	}
	args, _ := json.Marshal(first.Message.ToolCalls[0].Function.Arguments)

	resp = send(t, "/api/chat", fmt.Sprintf(`{"model":%q,"stream":false,"tools":%s,"messages":[
		{"role":"user","content":"Use the tool: what is the weather in Paris?"},
		{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":%s}}]},
		{"role":"tool","tool_name":"get_weather","content":"Sunny, 24 degrees"}]}`, testModel, tools, args), false)
	assertStatus(t, resp, http.StatusOK)
	var final struct {
		Message struct{ Content string } `json:"message"`
	}
	decodeJSON(t, resp.Body, &final)
	if !strings.Contains(final.Message.Content, "24") {
		t.Fatalf("answer ignores the tool result: %q", final.Message.Content)
	}
}

func TestOllama_TagsAndShow(t *testing.T) {
	resp, err := doRequest(t, "GET", "/api/tags", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)
	var tags struct {
		Models []struct{ Name string } `json:"models"`
	}
	decodeJSON(t, resp.Body, &tags)
	if len(tags.Models) == 0 {
		t.Fatal("no models")
	}

	resp = send(t, "/api/show", fmt.Sprintf(`{"model":%q}`, testModel), false)
	assertStatus(t, resp, http.StatusOK)
	var show struct {
		Capabilities []string `json:"capabilities"`
	}
	decodeJSON(t, resp.Body, &show)
	if !strings.Contains(strings.Join(show.Capabilities, ","), "completion") {
		t.Fatalf("capabilities = %v", show.Capabilities)
	}
}

// --- Discovery and metrics ----------------------------------------------------

func TestDiscovery_ModelsPageSpecAndModel(t *testing.T) {
	for _, c := range []struct{ path, contentType, contains string }{
		{"/models", "text/html", testModel},
		{"/openapi.json", "application/json", `"openapi"`},
	} {
		resp, err := http.Get(serverURL + c.path) // public: no key
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), c.contentType) || !strings.Contains(string(body), c.contains) {
			t.Fatalf("%s = %d %s", c.path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}

	resp, err := doRequest(t, "GET", "/v1/models/"+testModel, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)
	var m struct {
		ID            string   `json:"id"`
		Endpoints     []string `json:"endpoints"`
		ContextWindow int      `json:"context_window"`
	}
	decodeJSON(t, resp.Body, &m)
	if m.ID != testModel || len(m.Endpoints) == 0 || m.ContextWindow == 0 {
		t.Fatalf("model = %+v", m)
	}
}

func TestMetrics_ReportTokens(t *testing.T) {
	resp := send(t, "/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}]}`, testModel, pong), false)
	assertStatus(t, resp, http.StatusOK)

	mresp, err := http.Get(serverURL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer mresp.Body.Close()
	body, _ := io.ReadAll(mresp.Body)
	re := regexp.MustCompile(`copilot_tokens_total\{model="` + regexp.QuoteMeta(testModel) + `",type="output"\} [1-9]`)
	if !re.Match(body) {
		t.Fatalf("no output tokens metered for %s", testModel)
	}
}
