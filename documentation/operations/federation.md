# Federation

A [node](../glossary.md#node) on its own only acts on its own detections.
[Federating](../glossary.md#federation) means two things, and each operator
decides both for their own node:

- **Connect.** The nodes gossip their signed
  [verdicts](../glossary.md#verdict) to each other over libp2p
  (`mesh.bootstrap`).
- **Trust.** Each node gives the other's verdicts a
  [trust weight](../glossary.md#trust-weight) (`trust.publishers`). Only
  weighted verdicts count towards a block; everything else is shown by
  `obiectl explain` but never acts.

Connecting without trusting is safe. Trusting is where the risk is: a
publisher you trust can get addresses blocked on your host. Read the
[threat model](../../SECURITY.md#threat-model) before you choose weights.

This page federates your node with a friend's node, both installed as in
[Get started](../getting-started.md). Everything is configured by hand in
v0.1: there is no discovery and no public mesh.

## Exchange peer IDs and addresses

A node is known by its **[peer ID](../glossary.md#peer-id)**, derived from
its Ed25519 key. It is both its name on the mesh and the key its verdicts
are signed with, so it is the one thing you must get right. Each of you
runs:

```sh
sudo obiectl identity
```

```text
Peer ID:      12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf
Fingerprint:  SHA256:iJQCoAB0CUvEzbf/YZDCIElsOo7GuqUNHru08MWXzVY
```

Send each other the peer ID together with a **multiaddr**: how to reach
the node, ending in its peer ID. With the default `mesh.listen` a node
listens on port 4001, TCP and QUIC:

```text
/ip4/198.51.100.20/tcp/4001/p2p/12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf
/dns4/obie.friend.example/tcp/4001/p2p/12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf
/ip6/2001:db8::20/udp/4001/quic-v1/p2p/12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf
```

Use the public address or DNS name the other node can reach. The
addresses a node actually listens on are in its start-up log:
`sudo journalctl -u obied | grep 'mesh listening'`.

Exchange peer IDs over a channel where you know who you are talking to
(in person, a signed mail, a call where you read out the fingerprint). The
connection itself is authenticated against the peer ID in the multiaddr,
so an attacker who swaps the address can only make the connection fail;
an attacker who swaps the peer ID becomes the peer you trust.

## Open the mesh port

Allow TCP and UDP port 4001 from the other node in your host firewall.
By default any libp2p peer that reaches the port can connect and gossip.
It receives every verdict you exchange, and uses your bandwidth and CPU,
although its own verdicts only count if you trust it. So open the port
only to the nodes you federate with, or [close the
mesh](#run-a-closed-mesh) to everyone you do not list. OBIE's own nftables table only drops
blocked addresses and never opens anything.

## Configure the peer

Add the friend's node to `/etc/obie/obie.yaml`:

```yaml
mesh:
  bootstrap:
    - /dns4/obie.friend.example/tcp/4001/p2p/12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf
trust:
  publishers:
    - peer_id: 12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf
      name: friend
      weight: 0.8
```

- `mesh.bootstrap` makes your node dial the peer and keep the connection, redialling with a backoff of up to five minutes. It is enough
  if one side lists the other, but list each other so either can restart, and
  so that strangers cannot keep a peer out by using up the connections of a node.
  The addresses you name here are never blocked. If the peer also has
  others, such as an IPv6 address, add those to `allowlist.cidrs`.
- `trust.publishers` is what makes the friend's verdicts count. Its
  `peer_id` must be exactly the one you exchanged.

Check the file and reload the node, which dials the peer at once:

```sh
sudo obied --config /etc/obie/obie.yaml --check-config
sudo systemctl reload obied
sudo obiectl peers
```

```text
PEER ID                                               NAME    TRUST  BOOTSTRAP  CONNECTED SINCE       LATENCY  ADDRESSES
12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf  friend  0.8    yes        2026-09-28T08:12:03Z  14ms     /ip4/198.51.100.20/tcp/4001
```

`obiectl status` now shows `mesh … 1 peers connected (1/1 bootstrap
peers)`, and `obie_peers_connected` is 1. If the peer does not appear, see
[Troubleshooting](troubleshooting.md#no-peers).

Verdicts reach a node only while it is connected. v0.1 has no general
catch-up: what your friend publishes while your node is down or
disconnected arrives later only if your node was the friend's only
connected peer and the friend's `obied` did not restart in the meantime
(it holds its own events until a peer is back). Otherwise it does not
arrive until the friend's Fail2Ban bans the address again.

## Choose trust weights and quorum

For every address, each node takes the latest active verdict of each
distinct publisher and computes a score over those that are `ban`
verdicts:

> score = Σ weight × confidence

and blocks the address when the score reaches the
[threshold](../glossary.md#threshold) `decision.threshold` **and** at least
`decision.quorum` distinct publishers with a weight above 0 reported it (the
[quorum](../glossary.md#quorum)). Your own node is a publisher too, with
weight `trust.local_weight` (1.0). A Fail2Ban ban has confidence 0.8 unless
the jail sets `confidence`. Independently of the score, your own verdicts
block at once (`decision.local_autoblock`), so federation is about what
*other* nodes' reports make your node do.

What that means with a Fail2Ban confidence of 0.8:

| Setup | Weights | `threshold` | `quorum` | Blocks on your node when |
|-------|---------|-------------|----------|--------------------------|
| Default | 0.8 each | 1.8 | 2 | three peers agree (3 × 0.64 = 1.92) |
| Two nodes, start here | friend 0.8 | 1.8 | 2 | only your own detections; the friend's reports are visible in `obiectl explain` and the audit log but never block |
| Two nodes, act on the friend | friend 1.0 | 0.8 | 1 | a single report of the friend blocks (1.0 × 0.8 = 0.8) |
| Three to five nodes | 0.8 each | 1.2 | 2 | two peers agree (2 × 0.64 = 1.28) |
| Larger | 0.5 to 0.8 | 1.8 | 3 | three or more peers agree, with enough weight |

Recommended start:

1. **Watch before you act.** For a week after adding peers, keep
   `node.mode: observe`, or, on a node that already enforces, keep the
   default `threshold` and `quorum`.
2. **Weight peers at 0.8**, not 1.0: a full weight says their judgement is
   as good as yours.
3. **Keep `trust.default_weight: 0`.** Anyone can create a key; a non-zero
   default weight lets strangers vote.
4. **Never set `quorum: 1` with remote peers** unless you accept that any
   one of them, or whoever steals its key, can block any public address on
   your host for up to `decision.max_ttl`.
5. **Read what the mesh would do** before you act on it:

   ```sh
   sudo obiectl decisions --state block
   sudo obiectl explain 85.10.0.7
   ```

   `explain` lists every publisher's verdict, its weight and whether it
   counts. When the blocks look right, lower the threshold or switch to
   `enforce`.

`trust` and `decision` take effect on `sudo systemctl reload obied`; every
decision is re-evaluated at once.

## Count customers, not servers

Three servers with the same faulty setting are not three witnesses. If one
customer, team or administrator runs several of the publishers you trust,
give them the same `group`:

```yaml
trust:
  publishers:
    - {peer_id: 12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf, name: north-web-1, weight: 1.0, group: customer-north}
    - {peer_id: 12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd, name: north-web-2, weight: 1.0, group: customer-north}
    - {peer_id: 12D3KooWEyoppNCUx8Yx66oV9fJnriXwCcXwDDUA2kj6vnc6iDEp, name: south-shop-1, weight: 1.0, group: customer-south}
```

A group counts once towards `decision.quorum`, and only the strongest of its
verdicts adds to the score. An entry without a group counts on its own, as
does your own node, whose detections still block at once.

[`documentation/examples/fleet/`](../examples/fleet/obie.yaml) is a complete
example of one operator with several customers: a closed mesh, a
[roster](#manage-a-fleet-with-a-roster) with a group per customer
([`roster.yaml`](../examples/fleet/roster.yaml)), `quorum: 2` and
`threshold: 1.5`. With Fail2Ban's confidence of 0.8:

| Who reports | Score | Counts as | Blocked on the other servers |
|-------------|-------|-----------|------------------------------|
| any number of servers of customer-north | 0.8 | 1 | no |
| one server each of customer-north and customer-south | 1.6 | 2 | yes |

`sudo obiectl explain <address>` shows every publisher's group, how each group
counts, and `Block prevented: yes` when an address would be blocked if every
server counted. The [console](console.md#why-an-address-is-or-is-not-blocked)
shows the same, and the audit log records it as `group-limited`. To see what
groups held back:

```sh
sudo grep '"action":"group-limited"' /var/log/obie/audit.jsonl
```

Labels are compared letter by letter, so `North` and `north` are two groups.
They are never sent to peers. If several operators share one list, choose
labels as neutral as the [names](#choose-names).

## Run a closed mesh

`mesh.membership` decides who may take part in the mesh through your node:

| | `open` (default) | `closed` |
|---|---|---|
| Who may connect | any node that reaches the port | the peers you list |
| Whose verdicts your node stores and relays | everybody's | those of the peers you list, and its own |
| Whose verdicts count | those of peers with a weight above 0 | the same |
| Use it when | you federate with other operators, whose peers you do not know, and want to relay their verdicts | one operator runs every node, or nobody else may learn who is attacked |

Listed are the peers in `mesh.bootstrap`, in `trust.publishers` and in the
[roster files](configuration.md#roster). One of them is enough, and the
weight does not matter: list a peer with `weight: 0` to let it in without
counting its verdicts, or with `external: true` to
[count them without letting it in](#exchange-with-other-operators).

```yaml
mesh:
  membership: closed
```

A reload applies it. Peers that are not listed are disconnected at once and
refused right after the handshake that proves their peer ID, before they
receive anything.

Before you close a mesh:

- **List every publisher, not only the peers you connect to.** Verdicts
  travel over several nodes. In a closed mesh, your node drops the verdict
  of a publisher it does not list, even if a listed peer forwards it. The
  peer that forwarded it is not penalised.
- **Close every node.** Each node decides only for itself: a listed peer
  whose own mesh is open passes your verdicts on to anyone.
- **Keep `trust.default_weight: 0`.** Verdicts received before a peer was
  removed stay in the store until they expire, and count with the default
  weight.
- **A stolen key is still a member** until you remove it.
- The firewall still helps: a refused node costs a handshake.

`obie_peers_refused_total` counts refused connections, and
`obie_events_received_total{outcome="unlisted_publisher"}` dropped events.
The log names a refused peer (`connection refused`), at most once every ten
seconds.

## Exchange with other operators

A hub of your fleet can exchange verdicts with other operators without
putting them into your mesh. They form a second group, the
[external peers](../glossary.md#external-peer), and connect to an address of
their own. **Between the two groups nothing passes until you allow it**: no
verdict, and no announcement that there is one.

```yaml
mesh:
  membership: closed              # required
  listen: [/ip4/0.0.0.0/tcp/4001] # your fleet
external:
  listen: [/ip4/0.0.0.0/tcp/4002] # the other operators
  peers:
    - peer_id: 12D3KooWPartner
      name: partner
      weight: 0.5
      addresses: [/dns4/hub.partner.example/tcp/4001] # leave out if they dial you
  export: opted_in # or none (default), or all
  import: true     # default: false
```

Changing `external.listen` needs a restart; everything else is applied by a
reload. The partner needs nothing special: for them, your hub is an ordinary
peer whose address ends in `/tcp/4002`. To count your verdicts, they list the
peer IDs of the **publishers**, not only that of the hub.

**Export** decides whose verdicts leave. With `opted_in`, list each publisher
that agreed, in `trust.publishers` or in the [roster](#manage-a-fleet-with-a-roster)
(if it is in both, both must say so):

```yaml
publishers:
  - {peer_id: 12D3KooWServer, name: web-1, weight: 1, export: true}
```

The hub's own reports follow the same rule: list its own peer ID with
`export: true` to send them.

**Import** decides whether the partners' verdicts come in. They count on the
hub with the weight you gave them, and pass on to your fleet. Import also passes
the partners' verdicts to each other.

A server of the fleet with a closed mesh drops the verdicts of publishers it
does not list. To count the partners' verdicts there, list each of them with
`external: true`, in the roster or in `trust.publishers`:

```yaml
peers:
  - {peer_id: 12D3KooWPartner, name: partner, weight: 0.5, external: true}
```

**Do not leave `external: true` out.** Whoever a server lists without it may
also connect to that server, and then gets the verdicts of every server, with or
without consent. With it, the partner's verdicts count when the hub delivers
them, and its connections are refused. The hub can read the same roster. Update
every node before you use the key: an older `obied` rejects the file.

What to know:

- **It starts now.** Verdicts that the hub had before the export or the consent
  was switched on are not sent. The next report of the same address is.
- **Withdrawals always follow.** Whoever got a verdict gets its withdrawal, also
  after the consent or the export ended. Verdicts that have not left yet are
  held back at once.
- **Withdraw before the consent ends**, if the verdicts shall go as well. Ending
  it only stops new ones; those the partners have count until they expire. If
  the server reports the same address again after that, the new verdict stays
  here, and withdrawing it does not reach the partners' older one.
- **A partner that is offline misses what was sent**, as in any mesh.
- **Close every way out.** The rule holds on this hub. A server that itself
  connects to a partner or lists one without `external: true`, or another hub
  without these settings, sends everything it relays.
- What a partner got, they can [pass on and keep](privacy.md#what-other-nodes-keep).

`sudo obiectl peers` shows external peers with `(external)`. Watch
`obie_external_peers_connected` and
`obie_external_events_total` ([metrics](monitoring.md#metrics)).

## Keep reports to yourself

A node can use the verdicts of others and publish none:

```yaml
mesh:
  publish: false
```

Restart it (`sudo systemctl restart obied`). Its own reports, for example from
Fail2Ban, still count and block on this node, but no peer learns of them, not
even that one exists. `obiectl report` says `It counts on this node only`.
Verdicts of other nodes are still received, relayed and acted on.

What the node published before stays with the peers until it expires. Withdraw
it with `sudo obiectl revoke --all`; withdrawals of what peers have are sent
also while publishing is off. Reports kept back are not sent when you switch
publishing on again; the next report of the address is.

## Manage a fleet with a roster

If a program knows your servers, let it write their list to a file of its
own instead of editing `/etc/obie/obie.yaml`. Name the file once:

```yaml
mesh:
  membership: closed
roster:
  files: [/etc/obie/roster.yaml]
```

Give `addresses` only to the peers that should be dialled, usually a few
hubs that accept connections. Every node dials every address in its list.
The other servers connect to the hubs, and need no address and no open port.
The same file can then go to every node.

Write the file next to the old one, let the user `obie` read it, and rename
it, so that the node never sees half of it. Then check and reload:

```sh
sudo install -o root -g obie -m 0640 new-roster.yaml /etc/obie/roster.yaml.new
sudo mv /etc/obie/roster.yaml.new /etc/obie/roster.yaml
sudo obied --config /etc/obie/obie.yaml --check-config
sudo systemctl reload obied
```

`sudo journalctl -u obied` then shows `configuration reloaded` with the
number of peers read (`roster_peers`), or `configuration reload rejected`
with the file and line at fault; the node then keeps its previous list.

### A server joins

Create its key on the server (start it once, or `sudo -u obie obied
keygen`), read its peer ID with `sudo -u obie obied identity`, and add an
entry. Distribute the roster to the **hubs first**: they admit the server, and until every node
has the new list, nodes with the old one ignore its verdicts. A server that
was refused before retries within five minutes; restarting it connects it
at once.

### A server leaves

Remove its entry and reload every node. Its connections close at once, its
new verdicts are dropped, and those it sent earlier stop counting; blocks
that relied on them are lifted. To withdraw its verdicts on nodes you do not
control too, send [revocations](../glossary.md#revocation) from the server
before you remove it, as described [below](#leave-a-federation).

### A server is rebuilt

If you restore `node.key` from its
[backup](operations.md#back-up-the-node-key), the server keeps its peer ID:
the roster does not change, or only its address. Never run two servers with
one key. Without a backup, the server gets a new peer ID: remove the old
entry and add the new one.

### A key was stolen

The thief can take part under the server's name until you act. In one
change, remove the entry with the old peer ID and add one with the new peer
ID and the same name:

```sh
sudo systemctl stop obied
sudo -u obie obied keygen --force
sudo systemctl start obied
sudo obiectl identity
```

The key has to belong to the user the node runs as, hence `sudo -u obie`.
Then distribute the roster to every node at once, not only to the hubs:
each node trusts the old key until it reloads.

### Choose names

`name` appears in logs, the audit log, the web console and `obiectl` on
every node that gets the file. Use a neutral label such as `node-0017`, and
keep the mapping to customers, host names or projects in your inventory.
Names are never sent to peers, but the file itself is on every server.

## Size a hub

A hub is a node that many servers connect to, such as the few with an address
in the [roster](#manage-a-fleet-with-a-roster) of a fleet. With the defaults, a
node serves a few dozen peers: it makes room at 128, refuses connections at 80
(in an open mesh those of strangers at 60, if it lists peers) on a server with
2 GiB of memory, and passes an event on to 12 peers at once.
Servers that know nobody but their hubs then miss events. On a **hub**, and
only there, set the numbers for the servers you plan. For 1,000:

```yaml
mesh:
  membership: closed
  connections:
    low: 1200
    high: 1500
    max_inbound: 2000
  relay_peers: 2000
roster:
  files: [/etc/obie/roster.yaml]
```

For another size, keep the proportions: `high` half as much again as the
servers you expect, so that rebuilt servers and stale connections fit,
`max_inbound` and `relay_peers` twice as many. The settings need a restart of
the hub (`sudo systemctl restart obied`). The servers keep the defaults.

**What a hub needs** was [measured](performance.md#capacity-of-a-hub) with 100,
500 and 1,000 servers. With 1,000 servers that report 5 bans a second, it was
about 270 MiB of memory besides the verdicts, a third of a fast processor
core and 50 Mbit/s of upstream.
**Give the hub memory for its connections.** The limits that `obied setup`
proposes on a [small server](setup.md#memory-on-a-small-server) leave no room
for so many. `node.memory_limit` must hold 210 MiB, 3.1 KiB for every verdict
of `store.max_indicators` and 0.21 MiB for every connection of
`mesh.connections.high` above 128. With the numbers above and 26,000 verdicts,
that is 577 MiB:

```yaml
node:
  memory_limit: 577MiB
store:
  max_indicators: 26000
```

`obied --check-config` warns when the limit is too small and names one that is
not; `sudo obied self-check` also compares it with the memory of the server:

```text
obied: warning: node.memory_limit 290MiB is too little for store.max_indicators 26000 and 1500 connections (mesh.connections.high), which together need up to 577MiB
```

If the hub should hold fewer verdicts or connections instead, lower
`store.max_indicators` or `mesh.connections`.

**Run two hubs**, with every server connected to both and the hubs to each
other. If one stops, the other delivers. A server that is connected to no hub
receives nothing, and gets nothing later.

**Every event goes to every server.** A hub sends one copy of each event to
each server, so its traffic grows with the number of servers times the events
they report. A server also drops what a hub forwards above
`mesh.rate_limit.peer` (50 events per second, 250 at once). If your fleet
reports more, raise that limit on every node.

**The hub must see the servers' real addresses.** It allows 8 connections
from one address and penalizes peers that share one. Behind a proxy, a load
balancer or a network address translation that hides them, all servers look
like one, and the hub refuses all but a few (`connection refused` in the log,
`obie_peers_refused_total` with `address_limit` or `address_rate`).

- Let the servers reach the hub's port 4001 directly, or forward it without
  replacing the source address. In a container, use the host's network. Check
  with `sudo obiectl peers`: the column ADDRESSES must show different ones.
- If that is not possible, or many servers share one address on their own
  side, set `mesh.connections.per_address` to the most servers behind one
  address. In a mesh that is not closed, this also lets one attacker open as
  many connections.
- Over **IPv6**, a /56 network counts as one address, and a /48 as eight.
  Servers rented from one provider may be neighbors in such a network. Count
  yours and raise the limit, or give the hubs' IPv4 addresses in the roster.

Watch on the hub: `obie_peers_connected`, `obie_peers_refused_total`,
`obie_peers_trimmed_total`, and `obie_gossip_unsent_total`, which grows when
the hub cannot send as fast as events arrive.

## Leave a federation

To **stop trusting** a peer, remove it from `trust.publishers` (or set its
`weight: 0`) and reload. Its verdicts stop counting at once, and blocks
that relied on them are lifted.

To **disconnect**, also remove it from `mesh.bootstrap` and reload. In an
open mesh it can still dial you while port 4001 is open to it, so close the
port too; a [closed mesh](#run-a-closed-mesh) cuts it off with the reload.

To **leave for good**, first withdraw what you published, while you are
still connected, since [revocations](../glossary.md#revocation) sent later
never arrive. Stop what reports attacks first, such as Fail2Ban's action,
or new verdicts follow:

```sh
sudo obiectl revoke --all
```

It returns once every withdrawal was sent to a peer, and lists those that were
not. Then disconnect as above and ask the other operators to remove your peer
ID from their `trust.publishers`. A node that was offline does not learn of the
withdrawal and counts your verdicts until they expire (at most
`decision.max_ttl`, 30 days); [other nodes keep copies](privacy.md#what-other-nodes-keep)
for longer.

To **change your node's identity**, e.g. after a suspected key theft, see
[Operations](operations.md#back-up-the-node-key): a new key is a new
peer ID that every peer has to add again.
