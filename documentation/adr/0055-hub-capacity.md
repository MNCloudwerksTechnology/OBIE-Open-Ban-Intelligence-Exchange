# ADR 0055: The capacity of a hub is configured

- **Status:** Accepted; replaces the fixed marks of
  [ADR 0007](0007-mesh-host-and-bootstrap.md)
- **Date:** 2026-12-24
- **Work package:** [#4029](https://openproject.niew.dev/work_packages/4029)

## Context

In a fleet, most servers know only a few hubs. A node could not be such a hub
for more than a few dozen servers, for three reasons:

- The connection manager trimmed connections above 128, a fixed number.
- go-libp2p derives the connections it accepts from the server's memory: 80
  with 2 GiB. The limits for new connections, streams and services follow.
- GossipSub sends an event to at most 12 peers in full. The others are told of
  it only at the next heartbeats, a random quarter at a time, and must ask for
  it. In a mesh of equals another path delivers it first; a server that knows
  only its hubs has none, and misses events.

A fourth showed in the measurement: once a hub sends every event to everyone,
a burst overflows the 32 messages that go-libp2p-pubsub keeps for a peer. It
drops the rest without a word.

## Decision

- **`mesh.connections`** sets the marks (`low`, `high`), the inbound
  connections (`max_inbound`) and the connections per address
  (`per_address`). The defaults are the previous values, with go-libp2p's own
  limits.
- **The resource limits follow `max_inbound`**, not the server's memory:
  connections, half-open connections, streams per service, open files and
  accounted memory are what go-libp2p would allow a server on which it accepts
  that many. Without `max_inbound`, a raised `high` raises them too.
- **`mesh.relay_peers`** (default 12) is how many peers get every event in
  full. A hub sets it above the number of its servers. Then:
  - the GossipSub mesh takes in every peer;
  - four bursts of `mesh.rate_limit.peer` may wait for a peer, as many as may
    wait for validation. A peer accepts no more anyway;
  - GossipSub no longer protects the peers of its mesh from trimming. If it
    did, nobody would be left to trim, and strangers could fill the hub.
- **Known peers are protected from trimming**: those the node dials, and now
  also all in `trust.publishers` and the roster, which dial a hub.
- **The penalty for peers that share an address follows `per_address`.**
- **What is lost is counted**: refused connections by the limit that refused
  them, trimmed connections, and events not sent to a peer whose queue is full.

## Consequences

- Existing configurations keep their limits. Three things differ for them: the
  servers in the roster are no longer trimmed, measuring the latency of a peer
  that was just disconnected no longer connects to it again, and refused and
  trimmed connections are counted and refusals logged.
- A hub sends each event once to each server and gets most of them back
  from servers that heard of it from another hub first. Its traffic is
  proportional to servers times events
  ([measurements](../operations/performance.md#capacity-of-a-hub)).
- An event published while a server is connected to no hub does not reach
  that server. This decision does not change that.
- `per_address` above the default weakens the protection from one attacker
  who opens many connections. The documentation limits it to hubs that cannot
  see the servers' addresses.

## Alternatives considered

- **Raise the defaults.** Every small server would accept hundreds of
  strangers and send every event to them.
- **Derive everything from one number**, such as `hub: 1000`. Simpler, but it
  hides what is limited, and the marks, the reach and the address limit have
  different reasons to change.
- **List the servers as GossipSub direct peers.** They get every event and are
  never trimmed. But both sides must list each other as such, a hub would have
  to dial its servers, and peers outside the list would still miss events.
- **Tune the gossip instead** (more IHAVE, a longer history, IDONTWANT against
  the copies that come back). It delays events by heartbeats, and changes
  every node. It is a work package of its own.
