package ollama

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	wrapper "github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

const maxRequestBodySize = 50 * 1024 * 1024 // 50 MB

// defaultCompletionTimeout is the total budget of one request when none is
// configured.
const defaultCompletionTimeout = 5 * time.Minute

// HandlerOptions tunes the Ollama chat and generate handlers. The zero value
// uses defaults.
type HandlerOptions struct {
	// CompletionTimeout is the total budget of one request; values <= 0 use
	// five minutes.
	CompletionTimeout time.Duration
}

func (o HandlerOptions) budget() time.Duration {
	if o.CompletionTimeout > 0 {
		return o.CompletionTimeout
	}
	return defaultCompletionTimeout
}

// chatClient is the part of the Copilot client the handlers use.
type chatClient interface {
	ResolveModel(string) string
	ChatCompletion(context.Context, map[string]json.RawMessage) (*wrapper.Stream, error)
	LookupModel(ctx context.Context, id string) (wrapper.Model, bool, error)
}

// completion is the result of one request.
type completion struct {
	content   string
	thinking  string
	toolCalls []ToolCall
	finish    string
	usage     *wrapper.Usage
}

// doneReason maps the finish reason to Ollama's done_reason.
func (c completion) doneReason() string {
	if c.finish == "length" {
		return "length"
	}
	return "stop"
}

// evalCounts returns Ollama's prompt and output token counts; zero (omitted)
// when Copilot reported no usage.
func (c completion) evalCounts() (prompt, eval int) {
	if c.usage == nil {
		return 0, 0
	}
	return int(c.usage.InputTokens), int(c.usage.OutputTokens)
}

// request is an Ollama chat or generate request in the form both share.
type request struct {
	model    string
	messages []Message
	tools    json.RawMessage
	options  *Options
	format   json.RawMessage
	think    json.RawMessage
}

// errBadRequest marks a request this server rejects with a 400.
type errBadRequest struct{ msg string }

func (e *errBadRequest) Error() string { return e.msg }

func badRequest(format string, args ...any) error {
	return &errBadRequest{fmt.Sprintf(format, args...)}
}

// requestBody builds the Copilot chat completion request for an Ollama
// request. It reports whether thinking text was requested.
func requestBody(ctx context.Context, client chatClient, r request) (map[string]any, bool, error) {
	msgs, err := chatMessages(r.messages)
	if err != nil {
		return nil, false, err
	}
	body := map[string]any{"model": r.model, "messages": msgs}
	if len(r.tools) > 0 && string(r.tools) != "null" {
		body["tools"] = r.tools
	}
	if o := r.options; o != nil {
		if o.Temperature != nil {
			body["temperature"] = *o.Temperature
		}
		if o.TopP != nil {
			body["top_p"] = *o.TopP
		}
		if o.NumPredict != nil && *o.NumPredict > 0 {
			body["max_tokens"] = *o.NumPredict
		}
		if len(o.Stop) > 0 {
			body["stop"] = o.Stop
		}
	}
	if err := applyFormat(body, r.format); err != nil {
		return nil, false, err
	}
	thinking, err := applyThink(ctx, client, body, r.model, r.think)
	return body, thinking, err
}

// applyFormat maps format "json" or a JSON schema to response_format.
func applyFormat(body map[string]any, format json.RawMessage) error {
	f := strings.TrimSpace(string(format))
	switch {
	case f == "" || f == "null" || f == `""`:
		return nil
	case f == `"json"`:
		body["response_format"] = map[string]string{"type": "json_object"}
	case strings.HasPrefix(f, "{"):
		body["response_format"] = map[string]any{"type": "json_schema",
			"json_schema": map[string]any{"name": "response", "schema": format}}
	default:
		return badRequest("format must be \"json\" or a JSON schema object")
	}
	return nil
}

// applyThink maps think to reasoning_effort: a level is passed through, true
// keeps the model's default effort, false turns reasoning off where the model
// allows it. It reports whether thinking text should be returned.
func applyThink(ctx context.Context, client chatClient, body map[string]any, model string, think json.RawMessage) (bool, error) {
	t := strings.TrimSpace(string(think))
	if t == "" || t == "null" {
		return false, nil
	}
	m, listed, err := client.LookupModel(ctx, model)
	if err != nil || !listed {
		// Copilot reports the unknown model.
		return t != "false", nil
	}
	switch t {
	case "true":
		if len(m.ReasoningEfforts) == 0 {
			return false, badRequest("%q does not support thinking", model)
		}
		return true, nil
	case "false":
		if slices.Contains(m.ReasoningEfforts, "none") {
			body["reasoning_effort"] = "none"
		}
		return false, nil
	}
	var level string
	if json.Unmarshal(think, &level) != nil {
		return false, badRequest("think must be true, false or a level")
	}
	if len(m.ReasoningEfforts) == 0 {
		return false, badRequest("%q does not support thinking", model)
	}
	body["reasoning_effort"] = level
	return true, nil
}

