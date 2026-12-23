# ADR 0037: Reports are refused by the allow-list the node decides by

- **Status:** Accepted
- **Date:** 2026-12-24
- **Amends:** [ADR 0012](0012-local-verdict-reporting.md) (refusals)
- **Work packages:** [#4109](https://openproject.niew.dev/work_packages/4109),
  [#4113](https://openproject.niew.dev/work_packages/4113)

## Context

ADR 0012 refuses a report on an address in `allowlist.cidrs`. The verdict
service got these networks once, at start. ADR 0013 later gave the decision
side a wider allow-list: the built-in ranges, the node's own and its
bootstrap peers' addresses, `allowlist.cidrs` and `allowlist.files`,
rebuilt on every reload. The two lists drifted apart. A node could tell the
mesh to block an address it would never block itself: its own, a peer's, one
from a file, or one the operator had just added and reloaded.

## Decision

- **One list.** The verdict service holds no list. It asks the decision
  engine for the allow-list in effect (`verdicts.Options.Allowlist` is
  `Engine.Allowlist`) for every report, like the reconciler does before it
  applies a block. A reload replaces that list, so it changes both sides at
  once, and whatever the list learns to protect later is not reported
  either.
- **Every entry refuses**, if the reported address or range overlaps it
  (HTTP 422). The answer names what it met: this node's own address, the
  bootstrap peer, or the network and where it was configured. The built-in
  ranges stay with the protocol's check for public addresses, which refuses
  all of them and names the special-purpose range.
- **Overrides do not refuse.** `obiectl allow` keeps an address unblocked on
  this node; it says nothing about what others should do.
- **Revoking is always possible**, also for an address that was put on the
  allow-list after it was reported.

## Consequences

- An address in `allowlist.files` is no longer reported. A list of a CDN's
  ranges in such a file therefore also keeps the node from reporting them.
- An address the node cannot know as its own, such as a public address
  behind NAT, is still reported unless the operator allow-lists it.
- Verdicts issued before an address was allow-listed stay active until they
  expire or are revoked.
