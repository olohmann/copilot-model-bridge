package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/oai"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

const maxRequestBodySize = 50 * 1024 * 1024 // 50 MB

type chatClient interface {
	ResolveModel(string) string
	ChatCompletion(context.Context, map[string]json.RawMessage) (*copilot.Stream, error)
}

// Options tunes the chat completions handler. The zero value uses defaults.
type Options struct {
	// CompletionTimeout is the total budget of one request; values <= 0 use
	// five minutes.
	CompletionTimeout time.Duration
	// SSEKeepAlive is how long a stream may stay silent before a keepalive
	// comment is written; values <= 0 disable keepalives.
	SSEKeepAlive time.Duration
}

// ChatCompletions returns the handler for POST /v1/chat/completions. The
// request is forwarded to Copilot as-is apart from the resolved model, so
// clients send the full conversation, including prior tool calls and results,
// on every request.
func ChatCompletions(client chatClient, logger *slog.Logger, opts Options) http.HandlerFunc {
	budget := opts.CompletionTimeout
	if budget <= 0 {
		budget = defaultCompletionTimeout
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			oai.WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
			return
		}

		data, ok := readBody(w, r)
		if !ok {
			return
		}
		var body map[string]json.RawMessage
		var req oai.ChatCompletionRequest
		if err := json.Unmarshal(data, &body); err != nil {
			oai.WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "invalid_request_error")
			return
		}
		if err := json.Unmarshal(data, &req); err != nil {
			oai.WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "invalid_request_error")
			return
		}

		req.Model = client.ResolveModel(req.Model)
		tracker := observe.From(r.Context())
		tracker.SetRequest(req.Model, req.Stream, requestedReasoningEffort(&req))
		if req.Model == "" {
			oai.WriteError(w, http.StatusBadRequest, "model is required", "invalid_request_error")
			return
		}
		if len(req.Messages) == 0 {
			oai.WriteError(w, http.StatusBadRequest, "messages is required", "invalid_request_error")
			return
		}
		if err := checkMessages(req.Messages); err != nil {
			oai.WriteError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}
		body["model"], _ = json.Marshal(req.Model)
		attachments := countAttachments(req.Messages)
		metrics.RecordImageAttachments(attachments)
		tracker.SetAttachments(attachments)
		if req.Messages[len(req.Messages)-1].Role == "tool" {
			tracker.MarkToolResume()
		}

		ctx, cancel := context.WithTimeout(r.Context(), budget)
		defer cancel()

		reqLogger := logger.With("remote_addr", r.RemoteAddr, "user_agent", r.UserAgent())
		reqLogger.Info("chat completion request",
			"model", req.Model,
			"stream", req.Stream,
			"messages", len(req.Messages),
			"tools", len(req.Tools),
		)

		if req.Stream {
			handleStreaming(ctx, w, client, body, &req, opts.SSEKeepAlive, reqLogger)
		} else {
			handleNonStreaming(ctx, w, client, body, &req, reqLogger)
		}
	}
}

// readBody reads the request body up to maxRequestBodySize. On failure it
// writes the error response and returns false.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodySize))
	if err == nil {
		return data, true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		oai.WriteError(w, http.StatusRequestEntityTooLarge, "request body too large", "invalid_request_error")
	} else {
		oai.WriteError(w, http.StatusBadRequest, "invalid request body: "+err.Error(), "invalid_request_error")
	}
	return nil, false
}

func requestedReasoningEffort(req *oai.ChatCompletionRequest) string {
	if req.ReasoningEffort == nil {
		return ""
	}
	return *req.ReasoningEffort
}

// checkMessages rejects requests Copilot would reject with an unhelpful
// error: tool results whose call is not in the request (earlier versions of
// this server kept tool sessions alive between requests and accepted bare
// tool results), and documents sent as image_url parts.
func checkMessages(messages []oai.Message) error {
	calls := map[string]bool{}
	for _, m := range messages {
		for _, tc := range m.ToolCalls {
			calls[tc.ID] = true
		}
		if m.Role == "tool" && !calls[m.ToolCallID] {
			return fmt.Errorf("tool message %s has no preceding assistant message with a matching tool_calls entry; send the full conversation history", m.ToolCallID)
		}
		for _, p := range m.Content.ImageParts() {
			if mime, ok := strings.CutPrefix(p.ImageURL.URL, "data:"); ok && !strings.HasPrefix(mime, "image/") {
				mime, _, _ = strings.Cut(mime, ";")
				return fmt.Errorf("image_url parts must use an image/* MIME type (got %q); use a `file` content part for documents like PDFs", mime)
			}
		}
	}
	return nil
}

