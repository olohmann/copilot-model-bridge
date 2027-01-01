package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/oai"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

type embeddingsClient interface {
	Embed(context.Context, map[string]json.RawMessage) (*copilot.Embeddings, error)
}

// Embeddings returns the handler for POST /v1/embeddings. Copilot takes only
// arrays of strings and always answers with arrays of numbers, so the handler
// wraps a single string and encodes base64 itself.
func Embeddings(client embeddingsClient, logger *slog.Logger, opts Options) http.HandlerFunc {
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
		req, err := parseEmbeddingsRequest(data)
		observe.From(r.Context()).SetRequest(req.model, false, "")
		if err != nil {
			oai.WriteError(w, http.StatusBadRequest, err.Error(), "invalid_request_error")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), budget)
		defer cancel()
		start := time.Now()
		resp, err := embed(ctx, client, req)
		if err == nil {
			oai.WriteJSON(w, http.StatusOK, resp)
			return
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			logger.Warn("client disconnected during embeddings request", "elapsed", time.Since(start).String())
			return
		}
		status, detail := classify(ctx, err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			detail.Message = "embeddings request timed out"
		}
		logger.Error("embeddings request failed", "model", req.model, "status", status, "error", err)
		if e, ok := copilot.AsError(err); ok && e.RetryAfter != "" {
			w.Header().Set("Retry-After", e.RetryAfter)
		}
		writeCompletionError(ctx, w, nil, status, detail, logger)
	}
}

// embeddingsRequest is a request in the form Copilot accepts.
type embeddingsRequest struct {
	body     map[string]json.RawMessage
	model    string
	asBase64 bool
}

// parseEmbeddingsRequest converts a client's request. A missing model is an
// error: the configured default model is a chat model.
func parseEmbeddingsRequest(data []byte) (embeddingsRequest, error) {
	var req embeddingsRequest
	var fields struct {
		Model          string `json:"model"`
		EncodingFormat string `json:"encoding_format"`
	}
	if err := errors.Join(json.Unmarshal(data, &req.body), json.Unmarshal(data, &fields)); err != nil {
		return req, errors.New("invalid request body")
	}
	req.model = fields.Model
	if req.model == "" {
		return req, errors.New("model is required")
	}
	switch fields.EncodingFormat {
	case "", "float":
	case "base64":
		req.asBase64 = true
	default:
		return req, errors.New(`encoding_format must be "float" or "base64"`)
	}
	delete(req.body, "encoding_format")

	input := bytes.TrimSpace(req.body["input"])
	if len(input) == 0 || string(input) == "null" {
		return req, errors.New("input is required")
	}
	var texts []string
	if input[0] == '"' {
		req.body["input"] = slices.Concat([]byte("["), input, []byte("]"))
	} else if json.Unmarshal(input, &texts) != nil {
		return req, errors.New("input must be a string or an array of strings; Copilot does not accept token arrays")
	}
	return req, nil
}

func embed(ctx context.Context, client embeddingsClient, req embeddingsRequest) (*oai.EmbeddingsResponse, error) {
	result, err := client.Embed(ctx, req.body)
	if err != nil {
		return nil, err
	}
	resp := &oai.EmbeddingsResponse{Object: "list", Data: make([]oai.Embedding, 0, len(result.Data)), Model: req.model}
	if u := result.Usage; u != nil {
		copilot.RecordUsage(ctx, req.model, &copilot.Usage{InputTokens: u.PromptTokens})
		resp.Usage = &oai.EmbeddingsUsage{PromptTokens: u.PromptTokens, TotalTokens: u.TotalTokens}
	}
	for _, d := range result.Data {
		vector := d.Embedding
		if req.asBase64 {
			if vector, err = base64Vector(vector); err != nil {
				return nil, &copilot.Error{Status: http.StatusBadGateway, Type: "server_error", Message: "invalid Copilot embeddings response"}
			}
		}
		resp.Data = append(resp.Data, oai.Embedding{Object: "embedding", Index: d.Index, Embedding: vector})
	}
	return resp, nil
}

// base64Vector encodes a JSON number array as OpenAI does: base64 of
// little-endian 32-bit floats.
func base64Vector(vector json.RawMessage) (json.RawMessage, error) {
	var floats []float32
	if err := json.Unmarshal(vector, &floats); err != nil {
		return nil, err
	}
	raw, err := binary.Append(nil, binary.LittleEndian, floats)
	if err != nil {
		return nil, err
	}
	return json.Marshal(base64.StdEncoding.EncodeToString(raw))
}
