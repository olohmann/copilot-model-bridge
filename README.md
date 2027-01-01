<div align="center">

# 🛰️ copilot-model-bridge

**Use GitHub Copilot models from any OpenAI-, Anthropic- or Ollama-compatible client, including Claude Code and Codex.**

On a Mac? Get the **[Copilot Model Bridge menu bar app](#-copilot-model-bridge-for-macos)**. 🍏

A small, stateless Go server that turns GitHub Copilot's model API into drop-in
`/v1/chat/completions`, `/v1/responses`, `/v1/messages` and Ollama `/api/chat` endpoints, with
streaming, tool calling, vision, reasoning, structured output, and file attachments.

> **Note:** since 2.0 the server calls Copilot's model API over HTTPS directly, without the Copilot
> SDK or CLI. It uses Copilot service endpoints that are not a documented public API: they can
> change without notice, and GitHub may treat unusual automated use as abuse.
>
> This project used to be [`olohmann/ghcp-sdk-oai-wrapper`](https://github.com/olohmann/ghcp-sdk-oai-wrapper),
> where the 1.x releases remain. See [Moving from ghcp-sdk-oai-wrapper](#-moving-from-ghcp-sdk-oai-wrapper).

[![CI](https://github.com/olohmann/copilot-model-bridge/actions/workflows/ci.yml/badge.svg)](https://github.com/olohmann/copilot-model-bridge/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/olohmann/copilot-model-bridge?sort=semver)](https://github.com/olohmann/copilot-model-bridge/releases/latest)
[![Go Version](https://img.shields.io/github/go-mod/go-version/olohmann/copilot-model-bridge)](go.mod)
[![Go Report Card](https://goreportcard.com/badge/github.com/olohmann/copilot-model-bridge)](https://goreportcard.com/report/github.com/olohmann/copilot-model-bridge)
[![Image: distroless](https://img.shields.io/badge/image-distroless-4285F4?logo=docker&logoColor=white)](#-docker)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[Quick start](#-quick-start) ·
[Features](#-features) ·
[Configuration](#%EF%B8%8F-configuration) ·
[API guide](#-api-guide) ·
[LiteLLM](#-litellm) ·
[macOS app](#-copilot-model-bridge-for-macos) ·
[Raycast](#-raycast) ·
[Deploy](#-deploy) ·
[Operations](#-operations)

</div>

---

```text
OpenAI SDK · Raycast · LangChain · curl     Codex     Claude Code     Ollama clients
                 │                            │            │                 │
                 ▼                            ▼            ▼                 ▼
       /v1/chat/completions          /v1/responses   /v1/messages        /api/chat
                 └────────────────────────────┴─── one port ┴─────────────────┘
                                              ▼
           Copilot API (HTTPS): /chat/completions · /responses · /v1/messages
```

## ✨ Features

| | |
|---|---|
| 🔌 **Every client API, one port** | OpenAI-compatible (`/v1/chat/completions`, `/v1/embeddings`, `/v1/models`) and Ollama-compatible (`/api/chat`, `/api/generate`, `/api/tags`, …), with tools, reasoning and structured output on both. |
| 🤖 **Coding agents** | [Claude Code](#-claude-code-and-codex) (`/v1/messages`) and [Codex](#-claude-code-and-codex) (`/v1/responses`) run on your Copilot models, relayed natively without translation. |
| ⚡ **Streaming** | SSE for OpenAI clients and NDJSON for Ollama clients, with explicit error events instead of silent hangs. |
| 🛠️ **Tool calling** | Structured OpenAI `tool_calls`, executed by **your** client. Supports multi-round flows, parallel calls, and tools discovered mid-turn. |
| 👁️ **Vision and files** | `image_url` parts and inline `file` parts (PDF and text) as base64 data URIs. |
| 🧠 **Reasoning** | Per-request `reasoning_effort` (Ollama: `think`), validated against each model's levels; reasoning text as `reasoning_content` (Ollama: `thinking`). |
| 🗂️ **Structured output** | `response_format` JSON schemas (Ollama: `format`) go to an API that enforces them. |
| 📇 **Self-documenting** | `/v1/models` with capabilities and limits, a browsable [`/models`](#-exploring-models) page that tracks new and retired models, and an OpenAPI description at `/openapi.json`. |
| 🔐 **Auth** | Optional bearer-token API auth; Copilot auth through `GITHUB_TOKEN` or the GitHub CLI's login. |
| 📈 **Observability** | Prometheus `/metrics`, structured JSON logs (`log/slog`), and `/healthz`. |
| 🍏 **[Mac menu bar app](#-copilot-model-bridge-for-macos)** | **Copilot Model Bridge** runs everything locally with one click, and shows live request activity, quota and optional Raycast setup. |
| 📦 **Hardened delivery** | Distroless multi-arch image, cosign signatures, SLSA provenance, SBOM, and a Helm chart. |
| 🪶 **Lean** | Go stdlib plus Prometheus; no web frameworks, no Copilot CLI. Requests are forwarded natively, with no added system prompt. |

## 🚀 Quick start

### Docker (recommended)

```bash
docker run --rm -p 8080:8080 \
  -e GITHUB_TOKEN=gho_your_github_token \
  -e API_KEY=my-secret \
  ghcr.io/olohmann/copilot-model-bridge:latest
```

The account needs an active **GitHub Copilot subscription**. `GITHUB_TOKEN` is sent to
Copilot as-is, the way the Copilot CLI uses it: an OAuth token such as the one from
`gh auth token` works; fine-grained personal access tokens need the **Copilot Requests**
permission. Classic `ghp_` tokens are not accepted by Copilot.

### From source

Requires **Go 1.27.5+**. Without `GITHUB_TOKEN`, the server uses the token of the
[GitHub CLI](https://cli.github.com/) (`gh auth login` once; the server runs `gh auth token`).
It finds `gh` through `GH_PATH`, `PATH`, or the Homebrew locations. Without a token the server
still starts: requests return **401** until you sign in, and no restart is needed afterwards.

```bash
make build                      # → bin/copilot-model-bridge
make run                        # build + run on :8080
make install                    # → ~/.local/bin

PORT=9090 API_KEY=my-secret LOG_LEVEL=debug copilot-model-bridge
copilot-model-bridge --port 11434   # Ollama's default port, for clients that assume it
```

### Say hello

```bash
curl http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer my-secret" \
  -H "Content-Type: application/json" \
  -d '{"model": "claude-sonnet-5.5", "messages": [{"role": "user", "content": "Hello!"}]}'
```

```python
from openai import OpenAI

client = OpenAI(base_url="http://localhost:8080/v1", api_key="my-secret")
resp = client.chat.completions.create(
    model="claude-sonnet-5.5",
    messages=[{"role": "user", "content": "Hello!"}],
)
print(resp.choices[0].message.content)
```

Open <http://localhost:8080/models> to browse the models available to your Copilot account, or
call `GET /v1/models`. Ollama clients use the same server: `OLLAMA_HOST=http://localhost:8080`.

## ⚙️ Configuration

| Variable | Flag | Default | Description |
|---|---|---|---|
| `HOST` | `--host` | `127.0.0.1`; all interfaces with `API_KEY` | Listen address; `*` for all interfaces (set in the Docker image). Without `API_KEY`, anyone who can reach the server can use your Copilot account |
| `PORT` | `--port` | `8080` | HTTP listen port |
| `DEFAULT_MODEL` | `--default-model` | `claude-haiku-5.5` | Model used when a request omits `model` |
| `API_KEY` | | *(empty)* | Bearer token required from clients; auth is disabled when empty |
| `ALLOWED_ORIGINS` | | *(empty)* | Comma-separated [web origins](#browser-requests) that may call the server when `API_KEY` is empty |
| `GITHUB_TOKEN` | | *(empty)* | GitHub token for Copilot; when empty, `gh auth token` is used |
| `GH_PATH` | | *(auto)* | Path to the GitHub CLI; defaults to `gh` on `PATH`, then the Homebrew locations |
| `LOG_LEVEL` | | `info` | `debug`, `info`, `warn`, or `error` |
| `COMPLETION_TIMEOUT` | | `5m` | Total budget of one chat or embeddings request, to the last byte (OpenAI and Ollama APIs) |
| `AGENT_COMPLETION_TIMEOUT` | | `30m` | Total budget of one `/v1/responses` or `/v1/messages` request (agent turns run longer) |
| `SSE_KEEPALIVE_INTERVAL` | | `15s` | Silence before a stream gets a keepalive (`: keepalive` comment; `ping` event on `/v1/messages`); `0` disables |
| `ADMIN_ADDR` | | *(disabled)* | Loopback `host:port` for the [admin API](docs/admin-api.md) (`127.0.0.1:0` picks a free port) |
| `ADMIN_TOKEN` | | *(empty)* | Bearer token for the admin API; required together with `ADMIN_ADDR` |

Flags override environment variables. Every API is always served; the `MODE` variable and
`--mode` flag of 1.x are gone (`--mode` is now an unknown flag). Additional commands:

- `--version` prints the version.
- `--healthcheck` probes the local health endpoint and exits with `0` when healthy.

If the listen address is already in use, the server exits with status `3` before it contacts
Copilot.

### Browser requests

Any website can make its visitor's browser send requests to `localhost`. Without `API_KEY`, the
server therefore answers requests that carry an `Origin` header with **403**, unless the origin is
on this machine (`localhost`, `127.0.0.1`, `[::1]`) or listed in `ALLOWED_ORIGINS`, such as
`ALLOWED_ORIGINS=https://chat.example.com`. Command-line tools and SDKs send no `Origin` and are not
affected. The setting adds no CORS headers.

Browsers send no `Origin` with same-origin `GET` requests, so a page that uses DNS rebinding can
still read the model list, but not send prompts. Set `API_KEY` to protect `/v1/models` and
`/api/tags` as well; the `/models` page is always public.

## 📖 API guide

### Endpoints

All endpoints are served on the same port. Point OpenAI clients at `http://<host>:8080/v1`, and
Anthropic and Ollama clients at `http://<host>:8080`. The
[OpenAPI description](internal/discovery/openapi.json) is served at `/openapi.json`.

| OpenAI and Anthropic APIs | Ollama API | Server *(no auth)* |
|---|---|---|
| `POST /v1/chat/completions`: chat, SSE streaming, tools | `POST /api/chat`: chat, NDJSON streaming, tools | `GET /models`: models page |
| `POST /v1/responses`: Responses API, for [Codex](#-claude-code-and-codex) | `POST /api/generate`: prompt completion | `GET /openapi.json`: API description |
| `POST /v1/messages`, `/v1/messages/count_tokens`: Messages API, for [Claude Code](#-claude-code-and-codex) | `GET /api/tags`, `POST /api/show`, `GET /api/ps`: models | `GET /healthz`, `GET /metrics` |
| `POST /v1/embeddings`: embedding vectors | `GET /api/version`, `GET /` *(no auth)* | |
| `GET /v1/models`, `GET /v1/models/{id}`: models and capabilities | | |

With `API_KEY` set, clients send it as `Authorization: Bearer <key>` or `x-api-key: <key>`.

Model names also work in Anthropic's spelling: `claude-haiku-5-5` means `claude-haiku-5.5`.

<details>
<summary><b>⚡ Streaming</b></summary>

Set `"stream": true` to receive OpenAI `chat.completion.chunk` events over SSE, terminated by
`data: [DONE]`.

- With `"stream_options": {"include_usage": true}`, a final chunk with empty `choices` carries
  the request's `usage` before `[DONE]`.
- While the model is silent (for example, during long reasoning), the stream receives
  `: keepalive` SSE comments, which SSE clients ignore. They keep proxies and idle-connection
  timers from closing the stream. See `SSE_KEEPALIVE_INTERVAL`.

```bash
curl -N http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer my-secret" -H "Content-Type: application/json" \
  -d '{"model": "claude-sonnet-5.5", "stream": true,
       "messages": [{"role": "user", "content": "Tell me a joke"}]}'
```

</details>

<details>
<summary><b>🛠️ Tool calling</b></summary>

Declare functions in the OpenAI `tools` field. When the model calls one, the wrapper returns
structured `tool_calls` with `finish_reason: "tool_calls"`. Your client executes the tool and
sends the result back as a `role: "tool"` message with the matching `tool_call_id`.

- **Client-side execution.** Tools never run inside the wrapper; Copilot's own tools are not
  involved.
- **Stateless continuation.** Like the OpenAI API, every request carries the full
  conversation: the assistant message with its `tool_calls`, followed by one `role: "tool"`
  message per call, plus the `tools` declarations. Any replica can serve any round.
- **Multi-round and parallel tools.** The model can call several tools at once or chain rounds.
- **Failure behavior.** A tool result whose call is not in the request returns **HTTP 400**
  ("send the full conversation history"). Tools are never replayed automatically.

> Earlier versions kept the Copilot session alive between rounds and accepted requests with
> only the latest tool results. Clients that relied on that must now send the full history.

</details>

<details>
<summary><b>👁️ Vision and file attachments</b></summary>

Send images and documents inline as base64 data URIs using the standard OpenAI content-part
format:

```json
{"role": "user", "content": [
  {"type": "text", "text": "What is in this image? Then summarize the PDF."},
  {"type": "image_url", "image_url": {"url": "data:image/png;base64,iVBORw0KGgo..."}},
  {"type": "file", "file": {"file_data": "data:application/pdf;base64,JVBERi0...", "filename": "report.pdf"}}
]}
```

- Use a model whose `/v1/models` entry has `supports_vision: true`.
- `image_url` requires an `image/*` MIME type. Use `file` for PDFs and text files.
- `file` parts take `file_data` as a `data:` URI; OpenAI `file_id` references are not supported.
- Copilot's `/chat/completions` endpoint does not accept files, so requests with `file` parts
  are sent to the model's Responses API (GPT models) or Messages API (Claude models). Text files
  are inlined as text for Claude. Models with neither API (e.g. Gemini) reject `file` parts.
- Attachments are forwarded in memory; nothing is written to disk.

</details>

<details>
<summary><b>🧠 Reasoning effort</b></summary>

```json
{"model": "claude-sonnet-5.5", "reasoning_effort": "high",
 "messages": [{"role": "user", "content": "Solve this carefully."}]}
```

- Choose a level from the model's `supported_reasoning_efforts` in `/v1/models`. Levels
  such as `low`, `medium`, `high`, `xhigh`, and `max` are model-dependent.
- Omit the field or set it to `null` to use the model's default.
- Unsupported values return **HTTP 400** from Copilot before streaming starts.
- When the model shares its reasoning, the text arrives as `reasoning_content` on the message
  (streaming: on the deltas), as in DeepSeek-style clients. Not every model shares it.

</details>

<details>
<summary><b>🗂️ Structured output</b></summary>

```json
{"model": "claude-sonnet-5.5", "messages": [{"role": "user", "content": "Capital of France?"}],
 "response_format": {"type": "json_schema", "json_schema": {"name": "answer",
   "schema": {"type": "object", "properties": {"capital": {"type": "string"}}, "required": ["capital"]}}}}
```

- Use a model with `supports_structured_outputs: true`; others return **HTTP 400** (Copilot's
  `/chat/completions` would silently ignore the schema).
- Schema requests go to an API that enforces the schema: the Responses API (GPT, Grok and MAI
  models) or the Messages API (Claude). `strict` defaults to `false`, as in the OpenAI Chat
  Completions API. For Claude, objects without `additionalProperties` get
  `"additionalProperties": false`, which the Messages API requires.
- `{"type": "json_object"}` is passed on as a hint; models may still wrap the JSON in prose.

</details>

<details>
<summary><b>🧲 Embeddings</b></summary>

```bash
curl http://localhost:8080/v1/embeddings \
  -H "Authorization: Bearer my-secret" -H "Content-Type: application/json" \
  -d '{"model": "text-embedding-3-small", "input": ["first text", "second text"]}'
```

- `model` is required; `DEFAULT_MODEL` is a chat model. Embedding models are not listed in
  `/v1/models`.
- `input` is a string or an array of strings, up to 512 per request. Copilot does not accept
  token arrays, which some clients send by default (LangChain: set
  `check_embedding_ctx_length=False`).
- `dimensions` and `encoding_format` (`float` or `base64`) are supported.

</details>

<details>
<summary><b>🦙 Ollama API</b></summary>

The Ollama endpoints follow the current Ollama API, so the official `ollama` libraries and
Ollama-based apps work unchanged:

- `/api/chat` supports `tools` (results go back as `role: "tool"` messages with `tool_name`),
  `think` (`true`, `false` or a level such as `"high"`; reasoning text arrives in `thinking`),
  `format` (`"json"` or a JSON schema) and `images`.
- `/api/generate` supports `system`, `images`, `think` and `format`. `raw` and `suffix` return
  **HTTP 400**.
- `/api/show` reports `capabilities` (`completion`, `tools`, `vision`, `thinking`) and the context
  length in `model_info`; unknown models return **404**. `/api/ps` is always empty.
- Options: `temperature`, `top_p`, `num_predict` and `stop`. Model management (`pull`, `create`,
  `delete`, …) and `keep_alive` don't apply to Copilot models.

</details>

<details>
<summary><b>🧯 Completion failures and timeouts</b></summary>

- Each chat request has a total budget, five minutes by default (`COMPLETION_TIMEOUT`), on both
  APIs.
- Copilot errors are returned explicitly; they are never reported as empty "successful" answers.
- Errors before streaming starts keep Copilot's HTTP status, error type, code and `Retry-After`
  header. Network failures and truncated responses return **502**; a timeout returns **504**.
- A prompt over the model's limit returns **400** with OpenAI's code `context_length_exceeded` on
  `/v1/chat/completions`, so clients can compact the conversation or switch models.
- Request bodies over 50 MB return **413**.
- After SSE has started, failures are sent as an OpenAI `error` event followed by `[DONE]`,
  without a `finish_reason`.
- On the Ollama API, failures before any output use the HTTP status; after streaming has started,
  the stream ends with an `{"error": "..."}` line and no `"done": true`.

</details>

<details>
<summary><b>🧮 Token usage</b></summary>

Responses report the token usage Copilot reports for the request:

- OpenAI: `usage` with `prompt_tokens`, `completion_tokens`, `total_tokens`,
  `prompt_tokens_details` (`cached_tokens`, `cache_write_tokens`) and
  `completion_tokens_details.reasoning_tokens`.
  Streams include it only when `stream_options.include_usage` is set.
- Ollama: `prompt_eval_count` and `eval_count` on the final response.

Prompt token counts include cache reads and writes. Token usage and cost are also exported as Prometheus
metrics and recorded per request for the [admin API](docs/admin-api.md).

Usage is omitted when Copilot reports none.

</details>

## 🤖 Claude Code and Codex

Coding agents talk to the server in their own APIs, which it relays to the same API at Copilot
without translation: Claude Code uses the Anthropic Messages API (`/v1/messages`) with Copilot's
Claude models, Codex the OpenAI Responses API (`/v1/responses`) with Copilot's GPT models. Tools,
thinking, prompt caching and streaming work as with the vendors' own services, and every request
is metered like any other.

**Claude Code**: set the base URL and a token (the `API_KEY`, or any value when none is set):

```bash
export ANTHROPIC_BASE_URL=http://127.0.0.1:8080
export ANTHROPIC_AUTH_TOKEN=my-secret
claude
```

Or put both under `env` in `~/.claude/settings.json`. Claude Code's model names such as
`claude-opus-5-5` map to Copilot's `claude-opus-5.5`.

**Codex**: add a profile, `~/.codex/copilot.config.toml`, and run `codex --profile copilot`:

```toml
model_provider = "copilot-model-bridge"
model = "gpt-5.3-codex"

[model_providers.copilot-model-bridge]
name = "Copilot Model Bridge"
base_url = "http://127.0.0.1:8080/v1"
wire_api = "responses"
http_headers = { Authorization = "Bearer my-secret" }   # only with API_KEY
```

The [Mac app](#-copilot-model-bridge-for-macos) can write both configurations for you
(**Settings → Agents**, opt-in, with a preview of every change).

- Use models of the agent's family: Claude models (`/v1/messages` in their `endpoints`) for
  Claude Code, models with `/responses` for Codex. Others return **HTTP 400** with a list of
  suitable models.
- Requests are stateless: Copilot rejects `store: true` and `previous_response_id`; Codex and
  Claude Code don't need them.
- Tool results continue the turn: such requests are sent with `X-Initiator: agent`, so Copilot
  counts one premium request per prompt, not per tool round.
- Long turns get `AGENT_COMPLETION_TIMEOUT` (30 minutes) and keepalives while the model thinks.

## 🚦 LiteLLM

The [LiteLLM](https://docs.litellm.ai/) proxy can sit in front of the server to add virtual keys,
budgets and fallbacks. Start from [`docs/litellm-config.yaml`](docs/litellm-config.yaml):

```bash
pip install 'litellm[proxy]'
export BRIDGE_API_KEY=my-secret                          # the server's API_KEY
export LITELLM_MASTER_KEY=sk-$(openssl rand -hex 32)
litellm --config docs/litellm-config.yaml
```

| Models | LiteLLM model | `api_base` |
|---|---|---|
| Claude | `anthropic/<model>` | `http://127.0.0.1:8080` (no `/v1`) |
| GPT, embeddings | `openai/<model>` | `http://127.0.0.1:8080/v1` |
| Gemini | `custom_openai/<model>` | `http://127.0.0.1:8080/v1` |

With these prefixes, every model works on LiteLLM's `/v1/chat/completions`, `/v1/messages` and
`/v1/responses`. `openai/` works for GPT models only: LiteLLM sends its Messages and Responses
requests to `/v1/responses`, which Claude and Gemini models don't support.

- **Claude names:** use Anthropic's spelling (`claude-haiku-5-5`). LiteLLM has no prices for
  Copilot's (`claude-haiku-5.5`) and records those requests without a cost.
- **Costs** are LiteLLM's list-price estimates, not what Copilot bills. Models it has no price for,
  such as Gemini here, need `input_cost_per_token` and `output_cost_per_token`.
- **Health checks and retries** are real requests that use Copilot quota. Keep
  `background_health_checks` off and `num_retries` low.
- **Context-window fallbacks** work for Claude models and for chat requests. They don't work for
  requests that LiteLLM sends to `/v1/responses`, which include chat with Codex models: that API
  relays Copilot's own error, which LiteLLM doesn't recognize.
- **Model list:** Gemini models work but are missing from LiteLLM's `/v1/models`, because it can't
  expand wildcards for `custom_openai/`. Add an entry per model to list them.
- **Docker:** from another container, use the server's service name instead of `127.0.0.1`, and
  set `API_KEY`.

LiteLLM also has its own `github_copilot/` provider, which needs no extra server. By default it
identifies itself to Copilot as VS Code; this server identifies itself as the Copilot CLI.

## 🔎 Exploring models

GitHub adds and retires Copilot models regularly. The server tracks the catalog and shows it in
several ways:

- **`/models`**: a page listing every model of your account with its status, upstream API,
  context and output limits, capabilities and reasoning levels, plus the changes since the
  server started. It needs no API key and shows no account data beyond the model list.
- **`GET /v1/models`**: the models in your Copilot model picker. Add `?all=true` to include
  models that are `hidden` (served but not in the picker, such as pinned versions) or
  `disabled` (enable them in your [Copilot settings](https://github.com/settings/copilot)
  first). `GET /v1/models/{id}` returns one model. The objects parse with both the OpenAI and the
  Anthropic SDKs.
- **Changes**: the catalog is cached for ten minutes and refreshed when it is next used (any
  request, the models page or the Mac app). The server compares each refresh with the previous
  one, logs `model catalog changed` with the added, removed and changed IDs, and counts them in
  `copilot_model_catalog_changes_total`. The Mac app shows a **New** badge for a week and can
  notify you.

| `/v1/models` field | Meaning |
|---|---|
| `name`, `vendor`, `version`, `preview` | From Copilot's catalog |
| `status` | `available`, `hidden` or `disabled` |
| `api` | Upstream API used for chat: `chat_completions` or `responses` |
| `endpoints` | Copilot endpoints the model supports |
| `context_window`, `max_prompt_tokens`, `max_output_tokens` | Token limits; omitted when not reported |
| `supports_tools`, `supports_parallel_tool_calls`, `supports_vision`, `supports_structured_outputs`, `supports_files` | Capabilities |
| `supports_reasoning_effort`, `supported_reasoning_efforts` | Reasoning levels |
| `created`, `created_at` | When this server first saw the model |

Values come from Copilot's catalog and are never inferred from model names.

```bash
curl -s localhost:8080/v1/models?all=true -H "Authorization: Bearer my-secret" \
  | jq -r '.data[] | [.id, .status, .context_window, (.supported_reasoning_efforts // [] | join(","))] | @tsv'
```

## 🍏 Copilot Model Bridge for macOS

**Your Copilot models, one click away on your Mac.** Copilot Model Bridge runs the proxy from the menu bar. You don't need Docker or a token: it uses your [GitHub CLI](https://cli.github.com/) (`gh`) sign-in, serves `http://127.0.0.1:8080/v1`, and shows every request as it happens.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/popover-dark.png">
    <img src="docs/images/popover-light.png" width="300" alt="Copilot Model Bridge menu bar popover: running status, Copilot quota, recent requests and per-model latency">
  </picture>
  &nbsp;
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/activity-requests-dark.png">
    <img src="docs/images/activity-requests-light.png" width="520" alt="Activity window listing requests with client, model, duration, time to first token, tools and tokens">
  </picture>
</p>
<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/models-dark.png">
    <img src="docs/images/models-light.png" width="720" alt="Models window listing every Copilot model with vendor, status, context and output limits, capabilities, reasoning levels and a New badge">
  </picture>
</p>

Install it with Homebrew or from the [latest release](https://github.com/olohmann/copilot-model-bridge/releases/latest):

```bash
brew trust olohmann/tap          # one-time: trust the third-party tap
brew install --cask olohmann/tap/copilot-model-bridge
```

It needs macOS 27+ on Apple silicon. More at **[copilot-model-bridge.lohmann.io](https://copilot-model-bridge.lohmann.io/)**.

- ⚡ **Live activity:** client, model, latency, time to first token, tool calls, tokens and errors for every request, with per-model p50/p95 latency.
- 🔐 **Local and private:** listens on `127.0.0.1` only, uses your own `gh` login (the token is never stored by the app), and keeps metadata only in memory. Prompts and responses are never recorded.
- 📊 **Copilot at a glance:** your account, premium-request quota, and alerts for sign-out, crashes and low quota.
- 🔎 **Models window:** every model with its capabilities and limits, a **New** badge for recent additions, recently retired models, and optional notifications when GitHub changes the catalog.
- 🪄 **Raycast, if you want it:** an opt-in integration adds a "GitHub Copilot (local)" provider built from your live model catalog. It shows a diff and asks before writing, and it only ever touches its own block.
- 🤖 **Claude Code and Codex, if you want them:** opt-in setup in Settings → Agents points Claude Code (`~/.claude/settings.json`) and Codex (a `copilot` profile) at the bridge, after showing you the change.
- 🔄 **Always current:** Sparkle checks for EdDSA-signed updates once a day; opt into betas in Settings.

*First run:* the app needs the GitHub CLI. The Homebrew cask installs it; with the DMG, run `brew install gh` (or install it [another way](https://cli.github.com/)). If the menu shows **Not signed in**, click **Sign In…**: Terminal runs `gh auth login`, and the app picks up the sign-in automatically. Logs are in `~/Library/Logs/CopilotModelBridge/`. Unofficial project, not affiliated with GitHub.

## 🪄 Raycast

The wrapper works as a [Raycast custom provider](https://manual.raycast.com/ai/custom-providers).
Add it to `~/.config/raycast/ai/providers.yaml`:

```yaml
providers:
  - id: ghcp
    name: GitHub Copilot
    base_url: https://copilot.example.com/v1
    api_keys:
      ghcp: GHCP_WRAPPER_KEY        # only if API_KEY is set
    models:
      - id: claude-sonnet-5.5
        name: Claude Sonnet 5.5
        context: 1000000            # ← context_window from /v1/models
        abilities:
          vision:
            supported: true         # ← supports_vision
          reasoning_effort:
            supported: true         # ← supports_reasoning_effort
          tools:
            supported: true         # structured tool calling
          system_message:
            supported: true
          temperature:
            supported: false
```

Populate each model from your deployment's `/v1/models` output, and enable abilities only when
the catalog confirms them. Raycast watches the file and reloads it automatically. On a Mac, the
[Copilot Model Bridge app](#-copilot-model-bridge-for-macos) can generate and maintain a local provider for you.

## 🚢 Deploy

### 🐳 Docker

`ghcr.io/olohmann/copilot-model-bridge` is a multi-arch image (`linux/amd64`, `linux/arm64`)
built on **distroless** `gcr.io/distroless/static-debian13`.

- It contains no shell, package manager, Node.js, or npm.
- It includes only the server binary, so set `GITHUB_TOKEN`.
- It runs as uid/gid `1000`.
- It sets `HOST=*` to accept connections from outside the container. Set `API_KEY` unless you
  publish the port on this machine only (`-p 127.0.0.1:8080:8080`).
- Its `HEALTHCHECK` uses `/server --healthcheck`.

> Configure containers through environment variables (`PORT`, `API_KEY`, …), not CLI flags.
> The health check runs as a separate process and reads only the environment.

```bash
docker build -t copilot-model-bridge .
VERSION=1.2.3 make docker-build
```

### ☸️ Kubernetes / Helm

```bash
helm install copilot-proxy \
  oci://ghcr.io/olohmann/copilot-model-bridge/charts/copilot-model-bridge \
  --set secrets.githubToken=gho_... \
  --set secrets.apiKey=my-secret
```

Use an externally managed secret with the keys `GITHUB_TOKEN` and, optionally, `API_KEY`:

```bash
kubectl create secret generic copilot-proxy-secret \
  --from-literal=GITHUB_TOKEN=gho_... --from-literal=API_KEY=my-secret
helm install copilot-proxy oci://ghcr.io/olohmann/copilot-model-bridge/charts/copilot-model-bridge \
  --set secrets.existingSecret=copilot-proxy-secret
```

| Value | Default | Description |
|---|---|---|
| `secrets.githubToken` | `""` | **Required.** GitHub token with Copilot access |
| `secrets.apiKey` | `""` | Optional client bearer token |
| `secrets.existingSecret` | `""` | Use a pre-existing Kubernetes Secret |
| `config.port` / `config.logLevel` | `"8080"` / `"info"` | Listen port and log level |
| `config.defaultModel` | `""` | Fallback model; empty uses `claude-haiku-5.5` |
| `metrics.serviceMonitor.enabled` | `false` | Create a Prometheus Operator ServiceMonitor |
| `autoscaling.enabled` | `false` | Enable the HorizontalPodAutoscaler |

The chart is also available in the repository at `charts/copilot-model-bridge/`. Pin a version
with `--version`; Helm skips pre-release charts unless you pass `--devel` or their exact version.

## 🔭 Operations

### Metrics

`GET /metrics` is unauthenticated and Prometheus-compatible.

| Metric | Type | Labels |
|---|---|---|
| `http_requests_total` | Counter | method, path, status |
| `http_request_duration_seconds` | Histogram | method, path |
| `http_requests_in_flight` | Gauge | — |
| `copilot_chat_completions_total` | Counter | model, stream, status |
| `copilot_chat_completion_duration_seconds` | Histogram | model, stream |
| `copilot_tokens_total` | Counter | model, type (`input`, `cache_read`, `cache_write`, `output`, `reasoning`) |
| `copilot_ai_units_total` | Counter | model |
| `copilot_image_attachments_total` | Counter | — |
| `copilot_models` | Gauge | status (`available`, `hidden`, `disabled`) |
| `copilot_model_catalog_changes_total` | Counter | change (`added`, `removed`, `status`) |

Token types `input` (uncached prompt), `cache_read`, `cache_write` and `output` are disjoint, so
their sum is the total; `reasoning` is the part of `output` spent on reasoning.
`copilot_ai_units_total` is the cost Copilot reports for each request (`copilot_usage`), in AI
units.

The `model` label uses the model IDs from the Copilot catalog, plus `auto`. Any other name,
such as a typo or an invalid model, is reported as `other`, so request input cannot create
new series. The catalog is loaded at startup and refreshed on every successful model listing,
including `GET /v1/models`. When a model is loaded, its `copilot_chat_completions_total`
series are created at `0`, so `increase()` and `rate()` count the first request after a
restart. If the catalog cannot be loaded, a prefix rule is used instead (`gpt-`, `claude-`,
`gemini-`, …).

### How it works

The server keeps no conversation state. Each chat request is forwarded to Copilot's model API
as one streaming HTTP request; buffered responses are assembled from the stream.

- Requests go to `/chat/completions` unchanged apart from the resolved model, so Copilot
  applies every option it supports and rejects the rest with its own error.
- `/v1/responses` and `/v1/messages` are relayed to the same Copilot endpoint byte for byte;
  the server only resolves the model and reads the stream for metering.
- Chat Completions requests for models that only offer the Responses API (current GPT models)
  and requests with `file` parts or JSON schemas are translated to `/responses` or the
  Anthropic-style `/v1/messages`. Options with no
  equivalent there, such as `presence_penalty`, return **HTTP 400** instead of being dropped.
  Output limits below 16 tokens are raised to 16, the Responses API's minimum.
- Authentication mirrors the Copilot CLI: the GitHub token is the bearer, with the CLI's
  integration ID; the account's API endpoint, login and quota come from GitHub at startup.
- The model catalog is cached for ten minutes.

## 🔒 Supply-chain security

| Feature | Tool | Purpose |
|---|---|---|
| Image signing | [cosign](https://docs.sigstore.dev/cosign/) (keyless) | Proves the image was built by this repository's workflow |
| Build provenance | [GitHub Attestations](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations) (SLSA) | Records build inputs, environment, and steps |
| SBOM | BuildKit | Software Bill of Materials attached to the image |
| Image scanning | [Trivy](https://trivy.dev/) | CRITICAL/HIGH findings reported to GitHub code scanning |
| Go vulnerabilities | [govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck) | Checks dependencies against the Go vulnerability database |
| Minimal runtime | distroless | No shell or package manager in the image |

```bash
cosign verify \
  --certificate-identity-regexp "https://github.com/olohmann/copilot-model-bridge/" \
  --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
  ghcr.io/olohmann/copilot-model-bridge:latest

gh attestation verify oci://ghcr.io/olohmann/copilot-model-bridge:latest --owner olohmann
```

Releases from 2.1.2 on are signed in cosign 3's format: use cosign 3, or add `--new-bundle-format` with
cosign 2.6. Cosign 2 verifies releases up to 2.1.1 without the flag.

## 🔀 Moving from ghcp-sdk-oai-wrapper

Until 2.0 this project was [`olohmann/ghcp-sdk-oai-wrapper`](https://github.com/olohmann/ghcp-sdk-oai-wrapper).
That repository is archived; its 1.x releases, images and charts stay available. Everything else
moved to the new name:

| | Before (1.x) | Now (2.0) |
|---|---|---|
| Repository | `olohmann/ghcp-sdk-oai-wrapper` | `olohmann/copilot-model-bridge` |
| Docker image | `ghcr.io/olohmann/ghcp-sdk-oai-wrapper` | `ghcr.io/olohmann/copilot-model-bridge` |
| Helm chart | `oci://ghcr.io/olohmann/ghcp-sdk-oai-wrapper/charts/ghcp-sdk-oai-wrapper` | `oci://ghcr.io/olohmann/copilot-model-bridge/charts/copilot-model-bridge` |
| Binary | `ghcp-sdk-oai-wrapper` | `copilot-model-bridge` |
| Go module | `github.com/olohmann/ghcp-sdk-oai-wrapper` | `github.com/olohmann/copilot-model-bridge` |

- **Mac app:** nothing to do. The app keeps its name and settings, and 2.0.0 is offered through
  the normal update check. The Homebrew cask is still `olohmann/tap/copilot-model-bridge`.
- **Helm:** the chart's new name changes resource names and selector labels. To upgrade an existing
  release in place, keep the old names with `--set nameOverride=ghcp-sdk-oai-wrapper`; otherwise
  uninstall the old release and install the new chart.
- **From source:** `make install` now installs `~/.local/bin/copilot-model-bridge`; remove the old
  `~/.local/bin/ghcp-sdk-oai-wrapper`.
- Environment variables are unchanged. The server now identifies itself to Copilot as
  `copilot-model-bridge/<version>` in its User-Agent.

**Breaking changes in 2.0:**

- The Copilot CLI is no longer used or bundled, and `COPILOT_CLI_PATH` is gone. Set `GITHUB_TOKEN`
  (an OAuth token such as `gh auth token`, or a fine-grained token with the Copilot Requests
  permission; classic `ghp_` tokens don't work) or sign in with `gh auth login`.
- Tool calling is stateless: send the whole conversation, including assistant `tool_calls` and the
  `tool` results, on every request. Requests with only the latest tool results return 400.
- `--mode` and `MODE` are removed: every API is served on one port. `--mode` is an unknown flag and
  stops the server.
- JSON schemas (`response_format`, Ollama `format`) on models without structured outputs return 400.

## 🧑‍💻 Development

```bash
make test              # unit and integration tests; no network or token needed
make test-race         # the same with the race detector (as CI runs them)
make test-integration  # only test/integration: the full server against a fake Copilot API
make lint              # go vet
make test-e2e          # live tests of every API; requires GITHUB_TOKEN or `gh auth login`
E2E_MODEL=<model-id> E2E_CLAUDE_MODEL=<id> E2E_RESPONSES_MODEL=<id> make test-e2e
make mac-test          # GHCPCore Swift tests
make mac-app           # build "macos/build/Copilot Model Bridge.app" (set DEVELOPER_ID to sign)
make help              # all targets
```

```text
cmd/server/              Entrypoint, flags, health-check subcommand
internal/server/         Routes and middleware: the complete HTTP handler
internal/config/         Environment and flag configuration
internal/copilot/        Copilot HTTP client: auth, catalog, chat/Responses/Messages routing
internal/handler/        OpenAI handlers: chat, models, health
internal/native/         Responses and Messages relays for Codex and Claude Code
internal/discovery/      /models page and OpenAPI description
internal/oai/            OpenAI types and SSE writer
internal/ollama/         Self-contained Ollama API: types, NDJSON, handlers
internal/middleware/     Bearer-token auth
internal/metrics/        Prometheus metrics and middleware
internal/observe/        In-memory activity recorder (metadata only) and event bus
internal/admin/          Loopback admin API for the macOS app
macos/                   Copilot Model Bridge.app (SwiftUI, target GHCP) · GHCPCore package · build/sign/notarize scripts
test/integration/        Integration tests: full server against a fake Copilot API, binary smoke test
test/e2e/                Build-tagged end-to-end tests against live Copilot
charts/                  Helm chart
```

### CI and releases

- **CI** (`ci.yml`) runs on pushes to `main` and on pull requests.
  - Go build, unit and integration tests (race detector), vet, and `govulncheck`
  - Commit-identity checks
  - Helm lint
  - Docker build, smoke test, and Trivy scan
  - macOS app: GHCPCore tests and an unsigned build on the `xcode-27` runner
- **Release** (`release.yml`) runs when you push a `v*` tag, such as
  `git tag v1.2.3 && git push origin v1.2.3`.
  - Validate the build.
  - Build the binaries (linux/darwin × amd64/arm64), Docker image, and Helm chart.
  - Publish them as a GitHub Release with checksums.
  - All artifacts share the tag's version. Docker tags are `1.2.3`, `1.2`, `1`, `latest`, and
    `sha-<commit>`.
  - The macOS app is signed and notarized locally. After the release is published, run
    `macos/scripts/release.sh 1.2.3` to attach the DMG, the Sparkle update, and `appcast.xml`,
    publish the update feed on the website, and update the Homebrew cask. See
    [docs/macos-release.md](docs/macos-release.md).
- **Pre-releases** use a tag with a suffix, such as `v2.1.0-beta.1`. They are published as
  GitHub pre-releases and never become the latest release. Docker gets only the exact version
  tag (plus `sha-<commit>`), and the Mac app appears only on the update feed's beta channel, with
  no cask update. Stable users are never offered them.

## 📄 License

[MIT](LICENSE) © Oliver Lohmann
