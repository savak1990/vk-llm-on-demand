# ADR 0027: A slow host is denylisted and replaced when idle

## Status

Proposed (2026-11-30). Implemented by [CORE-370](../../specs/core/370-P-slow-host-replacement/spec.md).
Adds the first controller-initiated replacement after Ready: until now every
loss after Ready set desired STOPPED (ADR 0003 §5). Adds a slow-host counter
next to the host-fault counter of [ADR 0024](0024-gpu-requirements-derived-from-model-profiles.md)
with its own reset rule; the host block itself (3 faults, 30 days) is unchanged.
The block lasts 90 days since [ADR 0028](0028-month-long-machine-denylist.md).

## Context

Two RTX 6000 Ada machines with normal Vast benchmarks (763 and 762 GB/s)
decoded Inkling 2 Mini at 3.4 tok/s (machine 24739, 2026-11-28) and 8.0 tok/s
(machine 157018, 2026-11-30). Healthy rentals of the same model decoded at
33.7 to 83.4 tok/s, including an RTX 6000 Ada at 83.4 tok/s with the same
profile on the same day. A benchmark before renting does not catch such a
host; only a measurement after Ready does.

The controller already reads llama-server's lifetime counters every 15 s
while in service (decoded tokens ÷ decode seconds) and records the value per
rental. Nothing acts on it, and nothing keeps the same machine from being
rented again: on 2026-11-30 the next start chose machine 157018 again because
it was the cheapest offer.

## Decision

1. **Verdict.** After a scrape, a rental is slow when the model's floor
   (`config.model.minDecodeTokensPerSecond`, 0 = off) is above zero, the
   worker has decoded at least 500 tokens, and the lifetime decode rate is
   below the floor. The verdict is stored in the instance record and fires
   at most once per rental.
2. **Denylist.** The verdict adds the machine to `machineDenylist` for 30
   days at once. The GPU keeps serving; no answer is cut.
3. **Host.** Each verdict adds 1 to the host's slow counter. A Ready does not
   reset it; only a judged healthy rental on that host (at least 500 tokens at
   or above the floor) does. At 3, the host is blocked for 30 days with the
   existing host-block rule.
4. **Replacement.** When a verdict is stored and the GPU is Ready with nothing
   in flight, the controller drains it with desired kept RUNNING and start
   origin `prewarm` — draining, rather than an immediate destroy, keeps the
   connection open for a request that raced in before the swap committed, for
   up to the drain timeout, at once when nothing is in flight. The drain
   destroys the GPU; once the destroy is confirmed the controller is Idle
   with desired still RUNNING, so the existing retry path searches again at
   once with the machine excluded. The create counts toward the hourly
   attempt cap and the budget, and the new GPU follows the prewarm rules of
   ADR 0026 (never cancelled before Ready, 10-min first window).
5. **Precedence.** An explicit stop, Eject, the idle deadline or the maximum
   lifetime wins over a pending verdict: the GPU stops and nothing replaces
   it.
6. **Visibility.** A held chat during the replacement shows why it waits;
   `vk-llm status` marks the speed as below the floor; the rental ends with
   outcome `slow_host`; the controller logs `slow_host` at WARN. Rentals also
   record the model alias and sha256, the data a later learned per-(model,
   GPU) floor needs.

## Alternatives considered

- **Gateway per-request tok/s.** Rejected: it includes queueing, prefill and
  time to first token, so a long prompt looks slow.
- **Prometheus alert plus the gpu-control workflow.** Rejected: no denylist,
  more moving parts, minutes of delay.
- **Replace only after minutes of no requests, or never.** Rejected by the
  operator: at 8 tok/s two or three answers cost more time than a cold start.
- **Count slow verdicts in the existing host-fault counter.** Rejected: a slow
  machine always reaches Ready first, and Ready resets that counter, so a host
  would never reach 3.
- **A learned floor per (model, GPU) now.** Deferred: 0 to 3 samples exist per
  pair today. This ADR records the model identity so the data accumulates.

## Consequences

- A slow host costs at most one rental: about the decode time until 500
  tokens plus the replacement cold start.
- A prompt sent during the replacement waits for the new GPU (on-demand mode)
  or gets the usual 503 (explicit mode).
- The 500-token minimum and the 30-day denylist are code constants.

## Risks

- A healthy host under unusual load (very long contexts, both slots busy)
  could read below the floor. Mitigation: the floor is far below every
  healthy sample, and a false verdict costs one replacement and one 30-day
  machine block, not a host block.
- Repeated slow hosts burn creates. Mitigation: the hourly attempt cap and
  the budget still apply.
