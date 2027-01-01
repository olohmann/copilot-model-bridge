package copilot

import (
	"encoding/json"
	"net/http"
	"strings"
)

// chatRequest is the part of a Chat Completions request that the Responses
// adapter maps. Fields without a Responses equivalent are checked so they are
// rejected instead of silently dropped.
type chatRequest struct {
	Model               string          `json:"model"`
	Messages            []chatMessage   `json:"messages"`
	Tools               []chatTool      `json:"tools"`
	ToolChoice          json.RawMessage `json:"tool_choice"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls"`
	ReasoningEffort     *string         `json:"reasoning_effort"`
	Temperature         *float64        `json:"temperature"`
	TopP                *float64        `json:"top_p"`
	MaxTokens           *int            `json:"max_tokens"`
	MaxCompletionTokens *int            `json:"max_completion_tokens"`
	ResponseFormat      *struct {
		Type       string `json:"type"`
		JSONSchema *struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Schema      json.RawMessage `json:"schema"`
			Strict      *bool           `json:"strict,omitempty"`
		} `json:"json_schema"`
	} `json:"response_format"`
	Stop             json.RawMessage `json:"stop"`
	PresencePenalty  *float64        `json:"presence_penalty"`
	FrequencyPenalty *float64        `json:"frequency_penalty"`
	Logprobs         *bool           `json:"logprobs"`
	LogitBias        json.RawMessage `json:"logit_bias"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type chatTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Strict      *bool           `json:"strict,omitempty"`
	} `json:"function"`
}

type contentPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL *struct {
		URL    string `json:"url"`
		Detail string `json:"detail"`
	} `json:"image_url"`
	File *struct {
		FileData string `json:"file_data"`
		FileID   string `json:"file_id"`
		Filename string `json:"filename"`
	} `json:"file"`
}

func isNull(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

// parseContent decodes message content: a string, null, or content parts.
func parseContent(raw json.RawMessage) ([]contentPart, error) {
	if isNull(raw) {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil, nil
		}
		return []contentPart{{Type: "text", Text: s}}, nil
	}
	var parts []contentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, invalidRequest("invalid message content")
	}
	return parts, nil
}

func textOf(parts []contentPart) string {
	var texts []string
	for _, p := range parts {
		if p.Type == "text" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// checkUnsupported rejects options that have no equivalent in a translated
// request. Default values are accepted.
func checkUnsupported(req *chatRequest, unsupported func(string) error, rejectStop bool) error {
	if rejectStop && !isNull(req.Stop) && string(req.Stop) != `""` && string(req.Stop) != "[]" {
		return unsupported("stop")
	}
	if req.PresencePenalty != nil && *req.PresencePenalty != 0 {
		return unsupported("presence_penalty")
	}
	if req.FrequencyPenalty != nil && *req.FrequencyPenalty != 0 {
		return unsupported("frequency_penalty")
	}
	if req.Logprobs != nil && *req.Logprobs {
		return unsupported("logprobs")
	}
	if !isNull(req.LogitBias) && string(req.LogitBias) != "{}" {
		return unsupported("logit_bias")
	}
	return nil
}

// toResponsesRequest translates a Chat Completions request into a streaming
// Responses API request.
// summaries requests reasoning summaries; set it for reasoning models only.
func toResponsesRequest(body map[string]json.RawMessage, summaries bool) (map[string]any, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, invalidRequest("invalid request")
	}
	var req chatRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, invalidRequest("invalid request body: %v", err)
	}
	unsupported := func(field string) error {
		return invalidRequest("%s is not supported for model %q, which is served by the Responses API", field, req.Model)
	}
	if err := checkUnsupported(&req, unsupported, true); err != nil {
		return nil, err
	}

	out := map[string]any{"model": req.Model, "stream": true, "store": false}
	input := make([]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		items, err := toResponsesItems(m)
		if err != nil {
			return nil, err
		}
		input = append(input, items...)
	}
	out["input"] = input

	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			if t.Type != "function" {
				return nil, unsupported("tool type " + t.Type)
			}
			tool := map[string]any{"type": "function", "name": t.Function.Name}
			if t.Function.Description != "" {
				tool["description"] = t.Function.Description
			}
			if !isNull(t.Function.Parameters) {
				tool["parameters"] = t.Function.Parameters
			}
			if t.Function.Strict != nil {
				tool["strict"] = *t.Function.Strict
			}
			tools = append(tools, tool)
		}
		out["tools"] = tools
	}
	if !isNull(req.ToolChoice) {
		var mode string
		var named struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		switch {
		case json.Unmarshal(req.ToolChoice, &mode) == nil:
			out["tool_choice"] = mode
		case json.Unmarshal(req.ToolChoice, &named) == nil && named.Function.Name != "":
			out["tool_choice"] = map[string]string{"type": "function", "name": named.Function.Name}
		default:
			return nil, invalidRequest("invalid tool_choice")
		}
	}
	if req.ParallelToolCalls != nil {
		out["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	reasoning := map[string]string{}
	if req.ReasoningEffort != nil {
		reasoning["effort"] = *req.ReasoningEffort
	}
	if summaries {
		// Summaries are the only reasoning text the Responses API returns;
		// request them like the Chat Completions API's reasoning_text.
		reasoning["summary"] = "auto"
	}
	if len(reasoning) > 0 {
		out["reasoning"] = reasoning
	}
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if req.MaxCompletionTokens != nil {
		out["max_output_tokens"] = responsesOutputLimit(*req.MaxCompletionTokens)
	} else if req.MaxTokens != nil {
		out["max_output_tokens"] = responsesOutputLimit(*req.MaxTokens)
	}
	if rf := req.ResponseFormat; rf != nil {
		switch rf.Type {
		case "", "text":
		case "json_object":
			out["text"] = map[string]any{"format": map[string]string{"type": "json_object"}}
		case "json_schema":
			if rf.JSONSchema == nil {
				return nil, invalidRequest("response_format.json_schema is required")
			}
			format := map[string]any{"type": "json_schema", "name": rf.JSONSchema.Name, "schema": rf.JSONSchema.Schema}
			if rf.JSONSchema.Description != "" {
				format["description"] = rf.JSONSchema.Description
			}
			// /responses defaults to strict; Chat Completions does not.
			strict := false
			if rf.JSONSchema.Strict != nil {
				strict = *rf.JSONSchema.Strict
			}
			format["strict"] = strict
			out["text"] = map[string]any{"format": format}
		default:
			return nil, unsupported("response_format " + rf.Type)
		}
	}
	return out, nil
}

// minResponsesOutput is the lowest max_output_tokens the Responses API accepts.
const minResponsesOutput = 16

// responsesOutputLimit raises small limits, which Chat Completions allows
// (e.g. probes with max_tokens 1), to the Responses API's minimum. Invalid
// limits are left for Copilot to report.
func responsesOutputLimit(n int) int {
	if n > 0 && n < minResponsesOutput {
		return minResponsesOutput
	}
	return n
}

func toResponsesItems(m chatMessage) ([]any, error) {
	parts, err := parseContent(m.Content)
	if err != nil {
		return nil, err
	}
	switch m.Role {
	case "system", "developer", "user":
		content := make([]any, 0, len(parts))
		for _, p := range parts {
			switch p.Type {
			case "text":
				if p.Text != "" {
					content = append(content, map[string]string{"type": "input_text", "text": p.Text})
				}
			case "image_url":
				if p.ImageURL == nil {
					return nil, invalidRequest("image_url part requires image_url")
				}
				detail := p.ImageURL.Detail
				if detail == "" {
					detail = "auto"
				}
				content = append(content, map[string]string{"type": "input_image", "image_url": p.ImageURL.URL, "detail": detail})
			case "file":
				if err := checkFilePart(p); err != nil {
					return nil, err
				}
				file := map[string]string{"type": "input_file", "file_data": p.File.FileData, "filename": p.File.Filename}
				if p.File.Filename == "" {
					// Inline files require a filename.
					mime, _, _ := parseDataURI(p.File.FileData)
					_, ext, _ := strings.Cut(mime, "/")
					file["filename"] = "attachment." + ext
				}
				content = append(content, file)
			default:
				return nil, invalidRequest("content part type %q is not supported", p.Type)
			}
		}
		if len(content) == 0 {
			return nil, nil // the Responses API rejects empty messages
		}
		return []any{map[string]any{"type": "message", "role": m.Role, "content": content}}, nil
	case "assistant":
		var items []any
		if text := textOf(parts); text != "" {
			items = append(items, map[string]any{
				"type": "message", "role": "assistant",
				"content": []map[string]string{{"type": "output_text", "text": text}},
			})
		}
		for _, tc := range m.ToolCalls {
			items = append(items, map[string]string{
				"type": "function_call", "call_id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments,
			})
		}
		return items, nil
	case "tool":
		return []any{map[string]string{"type": "function_call_output", "call_id": m.ToolCallID, "output": textOf(parts)}}, nil
	default:
		return nil, invalidRequest("message role %q is not supported", m.Role)
	}
}

// responsesDecoder maps Responses API stream events to chat chunks.
type responsesDecoder struct {
	tools    map[int]int // output_index -> tool call index
	argsSeen map[int]bool
}

func newResponsesDecoder() *responsesDecoder {
	return &responsesDecoder{tools: map[int]int{}, argsSeen: map[int]bool{}}
}

type responsesEvent struct {
	Type        string `json:"type"`
	OutputIndex int    `json:"output_index"`
	Delta       string `json:"delta"`
	Item        *struct {
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"item"`
	Response *struct {
		Usage *struct {
			InputTokens        int64 `json:"input_tokens"`
			OutputTokens       int64 `json:"output_tokens"`
			InputTokensDetails *struct {
				CachedTokens     int64 `json:"cached_tokens"`
				CacheWriteTokens int64 `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
			OutputTokensDetails *struct {
				ReasoningTokens int64 `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Error *apiError `json:"error"`
	} `json:"response"`
	CopilotUsage *copilotUsage `json:"copilot_usage"`
	// Set on "error" events, nested or at the top level.
	Error   *apiError `json:"error"`
	Message string    `json:"message"`
	Code    any       `json:"code"`
}

// usage returns the usage of a terminal event; nil when it reports none.
func (ev *responsesEvent) usage() *Usage {
	r := ev.Response
	if r == nil || r.Usage == nil {
		return nil
	}
	u := &Usage{InputTokens: r.Usage.InputTokens, OutputTokens: r.Usage.OutputTokens}
	if d := r.Usage.InputTokensDetails; d != nil {
		u.CacheReadTokens = d.CachedTokens
		u.CacheWriteTokens = d.CacheWriteTokens
	}
	if d := r.Usage.OutputTokensDetails; d != nil {
		u.ReasoningTokens = d.ReasoningTokens
	}
	ev.CopilotUsage.apply(u)
	return u
}

func (d *responsesDecoder) decode(data []byte) ([]Chunk, bool, error) {
	var ev responsesEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, false, &Error{Status: http.StatusBadGateway, Type: "server_error", Message: "invalid Copilot stream event"}
	}
	switch ev.Type {
	case "response.output_text.delta":
		return []Chunk{{Content: ev.Delta}}, false, nil
	case "response.refusal.delta":
		return []Chunk{{Refusal: ev.Delta}}, false, nil
	case "response.reasoning_summary_text.delta":
		return []Chunk{{Reasoning: ev.Delta}}, false, nil
	case "response.output_item.added":
		// Custom tools (free-form input, e.g. Codex's apply_patch) only occur
		// in relayed Responses requests; they are reported by name.
		if ev.Item == nil || ev.Item.Type != "function_call" && ev.Item.Type != "custom_tool_call" {
			return nil, false, nil
		}
		index := len(d.tools)
		d.tools[ev.OutputIndex] = index
		d.argsSeen[ev.OutputIndex] = ev.Item.Arguments != ""
		return []Chunk{{ToolCalls: []ToolCallDelta{{Index: index, ID: ev.Item.CallID, Name: ev.Item.Name, Arguments: ev.Item.Arguments}}}}, false, nil
	case "response.function_call_arguments.delta":
		index, ok := d.tools[ev.OutputIndex]
		if !ok || ev.Delta == "" {
			return nil, false, nil
		}
		d.argsSeen[ev.OutputIndex] = true
		return []Chunk{{ToolCalls: []ToolCallDelta{{Index: index, Arguments: ev.Delta}}}}, false, nil
	case "response.output_item.done":
		// Arguments that were never streamed arrive with the finished item.
		index, ok := d.tools[ev.OutputIndex]
		if !ok || d.argsSeen[ev.OutputIndex] || ev.Item == nil || ev.Item.Arguments == "" {
			return nil, false, nil
		}
		d.argsSeen[ev.OutputIndex] = true
		return []Chunk{{ToolCalls: []ToolCallDelta{{Index: index, Arguments: ev.Item.Arguments}}}}, false, nil
	case "response.completed", "response.incomplete":
		finish := "stop"
		if len(d.tools) > 0 {
			finish = "tool_calls"
		}
		if ev.Type == "response.incomplete" {
			finish = "length"
			if r := ev.Response; r != nil && r.IncompleteDetails != nil && r.IncompleteDetails.Reason == "content_filter" {
				finish = "content_filter"
			}
		}
		chunk := Chunk{FinishReason: finish, Usage: ev.usage()}
		return []Chunk{chunk}, true, nil
	case "response.failed":
		var chunks []Chunk
		if u := ev.usage(); u != nil {
			chunks = []Chunk{{Usage: u}}
		}
		if r := ev.Response; r != nil && r.Error != nil {
			return chunks, true, r.Error.toError(http.StatusInternalServerError)
		}
		return chunks, true, &Error{Status: http.StatusInternalServerError, Type: "server_error", Message: "Copilot response failed"}
	case "error":
		if ev.Error != nil {
			return nil, true, ev.Error.toError(http.StatusInternalServerError)
		}
		return nil, true, (&apiError{Message: ev.Message, Code: ev.Code}).toError(http.StatusInternalServerError)
	}
	return nil, false, nil
}
