---
id: "CORE-360"
status: "READY"
updated: "2026-11-30"
depends_on: ["CORE-060", "CORE-220", "CORE-090"]
adrs: ["0025", "0012", "0019", "0002", "0022", "0011"]
---

# 360 — Anthropic Messages API on the gateway, for Claude Code

**Status note:** READY, written 2026-11-30 after a design session with the
operator. All decisions below were agreed in chat. They are recorded in
[ADR 0025](../../../docs/adr/0025-anthropic-messages-api.md) (Proposed).

**Complexity:** M
**Risk:** medium — a stream rewrite that is wrong breaks every Claude Code turn after a cold start
**Estimated effort:** 3 days
**Recommended model:** standard
**Depends on:** [CORE-060](../060-D-gateway-openai-api/spec.md), [CORE-220](../220-D-automatic-gpu-start/spec.md), [CORE-090](../090-D-observability/spec.md)

## Problem

Claude Code can use any server that speaks the Anthropic Messages API
(`ANTHROPIC_BASE_URL`). The gateway serves only `GET /v1/models` and
`POST /v1/chat/completions`, so Claude Code gets 404 on its first call.

`llama-server` serves `POST /v1/messages` and
`POST /v1/messages/count_tokens` natively since build b7187 (streaming,
tool use, thinking blocks). The pinned build b12808 is past b8906, which
fixes prefix caching for Claude Code's per-request billing header. The
worker needs no change; only the gateway blocks the path.

## Outcome

The operator points Claude Code at `https://llm.<root-domain>` with an
inference key and the model alias. Claude Code works against the rented
GPU. A request on a stopped GPU in on-demand mode holds the stream and
shows the same progress as the OpenAI route, then answers.

## Scope

Includes: the two new routes, the `anthropic-version` switch on
`/v1/models`, the Anthropic error shape, the held stream in Anthropic
events, the history strip, the `count_tokens` rules, metrics labels, the
4 MiB body limit in `gitops/values.yaml`, the README section, ADR 0025.

Excludes: `x-api-key` auth (Claude Code sends `Authorization: Bearer`
with `ANTHROPIC_AUTH_TOKEN`), path prefixes such as `/anthropic/v1`, a
model name map (any name other than the alias stays 404), `HEAD
/api/hello` (404 is safe), prompt-cache `cache_control` (llama-server
ignores it), image input (`--no-mmproj`), and any worker change.

## Design and contracts

### Routes

| Route | Auth | Upstream | Idle activity |
|---|---|---|---|
| `POST /v1/messages` | inference key | `POST /v1/messages` | yes, as chat |
| `POST /v1/messages/count_tokens` | inference key | `POST /v1/messages/count_tokens` | no |
| `GET /v1/models` | inference key | none (config) | no |

The mux matches the path only, so `?beta=true` and any `anthropic-beta`
header pass through. The middleware chain and the per-key rate limit are
the same as for chat.

### `/v1/models`

If the request has an `anthropic-version` header, the body is the
Anthropic list shape; otherwise it is the current OpenAI shape.

```json
{"data":[{"type":"model","id":"<alias>","display_name":"<alias>","created_at":"<RFC 3339 start time>"}],
 "has_more":false,"first_id":"<alias>","last_id":"<alias>"}
```

### Request body (`/v1/messages`)

1. `model` must equal `ModelAlias`, else 404 `not_found_error`.
2. `stream`, if present, must be a bool, else 400 `invalid_request_error`.
3. `max_tokens` is clamped to `MaxTokensCap` and injected if absent, as
   for chat.
4. The history strip below runs, then the body is re-marshalled and sent
   with the worker key, the same as chat.

`count_tokens` applies rules 1 and 4 only. Claude Code sends
`thinking: {"type":"adaptive"}` with no budget and `max_tokens: 32000`;
llama-server ignores `adaptive`, so no thinking field is changed.

### Errors

Every error on `/v1/messages*`, and on any other request with an
`anthropic-version` header except `/v1/chat/completions`, uses the
Anthropic shape, middleware errors included:

```json
{"type":"error","error":{"type":"<type>","message":"<message>"}}
```

| HTTP status | `error.type` |
|---|---|
| 400, 405 | `invalid_request_error` |
| 401 | `authentication_error` |
| 403 | `permission_error` |
| 404 | `not_found_error` |
| 413 | `request_too_large` |
| 429 | `rate_limit_error` |
| 5xx | `api_error` |

