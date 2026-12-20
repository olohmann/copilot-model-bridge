package ollama

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

// Generate returns the handler for POST /api/generate.
func Generate(client chatClient, logger *slog.Logger, opts HandlerOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		var req GenerateRequest
		if !decodeRequest(w, r, &req) {
			return
		}
		req.Model = client.ResolveModel(req.Model)
		observe.From(r.Context()).SetRequest(req.Model, req.IsStreaming(), thinkLabel(req.Think))
		if req.Model == "" {
			WriteError(w, http.StatusBadRequest, "model is required")
			return
		}
		if req.Prompt == "" {
			WriteError(w, http.StatusBadRequest, "prompt is required")
			return
		}
		if req.Raw || req.Suffix != "" {
			// Copilot models have no raw prompt templates or fill-in-the-middle.
			WriteError(w, http.StatusBadRequest, "raw and suffix are not supported")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), opts.budget())
		defer cancel()

		reqLogger := logger.With("remote_addr", r.RemoteAddr, "user_agent", r.UserAgent())
		reqLogger.Info("ollama generate request", "model", req.Model, "stream", req.IsStreaming())

		var messages []Message
		if req.System != "" {
			messages = append(messages, Message{Role: "system", Content: req.System})
		}
		messages = append(messages, Message{Role: "user", Content: req.Prompt, Images: req.Images})
		recordAttachments(r.Context(), len(req.Images))
		start := time.Now()
		body, thinking, err := requestBody(ctx, client, request{
			model: req.Model, messages: messages, options: req.Options, format: req.Format, think: req.Think,
		})
		if err != nil {
			writeFailure(ctx, w, nil, err, req.Model, req.IsStreaming(), start, reqLogger)
			return
		}

		if !req.IsStreaming() {
			res, err := complete(ctx, client, body, thinking, nil)
			if err != nil {
				writeFailure(ctx, w, nil, err, req.Model, false, start, reqLogger)
				return
			}
			duration := time.Since(start)
			metrics.RecordCompletion(req.Model, false, "success", duration)
			resp := GenerateResponse{
				Model:         req.Model,
				CreatedAt:     NowRFC3339Milli(),
				Response:      res.content,
				Thinking:      res.thinking,
				Done:          true,
				DoneReason:    res.doneReason(),
				TotalDuration: duration.Nanoseconds(),
			}
			resp.PromptEvalCount, resp.EvalCount = res.evalCounts()
			WriteJSON(w, http.StatusOK, resp)
			return
		}

		s := newStream(w)
		defer s.close()
		res, err := complete(ctx, client, body, thinking, func(content, thinking string) error {
			return s.write(GenerateStreamChunk{
				Model:     req.Model,
				CreatedAt: NowRFC3339Milli(),
				Response:  content,
				Thinking:  thinking,
			})
		})
		if err != nil {
			writeFailure(ctx, w, s, err, req.Model, true, start, reqLogger)
			return
		}
		duration := time.Since(start)
		last := GenerateStreamChunk{
			Model:         req.Model,
			CreatedAt:     NowRFC3339Milli(),
			Done:          true,
			DoneReason:    res.doneReason(),
			TotalDuration: duration.Nanoseconds(),
		}
		last.PromptEvalCount, last.EvalCount = res.evalCounts()
		if err := s.finish(last); err != nil {
			writeFailure(ctx, w, s, errors.Join(errDownstream, err), req.Model, true, start, reqLogger)
			return
		}
		if err := ctx.Err(); err != nil {
			writeFailure(ctx, w, s, err, req.Model, true, start, reqLogger)
			return
		}
		metrics.RecordCompletion(req.Model, true, "success", time.Since(start))
	}
}
