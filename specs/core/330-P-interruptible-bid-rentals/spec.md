---
id: "CORE-330"
status: "READY"
updated: "2026-11-30"
depends_on: ["CORE-020", "CORE-050", "CORE-100", "CORE-180", "CORE-210", "CORE-220", "CORE-310", "CORE-350"]
adrs: ["0023", "0003", "0011", "0014", "0018", "0019", "0024"]
---

# 330 — Interruptible (bid) rentals

**Status note:** READY, reviewed by the operator 2026-11-30 after a second
design session on 2026-11-29. It replaces the 2026-11-27 draft (on-demand
fallback, `gpu_interrupted`, new metrics). Decisions are in
[ADR 0023](../../../docs/adr/0023-interruptible-bid-rentals.md) (Proposed).
[CORE-350](../350-D-model-derived-gpu-selection/spec.md) is merged; "today"
in this spec means the CORE-350 search, ranking and profile loop.

**Complexity:** M
**Risk:** medium — a wrong price field over-bids; a missed outbid leaves a stopped instance that bills storage and can resume by itself
**Estimated effort:** 2 days
**Recommended model:** standard
**Depends on:** [CORE-020](../020-D-vastai-provider-client/spec.md), [CORE-050](../050-D-gpu-lifecycle-controller/spec.md), [CORE-100](../100-D-cost-controls/spec.md), [CORE-180](../180-D-persistent-volume-cache/spec.md), [CORE-210](../210-D-offer-cost-model/spec.md), [CORE-220](../220-D-automatic-gpu-start/spec.md), [CORE-310](../310-D-cold-start-recording/spec.md), [CORE-350](../350-D-model-derived-gpu-selection/spec.md)

## Problem

On-demand rentals are the most expensive way to rent the same machines.
A live search on 2026-11-29 (public offers endpoint, one GPU, verified)
found these prices:

| GPU | Cheapest on-demand | Cheapest `min_bid` | `min_bid` / GPU price, same offer |
|---|---|---|---|
| RTX 6000Ada | $0.64/h | $0.27/h | 0.69 |
| RTX PRO 6000 (WS, S, Max-Q) | $1.19 to $1.50/h | $0.41 to $0.50/h | 0.66 to 0.76 |
| L40S | $0.44/h | $0.40/h | 0.94 |

At a 10 % margin, an RTX 6000 Ada costs about $0.49/h in place of $0.64/h
(23 % less). RTX PRO 6000 (96 GB) also fits under the $0.70 cap as a bid.

An outbid stops the container without notice. The answer in flight fails,
and the next start is a new cold start, usually on another host, so the
model downloads again. The operator accepts this. A long-running agent
(OpenCode) must survive it: it gets an error, waits for the new GPU, and
continues.

## Outcome

With `config.provider.rental.type: interruptible`, every search asks Vast
for bid offers and every create places a bid of `min_bid` plus a margin.
An outbid before Ready tries the next offer at once. A loss after Ready, in
either mode, destroys the GPU, and a request that arrives during the
destroy waits in a held stream until a new GPU is Ready. Both GitOps
installations (prod and `llm-dev`) run `interruptible`. The chart default
stays `ondemand`, and with `ondemand` the search, create and state
document do not change.

## Scope

Includes: the two config keys and their GitOps passthrough, the bid search,
the bid price, the bid create, outbid detection before and after Ready,
holding a request through a destroy, the rental type in records, the CLI
and one metric label.

Excludes:

- Any mix of the two modes: no on-demand fallback, no on-demand search in
  interruptible mode.
- Changing the bid of a running instance (`PUT /instances/bid_price/{id}/`).
- Waiting for a stopped instance to resume.
- A gateway-side resume of a broken answer with an assistant prefill. That
  is a later spec, if the duplicated partial text in OpenCode is a problem.
- New metrics. Multi-GPU offers (CORE-290).

## Design and contracts

### Config

| Chart key | Env | Chart default | GitOps |
|---|---|---|---|
| `config.provider.rental.type` | `VKLLM_PROVIDER_RENTAL_TYPE` | `ondemand` | `interruptible` |
| `config.provider.rental.bidMarginPercent` | `VKLLM_PROVIDER_RENTAL_BID_MARGIN_PERCENT` | `10` | `10` |

- `values.schema.json` gains a `config.provider.rental` object: `type` in
  {`ondemand`, `interruptible`}, `bidMarginPercent` an integer from 0 to
  100. The Go config rejects the same out-of-range values.
- `gitops/values.yaml` gains `rental: {type: interruptible, bidMarginPercent: 10}`.
  `gitops/templates/application.yaml` passes both keys to the chart. Both
  installations get the value. The promotion PR that carries it is the
  prod deploy.

### Search

