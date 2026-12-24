# ADR 0057: Publishers that count but may not connect

- **Status:** Accepted; amends
  [ADR 0038](0038-closed-mesh-and-roster-files.md) and
  [ADR 0056](0056-external-peers-and-consent.md)
- **Date:** 2026-12-24
- **Work package:** [#4208](https://openproject.niew.dev/work_packages/4208)

## Context

A hub imports the verdicts of a partner and passes them to its fleet. A server
with a closed mesh drops the events of publishers it does not list, so it has
to list the partner. But the list also decides who may connect (ADR 0038):
whoever is trusted was meant to be admitted. A partner that connects to such a
server gets everything the fleet reports, without anybody's consent. The hub
itself refuses the partner, because `external.peers` excludes it there.

## Decision

- **`external: true`** in an entry of `trust.publishers` or a roster file. The
  publisher's verdicts count as those of any other, and are relayed. Its
  connections are refused after the handshake, and the node never dials it.
- **The same gate decides.** `external.peers` on the hub and `external: true` on
  a server both end in `internal/mesh/gate.go`. They differ in one point: the
  hub also ignores the partner's events in the mesh, since it has them from the
  partner itself and `external.import` decides on them. A server has no other
  source.
- **One roster for all.** The hub may read the same entry. It bars the partner
  from the hub's mesh, not from its external group.
- **One mark is enough.** If the main file and a roster list the peer, and either
  says `external: true`, it applies. This is the safe side, as for `export`.
- **Contradictions are errors**: an open mesh, an address to dial, an entry in
  `mesh.bootstrap`, or `export: true` for the same peer. An open mesh would let
  the partner in under any other key.
- **Not exported.** Under `external.export: all`, another hub does not pass on
  the verdicts of a publisher marked this way: they belong to somebody else.

## Consequences

- Existing configurations are unchanged. Whoever lists a partner without the
  mark still admits it; only the operator knows which entries are partners.
- An older `obied` rejects a file with the new key, so every node that reads the
  roster has to be updated first.
- The guide's configuration runs as an end-to-end test
  (`TestPartnerCannotConnectToTheFleet`), in which the partner keeps connecting
  to every server.

## Alternatives considered

- **`external.peers` without `external.listen`** on the servers. The key
  describes a group that such a server does not have, and it is not in the
  roster, so every server would need its own list.
- **`connect: false`.** It says what happens but not why, and a default of `true`
  needs a third state in both files.
- **Admit only peers with an address in the roster.** Servers without one connect
  to the hubs and have to be admitted there.
- **Listen on the local address only.** It works for servers that nobody dials,
  and stays a good second line. It does not help a hub.
