# OBIE Architecture

This document is the binding technical baseline for the OBIE reference
implementation. Every work package builds on it; any change to the baseline
must update this file **and** be recorded as a new ADR in
[`documentation/adr/`](documentation/adr/). The decision record for the
initial baseline is
[ADR 0001](documentation/adr/0001-architecture-baseline.md); configuration
loading and logging are detailed in
[ADR 0002](documentation/adr/0002-configuration-and-logging.md); the daemon
lifecycle, ops endpoints and admin API in
[ADR 0003](documentation/adr/0003-daemon-lifecycle-and-admin-api.md); event
canonicalization and signing in
[ADR 0004](documentation/adr/0004-event-canonicalization-and-signing.md); the
node identity key in
[ADR 0005](documentation/adr/0005-node-identity-key.md); the protocol
specification, its JSON Schema and how both are kept in step with the code in
[ADR 0006](documentation/adr/0006-protocol-specification-and-schema.md); the
mesh host and static bootstrap peers in
[ADR 0007](documentation/adr/0007-mesh-host-and-bootstrap.md); the local event
store in [ADR 0008](documentation/adr/0008-local-event-store.md); the gossip
of events in [ADR 0009](documentation/adr/0009-gossip-of-events.md); the
trust-weighted decision engine in
[ADR 0011](documentation/adr/0011-trust-weighted-decision.md); the
allow-list, operator overrides, observe/enforce modes and configuration
reload in [ADR 0013](documentation/adr/0013-local-sovereignty.md); the
enforcement reconciliation in
[ADR 0014](documentation/adr/0014-enforcement-reconciliation.md); the
Prometheus metrics and the decision audit log in
[ADR 0015](documentation/adr/0015-metrics-and-audit-log.md); the
end-to-end test and its test hooks in
[ADR 0016](documentation/adr/0016-end-to-end-test.md); the release
hardening — resource limits, store integrity checks, fuzzing, static
analysis and the soak test — in
[ADR 0017](documentation/adr/0017-hardening-and-resource-limits.md); release
packaging (tarballs, systemd unit, container image, compose lab) and the state
directory format in
[ADR 0017](documentation/adr/0017-packaging-and-state-format.md); the local
web console, its security model and its technology in
[ADR 0019](documentation/adr/0019-local-web-console.md), its overview
in [ADR 0020](documentation/adr/0020-console-overview.md), its peers
view in [ADR 0021](documentation/adr/0021-console-peers.md), its
decisions, explanations and firewall view in
[ADR 0022](documentation/adr/0022-console-decisions-and-firewall.md), its
verdicts view, with the ended verdicts the store keeps for it, in
[ADR 0023](documentation/adr/0023-console-verdicts.md) and its overrides,
allow-list and configuration views, with the expired overrides the store
keeps and the configuration reference in code, in
[ADR 0024](documentation/adr/0024-console-overrides-allowlist-configuration.md) and
its activity timeline, read from the audit trail and followed live, in
[ADR 0025](documentation/adr/0025-console-activity-timeline.md) and its
operator actions, confirmed, checked by the admin API's rules and audited
with their origin, in
[ADR 0026](documentation/adr/0026-console-operator-actions.md); the
first-run setup assistant and the node self-check in
[ADR 0027](documentation/adr/0027-setup-assistant-and-self-check.md); the
command-line help, error messages, shell completion and manual pages in
[ADR 0028](documentation/adr/0028-command-line-help-and-messages.md); the
newcomer sandbox and its walkthrough, run as a test, in
[ADR 0029](documentation/adr/0029-sandbox-and-checked-walkthrough.md); the
getting-started tutorial, run as a test on a systemd host in a container, in
[ADR 0030](documentation/adr/0030-getting-started-tutorial-checked-on-a-systemd-host.md); the
how-to guides for everyday tasks, run as a test on the same kind of host, in
[ADR 0031](documentation/adr/0031-how-to-guides-checked-on-a-systemd-host.md); the
instruments of the gossip layer and the attribution of every block to its
publishers in
[ADR 0032](documentation/adr/0032-gossip-instrumentation-and-attribution.md); the
trust simulation, which replays traces through the real decision engine and
publishes the v0.1 trust baseline, in
[ADR 0034](documentation/adr/0034-trust-simulation-by-trace-replay.md); the
routing simulation of thousands of nodes with hostile peers, in virtual time,
and its baseline reports in
[ADR 0035](documentation/adr/0035-routing-simulation-in-virtual-time.md); the
closed mesh and the roster files in
[ADR 0038](documentation/adr/0038-closed-mesh-and-roster-files.md); the website
stack and build in
[ADR 0010](documentation/adr/0010-website-stack-and-build.md); the landing
page content file and design system in
[ADR 0012](documentation/adr/0012-landing-page-content-and-design-system.md);
the website's container image and deployment in
[ADR 0018](documentation/adr/0018-website-container-and-deployment.md).

