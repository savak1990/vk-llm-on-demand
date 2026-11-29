---
id: "CORE-350"
status: "DONE"
updated: "2026-11-29"
depends_on: ["CORE-020", "CORE-050", "CORE-070", "CORE-100", "CORE-180", "CORE-210", "CORE-300", "CORE-310"]
adrs: ["0024", "0005", "0014", "0018", "0022", "0023"]
---

# 350 — GPU requirements derived from the model and a list of profiles

**Status note:** DRAFT, written 2026-11-28 after a design session with the
operator. All three design sections were agreed in chat. Decisions are in
[ADR 0024](../../../docs/adr/0024-gpu-requirements-derived-from-model-profiles.md)
(Proposed). The operator moved this spec ahead of
[CORE-330](../330-P-interruptible-bid-rentals/spec.md); CORE-330 then
reprices the ranked list that this spec builds. On 2026-11-28 the operator
limited every profile to 2 slots.

**Complexity:** L
**Risk:** medium — a VRAM estimate that is too low fails the load; a filter that is too wide rents a slow or broken card
**Estimated effort:** 2 to 3 days
**Recommended model:** standard
**Depends on:** [CORE-020](../020-D-vastai-provider-client/spec.md), [CORE-050](../050-D-gpu-lifecycle-controller/spec.md), [CORE-070](../070-D-worker-runtime/spec.md), [CORE-100](../100-D-cost-controls/spec.md), [CORE-180](../180-D-persistent-volume-cache/spec.md), [CORE-210](../210-D-offer-cost-model/spec.md), [CORE-300](../300-D-concurrent-sessions-kv-cache/spec.md), [CORE-310](../310-D-cold-start-recording/spec.md)

## Problem

The search asks Vast for one GPU name (`RTX 6000Ada`) and the worker runs
one fixed profile (4 × 131072, q8_0). On 2026-11-27 an RTX PRO 5000 72 GB
cost $0.56/h against $0.64/h for the RTX 6000 Ada, and an A100 80 GB cost
$0.82/h. The controller saw neither. Extra VRAM could also hold a longer
context, but nothing sizes the profile to the card.

## Outcome

The operator configures the model, its VRAM constants and an ordered list
of profiles. Each start derives the VRAM need of every profile, searches
the GPU allow-list for cards with that much VRAM, and rents the cheapest
offer of the first profile that has one, inside the $0.70/h cap. The
worker runs that profile, and the rental record shows the estimated and
the real VRAM.

## Scope

Includes: model and selection config, the VRAM formula, the search body,
the profile loop around the CORE-180 cache pick, the worker profile, the
load log and VRAM markers, the pair denylist, the stop after two server
failures, state and rental fields, status and CLI output, the $0.70
default, and the gitops values.

Excludes: more than one model file (a model ladder), split GGUF files,
multi-GPU offers and CPU expert offload (CORE-290), ranking by
performance (`dlperf`, bandwidth), bid prices (CORE-330), separate K and V
cache types, and a cache of more than one model.

## Design and contracts

### Config

| Chart key | Env | Default | Lab (`gitops/values.yaml`) |
|---|---|---|---|
| `config.model.url` | `VKLLM_MODEL_URL` | required | Inkling 2 Mini Q8_0, `resolve/<commit>/` |
| `config.model.sha256` | `VKLLM_MODEL_SHA256` | required | `d57542f8…f45da` |
| `config.model.maxContext` | `VKLLM_MODEL_MAX_CONTEXT` | required | `1048576` |
| `config.model.vram.kvBytesPerTokenF16` | `VKLLM_MODEL_VRAM_KV_BYTES_PER_TOKEN_F16` | required | `32768` (estimate) |
| `config.model.vram.perSlotMiB` | `VKLLM_MODEL_VRAM_PER_SLOT_MIB` | `0` | `160` (estimate) |
| `config.model.vram.overheadMiB` | `VKLLM_MODEL_VRAM_OVERHEAD_MIB` | `1536` | `3072` (measured 2026-11-29) |
| `config.model.profiles` | `VKLLM_MODEL_PROFILES` (JSON) | one profile `{2, 131072, q8_0, any}` | see below |
| `config.selection.gpuAllowList` | `VKLLM_SELECTION_GPU_ALLOW_LIST` (comma list) | see below | default |
| `config.selection.vramMarginMiB` | `VKLLM_SELECTION_VRAM_MARGIN_MIB` | `2048` | default |
| `config.selection.maxDownload` | `VKLLM_SELECTION_MAX_DOWNLOAD` | `10m` | default |
| `config.lifecycle.safety.maxHourlyPriceUSD` | unchanged | `0.70` (was `0.80`) | default |

