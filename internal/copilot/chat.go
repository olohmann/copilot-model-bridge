package copilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
)

// Usage is the token usage Copilot reported for one completion.
type Usage struct {
	// InputTokens is the whole prompt, including cache reads and writes.
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	// ReasoningTokens are part of OutputTokens.
	ReasoningTokens int64
	// NanoAIU is the billed cost in nano AI units; zero when not reported.
	NanoAIU float64
}

// copilotUsage is Copilot's metering extension, sent on the event that
// carries the usage of every endpoint.
type copilotUsage struct {
	TokenDetails []struct {
		TokenType  string `json:"token_type"`
		TokenCount int64  `json:"token_count"`
	} `json:"token_details"`
	TotalNanoAIU float64 `json:"total_nano_aiu"`
}

// apply adds cache writes and cost, which only the extension reports on
// every endpoint.
func (cu *copilotUsage) apply(u *Usage) {
	if cu == nil || u == nil {
		return
	}
	u.NanoAIU = cu.TotalNanoAIU
	for _, d := range cu.TokenDetails {
		if d.TokenType == "cache_write" {
			u.CacheWriteTokens = d.TokenCount
		}
	}
}

// ToolCallDelta is a fragment of a tool call. Index identifies the call;
// ID and Name arrive with its first fragment.
type ToolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

// Chunk is one normalized streaming update of a chat completion.
type Chunk struct {
	Content string
	Refusal string
	// Reasoning is the model's reasoning text (or summary), when Copilot
	// provides it.
	Reasoning    string
	ToolCalls    []ToolCallDelta
	FinishReason string
	Usage        *Usage
}

// Stream is an in-progress chat completion. Recv returns io.EOF after the
// final chunk. Close must be called.
type Stream struct {
	body     io.ReadCloser
	events   *sseReader
	decode   func(data []byte) ([]Chunk, bool, error)
	pending  []Chunk
	done     bool
	finished bool
	err      error // returned once pending chunks are drained
}

// Recv returns the next chunk. A failure reported mid-stream is an *Error.
func (s *Stream) Recv() (Chunk, error) {
	for len(s.pending) == 0 {
		if s.done {
			switch {
			case s.err != nil:
				return Chunk{}, s.err
			case !s.finished:
				// The stream ended, cleanly or with a terminal marker, but
				// without a finish reason: the completion is truncated.
				return Chunk{}, &Error{Status: http.StatusBadGateway, Type: "server_error", Message: "Copilot stream ended before the completion finished"}
			}
			return Chunk{}, io.EOF
		}
		data, err := s.events.next()
		if err != nil {
			s.done = true
			if !errors.Is(err, io.EOF) {
				s.err = err
			}
			continue
		}
		// A failing event may still carry usage; it is delivered before the
		// error so the work done is metered.
		chunks, done, err := s.decode(data)
		s.done = done || err != nil
		s.err = err
		s.pending = append(s.pending, chunks...)
	}
	chunk := s.pending[0]
	s.pending = s.pending[1:]
	if chunk.FinishReason != "" {
		s.finished = true
	}
	return chunk, nil
}

// Close releases the upstream connection.
func (s *Stream) Close() error { return s.body.Close() }

// ChatCompletion starts a chat completion. body is an OpenAI Chat Completions
// request object whose "model" is set. The request is sent to the endpoint
// the model supports: forwarded natively to /chat/completions, or translated
// for /responses. The upstream call always streams; callers that need a
// single response aggregate the chunks. A request Copilot rejects returns an
// *Error carrying its status.
func (c *Client) ChatCompletion(ctx context.Context, body map[string]json.RawMessage) (*Stream, error) {
	var model string
	if err := json.Unmarshal(body["model"], &model); err != nil || model == "" {
		return nil, invalidRequest("model is required")
	}
	// Streams carry a single choice.
	if raw, ok := body["n"]; ok {
		var n *int
		if json.Unmarshal(raw, &n) != nil || n != nil && *n != 1 {
			return nil, invalidRequest("n must be 1")
		}
	}

	initiator := initiatorOf(body)
	m, listed, err := c.lookupModel(ctx, model)
	if e, ok := AsError(err); ok && e.Status == http.StatusUnauthorized {
		return nil, e
	}
	if err != nil {
		c.logger.Warn("model catalog unavailable; using /chat/completions", "model", model, "error", err)
	}
	if listed && m.ID != model {
		body = maps.Clone(body)
		body["model"], _ = json.Marshal(m.ID)
	}
	schema := wantsSchema(body)
	if listed && schema && !m.StructuredOutputs {
		return nil, invalidRequest("model %q does not support structured outputs (response_format json_schema)", model)
	}
	// Unlisted models are forwarded as-is so Copilot reports the error.
	switch route := routeFor(m, listed, hasFileParts(body), schema); route {
	case "/responses":
		req, err := toResponsesRequest(body, len(m.ReasoningEfforts) > 0)
		if err != nil {
			return nil, err
		}
		return c.startStream(ctx, route, req, initiator, newResponsesDecoder().decode)
	case "/v1/messages":
		maxOutput := 0
		if m.MaxOutputTokens != nil {
			maxOutput = *m.MaxOutputTokens
		}
		req, err := toMessagesRequest(body, maxOutput)
		if err != nil {
			return nil, err
		}
		return c.startStream(ctx, route, req, initiator, newMessagesDecoder().decode)
	case "":
		if hasFileParts(body) {
			return nil, invalidRequest("file content parts are not supported for model %q", model)
		}
		return nil, invalidRequest("model %q is not available for chat completions", model)
	}

	req := make(map[string]any, len(body)+2)
	for k, v := range body {
		req[k] = v
	}
	req["stream"] = true
	req["stream_options"] = map[string]bool{"include_usage": true}
	return c.startStream(ctx, "/chat/completions", req, initiator, decodeChatChunk)
}

