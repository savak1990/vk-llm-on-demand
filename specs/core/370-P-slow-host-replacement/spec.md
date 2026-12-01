---
id: "CORE-370"
status: "READY"
updated: "2026-11-30"
depends_on: ["CORE-050", "CORE-220", "CORE-310", "CORE-330", "CORE-340", "CORE-350"]
adrs: ["0027", "0003", "0024", "0026"]
---

# 370 — Denylist and replace a slow host

**Status note:** READY, agreed with the operator in a design session on
2026-11-30 (questions Q1–Q6 and five design sections). Decisions are in
[ADR 0027](../../../docs/adr/0027-slow-host-replacement.md) (Proposed).

**Complexity:** M
**Risk:** medium — a wrong verdict replaces a healthy GPU; a missed one keeps a slow GPU
**Estimated effort:** 1.5 days
**Recommended model:** standard
**Depends on:** [CORE-050](../050-D-gpu-lifecycle-controller/spec.md), [CORE-220](../220-D-automatic-gpu-start/spec.md), [CORE-310](../310-D-cold-start-recording/spec.md), [CORE-330](../330-P-interruptible-bid-rentals/spec.md), [CORE-340](../340-D-prewarm-on-client-open/spec.md), [CORE-350](../350-D-model-derived-gpu-selection/spec.md)

## Problem

Some Vast machines with normal benchmarks decode far slower than others of the
same GPU model: machine 24739 at 3.4 tok/s (2026-11-28) and machine 157018 at
8.0 tok/s (2026-11-30), against 33.7 to 83.4 tok/s on healthy rentals of
Inkling 2 Mini, including 83.4 tok/s on an RTX 6000 Ada with the same profile
the same day. Nothing acts on the measured speed, and the cheapest-offer rule
rents the same slow machine again (gen 10 on dev, 2026-11-30).

## Outcome

- After 500 decoded tokens below the model's floor, the machine is denylisted
  for 30 days and the GPU is replaced as soon as nothing is in flight.
- Three slow machines in a row on one host block the host for 90 days (ADR 0028).
- The user sees why a replacement happens: in the held chat, in
  `vk-llm status`, in `vk-llm rentals`.

## Scope

Includes: the verdict, the machine denylist entry, the host slow counter, the
replacement transition, the per-model floor setting, model identity on
rentals, the progress line, the status suffix, the rental outcome, the WARN
log, the gitops value, and docs.

Excludes: a learned per-(model, GPU) floor, a new metric, early release of
the slow machine's cache volume (the 72 h retention handles it), a CLI or API
to edit the denylist, and changing the 500-token minimum or the 30-day TTL
through config.

## What exists today (origin/main b9d24e1)

- The controller scrapes the worker every 15 s while in service
  (`metricsPullInterval`, `internal/controller/loop.go:17`; `dispatchScrape`,
  `loop.go:668-694`) and keeps `c.throughput` for the generation.
  `Throughput{GeneratedTokensPerSecond, PromptTokensPerSecond}`
  (`internal/controller/worker.go:33-37`) is the lifetime average
  `tokens_predicted_total / tokens_predicted_seconds_total`
  (`cmd/gpu-on-demand/worker_adapter.go:72-87`, `internal/worker/metrics.go:28-37`).
  `worker.Snapshot.GeneratedTokensTotal` exists but is dropped before the
  controller.
- `tokensPerSecond` is written into the rental at its end only
  (`internal/controller/rentals.go:150-152`).
- `machineDenylist` holds `DenyEntry{MachineID, Until}`
  (`internal/store/document.go:183-186`), fed by refusals, host errors,
  outbids and deadlines (1 h) and boot timeouts (24 h), pruned at expiry
  (`reconcile.go:58`) and applied in `searchFilter` (`decide.go:691-718`).
- `HostFault{HostID, Faults, Ready, BlockedUntil}` (`document.go:64-69`):
  outcomes `failed_status, deadline, server_failed, host_error, boot_timeout`
  add a fault; 3 faults block the host for 30 days (`hostBlockTTL`) and release
  its cache volumes; a Ready resets the count (`hostfault.go`).
- After Ready every loss sets desired STOPPED (T14, T20–T24). Before Ready a
  failure keeps desired RUNNING; T29 `EvGone` → Idle → Tick → T1 searches
  again; `nextCreateAllowedAt` (`saga.go:327-356`) paces failed creates since
  the last Ready (at once, 1 min, 5 min).
- The idle rule fires only in Ready with `InFlight == 0`
  (`decide.go:427`); `Admit` moves to Serving in memory.
- Rentals record no model alias or sha256 (`document.go:90-121`).
- `vk-llm status` prints `Speed\t%.1f tok/s generation, %.0f tok/s prompt`
  (`cmd/vk-llm/render.go:44-46`).

## Design and contracts

### Config

| Value | Env | Default |
|---|---|---|
| `config.model.minDecodeTokensPerSecond` | `VKLLM_MODEL_MIN_DECODE_TOKENS_PER_SECOND` | `0` (off) |

Must be ≥ 0. `gitops/values.yaml` sets `20` under `model:`. Code constants:
`slowCheckMinTokens = 500`, `machineDenyTTL = 30 days`, host slow limit `3`
(the existing host-fault limit).

### Measurement and verdict

1. `controller.Throughput` gains `GeneratedTokens int64` from
   `worker.Snapshot.GeneratedTokensTotal`.
2. After each scrape for the current generation, the controller posts
   `EvSlowHost{Gen, TokensPerSecond}` when the floor is above 0 and either
   `GeneratedTokens ≥ 500` with `GeneratedTokensPerSecond < floor`, or the
   instance already carries a verdict.
3. `Instance.SlowHost *SlowHostVerdict{TokensPerSecond, At}` stores the
   verdict.
