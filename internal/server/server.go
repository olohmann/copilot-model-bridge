// Package server assembles every API surface and the request middleware into
// the HTTP handler that cmd/server serves on its single port.
package server

import (
	"log/slog"
	"net/http"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/olohmann/copilot-model-bridge/internal/config"
	"github.com/olohmann/copilot-model-bridge/internal/copilot"
	"github.com/olohmann/copilot-model-bridge/internal/discovery"
	"github.com/olohmann/copilot-model-bridge/internal/handler"
	"github.com/olohmann/copilot-model-bridge/internal/metrics"
	"github.com/olohmann/copilot-model-bridge/internal/middleware"
	"github.com/olohmann/copilot-model-bridge/internal/native"
	"github.com/olohmann/copilot-model-bridge/internal/observe"
	"github.com/olohmann/copilot-model-bridge/internal/ollama"
)

// PublicPaths are served without the API key: health, metrics and
// documentation, which expose no prompts, responses or account data.
var PublicPaths = []string{"/", "/healthz", "/metrics", "/api/version", "/models", "/openapi.json"}

// TrackedPaths maps the completion endpoints to the API name recorded in the
// activity log.
var TrackedPaths = map[string]string{
	"/v1/chat/completions": "openai",
	"/v1/embeddings":       "openai",
	"/v1/responses":        "responses",
	"/v1/messages":         "anthropic",
	"/api/chat":            "ollama",
	"/api/generate":        "ollama",
}

// Route is a ServeMux pattern and its handler.
type Route struct {
	Pattern string
	Handler http.Handler
}

// Routes lists every API surface. Paths don't overlap: Ollama owns / and
// /api/*; OpenAI and Anthropic share /v1/*, with /v1/models serving both.
// Every route is described in the OpenAPI spec.
func Routes(client *copilot.Client, cfg *config.Config, version string, logger *slog.Logger) []Route {
	ollamaOpts := ollama.HandlerOptions{CompletionTimeout: cfg.CompletionTimeout}
	nativeOpts := native.Options{Timeout: cfg.AgentCompletionTimeout, KeepAlive: cfg.SSEKeepAlive}
	return []Route{
		{"/metrics", promhttp.Handler()},
		{"/healthz", handler.Health()},
		{"GET /models", discovery.ModelsPage(client, version, logger)},
		{"GET /openapi.json", discovery.OpenAPI(version)},

		{"/v1/chat/completions", handler.ChatCompletions(client, logger,
			handler.Options{CompletionTimeout: cfg.CompletionTimeout, SSEKeepAlive: cfg.SSEKeepAlive})},
		{"/v1/embeddings", handler.Embeddings(client, logger, handler.Options{CompletionTimeout: cfg.CompletionTimeout})},
		{"/v1/models", handler.Models(client, logger)},
		{"GET /v1/models/{id}", handler.Model(client, logger)},

		// Native relays for agents: Codex (Responses) and Claude Code (Messages).
		{"POST /v1/responses", native.Responses(client, logger, nativeOpts)},
		{"POST /v1/messages", native.Messages(client, logger, nativeOpts)},
		{"POST /v1/messages/count_tokens", native.CountTokens(client, logger)},

		// Exactly "/": unknown paths must 404, not report "Ollama is running".
		{"/{$}", ollama.Root(version)},
		{"/api/chat", ollama.Chat(client, logger, ollamaOpts)},
		{"/api/generate", ollama.Generate(client, logger, ollamaOpts)},
		{"/api/tags", ollama.Tags(client, logger)},
		{"/api/show", ollama.Show(client, logger)},
		{"GET /api/ps", ollama.Ps()},
		{"/api/version", ollama.Version(version)},
	}
}

// Mux serves every API surface on one mux, without middleware.
func Mux(client *copilot.Client, cfg *config.Config, version string, logger *slog.Logger) *http.ServeMux {
	mux := http.NewServeMux()
	for _, r := range Routes(client, cfg, version, logger) {
		mux.Handle(r.Pattern, r.Handler)
	}
	return mux
}

// Handler is the complete public server: metrics first (all requests), then
// activity tracking (so rejected requests are visible too), then auth (skips
// the public paths), then the routes. Without an API key, requests from other
// websites are rejected instead.
func Handler(client *copilot.Client, cfg *config.Config, version string, recorder *observe.Recorder, logger *slog.Logger) http.Handler {
	track := observe.Middleware(recorder, TrackedPaths)
	auth := middleware.Auth(cfg.APIKey, PublicPaths...)
	if cfg.APIKey == "" {
		auth = middleware.LocalOrigins(cfg.AllowedOrigins)
	}
	return metrics.Middleware(track(auth(Mux(client, cfg, version, logger))))
}