// chatMessages converts Ollama messages to OpenAI ones. Tool calls get IDs
// when the client sent none, and tool results are matched to them by ID, by
// tool name or in order.
func chatMessages(messages []Message) ([]map[string]any, error) {
	type pending struct {
		id, name string
		answered bool
	}
	var calls []pending
	out := make([]map[string]any, 0, len(messages))
	for i, m := range messages {
		msg := map[string]any{"role": m.Role, "content": messageContent(m)}
		switch m.Role {
		case "assistant":
			calls = calls[:0]
			if len(m.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(m.ToolCalls))
				for j, tc := range m.ToolCalls {
					id := tc.ID
					if id == "" {
						id = fmt.Sprintf("call_%d_%d", i, j)
					}
					args, err := json.Marshal(tc.Function.Arguments)
					if err != nil || tc.Function.Arguments == nil {
						args = []byte("{}")
					}
					tcs = append(tcs, map[string]any{"id": id, "type": "function",
						"function": map[string]string{"name": tc.Function.Name, "arguments": string(args)}})
					calls = append(calls, pending{id: id, name: tc.Function.Name})
				}
				msg["tool_calls"] = tcs
				if m.Content == "" {
					msg["content"] = nil
				}
			}
		case "tool":
			id := ""
			for k := range calls {
				c := &calls[k]
				if c.answered || (m.ToolCallID != "" && c.id != m.ToolCallID) ||
					(m.ToolCallID == "" && m.ToolName != "" && c.name != m.ToolName) {
					continue
				}
				c.answered, id = true, c.id
				break
			}
			if id == "" {
				return nil, badRequest("tool message %d has no matching tool call in the preceding assistant message", i)
			}
			msg["tool_call_id"] = id
		}
		out = append(out, msg)
	}
	return out, nil
}

// messageContent returns the text, or content parts when the message carries
// base64 images.
func messageContent(m Message) any {
	if len(m.Images) == 0 {
		return m.Content
	}
	parts := []map[string]any{}
	if m.Content != "" {
		parts = append(parts, map[string]any{"type": "text", "text": m.Content})
	}
	for _, img := range m.Images {
		mime := "image/png"
		if data, err := base64.StdEncoding.DecodeString(img); err == nil {
			mime = http.DetectContentType(data)
		}
		parts = append(parts, map[string]any{
			"type": "image_url", "image_url": map[string]string{"url": "data:" + mime + ";base64," + img},
		})
	}
	return parts
}

// errDownstream marks a failure to deliver output to the client.
var errDownstream = errors.New("failed to deliver the response to the client")

// complete runs a chat completion. onDelta, when non-nil, receives content
// and thinking text as it arrives; an error from it aborts the completion.
// Thinking text is kept only when wantThinking is set.
func complete(ctx context.Context, client chatClient, body map[string]any, wantThinking bool, onDelta func(content, thinking string) error) (completion, error) {
	raw := make(map[string]json.RawMessage, len(body))
	for k, v := range body {
		data, err := json.Marshal(v)
		if err != nil {
			return completion{}, err
		}
		raw[k] = data
	}
	model, _ := body["model"].(string)
	stream, err := client.ChatCompletion(ctx, raw)
	if err != nil {
		return completion{}, err
	}
	defer stream.Close()

	tracker := observe.From(ctx)
	var result completion
	// Usage is a running total; meter the last report, also on failure.
	defer func() { wrapper.RecordUsage(ctx, model, result.usage) }()
	var content, thinking strings.Builder
	var calls []ToolCall
	var args []strings.Builder
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return completion{}, err
		}
		// Keep usage before delivering text, so a failed write still meters it.
		if chunk.Usage != nil {
			result.usage = chunk.Usage
		}
		text, reasoning := chunk.Content+chunk.Refusal, ""
		if wantThinking {
			reasoning = chunk.Reasoning
		}
		if text != "" || reasoning != "" || chunk.Reasoning != "" || len(chunk.ToolCalls) > 0 {
			tracker.FirstToken()
		}
		if text != "" || reasoning != "" {
			content.WriteString(text)
			thinking.WriteString(reasoning)
			if onDelta != nil {
				if err := onDelta(text, reasoning); err != nil {
					return completion{}, errors.Join(errDownstream, err)
				}
			}
		}
		for _, tc := range chunk.ToolCalls {
			if tc.Index < 0 || tc.Index >= maxToolCalls {
				continue
			}
			for len(calls) <= tc.Index {
				calls = append(calls, ToolCall{Function: ToolCallFunction{Index: len(calls)}})
				args = append(args, strings.Builder{})
			}
			if tc.ID != "" {
				calls[tc.Index].ID = tc.ID
			}
			calls[tc.Index].Function.Name += tc.Name
			args[tc.Index].WriteString(tc.Arguments)
		}
		if chunk.FinishReason != "" {
			result.finish = chunk.FinishReason
		}
	}
	for i := range calls {
		// Ollama clients expect arguments as an object.
		obj := map[string]any{}
		if a := strings.TrimSpace(args[i].String()); a != "" {
			if err := json.Unmarshal([]byte(a), &obj); err != nil {
				return completion{}, &wrapper.Error{Status: http.StatusBadGateway, Type: "server_error",
					Message: fmt.Sprintf("model returned invalid arguments for tool %q", calls[i].Function.Name)}
			}
		}
		calls[i].Function.Arguments = obj
		tracker.ToolCall(calls[i].Function.Name)
	}
	result.content, result.thinking, result.toolCalls = content.String(), thinking.String(), calls
	return result, nil
}

