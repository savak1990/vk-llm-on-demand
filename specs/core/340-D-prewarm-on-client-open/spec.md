---
id: "CORE-340"
status: "DONE"
updated: "2026-11-30"
depends_on: ["CORE-060", "CORE-180", "CORE-220", "CORE-230", "CORE-270", "CORE-280"]
adrs: ["0026", "0003", "0011", "0012", "0019", "0021"]
---

# 340 — Start the GPU when a client opens, and show and control it from Open WebUI

**Status note:** READY, agreed with the operator in a design session on
2026-11-29 and 2026-11-30. Decisions are in
[ADR 0026](../../../docs/adr/0026-prewarm-and-model-state-for-open-webui.md)
(Proposed). The scope grew in the session: besides prewarm, Open WebUI
shows the GPU state as a "Loaded" dot and gets Load and Eject buttons, and
the dev model becomes visible to admins and chosen users only.

**Complexity:** M
**Risk:** high — a false signal rents a GPU with nobody present
**Estimated effort:** 2 days
**Recommended model:** standard
**Depends on:** [CORE-060](../060-D-gateway-openai-api/spec.md), [CORE-180](../180-D-persistent-volume-cache/spec.md), [CORE-220](../220-D-automatic-gpu-start/spec.md), [CORE-230](../230-P-open-webui-chat-front-end/spec.md), [CORE-270](../270-P-google-sign-in/spec.md), [CORE-280](../280-D-dev-environment-auto-deploy/spec.md)

## Problem

In on-demand mode (ADR 0019) the first chat message starts the GPU, so the
user waits the whole cold start after sending. A start at the moment the
user opens the chat site, Conduit or OpenCode overlaps the cold start with
the time spent typing.

The gain is bounded by the typing time, about 15 to 60 s. A cold start is
about 126 s on a CORE-180 cache hit and 2 to 6 min on a miss
([CORE-310](../310-D-cold-start-recording/spec.md) records).

Open WebUI also cannot show whether the GPU runs, and an admin cannot stop
it from the chat; `vk-llm stop` needs a terminal.

## Outcome

- Opening the chat site or a Conduit cold launch starts the production GPU
  in the background. OpenCode does the same through a documented plugin.
- A prewarm start that gets no prompt is destroyed 10 min after Ready.
- The model dropdown shows a green "Loaded" dot while the GPU is Ready.
  Admins get Eject (stop) in the dropdown and Load (start) in
  Admin > Settings > Models > Manage.
- Users see the production model only; the dev model is visible to admins
  and to users an admin grants it to.
- `vk-llm rentals` shows the start origin, so the cost of unused prewarms
  is visible.

## Scope

Includes: the presence header on `/v1/models`, the prewarm demand, the
first idle window, the attempt default, `status.value`, the root model
paths, the in-memory state read, Ingress paths, the Open WebUI connection
config and access-control change, the ORIGIN column, the README (OpenCode
plugin, model rename step), and the dev-then-prod rollout.

Excludes: a metric for prewarm, a debounce setting, model download or
delete, live updates over `/models/sse`, per-start model choice
(CORE-200), shipping the OpenCode plugin as files, and Conduit resume
(Conduit does not fetch models on resume).

## What exists today (verified on main a77c243, 2026-11-30)

### Gateway and controller

- `GET /v1/models` answers from config only (`internal/gateway/models.go:20-34`),
  as CORE-060 R6 requires. It is not activity (ADR 0011 §2).
- The API mux registers only `/v1/` and `/api/v1/gpu/`
  (`cmd/gpu-on-demand/wire.go:93-94`). The HTTPRoute exposes `/v1` and
  `/api/v1` (`templates/httproute.yaml:19,26`); the optional Ingress
  routes `/` (`templates/ingress.yaml:29`).
- Start origins are `explicit` and `demand` (`internal/controller/demand.go:12-13`),
  stored in `Document.StartOrigin` and `Rental.Origin`
  (`internal/store/document.go:55,92`). An explicit Start upgrades a
  demand origin (`decide.go:19-24`).
- `Demand` returns `ErrBackendUnavailable` outside on-demand mode,
  returns at once in service, and returns `ErrDraining` while draining or
  destroying (`demand.go:33-44`). Only an explicit Start revives a
  draining GPU (T4, `decide.go:80-83`).
- `cancelUnattendedStart` acts only before Ready and only on origin
  `demand` (`demand.go:65-84`).
