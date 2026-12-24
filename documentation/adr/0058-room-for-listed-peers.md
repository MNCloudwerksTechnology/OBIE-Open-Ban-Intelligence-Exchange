# ADR 0058: Connections are kept for listed peers

- **Status:** Accepted; amends [ADR 0055](0055-hub-capacity.md)
- **Date:** 2026-12-24
- **Work package:** [#4209](https://openproject.niew.dev/work_packages/4209)

## Context

ADR 0055 protects the peers a node lists from being trimmed. That does not help
a peer that is not connected yet. go-libp2p counts a connection from the moment
it is accepted, and who it is shows only after the handshake. On a server with
1.5 GB it allows about 76 inbound connections, fewer than the 128 at which the
connection manager begins to make room. Strangers who hold them all lock out a
listed peer, until they leave.

Connections in their handshake count as well. They need no identity, last up to
15 seconds (over QUIC 10), and about 35 of them exhaust the limit for handshakes on such a
server.

## Decision

If the configuration lists at least one peer that may connect:

- **An open mesh keeps a quarter of the inbound connections free of strangers.** Once the
  peers that finished their handshake hold the other three quarters, a further
  stranger is refused after its handshake (`kept_for_listed`).
- **A listed peer takes a stranger's place.** It is admitted from the quarter, and
  the node closes the newest connection of a stranger for it (`for_listed`). So
  the quarter is free again for the next, however many are listed. A reload that
  lists the first peer makes room in the same way.
- **A handshake that hangs makes way.** When three quarters of the connections
  that may be in their handshake are, each new one ends the oldest, if that had
  two seconds (`handshake_slow`). This holds in a closed mesh, too, whose
  handshakes strangers can use up as well. Without that pressure nothing changes.
- **QUIC handshakes get a quarter of the room for handshakes**, in both kinds of
  mesh. go-libp2p asks for a place before a QUIC handshake, but offers no way to
  end one, so those that hang must not take all of it. Further ones are refused
  (`connection_limit`); a peer that is refused tries TCP or comes back.
- **The total does not grow.** `mesh.connections.max_inbound`, or the number derived
  from the memory, stays the most connections there are, half-open ones included.
  The marks `low` and `high` work as before.
- **The self-check warns** when connections were refused in the last ten minutes
  before the node knew whose they were and trusted peers are not connected.
  `GET /v1/peers` has the number (`refused`). No address is stored for that.

A closed mesh keeps no room: a stranger there loses its connection after the
handshake anyway. A node that lists nobody is unchanged.

## Consequences

- With default settings, on a server with 1.5 GB, a trusted peer connected within
  a second while strangers from 10 and from 30 addresses held or reopened every
  connection they got: finished ones, hanging ones, and both. Before, it was still
  refused after 75 seconds.
- Memory does not grow: with the connections full of strangers on the topic,
  `obied` took 55 MB, against 61 MB before.
- An open node that lists peers accepts a quarter fewer strangers: 57 instead of
  76 at 1.5 GB. `max_inbound` raises both.
- **What remains.** Somebody with many addresses can still fill the handshakes
  faster than they expire: `per_address` limits each address to one new connection
  every five seconds, so by calculation it takes about 40 IPv4 addresses, or 15
  IPv6 /48 networks, on such a server. Far fewer keep out a peer that knows only
  a QUIC address of the node, so list a TCP address, as `obied setup` does.
  Somebody who shares the peer's address can use up its connections. If both sides list each other, the
  node also dials the peer, which needs none of these connections. `SECURITY.md`
  says so.

## Alternatives considered

- **Lower the default marks** below the limit. Trimming spares every connection
  for a minute, so strangers who reconnect are never trimmed, and the limit still
  comes first.
- **Raise the limit** for small servers. It costs the attacker a few more
  connections, and the server memory.
- **Keep one place per listed peer.** A roster may list more peers than a small
  server has connections, most of which never connect to it.
- **Recognize a peer by its last address** before the handshake. It does not work
  for a peer that connects for the first time or whose address changed.