A profile is `{slots, contextPerSlot, kvCacheType, cache}`:
`slots` 1 to 2, `contextPerSlot` 1 to `maxContext`, `kvCacheType` in
{`f16`, `q8_0`, `q4_0`} for both K and V, `cache` in {`any`, `hit`,
`cacheable`} (default `any`). The list holds 1 to 4 profiles.

Lab profiles:

```yaml
profiles:
  - { slots: 2, contextPerSlot: 262144, kvCacheType: q8_0 }
  - { slots: 2, contextPerSlot: 131072, kvCacheType: q8_0 }
```

Default allow-list: `A100 PCIE`, `A100 SXM4`, `H100 PCIE`, `H100 SXM`,
`H100 NVL`, `L40S`, `L40`, `RTX 6000Ada`, `RTX PRO 5000`,
`RTX PRO 6000 WS`, `RTX PRO 6000 S`, `RTX PRO 6000 Max-Q`. Implementation
step 1 checks each name against a live search. Left out on purpose:
`GB10`, `CMP 170HX`, `RTX 4090`, `RTX A6000`, `A40`.

Removed: `config.provider.filter.gpuName`, `config.model.contextSize`,
`config.model.parallel`, `config.model.kCacheType`,
`config.model.vCacheType`, and `gpu` in the gitops chart.

Boot checks (the pod fails to start):

1. Every profile is inside the bounds above.
2. `maxDownload` + 5 min ≤ `startupTimeout`.
3. The allow-list is not empty.

### VRAM need

```
needMiB = ceil(fileBytes / 2^20)
        + ceil(kvBytesPerTokenF16 × factor(kvCacheType) × contextPerSlot × slots / 2^20)
        + perSlotMiB × slots + overheadMiB + vramMarginMiB
factor: f16 = 1, q8_0 = 34/64, q4_0 = 18/64
```

`fileBytes` comes from the existing HEAD request
(`internal/modelsize`). The formula is a pure function in
`internal/offercost`.

Lab values with `overheadMiB` 3072 (calibrated on 2026-11-29; Vast reports
`gpu_ram` 40960 MiB for A100 40 GB, 49140 for RTX 6000 Ada, 48935 for RTX PRO
5000 48 GB, 73415 for RTX PRO 5000 72 GB, 81920 for A100 80 GB):

| Profile | needMiB | Cards that fit |
|---|---|---|
| 2 × 262144 q8_0 | 40676 | all of the above |
| 2 × 131072 q8_0 | 36324 | all of the above |

### Search (`dispatchSearch`)

1. Compute `needMiB` for each profile.
2. For each distinct `needMiB`, one `POST /api/v0/bundles/` with the
   existing filters plus `gpu_name: {in: allowList}`,
   `gpu_ram: {gte: needMiB}` and `order: [["dph_total", "asc"]]`.
   `gpu_name eq` is no longer sent.
3. Merge the results by offer ID. `provider.Offer` gains `GPURAMMiB`,
   `GPUMemBwGBps` and `DLPerf`, decoded from `gpu_ram`, `gpu_mem_bw` and
   `dlperf`. `Admit` also rejects an offer whose GPU name is not on the
   allow-list.
4. `offercost.Rank` once over the merged list (unchanged).
5. Split `cacheChoice` into *gather* (the hit map, the seedable map and
   the one volume search over every ranked machine) and *pick* (the
   CORE-180 rules, unchanged).

### Profile loop

For each profile in list order:

1. Candidates: ranked offers with `GPURAMMiB` ≥ the larger of `needMiB`
   and the profile's live entry in `VramFloors`, whose (profile key, GPU
   name, `GPURAMMiB`) pair is not denied. The profile key is
   `<slots>x<contextPerSlot>-<kvCacheType>`.
2. `cache: hit` keeps cached machines only; `cacheable` keeps cached and
   seedable machines; `any` keeps all.
3. Drop a candidate whose estimated download time is above
   `maxDownload`, unless its machine is a cache hit.
