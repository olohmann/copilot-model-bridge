# CLAUDE.md

## Build & Test

```bash
make build          # Build binary to bin/
make test           # Unit and integration tests (no network or token)
make lint           # Runs go vet
make run            # Build and run the server
```

Behaviour a client can see over HTTP gets its test in `test/integration`: the real `internal/server` handler against the `copilottest` fake Copilot API. `test/e2e` calls live Copilot and runs only locally (`make test-e2e`).

## Release Process

- Releases are triggered by pushing a `v*` tag (e.g., `v0.2.1`).
- **Bug fixes after a release MUST use a new patch version.** Never retag an existing version that was already published. If v0.2.0 was released and a bug is found, the fix goes into v0.2.1. This applies even if the bug was discovered minutes after release.
- The release pipeline runs: validate (build+test+lint) -> binaries (4 platforms) -> docker (multi-arch + trivy + cosign) -> helm -> github-release.
- The Trivy scan and the cosign installation are non-blocking (`continue-on-error: true`) because they depend on external infrastructure; without cosign the image is published unsigned. Once cosign is installed, signing and the signature check must succeed.

## Commit Identity

- Commit with the locally configured git identity. **Never** set or override `user.name`/`user.email` (no `git config user.*`, no `git -c user.email=…`, no `--author`, no `GIT_AUTHOR_*`/`GIT_COMMITTER_*` env vars).
- Never invent emails such as `<login>@users.noreply.github.com` or `@example.com`: GitHub attributes legacy noreply addresses to whichever account owns that login. CI rejects such commits.

## Architecture

HTTP server in front of Copilot's model API over HTTPS, serving on one port:

- OpenAI-compatible endpoints (`/v1/chat/completions`, `/v1/embeddings`, `/v1/models`)
- Ollama-compatible endpoints (`/api/chat`, `/api/generate`, `/api/tags`, etc.)
- Agent endpoints in `internal/native`: `/v1/responses` (Codex) and `/v1/messages` (Claude Code), relayed byte for byte to the same Copilot API
- `/models` (HTML) and `/openapi.json` from `internal/discovery`; every route in `internal/server` must be in the spec (a test enforces it)

There is no mode switch: every API is always served (`--mode`/`MODE` were removed in 2.0). All APIs share the same backend via `internal/copilot.Client.ChatCompletion()`, which forwards OpenAI Chat Completions bodies natively or translates them to `/responses` and `/v1/messages`. The server is stateless: clients send full history, including tool results.

### Package Isolation Rule

`internal/ollama/` must NOT import `internal/oai/` or `internal/handler/` (and vice versa). Each API surface is self-contained. Shared logic lives in `internal/copilot/`.

## Key Conventions

- Zero external frameworks (stdlib + Prometheus only)
- Handlers are factory functions returning `http.HandlerFunc`
- Structured logging with `log/slog` (JSON output)
- Configuration via env vars; CLI flags (`--host`, `--port`, `--default-model`) override env vars
- Without `API_KEY` the server listens on 127.0.0.1 unless `HOST` is set (`*` = all interfaces, set in the Dockerfile) and rejects foreign web origins (`ALLOWED_ORIGINS`)
- `internal/observe` records request metadata only (never prompts/responses/tool arguments); `internal/admin` is loopback-only and requires both `ADMIN_ADDR` and `ADMIN_TOKEN`
- macOS app "Copilot Model Bridge" lives in `macos/` (SwiftUI + `GHCPCore` package, XcodeGen, Sparkle updates). The app signs in through the user's GitHub CLI (`gh`, found via the login shell and passed as `GH_PATH`); it bundles only `copilot-model-bridge`. Run `make mac-test`; the Raycast integration is opt-in and must not read/write Raycast files while disabled
- macOS release is local, after the tag's release.yml run: `macos/scripts/release.sh X.Y.Z` (signs, notarizes, uploads DMG/zip/appcast, redeploys the website that serves the feed, updates `olohmann/homebrew-tap` for stable tags). The Sparkle feed is `https://copilot-model-bridge.lohmann.io/appcast.xml`, never a GitHub `releases/latest` URL; pre-releases (`vX.Y.Z-beta.N`) go on its beta channel. Build numbers derive from the version and must only grow. See `docs/macos-release.md`
- Landing page: `site/` → GitHub Pages (`pages.yml`), domain copilot-model-bridge.lohmann.io; screenshots via `macos/scripts/render-screenshots.sh`
- Requests without a `model` use `DEFAULT_MODEL` (default `claude-haiku-5.5`)
- Copilot auth mirrors the Copilot CLI's identity (`Copilot-Integration-Id: copilot-developer-cli`); never impersonate other clients
- The Copilot API URL is fixed in production builds: only binaries built with `-tags integration` (`cmd/server/upstream_integration.go`) can point at a fake API, so the GitHub token never leaves for another host. Keep any upstream override behind that tag
- Docker runtime image: distroless `gcr.io/distroless/static-debian13` with only the static server binary (no Copilot CLI, Node.js, or shell); it needs `GITHUB_TOKEN`. Health checks use `/server --healthcheck`.
