package integration

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
)

// The tests in this file cover what model gateways such as LiteLLM rely on.

func TestGateway_Embeddings(t *testing.T) {
	e := newEnv(t)
	tokens := []string{`model="embed-test"`, `type="input"`}
	before := metric(t, e, "copilot_tokens_total", tokens...)
	type response struct {
		Object, Model string
		Data          []struct {
			Object    string
			Index     int
			Embedding any
		}
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
			TotalTokens  int `json:"total_tokens"`
		}
	}

	var floats response
	decode(t, e.post("/v1/embeddings", `{"model":"embed-test","input":["a","b"],"dimensions":2}`), 200, &floats)
	if floats.Object != "list" || floats.Model != "embed-test" || len(floats.Data) != 2 || floats.Usage.PromptTokens != 7 || floats.Usage.TotalTokens != 7 {
		t.Fatalf("response = %+v", floats)
	}
	if d := floats.Data[1]; d.Object != "embedding" || d.Index != 1 || !slices.Equal(d.Embedding.([]any), []any{1.0, 2.0}) {
		t.Fatalf("second embedding = %+v", d)
	}
	if up := e.lastUpstream(); up.Path != "/embeddings" || up.Body["model"] != "embed-test" || up.Body["dimensions"] != 2.0 {
		t.Fatalf("upstream = %s %v", up.Path, up.Body)
	}

	// Copilot rejects a bare string and ignores encoding_format.
	var encoded response
	decode(t, e.post("/v1/embeddings", `{"model":"embed-test","input":"a","encoding_format":"base64"}`), 200, &encoded)
	if got := encoded.Data[0].Embedding; got != "AAAAPwAAoL8=" { // 0.5, -1.25 as little-endian float32
		t.Fatalf("base64 embedding = %v", got)
	}
	if in, _ := e.lastUpstream().Body["input"].([]any); !slices.Equal(in, []any{"a"}) {
		t.Fatalf("upstream input = %v", in)
	}

	if got := metric(t, e, "copilot_tokens_total", tokens...) - before; got != 14 {
		t.Errorf("input tokens grew by %v, want 14", got)
	}
	if rec := e.records(2)[0]; rec.API != "openai" || rec.Model != "embed-test" || rec.Usage == nil || rec.Usage.InputTokens != 7 {
		t.Errorf("activity record = %+v", rec)
	}
	if list := readAll(t, e.get("/v1/models?all=true")); strings.Contains(list, "embed-test") {
		t.Error("/v1/models lists an embedding model")
	}
}

func TestGateway_EmbeddingsValidation(t *testing.T) {
	e := newEnv(t)
	for body, want := range map[string]string{
		`{"input":"a"}`:                                               "model is required",
		`{"model":"embed-test"}`:                                      "input is required",
		`{"model":"embed-test","input":[1,2]}`:                        "token arrays",
		`{"model":"embed-test","input":[[1]]}`:                        "token arrays",
		`{"model":"embed-test","input":"a","encoding_format":"int8"}`: "encoding_format",
		`[]`: "invalid request body",
	} {
		resp := e.post("/v1/embeddings", body)
		if msg := openAIError(t, readAll(t, resp)); resp.StatusCode != 400 || !strings.Contains(msg, want) {
			t.Errorf("%s: %d %q, want 400 %q", body, resp.StatusCode, msg, want)
		}
	}
	if n := len(e.upstreamRequests()); n != 0 {
		t.Errorf("%d invalid requests reached Copilot", n)
	}
}

