# ADR 0026: Prewarm on client open, and model state and controls for Open WebUI

## Status

Accepted (2026-11-30). Proposed 2026-11-30. Implemented by [CORE-340](../../specs/core/340-D-prewarm-on-client-open/spec.md).
Supersedes ADR 0011 §2 for one case (a marked `GET /v1/models` is
presence, not activity), ADR 0019 §2 ("never gets `Start` or `Stop`") for
the two root model-control paths, ADR 0012 §3 and ADR 0010 §2 (in
explicit mode no inference-key request changes desired state) for those
same paths, and
the last sentence of ADR 0021 §7 (Open WebUI lists the dev model to every
user). Adds a first idle window to ADR 0011 §1 for prewarm starts.
Changes the default `maxProvisionAttemptsPerHour` from 3 to 10 (ADR 0003).

## Context

In on-demand mode (ADR 0019) the first chat message starts the GPU, so
the user waits the whole cold start (about 126 s on a cache hit, 2 to
6 min on a miss) after sending. A start at the moment the user opens the
chat site, Conduit or OpenCode overlaps the cold start with typing time.

Open WebUI v0.13.4 offers no hook on page load, new chat or typing. The
one early signal is its model list: every browser page load and every
Conduit cold launch makes Open WebUI call the connection's `GET /models`
for that user (`MODELS_CACHE_TTL` 1 s). Pending users get 401 from
`/api/models` and cause no upstream call. Other callers of `/v1/models`
have no person behind them: the admin connection check, an Open WebUI
call with no user, the smoke test, other clients that poll.

A connection with `"provider": "llama.cpp"` makes Open WebUI read
`status.value` per model from `/models`, show a "Loaded" dot for
`loaded`, and give admins an Eject button (`POST {root}/models/unload`)
and a Load button (`POST {root}/models/load`), where `{root}` is the base
URL without `/v1`. Both calls carry the connection's inference key.

Open WebUI calls both connections, prod and dev, on every page load.

## Decision

1. **Presence signal.** A `GET /v1/models` with a non-empty
   `X-VKLLM-Prewarm` header is presence. Open WebUI sends
   `X-VKLLM-Prewarm: {{USER_ID}}` on the production connection only,
   through `OPENAI_API_CONFIGS`; the OpenCode TUI plugin sends `1`.
   Without the header `/v1/models` stays inert. The value is never logged.
2. **Prewarm is a demand.** Presence calls `Demand` in the background with
   start origin `prewarm`, only when `onDemand.prewarm.enabled` is true and
   the mode is on-demand. `/v1/models` still answers at once. Like a chat
   demand, it does nothing while the GPU drains or is destroyed, and it
   uses the same gates (budget, balance, attempts, backoff). There is no
   debounce: the controller already ignores a demand while a start runs.
3. **No cancel before Ready.** An unattended prewarm start is never
   cancelled before Ready (`cancelUnattendedStart` acts only on origin
   `demand`).
4. **First idle window.** A GPU whose start origin is `prewarm` and that
   has admitted no inference since Ready is destroyed at
   `readyAt + onDemand.prewarm.firstIdleWindow` (10 min). The first
   `Admit` ends the window, and ADR 0011 §1 applies from then on. The idle
   rule still never fires while a request is in flight. The deadline is a
   function of the persisted origin, `readyAt` and
   `lastInferenceFinishedAt` only, so an explicit `Start` that upgrades the
   origin to `explicit` restores the ADR 0011 window and never goes
   beyond it.
5. **Attempts.** Prewarm creates count toward
   `maxProvisionAttemptsPerHour`, whose default becomes 10.
6. **Model state.** `/v1/models` and the root `GET /models` return
   `status.value` per model from an in-memory controller state read:
   Idle, Draining, Destroying → `unloaded`; Searching through Loading →
   `loading`; Ready, Serving → `loaded`. Neither call reads the store.
7. **Model controls.** The gateway serves root `POST /models/load`
   (explicit `Start`, the same as `vk-llm start`) and root
   `POST /models/unload` (`Stop`, the same as `vk-llm stop`) with an
   inference key, in every provisioning mode. Both answer JSON at once.
   Root `POST /models` and `DELETE /models` answer `405 model_fixed`;
   `GET /models/sse` answers a JSON 404. The HTTPRoute and the Ingress
   expose only `/v1` and `/api/v1`, so the root paths are reachable only
   inside the cluster, in practice from Open WebUI, whose UI offers them
   to admins only. Management tokens get 403 on the root paths.
8. **Model visibility.** Open WebUI runs with
   `BYPASS_MODEL_ACCESS_CONTROL=false`. An admin makes the production
   model Public; the dev model stays admin-only plus explicit user
   grants. A model rename needs one admin edit.

## Alternatives considered

- **Wake on every `/v1/models`.** Rejected: probes, the admin connection
  check and polling clients would rent GPUs.
- **`ENABLE_FORWARD_USER_INFO_HEADERS`.** Rejected: sends name and email
  to both gateways on every call; the gateway needs only presence.
- **A signed JWT header.** Rejected: a new secret and verification code
  for no gain over the inference key.
- **Cancel a prewarm start after a grace period.** Rejected: saves cents
  and loses the start when the user types late.
- **A debounce setting.** Rejected: the idempotent controller already
  collapses repeated demands.
- **A separate operator key, or a management token in an Open WebUI
  header, for Eject.** Rejected: a key format change and a platform PR,
  or a management token sent on every chat request. A stop costs nothing;
  the cluster boundary is enough.
- **Hide the dev connection (`enable: false`).** Rejected: the operator
  wants the dev model for admins and chosen users.

## Consequences

- In explicit mode an inference key on a root path can start and stop the
  GPU (Load, Eject). The inference path itself (`/v1/*`) still never
  starts a GPU in explicit mode. Constitution C-7a's "only through the
  management API" describes the initial release, as ADR 0019 already
  shows; its rule that only a finished inference extends the idle
  deadline holds. C-16 holds: the root paths are an inference-key surface
  and reject management tokens.
- CORE-060 R6 and AC7 (`/v1/models` without a controller call) and R8
  (no `Start` or `Stop`) no longer hold as written.
- CORE-270 R10 changes: after a rename an admin makes the new model
  Public once; `make gitops-check` no longer pins the bypass.
- CORE-280 R16 and AC6 change: the dev model is listed to admins and
  granted users only.
- A prewarm that nobody uses costs about 16 min of GPU at most (boot plus
  the 10-min window), about $0.20 at $0.70/h.
- Rentals record origin `prewarm`; `vk-llm rentals` shows an ORIGIN column.

## Risks

- A presence call that no person made rents a GPU. Mitigation: the header
  is set only on the production connection, Open WebUI sends no user id
  without a user, and the budget and attempt gates still apply.
- Any holder of an inference key inside the cluster can start (Load) and
  stop (Eject) the GPU. Mitigation: the paths are not exposed outside the
  cluster; a start is bounded by the hourly attempt cap and the budget; a
  stop costs nothing, and the next chat or Load starts the GPU again.
- An admin can forget to make a renamed model Public, and users then see
  no model. Mitigation: the rename procedure in the README lists the step.
