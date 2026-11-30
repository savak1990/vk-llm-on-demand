# ADR 0025: The gateway serves the Anthropic Messages API on the same /v1

## Status

Proposed (2026-11-30). Implemented by [CORE-360](../../specs/core/360-P-anthropic-messages-api/spec.md).
Extends the inference API of ADR 0012 (adds routes) and the held stream
of ADR 0019 (a second encoding). ADR 0002 and ADR 0022 stay: the worker
and its arguments do not change.

## Context

Claude Code calls `POST /v1/messages` on any `ANTHROPIC_BASE_URL`, with
`Authorization: Bearer` from `ANTHROPIC_AUTH_TOKEN`. `llama-server` has
served the Anthropic Messages API natively since build b7187; the pinned
build b12808 also has the b8906 fix that keeps prefix caching across
Claude Code requests. The gateway allows only the OpenAI routes, and all
its errors and its held progress stream are in the OpenAI format, which
Claude Code cannot parse.

## Decision

1. **One `/v1`.** `POST /v1/messages` and `POST /v1/messages/count_tokens`
   sit beside the OpenAI routes. The two formats share no path except
   `GET /v1/models`, which returns the Anthropic list shape when the
   request has an `anthropic-version` header and the OpenAI shape
   otherwise.
2. **Same rules as chat.** Inference-key auth, the exact alias for
   `model`, the `max_tokens` clamp, the rate limit and the idle activity
   apply unchanged.
3. **Same hold, Anthropic encoding.** A streaming request on a stopped
   GPU in on-demand mode holds: a visible `text` block with the status
   line, progress as `thinking_delta`, `ping` heartbeats, then the
   upstream stream with its `message_start` dropped and its block
   indexes shifted. The next turn strips those blocks from the history.
4. **Anthropic errors.** Every error a Claude Code request can see uses
   `{"type":"error","error":{"type","message"}}`, typed from the HTTP
   status.
5. **`count_tokens` is free.** It is forwarded only to a ready GPU, is
   not counted in flight, never moves the idle deadline and never starts
   a GPU; otherwise it returns 404 and Claude Code estimates.

## Alternatives considered

- **`/openai/v1` and `/anthropic/v1` prefixes.** Clearer names, but a
  migration of every client and two names per route for no new function.
  Rejected by the operator for now.
- **Refuse a cold start with 503 and let Claude Code retry.** One day
  less work, but it breaks the rule that a stream request holds.
- **Hold with `ping` only.** No visible sign that a start is under way.
- **Accept any `model` name.** No setup, but a typo never fails and the
  two routes would differ.

## Consequences

- One handler now has two response shapes, chosen by a header.
- The held stream must parse each upstream event to shift `index`; a
  change in llama-server's event format breaks the cold-start turn only.
- Anthropic does not support Claude Code on non-Claude models; a client
  break after a Claude Code update is ours to fix.
- The lab body limit rises to 4 MiB because Claude Code resends the full
  conversation on every turn.