func countAttachments(messages []oai.Message) int {
	n := 0
	for _, m := range messages {
		n += len(m.Content.ImageParts()) + len(m.Content.FileParts())
	}
	return n
}

func handleNonStreaming(ctx context.Context, w http.ResponseWriter, client chatClient, body map[string]json.RawMessage, req *oai.ChatCompletionRequest, logger *slog.Logger) {
	start := time.Now()
	stream, err := client.ChatCompletion(ctx, body)
	if err != nil {
		writeFailure(ctx, w, nil, err, req, start, logger)
		return
	}
	defer stream.Close()

	var acc accumulator
	var names toolNames
	tracker := observe.From(ctx)
	defer func() {
		names.record(tracker)
		// Usage is a running total; meter the last report, also on failure.
		copilot.RecordUsage(ctx, req.Model, acc.usage)
	}()
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeFailure(ctx, w, nil, err, req, start, logger)
			return
		}
		observeChunk(tracker, chunk)
		names.add(chunk)
		acc.add(chunk)
	}

	metrics.RecordCompletion(req.Model, false, "success", time.Since(start))
	oai.WriteJSON(w, http.StatusOK, acc.response(req.Model))
}

func handleStreaming(ctx context.Context, w http.ResponseWriter, client chatClient, body map[string]json.RawMessage, req *oai.ChatCompletionRequest, keepAlive time.Duration, logger *slog.Logger) {
	start := time.Now()
	// Copilot rejects invalid requests before streaming, so the client still
	// gets a real HTTP status for them.
	stream, err := client.ChatCompletion(ctx, body)
	if err != nil {
		writeFailure(ctx, w, nil, err, req, start, logger)
		return
	}
	defer stream.Close()

	sse, err := oai.NewSSEWriter(w)
	if err != nil {
		metrics.RecordCompletion(req.Model, true, "error", time.Since(start))
		oai.WriteError(w, http.StatusInternalServerError, "streaming not supported", "server_error")
		return
	}
	defer sse.Close()
	sse.StartKeepAlive(keepAlive)

	id, created := oai.NewCompletionID(), oai.NowUnix()
	chunkOf := func(delta *oai.DeltaMessage, finish *string) oai.ChatCompletionChunk {
		return oai.ChatCompletionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: req.Model,
			Choices: []oai.Choice{{Index: 0, Delta: delta, FinishReason: finish}},
		}
	}
	var writeErr error
	write := func(v any) {
		if writeErr != nil {
			return
		}
		if err := sse.WriteEvent(v); err != nil {
			writeErr = err
		}
	}
	write(chunkOf(&oai.DeltaMessage{Role: "assistant"}, nil))

	tracker := observe.From(ctx)
	var names toolNames
	var usage *copilot.Usage
	defer func() {
		names.record(tracker)
		// Usage is a running total; meter the last report, also on failure.
		copilot.RecordUsage(ctx, req.Model, usage)
	}()
	for writeErr == nil {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeFailure(ctx, w, sse, err, req, start, logger)
			return
		}
		observeChunk(tracker, chunk)
		names.add(chunk)
		if delta := deltaOf(chunk); delta != nil {
			write(chunkOf(delta, nil))
		}
		if chunk.FinishReason != "" {
			write(chunkOf(&oai.DeltaMessage{}, oai.StringPtr(chunk.FinishReason)))
		}
		if chunk.Usage != nil {
			usage = chunk.Usage
		}
	}
	if req.StreamOptions != nil && req.StreamOptions.IncludeUsage && usage != nil {
		write(oai.ChatCompletionChunk{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: req.Model,
			Choices: []oai.Choice{}, Usage: usageOf(usage),
		})
	}
	if writeErr == nil {
		writeErr = sse.WriteDone()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		writeFailure(ctx, w, sse, ctx.Err(), req, start, logger)
		return
	}
	if writeErr != nil || ctx.Err() != nil {
		// Closing the stream (deferred) stops the upstream completion.
		metrics.RecordCompletion(req.Model, true, "error", time.Since(start))
		if ctx.Err() == nil {
			tracker.Error("client_write_failed", "failed to deliver the response to the client")
		}
		logger.Warn("response not delivered to the client", "error", writeErr, "cause", ctx.Err(), "elapsed", time.Since(start).String())
		return
	}
	metrics.RecordCompletion(req.Model, true, "success", time.Since(start))
}

