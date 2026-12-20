package copilot

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

// The Messages adapter serves requests with file content parts (e.g. PDFs)
// for models whose /chat/completions endpoint does not accept files but that
// also expose the Anthropic Messages API.

// hasFileParts reports whether any message carries a "file" content part.
func hasFileParts(body map[string]json.RawMessage) bool {
	var messages []struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(body["messages"], &messages) != nil {
		return false
	}
	for _, m := range messages {
		parts, err := parseContent(m.Content)
		if err != nil {
			continue
		}
		for _, p := range parts {
			if p.Type == "file" {
				return true
			}
		}
	}
	return false
}

// parseDataURI splits a base64 data URI into MIME type and payload.
func parseDataURI(uri string) (mime, data string, ok bool) {
	rest, found := strings.CutPrefix(uri, "data:")
	if !found {
		return "", "", false
	}
	meta, payload, found := strings.Cut(rest, ",")
	if !found {
		return "", "", false
	}
	mime, enc, _ := strings.Cut(meta, ";")
	if enc != "base64" {
		return "", "", false
	}
	return mime, payload, true
}

// checkFilePart validates a file content part: Copilot has no Files API, so
// the file must be inline.
func checkFilePart(p contentPart) error {
	if p.File == nil || p.File.FileID != "" || p.File.FileData == "" {
		return invalidRequest("file parts require file.file_data as a data: URI; file_id is not supported")
	}
	if _, _, ok := parseDataURI(p.File.FileData); !ok {
		return invalidRequest("file.file_data must be a data:<mime>;base64,... URI")
	}
	return nil
}

