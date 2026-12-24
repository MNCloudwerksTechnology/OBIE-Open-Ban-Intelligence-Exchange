# Changelog

All notable changes to OBIE are recorded in this file. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and OBIE uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **Exchange with other operators, by consent.** A hub can keep the nodes of
  other operators in a group of their own (`external.listen`,
  `external.peers`). Between it and your fleet nothing passes until you allow
  it: `external.export: opted_in` sends the verdicts of the publishers marked
  `export: true`, `external.import` takes theirs in. A withdrawal follows every
  verdict that went out, also after the consent ended
  ([guide](documentation/operations/federation.md#exchange-with-other-operators),
  [ADR 0056](documentation/adr/0056-external-peers-and-consent.md)).
- **Count a partner without letting it connect.** `external: true` in a roster or
  `trust.publishers` entry counts the publisher's verdicts, and refuses its
  connections. If your servers list a partner to import its verdicts, add it:
  without it the partner may connect to them and receives everything
  ([ADR 0057](documentation/adr/0057-publishers-that-may-not-connect.md)).
  Update every node before you use the key.
- **Test cases and a network check for other implementations.** Data files say
  what a receiver does with replaced, withdrawn, expired and broken events
  ([test cases](documentation/spec/test-cases/README.md)), and `make
  interop-check` checks topic, message ID and relaying of any program over the
  network ([how to use it](test/interop/README.md)). The release procedure
  includes a cross-test with another implementation, without which a release is
  not signed. Release notes say which protocol versions are sent and accepted.
- **Names of services and reasons.** The
  [specification](documentation/spec/obie-0.1.md#43-names-of-services-and-reasons)
  lists them with their meaning, and `any` for no single service. Unknown names
  are accepted as before.
- **Keep reports to yourself.** With `mesh.publish: false` a node's own reports
  block on it alone, and no peer learns of them
  ([guide](documentation/operations/federation.md#keep-reports-to-yourself)).
- **A warning when a hub has too little memory.** `obied --check-config` and
  `obied self-check` say if `node.memory_limit` is too small for the configured
  connections and verdicts, and name values that fit
  ([Size a hub](documentation/operations/federation.md#size-a-hub)).
- **Nothing you withdraw gets lost in a burst.** The node sends its own
  events no faster than peers accept them, 8 a second by default
  (`mesh.send_limit`), withdrawals before reports. What waits is on disk and
  survives a restart; `obiectl status`, `GET /v1/outgoing` and
  `obie_store_waiting_events` say how much that is. Until now peers ignored
  part of a large burst for good and kept verdicts that had been withdrawn
  ([ADR 0050](documentation/adr/0050-paced-persistent-sending.md)).
- **One limit for how long addresses stay.** `node.retention` limits the age
  of every stored address: verdicts, withdrawals, ended verdicts and blocks,
  expired overrides and the audit log, which the node then rotates itself. The
  default `none` keeps everything as before
  ([ADR 0051](documentation/adr/0051-retention-limit-and-erasure.md)).
- **Erase an address.** `obiectl erase <address>` withdraws this node's verdict
  and removes the address from the database, the firewall and the audit log. It
  prints what was removed and records the erasure without the address. It ends
  also while an attack fills the audit log.
- **A clean exit.** `obiectl revoke --all` withdraws everything the node
  published, waits until it was sent and lists what was not.
- **[Privacy page](documentation/operations/privacy.md).** Every place that
  stores addresses, with its purpose, duration and recipients, and what other
  nodes keep.
- **Emergency stop.** `obiectl stop-blocking` removes every block within
  seconds and keeps the node from blocking until
  `obiectl release-blocking` or an optional time limit; restarts, reboots
  and reloads do not end it, and it works with an invalid configuration and
  without a running node. The file `stop-blocking` in the state directory
  does the same. The node goes on receiving and deciding meanwhile
  ([Stop blocking](documentation/operations/stop-blocking.md)).
- **Blocking on trial.** `obiectl try-blocking --for 10m` blocks for a
  limited time. Unless `obiectl confirm-blocking` follows, the blocks end by
  themselves, also if the node crashes or the server reboots, so a block of
  your own address cannot lock you out for good.
- Status, web console, audit log and the metrics `obie_blocking_state` and
  `obie_blocking_last_change_timestamp_seconds` show stops, trials,
  confirmations and releases. `mode` in the status and `obie_node_mode` are
  the mode in effect.
- `obied self-check` without an SSH session warns if no address you manage
  the server from is on the allow-list.
- **Ports published by containers.** `obied setup` finds the ports that
  containers publish and proposes to protect them
  (`enforce.nftables.forward`); with `--non-interactive` it does so on its
  own and says so (`--protect-published yes|no|auto`). In enforce mode
  `obied self-check` warns when a blocked address still reaches such ports
  and names the setting. The default of the setting is unchanged, and so is
  every existing configuration: after an upgrade, run
  `sudo obied self-check` and switch it on where it warns. `make
  docker-check` proves the protection with real Docker
  ([guide](documentation/guides/nftables.md#containers-and-published-ports)).
- **Closed mesh.** `mesh.membership: closed` admits only the listed peers and
  stores and relays only their events; `obie_peers_refused_total` counts
  refused connections. `open` stays the default
  ([ADR 0038](documentation/adr/0038-closed-mesh-and-roster-files.md)).
- **Roster files.** `roster.files` lists peers with name, trust weight and
  addresses in files of their own; an incomplete or invalid file rejects the
  reload as a whole.
- **Host names on the allow-list.** `allowlist.hosts` protects the current
  addresses of host names, such as an office with dynamic DNS, and follows a
  change within `allowlist.refresh_interval` (5 minutes) without a reload. If
  a name does not resolve, its last known addresses stay protected, also
  across a restart
  ([ADR 0046](documentation/adr/0046-hosts-and-provider-sets-in-the-allow-list.md)).
- **Provider sets.** `allowlist.sets` protects the networks of a CDN, a
  payment service or another provider from a file that names the provider,
  its source and its date. `obiectl explain` and the web console show them. A
  stale or unreadable set is warned about and stays protected
  ([format](documentation/operations/configuration.md#provider-sets)).
- **Limits for small servers.** On a server with little memory `obied setup`
  proposes limits that keep the node below 40 % of it (`node.memory_limit`,
  `store.max_indicators`, `enforce.max_entries`; `--memory-limit`), and
  `obied self-check` warns when the configured limits do not fit. Existing
  configurations are unchanged; run the self-check after an upgrade
  ([measurements](documentation/operations/performance.md#on-a-server-with-1-or-2-gb)).
- **`obiectl reload`** reloads the configuration and prints which settings
  changed, which need a restart, or every problem of a rejected file.

- **Groups.** A trust or roster entry takes an optional `group`. However many
  publishers of a group report an address, they count once towards the quorum,
  with their strongest verdict. `obiectl explain`, the console and the audit
  log (`group-limited`) show when that prevented a block
  ([ADR 0043](documentation/adr/0043-publisher-groups.md)).

- **Hubs for large fleets.** `mesh.connections` sets how many peers a node
  keeps and accepts, also per address, and `mesh.relay_peers` how many get
  every event at once; before, both were fixed at a few dozen
  ([Size a hub](documentation/operations/federation.md#size-a-hub),
  [ADR 0055](documentation/adr/0055-hub-capacity.md)). The defaults are
  unchanged. `obie_peers_refused_total` counts refusals by every limit;
  `obie_peers_trimmed_total` and `obie_gossip_unsent_total` are new.

- **What the blocks did.** With the nftables backend, the node counts the
  packets each block drops, across restarts and replaced blocks, and remembers
  whether it or another node reported the address first. `obiectl enforced`,
  `obiectl explain`, the console and `obie_enforcer_dropped_packets_total` show
  it; `obiectl summary` sums up a period without naming anyone
  ([ADR 0044](documentation/adr/0044-counting-what-blocks-drop.md)).
- **A stable interface for programs.** The calls of the admin API are now
  stable and described for machines
  (`documentation/spec/admin-api-1.openapi.json`). `obiectl reload --json` and
  the call behind it answer with what applies, what waits for a restart and a
  digest of the configuration, or with every problem of the configuration,
  roster and allow-list files. The status has that digest, when the
  configuration was loaded, the last rejected reload and the settings that
  wait for a restart; `obie_config_last_reload_success` and
  `obie_config_last_reload_timestamp_seconds` show the last reload
  ([Automation](documentation/operations/automation.md),
  [ADR 0048](documentation/adr/0048-stable-admin-api-and-read-only-access.md)).
- **Read-only access.** Members of the optional `admin.read_only_group` can
  read everything through the admin socket but the web console's token, and
  change nothing. The rights of `admin.socket_group` are unchanged.

- **Attacks on WordPress behind Caddy.** The release brings Fail2Ban filters
  and jails for password guessing (`obie-caddy-login`, `obie-caddy-xmlrpc`)
  and vulnerability scans (`obie-caddy-scan`), each with a reason and MITRE
  ID of its own. `install.sh` installs them switched off. They do not count
  requests of a proxy that Caddy does not trust, and `obied self-check` names
  that proxy, or a log the jails cannot read
  ([guide](documentation/guides/web-attacks.md),
  [ADR 0049](documentation/adr/0049-web-jails-and-client-addresses.md)).

- **Signed releases, once the release key is published.** The release workflow
  then leaves a draft and does not move the image's tag `latest`. The
  maintainer signs the checksums and the image for each platform outside CI,
  after building the release again and comparing. Until there is a key, a
  release is published as before and says that it is not signed
  ([check a release](documentation/operations/verify.md),
  [ADR 0052](documentation/adr/0052-releases-signed-outside-ci.md)).
- The text of a release names the image's digest, and the image carries a list
  of its components, the base image included.
- **Released versions are watched for new vulnerabilities.** From the first
  release to `main` on, the archives and the image of every supported version
  are scanned twice a day. Each finding gets a recorded assessment, and
  advisories name affected and fixed versions in a machine-readable form
  ([how](security/README.md#vulnerabilities-in-released-versions),
  [ADR 0053](documentation/adr/0053-vulnerability-watch-of-released-versions.md)).

### Changed

- The image is built from base images pinned by digest, and the release
  workflow from actions pinned by commit.
- The systemd unit makes `obied` the first process the kernel ends when
  memory runs out (`OOMScoreAdjust=500`) and keeps it within 80 % of the
  server's memory (`MemoryMax=80%`).
- The nftables sets count per entry. The first start after the update replaces
  the table `inet obie` once, in one step.
- A reload applies `mesh.bootstrap`: it dials added peers, leaves removed ones
  and protects the new addresses from blocking, without a restart.

- The tests of the firewall, the emergency stop, blocking on trial and full
  disks run on every pull request, and fail there instead of being skipped
  where the machine does not allow them
  ([Tests that need rights](CONTRIBUTING.md#tests-that-need-rights)). Several
  runs of `make guides-check` and `make tutorial-check` can share a machine.

### Fixed

- **Strangers no longer lock out a listed peer.** In an open mesh, a node keeps a
  quarter of its inbound connections for the peers it lists, lets such a peer
  take the place of a stranger, and ends handshakes that hang while others wait.
  Before, strangers could hold every connection of a small server. The limits
  stay as they are, so such a node accepts a quarter fewer strangers. `obied
  self-check` warns when a trusted peer may be among the refused connections, and
  `GET /v1/peers` counts them
  ([ADR 0058](documentation/adr/0058-room-for-listed-peers.md)).
- **Switching enforcement on blocks on small servers too.** On a server with
  less than about 7.5 GB of memory, `obied setup` wrote a section `enforce:`
  without `backend: nftables`, and the
  [tutorial](documentation/getting-started.md#switch-enforcement-on) and the
  [guide](documentation/guides/switch-enforcement.md) then skipped that line:
  the node was in enforce mode and blocked nothing. Setup now names the backend
  in every section it writes, and the commands of both pages work on every file
  that setup wrote, now or before. If your node is affected, `obiectl status` now says `ENFORCE, but
  nothing is blocked`, and `obied --check-config` and the log at start name the
  line to add. No node starts to block by itself. `obiectl enforced` no longer
  calls entries applied that the `dryrun` backend only lists; with `--json`, the
  status has `enforce_backend` and the list of entries `backend`.
- **An extended block no longer lapses on kernels before Linux 6.12**, such as
  those of Ubuntu 24.04 and Debian 12. A block that was extended in its last
  five seconds still ended at the old time and came back with the next pass,
  up to `enforce.reconcile_interval` later. The supported kernels and the limits
  that remain are in the
  [nftables guide](documentation/guides/nftables.md#what-obied-creates).
- **An address stays blocked when a range takes over.** If a range was blocked
  while the block of an address in it was in its last five seconds, the address
  could reach the server for up to about six seconds. The console no longer
  shows *Waiting* for such blocks: none waits any more.
- **No audit record is lost when an erasure meets a log rotation.** If
  `obiectl erase`, or `node.retention`, rewrote a file that logrotate had just
  moved, the records written until the node opened the new log were gone, and
  not counted. The same could happen when the node was reloaded during an
  erasure. If the disk has no room for an erasure, the message now says so.
- **A node with many own reports takes new ones faster.** With 50,000 reports
  it took about half as many a second as with none; the work per report no
  longer grows as much with their number
  ([numbers](documentation/operations/performance.md#how-many-attacks-a-node-can-report)).
- **`obiectl revoke --all` says that peers were told only if they were.** It
  also said so with no peer connected or nothing to withdraw.
- **Servers in the roster stay connected.** A node with more than 128
  connections could close those of peers in `trust.publishers` or a roster
  file that it does not dial itself.
- **A full store keeps the blocks that publishers agree on.** With
  `store.max_indicators` verdicts held, a trusted publisher that reported
  faster than another pushed out what both had reported, until nothing was
  blocked, and publishers without trust could push out trusted verdicts. Now
  an address that enough trusted publishers agree on stays blocked until its
  verdicts expire, and publishers without trust never replace trusted ones;
  a new verdict that finds no room is refused. The new metric
  `obie_store_trusted_losses_total` and a warning tell when verdicts of
  trusted publishers are lost for lack of room
  ([ADR 0054](documentation/adr/0054-what-a-full-store-keeps.md)).
- **`enforce.max_entries reached` no longer fills the log.** It appears at
  once and then at most every ten minutes.
- **Fail2Ban bans with very long log lines are reported.** The Fail2Ban
  action no longer reads the matched log lines, so a ban is reported
  whatever the attacker sends. Before, 128 KiB of matched lines kept the
  action from starting. The verdicts of Fail2Ban bans therefore no longer
  carry an evidence hash; `obie[evidence=true]` brings it back for jails
  with short log lines ([guide](documentation/guides/fail2ban.md)). To get
  the fix, install the new action and run `sudo fail2ban-client reload`.
- **A restart of Fail2Ban no longer withdraws verdicts.** With
  `revoke_on_unban=true`, stopping Fail2Ban revoked the verdict of every
  ban, although the bans continue after the restart. The action now keeps
  the verdicts of bans that Fail2Ban restores, and revokes them when the
  restored ban ends, which it did not do before. Load the new action with
  a reload as above: a restart would still run the old one first. If
  Fail2Ban's `dbfile` is not the default, set it in the jail:
  `obie[dbfile=…]`.
- **A node no longer reports itself or its bootstrap peers.** Reports from
  the command line, the web console and the Fail2Ban action are checked
  against the allow-list the node decides by: its own and its bootstrap
  peers' addresses, `allowlist.cidrs` and now also `allowlist.files`
  ([ADR 0041](documentation/adr/0041-reports-follow-the-allow-list.md)).
- **A reload also changes what may be reported.** An address added to the
  allow-list was still reported until the next restart.
- **Power loss.** Overrides, this node's own reports and its withdrawals are
  on disk before they are confirmed
  ([ADR 0037](documentation/adr/0037-durable-writes-and-full-disks.md)).
- **Full disk.** A node whose disk is full or read-only no longer crashes: it
  keeps enforcing, takes overrides on a full disk, and stores verdicts again
  once there is space. Status, readiness and `obie_store_writable` show it.
- **Wrong "corrupt" message.** A start on a full or read-only disk names that
  as the cause instead of a corrupt event store.
- **Audit log.** Lost records are counted (`obie_audit_records_lost_total`)
  and make the node not ready until one is written again; after a failure
  every record is on a line of its own.
- **`teardown_on_stop`** follows the setting the node was started with, also
  when the configuration file is invalid by the time it stops.
- **`obiectl indicators` refuses a wrong publisher or cursor** and names it,
  instead of answering "No active verdicts" with exit status 0; so does
  `GET /v1/indicators`.
- **`obied teardown-firewall` says when there was no table** instead of
  claiming to have removed one; the exit status is 0 in both cases. The same
  holds for `obiectl stop-blocking` without a running node.
- **`sudo obied identity` works on an installed node.** It shows the peer
  ID whoever owns the key, and still refuses a key others can read. No
  message suggests giving the key to root any more, which kept the service
  from starting.
- **The setup assistant's hint for other directories can be copied.** For
  a state directory or audit log outside `/var/lib/obie` and `/var/log/obie`
  it prints commands that create them and write a valid drop-in; before, the
  printed setting was one that systemd rejects.
- **The self-check no longer calls a dead Fail2Ban OK.** It reports a
  Fail2Ban that does not run, an enabled jail it does not run, and a report
  that failed after the last one that arrived, whatever verdicts the node
  holds. OBIE's action now logs reports that arrive too (tag
  `obie-fail2ban`, priority `daemon.info`): install the new action and run
  `sudo fail2ban-client reload`.
- **The self-check names why a node does not start**: a port that another
  process uses, a state directory of a newer version, or an
  `admin.socket_group` the service may not use, each with the next step. The
  `obied failed` log line points to the self-check only for causes it can
  name.
- **Running `obied setup` again keeps your configuration.** The values of a
  valid configuration are the suggestions, its peers stay unless you remove
  them, and settings the assistant does not ask about are kept. The summary
  names what your answers take away; `--non-interactive` names every setting
  that `--force` takes away.
- **`systemctl start`, `restart` and `reload` tell the real result.** Start
  and restart return when the node is ready and fail if it cannot start. A
  reload returns when the new configuration applies, also in the firewall,
  and fails if the node rejects it. After the update, restart the node once:
  the old program does not know the reload call yet.
- **Own addresses.** Every address of the server's interfaces is protected,
  also when `mesh.listen` names particular addresses. The documentation now
  says that an address added later is protected after a reload, and that of a
  peer only the addresses in `mesh.bootstrap` or a roster file are
  ([ADR 0042](documentation/adr/0042-protected-addresses-strangers-and-boot.md)).
- **Event store.** What publishers without a trust weight can leave in it is
  bounded for all of them together, also withdrawals of verdicts the node has
  not seen (`obie_store_early_revocations`); trusted publishers have room of
  their own.
- **Reboot.** Stored blocks are in the firewall before the network starts:
  the new unit `obied-restore.service` runs `obied restore-firewall`.
  An upgrade with `install.sh` enables it on nodes where `obied` is enabled.
- **A peer whose name does not resolve stays protected.** At a start or
  reload during a name service outage the node could block its own bootstrap
  peer until the next reload. It now keeps the peer's last known address,
  warns, and looks the name up again every 30 seconds.
- **The emergency stop waits for nothing.** `obiectl stop-blocking` removed the
  blocks late or not at all while the disk did not answer, and could need a
  second attempt while tens of thousands of blocks were being loaded. It now
  ends a running firewall update, and the state, the audit record and the
  packet counts are written afterwards.
- **Power loss while installing.** `install.sh` replaces each file in one step
  and reports success only once everything is on disk, so a power loss during
  or right after an upgrade no longer leaves damaged programs.
- **The tutorial waits for Fail2Ban after its restart.** The test ban right
  after the restart could fail with "Failed to access socket path"; the page
  now first asks for the actions of the jail.

## [0.1.0] - 2026-10-01

The first release, v0.1.0 "Stable Base".

### Added

- **Protocol.** The [obie/0.1 specification](documentation/spec/obie-0.1.md)
  with a JSON Schema and test vectors: signed verdicts and revocations on
  IPv4/IPv6 addresses and CIDR ranges (at most /16 and /32), Ed25519
  signatures over RFC 8785 canonical JSON, and a reference implementation
  in `pkg/obieproto`.
- **Node identity.** An Ed25519 key per node, created on first start, whose
  peer ID names the node on the mesh (`obied keygen`, `obied identity`,
  `obiectl identity`); `obied` refuses key files others can read.
- **Mesh.** A libp2p host (TCP and QUIC) with static bootstrap peers that
  are redialled with backoff, GossipSub on the topic `obie/0.1/verdicts`,
  validation of every received event, peer scoring, and rate limits per
  publisher and per forwarding peer (`mesh.rate_limit`).
- **Event store.** A local store of verdicts, revocations and operator
  overrides that drops duplicates, stale and expired events and keeps
  revocations for as long as the verdicts they revoke.
- **Reporting.** `obiectl report` turns a local detection into a signed
  verdict, hashing the evidence log lines on the node;
  `obiectl revoke` withdraws it. A repeated report on the same address
  refreshes the verdict instead of publishing another.
- **Fail2Ban action.** `contrib/fail2ban/action.d/obie.conf` reports every
  ban of a jail with one extra line in the jail
  ([guide](documentation/guides/fail2ban.md)).
- **Trust-weighted decisions.** Each node weights every publisher
  (`trust.publishers`) and blocks an address when the score reaches
  `decision.threshold` and `decision.quorum` publishers agree; the node's
  own verdicts can block at once (`decision.local_autoblock`).
  `obiectl explain` (with every verdict's reason), `decisions`,
  `indicators` and `show` show why.
- **Local sovereignty.** A built-in allow-list (loopback, private,
  special-purpose ranges, own and bootstrap addresses) plus
  `allowlist.cidrs` and `allowlist.files`; operator overrides
  `obiectl allow`, `block` and `unoverride`; `observe` and `enforce`
  modes; configuration reload on SIGHUP.
- **Enforcement.** A reconciler that keeps the nftables table `inet obie`
  exactly in line with the decisions, with per-element timeouts and a cap
  of `enforce.max_entries`; a `dryrun` backend; `obiectl enforced` and
  `obied teardown-firewall` ([nftables guide](documentation/guides/nftables.md)).
- **Observability.** Prometheus metrics, `/healthz` and `/readyz`, a
  Grafana dashboard, and a JSON-lines decision audit log with Elastic
  Common Schema fields ([monitoring](documentation/operations/monitoring.md)).
- **Gossip instrumentation and attribution.** A GossipSub tracer feeds
  `obie_gossip_*` metrics — deliveries, duplicates dropped before
  validation, rejects by reason, ignores, grafts, prunes, IHAVE and IWANT
  by direction, and the mesh size — and the peer scores, read every 10
  seconds, feed a histogram and the counts of peers scored and below the
  gossip, publish and graylist thresholds; no metric names a peer or an
  address. Each peer's score and its components are in `GET /v1/peers`
  (`obiectl peers --json`) and the console's peers view.
  `obie_propagation_delay_seconds` is measured to the millisecond from the
  creation time an event's UUIDv7 ID carries, as obie/0.1 gives
  `issued_at` in whole seconds. Every `block-added`, `block-updated` and
  `block-removed` audit record names its contributing publishers in
  `obie.contributors` (peer ID, weight, confidence, verdict ID). Revoked
  and expired verdicts are kept for `store.ended_retention`, 30 days by
  default. An opt-in per-event trace (`mesh.trace_path`) writes a JSON
  line per copy of an event, and `internal/eventtrace` joins the traces of
  several nodes into hop counts and paths
  ([ADR 0032](documentation/adr/0032-gossip-instrumentation-and-attribution.md)).
- **Trust simulation and the v0.1 trust baseline.**
  `make sim-trust SCENARIO=…` replays Fail2Ban bans and the verdicts of
  honest and adversarial publishers — naive and careful poisoners, on-off attackers,
  whitewashers, Sybil coalitions in one or several ASNs, spies and
  suppressors, at 10 to 40 % — through the real store, allow-list and
  decision engine of one node in virtual time. It reports precision,
  recall and F1 of the enforced bans, false bans, the time to neutralize
  a defector, the honest publishers' weight, newcomer convergence, the
  whitewashing payoff, ECE and Brier score, per hour and cumulatively
  with 95 % intervals over 20 seeds, and the feed metrics of every
  publisher over the whole run; a reduced scenario runs in CI. The
  [v0.1 trust baseline](documentation/validation/trust/README.md) finds
  that at the default confidence of 0.8 a ban on remote verdicts needs
  three fully trusted remotes under the default threshold of 1.8, and
  that static weights never neutralize a defector.
  `go run ./test/simtrust/cmd/trace-import` turns operators' Fail2Ban logs
  into a trace with every address pseudonymized
  ([ADR 0034](documentation/adr/0034-trust-simulation-by-trace-replay.md)).
- **Routing simulation and the v0.1 routing baseline.**
  `make sim-routing SCENARIO=…` runs the real mesh and gossip code of up
  to 10,000 nodes, and as many attackers, on an in-memory libp2p network
  in virtual time. The scenarios are the GossipSub v1.1 paper's eclipse,
  cold boot and covert flash attacks on 1,000 nodes; 10,000 nodes with 10
  to 50 % adversaries; and OBIE's own attacks: a flood of weight-0 junk, junk
  through a relay, forged IDs of a chosen revocation, an hour offline and
  the bootstrap hubs stopped. They run on the static-bootstrap graph and
  on a random regular one. A report gives delivery, latency, duplicates,
  hop counts against ln N / ln(D−1), the Sybils' share of mesh slots, mesh
  recovery, the trusted verdicts kept under a flood and the loss by
  cause, each with a 95 % interval over 20 seeds. A reduced scenario runs
  in CI. The harness reproduces the paper: plain GossipSub loses verdicts,
  scored GossipSub loses none. The
  [v0.1 routing baseline](documentation/validation/routing/README.md)
  finds that the static-bootstrap graph loses about a sixth of all
  verdicts without any attack, that a weight-0 flood evicts every trusted
  verdict from a full store, and that forged IDs keep a chosen revocation
  from 80 % of the nodes
  ([ADR 0035](documentation/adr/0035-routing-simulation-in-virtual-time.md)).
- **Setup assistant and self-check.** `obied setup` asks where the node
  keeps its state and audit log, which peers it connects to and how much
  it trusts them, whether it starts in observe mode and which addresses it
  must never block, and writes a short, commented configuration; it never
  replaces an existing one without asking and keeps a backup.
  `--non-interactive` takes the same answers as flags. `obied self-check`
  checks the configuration, identity, admin access, node, peers, clock,
  Fail2Ban, firewall and the operator's SSH session address, reports each
  as OK, warning or problem with the next step, as text or JSON, and exits
  1 on a problem ([guide](documentation/operations/setup.md),
  [ADR 0027](documentation/adr/0027-setup-assistant-and-self-check.md)).
- **Admin API and CLI.** A local Unix-socket API restricted to root, the
  service user and the `obie` group, and `obiectl` on top of it
  (`status`, `peers` and the commands above).
- **Self-explanatory command line.** Every command of `obied` and
  `obiectl` has help with its purpose, every flag with its default and
  realistic examples (`--help`, `help <command>`); without a command, or
  with an unknown one, both list their commands grouped by task (look,
  decide, report, manage) with where to start and the closest match.
  `obied` without arguments now shows this list instead of starting a
  node with the default configuration; `obied run` and
  `obied --config <file>`, as the systemd unit and the image call it, run
  the node. Errors say what went wrong, why and what to do next — node
  not running, permission denied on the admin socket, invalid address,
  protected address, invalid configuration with file, line and setting,
  missing identity — and the node's log names the next step for an
  unreachable peer, a failed start or reload and other problems an
  operator must act on. Output uses RFC 3339 UTC times, days for long
  spans and no colour; every listing has `--json`; `decisions` and
  `enforced` show a summary and at most `--limit` rows; `obied setup`
  never asks questions into a pipe. Shell completion for bash, zsh and
  fish (`completion <shell>`) and the manual pages `obied(1)` and
  `obiectl(1)` ship in the release tarballs and are installed by
  `install.sh`. The [command-line reference](documentation/operations/cli.md)
  is generated from the same help, and the
  [message inventory](documentation/operations/messages.md) lists every
  error and log warning with what to do; tests keep both current
  ([ADR 0028](documentation/adr/0028-command-line-help-and-messages.md)).
- **Web console.** An opt-in browser view of the node
  (`console.enabled`, switched on and off by a reload), listening on a
  loopback address only, for the users of `obiectl` only and behind a
  token kept in `obied`'s memory (`obiectl console`, `--rotate`); it shows
  the node's health on every page and never stops the node
  ([web console](documentation/operations/console.md),
  [ADR 0019](documentation/adr/0019-local-web-console.md)). Its overview
  shows the node's identity, mode, uptime and configuration load, the
  readiness of every part, the key numbers (peers, indicators, decisions
  by state, applied firewall entries, overrides) and the conditions that
  need attention with a next step, explains what will appear on a node
  that has just started, and refreshes itself every 5 seconds
  ([ADR 0020](documentation/adr/0020-console-overview.md)). Its peers view
  lists every configured and connected peer — bootstrap peers, trusted
  publishers, peers that connected on their own — with its connection
  (since when, last seen, the last failed dial), its trust weight (and
  whether it has any influence on decisions), the verdicts the node holds
  and counts from it, and the events it sent in the last hour, accepted
  or rejected and why; it filters, sorts and pages on the node, and a
  peer's page lists the verdicts the node holds from it
  ([ADR 0021](documentation/adr/0021-console-peers.md)). Its decisions
  view lists every address and network the node decided on — state, score
  against threshold, publishers against quorum, reason, when decided and
  until when, and whether the firewall applies it and if not why — filters
  by state, reason, publisher and firewall, searches by address (an
  address finds the networks around it), sorts and pages on the node, fast
  with 1,000,000 decisions; an address's page explains it like
  `obiectl explain`, also one the node knows nothing about, and refreshes
  itself. Its firewall view lists what the backend applies and every
  difference from the decided blocks, and says in observe mode that
  nothing is applied by design. Addresses can be copied, and every view
  shared as a link on the same host
  ([ADR 0022](documentation/adr/0022-console-decisions-and-firewall.md)).
  Its verdicts view lists the verdicts this node published and those it
  holds from every other publisher — address, publisher and its trust
  weight (marked *No weight* at 0), action, confidence, reason, event
  count and the evidence's log hash, issue and expiry, and whether it
  counts — with totals per publisher; it filters by publisher, reason and
  address (the verdicts on one address, as `obiectl show` gives them),
  shows revoked verdicts with why and expired ones on request, and links
  every verdict to its publisher and its decision. The store now keeps
  revoked and expired verdicts for `store.ended_retention` (30 days by
  default) after their expiry, with the revocation's reason — of other
  publishers at most a tenth of `store.max_indicators` in each state
  (`obie_store_ended_verdicts`)
  ([ADR 0023](documentation/adr/0023-console-verdicts.md)).
  Its overrides view lists every always-allow and always-block override
  in effect with its note, when it was set and when it ends, says why an
  always-block has no effect when a force-allow or a protected address
  beats it, and shows the overrides that expired in the last 7 days on
  request; the store now keeps them that long. Its allow-list view lists
  every entry the node never blocks, grouped by origin — built-in ranges
  by class, the node's own addresses, the bootstrap peers,
  `allowlist.cidrs` and each allow-list file — warns about addresses it
  could not determine and about files that are missing, unreadable or now
  hold rejected lines (listed), and answers *Is this address protected?*
  with the rule that decides. Its configuration view shows every setting
  the node runs with, defaults marked, with a one-line explanation and
  whether a reload or a restart applies it; when the configuration was
  loaded and whether the last reload succeeded (or was rejected, and the
  previous configuration kept); and which changes in the file on disk are
  not active yet or wait for a restart. Secrets are never shown
  ([ADR 0024](documentation/adr/0024-console-overrides-allowlist-configuration.md)).
  Its activity timeline shows what the node did, newest first — blocks
  added, updated or removed, addresses spared by the allow-list,
  overrides, its own reports and revocations, peers connecting and
  disconnecting, configuration reloads and mode changes — filtered by kind
  and address, each linking to its decision, verdicts, peer or setting,
  and follows the node live within about a second, with a pause; bursts
  are summed up instead of listed one by one. It reads the audit log, so
  it tells the same story as the SIEM, also across restarts; without
  `audit.path` it shows the last 10,000 entries since the start and says
  what is missing. The overview shows the last 5 entries. The audit log
  now also records `peer-connected`, `peer-disconnected`,
  `config-reloaded` and `mode-changed`
  ([ADR 0025](documentation/adr/0025-console-activity-timeline.md)).
  From the decision, verdicts and overrides views the operator can always
  allow, always block (with expiry and note), remove an override, report
  an address and revoke this node's own verdicts: each action asks to
  confirm after saying in plain words what it will do — the decision now
  and after, whether only this node is affected or a signed event goes to
  how many peers — obeys the admin API's rules with its words, refuses a
  confirmation that another tab or `obiectl` made stale, and returns to
  the view with the new state. `console.actions: false` keeps the console
  read-only. Audit records of operator actions now carry `obie.origin`
  (`console` or `admin-api`), `user.id` and `user.name`. A verdict or
  revocation published while no peer is connected is now held in memory
  and sent as soon as a peer joins, instead of being lost
  ([ADR 0026](documentation/adr/0026-console-operator-actions.md)).
- **Packaging.** Reproducible static release tarballs for linux/amd64 and
  linux/arm64 with CycloneDX SBOMs and `SHA256SUMS`, `install.sh`, a
  hardened systemd unit, a distroless container image, and a three-node
  compose lab with a smoke test ([install](documentation/operations/install.md)).
  `make release` refuses a final version that the capability overview
  does not describe.
- **Sandbox.** `./sandbox up` in `packaging/sandbox` starts four nodes in
  Docker on a workstation, three that trust each other and a stranger
  nobody trusts, without root and without touching any firewall;
  `./sandbox down` removes them completely. It says what to do when
  Docker is missing or a console port is taken.
  [Try OBIE in a sandbox](documentation/sandbox.md) walks a newcomer
  through the core story step by step, in the terminal and in each node's
  web console, with the output of every step. `make sandbox-check` runs
  the walkthrough in CI and compares every output with the page
  ([ADR 0029](documentation/adr/0029-sandbox-and-checked-walkthrough.md)).
- **Getting-started tutorial.** [Get started with OBIE](documentation/getting-started.md)
  takes a first-time installer from nothing to a working node on a real
  server in ten steps, with no choice to make on the way: requirements,
  installation, the setup assistant, observe mode, the self-check,
  Fail2Ban, the first verdict, a peer, what would be blocked and,
  optionally, enforcement, after protecting the reader's own access and
  practising the way back. Each step says what it is for, shows the
  expected output and where to turn when it differs. Separate sections
  cover the container image and a server without Fail2Ban. It replaces
  the quick start, and `obied setup` and the self-check point to it.
  `make tutorial-check` runs every command of the page in CI, on Ubuntu
  24.04 with systemd, Fail2Ban, OpenSSH and nftables in a container,
  against the release built from the change, and compares every output
  with the page
  ([ADR 0030](documentation/adr/0030-getting-started-tutorial-checked-on-a-systemd-host.md)).
  Connecting Fail2Ban restarts it, since `fail2ban-client reload` does not
  add the action to a running jail; the self-check now says so when the
  running Fail2Ban does not use the action its configuration adds.
- **How-to guides.** [Twelve short guides](documentation/guides/README.md)
  for the routine jobs of a running node, grouped by goal: connect a
  friend's node and choose a trust level, stop trusting a peer, review
  what the node would block, find out why an address is blocked, unblock
  an address you trust now and for good, block an address, withdraw a
  verdict, switch between observe and enforce mode, recover after a
  lockout, back up and restore the node's identity, upgrade and
  uninstall. Each is titled as the task and says what you need, the
  steps, how to check that they worked and how to undo them; a guide that
  changes the firewall warns first and shows the way back before the
  steps, and the console's way stands next to the command line's where it
  is easier. The introduction, the tutorial and the README link the
  index. `make guides-check` runs every guide in CI on a server of its
  own, after the tutorial's steps it starts from, and compares every
  output with the page
  ([ADR 0031](documentation/adr/0031-how-to-guides-checked-on-a-systemd-host.md)).
- **Testing.** An end-to-end test of report → block under quorum → revoke
  across several nodes, with an nftables variant in network namespaces.
  `make resources` measures one node's memory, CPU and disk in a mesh of
  three `obied` processes; `make fail2ban-versions` sends a real ban and
  unban through the Fail2Ban action with the Fail2Ban of current
  distributions ([performance](documentation/operations/performance.md)).
- **Documentation.** A plain-language introduction,
  [What is OBIE?](documentation/introduction.md), with a diagram of one
  attack from detection to firewall; an [FAQ](documentation/faq.md) on
  the fears that stop adoption; a [glossary](documentation/glossary.md)
  that every guide links on first use. For evaluators,
  [What OBIE can and cannot do yet](documentation/capabilities.md): what
  this release does (off-by-default features labelled as such), what it
  does not do yet and whether that is planned, what it needs to run,
  including measured memory, processor and disk use, the remaining risks,
  and eight situations answered with yes, no or not yet; tests keep it in
  line with the default configuration, the threat model and the release.
  The [Fail2Ban guide](documentation/guides/fail2ban.md) now requires
  Fail2Ban 0.11: 0.10 does not pass the ban time to the action. A
  [configuration reference](documentation/operations/configuration.md)
  tested against the code, [federation](documentation/operations/federation.md),
  [operations](documentation/operations/operations.md) and
  [troubleshooting](documentation/operations/troubleshooting.md) guides,
  and a [threat model](SECURITY.md#threat-model). The
  [whitepaper](documentation/whitepaper.md) moved out of the README.

[Unreleased]: https://github.com/MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange/compare/v0.1.0...develop
[0.1.0]: https://github.com/MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange/releases/tag/v0.1.0
