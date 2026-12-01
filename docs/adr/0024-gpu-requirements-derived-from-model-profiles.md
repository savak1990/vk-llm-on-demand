# ADR 0024: GPU requirements are derived from the model and a list of runtime profiles

## Status

Accepted (2026-11-29). Proposed 2026-11-28. Implemented by [CORE-350](../../specs/core/350-D-model-derived-gpu-selection/spec.md).
Supersedes the ranking order of ADR 0018 §1 (profile order now comes
before session cost; session cost still ranks the offers inside one
profile) and the CORE-300 exclusion of an automatic VRAM fit check.
Changes the default `maxHourlyPriceUSD` from $0.80 to $0.70.
Amends ADR 0003 §5 (backoff after a machine deny, decision 11); the
backoff part of decision 11 is superseded by ADR 0023 decision 7. The
denylist and host-block durations of decisions 10 and 11 are superseded by
[ADR 0028](0028-month-long-machine-denylist.md): 30 days per machine, 90 days per host. ADR 0014 (the
cache preference), ADR 0022 (the model) and ADR 0023 (bid prices) stay.
[ADR 0027](0027-slow-host-replacement.md) adds a slow-host counter next to
the host faults, with its own reset rule and the same 3-fault, 30-day block.

## Context

The operator names one GPU (`gpu: RTX 6000Ada`) and one runtime profile
(`contextSize`, `parallel`, KV cache types). The search sends
`gpu_name eq` that one name, so a card with more VRAM at a lower price is
never seen.

A read-only search on 2026-11-27 with the lab's filters and
`gpu_ram ≥ 44 GB` in place of the name found an RTX PRO 5000 72 GB at
$0.56/h, below the RTX 6000 Ada at $0.64/h, and an A100 PCIE 80 GB at
$0.82/h. It also found cards a VRAM floor alone must not admit: a
"CMP 170HX 64 GB" mining card at $0.41/h, modded 48 GB RTX 4090s and,
above 70 GB, 64 GB10 offers (unified memory, slow). A second probe on
2026-11-28 showed that `/bundles` returns at most 64 offers whatever
`limit` says, and that without `order` the list is not sorted by price.

llama-server needs the model file, the KV cache for every slot and fixed
buffers in VRAM. The KV size depends on the model's attention layout;
Inkling 2 Mini mixes global and sliding-window layers, so a generic
formula from the GGUF header is wrong for it.

## Decision

1. **The operator states intent, the controller derives the GPU.** The
   config names the model file (URL with a pinned commit, sha256), the
   model's VRAM constants (`kvBytesPerTokenF16`, `perSlotMiB`,
   `overheadMiB`, measured once per model), and an ordered list of fixed
   profiles (`slots`, `contextPerSlot`, `kvCacheType`, `cache`). No GPU
   name is configured.
2. **VRAM need, in MiB:** file + `kvBytesPerTokenF16` × type factor ×
   `contextPerSlot` × `slots` + `perSlotMiB` × `slots` + `overheadMiB` +
   `vramMarginMiB`. The type factor is the llama.cpp block size ratio:
   f16 1, q8_0 34/64, q4_0 18/64. It is compared with Vast's `gpu_ram`
   (MiB per GPU).
3. **GPU allow-list.** A configurable list of GPU names, with a default
   in the chart, bounds the search together with the VRAM floor. It
   keeps out cards whose reported VRAM or speed cannot be trusted.
4. **Profile order first.** The first profile in the list that has an
   admitted offer wins. Inside that profile, offers rank by session cost
   (ADR 0018) and the cache preference picks (ADR 0014). A profile's
   `cache` field (`any`, `hit`, `cacheable`) limits it to cached or
   cacheable machines, so the operator orders the trade-off between
   context size and a cached start in the list itself.
5. **Download limit.** An offer is admitted for a profile only when its
   estimated download is at most `maxDownload` (default 10 min); a cache
   hit counts as 0. `maxDownload` + 5 min must fit the startup timeout.
6. **Searches.** One `/bundles` search per distinct VRAM need, with
   `gpu_name in` the allow-list, `gpu_ram gte` the need and
   `order: dph_total asc`. The controller re-checks `gpu_ram` and the
   allow-list on every offer.
7. **Server failures.** The worker keeps llama-server's load log until
   the server listens. When llama-server exits before it is healthy and
   the log shows an out-of-memory error, that profile needs a card with
   more VRAM than the failed one for 24 h, and the next attempt reruns the
   profile list; this does not count toward a stop. Any other load
   failure denies the (profile, GPU name, `gpu_ram`) pair for 24 h, and
   two of them in a row stop the start with `worker_failed`.
8. **Calibration.** Every rental records the derived need next to the
   VRAM that `nvidia-smi` and the llama-server load log report.
9. **Hourly cap $0.70.** The default `maxHourlyPriceUSD` becomes $0.70;
   it bounds every profile.
10. **Host faults.** A host is blocked for 30 days, for rentals and cache
    volumes, after 3 failed starts with no Ready on it (a refused create
    does not count); a container-runtime error before Ready destroys the
    instance at once.
11. **Boot timeout and countries.** An instance whose SSH link is not up
    4 min after creation is destroyed, its machine denied for 24 h and its
    host given a fault; offers in China (`CN`) are excluded by default.
    The create backoff skips cancelled creates and waits only 1 min when
    the latest failure denied its machine (deadline, host error, boot
    timeout), since the retry goes to another machine; other failures keep
    the doubling backoff, and the hourly attempt budget stays the bound.

## Alternatives considered

- **Cheapest GPU first, then the best model that fits.** Rejected: a
  bigger model's download changes the session cost, so GPUs cannot be
  ranked before the model is known.
- **A model ladder (several model files).** Rejected for now: on
  2026-11-27 no single-file GGUF of at most 50 GB was clearly better than
  the current model. A profile can carry a model later.
- **Context and slot ranges (min/max) sized to each card.** Rejected:
  fixed profiles in a list say the same with one rule the operator can
  predict.
- **KV size from the GGUF header.** Rejected: hybrid attention layouts
  break a generic formula.
- **llama-server `--fit` on the worker.** Rejected: the controller must
  rank offers before it rents one.
- **VRAM floor without an allow-list, or a memory-bandwidth floor.**
  Rejected: the CMP 170HX passes both.
- **Rank by cost per performance (`dlperf`, bandwidth).** Rejected for
  now: Vast measures these values on the host and they can be wrong;
  rentals record them so the operator can decide with data.

## Consequences

- `gpu`, `model.contextSize`, `model.parallel`, `model.kCacheType` and
  `model.vCacheType` leave the chart and the gitops values.
- The state document records the chosen profile, the pair denylist and
  the count of server failures in a row.
- A larger card no longer gives anything by itself: the profile list
  decides what extra VRAM buys.
- CORE-330 R1 ("the on-demand search body stays byte-identical") refers
  to the search body that CORE-350 sends.

## Risks

- The VRAM constants are estimates until measured (open question Q41 of
  ADR 0022). Mitigation: the margin, the raised floor after an
  out-of-memory load, and the recorded real VRAM.
- Vast GPU names change. Mitigation: the allow-list is a chart value, and
  a name that matches no offer only shrinks the search.