- `provider.OfferFilter` gains the rental type. In `interruptible` mode the
  Vast filter body sends `"type": "bid"` in place of `"type": "ondemand"`.
  Every other filter term is unchanged.
- `provider.Offer` gains `MinBid` (decoded from `min_bid`). In a bid search
  Vast returns `dph_base` equal to `min_bid` and `dph_total` equal to
  `min_bid` plus the storage part.
- The server-side `dph_total lte maxHourlyPriceUSD` stays. In a bid search
  it compares `min_bid` plus storage, which is never more than the price
  we pay, so it removes only offers that cannot pass the cap later.

### Bid price

In `interruptible` mode, `dispatchSearch` reprices every offer after the
merge and before `offercost.Rank`:

1. Drop an offer with `MinBid` ≤ 0.
2. bid = `MinBid` × (1 + `bidMarginPercent` / 100), rounded up to the cent.
3. `DphBase` = bid; `Hourly` = bid + (`dph_total` − `dph_base` as
   returned). `Hourly` is the price charged per hour.
4. The cap is checked again on the repriced `Hourly`: an offer above
   `maxHourlyPriceUSD` is dropped.

Ranking, the cache choice, the profile loop, `maxInstanceSpendUSD`, the
budget gate and `AssertPrice` then run unchanged on `Hourly`. The chosen
offer stores the bid in the state document in the same CAS as the create
op.

### Create

- `provider.CreateRequest` gains `BidPrice`. When it is above 0, the create
  body carries `"price": BidPrice` and `"cancel_unavail": true`. Vast
  defaults `cancel_unavail` to false for bids and then returns a stopped
  instance when it cannot place the bid; we never accept that.
- For one GPU, `price` and `min_bid` are the price of the whole offer.
- A refused bid create (4xx) is today's `refused` path, unchanged. A
  refused create with `volume_info` is retried without the volume, as in
  CORE-180.

### Outbid status

- The instance DTO decodes `is_bid`.
- `MapStatus` returns a new `StatusOutbid` when `is_bid` is true and
  `actual_status` is `stopped`. `Terminal()` is true for it. Only
  `stopped` counts: a bid instance that is still `loading` at the boot
  timeout is a slow host, not an outbid. The raw values while outbid are
  not documented; the set lives in one place in
  the client, and the first real outbid on dev confirms it (Evidence).
- In `interruptible` mode the provider poll (`effGet`, every 5 s) also runs
  in Loading, not only in Creating and Booting. An outbid during the
  download is then seen within about 10 s, not at the 15 min startup
  deadline.

### Outbid before Ready

- Two consecutive `StatusOutbid` observations in Creating, Booting or
  Loading (row T14) go to Destroying with the create-op outcome `outbid`.
  The rule takes priority over the server-failure branch of T14.
- `outbid` denylists the machine for 30 days (ADR 0028), keeps desired `RUNNING`, and is
  skipped by the backoff, so the next search runs at once.
- `outbid` is not in `hostFaultOutcomes` and does not count as a server
  failure.
- Once the outbid's destroy confirms with desired still `RUNNING`, the
  controller posts an immediate tick rather than waiting for the next
  reconcile pass, so the search for a replacement starts at once.
- The create still counts toward `AttemptsThisHour`; unlike `refused`, it
  is not given back, because a bid instance can bill storage. After
  `maxProvisionAttemptsPerHour` creates the start ends with
  `attempts_exhausted`.

### Loss after Ready, both modes

Today `Demand` returns `ErrDraining` in Destroying (CORE-220 §Demand), and
the gateway answers "shutting down". After a loss the public state is
`FAILED` (the `failing` flag), and `startFailed` treats both `FAILED` and
`DELETING` as failed. OpenCode
retries a mid-stream `server_error` 5 times over about 60 s, which is
shorter than detection, destroy and absence confirmation together.

- `Demand` in Destroying is accepted, whatever caused the destroy: it
  raises the existing `EvStart`, which row T4 turns into desired
  `RUNNING`. The gates still apply (budget, hourly cap). Draining is
  unchanged. This supersedes the CORE-220 rule "State `Draining` or
  `Destroying`: returns `ErrDraining`" for Destroying only.
- The gateway holds a streaming request in Destroying when desired is
  `RUNNING`: `startFailed` is false for `DELETING` and `FAILED` with
  desired `RUNNING`. The progress stream shows a "replacing the GPU" line,
  not a failure line. A held stream shows no progress lines once its
  start has failed (desired not `RUNNING`), and no lines about the dying
  machine while the state is `FAILED` or `DELETING` — only the replace
  line.
  A non-streaming request gets today's `503 gpu_cold_start` with
  `Retry-After`.
- After T29 confirms absence, Idle with desired `RUNNING` searches again
  (existing behavior). The held request waits up to `onDemand.maxWait`
  (600 s) and gets the answer from the new GPU.