// toMessagesRequest translates a Chat Completions request into a streaming
// Anthropic Messages request. maxOutput is used when the request sets no
// output limit, which the Messages API requires.
func toMessagesRequest(body map[string]json.RawMessage, maxOutput int) (map[string]any, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, invalidRequest("invalid request")
	}
	var req chatRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, invalidRequest("invalid request body: %v", err)
	}
	unsupported := func(field string) error {
		return invalidRequest("%s is not supported for model %q with file attachments, which use the Messages API", field, req.Model)
	}
	if err := checkUnsupported(&req, unsupported, false); err != nil {
		return nil, err
	}

	out := map[string]any{"model": req.Model, "stream": true}
	var system []string
	var messages []map[string]any
	add := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		if n := len(messages); n > 0 && messages[n-1]["role"] == role {
			messages[n-1]["content"] = append(messages[n-1]["content"].([]any), blocks...)
			return
		}
		messages = append(messages, map[string]any{"role": role, "content": blocks})
	}
	for _, m := range req.Messages {
		parts, err := parseContent(m.Content)
		if err != nil {
			return nil, err
		}
		switch m.Role {
		case "system", "developer":
			if text := textOf(parts); text != "" {
				system = append(system, text)
			}
		case "user":
			blocks, err := toMessagesBlocks(parts)
			if err != nil {
				return nil, err
			}
			add("user", blocks)
		case "assistant":
			var blocks []any
			if text := textOf(parts); text != "" {
				blocks = append(blocks, map[string]string{"type": "text", "text": text})
			}
			for _, tc := range m.ToolCalls {
				input := json.RawMessage(tc.Function.Arguments)
				if isNull(input) || !json.Valid(input) {
					input = json.RawMessage("{}")
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": input})
			}
			add("assistant", blocks)
		case "tool":
			add("user", []any{map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": textOf(parts)}})
		default:
			return nil, invalidRequest("message role %q is not supported", m.Role)
		}
	}
	if len(system) > 0 {
		out["system"] = strings.Join(system, "\n\n")
	}
	out["messages"] = messages

	maxTokens := maxOutput
	if req.MaxCompletionTokens != nil {
		maxTokens = *req.MaxCompletionTokens
	} else if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	out["max_tokens"] = maxTokens
	if req.Temperature != nil {
		out["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		out["top_p"] = *req.TopP
	}
	if !isNull(req.Stop) {
		var one string
		var many []string
		switch {
		case json.Unmarshal(req.Stop, &one) == nil:
			if one != "" {
				out["stop_sequences"] = []string{one}
			}
		case json.Unmarshal(req.Stop, &many) == nil:
			if len(many) > 0 {
				out["stop_sequences"] = many
			}
		default:
			return nil, invalidRequest("invalid stop")
		}
	}

	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			if t.Type != "function" {
				return nil, unsupported("tool type " + t.Type)
			}
			schema := t.Function.Parameters
			if isNull(schema) {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			tool := map[string]any{"name": t.Function.Name, "input_schema": schema}
			if t.Function.Description != "" {
				tool["description"] = t.Function.Description
			}
			if t.Function.Strict != nil {
				tool["strict"] = *t.Function.Strict
			}
			tools = append(tools, tool)
		}
		out["tools"] = tools
	}
	choice := map[string]any{}
	if !isNull(req.ToolChoice) {
		var mode string
		var named struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		switch {
		case json.Unmarshal(req.ToolChoice, &mode) == nil:
			switch mode {
			case "auto":
				choice["type"] = "auto"
			case "required":
				choice["type"] = "any"
			case "none":
				choice["type"] = "none"
			default:
				return nil, invalidRequest("invalid tool_choice %q", mode)
			}
		case json.Unmarshal(req.ToolChoice, &named) == nil && named.Function.Name != "":
			choice["type"], choice["name"] = "tool", named.Function.Name
		default:
			return nil, invalidRequest("invalid tool_choice")
		}
	}
	if req.ParallelToolCalls != nil && !*req.ParallelToolCalls && len(req.Tools) > 0 {
		if choice["type"] == nil {
			choice["type"] = "auto"
		}
		choice["disable_parallel_tool_use"] = true
	}
	if len(choice) > 0 {
		out["tool_choice"] = choice
	}

	config := map[string]any{}
	if req.ReasoningEffort != nil {
		config["effort"] = *req.ReasoningEffort
	}
	if rf := req.ResponseFormat; rf != nil {
		switch rf.Type {
		case "", "text":
		case "json_schema":
			if rf.JSONSchema == nil {
				return nil, invalidRequest("response_format.json_schema is required")
			}
			var schema any
			if err := json.Unmarshal(rf.JSONSchema.Schema, &schema); err != nil {
				return nil, invalidRequest("response_format.json_schema.schema is not valid JSON")
			}
			config["format"] = map[string]any{"type": "json_schema", "schema": closeObjects(schema)}
		default:
			return nil, unsupported("response_format " + rf.Type)
		}
	}
	if len(config) > 0 {
		out["output_config"] = config
	}
	return out, nil
}

func toMessagesBlocks(parts []contentPart) ([]any, error) {
	blocks := make([]any, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text != "" { // the Messages API rejects empty text blocks
				blocks = append(blocks, map[string]string{"type": "text", "text": p.Text})
			}
		case "image_url":
			if p.ImageURL == nil {
				return nil, invalidRequest("image_url part requires image_url")
			}
			if mime, data, ok := parseDataURI(p.ImageURL.URL); ok {
				blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{"type": "base64", "media_type": mime, "data": data}})
			} else {
				blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{"type": "url", "url": p.ImageURL.URL}})
			}
		case "file":
			if err := checkFilePart(p); err != nil {
				return nil, err
			}
			mime, data, _ := parseDataURI(p.File.FileData)
			switch {
			case mime == "application/pdf":
				doc := map[string]any{"type": "document", "source": map[string]string{"type": "base64", "media_type": mime, "data": data}}
				if p.File.Filename != "" {
					doc["title"] = p.File.Filename
				}
				blocks = append(blocks, doc)
			case strings.HasPrefix(mime, "text/"):
				// Copilot accepts only base64 and url document sources, so
				// text files are inlined.
				text, err := base64.StdEncoding.DecodeString(data)
				if err != nil {
					return nil, invalidRequest("invalid base64 in file.file_data")
				}
				name := p.File.Filename
				if name == "" {
					name = "attachment"
				}
				blocks = append(blocks, map[string]string{"type": "text", "text": "<file name=\"" + name + "\">\n" + string(text) + "\n</file>"})
			default:
				return nil, invalidRequest("file type %q is not supported; use PDF or text", mime)
			}
		default:
			return nil, invalidRequest("content part type %q is not supported", p.Type)
		}
	}
	return blocks, nil
}

// messagesDecoder maps Anthropic Messages stream events to chat chunks.
type messagesDecoder struct {
	tools    map[int]int  // content block index -> tool call index
	argsSeen map[int]bool // content block index -> arguments streamed
	input    int64        // uncached input tokens
	usage    Usage
	hasUsage bool
}

func newMessagesDecoder() *messagesDecoder {
	return &messagesDecoder{tools: map[int]int{}, argsSeen: map[int]bool{}}
}

type messagesUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	OutputTokensDetails      *struct {
		ThinkingTokens int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

type messagesEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Usage *messagesUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage        *messagesUsage `json:"usage"`
	CopilotUsage *copilotUsage  `json:"copilot_usage"`
	Error        *apiError      `json:"error"`
}

func (d *messagesDecoder) addUsage(u *messagesUsage) {
	if u == nil {
		return
	}
	d.hasUsage = true
	// Anthropic reports cumulative counts and may omit unchanged fields, so
	// each field keeps its last reported value. input excludes cached tokens.
	set := func(dst *int64, src *int64) {
		if src != nil {
			*dst = *src
		}
	}
	set(&d.input, u.InputTokens)
	set(&d.usage.CacheReadTokens, u.CacheReadInputTokens)
	set(&d.usage.CacheWriteTokens, u.CacheCreationInputTokens)
	d.usage.InputTokens = d.input + d.usage.CacheReadTokens + d.usage.CacheWriteTokens
	set(&d.usage.OutputTokens, u.OutputTokens)
	if u.OutputTokensDetails != nil {
		d.usage.ReasoningTokens = u.OutputTokensDetails.ThinkingTokens
	}
}