// Anthropic-style model names work on the chat APIs too, not only on
// /v1/messages; unknown names still reach Copilot as sent.
func TestGateway_ModelSpellings(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"model":"claude-test-5-5","messages":[{"role":"user","content":"Hi"}]}`},
		{"/api/chat", `{"model":"claude-test-5-5-20261201","stream":false,"messages":[{"role":"user","content":"Hi"}]}`},
		{"/api/generate", `{"model":"claude-test-5-5","stream":false,"prompt":"Hi"}`},
	} {
		var resp struct{ Model string }
		decode(t, e.post(c.path, c.body), 200, &resp)
		if up := e.lastUpstream(); up.Body["model"] != "claude-test-5.5" || resp.Model != "claude-test-5.5" {
			t.Errorf("%s: upstream model %v, response model %q", c.path, up.Body["model"], resp.Model)
		}
	}
	if rec := e.records(3)[0]; rec.Model != "claude-test-5.5" {
		t.Errorf("activity record model = %q", rec.Model)
	}
	e.post("/v1/chat/completions", `{"model":"claude-new-9-9","messages":[{"role":"user","content":"Hi"}]}`)
	if up := e.lastUpstream(); up.Body["model"] != "claude-new-9-9" {
		t.Errorf("unknown model sent as %v", up.Body["model"])
	}
}

// The Responses API accepts no output limit below 16, Chat Completions does.
func TestGateway_SmallOutputLimits(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct {
		limit string
		want  float64
	}{
		{`"max_tokens":1`, 16}, {`"max_completion_tokens":15`, 16}, {`"max_tokens":17`, 17}, {`"max_tokens":0`, 0},
	} {
		e.post("/v1/chat/completions", `{"model":"gpt-resp",`+c.limit+`,"messages":[{"role":"user","content":"Hi"}]}`)
		if got := e.lastUpstream().Body["max_output_tokens"]; got != c.want {
			t.Errorf("%s: max_output_tokens = %v, want %v", c.limit, got, c.want)
		}
	}
	// Models served by /chat/completions keep the client's limit.
	e.post("/v1/chat/completions", `{"model":"gpt-chat","max_tokens":1,"messages":[{"role":"user","content":"Hi"}]}`)
	if got := e.lastUpstream().Body["max_tokens"]; got != 1.0 {
		t.Errorf("max_tokens = %v, want 1", got)
	}
}

func TestGateway_CacheWriteUsage(t *testing.T) {
	e := newEnv(t)
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w,
			`{"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":60}},"copilot_usage":{"token_details":[{"token_type":"cache_write","token_count":30}]}}`,
			"[DONE]")
	})
	const want = `"prompt_tokens_details":{"cached_tokens":60,"cache_write_tokens":30}`
	for _, stream := range []string{`"stream":false`, `"stream":true,"stream_options":{"include_usage":true}`} {
		if body := readAll(t, e.post("/v1/chat/completions", `{"model":"gpt-chat",`+stream+`,"messages":[{"role":"user","content":"Hi"}]}`)); !strings.Contains(body, want) {
			t.Errorf("%s: usage lacks %s:\n%s", stream, want, body)
		}
	}
}

// Clients detect an oversized prompt by OpenAI's code and wording.
func TestGateway_ContextLengthExceeded(t *testing.T) {
	e := newEnv(t)
	const copilots = "prompt token count of 230008 exceeds the limit of 136000"
	tooLong := func(w http.ResponseWriter, r *http.Request) {
		copilottest.Error(w, http.StatusBadRequest, "model_max_prompt_tokens_exceeded", copilots)
	}
	e.upstream("/chat/completions", tooLong)
	e.upstream("/responses", tooLong)
	for _, model := range []string{"gpt-chat", "gpt-resp"} {
		var v struct {
			Error struct{ Message, Type, Code string }
		}
		decode(t, e.post("/v1/chat/completions", `{"model":"`+model+`","stream":true,"messages":[{"role":"user","content":"Hi"}]}`), 400, &v)
		if v.Error.Code != "context_length_exceeded" || v.Error.Type != "invalid_request_error" ||
			!strings.HasPrefix(v.Error.Message, "This model's maximum context length is") || !strings.HasSuffix(v.Error.Message, copilots) {
			t.Errorf("%s: error = %+v", model, v.Error)
		}
	}
}
