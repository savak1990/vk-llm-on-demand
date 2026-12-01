# ADR 0028: A failed or slow machine is denylisted for 30 days; a bad host for 90 days

## Status

Accepted (2026-12-01, operator). Amends the machine denylist durations of
[ADR 0023](0023-interruptible-bid-rentals.md) (outbid, 1 h),
[ADR 0024](0024-gpu-requirements-derived-from-model-profiles.md) decisions
10 and 11 (1 h after a deadline or a host error, 24 h after a boot timeout,
30-day host block) and [ADR 0027](0027-slow-host-replacement.md) (30-day host
block after slow machines).

## Context

On 2026-11-30 and 2026-12-01, production bid rentals came back to the same
bad machines after a short denylist expired. Machine 157018 (RTX 6000 Ada,
Germany) refused a create with "GPU conflict", lost a running GPU, and later
served 3.5 tokens/s against a floor of 20. With bids, the offer list is
short and the same few machines come back each hour, so a 1-hour denylist
does not keep a bad machine away. Each return costs a cold start, often a
model download, and for the user minutes of waiting.

## Decision

1. Every machine denylist entry lasts **30 days**: refused creates, host
   errors, startup deadlines, boot timeouts, outbids before Ready, slow
   verdicts, and `failed_status` before Ready, which now denylists its
   machine too.
2. A blocked host stays blocked for **90 days** (3 faults, or 3 slow
   machines in a row, as before).
3. Unchanged: the pair denylist and the VRAM floors (24 h). They name a GPU
   model for a profile, not one machine, and a month would remove a whole
   card type.

## Consequences

- Fewer machines stay eligible. If a search finds no offer, the start ends
  with `no_offer`, as before. The operator can remove an entry by editing
  the state document.
- A machine that failed for a reason outside its control (for example
  another renter holding the GPU) is also kept away for a month. With bids,
  that is wanted: such a machine is contested.

## Alternatives considered

- **Keep 1 h for refusals and outbids.** Rejected by the operator: the same
  contested machines came back within the hour and failed again.