// maxToolCalls bounds the tool-call index accepted from upstream.
const maxToolCalls = 256

// classify maps a completion error to an HTTP status, client message and
// error type for activity tracking.
func classify(ctx context.Context, err error) (status int, message, errType string) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, "chat completion timed out", "completion_timeout"
	}
	var bad *errBadRequest
	if errors.As(err, &bad) {
		return http.StatusBadRequest, bad.msg, "invalid_request_error"
	}
	if e, ok := wrapper.AsError(err); ok {
		status = e.Status
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		errType = e.Code
		if errType == "" {
			errType = e.Type
		}
		if errType == "" {
			errType = "server_error"
			if status < 500 {
				errType = "invalid_request_error"
			}
		}
		return status, e.Message, errType
	}
	return http.StatusBadGateway, "Copilot request failed", "server_error"
}

// stream writes NDJSON lines. Response headers are sent with the first line,
// so a failure before any output can still use a real HTTP error status.
type stream struct {
	mu     sync.Mutex
	w      http.ResponseWriter
	nd     *NDJSONWriter
	closed bool
}

func newStream(w http.ResponseWriter) *stream { return &stream{w: w} }

var errStreamClosed = errors.New("NDJSON stream closed")

func (s *stream) write(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeLocked(v)
}

// finish writes v as the final line; later writes are dropped.
func (s *stream) finish(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.writeLocked(v)
	s.closed = true
	return err
}

func (s *stream) writeLocked(v any) error {
	if s.closed {
		return errStreamClosed
	}
	if s.nd == nil {
		nd, err := NewNDJSONWriter(s.w)
		if err != nil {
			s.closed = true
			WriteError(s.w, http.StatusInternalServerError, "streaming not supported")
			return err
		}
		s.nd = nd
	}
	return s.nd.WriteLine(v)
}

// fail ends a started stream with v as its final line and reports true. An
// unstarted stream is closed instead, so the caller can send an HTTP error.
func (s *stream) fail(v any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nd == nil {
		s.closed = true
		return false
	}
	if !s.closed {
		_ = s.nd.WriteLine(v)
	}
	s.closed = true
	return true
}

// close stops all writes.
func (s *stream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.nd != nil {
		s.nd.Close()
	}
}

// writeFailure reports a failed completion: an HTTP error before any output,
// otherwise a final {"error": ...} line on the open stream.
func writeFailure(ctx context.Context, w http.ResponseWriter, s *stream, err error, model string, streaming bool, start time.Time, logger *slog.Logger) {
	metrics.RecordCompletion(model, streaming, "error", time.Since(start))
	if errors.Is(ctx.Err(), context.Canceled) {
		logger.Warn("client disconnected during completion", "elapsed", time.Since(start).String())
		return
	}
	// A timeout also fails writes; report it as the timeout.
	if errors.Is(err, errDownstream) && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		logger.Warn("response not delivered to the client", "error", err, "elapsed", time.Since(start).String())
		observe.From(ctx).Error("client_write_failed", errDownstream.Error())
		if s != nil {
			s.close()
		}
		return
	}
	status, message, errType := classify(ctx, err)
	logger.Error("completion failed", "status", status, "error_type", errType, "error", err)
	observe.From(ctx).Error(errType, message)
	if s != nil && s.fail(map[string]string{"error": message}) {
		return
	}
	if e, ok := wrapper.AsError(err); ok && e.RetryAfter != "" {
		w.Header().Set("Retry-After", e.RetryAfter)
	}
	WriteError(w, status, message)
}

// thinkLabel renders think for the activity record's reasoning effort.
func thinkLabel(think json.RawMessage) string {
	var level string
	if json.Unmarshal(think, &level) == nil {
		return level
	}
	if string(think) == "true" {
		return "default"
	}
	return ""
}

// recordAttachments meters the images attached to a request.
func recordAttachments(ctx context.Context, n int) {
	metrics.RecordImageAttachments(n)
	observe.From(ctx).SetAttachments(n)
}

// decodeRequest reads a JSON request body into v.
func decodeRequest(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodySize)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			WriteError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}
