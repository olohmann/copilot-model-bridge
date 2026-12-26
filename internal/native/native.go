// Package native serves the OpenAI Responses API (/v1/responses, for Codex)
// and the Anthropic Messages API (/v1/messages, for Claude Code) by relaying
// requests to the Copilot endpoint of the same API, without translation. The
// server only resolves the model, checks that it speaks the API, meters the
// response and keeps quiet streams alive.
package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
)

const (
	maxRequestBodySize = 50 << 20
	maxErrorBodySize   = 64 << 10
	defaultTimeout     = 30 * time.Minute
	countTokensTimeout = time.Minute
)

// Options configures the handlers.
type Options struct {
	// Timeout is the total budget of one request.
	Timeout time.Duration
	// KeepAlive is how long a stream may stay silent before the client gets
	// a keepalive; 0 disables keepalives.
	KeepAlive time.Duration
}

// Client is the Copilot client the handlers use.
type Client interface {
	ResolveModel(model string) string
	ResolveModelID(ctx context.Context, id string) (copilot.Model, bool, error)
	ListModels(ctx context.Context) ([]copilot.Model, error)
	Forward(ctx context.Context, path string, body []byte, stream bool, header http.Header, initiator string) (*http.Response, error)
}

// api describes one relayed API.
type api struct {
	path      string // Copilot endpoint
	name      string // for messages, e.g. "Responses API"
	anthropic bool   // Anthropic error shapes and ping events
	headers   []string
	initiator func(body map[string]json.RawMessage) string
	effort    func(body map[string]json.RawMessage) string
}

var responsesAPI = api{
	path: copilot.PathResponses, name: "Responses API",
	initiator: responsesInitiator,
	effort: func(body map[string]json.RawMessage) string {
		var r struct {
			Effort string `json:"effort"`
		}
		_ = json.Unmarshal(body["reasoning"], &r)
		return r.Effort
	},
}

var messagesAPI = api{
	path: copilot.PathMessages, name: "Messages API", anthropic: true,
	headers:   []string{"Anthropic-Beta", "Anthropic-Version"},
	initiator: messagesInitiator,
	effort: func(body map[string]json.RawMessage) string {
		var c struct {
			Effort string `json:"effort"`
		}
		_ = json.Unmarshal(body["output_config"], &c)
		return c.Effort
	},
}

// Responses serves POST /v1/responses for models that support Copilot's
// Responses API.
func Responses(client Client, logger *slog.Logger, opts Options) http.HandlerFunc {
	return relay(client, logger, opts, responsesAPI)
}

// Messages serves POST /v1/messages for models that support Copilot's
// Messages API.
func Messages(client Client, logger *slog.Logger, opts Options) http.HandlerFunc {
	return relay(client, logger, opts, messagesAPI)
}

