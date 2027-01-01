# Admin API

The admin API gives a local supervisor visibility into the proxy. It is how the macOS
menu bar app gets its data. The API is **off by default**, and it runs on its own
listener, never on the public API port.

## Enabling

```bash
ADMIN_ADDR=127.0.0.1:0 ADMIN_TOKEN="$(openssl rand -hex 32)" copilot-model-bridge
```

- Set `ADMIN_ADDR` and `ADMIN_TOKEN` together. Setting only one is a startup error.
- `ADMIN_ADDR` must be a loopback address (`127.0.0.1`, `::1`, or `localhost`).
  Other addresses are a startup error.
- Port `0` picks a free port. The server logs the address it actually uses:
  `{"msg":"admin API starting","addr":"127.0.0.1:54321"}`.
- Every request needs an `Authorization: Bearer <ADMIN_TOKEN>` header and a
  loopback `Host` header. Checking the `Host` header blocks DNS-rebinding attempts
  from browsers.
- Copilot health (auth status and quota) is refreshed every minute, and only
  while the admin API is enabled.

## Privacy

The recorder keeps **metadata only**: client label, model, timing, tool **names**,
token usage, HTTP status, and error messages. It never stores prompts, responses,
tool arguments, tool results, or the raw `User-Agent` header. It holds the last 500
requests in memory, and that history is lost when the process exits.

## Endpoints

All responses are JSON. Timestamps use RFC 3339.

| Method and path | Description |
|---|---|
| `GET /admin/v1/status` | Version, listen address, PID, uptime, in-flight count, and Copilot health (`parked_sessions` is always `0`; it is kept for older clients) |
| `POST /admin/v1/health/refresh` | Same as `status`, but refreshes Copilot health first |
| `GET /admin/v1/requests?limit=N` | Recent request records, newest first, in-flight requests included. Default 100, maximum 500 |
| `GET /admin/v1/stats` | Totals, per-model aggregates (requests, errors, tool rounds, p50/p95 latency, usage), and per-client counts |
| `GET /admin/v1/models` | Every catalog model, including hidden and disabled ones, with its capabilities, and the catalog changes seen since the server started (newest first). See [Models](#models) |
| `POST /admin/v1/models/refresh` | Same as `models`, but fetches the catalog from Copilot first |
| `GET /admin/v1/events` | Server-Sent Events: one `data: {"type":…,"record":…}` line per change, with a `: ping` comment every 15 s |

### Request record

```json
{
  "id": "9f2c41d07a3b8e65",
  "api": "openai",
  "endpoint": "/v1/chat/completions",
  "client": "Raycast",
  "model": "claude-sonnet-5.5",
  "stream": true,
  "reasoning_effort": "high",
  "tool_resume": true,
  "tool_calls": ["clipboard__copy-to-clipboard"],
  "start": "2026-11-30T21:04:10.5Z",
  "first_token_ms": 420,
  "duration_ms": 3400,
  "status": 200,
  "outcome": "tool_calls",
  "usage": {"input_tokens": 1200, "output_tokens": 80, "cache_read_tokens": 0,
            "cache_write_tokens": 0, "reasoning_tokens": 0, "cost": 0}
}
```

In `usage`, `input_tokens` is the whole prompt, including `cache_read_tokens` and
`cache_write_tokens`; `reasoning_tokens` are part of `output_tokens`. `cost` is the billed cost
Copilot reports for the request, in AI units (0 when not reported).

`api` is `openai` (`/v1/chat/completions`, `/v1/embeddings`), `responses` (`/v1/responses`),
`anthropic` (`/v1/messages`) or `ollama`. `client` is a label derived from the User-Agent, e.g.
`Claude Code`, `Codex`, `Raycast` or `OpenAI Python`.

`outcome` has one of these values:

| Value | Meaning |
|---|---|
| `in_flight` | The request is still running |
| `success` | The request completed normally |
| `tool_calls` | The model called tools; the client runs them and sends the results in a new request |
| `error` | Copilot reported an error, or the response status was 4xx/5xx |
| `timeout` | The completion budget (`COMPLETION_TIMEOUT`, five minutes by default) expired (HTTP 504) |
| `cancelled` | The client disconnected before the request finished |

Event `type` is `started`, `updated` (first token, tool call, or error), or `finished`.

### Models

```json
{
  "models": [{
    "id": "claude-sonnet-5.5", "name": "Claude Sonnet 5.5", "vendor": "Anthropic",
    "version": "claude-sonnet-5.5", "preview": false, "status": "available",
    "api": "chat_completions", "endpoints": ["/chat/completions", "/v1/messages"],
    "context_window": 1000000, "max_prompt_tokens": 872000, "max_output_tokens": 128000,
    "vision": true, "tools": true, "parallel_tool_calls": true, "structured_outputs": true,
    "files": true, "reasoning_efforts": ["low", "medium", "high"],
    "first_seen": "2026-12-05T09:00:00Z"
  }],
  "changes": [{"time": "2026-12-05T12:00:00Z", "model": "gpt-6.2-sol", "name": "GPT-6.2 Sol",
               "change": "added", "status": "available"}],
  "error": "set only when the catalog could not be loaded"
}
```

`status` is `available` (in the Copilot model picker), `hidden` (served but not in the picker) or
`disabled` (must be enabled in the Copilot policy settings). `change` is `added`, `removed` or
`status` (the model's status changed to `status`). The first catalog after start is the baseline,
so `first_seen` for its models is the server's start time.