// deltaOf converts a chunk's content and tool-call fragments; nil when it
// carries none.
func deltaOf(c copilot.Chunk) *oai.DeltaMessage {
	if c.Content == "" && c.Refusal == "" && c.Reasoning == "" && len(c.ToolCalls) == 0 {
		return nil
	}
	d := &oai.DeltaMessage{}
	if c.Reasoning != "" {
		d.ReasoningContent = &c.Reasoning
	}
	if c.Content != "" {
		d.Content = &c.Content
	}
	if c.Refusal != "" {
		d.Refusal = &c.Refusal
	}
	for _, tc := range c.ToolCalls {
		td := oai.ToolCallDelta{Index: tc.Index, ID: tc.ID, Function: &oai.FunctionCallDelta{Name: tc.Name, Arguments: tc.Arguments}}
		if tc.ID != "" {
			td.Type = "function"
		}
		d.ToolCalls = append(d.ToolCalls, td)
	}
	return d
}

// observeChunk records first-token timing. It never records content or
// arguments.
func observeChunk(t *observe.Tracker, c copilot.Chunk) {
	if c.Content != "" || c.Refusal != "" || c.Reasoning != "" || len(c.ToolCalls) > 0 {
		t.FirstToken()
	}
}

// toolNames assembles tool-call names from their fragments, by call index.
type toolNames []string

// maxToolCalls bounds the tool-call index accepted from upstream.
const maxToolCalls = 256

func (n *toolNames) add(c copilot.Chunk) {
	for _, tc := range c.ToolCalls {
		if tc.Index < 0 || tc.Index >= maxToolCalls {
			continue
		}
		for len(*n) <= tc.Index {
			*n = append(*n, "")
		}
		(*n)[tc.Index] += tc.Name
	}
}

// record adds each complete tool name to the activity record once.
func (n toolNames) record(t *observe.Tracker) {
	for _, name := range n {
		if name != "" {
			t.ToolCall(name)
		}
	}
}

// accumulator assembles streamed chunks into one response.
type accumulator struct {
	content   []byte
	refusal   []byte
	reasoning []byte
	calls     []oai.ToolCall
	finish    string
	usage     *copilot.Usage
}

func (a *accumulator) add(c copilot.Chunk) {
	a.content = append(a.content, c.Content...)
	a.refusal = append(a.refusal, c.Refusal...)
	a.reasoning = append(a.reasoning, c.Reasoning...)
	for _, tc := range c.ToolCalls {
		if tc.Index < 0 || tc.Index >= maxToolCalls {
			continue
		}
		for len(a.calls) <= tc.Index {
			a.calls = append(a.calls, oai.ToolCall{Type: "function"})
		}
		call := &a.calls[tc.Index]
		if tc.ID != "" {
			call.ID = tc.ID
		}
		// Fragments concatenate, as in the OpenAI SDKs' stream accumulators.
		call.Function.Name += tc.Name
		call.Function.Arguments += tc.Arguments
	}
	if c.FinishReason != "" {
		a.finish = c.FinishReason
	}
	if c.Usage != nil {
		a.usage = c.Usage
	}
}

func (a *accumulator) response(model string) oai.ChatCompletionResponse {
	finish := a.finish
	if finish == "" {
		finish = "stop"
	}
	msg := &oai.Message{Role: "assistant", Content: oai.NewTextContent(string(a.content)), ToolCalls: a.calls}
	if len(a.refusal) > 0 {
		refusal := string(a.refusal)
		msg.Refusal = &refusal
	}
	if len(a.reasoning) > 0 {
		reasoning := string(a.reasoning)
		msg.ReasoningContent = &reasoning
	}
	return oai.ChatCompletionResponse{
		ID: oai.NewCompletionID(), Object: "chat.completion", Created: oai.NowUnix(), Model: model,
		Choices: []oai.Choice{{Index: 0, Message: msg, FinishReason: oai.StringPtr(finish)}},
		Usage:   usageOf(a.usage),
	}
}
