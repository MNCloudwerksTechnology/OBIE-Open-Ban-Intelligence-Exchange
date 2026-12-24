# ADR 0052: What a full store keeps

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4190](https://openproject.niew.dev/work_packages/4190)

## Context

`store.max_indicators` bounds the verdicts a node holds (ADR 0017). When the
store was full, the verdict that expired first made room for any that
expired later, whoever had published the two. That had two consequences:

- **Blocks that two publishers agreed on ended.** Two trusted publishers
  report the same addresses, one faster than the other. In a full store each
  verdict of the faster one replaced an older one, most often on an address
  the slower one had just confirmed. In a load test of a small server about
  12,000 blocks fell to none, while both publishers went on reporting.
- **Publishers without trust could push out trusted verdicts**, by giving
  theirs a longer lifetime. Keys cost nothing, so nothing limits how many
  such publishers there are.

## Decision

**The store ranks verdicts by what they do for this node**, and a new one
only replaces one of a lower rank:

| Rank | Verdict | Goes for |
|---|---|---|
| idle | of a publisher without a trust weight of its own, or revoked, or expired | any verdict of a trusted publisher or of this node; another idle one only if that expires later |
| single | of a trusted publisher, on an indicator on which too few agree to block it | a verdict that completes an agreement; one of this node; any other trusted one once it waited an hour |
| spare | of a trusted publisher, on an indicator that is blocked without it, too | a verdict that completes an agreement; one of this node |
| needed | of a trusted publisher, and a block depends on it | one of this node, if there is nothing else |
| own | of this node | never |

A verdict that finds nothing to replace is refused (`full` in
`obie_store_events_total`), as before.

- **A block in place never ends for another one.** Once the store holds only
  verdicts that blocks need, new addresses wait until older ones expire or
  are revoked. This is also true if one trusted publisher is enough for a
  block.
- **Which single goes matters.** The slower publisher is about to confirm the
  oldest of what only the faster one reported, and gets to the newest last.
  So a verdict that completes an agreement replaces the newest single. A
  single that comes to a store full of trusted verdicts is refused, unless
  another waited longer than an hour without being confirmed: then the oldest
  of those goes. Without this, addresses nobody confirms would fill the store
  for as long as they live, and no new agreement could form.
- **What is enough** is asked of the decision policy: weights, confidence,
  groups, threshold, quorum and local autoblock (`Policy.Agree`, checked
  against `Evaluate` by a test). A reload changes it along with whom the
  operator trusts. Verdicts of publishers that only `trust.default_weight`
  covers count for decisions, but not here: they are idle, because keys cost
  nothing.
- **The limit holds for everybody but this node.** Its own verdicts are
  always stored; they take the store above `store.max_indicators` once
  nothing but own verdicts is left in it. After the operator lowered the
  limit, every new verdict removes up to two others, lowest rank first,
  until the store is back within it, and is itself refused if that leaves no
  room for it.
- **The operator is told.** `obie_store_trusted_losses_total{how="evicted"|"refused"}`
  counts the verdicts of trusted publishers lost for lack of room, and a
  warning with both numbers appears at once and then at most every ten
  minutes. `obie_store_evictions_total` goes on counting all evictions.

**An index in memory** finds the verdict to replace. It holds 64 bytes per
verdict besides the indicator, in heaps by rank. It is read from the database
at the start and follows every write in the same critical section; a write
that fails is undone in it.

## Consequences

- A flood without trust can take the room that trusted verdicts leave free,
  and nothing else.
- A trusted publisher that floods cannot end the blocks others agree on. It
  can keep other singles out for up to an hour, and with a quorum of one it
  can fill the store with blocks of its own.
- With 1,000,000 verdicts the index takes about 180 MiB, a start about 6 s
  longer and a reload 0.3 s; a verdict that replaces another is stored in
  50 µs ([performance](../operations/performance.md#a-full-store)).
- After a restart every single has its hour again.
- The database is unchanged, so an older version can open it.

## Alternatives considered

- **Protect trusted verdicts only, else expiring first.** It stops
  strangers, but not the faster publisher.
- **A share of the store per publisher.** Shares of two publishers fill at
  different times, too, and hold different addresses; with many publishers
  most of the store stays empty.
- **Replace the single that expires first, or the oldest.** That is what the
  slower publisher confirms next, so agreements never form.
- **Keep the rank in the database.** Every verdict would rewrite the entries
  of the others on its indicator, and a changed trust weight all of them.
