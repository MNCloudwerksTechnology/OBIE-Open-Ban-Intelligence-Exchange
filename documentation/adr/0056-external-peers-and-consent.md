# ADR 0056: External peers are a mesh of their own

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4036](https://openproject.niew.dev/work_packages/4036)

## Context

A fleet runs a closed mesh ([ADR 0038](0038-closed-mesh-and-roster-files.md))
and wants to exchange verdicts with other operators through a hub. Some servers
of the fleet agreed to that, others did not. Nothing of those others may leave,
not even the announcement that a verdict exists.

A node relays every valid event to every peer on the topic, so a partner that
connects to a hub gets everything. Two properties of GossipSub narrow the
choice:

- The validator decides once per message, for all peers of the topic: relay it
  or not. It cannot relay to some.
- Peers that did not get a message are told its ID (IHAVE) and can ask for it.
  A filter on sending alone still announces.

## Decision

**Two libp2p hosts in one process.** With `external.listen`, the node runs a
second host with its own listen address, GossipSub router and closed admission.
The two share the node's key and store. No connection, topic or message cache
spans both, so neither a verdict nor an announcement can pass by itself. A peer
in `external.peers` is refused by the mesh, whatever else lists it.

**One place passes events on**, `internal/external`. It takes an event after it
was validated and stored, asks the policy, and hands the original signed event
to the other host.

- `external.export` is `none` (default), `opted_in` or `all`. A publisher opts
  in with `export: true` in the roster or in `trust.publishers`; if both list
  it, both must agree. The hub's own reports follow the same rule.
- `external.import` is separate, and off by default.

**A withdrawal follows exactly the verdicts that passed.** The store records a
verdict as passed before it is sent. A verdict that cannot be recorded is not
sent. A revocation passes if its verdict was recorded and the same publisher
signed it, regardless of the policy by then, also after a restart. It does not
pass otherwise, because it names the address too. Once the verdict left, the
record names no address and stays until the verdict expires at the partners:
[`node.retention`](0051-retention-limit-and-erasure.md) does not end it, since
they do not know that limit and would keep a block nobody can lift.

**`mesh.publish: false`** stores a node's own verdicts as local ones. They count
and block, but never enter the queue of outgoing events. A withdrawal is sent
only if peers have a verdict of the node on that address.

## Consequences

- **Protocol:** unchanged. Events, topic, message ID and relay rules are those of
  OBIE 0.1. Each side is an ordinary mesh.
- **Existing nodes:** unchanged. Without `external.listen` there is no second
  host, `mesh.publish` is `true`, and no file needs a new entry. Only the hub
  needs this version.
- **Other implementations:** a partner may run any of them, and sees an ordinary
  peer. One that wants to offer the same can do so without agreement on the
  wire. How consent is expressed is local configuration, not part of an event.
- A hub needs a second port, and memory for a second host.
- The limits of `mesh.rate_limit` hold per group. The exchange paces itself below
  them, per publisher, so that one busy publisher does not hold up the others.
- What the hub stored before the consent is not sent later. Its publisher did not
  agree at the time.
- **Known gap.** If a publisher ends its consent, reports the same address again
  and withdraws that second verdict, the partners keep the first until it
  expires: the revocation names a verdict they never got, and only the publisher
  could sign another. The guide says to withdraw before the consent ends. An
  exact answer needs a change of the protocol.
- A partner that is not connected misses what is sent meanwhile, as in any mesh.

## Alternatives considered

- **A network name in the topic** (`obie/0.1/<name>/verdicts`). It separates as
  well, but every node and every other implementation has to know the name, and
  existing nodes would have to change at the same moment.
- **A filter per peer in one topic.** GossipSub has no such hook: the validator
  answers for all peers, and the message ID would still be announced. It would
  need a changed router, in which a mistake leaks silently.
- **Two nodes, side by side**, connected by a program that uses the admin API.
  A report through the API is signed by the hub, so the partner could no longer
  tell who saw the attack, and withdrawals would not match.
- **A mark in the event** that forbids passing it on. It relies on every
  receiver to obey, and the event has left by then.
