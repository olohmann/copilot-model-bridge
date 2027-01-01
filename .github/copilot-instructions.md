# Copilot Instructions

## Build & Test

```bash
make build          # Build binary to bin/
make test           # Unit and integration tests (no network or token)
make test-e2e       # E2E tests (live Copilot; requires GITHUB_TOKEN or `gh auth login`)
make lint           # Runs go vet
make run            # Build and run the server

# Run a single test
go test -run TestAuth_ValidKey ./internal/middleware/

# Run a single e2e test
go test -tags e2e -v -run TestChatCompletions_Streaming -timeout 10m ./test/e2e/
```

## CLI Flags

```bash
./server --port 8080                 # Serves the OpenAI and Ollama APIs on one port
./server --version                   # Print version and exit
./server --healthcheck               # Probe the local health endpoint (exit 0 = healthy); used by the Docker HEALTHCHECK
./server --default-model gpt-6-luna  # Model used when a request omits one (default claude-haiku-5.5)
```

CLI flags override their corresponding environment variables (`HOST`, `PORT`, `DEFAULT_MODEL`). There is no `--mode`/`MODE` (removed in 2.0): every API is always served.

## Architecture

This is an HTTP server that serves the OpenAI and Ollama chat APIs on one port and translates them into calls to Copilot's model API over HTTPS. Both APIs share the same backend — only the HTTP protocol layer differs.

**Request flow:** HTTP request → auth middleware → handler → `copilot.Client.ChatCompletion` (one streaming upstream request; OpenAI Chat Completions body) → handler relays chunks, or assembles them for buffered responses → API-specific response.

- **OpenAI**: `/v1/chat/completions`, `/v1/embeddings`, `/v1/models`, `/v1/models/{id}`. Streaming via SSE.
- **Agents** (`internal/native`): `/v1/responses` (Codex) and `/v1/messages`, `/v1/messages/count_tokens` (Claude Code), relayed byte for byte to the same Copilot API (`copilot.Client.Forward`); the server only resolves the model, checks its family, sets `X-Initiator`, and taps the stream for metering (`copilot.Tap`).
- **Ollama**: `/api/chat`, `/api/generate`, `/api/tags`, `/api/show`, `/api/ps`, `/api/version`, `/`. Streaming via NDJSON.
- **Server**: `/healthz`, `/metrics`, `/models` (HTML), `/openapi.json`. Routes and middleware live in `internal/server`; a test requires every route to be in `internal/discovery/openapi.json` and the spec's `security: []` to match `PublicPaths`, so update the spec with any route change.

The server is stateless: clients send the full conversation, including tool calls and results, on every request.

### Key packages

- `internal/copilot` — Copilot HTTP client: token (`GITHUB_TOKEN`, else `gh auth token`), account/endpoint lookup, model catalog, and `ChatCompletion()`, which forwards natively to `/chat/completions` or translates to `/responses` (Responses-only models, files) or `/v1/messages` (Claude with files). Auth mirrors the Copilot CLI's identity (`Copilot-Integration-Id: copilot-developer-cli`); never impersonate other clients. `copilottest` is the fake upstream for tests.
- `internal/handler` — OpenAI HTTP handlers. `chat.go` handles `/v1/chat/completions` with streaming (SSE) and non-streaming paths; `embeddings.go` handles `/v1/embeddings`.
- `internal/oai` — OpenAI-compatible request/response types and SSE writing utilities.
- `internal/ollama` — **Self-contained** Ollama-compatible module: types, NDJSON streaming writer, and all handlers. Has zero imports from `internal/oai` or `internal/handler`.
- `internal/middleware` — Bearer token auth with configurable exempt paths. API-format-agnostic (no dependency on `oai` or `ollama`).
- `internal/config` — Configuration via environment variables, with CLI flag overrides via `ApplyFlags()`.
- `internal/native` — Responses and Messages relays for coding agents; Anthropic error shapes on `/v1/messages`; `AGENT_COMPLETION_TIMEOUT`. Must not import `oai`, `handler` or `ollama`.
- `internal/discovery` — public `/models` page (embedded `html/template`) and the hand-written OpenAPI 3.1 spec (`openapi.json`).
- `internal/metrics` — Prometheus HTTP and Copilot metrics. Normalizes paths for both OpenAI and Ollama endpoints.
- `internal/observe` — API-agnostic, in-memory activity recorder (metadata only — never prompts, responses or tool arguments), per-request `Tracker` in the request context, and non-blocking event bus. Used by both `handler` and `ollama`.
- `internal/admin` — Loopback-only, token-protected admin API (`/admin/v1/*`) for the macOS app; enabled only when `ADMIN_ADDR` and `ADMIN_TOKEN` are both set. See `docs/admin-api.md`.
- `macos/` — Copilot Model Bridge.app: SwiftUI menu bar app (`GHCP/`), testable logic in the `GHCPCore` Swift package (admin client, SSE parser, Raycast `providers.yaml` editing), XcodeGen `project.yml`, and build/sign/notarize/release scripts. Sparkle 2 auto-updates from `https://copilot-model-bridge.lohmann.io/appcast.xml` (published by the Website workflow; betas on the `beta` channel). The Raycast integration is opt-in and must never touch Raycast files while disabled. Releases: tag → release.yml → local `macos/scripts/release.sh X.Y.Z` (see `docs/macos-release.md`).
- `site/` — landing page for copilot-model-bridge.lohmann.io, deployed by `.github/workflows/pages.yml`; validate with `bash scripts/build-site.sh <empty-dir>`.

## Conventions

- **Zero external dependencies** beyond stdlib and Prometheus. No routers, no frameworks.
- **Handlers are factory functions** returning `http.HandlerFunc` (e.g., `handler.ChatCompletions(client, logger)`), not methods on a struct.
- **Structured logging** uses `log/slog` with JSON output. Pass `*slog.Logger` as a dependency, don't use global loggers.
- **Error responses** use the API-appropriate format: OpenAI handlers use `oai.WriteError()`, Ollama handlers use `ollama.WriteError()`.
- **Package isolation**: `internal/ollama` must not import `internal/oai` or `internal/handler` and vice versa. Shared logic lives in `internal/copilot` (e.g., `ChatCompletion`).
- **Integration tests** (`test/integration`) serve the real `internal/server` handler against the `copilottest` fake Copilot API; behaviour a client sees over HTTP is tested there. A smoke test builds the binary with `-tags integration`, the only build that can point at a fake API (keep any upstream override behind that tag).
- **E2E tests are build-tag gated** with `//go:build e2e`. They spin up the real server binary, call live Copilot, and run only locally.
- **Unit tests** use stdlib `testing` + `httptest` only. No test frameworks.
- **Configuration** is environment-variable-based (HOST, PORT, API_KEY, ALLOWED_ORIGINS, GITHUB_TOKEN, GH_PATH, LOG_LEVEL, DEFAULT_MODEL, COMPLETION_TIMEOUT, AGENT_COMPLETION_TIMEOUT, SSE_KEEPALIVE_INTERVAL, ADMIN_ADDR, ADMIN_TOKEN). CLI flags (`--host`, `--port`, `--default-model`) override env vars.
- **Commit identity**: commit with the locally configured git identity. Never set or override `user.name`/`user.email` (no `git config user.*`, `git -c user.email=…`, `--author`, or `GIT_AUTHOR_*`/`GIT_COMMITTER_*`). Never invent emails like `<login>@users.noreply.github.com` or `@example.com` — GitHub attributes legacy noreply addresses to whoever owns that login. CI rejects such commits.