The [whitepaper](documentation/whitepaper.md) describes the long-term vision. This
file describes what v0.1 actually builds; where the two differ, this file wins
for implementation work (see [Deviations from the whitepaper](#deviations-from-the-whitepaper)).

## Architecture baseline (v0.1)

- **Binaries:** `obied` daemon; `obiectl` talks to it over a local admin API (HTTP/JSON on a Unix socket, default `/run/obie/obie.sock`, mode 0660, group `obie`).
- **Layout:** `cmd/` entry points; `internal/` for everything (config, logging, event, crypto/identity, store, mesh, admin API, ingest, decision, enforce, metrics, audit); `pkg/obieproto` only for the public protocol types + sign/verify that third parties may import. `documentation/spec/` for the protocol spec.
- **Config:** one YAML file (default `/etc/obie/obie.yaml`), strictly validated (unknown keys are errors). State dir default `/var/lib/obie`.
- **Logging:** `log/slog` JSON to stderr.
- **Events:** obie/0.1 JSON; signatures are Ed25519 over the RFC 8785 (JCS) canonical form of the event with `publisher.signature` removed; `signature` = `"ed25519:" + base64url(no padding)`. IDs are UUIDv7.
- **Identity:** one Ed25519 key per node; the libp2p peer ID is derived from it (same key for mesh and event signing).
- **Storage:** BadgerDB v4 in `<state_dir>/db`: deduplicated events, the latest verdict per (publisher, indicator), revocations, TTL-based expiry with change notifications, operator overrides (ADR 0008); revoked and expired verdicts kept for `store.ended_retention` (30 days by default) after their expiry, with the revocation's reason (ADR 0023, ADR 0032); expired overrides kept for 7 days after their expiry (ADR 0024); nothing about an address longer than `node.retention`, except rules in effect (ADR 0051); own events and overrides synced before they are confirmed, a reserve of disk space, and overrides that work on a full disk (ADR 0037); what untrusted publishers leave besides verdicts bounded for all of them together (ADR 0042).
- **Mesh:** go-libp2p (TCP + QUIC, Noise), GossipSub topic `obie/0.1/verdicts` (no pubsub signatures, message ID = event ID, validation before relay, per-publisher and per-peer rate limits, peer scoring), static bootstrap peers in v0.1, replaced by a reload; open to every peer or closed to all but the listed ones (`mesh.membership`), whose names, weights and addresses may come from roster files (`roster.files`, ADR 0038); the node's own events published while no peer is on the topic are held in memory and sent when one joins (ADR 0026).
- **Decision:** operator-assigned per-publisher trust weights; `score = Σ weight(publisher) × confidence` over distinct publishers' latest active verdicts; enforce iff score ≥ threshold (default 1.8) AND distinct publishers with weight > 0 ≥ quorum (default 2) — local verdicts count with `local_weight` and, with `decision.local_autoblock` (default), block on their own; only `ban` verdicts count (ADR 0011); publishers with the same `group` in their trust entry count once, with their highest score (ADR 0043). Allow-list always wins (built-in ranges, own and bootstrap addresses, `allowlist.cidrs`, `allowlist.files`); operator force-allow / force-block overrides; mode `observe` (default) or `enforce`; SIGHUP reloads (ADR 0013).
- **Enforcement:** pluggable enforcer (`Setup`/`List`/`Apply`/`Teardown`, entries with timeouts); `dryrun` (default) and `nftables` (netlink via google/nftables, own table `inet obie` with interval+timeout sets `obie_v4`/`obie_v6` and a priority -10 input chain, optional forward chain, CAP_NET_ADMIN only, `obied teardown-firewall`; ADR 0015) backends; reconcile loop with `enforce.max_entries` cap and allow-list re-check (ADR 0014); at boot, `obied restore-firewall` applies the stored blocks before the network starts (ADR 0042). The nftables sets count per element; every pass hands the counters to `internal/tally`, which adds them up in the store across replaced entries, restarts and new tables, reports gaps, and keeps each block's first reporter; `obiectl summary` sums up a period without names (ADR 0044).
- **Ops:** Prometheus `/metrics` (namespace `obie_`, no high-cardinality labels), `/healthz`, `/readyz` on a separate listen address (default `127.0.0.1:9464`); ECS JSON-lines decision audit log at `audit.path`, reopened on SIGHUP (ADR 0015) and rotated by the node when `node.retention` is set (ADR 0051), which also records peer connections, reloads and mode changes and keeps its last 10,000 records in memory for the console (ADR 0025); operator actions carry their origin (`obie.origin` `admin-api` or `console`, `user.id`, `user.name`; ADR 0026); a GossipSub tracer and the peer scores feed `obie_gossip_*` metrics, the propagation delay has millisecond precision from the event's UUIDv7 ID, block records name their contributing verdicts (`obie.contributors`), and an opt-in per-event trace (`mesh.trace_path`) lets a simulation join the hops of every event (ADR 0032).
- **Console:** opt-in (`console.enabled`, default off) web console inside `obied` on a loopback address only (`console.listen`, default `127.0.0.1:9465`), server-rendered with `html/template` and embedded assets; it serves only the admin API's local users (socket owner from the kernel's socket table) and only browsers signed in with an in-memory token (`obiectl console [--rotate]`); Host, Fetch Metadata/Origin checks and a strict CSP (ADR 0019); an overview of health, key numbers and attention conditions that refreshes itself through a fragment endpoint (ADR 0020); a peers view of every configured and connected peer with its trust, held verdicts, recent events and GossipSub score (ADR 0021, ADR 0032); a decisions list filtered, searched, sorted and paged on the node, the explanation of any address like `obiectl explain`, and a firewall view of the backend's entries and their differences from the decided blocks, with copy buttons and shareable links (ADR 0022); a verdicts view of this node's and every other publisher's verdicts — active, revoked (and why) or expired — with the evidence's hash and event count, totals per publisher, and links to the publisher and the decision (ADR 0023); an overrides view of the force-allows and force-blocks in effect (and expired ones), an allow-list view grouped by origin with the state of each allow-list file on disk and the lookup *Is this address protected?*, and a configuration view of every setting with its running value, default mark, one-line summary and reload/restart, the load status and the changes on disk not active yet (ADR 0024); an activity timeline of the audit trail, newest first, filtered by kind and address, followed live every second through a fragment of new rows, with bursts summed up, and the last entries on the overview (ADR 0025); the operator actions of `obiectl` — allow, block, unoverride, report, revoke — from the decision, verdicts and overrides views, each confirmed on a page that states what the node computed it will do, checked and carried out through the admin API's checks and services, refused when the address's state changed since the confirmation, recorded with the console as origin, and switched off by `console.actions: false` (ADR 0026).
- **Testing:** table-driven unit tests, fuzz tests on all decoders (see [Fuzz testing](CONTRIBUTING.md#fuzz-testing)), in-process multi-node integration tests, above all the four-node end-to-end test in `test/e2e` (ADR 0016); goleak in every package's `TestMain`; the soak test behind the `soak` build tag (`make soak`, ADR 0017); the trust simulation behind the `simtrust` build tag (`make sim-trust SCENARIO=…`; the `reduced` scenario runs in CI), which replays traces through the real store, decision engine and allow-list in virtual time (ADR 0034); the routing simulation of 10³–10⁴ nodes with hostile peers in virtual time behind the `sim` build tag (`make sim-routing`, ADR 0035), its reduced scenario a CI job and its baseline in `documentation/validation/routing/`; privileged tests behind the `privileged` build tag, run in a fresh network namespace (see [Privileged tests](CONTRIBUTING.md#privileged-tests)). Both they and the full-disk tests run on every pull request, and a test that lacks the rights it needs fails there instead of being skipped (`internal/testrights`).

## Repository layout

```text
cmd/
  obied/            node daemon entry point
  obiectl/          operator CLI entry point
internal/           all non-public code (one package per concern listed above)
  admin/            admin API on the Unix socket (server, wire types, obiectl client)
  audit/            decision audit log: ECS JSON lines, reopened on SIGHUP; its tail in memory, read back newest first
  cli/              commands of both binaries: registry, help, problems, completion, manual pages
  config/           YAML configuration schema, defaults, strict decoding, validation, settings reference
  console/          local web console: loopback server, request guards, token and sessions, layout, views
  daemon/           wires the obied subsystems together and runs them
  decision/         trust-weighted consensus per indicator, explanations, block and transition streams
  blocking/         emergency stop and trial above node.mode, kept in the state directory (ADR 0040)
  enforce/          mode gate, reconciler and enforcement backends (dryrun)
  eventtrace/       per-event trace (mesh.trace_path): write, read, join into hop counts and paths
  external/         passes events between the mesh and the external peers, by consent, with a ledger for withdrawals (ADR 0056)
  gossip/           GossipSub topic: validation, dedupe, rate limits, Publish, metrics, tracer, peer scores
  httpserver/       HTTP server as a lifecycle subsystem
  identity/         persistent Ed25519 node key (<state_dir>/node.key); peer ID, signing
  lifecycle/        ordered subsystem start/stop with timeouts; status and readiness
  logging/          slog JSON handler; per-component loggers
  memory/           what limits fit the memory of the server (ADR 0047)
  mesh/             go-libp2p host, bootstrap peers with backoff, connection gate, peer view
  mocknet/          in-memory libp2p network for tests and the routing simulation: a copy of go-libp2p's that leaves no streams behind (ADR 0035)
  ops/              /healthz, /readyz and Prometheus /metrics
  peercred/         local user of an admin socket or console connection; who may use them
  statedir/         state directory format version (<state_dir>/FORMAT); refuses newer formats
  published/        ports published by containers, found through the NAT rules; for setup and self-check (ADR 0039)
  selfcheck/        `obied self-check`: read-only checks of the node and its host, text and JSON report
  session/          address of the operator's SSH session, also behind sudo or su
  setup/            first-run assistant core: answers, the commented file they render to, writing it safely
  sovereignty/      allow-list (built-in, config, files, own and bootstrap addresses), override precedence
  store/            BadgerDB event and indicator state: dedupe, expiry, overrides
  tally/            what the blocks dropped and who reported first, kept in the store; the summary of a period
  verdicts/         this node's own verdicts: report (hash evidence, coalesce), revoke, list
  version/          build version, injected via -ldflags
pkg/
  obieproto/        public protocol types + sign/verify (importable by third parties)
    internal/jcs/   RFC 8785 JSON Canonicalization Scheme
documentation/
  introduction.md   "What is OBIE?", the plain-language entry point; faq.md, glossary.md
  sandbox.md        "Try OBIE in a sandbox", the walkthrough that `make sandbox-check` runs
  getting-started.md  "Get started with OBIE", the tutorial for a first node that `make tutorial-check` runs
  images/           diagrams of the newcomer documentation (SVG with text alternatives)
  adr/              architecture decision records
  examples/         commented example configuration (tested against the schema)
  guides/           integration guides (Fail2Ban, web attacks)
  operations/       install and upgrade (install.md); first-run setup and self-check (setup.md); command-line reference (cli.md, generated) and message inventory (messages.md); monitoring: metrics, audit log, collector snippets, Grafana dashboard
  spec/             obie/0.1 protocol specification (obie-0.1.md) and JSON Schema
    test-vectors/   signing test vectors (generated by `go generate ./pkg/obieproto`)
security/           public release key, assessments of vulnerabilities (OpenVEX), advisories (OSV)
packaging/          release packaging (ADR 0017)
  release.sh        `make release`: reproducible tarballs, CycloneDX SBOMs, SHA256SUMS
  publish-release.sh  attaches them to the Gitea/GitHub release (release workflow); a draft once there is a release key
  sign-release.sh   the maintainer's part: check the draft against the tag, sign outside CI, publish (ADR 0052)
  vulnwatch/        scans the published releases and images, records assessments, watches the schedule (ADR 0053)
  gendocs/          writes the manual pages, shell completions (share/ of the tarball) and cli.md from the command registry
  install.sh        installs a release tarball (user, binaries, manual pages, completions, config, unit); idempotent
  systemd/          hardened obied.service, the boot step obied-restore.service and their systemd-analyze check
  docker/           configuration baked into the container image
  compose/          three-node lab (bridge network, dryrun) and its smoke test
  sandbox/          newcomer sandbox: three trusted nodes and a stranger, consoles on 127.0.0.1, the `sandbox` script (ADR 0029)
Dockerfile          multi-stage build of the distroless/static nonroot image (+ lab-init and sandbox-init stages)
test/
  docker/           a blocked source in front of real Docker containers; `make docker-check` (ADR 0039)
  e2e/              four complete obied nodes in one process: report → quorum block → revoke (ADR 0016)
  sandbox/          the sandbox's configurations, script and walkthrough; `make sandbox-check` runs documentation/sandbox.md (ADR 0029)
  interop/          network check of any obie/0.1 program, given as command or address; `make interop-check`
  sim/              routing simulation: real mesh and gossip nodes on a mocknet in virtual time, Sybils, scenarios, reports; `make sim-routing` (ADR 0035)
  simtrust/         trust simulation: traces, publisher behavior models, replay through the real engine, metrics and report; `make sim-trust` (ADR 0034)
  tutorial/         the forms of the tutorial and the how-to guides; `make tutorial-check` and `make guides-check` run documentation/getting-started.md and documentation/guides/ on a systemd host (ADR 0030, 0031)
diagrams/           whitepaper diagrams (PlantUML sources + PNG)
website/            public website, independent of the node (see Website)
```

Only the packages that exist today are listed in detail; the remaining
`internal/` packages are added by the work packages that need them.

## Conventions

- **Entry points stay thin.** `main()` only wires `os.Args`, stdio and the exit
  code into testable code under `internal/`.
- **Subsystems.** Every long-running part of `obied` implements
  `lifecycle.Subsystem` and is registered in `internal/daemon`: subsystems
  start in registration order and stop in reverse order within
  `node.shutdown_timeout` (ADR 0003).
- **Versioning.** Both binaries share `internal/version.Version`, which defaults
  to `dev` and is set at build time with
  `-ldflags "-X github.com/MNCloudwerksTechnology/obie/internal/version.Version=<v>"`
  (`make build` does this from `git describe`).
- **Static binaries.** Builds use `CGO_ENABLED=0`; the target platforms are
  Linux amd64 and arm64. Release builds are reproducible (`-trimpath`,
  empty build ID, tarballs normalized to `SOURCE_DATE_EPOCH`; ADR 0017).
- **State directory format.** `<state_dir>/FORMAT` versions the layout of
  the state directory; a change to it raises `statedir.Version` and adds a
  migration in `internal/statedir`, and obied refuses newer formats
  (ADR 0017).
- **Protocol model.** `pkg/obieproto` is the single source of truth for the
  obie/0.1 event format. Received events go through `obieproto.Decode`
  (strict: size ≤ 4 KiB, no unknown/duplicate keys, full validation); events a
  node publishes are built, `Normalize`d and `Validate`d. Validation never
  rewrites a received event, and indicators in internal or special-purpose
  ranges are always rejected — a node must never publish internal addresses.
  Published events are signed with `obieproto.Sign`; received events are
  checked with `obieproto.Verify` after `Decode` — decoding and verification
  are separate steps and a receiver needs both. `Verify` takes the key from
  the Ed25519 peer ID in `publisher.peer_id`. The test vectors in
  `documentation/spec/test-vectors/` are generated and compared by the tests;
  regenerate them with `go generate ./pkg/obieproto` only for an intended
  change of the signed format. Messages from the mesh go through
  `obieproto.Receive` (decode, verify, then clock skew and expiry);
  which verdicts are in effect follows `Event.Supersedes` and
  `Event.Withdraws`. The specification
  [`documentation/spec/obie-0.1.md`](documentation/spec/obie-0.1.md) is
  normative for third parties; every MUST in it is tagged and mapped to a
  test, and the JSON Schema is tested to agree with `Decode` (ADR 0006).
- **Node identity.** `obied` loads `<state_dir>/node.key` (the libp2p
  marshaled Ed25519 private key) before any subsystem starts and generates it
  atomically on the first start; `obied keygen [--force]` creates it offline
  and `obied identity` / `obiectl identity` (`GET /v1/identity`) show the peer
  ID and the key fingerprint. A key file that is not a regular file, is
  accessible by group or others, or is owned by another user, and a state
  directory writable by group or others, stop `obied` with an error naming
  the fix. Subsystems receive an `identity.Identity`
  (`PeerID`, `PublicKey`, `Sign`) and never the private key (ADR 0005).
- **First-run setup and self-check.** `obied setup` asks the essential
  questions (state directory, audit log, peers with their trust weights,
  observe or enforce, addresses never to block), or takes the same answers
  as flags with `--non-interactive`, renders one short commented file
  through a single function, validates it with `config.Parse` and never
  replaces an existing file without consent (the old one is kept as
  `<file>.bak`). `obied self-check` runs nine read-only checks
  (configuration, identity, admin access, node, peers, clock, Fail2Ban,
  firewall, the operator's SSH session address), reports each as `ok`,
  `warning` or `problem` with the next step, as text or JSON, and exits 1
  on any problem (ADR 0027). For the web jails it reads the end of the
  access log and names a proxy that hides the visitors (ADR 0049).
- **Command-line help and messages.** Each tool has one command registry in
  `internal/cli` (task group, summary, synopsis, description, examples);
  the flags stay in each command's `flag.FlagSet`. Help, the grouped
  overview, the manual pages, the bash, zsh and fish completion and the
  generated [command-line reference](documentation/operations/cli.md) all
  render from it; `packaging/gendocs` writes them for the release, and
  `TestEveryCommandIsDocumented` refuses a command without a summary, an
  example that parses or a documented default. Help goes to standard
  output (exit 0), a usage mistake is one line on standard error (exit 2).
  An error a user can hit is a `problem` with a stable ID: what went wrong,
  why and the next steps, one `Why:`/`Next:` line each; log lines carry the
  next step in a `next` attribute. Every problem ID and every constant
  warning or error log message is listed in
  [the message inventory](documentation/operations/messages.md)
  (`TestMessageInventory`). Output uses RFC 3339 UTC times and no colour;
  every listing has `--json`, and long listings show a summary and at most
  `--limit` rows (ADR 0028).
- **Mesh.** The `mesh` subsystem runs a go-libp2p host under the node
  identity (through a `crypto.PrivKey` adapter, so the private key still never
  leaves `internal/identity`), listening on `mesh.listen` over TCP and QUIC
  (IPv4 and IPv6 by default) with Noise, yamux, a connection manager
  and a resource manager (`limits.go`). Their limits are go-libp2p's own with
  water marks 32/128, unless `mesh.connections` sets them for a hub; with
  `mesh.relay_peers` the hub then sends every event to all its peers
  (ADR 0055). In an open mesh that lists peers, `room.go` keeps a quarter of the
  inbound connections for these, closes a stranger's when a listed peer needs
  the place; in every mesh it ends handshakes that hang while others wait
  (ADR 0058). It
  is ready once it listens; zero connected peers is a valid, degraded state
  shown in the status detail, never "not ready". Every `mesh.bootstrap` peer
  is dialed at start, or once a reload adds it, and redialed whenever it is disconnected, with
  exponential backoff (1 s up to 5 min, equal jitter). Every peer the configuration names is protected from
  connection trimming. `obiectl peers` (`GET /v1/peers`) lists the connected
  peers with name and trust weight from `trust.publishers`, addresses,
  connected-since and ping latency. DHT, mDNS, relay, hole punching, NAT port
  mapping and the AutoNAT service are explicitly disabled (ADR 0007). One gate
  (`gate.go`), the host's connection gater and the validator's publisher
  check, admits everybody or, with `mesh.membership: closed`, only the peers
  in `mesh.bootstrap`, `trust.publishers` and the roster files; a refused
  peer is disconnected right after the handshake, and an event of an unlisted
  publisher is ignored. `Mesh.SetPeers` replaces all of this on a reload
  without touching other connections (ADR 0038). The admin package
  does not import `internal/mesh`: `obiectl` stays free of go-libp2p.
- **Gossip.** The mesh joins the GossipSub topic `obie/0.1/verdicts` through
  `internal/gossip`: messages carry no author or pubsub signature
  (`StrictNoSign`) and their ID is the event ID. A topic validator checks
  size, format, signature, clock, duplicates (`store.Seen`) and the
  `mesh.rate_limit` token buckets per publisher and per forwarding peer, in
  that order; invalid events are rejected (and penalise the forwarder
  through peer scoring), duplicates and rate-limited events are ignored,
  accepted ones are stored and relayed. `Mesh.Publish` stores an event of
  the node with `store.PutOutgoing`, which also queues it on disk; the node
  sends the queue at the pace of `mesh.send_limit` (below what peers accept
  and GossipSub's per-peer queue), withdrawals before verdicts, while a peer
  is on the topic, and leaves out what is about to expire (`Mesh.Held`,
  `Mesh.Backlog`, `Mesh.TopicPeers`; ADR 0050). Never publish past the queue:
  peers ignore for good what comes too fast. Outcomes are counted in
  `obie_events_received_total` and reported through the `gossip.Metrics`
  interface (ADR 0009).
- **External peers.** With `external.listen` the node has a second `mesh.Mesh`
  (`external`): its own libp2p host and topic, always closed. The two share the
  store and nothing else; a peer in `external.peers` is excluded from the first
  whatever else lists it. A publisher with `external: true`, on nodes without such
  a group, may not connect either, but its events are taken in when a hub
  delivers them (ADR 0057). Only `internal/external` moves events between them,
  after `gossip` stored them: it asks the policy (`external.export` and the
  publisher's `export`, `external.import`), records the crossing in the store
  *before* it sends, and passes a revocation if and only if its verdict was
  recorded. Never connect the hosts, publish on the external one
  (`gossip.Options.OnlyPass`) or relay between them in another way. With
  `mesh.publish: false` the node's verdicts go to `store.PutLocal` and never
  into the outgoing queue (ADR 0056).
- **Retention and erasure.** A new store of addresses must obey
  `node.retention` and be covered by `obiectl erase`: `daemon.eraser` withdraws
  the node's own verdicts, then erases `store`, the firewall, `tally` and
  `audit`, in this order. In `internal/store`, ask `DB.expiry` and `DB.expired`
  when an event ends, never the event itself. List the store in
  `documentation/operations/privacy.md` (ADR 0051).
- **Decision.** The `decision` subsystem (registered right after `store`)
  subscribes to the store's change notifications, re-evaluates changed
  indicators on one worker goroutine and keeps the decision of every
  indicator with active verdicts. Evaluation is a pure, deterministic
  function (`decision.Evaluate`): only active `ban` verdicts of publishers
  with weight > 0 contribute; `block` iff score ≥ `decision.threshold` and
  contributors ≥ `decision.quorum`, or — with `decision.local_autoblock` —
  when this node itself reported a ban. A block expires with the latest
  contributing verdict, capped at `decision.max_ttl` from evaluation and
  refreshed while its verdicts live. `Engine.Subscribe` streams
  added/updated/removed block changes with their cause for the enforcer.
  `obiectl explain <ip>` (`GET /v1/decisions/{indicator}`) shows every
  publisher's weight, confidence, contribution and reason, score vs
  threshold, count vs quorum and the final decision; `obiectl decisions`
  (`GET /v1/decisions?state=block`) lists them (ADR 0011). The kept
  decisions live in one slice with a key index, each with its active
  verdicts' publishers and categories (reason and protocol, interned), so
  a pass over all of them reads memory in order; `Engine.Browse` filters,
  sorts and pages them for the console in one such pass under the read
  lock, keeping only the page (ADR 0022); `Engine.Verdicts` pages their
  active verdicts the same way, by indicator key and publisher (ADR 0023).
- **Sovereignty.** `internal/sovereignty` builds the effective allow-list —
  built-in ranges (loopback, RFC 1918, CGNAT, link-local, ULA, multicast,
  unspecified, broadcast, IPv4-mapped, documentation), `allowlist.cidrs`,
  every interface address and the IPs of `mesh.listen` (a public IP behind
  NAT goes into `allowlist.cidrs`), the IPs named in `mesh.bootstrap` (DNS
  names resolved; not a peer's other addresses, ADR 0042),
  `allowlist.files` (one IP/CIDR per line), the addresses of
  `allowlist.hosts` and the provider sets of `allowlist.sets`, which the
  daemon resolves and reads again every `allowlist.refresh_interval` and
  whose last known state it keeps in `<state_dir>/allowlist.json`
  (ADR 0046; bootstrap names that do not resolve keep their last known
  addresses in the same way) — and judges an indicator
  against it and the stored overrides, first match wins: force-allow
  (overlapping) > built-in/own/bootstrap entry (overlapping) > force-block
  (exact indicator) > `allowlist.cidrs`/files/hosts/sets entry (overlapping) > the
  trust-weighted decision. Allow-listed indicators get state `allowed`;
  a force-block needs no verdicts and lasts until its override ends,
  capped at `decision.max_ttl` and refreshed. `obiectl allow|block <ip|cidr>
  [--ttl] [--note]`, `obiectl overrides` and `obiectl unoverride`
  (`GET/POST /v1/overrides`, `DELETE /v1/overrides/{indicator}`) manage the
  overrides; `obiectl explain` names the rule, its source and the match.
  The allow-list remembers what it loaded from each file (entries and
  SHA-256) and the addresses it could not determine (unresolved bootstrap
  names, unlisted interfaces); `CheckFile` reads a file again reporting
  every rejected line, without loading it (ADR 0024).
- **Modes and reload.** `internal/enforce.Gate` subscribes to the block
  change stream and is the only path to the enforcer: in `observe`
  (default) it logs every change and notifies nothing, in `enforce` it
  notifies the reconciler; switching applies or withdraws the current
  blocks. The mode is set only in the configuration (`obiectl status` shows it first). SIGHUP
  and `POST /v1/reload` (`obiectl reload`, the unit's `ExecReload`), served one
  at a time by the same loop, re-read the configuration, the roster files and the allow-list files and apply
  `node.mode`, `mesh.bootstrap`, `mesh.membership`, `roster`, `trust`,
  `decision`, `allowlist` and `console` at once; an invalid configuration,
  roster or allow-list file is logged and the running one kept. The call
  answers with the keys applied and those needing a restart, or every
  problem of all these files (ADR 0048), after a pass of the reconciler (ADR 0045);
  changes to other keys are logged as needing a restart (ADR 0013).
  `config.Settings` lists every key with a one-line summary, whether a
  reload or only a restart applies it, and whether it is secret; a test
  keeps it equal to `Config` and the configuration reference. The peers of
  the roster files are added to `trust.publishers` and `mesh.bootstrap` by
  `config.File.Effective`, which the node runs with (ADR 0038). The
  reloader copies exactly the keys it marks `reload` and keeps the running
  `config.File` — the configuration with the keys its file set — in its
  load record (ADR 0024).
- **Enforcement.** The `enforce` subsystem (`internal/enforce.Reconciler`,
  registered right after `decision`) makes the backend's entries match the
  gate's blocks: at start, ~250 ms after a block change or mode switch and
  every `enforce.reconcile_interval`, it computes the desired entries
  (unexpired address/CIDR blocks; allow-list re-checked right before
  apply — protected entries always refuse, `allowlist.cidrs`/files unless
  force-blocked; at most `enforce.max_entries`, highest score first),
  diffs them against `Enforcer.List` and applies the minimal add/remove.
  Every entry carries its remaining timeout, so the backend expires it
  even if `obied` dies. In `observe` it never sets up, lists or applies —
  it tears the backend down once — and its status says `observing`. A
  failed pass is retried with backoff (1 s up to the interval) and makes
  `/readyz` answer 503. `dryrun` (default) keeps entries in memory and
  logs every add/remove as JSON. `obiectl enforced` (`GET /v1/enforced`)
  lists the applied entries (ADR 0014). After every successful pass the
  reconciler keeps an immutable `Snapshot` — the mode, the entries the
  backend holds after it, the skipped and deferred ranges — whose
  `Lookup` tells for any range whether its own or a wider entry applies
  it, or why not, in O(log entries) (ADR 0022).
- **Boot.** `obied` starts after `network-online.target`, so
  `obied-restore.service` runs `obied restore-firewall` before
  `network-pre.target`: `daemon.RestoreFirewall` opens the stopped node's
  store, runs the decision engine, the gate and one reconciler pass, and
  exits. Interface addresses and those of peers' names come from
  `<state_dir>/addresses.json`, which every start and reload writes
  (`sovereignty.Learned`); if one is missing, it applies nothing
  (ADR 0042).
- **Local verdicts.** `internal/verdicts` turns a local detection into a
  signed `indicator.verdict` (`obiectl report`, `POST /v1/reports`): defaults
  confidence 0.8, action `ban` and TTL `decision.default_ttl`, capped at
  `decision.max_ttl`. `evidence_lines` are hashed (`sha256` over the lines
  joined with `\n`) into `evidence.log_hash` and dropped — never stored,
  published or logged. Non-public indicators and those that overlap the
  decision engine's current allow-list — own and bootstrap addresses,
  `allowlist.*`, as it stands now —
  are refused with 422 (ADR 0041). A report on an indicator this node already
  has an active verdict on refreshes it (new ID and expiry, cumulative
  counts); within 60 s of the last verdict a report is coalesced into the
  next refresh. `obiectl revoke` (`POST /v1/revocations`) withdraws this
  node's own active verdict by event ID or indicator (404 if there is none);
  `obiectl indicators` and `obiectl show` (`GET /v1/indicators[/{indicator}]`)
  list the active verdicts. Events are signed through the node identity
  (`obieproto.SignWith`) and published with `Mesh.Publish`. Every admin API
  request is checked against the peer's `SO_PEERCRED` credentials: only
  root, obied's own user and members of `admin.socket_group` get past 403
  (ADR 0012), and members of the optional `admin.read_only_group` for the
  calls of the class `read` (ADR 0048).
- **Stable admin API.** `internal/admin/calls.go` declares every call with its
  access class and whether other programs may rely on it; the router serves no
  other. `internal/admin/apidoc` makes the OpenAPI description
  `documentation/spec/admin-api-1.openapi.json` of it, and tests keep that
  equal to the code, compatible with what was published, and true for a
  running node. `GET /v1/status` has the digest and load time of the running
  configuration, the last reloads and the keys that wait for a restart, from
  the reloader's load record (ADR 0048).
- **Web console.** `internal/console` is the subsystem `console`, registered
  first: it starts before and stops after every other subsystem, so it can
  show the node starting and shutting down, and its views must cope with
  subsystems that are not running. Its `Start` never fails and it is always
  ready: a console that cannot listen is logged (`console not started; the
  node runs without it`) and shown in its status detail. A reload applies
  `console.enabled` and `console.listen` through `Console.Apply` without
  restarting anything else. `console.listen` must be a loopback IP; the
  server re-checks the bound address. Every request passes, in order, the
  `Host` check (loopback literal or `localhost`: DNS rebinding), the
  local-user check (`internal/peercred`: the admin API's policy, the client
  socket's owner read from `/proc/self/net/tcp{,6}`) and the Fetch
  Metadata/`Origin` check; every response carries a CSP that allows only
  the console's own origin and no inline code. Pages need a session: an
  HMAC-signed, `HttpOnly`, `SameSite=Strict` cookie (12 h) obtained by
  posting the token, which `obied` keeps in memory only and replaces on
  `POST /v1/console/token` (`obiectl console --rotate`) and on every
  restart. Views are a path, a title and a template in the view list; the
  navigation lists exactly that list. Every page shows the node's health
  (starting, ready, degraded, shutting down) derived from the lifecycle
  statuses, refreshed by a small script (ADR 0019). The overview at `/`
  reads the node through `console.Node.Facts`, which the daemon fills with
  cheap reads only — `Mesh.PeerCounts`, `Engine.Counts` (taken with the
  metrics after every evaluation pass), the reconciler's `Status`, the
  store's overrides and counters, the reloader's record of configuration
  loads — and decides from each owning subsystem's lifecycle state
  whether a number is available. It raises attention conditions after a
  2-minute startup grace and links a number to its view only once that
  view exists. A view may declare a fragment under `/api/` that renders its
  refreshing region alone; the script swaps it in from an inert
  `DOMParser` document with every health poll (ADR 0020). The peers view
  at `/peers` reads `console.Node.Peers`: `Mesh.KnownPeers` (the
  `mesh.bootstrap` and `trust.publishers` peers and the connected ones,
  with the last-seen time and last failed dial the mesh keeps for
  configured peers, and the outcomes of the events each peer sent in the
  last hour, tallied by `gossip.Tally` from the validator's observer) and
  `Engine.PublisherCounts` (active and counting verdicts per publisher,
  kept incrementally with the decisions); it filters, sorts and pages on
  the node. A view may serve item pages below its path: `/peers/{id}`
  adds the verdicts the node holds from that publisher, read on request
  with `store.DB.PublisherVerdicts`, which walks the verdict keys and
  decodes only that publisher's records (ADR 0021). The decisions view at
  `/decisions` reads a page through `console.Node.Decisions`
  (`Engine.Browse`, the reconciler's snapshot for the firewall column and
  filter) when it opens; its refreshing region only compares the engine's
  `Generation` and the snapshot's sequence. `/decisions/{address or
  network}` (an item whose ID is the rest of the path) re-evaluates the
  range with `Engine.Explain` on every refresh, with the decisions on the
  networks around it (`Engine.Covering`, by key lookups). The firewall
  view at `/enforcement` refreshes the reconciler's status and snapshot and
  reads `Reconciler.Entries` when it opens (ADR 0022). The verdicts view at
  `/verdicts` reads `console.Node.Verdicts` when it opens: a page of
  `Engine.Verdicts` with the page's events from `store.DB.ActiveVerdicts`,
  or a page of the verdicts that ended from `store.DB.EndedVerdicts`,
  which walks the keys of the `h/` keyspace (indicator, publisher and
  category are in the key) and decodes only the page, and the totals per
  publisher from `Engine.PublisherCounts` and `store.DB.EndedCounts`
  (ADR 0023). The overrides, allow-list and configuration views read
  `console.Node.Rules` when they open: the overrides in effect from
  `store.DB.Overrides` (each force-block judged with `sovereignty.Judge`
  to say what beats it) or the expired ones from
  `store.DB.ExpiredOverrides` (the `h/o/` keyspace, 7 days); the engine's
  running allow-list with each of its files read again by `CheckFile`, and
  the lookup judged like the engine judges; the running configuration from
  the reloader's load record, with the file on disk loaded, validated and
  compared key by key (ADR 0024). The operator actions at
  `/actions/{allow,block,unoverride,report,revoke}` go through
  `console.Node.Actions`, which the daemon implements with the admin API's
  exported request checks (`OverrideRequest.Check`, `ReportRequest.Check`,
  `RevocationRequest.Check`), `verdicts.Service.Check`,
  `store.CheckOverride` and the very override and audited verdict services
  of the admin API. `GET` shows the form, then the confirmation, whose
  consequence `decision.Engine.ExplainWith` computes from the inputs the
  action would leave; the `POST` checks the session itself (an ended one
  changes nothing and returns to the confirmation after signing in),
  compares a fingerprint of the address's override and own verdict under
  one lock for all tabs (409 if stale), carries the action out,
  `Engine.Flush`es the change and redirects back with an outcome kept in
  memory under a random ID. Action pages refuse cross-site and same-site
  navigations; `console.actions` (default `true`, reload) switches them
  off (ADR 0026).
- **Observability.** Metrics are defined in the package that updates them
  and registered on the Prometheus default registry, which `internal/ops`
  serves; label values come from closed sets only (the admin endpoint label
  is the route pattern, never the path). With `audit.path` set, the `audit`
  subsystem (registered after `store`) appends one ECS JSON line per
  decision change: the engine's block changes (`block-added|updated|removed`)
  and transitions to `allowed` (`Engine.SubscribeTransitions`), override
  changes, local reports and revocations, the mesh's peer connections
  (`mesh.Options.Connections`), and the reloader's reloads and mode
  changes; startup state is not recorded. SIGHUP reopens it before the
  reload. The `audit.Log` exists without `audit.path` too: it numbers every
  record and keeps the last 10,000 in memory under the lock that appends
  them to the file (opened read-write), so the console's timeline at
  `/activity` (`console.Node.Activity`) reads the file backwards from a
  mark — the last record number and the file's size — and its live feed
  (`/api/activity?after=`) continues from memory after that number
  (ADR 0025). An operator action's request carries its origin in its
  context (`audit.WithOrigin`): the admin API attaches `admin-api` and the
  `SO_PEERCRED` UID, the console `console` and the socket table's; the
  override and verdict services write it as `obie.origin`, `user.id` and
  `user.name` (ADR 0026). With `node.retention` the log renames its file
  after an eighth of the limit and removes older records from the files next to
  it (ADR 0051). Operator documentation, collector
  snippets and a Grafana dashboard are in `documentation/operations/`
  (ADR 0015).
- **End-to-end test.** `test/e2e` runs four complete nodes in one process
  through `daemon.Run`, each from its own configuration file, store, admin
  socket and libp2p host on `127.0.0.1` port 0, and drives them only
  through the admin API, `/metrics` and the mesh. What a test needs beyond
  the configuration file — documentation-range indicators on every layer,
  an ops port chosen by the OS, the bound addresses, an nftables network
  namespace per node — is in `daemon.Options.Testing`, which production
  leaves zero and the configuration cannot reach. Timing is asserted by
  polling with deadlines, never by sleeping (ADR 0016).
- **Resource limits.** Every input a peer or client controls is bounded:
  GossipSub RPCs (64 KiB), events per publisher and per peer (token
  buckets), stored verdicts (`store.max_indicators`; one that matters less
  makes room, never this node's own or, for a new one, a block in place:
  ADR 0054), admin request bodies (413) and
  HTTP headers, and the time of every HTTP request (ADR 0017).
  `internal/memory` relates `store.max_indicators` and `node.memory_limit`
  to the server's memory for the setup and the self-check (ADR 0047).
- **Quality gate.** `make ci` (gofmt check, `go vet`, golangci-lint,
  race-enabled tests, govulncheck, actionlint on the CI workflows) must pass
  before every commit. Tool versions are pinned in the `Makefile`. The CI
  pipeline (`.gitea/workflows/ci.yml`, mirrored byte-identical to
  `.github/workflows/ci.yml`) runs the same `make ci` on every pull request and
  every push to `develop`/`main`, plus a linux/amd64 + arm64 build matrix.
- **Origin of a release.** The private release key is never in CI. With a
  public key in the repository, a release stays a draft and `latest` where it
  is until the maintainer has signed the checksums and the image's digests
  (ADR 0052); without one, a release says that it is not signed. Base images
  and the actions of the release workflow are pinned by digest.
- **Released versions.** A schedule scans the published archives and images of
  every supported version, independent of commits; every finding gets an
  assessment in `security/` (ADR 0053).

## Website

`website/` holds OBIE's public website (landing page, inquiry form, legal
pages). It is a separate product from the node: no Go code imports it, it
has its own build (`website/Makefile`) and gate (`make -C website ci`, the
`website` CI job), and the root `make ci` does not touch it
([ADR 0010](documentation/adr/0010-website-stack-and-build.md)).

- **Front end:** Angular (standalone components, strict TypeScript, SCSS) in
  `website/frontend/`, prerendered to static HTML at build time; no Node
  runtime in production and no third-party requests from the browser.
  Landing page copy lives in one typed content file; fonts are self-hosted;
  colours, spacing and type come from design tokens with light and dark
  themes ([ADR 0012](documentation/adr/0012-landing-page-content-and-design-system.md)).
- **Back end:** Spring Boot 3 on Java 21 in `website/backend/` (package
  `org.obie.website`, Maven wrapper). It serves the prerendered pages as
  static resources, the API under `/api/**` and Actuator health at
  `/api/health`; unknown URLs get a real 404 page, not the index.
- **Build and deployment:** the build produces one artefact,
  `website/backend/target/obie-website.jar`, which contains the front end and
  runs with `java -jar` on port 8080. See
  [`website/README.md`](website/README.md) for the commands.

## Future work

Deliberately out of scope for v0.1, recorded here so the current design does
not preclude them:

- **Key rotation statements.** A node can only replace its key
  (`obied keygen --force`), which gives it a new peer ID that every trusting
  peer must re-enter. A later release adds a statement signed by the old key
  that vouches for the new one, so peers can carry trust weights over.
- **Peer discovery and NAT traversal.** v0.1 only connects to the static
  `mesh.bootstrap` peers and to peers that dial in. A Kademlia DHT for peer
  discovery, mDNS for LAN discovery, and circuit relay with hole punching
  (plus AutoNAT and NAT port mapping) for nodes behind NAT are planned for
  later releases; they are deliberately disabled in the host today.
- **Organisational identity.** v0.1 knows only per-node peer IDs. Binding
  nodes to an organisation (for example by a DNS domain challenge), and
  quorum rules over distinct organisations, follow in a later release.

## Deviations from the whitepaper

v0.1 deliberately narrows the whitepaper to a shippable core:

| Whitepaper                                        | v0.1 baseline                                               |
|---------------------------------------------------|-------------------------------------------------------------|
| Kademlia DHT discovery                            | Static bootstrap peers                                      |
| Per-protocol topics (`obie.v0.ssh`, …)            | Single GossipSub topic `obie/0.1/verdicts`                  |
| Computed multidimensional peer reputation         | Operator-assigned per-publisher trust weights               |
| ASN / organisation diversity quorum (3 each)      | Distinct-publisher quorum (default 2)                       |
| OPA/Rego policy engine                            | Built-in weighted-score decision with allow-list            |
| JSON or CBOR/COSE events                          | JSON only, JCS-canonicalised, Ed25519-signed                |
| RocksDB/BadgerDB, CRDTs                           | BadgerDB v4, no CRDTs                                       |
| nftables, eBPF, Fail2Ban shims                    | `nftables` and `dryrun` enforcers                           |