4. If candidates remain, the CORE-180 pick returns (offer, cache plan)
   and the loop returns it with the profile. Otherwise try the next
   profile.

No profile with a candidate gives `EvNoOffer{no_offer}`, with today's
cooldown. The chosen offer then passes today's gates (`AssertPrice`,
budget, attempts) unchanged. A refused create (#79) denylists the machine
and searches again, so the loop runs again without that machine.

### Worker

- `BuildCreate` takes the profile from `Instance.Profile`:
  `CTX = contextPerSlot × slots`, `PARALLEL = slots`,
  `K_CACHE_TYPE = V_CACHE_TYPE = kvCacheType`.
- llama-server output goes to `/var/log/vkllm-load.log` until the line
  that says the server is listening; nothing after that line is kept, so
  no request text reaches the file.
- At `server_healthy` the worker writes stage markers with the
  `nvidia-smi` used and total MiB of GPU 0, and the model, KV and compute
  buffer sizes from the load log.
- On `fail_server` the worker writes the last 20 lines of the load log as
  a stage marker, waits 60 s, then exits, so the next progress read sees
  the failure.

### State (`internal/store/document.go`, additive)

- `Instance.Profile`: `slots`, `contextPerSlot`, `kvCacheType`, `cache`,
  `needMiB`, `gpuRamMiB`. Written in the T5 CAS; recovery reads it.
- `Rental`: the same profile fields, `vramUsedMiB`, `vramTotalMiB`,
  `modelBufMiB`, `kvBufMiB`, `computeBufMiB`, `gpuMemBwGBps`, `dlperf`,
  and `tokensPerSecond` (the scrape's average generated tokens per second
  since llama-server started (lifetime counters), for this generation,
  rounded to 0.1; the running rental shows the live value), and `hostId`.
- `Instance.Offer` and `CacheVolume`: `hostId` (Vast `host_id`).
- `HostFaults`: `{hostId, faults, ready, blockedUntil}`, one per host.
- `PairDenylist`: `{profileKey, gpuName, gpuRamMiB, until}`.
- `VramFloors`: `{profileKey, minGpuRamMiB, until}`; a later entry for the
  same profile replaces an earlier one only when its floor is higher.
- `ServerFailedInRow`: reset on Ready and on an explicit start
  (`vk-llm start`, `gpu-control`), not on an on-demand start. While it is
  2, an on-demand start is refused with `worker_failed`, so chat requests
  cannot buy more failed starts.

### Server failure

When a progress read in Loading shows `fail_server`, the controller
destroys the instance at once; a create that becomes terminal before
Ready after `server_spawn` without `server_healthy` counts the same. Either
case closes its op with `server_failed`. The load log lines then decide:

| Load log lines | Result |
|---|---|
| A line matches `out of memory` or `failed to allocate` | Op outcome `server_oom`. `VramFloors` gets `{profileKey, gpuRamMiB + 1}` for 24 h, so that profile needs a bigger card. `ServerFailedInRow` does not change. |
| Anything else, or no lines | Op outcome `server_failed`. The pair goes to `PairDenylist` for 24 h and `ServerFailedInRow` goes up by 1. At 2 the controller writes desired `STOPPED` with reason `worker_failed`, and `lastError` carries the load log lines. |

Both cases search again after the normal backoff, and every create still
counts toward the hourly attempt budget, which bounds a run of
out-of-memory failures. `fail_download` and `fail_checksum` keep their
behavior.

### Host faults and fast failure

On 2026-11-29 prod rented two machines of one host whose NVIDIA CDI setup
was broken; neither container started, and the controller only noticed at
the 15-minute startup deadline. The same day a host in China spent 11
minutes pulling the worker image; past rentals booted in 25 to 135 s.

- A host fault is a create op that ends before Ready with `failed_status`,
  `deadline`, `server_failed`, `host_error` or `boot_timeout`. `cancelled`, `refused`
  (usually another renter took the offer), `server_oom` and anything
  after Ready are not faults.
- On a fault, a host that has been Ready once is left alone. Otherwise
  `faults` goes up by 1; at 3 the host is blocked for 30 days. `faults`
  resets only on Ready, so after a block expires one more fault blocks
  it again. A Ready on the host sets `ready`, clears `faults` and the block.
- The search sends `host_id: {notin: [...]}` with every live block, and
  `Admit` rejects an offer whose `HostID` is blocked. The list comes from
  the document `dispatchSearch` loads, so a block written by the
  transition that queued the search already applies.
- Fail-fast: in Creating or Booting, a provider observation whose
  `status_msg` contains `OCI runtime create failed` or `failed to create
  task for container` (a container-runtime failure on the host) destroys
  the instance at once, closes the op with `host_error` (also the
  `vkllm_provision_attempts_total` outcome), denylists the machine for
  1 h and counts a host fault. Desired stays `RUNNING`; the backoff and
  the hourly attempt budget govern the retry. Any other `Error response
  from daemon` (such as an image pull error) waits for the deadline, and
  after Ready the message changes nothing.
- Boot timeout: `config.lifecycle.bootTimeout` (default `4m`, at least
  `1m` and below `startupTimeout`) runs from `Instance.CreatedAt` until
  the SSH link is up (Booting to Loading). On expiry while Creating or
  Booting the controller destroys at once, closes the op with
  `boot_timeout` (also the provision outcome), denylists the machine for
  24 h and counts a host fault; desired stays `RUNNING`. An instance whose
  host key is already pinned (a restart during Loading resumes at
  Booting) is past boot, so the timer is not armed and the expiry changes
  nothing. With desired `STOPPED` the expiry only destroys and closes the
  op `cancelled`. After a restart, a deadline that already passed waits
  two polls, so a worker that booted during the outage is seen first.
- Countries: `config.selection.excludeCountries` (default `[CN]`) sends
  `geolocation: {notin: [...]}` next to the optional `geolocation in`, and
  `Admit` rejects an offer whose `geolocation` is the code or ends with
  `, <code>`.
- Backoff: `cancelled` creates do not count; when the latest failed create
  ended `deadline`, `host_error` or `boot_timeout`, which denylisted its
  machine, the wait is 1 min, otherwise it keeps doubling to 30 min.
- Storage: a cache volume on a blocked host is never a hit and is never
  seeded (the volume search asks only for machines of admitted offers).
  When a host becomes blocked, every volume of ours with that `hostId`
  goes to `deleting` with reason `host_blocked`, so the sweep deletes it
  without waiting for the retention.
- Logs: a WARN `controller: host blocked` (host id, faults, until), a WARN
  for each fail-fast or boot-timeout destroy, and `host_id` in the `offer_choice` chosen
  group and in each top-offer entry.

### Status, CLI, logs, metrics

- Management status `model` shows the alias and, when an instance
  exists, its profile and `gpuRamMiB`; with no instance it lists the
  configured profiles.
- `vk-llm status`: `profile 2 × 262144 q8_0 on RTX PRO 5000 (72 GB)`.
- `vk-llm rentals`: profile, `needMiB` and `vramUsedMiB` per rental.
- `offer_choice` log: the chosen profile, and for every profile tried
  either its candidate count or the reason it had none (`vram`, `cache`,
  `download`, `denied`).
- Metric `vkllm_vram_estimate_error_mib` (gauge, last rental):
  `vramUsedMiB − (needMiB − vramMarginMiB)`.

## Requirements

- R1. The search MUST NOT send a GPU name filter other than
  `gpu_name in` the allow-list, and MUST send `order` by `dph_total`
  ascending (ADR 0024 §3, §6).
- R2. An offer MUST NOT be chosen for a profile when its `gpu_ram` is
  below the profile's `needMiB` (ADR 0024 §2).
- R3. The first profile in list order with a candidate MUST win; inside
  it, the CORE-180 pick MUST decide (ADR 0024 §4, ADR 0014).
- R4. An offer whose estimated download is above `maxDownload` MUST NOT
  be chosen unless its machine is a cache hit (ADR 0024 §5).
- R5. `maxHourlyPriceUSD`, the budget, the attempt budget and the startup
  deadline MUST apply unchanged to every profile (CLAUDE.md cost safety).
- R6. An on-demand start MUST NOT reset `ServerFailedInRow`.
  After an out-of-memory load, the profile MUST NOT be chosen on a
  card with that much VRAM or less for 24 h. Two other server failures in
  a row MUST stop the start; a denied pair MUST NOT be chosen for 24 h
  (ADR 0024 §7).
- R7. The worker MUST NOT keep llama-server output after it is listening
  (CLAUDE.md: prompts and completions are never logged).
- R8. The model stays pinned by URL and sha256 (ADR 0005, ADR 0022).
- R9. A host with 3 faults and no Ready MUST NOT be rented, and none of
  its cache volumes used or kept, for 30 days; a container-runtime error
  before Ready MUST destroy the instance at once (ADR 0024 §10, CLAUDE.md cost safety).

- R10. An instance whose SSH link is not up within `bootTimeout` of its
  creation MUST be destroyed at once, and an offer in an excluded country
  MUST NOT be rented (CLAUDE.md cost safety).

## Implementation steps

1. Check the allow-list names against a live search; record the result
   under Evidence.
2. Config: profiles JSON, selection keys, boot checks, chart schema, the
   $0.70 default, CLAUDE.md default line.
3. `offercost.NeedMiB`, with table tests from the lab values above.
4. Provider: decode `gpu_ram`, `gpu_mem_bw`, `dlperf`; the new search body
   (golden file); `Admit` allow-list check.
5. Controller: one search per need, merge, split `cacheChoice`, the
   profile loop, `offer_choice` fields.
6. State: `Instance.Profile`, rental fields, `PairDenylist`,
   `VramFloors`, `ServerFailedInRow`; the server-failure rules in
   `decide.go`.
7. Worker: profile from the instance, load log, VRAM markers, the 60 s
   wait (golden script test).
8. Status, CLI, metric. The worker adapter scrapes `/metrics` with the
   worker key (main shipped this in v0.4.6), so the rental's
   `tokensPerSecond` takes the scrape's generated-tokens average.
9. Gitops: profiles, the model URL pinned to a commit, remove `gpu` and
   the old model keys, update `gitops-check.sh`.
10. One prod start (AC8) and Evidence; update the lab VRAM constants.

## Tests / acceptance criteria

- AC1. `NeedMiB` returns 48164, 39140 and 39460 for three test
  profiles with the 27,820,099,264-byte file.
- AC2. The search body golden file has `gpu_name in` the allow-list,
  `gpu_ram gte` the need, `order` by `dph_total` asc, and no
  `gpu_name eq`. Two distinct needs send two searches.
- AC3. Fake offers RTX 6000Ada 49140 MiB at $0.64, RTX PRO 5000
  73415 MiB at $0.56 and A100 81920 MiB at $0.82 (cap $0.70): profile 1
  wins on the RTX PRO 5000. With only a 40000 MiB card at $0.40, profile
  2 wins on it.
- AC4. With profile 1 `cache: hit` and no cached machine, profile 2
  (`any`) wins; with a cached RTX 6000Ada, profile 1 wins on it.
- AC5. An offer with an estimated download of 11 min is not chosen with
  `maxDownload: 10m`; the same machine as a cache hit is chosen.
- AC6. Offers RTX 6000Ada 49140 MiB at $0.64 and RTX PRO 5000 48935 MiB
  at $0.62, no larger card. Profile 1 fails on the RTX PRO 5000 with
  `cudaMalloc failed: out of memory` in the load log: the floor for
  profile 1 becomes 48936, the next choice is profile 1 on the RTX 6000Ada,
  and `ServerFailedInRow` stays 0. A second out-of-memory failure there
  raises the floor to 49141 and the next choice is profile 2 on the
  RTX PRO 5000. Two failures without an out-of-memory line in a row write
  `STOPPED` with `worker_failed`.
- AC7. The worker golden test: `CTX` and `PARALLEL` follow the profile;
  the load log stops at the listening line; `fail_server` waits 60 s.
- AC8. On prod (operator go-ahead, about $0.40): one start records the
  profile, `needMiB`, `vramUsedMiB` and the three buffer sizes in the
  rental, and `vk-llm status` shows the profile.
- AC9. A container-runtime error status in Booting gives Destroying, op
  `host_error`, the machine denylisted for 1 h and one host fault; a
  repeated observation of the same generation does not count again; an
  image pull error, or the same message after Ready, changes nothing. Three faults on
  one host in different generations block it for 30 days and mark its
  volumes `deleting` with `host_blocked`; a ready volume on a blocked host
  is not a hit; a Ready on the host clears the block; `cancelled`,
  `refused` and `server_oom` add nothing; after an expired block one
  fault blocks again. The search body golden file has `host_id notin`,
  and `Admit` and the fake provider reject an offer on a blocked host.
- AC10. A boot timeout in Creating or Booting gives Destroying, op
  `boot_timeout`, the machine denylisted for 24 h and one host fault; a
  repeat for the same generation counts once; it changes nothing from
  Loading on, or for a Booting instance whose host key is pinned. The
  config defaults are `4m` and `[CN]`; `bootTimeout` below `1m` or not
  below `startupTimeout`, and a country code that is not two uppercase
  letters, are refused. The search body golden file has `geolocation
  notin`; `Admit` rejects `China, CN` and keeps `Japan, JP`. Three
  `cancelled` and one `deadline` wait 1 min; a `failed_status` after a
  `deadline` waits 2 min; `cancelled` alone waits nothing.

## Definition of done

- [x] AC1 to AC7, AC9 and AC10 pass in CI.
- [x] AC8 recorded under Evidence; the measured VRAM moved `overheadMiB` to 3072 in `gitops/values.yaml`.
- [x] The buffer-size part of AC8 waived by the operator (see Evidence); v0.5.2 records it on every rental.
- [x] `make specs-check go-build go-test go-lint helm-lint helm-template` pass.
- [x] ADR 0024 Accepted; status DONE and folder renamed to `350-D-`.

## Open questions

- Q1. Are the Inkling 2 Mini constants (`32768`, `160`, `1536`) right?
  Answered by AC8 (ADR 0022 Q41).
- Q2. Does a cap of 64 offers per search hide offers when the allow-list
  grows? Answered by the `offer_choice` log after two weeks; a second page
  by `dph_total` is the fix if it does.
- Q3. Does Vast's `dlperf` or bandwidth predict the real tokens/s?
  Answered by the rental records; the operator decides on ranking by
  performance from them.

## Evidence

**2026-11-28, implementation step 1, live Vast search.** `POST
/api/v0/bundles/` with `verified: true`, `rentable: true`, `type:
ondemand`, `num_gpus: 1`, `gpu_ram: {gte: 40000}`, ordered by `dph_total`
ascending, no auth key. All 12 default allow-list names matched an offer:
`A100 PCIE`, `A100 SXM4`, `H100 PCIE`, `H100 SXM`, `H100 NVL`, `L40S`,
`L40`, `RTX 6000Ada`, `RTX PRO 5000`, `RTX PRO 6000 WS`, `RTX PRO 6000 S`,
`RTX PRO 6000 Max-Q` — none missing, none misspelled, so `config/model.go`
and the chart default are unchanged. Names seen but left out on purpose,
as the spec already said: `GB10`, `CMP 170HX`, `RTX 4090`, `RTX A6000`,
`A40`. Other names seen that were never on the list, also left out on
purpose: `B200`, `B300`, `GB200`, `GB300`, `H200`, `H200 NVL`, `Q RTX
8000`, `RTX 5880Ada`, `RTX 6000D`.

**2026-11-29, AC8, prod (v0.5.0).** The first starts rented host 388199
(machines 146261 and 157380, New York, A100 SXM4 40 GB); the container never
started (`failed to inject CDI devices: unresolvable CDI devices`), and a
China host (machine 157742) needed 14.5 min to pull the worker image and
hit the startup deadline. Both cases led to the host blacklist, fail-fast,
the 4-minute boot timeout and the China exclusion (#93, v0.5.1). Generation
31 then reached Ready on an A100 PCIE 40 GB (machine 150913, California,
$0.611/h) with profile `2 × 262144 q8_0`: boot 60 s, download 74 s at
502 MB/s, load 73 s, total 3 min 22 s; 37.5 tokens/s; $0.42 for the rental.
`nvidia-smi` reported 38483 MiB used of 40960 against an estimate of 37092
MiB (needMiB 39140): the estimate was 1391 MiB low, inside the 2048 MiB
margin, so `overheadMiB` moves from 1536 to 3072 in `gitops/values.yaml`
(estimate 38628 MiB). The buffer sizes were not recorded: the worker wrote
`server_healthy` before the VRAM and buffer lines and the controller stops
reading at `server_healthy`; the worker now writes those lines first.

**2026-11-29, close.** The operator confirmed the feature done. v0.5.0 to
v0.5.2 run in prod (#91, #93, #97). The model, KV and compute buffer sizes
were not recorded by the AC8 rental because of the stage-log ordering fixed
in v0.5.2; that part of AC8 is waived by the operator, and every rental from
v0.5.2 on records it (`vk-llm rentals`).
