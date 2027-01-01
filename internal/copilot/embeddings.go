package copilot

import (
	"context"
	"encoding/json"
	"net/http"
)

// pathEmbeddings is Copilot's embeddings endpoint.
const pathEmbeddings = "/embeddings"

// Embeddings is Copilot's answer to an embeddings request.
type Embeddings struct {
	Data []struct {
		Index int `json:"index"`
		// Embedding is an array of numbers, kept as sent.
		Embedding json.RawMessage `json:"embedding"`
	} `json:"data"`
	// Usage is nil when Copilot reported none.
	Usage *struct {
		PromptTokens int64 `json:"prompt_tokens"`
		TotalTokens  int64 `json:"total_tokens"`
	} `json:"usage"`
}

// Embed sends an OpenAI embeddings request, whose "input" must be an array of
// strings. A request Copilot rejects returns an *Error carrying its status.
func (c *Client) Embed(ctx context.Context, body map[string]json.RawMessage) (*Embeddings, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, invalidRequest("invalid request: %v", err)
	}
	resp, err := c.do(ctx, http.MethodPost, pathEmbeddings, payload, "application/json", "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errorFromResponse(resp)
	}
	var out Embeddings
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &Error{Status: http.StatusBadGateway, Type: "server_error", Message: "invalid Copilot embeddings response"}
	}
	return &out, nil
}