- The idle deadline is `readyAt + IdleShutdownTimeout` at Ready
  (`decide.go:566-568`) and `max(readyAt, lastInferenceFinishedAt) +
  timeout` after a request (`admission.go:80-82`). The rule never fires
  while a request is in flight (ADR 0011 §1).
- `Controller.Status()` reads the store from the Kubernetes API
  (`status.go:40`); only `status.go:12-15` is an in-memory read.
- `maxProvisionAttemptsPerHour` defaults to 3 (`internal/config/controller.go:163`,
  `values.yaml:48`); gitops does not set it.
- `vk-llm rentals` has no ORIGIN column (`cmd/vk-llm/rentals.go:59`).

### Open WebUI v0.13.4 (chart `chat/`, `open-webui` 18.4.0)

- One page load made Open WebUI call `GET /v1/models` 2 to 3 times within
  25 s, on **both** connections (measured 2026-11-27). `MODELS_CACHE_TTL`
  defaults to 1 s per user.
- `/api/models` needs role `user` or `admin` (`utils/auth.py:570-579`,
  `main.py:882`); a `pending` user causes no upstream call.
- Per-connection custom headers in `OPENAI_API_CONFIGS` are templated;
  `{{USER_ID}}` is empty with no user (`utils/headers.py:141-161,226`).
  With `ENABLE_PERSISTENT_CONFIG=false` the env value is used. A missing
  `enable` key means true (`routers/openai.py:656`).
- `model_ids` and `ENABLE_BASE_MODELS_CACHE=true` both remove the
  per-page-load call. (The DRAFT of this spec said they live only in the
  database; with persistent config off they come from env.)
- `"provider": "llama.cpp"` on a connection: `status.value`
  `loaded`/`sleeping` → green dot, `loading`/`unloaded` → no dot
  (`openai.py:187-214`, `ModelItem.svelte:175`); admins get Eject
  (`POST {root}/models/unload`, body `{"model"}`, 30 s timeout, JSON reply
  required, `main.py:955-1056`) and the Manage modal with Load
  (`POST {root}/models/load`), download (`POST {root}/models`), delete
  (`DELETE {root}/models`) and status chips from `GET {root}/models`.
  `{root}` is the base URL without `/v1`.
- No Filter, Function, event or webhook runs on page load, new chat,
  model selection or typing.
- The vendored chart passes `extraEnvVars` through `tpl`
  (`_helpers.tpl:379,385`). A ConfigMap change does not restart the pod.
- `BYPASS_MODEL_ACCESS_CONTROL=true` (`chat/values.yaml:130-131`), pinned by
  `scripts/gitops-check.sh:149`. With it off, a model with no database row
  is admin-only, admins see every model (`BYPASS_ADMIN_ACCESS_CONTROL`
  default true), and grants to users, groups or anyone are set in
  Admin > Models; the rows survive restarts.
- Conduit loads `/api/models` 200 to 600 ms after a cold start and does not
  fetch models on resume (source, `app_startup_providers.dart:1425-1456`).

### OpenCode v2.3.2

- Launch, TUI open and keystrokes send nothing to the provider. A TUI
  plugin's `setup()` runs about 1 s after each TUI open and can `fetch`
  (plugin directory needs `server.ts` next to `tui.ts`).

## Design and contracts

### Config (chart `gpu-on-demand`)

| Value | Env | Default |
|---|---|---|
| `config.onDemand.prewarm.enabled` | `VKLLM_ONDEMAND_PREWARM_ENABLED` | `false` |
| `config.onDemand.prewarm.firstIdleWindow` | `VKLLM_ONDEMAND_PREWARM_FIRST_IDLE_WINDOW` | `10m` |
| `config.lifecycle.safety.maxProvisionAttemptsPerHour` | unchanged | `10` (was 3) |

`firstIdleWindow` must be positive and not above
`lifecycle.idleShutdown.timeout`. gitops sets `prewarm.enabled: true` per
installation (see Rollout).

### Presence and prewarm (gateway)

1. `GET /v1/models` with a non-empty `X-VKLLM-Prewarm` header, a valid
   inference key, on-demand mode and `prewarm.enabled` calls
   `Demand(keyID, origin prewarm)` in a goroutine and does not wait for
   it. Errors are logged at debug without the header value.
2. Otherwise nothing changes: no header, an empty value, explicit mode or
   `prewarm.enabled: false` → no controller write.