- Without a request during the destroy, desired stays `STOPPED` and no GPU
  starts.
- The broken stream keeps its `upstream_error` tail. No gateway change on
  the error path.
- In `interruptible` mode reconcile also maps `StatusOutbid`, with its
  two-observation rule, so an outbid while idle destroys the instance
  before it can resume.

### Retry pacing and raw status (operator, 2026-11-30)

- A failed create waits before the next one: the first failure since the
  last Ready retries at once, the second after 1 min, every later one after
  5 min. `refused`, `cancelled` and `outbid` do not count, and failures
  before the last Ready do not count. This replaces the doubling up to
  30 min and the 1-min wait after a machine deny, in both rental modes
  (ADR 0023 decision 7); the hourly cap and the budget still bound the
  spend. In on-demand provisioning, persistent demand can therefore make
  up to 3 creates every hour.
- When a destroy is confirmed with desired `RUNNING`, the controller runs
  the start gate at once instead of at the next reconcile. A failure with
  nothing to destroy (`create_error`, `lost`) and the end of a 1-min or
  5-min wait are still picked up by the next reconcile, up to 60 s later.
- Every terminal status that the poll or reconcile sees is logged, except
  by reconcile while the destroy is in progress, as
  `controller: terminal provider status` with `actual_status`,
  `intended_status`, `is_bid` and `status_msg`. It shows which raw values
  Vast sends when it takes a bid GPU back.

### Records, CLI, metric

- `store.Rental` gains `RentalType` and `BidPrice`, both omitted when
  empty; `RentalType` is written only in `interruptible` mode. `DPH` stays
  the price charged per hour. The ledger needs no new field: it uses
  `DPH`.
- A loss after Ready changes the rental outcome from `ready` to
  `interrupted` (the last observation was `StatusOutbid`) or `lost`. In
  `interruptible` mode, a loss found by the probes (T24) makes one
  `GetInstance` call, bounded to 10 s, before the destroy to choose between
  the two; an error or a timeout means `lost`.
- `vk-llm rentals` shows the bid next to the price, which marks an
  interruptible rental; `vk-llm status` shows the rental type of the
  current GPU.
- `vkllm_provision_attempts_total` gains the outcome label `outbid`.

### Failure conditions

| Condition | Result |
|---|---|
| No bid offer passes the cap | Today's `no_offer` |
| Bid create returns 4xx | Today's `refused` path |
| Vast cannot place the bid | Create error (`cancel_unavail`); no instance exists |
| Outbid before Ready | `outbid`; next offer at once; counts toward the hourly cap |
| Outbid while Ready or idle | Destroy; a waiting request starts the next GPU |
| Outbid while Destroying | Destroy continues until absence is confirmed |
| Outbid during a drain | In-flight requests fail, the drain ends, destroy continues |
| `GetInstance` fails during the T24 label check | Outcome `lost`; the destroy is not delayed beyond 10 s |

## Requirements

- R1. With `type: ondemand` the search body, the create body and the
  ranking MUST be byte-identical to today, and the new state fields MUST
  be omitted (ADR 0023 §1).
- R2. The price charged (bid plus storage) MUST NOT exceed
  `maxHourlyPriceUSD` (constitution C-7, ADR 0023 §2).
- R3. Every bid create MUST send `cancel_unavail: true` (ADR 0023 §3).
- R4. Every create MUST count toward `maxProvisionAttemptsPerHour`; an
  outbid MUST NOT give its attempt back (ADR 0023 §4, cost safety).
- R5. An outbid MUST NOT count as a host fault or a server failure
  (ADR 0023 §4).
- R6. A stopped bid instance MUST be destroyed, never left to resume, and
  the destroy MUST retry until the provider confirms absence (ADR 0003,
  ADR 0023 §5).
- R7. After a loss, a GPU MUST start only for `start` or for a request
  that arrives during or after the destroy; the loss alone MUST NOT start
  one (ADR 0023 §6, ADR 0019).
- R8. The idle deadline rules of ADR 0011 MUST stay unchanged.
- R9. The budget MUST count bid rentals at the price charged (CORE-100).

## Implementation steps

1. Provider: decode `min_bid` and `is_bid`; `StatusOutbid`;
   rental type in the filter; `BidPrice`, `price` and `cancel_unavail` in
   the create body. Golden-file tests for both modes.
2. Config and chart: the two keys, schema bounds, Go validation, env
   wiring.
3. Offer choice: repricing in `dispatchSearch`, the second cap check. Table
   tests on fixed offer lists.
4. Controller, before Ready: the poll in Loading, `outbid` in T14, the
   denylist, the backoff skip, no attempt refund, not a host fault.
   Decide-table rows and fake-provider tests.