// CountTokens serves POST /v1/messages/count_tokens.
func CountTokens(client Client, logger *slog.Logger) http.HandlerFunc {
	a := messagesAPI
	a.path = copilot.PathCountTokens
	return func(w http.ResponseWriter, r *http.Request) {
		body, model, ok := readRequest(w, r, client, a)
		if !ok {
			return
		}
		raw, err := json.Marshal(body)
		if err != nil {
			writeError(w, a, failure{http.StatusBadRequest, "invalid_request_error", "invalid request body"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), countTokensTimeout)
		defer cancel()
		resp, err := client.Forward(ctx, a.path, raw, false, forwardHeaders(r, a), "")
		if err != nil {
			writeError(w, a, failureOf(ctx, err))
			return
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
		if err != nil {
			writeError(w, a, failureOf(ctx, err))
			return
		}
		if resp.StatusCode != http.StatusOK {
			relayError(w, a, resp, data, logger, model)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}
}

func relay(client Client, logger *slog.Logger, opts Options, a api) http.HandlerFunc {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		body, model, ok := readRequest(w, r, client, a)
		if !ok {
			return
		}
		var stream bool
		_ = json.Unmarshal(body["stream"], &stream)
		initiator := a.initiator(body)
		tracker := observe.From(r.Context())
		tracker.SetRequest(model, stream, a.effort(body))
		if initiator == "agent" {
			tracker.MarkToolResume()
		}

		raw, err := json.Marshal(body)
		if err != nil {
			writeError(w, a, failure{http.StatusBadRequest, "invalid_request_error", "invalid request body"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		resp, err := client.Forward(ctx, a.path, raw, stream, forwardHeaders(r, a), initiator)
		if err != nil {
			metrics.RecordCompletion(model, stream, "error", time.Since(start))
			f := failureOf(ctx, err)
			logger.Error("completion failed", "api", a.name, "model", model, "status", f.status, "error", err)
			writeError(w, a, f)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			metrics.RecordCompletion(model, stream, "error", time.Since(start))
			data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
			relayError(w, a, resp, data, logger, model)
			return
		}

		tap := copilot.NewTap(a.path)
		var tools []string
		outcome := "success"
		if stream {
			outcome = relayStream(ctx, w, resp.Body, tap, tracker, &tools, a, opts.KeepAlive, logger)
		} else if !relayJSON(ctx, w, resp.Body, tap, &tools, a) {
			outcome = "error"
		}
		for _, name := range tools {
			tracker.ToolCall(name)
		}
		// Usage is a running total: meter the last report, also on failure.
		copilot.RecordUsage(ctx, model, tap.Usage)
		metrics.RecordCompletion(model, stream, outcome, time.Since(start))
	}
}

// readRequest parses the body, resolves the model and checks that it speaks
// the API. On failure it writes the error response and returns false.
func readRequest(w http.ResponseWriter, r *http.Request, client Client, a api) (map[string]json.RawMessage, string, bool) {
	if r.Method != http.MethodPost {
		writeError(w, a, failure{http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed"})
		return nil, "", false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodySize))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, a, failure{http.StatusRequestEntityTooLarge, "request_too_large", "request body too large"})
			return nil, "", false
		}
		writeError(w, a, failure{http.StatusBadRequest, "invalid_request_error", "failed to read request body"})
		return nil, "", false
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(data, &body); err != nil || body == nil {
		writeError(w, a, failure{http.StatusBadRequest, "invalid_request_error", "request body must be a JSON object"})
		return nil, "", false
	}
	var model string
	if raw, ok := body["model"]; ok && json.Unmarshal(raw, &model) != nil {
		writeError(w, a, failure{http.StatusBadRequest, "invalid_request_error", "model must be a string"})
		return nil, "", false
	}
	model = client.ResolveModel(model)
	m, listed, err := client.ResolveModelID(r.Context(), model)
	if e, ok := copilot.AsError(err); ok && e.Status == http.StatusUnauthorized {
		writeError(w, a, failure{http.StatusUnauthorized, "authentication_error", e.Message})
		return nil, "", false
	}
	if listed {
		endpoint := a.path
		if endpoint == copilot.PathCountTokens {
			endpoint = copilot.PathMessages
		}
		if !m.Supports(endpoint) {
			writeError(w, a, failure{http.StatusBadRequest, "invalid_request_error",
				fmt.Sprintf("model %q does not support the %s; use one of: %s", m.ID, a.name, suitable(r.Context(), client, endpoint))})
			return nil, "", false
		}
		model = m.ID
	}
	// Unlisted models are forwarded as-is so Copilot reports the error.
	body["model"], _ = json.Marshal(model)
	return body, model, true
}

// suitable lists the available models that support endpoint.
func suitable(ctx context.Context, client Client, endpoint string) string {
	models, err := client.ListModels(ctx)
	if err != nil {
		return "see GET /v1/models"
	}
	var ids []string
	for _, m := range models {
		if m.Supports(endpoint) {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return "none available"
	}
	slices.Sort(ids)
	return strings.Join(ids, ", ")
}

func forwardHeaders(r *http.Request, a api) http.Header {
	h := http.Header{}
	for _, k := range a.headers {
		for _, v := range r.Header.Values(k) {
			h.Add(k, v)
		}
	}
	return h
}

// relayStream copies the upstream event stream to the client event by event,
// sending keepalives while upstream is silent. It returns the outcome for
// metrics: "success" or "error".
func relayStream(ctx context.Context, w http.ResponseWriter, upstream io.ReadCloser, tap *copilot.Tap, tracker *observe.Tracker, tools *[]string, a api, keepAlive time.Duration, logger *slog.Logger) string {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	lastWrite := time.Now()
	write := func(b []byte) bool {
		if _, err := w.Write(b); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		lastWrite = time.Now()
		return true
	}

	type event struct {
		raw, data []byte
		err       error
	}
	events := make(chan event)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		reader := copilot.NewEventReader(upstream)
		for {
			raw, data, err := reader.Next()
			select {
			case events <- event{raw, data, err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	var tick <-chan time.Time
	if keepAlive > 0 {
		ticker := time.NewTicker(keepAlive / 2)
		defer ticker.Stop()
		tick = ticker.C
	}
	firstOutput := true
	seen := map[int]bool{}
	// cancelled ends a stream whose context is done: timed out, or the client
	// is gone.
	cancelled := func() string {
		// Closing the upstream body unblocks the reader.
		upstream.Close()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			tracker.Error("completion_timeout", "completion timed out")
			write(streamError(a, failure{http.StatusGatewayTimeout, "timeout_error", "completion timed out"}))
		}
		return "error"
	}
	for {
		select {
		case <-ctx.Done():
			return cancelled()
		case <-tick:
			if time.Since(lastWrite) >= keepAlive && !write(keepAliveEvent(a)) {
				upstream.Close()
				return "error"
			}
		case ev := <-events:
			if ev.err != nil {
				// A done context also fails the upstream read, and select may
				// see that first.
				if ctx.Err() != nil {
					return cancelled()
				}
				const msg = "Copilot stream ended before the response finished"
				if !errors.Is(ev.err, io.EOF) {
					logger.Warn("Copilot stream failed", "api", a.name, "error", ev.err)
				}
				tracker.Error("server_error", msg)
				write(streamError(a, failure{http.StatusBadGateway, "api_error", msg}))
				return "error"
			}
			if !write(ev.raw) {
				upstream.Close()
				if ctx.Err() == nil {
					tracker.Error("client_write_failed", "failed to deliver the response to the client")
				}
				return "error"
			}
			if ev.data == nil {
				continue
			}
			for _, c := range tap.Event(ev.data) {
				if firstOutput && (c.Content != "" || c.Reasoning != "" || len(c.ToolCalls) > 0) {
					firstOutput = false
					tracker.FirstToken()
				}
				for _, tc := range c.ToolCalls {
					if tc.Name != "" && !seen[tc.Index] {
						seen[tc.Index] = true
						*tools = append(*tools, tc.Name)
					}
				}
			}
			// The terminal event ends the response: clients may hang up
			// right after it, before Copilot closes the stream.
			if tap.Done {
				if tap.Err != nil {
					tracker.Error(errorType(tap.Err), tap.Err.Error())
					return "error"
				}
				return "success"
			}
		}
	}
}

// relayJSON relays a buffered response; false when it could not be read.
func relayJSON(ctx context.Context, w http.ResponseWriter, upstream io.Reader, tap *copilot.Tap, tools *[]string, a api) bool {
	data, err := io.ReadAll(upstream)
	if err != nil {
		writeError(w, a, failureOf(ctx, err))
		return false
	}
	*tools = tap.JSON(data)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
	return true
}

func keepAliveEvent(a api) []byte {
	if a.anthropic {
		return []byte("event: ping\ndata: {\"type\": \"ping\"}\n\n")
	}
	return []byte(": keepalive\n\n")
}

// streamError is a terminal error event in the API's own format.
func streamError(a api, f failure) []byte {
	if a.anthropic {
		data, _ := json.Marshal(anthropicError(f))
		return []byte("event: error\ndata: " + string(data) + "\n\n")
	}
	data, _ := json.Marshal(map[string]any{
		"type": "response.failed",
		"response": map[string]any{
			"status": "failed",
			"error":  map[string]string{"code": openAICode(f), "message": f.message},
		},
	})
	return []byte("event: response.failed\ndata: " + string(data) + "\n\n")
}

func errorType(err error) string {
	if e, ok := copilot.AsError(err); ok {
		if e.Code != "" {
			return e.Code
		}
		if e.Type != "" {
			return e.Type
		}
	}
	return "server_error"
}

// responsesInitiator: input that ends with tool output continues the model's
// work ("agent"), which Copilot does not count as a new prompt.
func responsesInitiator(body map[string]json.RawMessage) string {
	var items []struct {
		Type string `json:"type"`
		Role string `json:"role"`
	}
	if json.Unmarshal(body["input"], &items) != nil {
		return "user"
	}
	for i := len(items) - 1; i >= 0; i-- {
		switch it := items[i]; {
		case strings.HasSuffix(it.Type, "_call_output"):
			return "agent"
		case it.Role == "user":
			return "user"
		case it.Role == "assistant":
			return "agent"
		}
	}
	return "user"
}

// messagesInitiator: the last user or assistant turn decides. Claude Code
// appends system messages after tool results; they are skipped.
func messagesInitiator(body map[string]json.RawMessage) string {
	var messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(body["messages"], &messages) != nil {
		return "user"
	}
	for i := len(messages) - 1; i >= 0; i-- {
		switch messages[i].Role {
		case "assistant":
			return "agent"
		case "user":
			var blocks []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(messages[i].Content, &blocks) != nil || len(blocks) == 0 {
				return "user"
			}
			for _, b := range blocks {
				if b.Type != "tool_result" {
					return "user"
				}
			}
			return "agent"
		}
	}
	return "user"
}

// failure is an error to report to the client.
type failure struct {
	status  int
	kind    string // Anthropic error type
	message string
}

func failureOf(ctx context.Context, err error) failure {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return failure{http.StatusGatewayTimeout, "timeout_error", "completion timed out"}
	}
	if e, ok := copilot.AsError(err); ok {
		status := e.Status
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		return failure{status, anthropicType(status), e.Message}
	}
	return failure{http.StatusBadGateway, "api_error", "Copilot request failed"}
}

func anthropicType(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusGatewayTimeout:
		return "timeout_error"
	case 529:
		return "overloaded_error"
	}
	return "api_error"
}

func anthropicError(f failure) map[string]any {
	return map[string]any{"type": "error", "error": map[string]string{"type": f.kind, "message": f.message}}
}

func openAICode(f failure) string {
	switch f.kind {
	case "timeout_error":
		return "completion_timeout"
	case "authentication_error":
		return "not_signed_in"
	}
	return f.kind
}

func writeError(w http.ResponseWriter, a api, f failure) {
	var v any
	if a.anthropic {
		v = anthropicError(f)
	} else {
		typ := "invalid_request_error"
		if f.status >= 500 {
			typ = "server_error"
		}
		var code any
		if f.kind != "invalid_request_error" && f.kind != "api_error" {
			code = openAICode(f)
		}
		v = map[string]any{"error": map[string]any{"message": f.message, "type": typ, "param": nil, "code": code}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.status)
	_ = json.NewEncoder(w).Encode(v)
}

// relayError passes on an error response from Copilot. Messages clients get
// it in Anthropic's shape, which Copilot does not always use.
func relayError(w http.ResponseWriter, a api, resp *http.Response, data []byte, logger *slog.Logger, model string) {
	status := resp.StatusCode
	var env struct {
		Type  string `json:"type"`
		Error *struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	valid := json.Unmarshal(data, &env) == nil
	message := http.StatusText(status)
	if env.Error != nil && env.Error.Message != "" {
		message = env.Error.Message
	} else if text := strings.TrimSpace(string(data)); !valid && text != "" && len(text) < 500 {
		message = text
	}
	// copilot.Error bounds the logged message.
	logger.Error("completion failed", "api", a.name, "model", model, "status", status,
		"error", &copilot.Error{Status: status, Message: message})
	if v := resp.Header.Get("Retry-After"); v != "" {
		w.Header().Set("Retry-After", v)
	}
	if valid && (!a.anthropic || env.Type == "error" && env.Error != nil) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(data)
		return
	}
	writeError(w, a, failure{status, anthropicType(status), message})
}