4. First `EvSlowHost` of a rental, in Ready or Serving, with no stored
   verdict: add `DenyEntry{MachineID, now+30d}`, add 1 to the host's
   `SlowInRow`, set `Instance.SlowHost`, log `WARN slow_host` (machine, host,
   tok/s, floor). State unchanged.
5. A scrape with `GeneratedTokens ≥ 500` and a rate at or above the floor
   resets the host's `SlowInRow` to 0 (at most once per rental).

### Replacement

New transition `(Ready, EvSlowHost)` with `InFlight == 0`, a stored verdict
and desired RUNNING → Draining, not straight to Destroying: an `Admit` that
races in between the `InFlight == 0` read and the commit must still see its
stream through, and Draining keeps the conn open until nothing is in flight
(checked at once, since it already is here) or the drain timeout passes,
whichever is first — the same T25/T26 row as every other drain:

- desired stays RUNNING; `StartOrigin` becomes `prewarm`;
- the rental ends with outcome `slow_host` and its tok/s;
- the shutdown-reason metric gets the value `slow_host`.

Then the existing path runs: Draining → Destroying, destroy retried to
confirmation → T29 → Idle → Tick → T1 with the machine excluded. The create
runs at once (the slow rental reached Ready, so the backoff count is 0),
counts toward the hourly attempt cap and the budget; a gate denial stops as
today.

Precedence: a stop (`vk-llm stop`, Eject, management API), the idle deadline
and the maximum-lifetime cap win over a pending verdict — the transition
does not fire once any guard is already due. In Serving the verdict
waits; the first scrape after the last request ends (≤ 15 s) replaces.

### Host slow counter

`HostFault` gains `SlowInRow int`. A Ready does not reset it. At 3 the host is
blocked with the existing `hostBlockTTL` (90 days since ADR 0028) and its cache volumes are
released, as for faults.

### Visibility

- **Snapshot:** `Status()` exposes the slow reason (tok/s, floor) while the
  current start follows a `slow_host` rental and is not yet Ready.
- **Held chat:** the first progress line of a held request during a
  replacement is
  `The last GPU was slow (<x> tok/s, floor <f>); switching to another one…`.
- **`vk-llm status`:** the Speed line ends with
  ` (below floor <f>: replacing when idle)` while a verdict is stored.
- **`vk-llm rentals`:** outcome `slow_host`.
- **Rentals** record `modelAlias` and `modelSHA256`.

## Requirements

- R1. A verdict MUST need a floor above 0 and at least 500 decoded tokens
  below the floor; it MUST fire at most once per rental and survive a
  restart. (ADR 0027 §1)
- R2. A verdict MUST denylist the machine for 30 days at once and MUST NOT cut
  a request in flight. (ADR 0027 §2)
- R3. The replacement MUST happen only in Ready with nothing in flight, keep
  desired RUNNING, set origin `prewarm`, and pass every create gate (budget,
  balance, attempts). (ADR 0027 §4, C-3)
- R4. A stop, the idle deadline, or the maximum lifetime MUST win over a
  pending verdict. (ADR 0027 §5)
- R5. Three slow verdicts in a row on one host MUST block it for 90 days; a
  Ready MUST NOT reset that count; a judged healthy rental MUST. (ADR 0027 §3)
- R6. With the floor at 0 nothing in this spec MAY change behaviour.

## Implementation steps

1. Config: `minDecodeTokensPerSecond`, chart value, schema, env, gitops 20.
2. Worker adapter and `Throughput.GeneratedTokens`.
3. Store: `Instance.SlowHost`, `HostFault.SlowInRow`, rental model identity.
4. Controller: verdict, healthy reset, replacement transition, precedence,
   metrics labels; tests first.
5. Status snapshot reason; gateway progress line; CLI status suffix and
   rentals outcome.
6. README section; ADR index.
7. Live acceptance on dev; then this spec goes DONE on the operator's word.

## Tests / acceptance criteria

- AC1. 499 tokens at 5 tok/s → no verdict; 500 tokens at 5 tok/s (floor 20) →
  verdict stored, one `DenyEntry` until now+30d, host `SlowInRow` 1, state
  unchanged; a second scrape adds nothing.
- AC2. Floor 0 → no verdict at any speed. 500 tokens at 25 tok/s with
  `SlowInRow` 2 → reset to 0, no verdict.
- AC3. Verdict stored, Ready, `InFlight == 0` → Draining, desired RUNNING,
  origin `prewarm`, rental outcome `slow_host`. With `InFlight > 0` → no
  change until the request ends.
- AC4. After the destroy the next search excludes the machine, the create runs
  without backoff, `AttemptsThisHour` rises by 1.
- AC5. A stop while a verdict is pending → normal stop, no replacement. The
  idle deadline first → normal idle stop.
- AC6. A stored verdict survives a controller restart and still replaces.
- AC7. Three verdicts on one host with a Ready between each → host blocked for
  90 days (ADR 0028).
- AC8. Gateway: the progress line appears when the snapshot carries the
  reason. CLI: status suffix and `slow_host` outcome render.
- AC9 (dev, live). Floor temporarily 200: a start, one long prompt → verdict,
  replacement after the answer, progress line on the next prompt, a different
  machine, the old machine in `machineDenylist`. Floor back to 20.
- AC10 (dev, live). Floor 20, one session on a healthy host → no verdict.

## Definition of done

- `make specs-check go-build go-test go-lint helm-lint helm-template gitops-check` pass.
- AC9 and AC10 on dev, or the operator's word.
- ADR 0027 Accepted; this spec DONE.

## Open questions

None.

## Evidence

Design session 2026-11-30; dev rentals gen 9 and 10 (machine 157018,
8.0 tok/s); prod and dev rental history (healthy 33.7–83.4 tok/s).