The HTTP status, the `Retry-After` header and the message text stay as
on the OpenAI route. `backend_unavailable` keeps its text ("GPU backend
is stopped; start it with `vk-llm start`"). An upstream 4xx body is
always rewritten into this shape, with the upstream `error.message` kept
(llama-server sends an integer `code`, so it is never passed through);
upstream 401, 403, 3xx and 5xx still become 502 and call
`ReportUpstreamFailure`. After the response headers are
sent, an error is one event:

```
event: error
data: {"type":"error","error":{"type":"api_error","message":"<message>"}}
```

### Ready GPU

The gateway forwards the request and copies the upstream response. A
stream is copied with a flush after each read, as for chat. TTFT is
the first byte, as for chat; tokens/s counts `content_block_delta`
events only.

### Stopped GPU, explicit mode

503 with the `backend_unavailable` text, in the Anthropic shape. A stream
request gets the same plain 503: no response header has gone out, the
same contract as chat.

### Stopped GPU, on-demand mode

A non-streaming request gets `refuseColdStart` (503, `Retry-After`,
start in the background) in the Anthropic shape.

A streaming request gets the hold. It uses the same queue limit,
`Demand` calls, progress tracker, ticker phrases, heartbeat interval,
`MaxWait` and failure rules as `holdAndProxy`. Only the encoding differs:

| Step | OpenAI route (today) | Anthropic route |
|---|---|---|
| 1 | visible status line in `content` | `message_start` (gateway id, alias, zero usage), then block 0: `text` with the visible status line, started, one `text_delta`, stopped |
| 2 | progress lines in `reasoning_content` | block 1: `thinking` started; each progress line and ticker phrase is a `thinking_delta` |
| 3 | `: keep-alive` comment | `event: ping` |
| 4 | ready: proxy the upstream stream | close block 1, then copy the upstream stream: drop its `message_start`, add 2 to every `index` |
| 5 | failure before ready: progress line + `errorTail` | the reason as a last `thinking_delta`, close block 1, then `event: error` |
| 6 | failure after ready (upstream 4xx/5xx, lost connection): `errorTail` | block 1 is already closed: `event: error` only |

The visible status line and the progress prefix are the existing
constants (`visibleStatusLine`, `progressPrefix`). The token usage in the
dropped upstream `message_start` is lost for that one turn; the
`message_delta` usage still arrives.

### History strip

Claude Code sends the held turn back on the next request. Before the
forward, in each `assistant` message whose `content` is an array:

1. remove a `text` block whose text, trimmed, equals `visibleStatusLine`;
2. remove a `thinking` block whose text starts with `progressPrefix` or
   `legacyProgressPrefix`;
3. if the array is now empty, remove the message.

### `count_tokens`

On a ready GPU the gateway forwards the call without `Admit` and without
`RequestEnd`, so it never counts as in flight and never moves the idle
deadline. A new controller method returns the transport only when the
generation is Ready or Serving. In any other state the answer is 404
`not_found_error`, so Claude Code uses its own estimate. It never calls
`Demand`.

### Metrics

The `route` label gets `messages` and `count_tokens`. No other label
changes.

### Config

`gitops/values.yaml`: `gateway.maxBodyBytes: 4194304`, and one line in
`gitops/templates/application.yaml` that passes it to the chart. Claude
Code sends the full conversation on every turn; its first request is
about 82 KB and 23k tokens, and at 262144 tokens of code the body is
about 1.1 MB. The chart default stays 1 MiB.

### README

A "Claude Code" section beside "OpenCode": the env block below as a
`~/.claude/settings.json` `env` object and as a shell function, with a
warning that the settings file moves every session to the alias.

```sh
ANTHROPIC_BASE_URL=https://llm.<root-domain>
ANTHROPIC_AUTH_TOKEN=<inference-key>
ANTHROPIC_MODEL=<alias>
ANTHROPIC_DEFAULT_HAIKU_MODEL=<alias>
ANTHROPIC_DEFAULT_SONNET_MODEL=<alias>
ANTHROPIC_DEFAULT_OPUS_MODEL=<alias>
CLAUDE_CODE_AUTO_COMPACT_WINDOW=131072
CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
```

## Requirements

- R1. `POST /v1/messages` and `POST /v1/messages/count_tokens` are served
  with inference-key auth; a management token gets 403.
- R2. `GET /v1/models` answers in the Anthropic shape when, and only
  when, `anthropic-version` is present.
- R3. `model` other than the alias gets 404 on both new routes.
- R4. Every error a Claude Code request can see is in the Anthropic shape.
- R5. A streaming request on a stopped GPU in on-demand mode holds with
  the visible line, thinking progress and pings, then answers in one
  well-formed Anthropic stream.
- R6. A finished `/v1/messages` request updates the idle activity; a
  `count_tokens` call never does and never starts a GPU.
- R7. Held progress blocks never reach the model on the next turn.

## Implementation steps

1. Commit the real text stream recorded from the CPU twin image
   (`internal/gateway/testdata/anthropic_stream.txt`). Thinking and
   `tool_use` events in tests use the same framing.
2. Anthropic error writer and the status-to-type map; choose the shape
   per request in the middleware and handlers.
3. `/v1/models` header switch.
4. `/v1/messages` handler: body rules, forward with the upstream path as
   a parameter of the existing proxy code, stream copy and metrics.
5. History strip.
6. Held stream: Anthropic encoders for the hold steps and the index
   rewrite of the upstream stream.
7. `count_tokens` route and the controller transport method.
8. `gitops/values.yaml` body limit, README section, ADR 0025.

## Tests / acceptance criteria

- AC1. `POST /v1/messages?beta=true` with a valid key and the alias
  reaches the fake worker at `/v1/messages` with the worker key and the
  clamped `max_tokens`; the fixture stream reaches the client byte for
  byte.
- AC2. Wrong model, no key, a management token, a 5 MiB body (chart
  default) and the rate limit give 404, 401, 403, 413 and 429, each with
  the Anthropic shape and type from the table.
- AC3. `/v1/models` with `anthropic-version: 2023-06-01` returns the
  Anthropic list; without it, the current body unchanged.
- AC4. Explicit mode, stopped GPU: a request, streaming or not, gets a
  plain 503 `api_error` with the `backend_unavailable` text.
- AC5. On-demand, stopped GPU, non-streaming: 503 with `Retry-After` and
  one `Demand` call.
- AC6. On-demand, stopped GPU, streaming, fake clock: the client gets
  `message_start`, block 0 text with the status line, block 1 thinking
  with the tracker lines, `ping` at the heartbeat interval; at ready the
  fixture follows with no second `message_start` and every `index` + 2;
  the full stream parses with a strict Anthropic event parser.
- AC7. The same hold with a start failure and with `MaxWait` reached
  ends with the reason in thinking, `content_block_stop` and one
  `event: error`.
- AC8. A request whose history holds a held turn reaches the worker with
  the status text and progress thinking blocks removed, and other blocks
  unchanged; an assistant message left empty is removed.
- AC9. `count_tokens` on a ready GPU forwards and leaves `inFlight` and
  the activity time unchanged; on a stopped GPU it returns 404 with no
  `Demand` call.
- AC10. A held stream whose upstream answers 400, and one whose upstream
  connection drops after the first event, end with one `event: error`
  and no `thinking_delta` after block 1 closed. An upstream 400 on a
  ready GPU reaches the client as 400 `invalid_request_error` with the
  upstream message.
- AC11. Manual, on `llm-dev`: Claude Code with the README env block runs
  one cold start through the hold (the status line is visible), then
  one task that reads a file and edits it with tool calls.

## Definition of done

- [ ] AC1 to AC10 pass in CI.
- [ ] AC11 recorded under Evidence.
- [ ] `make specs-check go-build go-test go-lint helm-lint helm-template` pass.
- [ ] ADR 0025 Accepted; status DONE and folder renamed to `360-D-`.

## Open questions

None.

## Evidence

2026-11-30, local probes, no GPU:

- `claude -p` with the README env block against a logging listener sent
  `HEAD /api/hello` and streaming `POST /v1/messages?beta=true` only
  (82 KB body, 20 tools, `max_tokens: 32000`,
  `thinking: {"type":"adaptive","display":"omitted"}`, `system` entries
  inside `messages`). No `count_tokens`, no non-streaming call.
- The same listener served a hand-built held stream (status text block
  0, thinking block 1 with no signature, the recorded stream shifted by
  2). Claude Code printed the answer with no error. On `--continue` it
  resent block 0 and block 1 unchanged, with `signature: ""`.
- The CPU twin (b12808) parsed that real Claude Code body and counted
  22,941 tokens on `count_tokens`.