5. Controller and gateway, after Ready: `Demand` in Destroying,
   `startFailed`, reconcile mapping, the T24 label check. Simulation test
   with a held request.
6. Records: `RentalType` and `BidPrice`, the rental outcome, CLI columns,
   the metric label.
7. GitOps: `rental` values and the `application.yaml` passthrough.
8. Dev acceptance (AC9, AC10), then the promotion PR to prod.

## Tests / acceptance criteria

- AC1. With `type: ondemand`, the existing filter and create golden files
  pass unchanged, and a state document round-trip has no new keys.
- AC2. With `type: interruptible`, the filter golden file differs from the
  on-demand one only in `"type": "bid"`.
- AC3. With margin 10 and cap 0.70: an offer (`min_bid` 0.40, `dph_total`
  0.44) is ranked at `Hourly` 0.48 with bid 0.44; an offer (`min_bid`
  0.65, `dph_total` 0.69) gets bid 0.72 and is dropped (0.76 > 0.70); an
  offer with `min_bid` 0 is dropped.
- AC4. A bid create body carries `"price": 0.44` and
  `"cancel_unavail": true`; an on-demand create body carries neither.
- AC5. A fake instance with `is_bid` true and `actual_status` `stopped`
  in Booting, and again in Loading, reaches Destroying with op `outbid`
  within 15 s. The machine is denylisted for 30 days, no host fault is
  recorded, the next create runs with no backoff, and `AttemptsThisHour`
  is 2.
- AC6. Three outbids in one hour end the start with `attempts_exhausted`.
- AC7. Both modes: after Ready, `EvWorkerFailed` moves to Destroying; a
  streaming request sent 2 s later is held, the controller creates the
  next generation after absence is confirmed, and the request gets its
  answer from it. A non-streaming request in the same window gets `503
  gpu_cold_start` with `Retry-After`. With no request, the state ends
  `STOPPED` and no create happens.
- AC8. Interruptible mode: reconcile sees `StatusOutbid` twice while
  Ready; the instance is destroyed and the rental outcome is
  `interrupted`.
- AC9. On `llm-dev`, one real start in interruptible mode reaches Ready.
  The Vast billing page shows the bid price (±$0.01), and the rental
  record shows `RentalType: interruptible` and the bid.
- AC10. On `llm-dev`, the operator destroys the instance in the Vast
  console while OpenCode waits for an answer. OpenCode shows the retry,
  waits, and continues on a new GPU without operator input.

## Definition of done

AC1 to AC8 pass in CI; AC9 and AC10 recorded under Evidence; `make
specs-check go-build go-test go-lint helm-lint helm-template` pass; ADR
0023 Accepted; the promotion PR with `rental.type: interruptible` is merged;
status DONE and the folder renamed to `330-D-`.

## Open questions

- Q1. Which raw `actual_status` value does Vast show
  while outbid? Assumed `stopped`. On 2026-11-30 prod generation 38 (bid,
  RTX 6000 Ada) ended during the download with a terminal status that was
  not `stopped` (`failed_status`); the raw value was not logged then. The
  terminal-status log line answers it on the next case. Answered by the first real outbid; if it
  differs, only the value set in the client changes.
- Q2. Does a bid create accept `volume_info`? Answered by AC9 on a cache
  hit or seed; the CORE-180 retry without the volume covers a refusal.
- Q3. How often are bids interrupted, per GPU model? Answered by the rental
  records after two weeks. If interruptions are frequent, raise
  `bidMarginPercent` or set `type: ondemand` in GitOps.
- Q4. OpenCode keeps the broken partial answer and adds the new full answer
  after it. If that confuses the agent, a later spec adds the gateway-side
  prefill resume (llama-server supports it for text, not for a partial
  tool call).
- Q5. In the first seconds after a loss the GPU is still Ready (two probes
  5 s apart), so OpenCode's first retries are admitted and sent over a
  dead tunnel. If that fails fast, a later retry lands in the held window.
  If it hangs until OpenCode's 300 s header timeout, the retry budget is
  spent first. The plan checks the dial and write deadlines on that path;
  AC10 confirms it.

## Evidence

- 2026-11-30, `llm-dev` (`0.5.3-main.48.gb725003`): generations 3 and 5
  rented RTX 6000 Ada at bid $0.30/h, charged $0.317/h with storage; the
  rental records show `rentalType: interruptible`. Generation 7 (RTX PRO
  5000, bid $0.52/h) was billed by Vast at GPU $0.52/hour, storage
  $0.02/hour, plus per-GB download (AC9 billing).
- 2026-11-30, prod (v0.6.0): generation 38 placed a bid with a seeded cache
  volume, so a bid create accepts `volume_info` (Q2).
- AC10 is not yet recorded.