3. There is no cooldown after an explicit stop (operator decision,
   2026-11-30). Open WebUI fetches the list on page load, after Eject and
   on a mouse-over of the model menu (`Selector.svelte:914-916`), so once
   the destroy finishes the next fetch starts the GPU again.

### Controller

1. New origin `prewarm`. A prewarm `Demand` from Idle starts with origin
   `prewarm`. In every other state it changes nothing, as a chat demand.
2. A chat `Demand` never changes the origin of a running start. An
   explicit `Start` upgrades `prewarm` to `explicit`, as it does `demand`.
3. `cancelUnattendedStart` stays limited to origin `demand`, so a prewarm
   start runs to Ready.
4. Idle deadline: if `lastInferenceFinishedAt` is set, ADR 0011 §1
   applies. Otherwise it is `readyAt + firstIdleWindow` for origin
   `prewarm`, and `readyAt + timeout` for the others. The in-flight rule
   is unchanged, so a first request that is still running keeps the GPU.
   The deadline is a pure function of the persisted origin, `readyAt` and
   `lastInferenceFinishedAt`, computed the same way at Ready
   (`decide.go:566-568`), after a request (`admission.go:80-82`) and after
   a restart. An origin upgrade to `explicit` (Load) therefore restores
   `readyAt + timeout`.
5. A new method returns the state from memory under `c.mu`, with no store
   read, for the gateway.

### Model state and controls (gateway)

| Path | Auth | Behavior |
|---|---|---|
| `GET /v1/models` | inference | adds `status` per model |
| `GET /models` | inference | same body as `/v1/models` |
| `POST /models/load` | inference | `Start`; 202 `{"status":"accepted"}` or 200 `{"status":"already_running"}` |
| `POST /models/unload` | inference | `Stop`; 202 `{"status":"accepted"}` or 200 `{"status":"already_stopped"}` |
| `POST /models`, `DELETE /models` | inference | 405 `model_fixed` |
| `GET /models/sse` | inference | 404 JSON error |

- `status` is `{"value": v}`: Idle, Draining, Destroying → `unloaded`;
  Searching, Creating, Booting, Loading → `loading`; Ready, Serving →
  `loaded`.
- A `model` in a load or unload body other than the alias gets 404
  `model_not_found`. A start denial gets 503 with the management API's
  reason. Load and unload work in both provisioning modes.
- The root paths use the same auth, rate limit, body limit and error
  shape as `/v1`; a management token gets 403.
- The Ingress template routes only `/v1` and `/api/v1`, as the HTTPRoute.

### Open WebUI (`chat/values.yaml`)

- `OPENAI_API_CONFIGS` in `extraEnvVars`, escaped for `tpl` so the pod
  gets the literal template and a change rolls the pod:
  `{"0":{"enable":true,"provider":"llama.cpp","headers":{"X-VKLLM-Prewarm":"{{USER_ID}}"}},"1":{"enable":true,"provider":"llama.cpp"}}`
  (final state; Rollout shows the dev-first state).
- `BYPASS_MODEL_ACCESS_CONTROL=false`; `scripts/gitops-check.sh` pins
  `false` in place of `true`, and checks that at most one connection
  carries `X-VKLLM-Prewarm`.

### CLI

`vk-llm rentals` adds an ORIGIN column (`explicit`, `demand`, `prewarm`).

### Docs

- README: prewarm (what starts the GPU, the 10-min window, the cost of an
  unused prewarm), the OpenCode TUI plugin snippet (sends
  `X-VKLLM-Prewarm: 1` with `VK_LLM_INFERENCE_KEY`), Load and Eject, and
  the model rename step (make the new model Public in Admin > Models).
- CORE-270 R10 and the `chat/values.yaml` bypass comment are amended.

## Requirements

- R1. `/v1/models` MUST answer without waiting for the controller or the
  store, in every state. (ADR 0026 §1, §6)
- R2. Only a `/v1/models` call with a non-empty `X-VKLLM-Prewarm`, on-demand
  mode and `prewarm.enabled` MAY start a GPU; the header value MUST NOT be
  logged. (ADR 0026 §1–2, C-16)
- R3. A prewarm MUST pass the same budget, balance, attempt and backoff
  gates as a chat demand and MUST NOT revive a draining or destroying GPU.
  (ADR 0026 §2, C-3)
- R4. A prewarm start that admits no inference MUST be destroyed at
  `readyAt + firstIdleWindow`; the idle rule MUST NOT fire while a request
  is in flight. (ADR 0026 §4, ADR 0011 §1)