// initiatorOf reports who initiated a request, for Copilot's X-Initiator
// header: "user" when the conversation ends with a user turn, "agent" when it
// continues the model's own work, e.g. by delivering tool results. Copilot
// counts only user-initiated requests as prompts.
func initiatorOf(body map[string]json.RawMessage) string {
	var messages []struct {
		Role string `json:"role"`
	}
	if json.Unmarshal(body["messages"], &messages) == nil && len(messages) > 0 {
		if role := messages[len(messages)-1].Role; role == "tool" || role == "assistant" {
			return "agent"
		}
	}
	return "user"
}

// routeFor picks the upstream endpoint for a model: native
// /chat/completions when possible, /responses for models that only speak it,
// and /responses or the Messages API for file attachments, which
// /chat/completions does not accept, and for JSON schemas, which
// /chat/completions silently ignores. It returns "" when no endpoint fits.
func routeFor(m Model, listed, files, schema bool) string {
	if !listed {
		return "/chat/completions"
	}
	switch {
	case (files || schema) && m.Supports("/responses"):
		return "/responses"
	case (files || schema) && m.Supports("/v1/messages"):
		return "/v1/messages"
	case files:
		return ""
	case m.Supports("/chat/completions"):
		return "/chat/completions"
	case m.Supports("/responses"):
		return "/responses"
	}
	return ""
}

// wantsSchema reports whether a request asks for JSON-schema output.
func wantsSchema(body map[string]json.RawMessage) bool {
	var rf struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(body["response_format"], &rf) == nil && rf.Type == "json_schema"
}

func (c *Client) startStream(ctx context.Context, path string, req any, initiator string, decode func([]byte) ([]Chunk, bool, error)) (*Stream, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, invalidRequest("invalid request: %v", err)
	}
	resp, err := c.do(ctx, http.MethodPost, path, payload, "text/event-stream", initiator)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, errorFromResponse(resp)
	}
	return &Stream{body: resp.Body, events: newSSEReader(resp.Body), decode: decode}, nil
}

// chatChunk is a /chat/completions stream chunk.
type chatChunk struct {
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Content   *string `json:"content"`
			Refusal   *string `json:"refusal"`
			Reasoning *string `json:"reasoning_text"`
			ToolCalls []struct {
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
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionTokensDetails *struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
	CopilotUsage *copilotUsage `json:"copilot_usage"`
	Error        *apiError     `json:"error"`
}

func decodeChatChunk(data []byte) ([]Chunk, bool, error) {
	if string(bytes.TrimSpace(data)) == "[DONE]" {
		return nil, true, nil
	}
	var raw chatChunk
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, &Error{Status: http.StatusBadGateway, Type: "server_error", Message: "invalid Copilot stream event"}
	}
	if raw.Error != nil {
		return nil, true, raw.Error.toError(http.StatusInternalServerError)
	}
	var out Chunk
	for _, choice := range raw.Choices {
		if choice.Index != 0 {
			continue
		}
		if choice.Delta.Content != nil {
			out.Content += *choice.Delta.Content
		}
		if choice.Delta.Refusal != nil {
			out.Refusal += *choice.Delta.Refusal
		}
		if choice.Delta.Reasoning != nil {
			out.Reasoning += *choice.Delta.Reasoning
		}
		for _, tc := range choice.Delta.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, ToolCallDelta{
				Index: tc.Index, ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments,
			})
		}
		if choice.FinishReason != nil {
			out.FinishReason = *choice.FinishReason
		}
	}
	if u := raw.Usage; u != nil {
		out.Usage = &Usage{InputTokens: u.PromptTokens, OutputTokens: u.CompletionTokens}
		if u.PromptTokensDetails != nil {
			out.Usage.CacheReadTokens = u.PromptTokensDetails.CachedTokens
		}
		if u.CompletionTokensDetails != nil {
			out.Usage.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
		}
		raw.CopilotUsage.apply(out.Usage)
	}
	if out.Content == "" && out.Refusal == "" && out.Reasoning == "" && len(out.ToolCalls) == 0 && out.FinishReason == "" && out.Usage == nil {
		return nil, false, nil
	}
	return []Chunk{out}, false, nil
}

// sseReader reads the data payloads of a Server-Sent Events stream.
type sseReader struct{ r *bufio.Reader }

func newSSEReader(r io.Reader) *sseReader { return &sseReader{r: bufio.NewReaderSize(r, 64<<10)} }

// next returns the data of the next event, joining multi-line data.
func (s *sseReader) next() ([]byte, error) {
	var data []byte
	has := false
	for {
		line, err := s.r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			// A read failure can cut a line short; never decode it.
			return nil, err
		}
		if line == "" && err != nil {
			if has {
				return data, nil
			}
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if has {
				return data, nil
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "data:"):
			v := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			if has {
				data = append(data, '\n')
			}
			data = append(data, v...)
			has = true
		}
		if err != nil {
			if has {
				return data, nil
			}
			return nil, err
		}
	}
}
