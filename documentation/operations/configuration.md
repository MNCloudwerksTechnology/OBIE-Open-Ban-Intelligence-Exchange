# Configuration reference

`obied` reads one YAML file, `/etc/obie/obie.yaml` by default (`obied
--config <file>` for another). This page lists every key. The annotated
[example configuration](../examples/obie.yaml), which `install.sh` installs
as `/etc/obie/obie.yaml` and `/etc/obie/obie.yaml.example`, spells out the
same keys with their defaults. `obied setup` replaces it with a short file
that sets only the keys its questions cover
([Set up and check a node](setup.md)).

A test (`TestConfigurationReferenceDocumentsEveryKey` in
`internal/config`) keeps this page honest: every key of the configuration
has a row here, every row names a real key, and every default below is
parsed and compared with the built-in default.

## Rules for every key

- **Every key is optional.** An omitted key takes its default; an empty
  file configures the same node as the example.
- **Mistakes are errors.** Unknown keys, values of the wrong type and
  invalid values stop `obied` from starting. The error names the key path,
  e.g. `trust.publishers[1].weight`. Check a file before you use it:

  ```sh
  sudo obied --config /etc/obie/obie.yaml --check-config
  ```

- **Reload or restart.** `sudo systemctl reload obied` applies the keys
  marked *reload* and returns once they are in effect, also in the firewall.
  Keys marked *restart* need `sudo systemctl restart obied`. An invalid file,
  roster file or allow-list file is rejected: the running configuration is
  kept, and the command fails. `sudo obiectl reload` does the same and prints
  what changed, what waits for a restart, or every problem, for a script
  with `--json` ([Automation](automation.md)). SIGHUP reloads as
  well, but the outcome is only in the log.
