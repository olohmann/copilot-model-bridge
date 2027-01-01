package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/config"
	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
)

// apiCall is one way to reach Copilot, with its expected error format.
type apiCall struct {
	name, path, upstream, body string
	errorMessage               func(t *testing.T, body string) string
}

func openAIError(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		Error *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Error == nil || v.Error.Type == "" {
		t.Fatalf("not an OpenAI error: %s", body)
	}
	return v.Error.Message
}

// relayedError accepts Copilot's own error body, which /v1/responses passes
// on unchanged.
func relayedError(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Error == nil {
		t.Fatalf("not an error: %s", body)
	}
	return v.Error.Message
}

func ollamaError(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Error == "" {
		t.Fatalf("not an Ollama error: %s", body)
	}
	return v.Error
}

func anthropicError(t *testing.T, body string) string {
	t.Helper()
	var v struct {
		Type  string `json:"type"`
		Error *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil || v.Type != "error" || v.Error == nil || v.Error.Type == "" {
		t.Fatalf("not an Anthropic error: %s", body)
	}
	return v.Error.Message
}

var apiCalls = []apiCall{
	{"openai", "/v1/chat/completions", "/chat/completions", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`, openAIError},
	{"openai stream", "/v1/chat/completions", "/chat/completions", `{"model":"gpt-chat","stream":true,"messages":[{"role":"user","content":"Hi"}]}`, openAIError},
	{"openai via responses", "/v1/chat/completions", "/responses", `{"model":"gpt-resp","messages":[{"role":"user","content":"Hi"}]}`, openAIError},
	{"embeddings", "/v1/embeddings", "/embeddings", `{"model":"embed-test","input":"Hi"}`, openAIError},
	{"ollama", "/api/chat", "/chat/completions", `{"model":"gpt-chat","stream":false,"messages":[{"role":"user","content":"Hi"}]}`, ollamaError},
	{"ollama stream", "/api/chat", "/chat/completions", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`, ollamaError},
	{"ollama generate", "/api/generate", "/chat/completions", `{"model":"gpt-chat","prompt":"Hi"}`, ollamaError},
	{"responses", "/v1/responses", "/responses", `{"model":"gpt-resp","stream":true,"input":"Hi"}`, relayedError},
	{"messages", "/v1/messages", "/v1/messages", `{"model":"claude-test-5.5","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`, anthropicError},
	{"count_tokens", "/v1/messages/count_tokens", "/v1/messages/count_tokens", `{"model":"claude-test-5.5","messages":[{"role":"user","content":"Hi"}]}`, anthropicError},
}

// Copilot's error status reaches the client with Copilot's message, in the
// client API's error format, before any output.
func TestErrors_UpstreamStatusPerAPI(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 413, 429, 500, 503} {
		for _, c := range apiCalls {
			t.Run(fmt.Sprintf("%d/%s", status, c.name), func(t *testing.T) {
				e := newEnv(t)
				message := fmt.Sprintf("upstream refused with %d", status)
				e.upstream(c.upstream, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Retry-After", "7")
					copilottest.Error(w, status, "upstream_code", message)
				})
				resp := e.post(c.path, c.body)
				body := readAll(t, resp)
				if got := resp.Header.Get("Retry-After"); got != "7" {
					t.Errorf("Retry-After = %q, want 7", got)
				}
				if resp.StatusCode != status {
					t.Fatalf("status %d, want %d: %s", resp.StatusCode, status, body)
				}
				if got := c.errorMessage(t, body); got != message {
					t.Fatalf("message %q, want %q", got, message)
				}
				if c.path != "/v1/messages/count_tokens" {
					if rec := e.records(1)[0]; rec.Status != status || rec.Outcome == "success" {
						t.Fatalf("activity record = %+v", rec)
					}
				}
			})
		}
	}
}

