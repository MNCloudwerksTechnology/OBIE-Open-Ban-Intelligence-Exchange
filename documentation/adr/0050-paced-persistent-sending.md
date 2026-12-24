# ADR 0050: A node paces its own events and keeps waiting ones on disk

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4189](https://openproject.niew.dev/work_packages/4189)
- **Amends:** [ADR 0009](0009-gossip-of-events.md) (the node sent its own
  events as fast as they came),
  [ADR 0026](0026-console-operator-actions.md) (only events published without
  a peer were held, in memory)

## Context

A peer accepts 10 events a second from one publisher, 50 at once
(`mesh.rate_limit.publisher`). What exceeds that it ignores, and GossipSub
remembers the message ID, so the peer never takes that event again. The node
sent its own events as they came. After a burst of 500 reports and 500
withdrawals the peers therefore kept verdicts whose withdrawal they had
ignored, until these expired: up to 30 days on addresses that had been cleared.
A lost report is a missed hint. A lost withdrawal is a wrong block that the
node cannot undo, because it regards the verdict as withdrawn.

Only events published while no peer was connected were sent at a pace, and
these were kept in memory.

## Decision

- **Everything goes through one queue.** `store.PutOutgoing` stores an event of
  this node and, in the same transaction, an entry below `q/` that names it.
  The entry goes once the event was handed to GossipSub (`Sent`), or with the
  event when that expires. A node that stops in between sends the event once
  more; peers recognise it and do not count it against the rate limit.
- **Withdrawals first.** The queue has two lanes: revocations, then verdicts,
  each in order. A burst of reports never delays a withdrawal.
- **Only what peers need.** A verdict that refreshes one still waiting takes
  its place. A verdict withdrawn while it waits, on an address on which no
  peer counts an earlier verdict of this node, is not sent, and neither is its
  revocation: the address never leaves the node. If peers do count an earlier
  verdict, the waiting one moves ahead of its revocation, because a revocation
  ends only the verdict it names. An event that was handed out, or that an
  earlier run left, counts as possibly sent.
- **The pace.** `mesh.send_limit`, 8 events a second and 16 at once by default,
  below the default limits of a peer and GossipSub's queue of 32 messages per
  peer. Below the pace an event is sent at once, as before. The node never
  sends faster than 80 % of its own `mesh.rate_limit.publisher`, and at most
  half that burst: peers usually run with the same limits.
- **No upper bound.** The queue holds at most an entry per active verdict of
  this node and per revocation; both are on disk anyway and never evicted. The
  limit of 10,000 held events is gone.
- **Visible.** `obiectl status` says how much waits and for how long, the call
  `GET /v1/outgoing` lists it, and `obie_store_waiting_events` counts it.

## Consequences

- After 500 reports and 500 withdrawals at once, no connected peer keeps an
  active verdict (`TestBurstOfReportsAndWithdrawals`).
- 500 withdrawals of verdicts peers know take about a minute.
- A node that reports more than 8 addresses a second for long falls behind.
  Raise the publisher limit on every peer first, then `mesh.send_limit`.
- A node that starts sends what waited, up to 30 days old. Events that would
  expire within a minute are left out.
- The queue ends when the event was handed to the peers connected at that
  moment. A peer that was offline still misses it; catching up is a matter of
  its own ([#1768](https://openproject.niew.dev/work_packages/1768)).
- An older version ignores the entries below `q/`; what waited is then not
  sent.

## Alternatives considered

- **Raising the receivers' limits** protects them less against a flooding
  publisher and only moves the size of the burst that is lost.
- **Pacing in memory** loses withdrawals with a restart, which is when a server
  is being cleaned up.
- **Sending withdrawals several times** costs every peer work and still loses
  them in a long burst.