- **See what runs.** The [web console](console.md#the-configuration-view)
  shows the configuration the node runs with, every key marked *Default*
  where the file does not set it, when it was loaded, whether the last
  reload succeeded, and which changes in the file on disk wait for a reload
  or a restart.
- **Durations** are Go durations (`10s`, `90m`, `36h`) or whole days
  (`7d`).
- **Paths** must be absolute.

## node

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `node.state_dir` | `/var/lib/obie` | restart | Directory of the persistent state: the identity key `node.key`, the event store `db/`, the protected addresses last seen (`addresses.json`, for the [boot step](install.md#the-boot-step)), the last known addresses of the [allow-list](#host-names) (`allowlist.json`), the state of the [emergency stop](stop-blocking.md) and the format marker `FORMAT`. Created with mode 0700. Back it up (see [Operations](operations.md#back-up-the-node-key)). |
| `node.mode` | `observe` | reload | `observe`: decide, log and show decisions, block nothing. `enforce`: also apply the blocks with `enforce.backend`. Switching back to `observe` removes every block. An [emergency stop or a trial](stop-blocking.md) takes precedence until it ends. |
| `node.shutdown_timeout` | `10s` | restart | Longest time a graceful shutdown may take before `obied` stops waiting for its subsystems and exits non-zero. Must be greater than 0. |
| `node.retention` | `none` | restart | The most time the node keeps an address, e.g. `62d`; from `1h` to `3650d`. `none` sets no limit: every store then keeps what its own setting says, and the audit log is yours to rotate. The limit covers [every store of addresses](privacy.md#what-the-node-stores): a verdict or withdrawal counts from when it was issued, an ended block and an expired override from their end, an audit record from its time. Overrides in effect and the allow-list stay. The node reports no address for longer than the limit either, whatever `decision.default_ttl` and `decision.max_ttl` say. With a limit the node [rotates the audit log](monitoring.md#rotation) itself. A restart applies a shorter limit to what is stored already. `store.ended_retention` can only shorten this: to [sum up](monitoring.md#what-the-blocks-did) any whole month, set both to `62d` or more. See [Privacy](privacy.md). |
| `node.memory_limit` | `none` | restart | The memory the node stays within, e.g. `290MiB` or `1GiB`; at least `210MiB`. `none` sets no limit. The limit makes the node collect garbage sooner; what it has to hold is bounded by `store.max_indicators`, so set the two together: a limit that is too small for that many verdicts costs processor time and is exceeded. `obied setup` proposes fitting values on a [small server](setup.md#memory-on-a-small-server), and `obied self-check` warns when they do not fit. A [hub](federation.md#size-a-hub) needs more for its connections; `obied --check-config` and the self-check warn when the limit is too small for them. |

## admin

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `admin.socket` | `/run/obie/obie.sock` | restart | Unix socket of the local admin API that `obiectl` talks to (`obiectl --socket`). Its directory must exist. |
| `admin.socket_group` | `obie` | restart | Group that owns the socket; root, the user `obied` runs as and members of this group may use `obiectl`. Under the shipped systemd unit it must equal the unit's `Group=` (see [install.md](install.md#the-service-sandbox)). Must not be empty. |
| `admin.read_only_group` | `""` | restart | Group whose members may read through the admin socket, for example a monitoring agent: every call that changes something, and the one that shows the web console's token, answers 403. Root, `obied`'s user and members of `admin.socket_group` keep all rights, also if they are in both groups. Empty: nobody has read-only access. Must differ from `admin.socket_group`; needs Linux. See [Automation](automation.md#read-only-access). |

## mesh

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `mesh.listen` | `[/ip4/0.0.0.0/tcp/4001, /ip4/0.0.0.0/udp/4001/quic-v1, /ip6/::/tcp/4001, /ip6/::/udp/4001/quic-v1]` | restart | libp2p multiaddrs to listen on (TCP and QUIC on port 4001). They must not contain `/p2p/<peer-id>`. Open these ports in your firewall for the peers you federate with. |
| `mesh.bootstrap` | `[]` | reload | Peers to connect to and keep connected. A reload dials added peers at once, closes the connections it opened to removed ones, and leaves every other connection alone. Each is a transport address ending in the peer's ID, e.g. `/dns4/obie.example.org/tcp/4001/p2p/12D3KooW…`. Only the addresses named here are never blocked (a DNS name: those it resolves to at start and at every reload; if it does not resolve, the last known ones, and the node tries again every 30 seconds), not the peer's other ones: if you name its IPv4 address, add its IPv6 address to `allowlist.cidrs`. See [Federation](federation.md). |
| `mesh.membership` | `open` | reload | `open`: any node that reaches this one may connect; it receives every event, and its own are stored and relayed, but count only if you trust it. `closed`: only listed peers may connect, and only events signed by a listed peer (or this node) are stored and relayed. Listed are the peers in `mesh.bootstrap`, `trust.publishers` and the [roster files](#roster), also with weight 0, except publishers with `external: true`. See [Closed mesh](federation.md#run-a-closed-mesh). |
| `mesh.rate_limit.publisher.events_per_second` | `10` | restart | Events accepted per second, on average, that were signed by one publisher. Greater than 0. |
| `mesh.rate_limit.publisher.burst` | `50` | restart | Events one publisher may send at once. At least 1. |
| `mesh.rate_limit.peer.events_per_second` | `50` | restart | Events accepted per second, on average, that one directly connected peer forwards (for every publisher together). Keep it well above the publisher limit. Greater than 0. |
| `mesh.rate_limit.peer.burst` | `250` | restart | Events one connected peer may forward at once. At least 1. |
| `mesh.connections.low` | `32` | restart | Peers without an entry in the configuration that stay connected when the node makes room. From 1 to 100000 and less than `mesh.connections.high`. |
| `mesh.connections.high` | `128` | restart | Connected peers at which the node makes room: within ten seconds it disconnects peers that neither this file nor a roster file names, until `mesh.connections.low` of those are left. A peer connected for less than a minute is spared, and so is one the node exchanges every event with, unless `mesh.relay_peers` is above its default. Named peers are never disconnected, so with more of them than this the node simply stays above the mark. Counted in `obie_peers_trimmed_total`. On a server with less than 8 GiB, `max_inbound` is lower than the default and comes first. From 1 to 100000. |
| `mesh.connections.max_inbound` | `0` | restart | Most connections other nodes may open to this one; further ones are refused and counted in `obie_peers_refused_total{reason="connection_limit"}`. `0` derives it from the memory of the server: 64, plus 8 for each GiB (80 at 2 GiB, 128 at 8 GiB), but not less than a `mesh.connections.high` above its default. A container's memory limit is not seen, so set a number there. Otherwise at least `mesh.connections.high`, at most 100000. The limits for streams, open files and memory inside libp2p follow it. In an open mesh that lists peers, a quarter is kept for these: beyond the rest, strangers are refused (`kept_for_listed`), and a listed peer takes the place of one ([ADR 0058](../adr/0058-room-for-listed-peers.md)). |
| `mesh.connections.per_address` | `8` | restart | Most connections from one IPv4 address or one IPv6 /56 network, and eight times as many from one IPv6 /48; twice as many may be opened at once, and one more every five seconds for each eight. Beyond it connections are refused (`address_limit`, `address_rate`). Raise it if the node sees many peers under one address; see [Size a hub](federation.md#size-a-hub). From 1 to 100000. |
| `mesh.relay_peers` | `12` | restart | Most peers the node passes every event on to at once. The peers beyond it are only told that there is an event and may ask for it; some are never told. On a node that is the only neighbor of many servers, set it to at least their number; see [Size a hub](federation.md#size-a-hub). Each such peer costs one copy of every event. From 12 to 100000. |
| `mesh.publish` | `true` | restart | `false`: this node's own reports count and block on this node only, and no peer learns of them. It still receives, relays and acts on the events of others. A withdrawal of a verdict that peers already have is still sent. See [Keep reports to yourself](federation.md#keep-reports-to-yourself). |
| `mesh.send_limit.events_per_second` | `8` | restart | Events this node sends per second, on average: its reports and withdrawals. More of them wait [on disk](monitoring.md#events-waiting-to-be-sent), withdrawals first. Peers ignore for good what exceeds their `mesh.rate_limit.publisher`, so raise this only after that limit was raised on every peer. The node never sends faster than 80 % of its own `mesh.rate_limit.publisher.events_per_second`. Greater than 0. |
| `mesh.send_limit.burst` | `16` | restart | Events this node sends at once, at most half its own `mesh.rate_limit.publisher.burst`. At least 1. |
| `mesh.trace_path` | `""` | restart | Per-event trace for simulations and short diagnostics; empty (the default) switches it off. An absolute file path in an existing directory: the node appends one JSON line for every copy of an event it receives and every event it publishes — its peer ID (`node`), the event ID (`event`), the peer that forwarded it (`from`; the node itself for its own), when (`at`, to the nanosecond) and what became of it (`outcome`: `published`, a validation outcome such as `accepted` or `duplicate`, or a reason GossipSub dropped it such as `queue_full`). Joined across nodes, the files show the hops and path each event took ([ADR 0032](../adr/0032-gossip-instrumentation-and-attribution.md)). About 230 bytes per copy; the node never rotates or reads the file. It names peers, not addresses. |

Events beyond a rate limit are dropped and not relayed, and counted as
`obie_events_received_total{outcome="rate_limited"}`. The peer that
forwarded them is not penalised. An event counts against both limits only
if both admit it.

## external

A second group of peers next to the mesh, for nodes of other operators. How
to use it: [Exchange with other operators](federation.md#exchange-with-other-operators).

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `external.listen` | `[]` | restart | Addresses the node listens on for its external peers, like `mesh.listen` but other ones, e.g. `[/ip4/0.0.0.0/tcp/4002]`. Empty: the node has no external group. Needs `mesh.membership: closed`. The limits below `mesh.rate_limit` and `mesh.connections` hold for this group too, on its own count. |
| `external.peers` | `[]` | reload | The external peers, each `{peer_id, name, weight, group, addresses}` with the meaning they have in a [roster file](#roster); `peer_id`, `name` and `weight` are required. Only they are admitted to `external.listen`, and only events they signed are taken in. None of them is admitted to the mesh, whatever `trust.publishers` or a roster file says; a name, weight and group given there apply. Naming one in `mesh.bootstrap` is an error. |
| `external.export` | `none` | reload | Whose events go to the external peers. `none`: nobody's. `opted_in`: those of publishers listed with `export: true` in `trust.publishers` or a roster file. `all`: those of every publisher of the mesh. This node's own reports follow the same rule, so list its own peer ID to export them. The withdrawal of a verdict that went out always follows, whatever is set later. |
| `external.import` | `false` | reload | `true`: events signed by the external peers are stored, count with their weight, and are passed on to the mesh. `false`: they are ignored, except the withdrawal of a verdict taken in before. |

## store

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `store.max_indicators` | `1000000` | restart | Most verdicts the event store holds, one per publisher and indicator, so a flood of unique indicators — even from a trusted peer — cannot fill the disk. When the store is full, a verdict that matters less to this node makes room (counted in `obie_store_evictions_total`), else the new one is refused: first those of publishers without a trust weight of their own, which never replace a trusted one; then trusted ones on addresses that too few agree on to block them. An address that enough trusted publishers agree on stays blocked until its verdicts expire, so new ones may have to wait ([ADR 0054](../adr/0054-what-a-full-store-keeps.md)); `obie_store_trusted_losses_total` tells when trusted verdicts are lost. This node's own verdicts are never evicted or refused, so only they can exceed the limit. Each verdict takes about 0.7 KiB of disk and 3 KiB of memory: at the default, about 0.6 GiB of disk and 2.5 GiB of memory, 3.6 GiB at the peak ([measured](performance.md#resource-usage-of-one-node)). The store also keeps verdicts that were revoked or expired for `store.ended_retention`: of other publishers at most a tenth of `store.max_indicators` (at least 1,000) revoked ones and as many expired ones, and all of this node's own. A [revocation](../glossary.md#revocation) of a verdict the node has not seen is kept, in case the verdict still arrives, within the same number: one share for all publishers without a trust weight of their own together, one for each trusted publisher, and no limit for this node's own. Such strangers therefore cannot fill the disk or take a trusted publisher's room; the limit takes about 50 MiB per share at the default. At least 1. See [Monitoring](monitoring.md). |
| `store.ended_retention` | `30d` | restart | How long a verdict is kept after it was revoked or expired, counted from its expiry, so that the blocks it caused can still be traced back to it, and how long an ended block counts in [`obiectl summary`](monitoring.md#what-the-blocks-did): the console's [verdicts view](console.md#the-verdicts-view) shows it, and the audit log's `obie.contributors` name it. Each ended verdict takes about 1 KiB of disk. Other publishers' ended verdicts stay within the cap above, at most about 200 MiB at the default `store.max_indicators`, whatever the retention; a longer retention only fills that cap sooner — at the defaults, once more than about 3,300 verdicts a day end in one state. Once it is full, newer ones are not kept until older ones are forgotten (the store logs a warning), so the verdicts view then shows the ones that ended first rather than the latest; the audit log's `obie.contributors` name them either way. This node's own are never capped: a node that reports 1,000 verdicts a day keeps about 30,000 of them at the default, about 30 MiB (1 MiB with `1d`). Entries written with an earlier retention keep theirs. `node.retention` ends it earlier if that is shorter. From `1h` to `365d`. |

## roster

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `roster.files` | `[]` | reload | Absolute paths of files that list peers: their peer ID, name, trust weight and, optionally, addresses. Read at start and on every reload. |

A roster file is for a list of peers that a program writes, or that several
nodes share. It adds to what this file says:

```yaml
peers:
  - peer_id: 12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf
    name: node-0017
    weight: 0.8
    group: customer-a
  - peer_id: 12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd
    name: hub-1
    weight: 0
    addresses:
      - /dns4/hub-1.example.org/tcp/4001
...
```

- `peer_id`, `name` and `weight` mean the same as in `trust.publishers` and
  are required. A weight of 0 admits a peer to a closed mesh without
  trusting it.
- `group` is optional: peers with the same group
  [count once](federation.md#count-customers-not-servers) in a decision.
- `export: true` says that the publisher agreed that its events go to the
  external peers, if [`external.export`](#external) is `opted_in`. If
  `trust.publishers` lists it too, both must say so.
- `external: true` says that the publisher is a node of somebody else whose
  events a hub delivers, as in [Exchange with other
  operators](federation.md#exchange-with-other-operators). Its verdicts count,
  but it may not connect to this node, and the node never dials it. It needs
  `mesh.membership: closed`, no `addresses` and no `export`. If
  `trust.publishers` lists the publisher too, one of them saying so is enough.
- `addresses` are where this node dials the peer, like `mesh.bootstrap`, and
  are never blocked. `/p2p/<peer-id>` at the end may be left out. Without
  addresses the node does not dial the peer; the peer connects to this node.
- **The file ends with a line `...`** (YAML's end-of-document marker;
  comments and blank lines may follow). A file without it is rejected,
  because a list cut off between two entries would otherwise remove every
  peer after the cut. An intentionally empty list is `peers: []`.
- **This file wins.** For a peer that `trust.publishers` lists too, the name
  and weight given there apply, and its group if one is given there, else
  the roster's; addresses from both add up. Removing a
  peer from the roster does not remove what this file says about it.
- **A peer may be listed once** in all roster files together; a second entry
  is an error.
- **All or nothing.** A file that is missing, unreadable, cut off or has any
  mistake rejects the reload: the previous roster stays active as a whole,
  and the log says which file and line is wrong. At start, `obied` refuses
  to run, as with a mistake in this file.
- The entry of the node itself is ignored, so every node can use the same
  file.

How to keep a roster while servers come and go:
[Manage a fleet with a roster](federation.md#manage-a-fleet-with-a-roster).

## trust

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `trust.publishers` | `[]` | reload | The publishers whose verdicts count, each `{peer_id, name, weight, group, export, external}`: `peer_id` is the publisher's peer ID (unique in the list), `name` a label for you (not empty), `weight` between 0 (ignored) and 1 (fully trusted). These three are required. `group` is optional: publishers with the same group [count once](federation.md#count-customers-not-servers). At most 64 bytes, without blanks at its ends; capitals matter. `export` is optional: `true` if the publisher agreed to [`external.export`](#external). `external` is optional: `true` counts the publisher without letting it connect, as in a [roster file](#roster). |
| `trust.default_weight` | `0` | reload | Weight of publishers not listed in `trust.publishers`, 0 to 1. Keep 0: any stranger can create keys. |
| `trust.local_weight` | `1.0` | reload | Weight of this node's own verdicts, 0 to 1. 0 means the node's own reports only count for its peers. |

## decision

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `decision.threshold` | `1.8` | reload | An address is blocked when its score reaches this value. The score is the sum of weight × confidence over the latest active verdict of each distinct publisher, where only `ban` verdicts count, and of a group only the strongest. Greater than 0. |
| `decision.quorum` | `2` | reload | …and at least this many distinct publishers with a weight above 0 reported it; a group counts once. At least 1. |
| `decision.local_autoblock` | `true` | reload | `true`: this node's own `ban` verdicts block without threshold and quorum, so a local detection protects this host at once (only while `trust.local_weight` > 0). |
| `decision.max_ttl` | `30d` | reload | Longest a block may last from the moment it is decided, whatever the verdicts request. Also caps the TTL of the verdicts this node reports (`obiectl report`, Fail2Ban); that cap only changes on a restart. Greater than 0. |
| `decision.default_ttl` | `7d` | restart | TTL of the verdicts this node reports without one: `obiectl report` without `--ttl`, permanent Fail2Ban bans. A reload does not apply it, and logs a change as needing a restart. Greater than 0 and at most `decision.max_ttl`. |

`watch` verdicts are shown by `obiectl explain` but never count. The
allow-list always wins over the score. How to choose these values for a
federation is described in [Federation](federation.md#choose-trust-weights-and-quorum).

## allowlist

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `allowlist.cidrs` | `[]` | reload | Networks never blocked, in CIDR notation without host bits, e.g. `[192.0.2.0/24, 2001:db8::/32]`. Add your management networks, monitoring, DNS resolvers, upstream gateways and this node's public address if it is not on an interface (NAT). The node also refuses to report these networks to its peers. |
| `allowlist.files` | `[]` | reload | Absolute paths of files with one address or CIDR range per line (blank lines and `#` comments allowed). Re-read on every reload; a missing file or invalid line stops `obied` from starting, and a reload with one is rejected. Like `allowlist.cidrs`, these entries are never reported to your peers. |
| `allowlist.hosts` | `[]` | reload | Host names whose current addresses are never blocked, each `{name, host}`: `name` is a label for you, `host` the DNS name, e.g. `[{name: Office, host: office.example.org}]`. For addresses that change, such as an office line with dynamic DNS. See [host names](#host-names). |
| `allowlist.sets` | `[]` | reload | Absolute paths of provider sets: files with the networks of one provider, such as a CDN or a payment service, their source and their date. See [provider sets](#provider-sets). |
| `allowlist.refresh_interval` | `5m` | reload | How often the node resolves `allowlist.hosts` and reads `allowlist.sets` again, without a restart or reload. At least `30s`. |

Always allowed, whatever the configuration: loopback, private (RFC 1918),
CGNAT (100.64.0.0/10), link-local, ULA (fc00::/7), multicast, unspecified
and documentation ranges, every address of this server's network interfaces
and those in `mesh.listen`, and the addresses named in
`mesh.bootstrap` and in roster files.
`obiectl allow` beats everything; `obiectl block` beats the entries above
but never the built-in, own or bootstrap addresses.

- **An address the server gets later** is protected once you reload the node
  (`sudo systemctl reload obied`) or restart it: the node reads the interface
  addresses and resolves the names only then.
- **A peer's other addresses are not protected**, such as the IPv6 address of
  a peer you named by its IPv4 address, or one it uses for other services.
  The node does not take them from the peer, because a peer could then
  choose what you never block. Add them to `allowlist.cidrs`.

Whatever source allows an address, it is neither blocked nor reported to
your peers, and that follows every reload and refresh. A report the node
made before stays with your peers until it expires or you
[revoke it](../guides/unblock-an-address.md). Fail2Ban keeps its
own bans, though: an address it must not ban on this host belongs in its
`ignoreip`, too ([Fail2Ban guide](../guides/fail2ban.md)).

### Host names

```yaml
allowlist:
  hosts:
    - name: Office
      host: office.example.org
```

- **A new address is protected within `allowlist.refresh_interval`**, five
  minutes by default, plus the time your resolver keeps the old answer (the
  TTL of the DNS record). Existing blocks of it are removed at the same time.
- **An address stays protected for an hour** after the name last resolved to
  it, because names of large services answer with different addresses each
  time. A restart begins that hour anew.
- **If the name does not resolve**, or only to `0.0.0.0` or a loopback
  address, as some filtering resolvers answer, the last known addresses stay protected
  for as long as that lasts, also across a restart: the node keeps them in
  `allowlist.json` in `node.state_dir`. It warns in the log, in the console
  and in `obied self-check`, and tries again every 30 seconds. A name that
  has never resolved protects nothing yet.
- Whoever controls the DNS name decides which addresses this node never
  blocks. Use names you or a provider you trust control.

### Provider sets

```yaml
# /etc/obie/sets/example-cdn.yaml
name: Example CDN
source: https://cdn.example.com/ips
updated: 2026-12-24
max_age: 30d
cidrs:
  - 192.0.2.0/24
  - 2001:db8:100::/40
...
```

| Key | Meaning |
|-----|---------|
| `name` | The provider, as explanations and the console show it. Required. |
| `source` | Where the list was taken from, usually the page or URL where the provider publishes it. The node shows it and never fetches it. Required. |
| `updated` | When the list was last taken from its source or compared with it: a date or an RFC 3339 time. Required. |
| `max_age` | How long after `updated` the list counts as current. Default `30d`. |
| `cidrs` | Addresses and networks without host bits, at least 1 and at most 20,000; none wider than `/8` (IPv4) or `/16` (IPv6). Required. |

- **The node fetches no lists.** You, or a program you run, write the file:
  write a new one next to it and rename it, so that the node never reads half
  of one. The node reads it again every `allowlist.refresh_interval`.
- **The file ends with a line `...`**, like a [roster file](#roster), so that
  one cut off while it was copied is noticed.
- **A set never ends protection by accident.** If the file is missing, cut
  off or has a mistake, the networks last read from it stay protected, also
  across a restart, and the node warns. If the list is older than `max_age`,
  its networks stay protected, too, and the node warns. To end the
  protection, remove the path from `allowlist.sets` and reload.
- **Where you see it.** `obiectl explain` and the console name the set, its
  source and its age for an address it protects; the
  [allow-list view](console.md#the-allow-list-view) lists all sets. Warnings are
  in the log, in the console, in `obied self-check` and in the metric
  [`obie_allowlist_sets`](monitoring.md).
- **Large sets take memory:** about 6 MiB for one of 20,000 networks.
- **Protect what you need, not more.** An attacker who sends traffic through
  a provider on the list is not blocked either.

## enforce

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `enforce.backend` | `dryrun` | restart | Used only in `node.mode: enforce`. `dryrun` keeps the blocks in memory and logs every change, blocking nothing. `nftables` drops blocked sources through the table `inet obie` (Linux, needs `CAP_NET_ADMIN`); see the [nftables guide](../guides/nftables.md). |
| `enforce.max_entries` | `100000` | restart | Most addresses and ranges blocked at once. Beyond it the blocks with the lowest score are left out, logged and counted in `obie_enforcer_skipped_total{reason="max_entries"}`. At least 1. |
| `enforce.reconcile_interval` | `10s` | restart | How often the backend is compared with the decisions and corrected, besides right after every change; also the longest retry delay after a failed apply. Greater than 0. |
| `enforce.nftables.forward` | `false` | restart | Also drop blocked sources in a `forward` chain (routers, container hosts), not only in `input`. Needed wherever containers publish ports: with `false`, blocked addresses still reach those ([why](../guides/nftables.md#containers-and-published-ports)). `obied setup` sets it on such a server, and `obied self-check` warns when it is missing. |
| `enforce.nftables.teardown_on_stop` | `false` | restart | Remove the table `inet obie` when the systemd unit stops (`ExecStopPost` runs `obied teardown-firewall --on-stop`). The value the node was started with decides, whatever the file says when it stops. `false` keeps the blocks across restarts until they expire. |

## metrics

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `metrics.listen` | `127.0.0.1:9464` | restart | `ip:port` of `/metrics` (Prometheus, namespace `obie_`), `/healthz` and `/readyz`. Use an IP address, not a host name; `:9464` listens on every interface. See [Monitoring](monitoring.md). |

## console

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `console.enabled` | `false` | reload | Serve the local web console, a view of the node for its operator. Off by default; a reload starts or stops it without touching anything else. Sign in with the token `obiectl console` shows. |
| `console.listen` | `127.0.0.1:9465` | reload | Loopback `ip:port` of the console: `127.0.0.1` (or another `127.0.0.0/8` address) or `::1`. Any other address — a host name, `localhost`, `0.0.0.0`, an empty host, an interface address — is refused, because it would expose the console to the network. From another machine, forward the port over SSH: `ssh -L 9465:127.0.0.1:9465 <this host>`. A reload moves the console to the new address. |
| `console.actions` | `true` | reload | Let the console carry out what `obiectl allow`, `block`, `unoverride`, `report` and `revoke` do — each after a confirmation that says what will happen, under the same rules, and recorded in the audit log with `obie.origin: console`. `false` makes the console strictly read-only: it shows no action and refuses them. It adds no right: whoever may sign in may run `obiectl` too. See [Act from the console](console.md#act-from-the-console). |

The console admits only root, the user `obied` runs as and members of
`admin.socket_group`, and only with the token; its security model is
[ADR 0019](../adr/0019-local-web-console.md). If it cannot start, for
example because its port is taken, the node runs without it and logs why.
How to sign in and reach it from another machine: [Web console](console.md).

## audit

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `audit.path` | `""` | restart | JSON-lines audit log of every decision change, peer connection, reload and mode change with ECS field names; empty disables it. An absolute file path in an existing directory, e.g. `/var/log/obie/audit.jsonl` (the unit creates `/var/log/obie`). Every reload reopens the file, for logrotate; with `node.retention` the node rotates it itself. The console's [activity timeline](console.md#the-activity-timeline) reads it back; without it, the timeline shows only the last 10,000 entries since `obied` started. See [Monitoring](monitoring.md#audit-log). |

## log

| Key | Default | Applied on | Meaning |
|-----|---------|------------|---------|
| `log.level` | `info` | restart | Minimum level of the JSON logs on stderr (the journal under systemd): `debug`, `info`, `warn` or `error`. |