- R5. `POST /models/unload` MUST stop the GPU as `vk-llm stop` does, and
  `POST /models/load` MUST start it as `vk-llm start` does; both MUST
  answer JSON within 1 s. (ADR 0026 §7)
- R6. The root `/models` paths MUST NOT be routed by the HTTPRoute or the
  Ingress. (ADR 0026 §7)
- R7. At most one Open WebUI connection MUST carry `X-VKLLM-Prewarm`,
  and after the rollout it MUST be connection `"0"` (production);
  `make gitops-check` MUST fail when two connections carry it.
  (ADR 0026 §1)

## Implementation steps

1. Controller: origin `prewarm`, Demand with an origin, the idle deadline
   rule, the in-memory state read; tests first.
2. Config and chart: `onDemand.prewarm.*`, attempts default 10, schema,
   env mapping, Ingress paths.
3. Gateway: presence on `/v1/models`, `status`, the root paths; update
   the CORE-060 tests that assert no controller call.
4. CLI: ORIGIN column.
5. Chat chart and `gitops-check`: `OPENAI_API_CONFIGS` (dev-first state),
   bypass off.
6. README and the `chat/values.yaml` bypass comment (CORE-270 R10 is
   amended with this spec).
7. Rollout below; then this spec goes to DONE and ADR 0026 to Accepted.

## Tests / acceptance criteria

- AC1. `/v1/models` with the fake controller blocking forever on every
  call except the state read: 200 within 50 ms, `status.value` per state
  as in the table.
- AC2. Presence: with the header, on-demand and enabled → one `Demand`
  with origin `prewarm`; without the header, with an empty value, in
  explicit mode or with `enabled: false` → zero calls.
- AC3. Controller: a prewarm from Idle records origin `prewarm`; a prewarm
  while Draining returns `ErrDraining` and changes nothing; a chat demand
  during a prewarm start keeps origin `prewarm`; an explicit Start
  upgrades it to `explicit`.
- AC4. Idle: a prewarm start with no request is destroyed at Ready + 10 min
  (fake clock); one with a request in flight at Ready + 10 min is not; after
  that request ends the deadline is end + 30 min. An explicit start keeps
  Ready + 30 min. A prewarm GPU that gets Load after Ready moves to
  Ready + 30 min, also after a controller restart.
- AC5. Root paths: load → `Start` once, unload → `Stop` once, JSON bodies
  as in the table; wrong model → 404; management token → 403;
  `POST /models` → 405 `model_fixed`; `helm template` with Ingress on
  shows no `/` path.
- AC6. `helm template chat/` renders `OPENAI_API_CONFIGS` with the literal
  `{{USER_ID}}` and valid JSON; `make gitops-check` passes, and fails when
  both connections carry the header or the bypass is `true`.
- AC7. Dev (live): with the header on connection `"1"`, a browser page
  open as admin and a Conduit cold launch each start the dev GPU; the dot
  appears at Ready; Eject stops it; Load starts it; an unused prewarm is
  destroyed 10 min after Ready; a `pending` user's page load starts
  nothing; `vk-llm rentals` shows ORIGIN `prewarm`.
- AC8. Prod (live): the same as AC7 on production after the header moves
  to connection `"0"`; a regular user sees the production model and not
  the dev model.

## Rollout

1. Before the bypass change ships: an admin creates the production model's
   row as Public and grants the dev model to the operator's account, in
   Admin > Models, while the bypass is still on.
2. Release with `prewarm.enabled: true` on dev and `false` on production;
   chat config: header and `provider` on connection `"1"` only, bypass
   off. Run AC7.
3. Move the header to connection `"0"`, add `provider` to `"0"`, set
   `prewarm.enabled: true` on production and `false` on dev. Run AC8.

## Definition of done

- `make specs-check go-build go-test go-lint helm-lint helm-template gitops-check` pass.
- AC7 and AC8 evidence recorded below.
- ADR 0026 Accepted; this spec DONE.

## Open questions

None.

## Evidence

- 2026-11-30: rollout step 2 shipped to `llm-dev` with #104 (header on
  connection `"1"`). Rollout step 3 ships with the v0.6.1 promotion: the
  header and `provider` move to connection `"0"`, `prewarm.enabled` is
  `true` on production and `false` on dev.
- AC7 and AC8 (live checks) are waived by the operator, who set this spec
  to DONE on 2026-11-30 with the code going to production.