// snapshot returns a chunk carrying a copy of the usage so far.
func (d *messagesDecoder) snapshot() Chunk {
	usage := d.usage
	return Chunk{Usage: &usage}
}

func (d *messagesDecoder) decode(data []byte) ([]Chunk, bool, error) {
	if string(data) == "[DONE]" {
		return nil, true, nil
	}
	var ev messagesEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, false, &Error{Status: http.StatusBadGateway, Type: "server_error", Message: "invalid Copilot stream event"}
	}
	switch ev.Type {
	case "message_start":
		// Usage snapshots are emitted as they arrive, so an interrupted
		// stream still meters the work reported so far.
		if ev.Message != nil && ev.Message.Usage != nil {
			d.addUsage(ev.Message.Usage)
			return []Chunk{d.snapshot()}, false, nil
		}
	case "content_block_start":
		if b := ev.ContentBlock; b != nil && b.Type == "tool_use" {
			index := len(d.tools)
			d.tools[ev.Index] = index
			return []Chunk{{ToolCalls: []ToolCallDelta{{Index: index, ID: b.ID, Name: b.Name}}}}, false, nil
		}
	case "content_block_delta":
		if ev.Delta == nil {
			break
		}
		switch ev.Delta.Type {
		case "text_delta":
			return []Chunk{{Content: ev.Delta.Text}}, false, nil
		case "thinking_delta":
			return []Chunk{{Reasoning: ev.Delta.Thinking}}, false, nil
		case "input_json_delta":
			if index, ok := d.tools[ev.Index]; ok && ev.Delta.PartialJSON != "" {
				d.argsSeen[ev.Index] = true
				return []Chunk{{ToolCalls: []ToolCallDelta{{Index: index, Arguments: ev.Delta.PartialJSON}}}}, false, nil
			}
		}
	case "content_block_stop":
		// A call without parameters streams no input; OpenAI clients expect
		// a JSON object.
		if index, ok := d.tools[ev.Index]; ok && !d.argsSeen[ev.Index] {
			d.argsSeen[ev.Index] = true
			return []Chunk{{ToolCalls: []ToolCallDelta{{Index: index, Arguments: "{}"}}}}, false, nil
		}
	case "message_delta":
		d.addUsage(ev.Usage)
		ev.CopilotUsage.apply(&d.usage)
		if ev.Delta != nil && ev.Delta.StopReason != "" {
			finish := "stop"
			switch ev.Delta.StopReason {
			case "tool_use":
				finish = "tool_calls"
			case "max_tokens":
				finish = "length"
			case "refusal":
				finish = "content_filter"
			}
			chunk := d.snapshot()
			chunk.FinishReason = finish
			return []Chunk{chunk}, false, nil
		}
		if ev.Usage != nil || ev.CopilotUsage != nil {
			return []Chunk{d.snapshot()}, false, nil
		}
	case "message_stop":
		return nil, true, nil
	case "error":
		var chunks []Chunk
		if d.hasUsage {
			chunks = []Chunk{d.snapshot()}
		}
		if ev.Error != nil {
			return chunks, true, ev.Error.toError(http.StatusInternalServerError)
		}
		return chunks, true, &Error{Status: http.StatusInternalServerError, Type: "server_error", Message: "Copilot stream failed"}
	}
	return nil, false, nil
}

// closeObjects sets "additionalProperties": false on every object schema that
// leaves it open, which the Messages API requires for structured output. It
// walks only schema keywords, so property names and enum values are left
// alone.
func closeObjects(schema any) any {
	m, ok := schema.(map[string]any)
	if !ok {
		return schema
	}
	_, hasProps := m["properties"]
	if _, set := m["additionalProperties"]; !set && (m["type"] == "object" || hasProps) {
		m["additionalProperties"] = false
	}
	for _, key := range []string{"properties", "patternProperties", "$defs", "definitions"} {
		if sub, ok := m[key].(map[string]any); ok {
			for name, s := range sub {
				sub[name] = closeObjects(s)
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties", "not", "if", "then", "else", "contains"} {
		if s, ok := m[key]; ok {
			m[key] = closeObjects(s)
		}
	}
	for _, key := range []string{"anyOf", "allOf", "oneOf", "prefixItems", "items"} {
		if list, ok := m[key].([]any); ok {
			for i, s := range list {
				list[i] = closeObjects(s)
			}
		}
	}
	return m
}