// An upstream that never finishes is cut off at the completion budget with a
// timeout error, also once streaming has started.
func TestErrors_CompletionTimeout(t *testing.T) {
	e := newEnv(t, func(c *config.Config) {
		c.CompletionTimeout = 200 * time.Millisecond
		c.AgentCompletionTimeout = 200 * time.Millisecond
	})
	hang := func(first string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, first)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}
	e.upstream("/chat/completions", hang(`data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"partial"}}]}`+"\n\n"))
	e.upstream("/responses", hang(sse("response.created", `{"type":"response.created"}`)))
	e.upstream("/v1/messages", hang(sse("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`)))

	var openai struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`), 504, &openai)
	if openai.Error.Code != "completion_timeout" {
		t.Fatalf("openai buffered = %+v", openai)
	}

	got := chunks(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","stream":true,"messages":[{"role":"user","content":"Hi"}]}`))
	var text strings.Builder
	for _, c := range got {
		for _, ch := range c.Choices {
			text.WriteString(ch.Delta.Content)
		}
	}
	if last := got[len(got)-1]; last.Error == nil || last.Error.Code == nil || *last.Error.Code != "completion_timeout" || text.String() != "partial" {
		t.Fatalf("openai stream = %+v", got)
	}

	var ollama struct {
		Error string `json:"error"`
	}
	decode(t, e.post("/api/chat", `{"model":"gpt-chat","stream":false,"messages":[{"role":"user","content":"Hi"}]}`), 504, &ollama)
	if ollama.Error != "chat completion timed out" {
		t.Fatalf("ollama = %+v", ollama)
	}
	lines := readNDJSON(t, e.post("/api/chat", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`))
	if last := lines[len(lines)-1]; last["error"] != "chat completion timed out" {
		t.Fatalf("ollama stream = %v", lines)
	}

	events := readSSE(t, e.post("/v1/responses", `{"model":"gpt-resp","stream":true,"input":"Hi"}`))
	if last := events[len(events)-1]; last.name != "response.failed" || !strings.Contains(last.data, `"code":"completion_timeout"`) {
		t.Fatalf("responses = %+v", events)
	}
	events = readSSE(t, e.post("/v1/messages", `{"model":"claude-test-5.5","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`))
	if last := events[len(events)-1]; last.name != "error" || !strings.Contains(last.data, `"type":"timeout_error"`) {
		t.Fatalf("messages = %+v", events)
	}

	for _, rec := range e.records(6) {
		if rec.Outcome != "timeout" {
			t.Errorf("activity record = %+v", rec)
		}
	}
}

// A stream Copilot closes before the completion finished is an error, not a
// silently truncated answer.
func TestErrors_TruncatedStream(t *testing.T) {
	e := newEnv(t)
	e.upstream("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		copilottest.SSE(w, `{"choices":[{"index":0,"delta":{"role":"assistant","content":"Half an ans"}}]}`)
	})
	got := chunks(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","stream":true,"messages":[{"role":"user","content":"Hi"}]}`))
	if last := got[len(got)-1]; last.Error == nil || !strings.Contains(last.Error.Message, "ended before the completion finished") {
		t.Fatalf("openai stream = %+v", got)
	}
	var openai struct {
		Error struct{ Message string } `json:"error"`
	}
	decode(t, e.post("/v1/chat/completions", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`), 502, &openai)

	lines := readNDJSON(t, e.post("/api/chat", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`))
	if last := lines[len(lines)-1]; !strings.Contains(fmt.Sprint(last["error"]), "ended before the completion finished") {
		t.Fatalf("ollama stream = %v", lines)
	}

	e.upstream("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		writeSSE(w, sse("message_start", `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`))
	})
	events := readSSE(t, e.post("/v1/messages", `{"model":"claude-test-5.5","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`))
	if last := events[len(events)-1]; last.name != "error" || !strings.Contains(last.data, "ended before the response finished") {
		t.Fatalf("messages = %+v", events)
	}
}

// When a client hangs up mid-stream, the server must hang up on Copilot too
// rather than keep the completion (and its cost) running.
func TestErrors_ClientDisconnectCancelsUpstream(t *testing.T) {
	for _, c := range []struct {
		name, path, upstream, first, body string
	}{
		{"openai", "/v1/chat/completions", "/chat/completions",
			`data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}]}` + "\n\n",
			`{"model":"gpt-chat","stream":true,"messages":[{"role":"user","content":"Hi"}]}`},
		{"ollama", "/api/chat", "/chat/completions",
			`data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}]}` + "\n\n",
			`{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`},
		{"responses", "/v1/responses", "/responses",
			sse("response.output_text.delta", `{"type":"response.output_text.delta","delta":"Hel"}`),
			`{"model":"gpt-resp","stream":true,"input":"Hi"}`},
		{"messages", "/v1/messages", "/v1/messages",
			sse("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`),
			`{"model":"claude-test-5.5","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			canceled := make(chan struct{})
			e.upstream(c.upstream, blockUntilCanceled(c.first, canceled))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, e.url+c.path, strings.NewReader(c.body))
			req.Header.Set("Authorization", "Bearer "+apiKey)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			// Wait for the first output, then hang up.
			if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
				t.Fatalf("no output before hanging up: %v", err)
			}
			cancel()

			select {
			case <-canceled:
			case <-time.After(3 * time.Second):
				t.Fatal("Copilot request still open after the client hung up")
			}
		})
	}
}
