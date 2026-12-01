# ADR 0023: Interruptible (bid) rentals as a rental mode

## Status

Proposed (2026-11-27, revised 2026-11-29). The outbid denylist lasts 30 days
since [ADR 0028](0028-month-long-machine-denylist.md). Implemented by [CORE-330](../../specs/core/330-P-interruptible-bid-rentals/spec.md).
Extends ADR 0018 (the offer cost model ranks the price charged) and ADR
0024 (the model-derived search runs unchanged in both modes). Changes ADR
0019: a request that arrives while the GPU is destroyed now waits for the
next GPU in place of a refusal. ADR 0003 (destroy, never
stop) and ADR 0011 (idle timeout) stay. Decision 7 supersedes the create
backoff of ADR 0003 §5 and ADR 0024 decision 11.

## Context

Vast.ai rents the same machines as interruptible instances. The renter
sets a bid with the create field `price`; on-demand rentals always win, and
among bids the highest wins. An outbid instance is stopped without notice,
not destroyed: the disk stays, storage keeps billing, and the instance
resumes by itself when its bid wins again. By default a bid create that
cannot be placed returns a stopped instance (`cancel_unavail` is false for
bids).

A bid search (`"type": "bid"`) returns `dph_base` equal to `min_bid` and
`dph_total` equal to `min_bid` plus storage. It also returns machines that
an on-demand search does not. On 2026-11-29 the same RTX 6000 Ada offer
had a `min_bid` of 0.69 of its on-demand GPU price, and RTX PRO 6000 bids
($0.41 to $0.50/h) were under the $0.70 cap while their on-demand prices
($1.19 to $1.50/h) were not.

OpenCode retries a stream that ends with a `server_error` chunk, 5 times
over about 60 s, and honors nothing longer. Today a request that arrives
while the GPU is destroyed is refused ("shutting down"), and detection,
destroy and absence confirmation can take longer than 60 s, so the agent
stops. Open WebUI never retries; the user sends the message again.

## Decision

1. **One mode at a time.** `config.provider.rental.type` is `ondemand`
   (chart default) or `interruptible`. In `interruptible` mode every
   search is a bid search. There is no on-demand fallback and no mixed
   ranking. Both GitOps installations run `interruptible`.
2. **Bid price.** bid = `min_bid` × (1 + `bidMarginPercent` / 100, default
   10), rounded up to the cent. The price charged, bid plus storage, is
   the offer's hourly price for ranking, `maxHourlyPriceUSD`, the budget
   and the cache preference, which run unchanged.
3. **Bounded create.** Every bid create sends `cancel_unavail: true`, so a
   create either places the bid or fails; it never leaves a stopped
   instance.
4. **Outbid before Ready.** A stopped bid instance before Ready is
   destroyed with outcome `outbid`: the machine is denylisted for 1 h and
   the next offer is tried at once. It counts toward
   `maxProvisionAttemptsPerHour` and is not given back. It is not a host
   fault and not a server failure.
5. **Outbid after Ready.** A stopped bid instance is destroyed at once.
   The controller never waits for a resume.
6. **Hold through a destroy, both modes.** A request that arrives while
   the GPU is destroyed, for any reason, raises demand through the normal
   gates (budget, hourly cap): desired becomes
   `RUNNING`, the streaming request is held, and the next GPU starts once
   the destroy is confirmed. Without such a request nothing starts.

7. **Create retry pacing, both modes (2026-11-30).** After failed
   creates since the last Ready, the first retry runs at once, the second
   after 1 min, every later one after 5 min. `refused`, `cancelled` and
   `outbid` do not count. A destroy confirmed with desired `RUNNING` runs
   the start gate at once. This supersedes the doubling backoff of ADR 0003
   §5 and the 1-min machine-deny rule of ADR 0024 decision 11. The hourly
   attempt cap and the budget stay the spend bound.

## Alternatives considered

- **On-demand fallback after failed bids.** Rejected by the operator: one
  mode is easier to reason about, and the hourly cap already bounds a run
  of outbids.
- **Reprice only machines from an on-demand search.** Rejected: the cap on
  the on-demand price hides the cheapest bid machines.
- **A new `gpu_interrupted` error code.** Rejected: it needs a provider
  call in the streaming path, and the client action is the same as for
  `upstream_error`.
- **Resume the broken answer in the gateway with an assistant prefill.**
  Deferred: more streaming-path code, and llama-server cannot continue a
  partial tool call.
- **Start a new GPU at once after any loss.** Rejected: it rents a GPU
  when nobody may be waiting; a waiting request carries the demand.
- **Hold only after an outbid, not after other losses.** Rejected: it needs
  the cause before the decision, and the outbid status values are not
  documented.

## Consequences

- The provider client decodes `min_bid` and `is_bid`,
  and sends `price` and `cancel_unavail` on a bid create.
- A rental record carries the rental type and the bid; a loss after Ready
  is recorded as `interrupted` or `lost`.
- An outbid costs the user one failed answer and one cold start, often with
  a full model download on a new host. OpenCode continues by itself; the
  partial answer stays in its message.

## Risks

- The raw status values while outbid are assumed (`stopped`). Mitigation:
  one value set in the client, confirmed by the first real outbid.
- Vast may refuse `volume_info` on a bid create. Mitigation: the CORE-180
  retry without the volume.
- Frequent outbids can remove the saving, because each one can cost a model
  download (up to $0.10/GB). Mitigation: the operator reviews the rental
  records after two weeks and raises the margin or returns to `ondemand`.
