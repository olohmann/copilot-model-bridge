package ollama

import (
	"encoding/json"
	"time"
)

// ChatRequest is the Ollama POST /api/chat request body.
type ChatRequest struct {
	Model    string          `json:"model"`
	Messages []Message       `json:"messages"`
	Tools    json.RawMessage `json:"tools,omitempty"`
	Stream   *bool           `json:"stream,omitempty"`
	Options  *Options        `json:"options,omitempty"`
	// Format is "json" or a JSON schema object.
	Format json.RawMessage `json:"format,omitempty"`
	// Think is true, false or a level such as "high".
	Think json.RawMessage `json:"think,omitempty"`
}

// IsStreaming returns true if streaming is requested (default: true).
func (r *ChatRequest) IsStreaming() bool {
	if r.Stream == nil {
		return true
	}
	return *r.Stream
}

// GenerateRequest is the Ollama POST /api/generate request body.
type GenerateRequest struct {
	Model   string   `json:"model"`
	Prompt  string   `json:"prompt"`
	System  string   `json:"system,omitempty"`
	Images  []string `json:"images,omitempty"`
	Stream  *bool    `json:"stream,omitempty"`
	Options *Options `json:"options,omitempty"`
	// Format is "json" or a JSON schema object.
	Format json.RawMessage `json:"format,omitempty"`
	// Think is true, false or a level such as "high".
	Think  json.RawMessage `json:"think,omitempty"`
	Raw    bool            `json:"raw,omitempty"`
	Suffix string          `json:"suffix,omitempty"`
}

// IsStreaming returns true if streaming is requested (default: true).
func (r *GenerateRequest) IsStreaming() bool {
	if r.Stream == nil {
		return true
	}
	return *r.Stream
}

// Message represents a chat message in Ollama format.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Thinking is the model's reasoning, returned when think is enabled.
	Thinking string `json:"thinking,omitempty"`
	// Images are base64-encoded images attached to the message.
	Images []string `json:"images,omitempty"`
	// ToolCalls are the tools an assistant message calls.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolName names the tool whose result a tool message carries.
	ToolName string `json:"tool_name,omitempty"`
	// ToolCallID links a tool message to its call, when the client sends it.
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// ToolCall is a tool invocation in Ollama's format: arguments are a JSON
// object, not a string.
type ToolCall struct {
	ID       string           `json:"id,omitempty"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction is the called function.
type ToolCallFunction struct {
	Index     int            `json:"index"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// Options holds model parameters.
type Options struct {
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"top_p,omitempty"`
	NumPredict  *int     `json:"num_predict,omitempty"`
	Stop        []string `json:"stop,omitempty"`
}

// ChatResponse is the non-streaming POST /api/chat response.
type ChatResponse struct {
	Model              string  `json:"model"`
	CreatedAt          string  `json:"created_at"`
	Message            Message `json:"message"`
	Done               bool    `json:"done"`
	DoneReason         string  `json:"done_reason,omitempty"`
	TotalDuration      int64   `json:"total_duration,omitempty"`
	LoadDuration       int64   `json:"load_duration,omitempty"`
	PromptEvalCount    int     `json:"prompt_eval_count,omitempty"`
	PromptEvalDuration int64   `json:"prompt_eval_duration,omitempty"`
	EvalCount          int     `json:"eval_count,omitempty"`
	EvalDuration       int64   `json:"eval_duration,omitempty"`
}

// ChatStreamChunk is a single NDJSON chunk in streaming chat mode.
type ChatStreamChunk struct {
	Model              string  `json:"model"`
	CreatedAt          string  `json:"created_at"`
	Message            Message `json:"message"`
	Done               bool    `json:"done"`
	DoneReason         string  `json:"done_reason,omitempty"`
	TotalDuration      int64   `json:"total_duration,omitempty"`
	LoadDuration       int64   `json:"load_duration,omitempty"`
	PromptEvalCount    int     `json:"prompt_eval_count,omitempty"`
	PromptEvalDuration int64   `json:"prompt_eval_duration,omitempty"`
	EvalCount          int     `json:"eval_count,omitempty"`
	EvalDuration       int64   `json:"eval_duration,omitempty"`
}

// GenerateResponse is the non-streaming POST /api/generate response.
type GenerateResponse struct {
	Model              string `json:"model"`
	CreatedAt          string `json:"created_at"`
	Response           string `json:"response"`
	Thinking           string `json:"thinking,omitempty"`
	Done               bool   `json:"done"`
	DoneReason         string `json:"done_reason,omitempty"`
	TotalDuration      int64  `json:"total_duration,omitempty"`
	LoadDuration       int64  `json:"load_duration,omitempty"`
	PromptEvalCount    int    `json:"prompt_eval_count,omitempty"`
	PromptEvalDuration int64  `json:"prompt_eval_duration,omitempty"`
	EvalCount          int    `json:"eval_count,omitempty"`
	EvalDuration       int64  `json:"eval_duration,omitempty"`
}

// GenerateStreamChunk is a single NDJSON chunk in streaming generate mode.
type GenerateStreamChunk struct {
	Model           string `json:"model"`
	CreatedAt       string `json:"created_at"`
	Response        string `json:"response"`
	Thinking        string `json:"thinking,omitempty"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason,omitempty"`
	TotalDuration   int64  `json:"total_duration,omitempty"`
	PromptEvalCount int    `json:"prompt_eval_count,omitempty"`
	EvalCount       int    `json:"eval_count,omitempty"`
}

// TagsResponse is the GET /api/tags response.
type TagsResponse struct {
	Models []ModelInfo `json:"models"`
}

// ModelInfo describes a model in Ollama's tag list format.
type ModelInfo struct {
	Name       string       `json:"name"`
	Model      string       `json:"model"`
	ModifiedAt string       `json:"modified_at"`
	Size       int64        `json:"size"`
	Digest     string       `json:"digest"`
	Details    ModelDetails `json:"details"`
}

// ModelDetails contains model metadata.
type ModelDetails struct {
	Format            string   `json:"format"`
	Family            string   `json:"family"`
	Families          []string `json:"families"`
	ParameterSize     string   `json:"parameter_size"`
	QuantizationLevel string   `json:"quantization_level"`
}

// ShowRequest is the POST /api/show request body; Name is the legacy field.
type ShowRequest struct {
	Model string `json:"model"`
	Name  string `json:"name"`
}

// ShowResponse is the POST /api/show response.
type ShowResponse struct {
	Modelfile    string         `json:"modelfile"`
	Parameters   string         `json:"parameters"`
	Template     string         `json:"template"`
	Details      ModelDetails   `json:"details"`
	ModelInfo    map[string]any `json:"model_info"`
	Capabilities []string       `json:"capabilities"`
	ModifiedAt   string         `json:"modified_at"`
}

// PsResponse is the GET /api/ps response.
type PsResponse struct {
	Models []any `json:"models"`
}

// VersionResponse is the GET /api/version response.
type VersionResponse struct {
	Version string `json:"version"`
}

// NowRFC3339Milli returns the current time in the format Ollama uses.
func NowRFC3339Milli() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// BoolPtr returns a pointer to a bool.
func BoolPtr(b bool) *bool {
	return &b
}
