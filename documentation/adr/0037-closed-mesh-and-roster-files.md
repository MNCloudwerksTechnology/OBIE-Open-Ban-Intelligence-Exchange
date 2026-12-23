# ADR 0037: Closed mesh and roster files

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work packages:** [#4028](https://openproject.niew.dev/work_packages/4028),
  [#4030](https://openproject.niew.dev/work_packages/4030)

## Context

Until now any libp2p peer that reaches the mesh port could connect, receive
every verdict and have its own stored and relayed; trust only decided whether
they count (ADR 0007, ADR 0009). That suits a federation of operators, whose
peers' peers nobody knows. It does not suit an operator with a fleet of
servers, where nobody else should learn which servers are attacked, and where
a server that leaves must be cut off at once.

Such a fleet changes often, and a program keeps its list. The list lived in
the one main configuration file, and `mesh.bootstrap` was read only at start,
so replacing a hub meant restarting every node that connects to it.

## Decision

### Membership

- **`mesh.membership`** is `open` (default, the behavior until now) or
  `closed`. In a closed mesh the members are the peers in `mesh.bootstrap`,
  `trust.publishers` and the roster files, whatever their weight. There is no
  separate list of admitted peers: whoever is dialed or trusted has to be
  admitted, and weight 0 says "admitted, not trusted".
- **One gate** (`internal/mesh/gate.go`) decides. go-libp2p asks it as its
  `ConnectionGater`: before a dial (`InterceptPeerDial`), and right after the
  security handshake (`InterceptSecured`), when the peer ID is proven and no
  stream exists yet, so a refused peer receives nothing. The gossip validator
  asks the same gate about the publisher of every event.
- **Rules to come.** A limit on connections per network has to know the
  address of a connection, and joins the gate's `connection` with a reason of
  its own; `InterceptAccept` can apply it before the handshake. Everything
  behind the decision — the refusal, its metric label and its log line — is
  shared.
- **Events of unlisted publishers** are dropped with the outcome
  `unlisted_publisher` after the signature was checked and before the store
  and the rate limits, and *ignored* (`ValidationIgnore`), not rejected. The
  peer that forwarded one may be honest: it may be open, or not have read the
  newest roster yet. An event with an invalid signature is still rejected,
  whoever it claims to be from.
- **Refusals** are counted in `obie_peers_refused_total{direction, reason}`,
  without peer IDs or addresses. The log names the peer, which an operator
  needs to find a wrong entry, at most once every ten seconds.

### Replacing peers while running

- `Mesh.SetPeers` replaces names, weights, bootstrap peers and membership in
  one step: they are one immutable value behind an atomic pointer. It checks
  everything before it changes anything.
- A dialer runs per bootstrap peer. A reload starts those of added peers and
  stops those of removed ones, closing the connections this node opened to
  them, which is what a restart would do. A connection the peer opened stays
  if the peer may connect: in an open mesh, or as a member. A peer whose
  address changed keeps its connection and is dialed at the new address
  after losing it.
- In a closed mesh a reload closes every connection of a peer that is no
  longer listed. A connection that passed the gate just before the reload and
  is registered just after it is closed by a notifiee.
- `mesh.bootstrap` therefore changes from *restart* to *reload*, and the
  allow-list protects the addresses of the new peers in the same reload. DNS
  names are resolved at the same time instead of one after another.

### Roster files

- **`roster.files`** names YAML files with one key, `peers`: a list of
  `peer_id`, `name`, `weight` and optional `addresses`. They are decoded as
  strictly as the main file. Further data about a peer, such as whom it
  belongs to, becomes a key of the entry.
- **They only add.** `config.File.Effective` appends roster peers to
  `trust.publishers` and their addresses to `mesh.bootstrap`, and the mesh,
  the decision engine, the allow-list and the self-check read that one
  configuration. `config.File.Config` stays what the main file says, for the
  console and the comparison of reloads.
- **Conflicts.** For a peer the main file lists in `trust.publishers`, that
  name and weight apply: the operator of a node has the last word over a list
  made for many nodes. Addresses add up. The same peer twice in the roster
  files is an error, because neither entry has precedence.
- **All or nothing.** Any mistake in any roster file rejects the reload, and
  the running configuration, with its roster, stays. At start it is an error
  like one in the main file.
- **A roster file must end with `...`**, YAML's end-of-document marker. A
  file cut off between two entries is valid YAML and would remove every peer
  behind the cut, which in a closed mesh disconnects them. Every truncation
  loses the marker. YAML emitters can write it, and it needs no counting when
  the file is edited by hand.
- Commands that need only the main file (`obied identity`,
  `teardown-firewall`) do not read the roster files, so a broken roster does
  not keep an operator from removing the firewall rules.

## Alternatives considered

- **A separate list of admitted peers:** a third list beside bootstrap and
  trust, with every fleet member in two of them. Rejected.
- **Rejecting events of unlisted publishers:** GossipSub would score down and
  finally ignore honest relays during every change of the roster. Rejected.
- **Checking membership in the admin layer or with a firewall rule per
  server:** the first acts after the peer has joined the topic; the second
  cannot follow changing addresses and does not see publishers behind a
  relay. Rejected.
- **A count of the entries, or a checksum in a second file,** against
  truncation: both work for programs, but every edit by hand must update
  them. Rejected for the end marker.
- **The roster wins over the main file:** a node could then not deviate from
  the fleet's list, e.g. to stop trusting one server at once. Rejected.
- **A directory that is watched for changes:** a reload is explicit, and its
  result is logged. Rejected for now.

## Consequences

- A closed mesh needs every *publisher* listed on every node, not only the
  neighbors. Each node decides for itself: an open member passes events on
  to anyone.
- Verdicts stored before a peer was removed stay until they expire, and
  count with `trust.default_weight`. It should stay 0.
- Removing a peer from the roster does not remove what the main file says
  about it.
- A stranger still costs a handshake per attempt. The number of connections
  stays bounded by the connection manager, whose limits this ADR does not
  change.
- A hand-made host of the routing simulation (`Testing.NewHost`) has no
  connection gater; there the notifiee closes unlisted connections once they
  are open. The simulation runs open meshes only.
