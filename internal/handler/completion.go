package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/oai"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

// defaultCompletionTimeout is the total budget of one request when none is
// configured.
const defaultCompletionTimeout = 5 * time.Minute

// copilotPromptTooLong is Copilot's error code for a prompt over the model's
// limit. Clients get OpenAI's code and wording instead: gateways and agents
// match on those to fall back to a larger model or compact the conversation.
const copilotPromptTooLong = "model_max_prompt_tokens_exceeded"

// usageOf converts Copilot usage; nil when none was reported.
func usageOf(u *copilot.Usage) *oai.Usage {
	if u == nil {
		return nil
	}
	return &oai.Usage{
		PromptTokens:            u.InputTokens,
		CompletionTokens:        u.OutputTokens,
		TotalTokens:             u.InputTokens + u.OutputTokens,
		PromptTokensDetails:     &oai.PromptTokensDetails{CachedTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens},
		CompletionTokensDetails: &oai.CompletionTokensDetails{ReasoningTokens: u.ReasoningTokens},
	}
}

// classify maps a completion error to an HTTP status and OpenAI error.
func classify(ctx context.Context, err error) (int, oai.ErrorDetail) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, oai.ErrorDetail{
			Message: "chat completion timed out", Type: "server_error", Code: oai.StringPtr("completion_timeout"),
		}
	}
	if e, ok := copilot.AsError(err); ok {
		status := e.Status
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		detail := oai.ErrorDetail{Message: e.Message, Type: e.Type}
		if detail.Type == "" {
			detail.Type = "server_error"
			if status < 500 {
				detail.Type = "invalid_request_error"
			}
		}
		if e.Code != "" {
			detail.Code = oai.StringPtr(e.Code)
		}
		if e.Code == copilotPromptTooLong {
			detail.Code = oai.StringPtr("context_length_exceeded")
			detail.Message = "This model's maximum context length is exceeded: " + e.Message
		}
		return status, detail
	}
	return http.StatusBadGateway, oai.ErrorDetail{Message: "Copilot request failed", Type: "server_error"}
}

// writeFailure reports a failed completion: as an HTTP error before the
// stream started, otherwise as an SSE error event followed by [DONE].
func writeFailure(ctx context.Context, w http.ResponseWriter, sse *oai.SSEWriter, err error, req *oai.ChatCompletionRequest, start time.Time, logger *slog.Logger) {
	metrics.RecordCompletion(req.Model, req.Stream, "error", time.Since(start))
	if errors.Is(ctx.Err(), context.Canceled) {
		logger.Warn("client disconnected during completion", "elapsed", time.Since(start).String())
		return
	}
	status, detail := classify(ctx, err)
	logger.Error("chat completion failed", "status", status, "error", err)
	if e, ok := copilot.AsError(err); ok && e.RetryAfter != "" && sse == nil {
		w.Header().Set("Retry-After", e.RetryAfter)
	}
	writeCompletionError(ctx, w, sse, status, detail, logger)
}

func writeCompletionError(ctx context.Context, w http.ResponseWriter, sse *oai.SSEWriter, status int, detail oai.ErrorDetail, logger *slog.Logger) {
	errType := detail.Type
	if detail.Code != nil && *detail.Code != "" {
		errType = *detail.Code
	}
	observe.From(ctx).Error(errType, detail.Message)
	response := oai.ErrorResponse{Error: detail}
	if sse == nil {
		oai.WriteJSON(w, status, response)
		return
	}
	if err := sse.WriteEvent(response); err != nil {
		logger.Warn("failed to write SSE error", "error", err)
	}
	if err := sse.WriteDone(); err != nil {
		logger.Warn("failed to terminate SSE error response", "error", err)
	}
}
