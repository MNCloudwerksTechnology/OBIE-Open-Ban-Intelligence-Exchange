# Performance and hardening results

This page records the evidence that an OBIE node is safe to run exposed to
the internet and to misbehaving peers: the fuzzing campaign, static
analysis, the resource limits and the soak test. The design is recorded in
[ADR 0017](../adr/0017-hardening-and-resource-limits.md). Refresh the
numbers before every release.

## Test machine

| | |
|---|---|
| Date | 2026-09-28 |
| Version | `factory/agent/planner-1667` (WP-1667) |
| CPU | AMD Ryzen 9 7950X3D, 16 cores / 32 threads |
| Memory | 124 GiB |
| OS | Linux 7.0 (x86_64) |
| Go | 1.26.7 |

## Fuzzing

Every target ran for 10 min 30 s (`-fuzztime=10m30s -parallel=4`), all
seven at once. None failed, so no regression corpus entry was needed; the
CI job `fuzz` runs each for 30 s on every pull request (`make fuzz
FUZZTIME=30s`).

| Target | Package | Input | Executions | Result |
|---|---|---|---:|---|
| `FuzzDecode` | `pkg/obieproto` | event decoding and validation | 20.6 M | pass |
| `FuzzVerify` | `pkg/obieproto` | signature verification | 18.2 M | pass |
| `FuzzTransform` | `pkg/obieproto/internal/jcs` | JSON canonicalization | 32.6 M | pass |
| `FuzzParse` | `internal/config` | configuration file | 7.3 M | pass |
| `FuzzRequests` | `internal/admin` | admin API bodies, paths and queries | 2.4 M | pass |
| `FuzzParseEntry` | `internal/sovereignty` | allow-list entry (IP or CIDR) | 6.6 M | pass |
| `FuzzParseFile` | `internal/sovereignty` | allow-list file | 6.5 M | pass |

Reproduce with `make fuzz FUZZTIME=10m`. `FuzzRoster` (`internal/config`,
roster files) was added later and ran for 20 s with 2.1 M executions, pass.

## Static analysis

| Tool | Result |
|---|---|
| gosec (in golangci-lint, `make lint`) | 0 issues |
| gosec standalone, `-tests -tags soak` | 0 issues; every suppression is a `#nosec G… -- reason` on its line |
| govulncheck (`make vuln`) | no vulnerability reachable or in an imported package |

Found and resolved: `go.opentelemetry.io/otel` (pulled in by Badger) was
raised from v1.37.0 to v1.46.0 for GO-2026-5506 and GO-2026-5158. Open:
GO-2026-5932 (`golang.org/x/crypto/openpgp` is unmaintained) has no fix;
the package is not imported, so it only shows at module level.

## Resource limits

Each limit is verified by a test that runs in `make ci`.

| Limit | Value | Test |
|---|---|---|
| GossipSub RPC size | 64 KiB (16 × `MaxEventSize`) | `internal/gossip` integration tests |
| Events per publisher / per peer | `mesh.rate_limit`, default 10/s (burst 50) / 50/s (burst 250) | `internal/gossip` validate and integration tests |
| Stored verdicts | `store.max_indicators`, default 1,000,000; one that matters less is evicted, never this node's own ([a full store](#a-full-store)); `obie_store_evictions_total`, `obie_store_trusted_losses_total` | `TestCapBoundsFloodFromTrustedPeer` and the other `TestCap…`, `TestFullStoreMakesRoom` in `internal/store`; `TestFullStoreKeepsAgreedBlocks` in `internal/daemon` |
| Verdicts kept after they ended | of other publishers a tenth of `store.max_indicators` (at least 1,000) revoked and as many expired ones, for `store.ended_retention` (default 30 days) after their expiry; beyond it only this node's own are kept; `obie_store_ended_verdicts` | `TestEndedVerdictsAreCapped` in `internal/store` |
| Admin request bodies | 1 MiB (reports, revocations), 16 KiB (overrides); 413 beyond | `internal/admin` |
| HTTP timeouts and headers | read header 5 s, read 10 s, write 30 s, idle 60 s, headers 16 KiB, on every server | `internal/httpserver` |

## Cost of durable writes

This node's own reports, withdrawals and overrides are synced to disk before
they are confirmed; verdicts of peers are not
([ADR 0037](../adr/0037-durable-writes-and-full-disks.md)). Measured on an
NVMe SSD with ext4, 1,000 events one after another:

| Event | Mean | 99th percentile |
|---|---|---|
| of a peer | 0.02 ms | 0.05 ms |
| of this node, synced | 2.3 ms | 6.7 ms |

On your disk: `TMPDIR=<directory on it> go test -run '^$' -bench BenchmarkPut
-benchtime 1000x ./internal/store`.

## How many attacks a node can report

How fast does a node take new reports of its own, and does that depend on how
many it has reported already? Measured on 2026-12-24 on a virtual machine with
two processor cores (of an AMD Ryzen 9 7950X3D) and Debian 13, in enforce mode
with nftables and three connected peers, the store and the firewall limited to
75,000 entries. The reports, each on another address, came over the admin
socket, in the last row through `obiectl`:

| Own reports held | none | 10,000 | 50,000 |
|---|---:|---:|---:|
| As fast as possible, 8 at a time | 1,870/s | 1,620/s | 1,120/s |
| As fast as possible, one after another | 1,680/s | 1,430/s | 870/s |
| Offered 250/s: accepted | 250/s | 250/s | 249/s |
| Processor meanwhile (100 % is one core) | 25 % | 45 % | 100 % |
| `obiectl report`, one after another | 101/s | 106/s | 74/s |

- **A script that runs `obiectl` for one address after the other** gets no
  further than about 100 a second, however few reports the node holds: each run
  starts a program. Run several at a time, or use the
  [admin API](automation.md) over one connection.
- **The disk comes first on most servers.** Each report is
  [synced](#cost-of-durable-writes) before it is confirmed, one after the other.
  The virtual disk here took 0.36 ms for that. An SSD that takes 2.3 ms allows
  about 430 a second, whatever else the table says.
- **More blocks cost more processor time.** While reports come in, the node
  brings the firewall up to date up to four times a second, and every time it
  reads and compares all entries. With 50,000 blocks that keeps about one core
  busy, which on two cores the reports have to share.
- **Before, the rate fell further:** with 50,000 reports to between 490 and
  720 a second, 8 at a time. The node counted all its decisions anew for its
  metrics after every report, and sorted the blocks in a slow way.
- **On a 1 GB server** the limits that `obied setup` proposes allow 26,000
  verdicts. Once 50,000 were reported, every new one replaced an older one, and
  little memory was left to spare: the node took 400 to 470 a second, and
  250 a second kept one and a half cores busy.
- **Blocks here come first, peers later.** The node blocks a reported address
  at once, and sends its reports to its peers at the pace they accept, 8 a
  second by default
  ([events waiting to be sent](monitoring.md#events-waiting-to-be-sent)). In a
  large attack that pace decides when peers hear of an address, not this rate.

## Graceful degradation

- A full or read-only disk stops the store, not the node: it runs, enforces
  and takes overrides on, and stores verdicts again once there is space.
  Tested on a full file system of its own (`TestFullDisk` in
  `internal/store`), as are the messages of a start on one
  (`TestOpenErrorNamesTheDisk`).
- A damaged store stops `obied` at start with `event store is corrupt`,
  the damaged file and the remedy (restore a backup, or move the directory
  aside). Tested for damaged, truncated and missing MANIFEST, key registry,
  value log and tables (`TestStartDetectsCorruption`, `TestRunRefusesCorruptStore`),
  and against random damage of every file (`TestStartNeverCrashesOnDamage`);
  a store copied while open, as a crash leaves it, still opens
  (`TestStartOpensStoreAfterCrash`).
- With every peer gone a node stays ready, reports locally and blocks what
  it reports itself (local autoblock), and unblocks on revocation
  (`TestMeshDownKeepsLocalProtection` in `test/e2e`).

## Soak test

`make soak`: three complete nodes in one process that trust each other,
50 unique reports per second (10 % bans, the rest watches) spread evenly,
verdicts living 2 minutes, for 30 minutes. `mesh.rate_limit` is raised to
50 events/s per publisher (burst 250) and 100 per peer (burst 500), because
each node publishes 50/3 per second, above the default of 10. See
[CONTRIBUTING.md](../../CONTRIBUTING.md#soak-test).

| Criterion | Bound | Result |
|---|---|---|
| Reports sent | 90,000 | 90,000, 0 failed |
| Deliveries (each event to the 2 other nodes) | all | 180,000, 0 missing, 0 rate-limited |
| Propagation, report to stored on another node | p99 < 2 s | p50 1 ms, p99 1 ms, max 25 ms |
| Live heap without Badger caches, median 5–10 min → last 5 min | ≤ +20 % | 98.0 → 107.2 MiB, **+9.4 %** |
| Goroutines after warm-up | no growth | 327 throughout |
| Goroutine leaks after the nodes stopped | none (goleak) | none |

Memory of the whole test process (three nodes and the test), sampled
every 30 s after a garbage collection:

| Time | Live heap without caches | Badger caches | Largest reading |
|---:|---:|---:|---:|
| 5 min | 94.0 MiB | 16.1 MiB | 110.6 MiB |
| 10 min | 99.0 MiB | 41.6 MiB | 320.7 MiB (flush) |
| 16 min 30 s | 107.6 MiB | 79.4 MiB | 187.1 MiB |
| 17 min | 97.5 MiB | 3.2 MiB | 100.7 MiB |
| 25 min | 103.2 MiB | 56.3 MiB | 159.9 MiB |
| 30 min | 107.9 MiB | 87.9 MiB | 197.3 MiB |

How to read it:

- **Badger's block and index caches** (32 + 16 MiB per node) fill as the
  nodes read their tables and empty when compaction deletes tables (17
  min): a sawtooth bounded by their configured sizes. The test measures
  the heap without them (`store.DB.CacheBytes`).
- **Memtable flushes** briefly hold the table they build, about 60 MiB per
  node; the three nodes flush together because they get the same load, so
  single readings reach 275–345 MiB. The test takes the smallest of three
  readings 2 s apart; the table keeps the largest. At this load a node
  needs about 85 MiB of Go heap with full caches (a third of the process
  above), plus up to 60 MiB while it flushes; its RSS is higher than
  its heap.
- **The remaining drift** (about 10 MiB over 20 minutes for three nodes)
  comes from the caches' own bookkeeping (ristretto's per-entry maps,
  which their cost does not count) and follows their sawtooth; the
  decision engine, the gossip caches and the store hold a steady working
  set of about 9,000 verdicts per node.

While these tests were written, goleak found two goroutine leaks,
both fixed (ADR 0017): Badger's goroutines after a failed open of a
damaged store, and libp2p's swarm when no listen address could be bound.

## Resource usage of one node

What one node costs to run, as the
[capability overview](../capabilities.md#resources) reports it. `make
resources` (`TestResources` in `test/resources`, build tag `resources`)
starts three `obied` processes on 127.0.0.1 that trust each other (weight
0.8, threshold 1.2, quorum 2) and measures the first, A. A runs in
enforce mode with the `dryrun` backend, keeping every block without a
firewall, and writes an audit log. The two others report the same public
addresses at 100 reports per second each, so A receives 200 verdicts a
second and blocks every address. Every node runs with `GOMAXPROCS=1`, as
on a host with one processor core, and with rate limits raised to let the
load through. The test reads A's resident memory (RSS), its peak in each
phase and its CPU time from `/proc`, and the disk blocks of its state
directory and audit log.

Run on 2026-09-29 on the test machine above (AMD Ryzen 9 7950X3D, Linux
7.0), `obied` built from `1b3edc3`, the code of the upcoming 0.1.0, up
to the verdicts a node keeps by default (`make resources
RESOURCESVERDICTS=10000,100000,1000000`, 91 minutes). The CPU share of a
load phase is measured over its last 30 seconds of load:

| Phase | Verdicts held | Blocks | RSS | Peak RSS | CPU (share of one core) | State directory | Audit log |
|---|---:|---:|---:|---:|---:|---:|---:|
| idle for 2 min, 2 peers | 0 | 0 | 33 MiB | 33 MiB | 0.2 % | 0 MiB | 0.0 MiB |
| receiving 200 verdicts/s | 10,000 | 5,000 | 123 MiB | 123 MiB | 10.8 % | 15 MiB | 2.2 MiB |
| receiving 200 verdicts/s | 100,000 | 50,000 | 370 MiB | 491 MiB | 63.2 % | 65 MiB | 22.0 MiB |
| receiving 200 verdicts/s, 4,801 of them lost | 995,199 | 495,299 | 2,970 MiB | 3,675 MiB | 99.6 % | 633 MiB | 217.9 MiB |
| at rest for 2 min | 995,199 | 495,299 | 2,578 MiB | 3,039 MiB | 25.0 % | 633 MiB | 217.9 MiB |

`make resources` with its defaults, up to 100,000 verdicts, run the same
day on the same build, gave the same numbers within 8 %, and at rest for
2 minutes with 100,000 verdicts: RSS 362 MiB, 2.5 % of a core, 65 MiB of
state and 22.0 MiB of audit log. How to read them:

- **Memory grows with the verdicts held**, by about 3 MiB per 1,000
  once the node is at rest: 362 MiB with 100,000 verdicts, 2.5 GiB with
  about 1,000,000, the default `store.max_indicators`. The peak while
  receiving is up to a third higher (3.6 GiB at the cap); size a server
  for the peak.
- **CPU per received verdict grows with the decisions kept.** After every
  batch of decisions, the engine counts all it keeps for its metrics
  ([Console](#console): 11 ms at 1,000,000), so the same 200 verdicts a
  second cost 10.8 % of a core at 10,000 verdicts, 63.2 % at 100,000 and
  the whole core near 1,000,000.
- **A node that cannot keep up misses verdicts.** On the way to
  1,000,000, A could no longer take in 200 verdicts a second, and 4,801 of
  the phase's 900,000 (0.5 %) never arrived: GossipSub drops what a full
  queue cannot take. Its peers do not send them again, so they never
  count on A.
- **At rest, the periodic work grows with what the node keeps:** 2.5 % of
  a core with 100,000 verdicts, 25.0 % with 1,000,000.
- **The firewall holds 100,000 blocks by default.** A decided 495,299
  blocks; beyond `enforce.max_entries` the blocks with the lowest score
  are left out and logged ([configuration](configuration.md#enforce)).
- **Disk:** the state directory took about 0.65 KiB per verdict (65 MiB at
  100,000, 633 MiB at 995,199), the audit log about 0.45 KiB per blocked
  address. Measured before block records named their contributing
  verdicts (`obie.contributors`, ADR 0032): each adds about 150 bytes to
  a block record, so a block of two publishers now takes about 0.75 KiB
  of audit log, about 370 MiB instead of 218 MiB for the blocks above.
- **The core is fast.** A small cloud server's core is slower, so expect
  higher CPU shares there, and a node that stops keeping up with fewer
  verdicts; memory and disk do not depend on the processor.

## On a server with 1 or 2 GB

Do the limits that `obied setup` proposes on a
[small server](setup.md#memory-on-a-small-server) leave enough memory for a
website and its database? Measured on 2026-12-24 on two virtual machines
with two processor cores each (of an AMD Ryzen 9 7950X3D) and no swap:

- **1 GB:** Debian 13, 967 MiB usable, with WordPress on Apache and MariaDB.
- **2 GB:** Ubuntu 24.04, 1,967 MiB usable, with WordPress on nginx and
  MariaDB.

Both ran `obied` of the coming release in enforce mode with nftables, an
audit log and the limits the setup chose. Two trusted peers reported the same
70,000 addresses, 140,000 verdicts in 10 minutes: more than five times what
the 1 GB node may hold. `mesh.rate_limit` was raised to let them through, and
`decision.threshold` lowered to 1.2 so that the two peers together block.
Every second a script read the node's memory and fetched the WordPress front
page.

| | 1 GB | 2 GB |
|---|---:|---:|
| `node.memory_limit` | 290 MiB | 590 MiB |
| `store.max_indicators` | 26,000 | 124,000 |
| `enforce.max_entries` | 26,000 | 100,000 |
| Verdicts held at the end | 26,000 (the limit) | 124,000 (the limit) |
| Peak RSS | 282 MiB (29 % of the memory) | 609 MiB (31 %) |
| of it the node's own data (anonymous memory) | 214 MiB | 502 MiB |
| Peak of the service with its cached files | 370 MiB | 655 MiB |
| Least memory still available on the server | 208 MiB | 972 MiB |
| Processor, average over the flood | 64 % of one core | 119 % of one core |
| State directory | 53 MiB | 73 MiB |
| Audit log | 62 MiB | 58 MiB |
| Processes ended for lack of memory | 0 | 0 |
| Restarts of MariaDB or `obied` | 0 | 0 |
| WordPress front page: median, 95 %, longest | 59, 115, 418 ms | 67, 135, 454 ms |

Without verdicts, the node on the 1 GB server used 44 MiB of memory (RSS),
under 1 % of a core and 1 MiB of disk; with 10,000 verdicts and 5,000 blocks,
130 MiB, 14 MiB of state and 4 MiB of audit log.

- **The share holds.** The node stayed below 40 % of the memory, cached
  files included. The kernel takes back the pages of those files when another
  program needs them.
- **The final build**, which also [counts what is dropped](#counting-what-is-dropped),
  was measured again on the 1 GB server with 107,000 verdicts in 8 minutes. It
  peaked at 324 MiB (34 %) for a moment and at 285 MiB in the readings taken
  every second, 373 MiB with cached files. No process was ended and every
  WordPress request was answered.
- **A full store forgets.** Once the 1 GB node held 26,000 verdicts, each new
  one replaced the one that expires first. One peer sent faster than the
  other, so in the end the node no longer held both verdicts on an address
  at the same time, and it blocked nothing: up to about 12,000 blocks before,
  none at the end. A flood from a trusted peer can do that on a server of any
  size; a lower limit makes it sooner. *Changed since:* such blocks
  [stay now](#a-full-store). Alert on `obie_store_trusted_losses_total`.
- **Reports of peers without trust** cost about the same. On the 1 GB server,
  96,000 verdicts of two peers with weight 0 in under 5 minutes took the node
  to 313 MiB at the most (32 %), ended no process and left every WordPress
  request answered (95 % within 77 ms).
- **Without the limits**, an earlier build on the 1 GB server peaked at
  374 MiB with 50,000 verdicts, and nothing would have stopped it there.

## Counting what is dropped

Every element of the nftables sets has a counter
([ADR 0044](../adr/0044-counting-what-blocks-drop.md)). Measured on the
[test machine](#test-machine) (32 CPUs, Linux 7.0) with 100,000 entries in a
network namespace of its own, four runs each:

| | Without counters | With counters |
|---|---|---|
| Add all entries | 0.37 to 0.48 s | 0.46 to 0.52 s |
| List all entries | 0.42 to 0.72 s | 0.70 to 1.02 s |
| Kernel memory for the counters | none | 25 MiB |

The kernel keeps a part of each counter per CPU, so on a server with few CPUs
the memory is a fraction of that. Entries are listed once per
`enforce.reconcile_interval` (10 seconds by default).

Adding the counts up takes `obied` 15 ms per pass over 100,000 entries, of
which every tenth dropped something, and about 180 bytes of memory per entry.
Saving 100,000 new blocks at once takes 0.2 s. `go test -bench . -run '^$'
./internal/tally` measures these.

## A full store

A store that holds `store.max_indicators` verdicts keeps those that blocks
need and takes a new one only in place of one that matters less
([ADR 0054](../adr/0054-what-a-full-store-keeps.md)). Measured on the test
machine above on 2026-12-24 with 1,000,000 verdicts on disk, half of them two
each on an address and half alone:

| Step | Cost |
|---|---:|
| Storing a verdict that replaces another | 50 µs |
| Refusing one for which there is no room | 21 µs |
| Memory of the index that finds the one to replace | 179 MiB |
| Reading the index at the start | 5.6 s |
| Ranking all verdicts anew after a reload | 0.3 s |

With 100,000 verdicts a node took as much memory as before the index, within
the spread of the measurement (426 and 422 MiB at rest, `make resources`).
On a mesh of real nodes with `store.max_indicators: 400`, two peers reported
the same 250 addresses, one at more than twice the speed of the other and 300
more. Before, the blocks rose to about 130 and fell to none; now they rise to
200, which is what 400 verdicts can hold, and stay.

`go test -bench FullStore -benchtime 20000x -run '^$' ./internal/store`
measures these.

## Console

The console's decisions list reads its page on the node, in one pass over
the decisions the engine keeps, under the engine's read lock
([ADR 0022](../adr/0022-console-decisions-and-firewall.md)). Measured on
the test machine above on 2026-09-28 (WP-1685), Go 1.26.7, with 1,000,000
kept decisions — a tenth networks, a fifth IPv6, a third blocks, four
reason categories, eight publishers — for a page of 50:

| Page | Time | Allocated |
|---|---:|---:|
| First page, the last decided first (the default) | 19 ms | 34 KiB |
| First page by address | 21 ms | 32 KiB |
| A deep page by address (cursor half way) | 22 ms | 32 KiB |
| Last page by score | 33 ms | 33 KiB |
| Blocks only | 29 ms | 28 KiB |
| One reason category and one publisher | 26–29 ms | 37 KiB |
| Search for an address (it and the networks around it) | 4–6 µs | 6 KiB |
| Search for a /16 network | 13–15 ms | 34 KiB |
| A filter on the range, e.g. IPv4 only | 16 ms | 34 KiB |

The firewall filter (*Applied by the firewall* or *Not applied*) asks the
reconciler's last pass for every decision: 31 ns per decision with
100,000 entries (the default `enforce.max_entries`), so about 31 ms more
at 1,000,000 decisions. The time grows linearly with the decisions and
the memory with the page only; a page deep in the list costs the same as
the first. The list is read when the page opens, never refreshed on its
own. Reproduce with:

```sh
go test ./internal/decision -run '^$' -bench BenchmarkBrowse -benchtime 30x
go test ./internal/enforce -run '^$' -bench BenchmarkSnapshotApplies
```

The verdicts view pages the active verdicts the same way, in one pass over
the engine's decisions and their verdicts
([ADR 0023](../adr/0023-console-verdicts.md)). Measured on the same machine
on 2026-09-28 (WP-1686), with the 1,000,000 decisions above holding
2,000,000 active verdicts, for a page of 50:

| Page | Time | Allocated |
|---|---:|---:|
| First page, by address and publisher | 22 ms | 13 KiB |
| A deep page (cursor half way) | 20 ms | 13 KiB |
| One publisher | 23 ms | 13 KiB |
| Received: every publisher but this node | 22 ms | 13 KiB |
| One reason category | 22 ms | 13 KiB |
| The verdicts on one address | 1 µs | 4 KiB |

The verdicts that were revoked or expired are read from the store, which
keeps them for `store.ended_retention` (30 days by default) after their
expiry. A walk over the keys of
100,000 of them — about what 700,000 indicators with the default 7-day
lifetime leave in a day, and the default cap — takes 41–43 ms, with the
page's 50 decoded, and grows linearly with the ended verdicts. The totals
are counted as the store keeps the verdicts (reading them takes under a
microsecond), and recounted by the sweep every minute with one such walk. Opening the verdicts view costs one
engine pass and one walk. Reproduce with:

```sh
go test ./internal/decision -run '^$' -bench BenchmarkVerdicts -benchtime 30x
go test ./internal/store -run '^$' -bench BenchmarkEnded100k -benchtime 30x
```

## Capacity of a hub

`make capacity` (`TestCapacity` in `test/capacity`, build tag `capacity`)
measures how many servers a [hub](federation.md#size-a-hub) carries. Two
`obied` processes are the hubs, with the settings documented for 1,000
servers, the default rate limits and a closed mesh. The servers are real
libp2p hosts with the node's own mesh and gossip code, each with a key and an
IPv4 address of its own, in one process and without a store or a decision.
Every one is connected to both hubs over TCP, with 10 ms of delay each way.

Together the servers report 5 bans a second at random times. Every 30 seconds
a tenth of them report one more each, all at once. One event in ten withdraws
an earlier report. An event has about 615 bytes. The test counts for every
event which of the servers connected at that moment received it.

Run on 2026-12-24 on the processor of the test machine above, each hub limited
to two of its cores (`GOMAXPROCS=2`) and built from `edaa47e`. A shorter run
with 1,000 servers on the code merged with nodes that pace their own events
([ADR 0050](../adr/0050-paced-persistent-sending.md)) gave the same results. **The machine was busy** with other work
and with a second such measurement, so the processor shares and delays are
rather too high.

One hub of two, over 3 minutes:

| Servers | Memory (RSS) | CPU (share of one core) | Open files | Received | Sent | Delivered | Median delay | 99 % | Longest |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 100 | 82 MiB | 2 % | 116 | 1.8 Mbit/s | 3.2 Mbit/s | 100 % of 91,674 | 22 ms | 44 ms | 57 ms |
| 500 | 171 MiB | 11 % | 516 | 11.5 Mbit/s | 21.4 Mbit/s | 100 % of 620,257 | 28 ms | 590 ms | 713 ms |
| 1,000 | 270 MiB | 26 % | 1,016 | 26.4 Mbit/s | 52.0 Mbit/s | 100 % of 1,524,474 | 43 ms | 2.8 s | 3.3 s |

The first hub is then killed for 90 seconds. This is the other one, from
9 seconds before that on:

| Servers | Memory (RSS) | CPU (share of one core) | Received | Sent | Delivered | 99 % | Longest | All servers back after |
|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 100 | 83 MiB | 2 % | 0.5 Mbit/s | 3.1 Mbit/s | 100 % of 46,827 | 81 ms | 188 ms | 2 min 4 s |
| 500 | 175 MiB | 7 % | 2.7 Mbit/s | 18.3 Mbit/s | 100 % of 297,903 | 474 ms | 540 ms | 2 min 6 s |
| 1,000 | 262 MiB | 15 % | 4.8 Mbit/s | 42.5 Mbit/s | 100 % of 733,266 | 1.9 s | 2.2 s | 2 min 5 s |

While the servers came back to the restarted hub, over 3 minutes, every
delivery arrived as well.

- **Bursts make the long delays.** With 1,000 servers, 100 bans at once are
  100,000 copies to send for each hub. Between bursts the median holds.
- **With `mesh.relay_peers` at its default of 12**, the other settings as
  documented and no bursts, only 82.5 % of 547,452 verdicts and 82.9 % of
  9,990 withdrawals reached the 1,000 servers.
- **An open mesh** (`mesh.membership: open`) delivered as much: 100 % of
  1,009,989 in 2 minutes with 1,000 servers.
- **The memory is that of the connections.** Add what the
  [verdicts held](#resource-usage-of-one-node) take; here they were at most
  3,400. From 100 to 1,000 servers it grew by 188 MiB, 0.21 MiB for each. The
  node uses this figure when it
  [checks the memory limit](federation.md#size-a-hub) of a hub, for every
  connection above the default of 128.

**One hour with 1,000 servers.** The run of 61 minutes was made three times.
The third is of the merged code, built from `2468a29`:

| | First run | Second run | Third run |
|---|---:|---:|---:|
| Connections trimmed or refused | 0 | 0 | 0 |
| Connections lost, all restored within minutes | 13 of 2,000 | 0 | 0 |
| Delivered | 99.997 % of 30,308,661 | 100 % of 30,411,558 | 100 % of 30,711,258 |
| Longest delay | 17.1 s | 5.5 s | 7.5 s |
| Memory (RSS) of a hub at the end, holding 27,000 verdicts | 329 MiB | 342 MiB | 339 MiB |
| CPU (share of one core) | 27 % | 30 % | 28 % |

In the first run, both hubs lost some connections within the same two seconds
and two more a minute later. All 999 missing copies are of a single event,
whose server failed to publish it within 10 seconds. libp2p gives up a
connection whose other end is silent for 10 seconds, and no delay was near
that at any other time, so the likely cause is that the busy machine kept the
processes waiting. The test did not record that yet. For the second run it
did (longest wait 2.5 s), and the measurement had priority over the other
work. In the third it had none, and the longest wait was 1.8 s.

Not measured: a slow or lossy network, servers that connect over QUIC or IPv6,
and hubs on a small rented server.

## Fail2Ban versions

`make fail2ban-versions`
([`contrib/fail2ban/check-versions.sh`](../../contrib/fail2ban/check-versions.sh))
installs the Fail2Ban of a distribution in a container and runs a real
`fail2ban-server` with jails that use the OBIE action and a stand-in for
`obiectl` (`TestActionWithRealFail2Ban`). Failed logins must make Fail2Ban
report the address with the failure count and the ban time as the verdict's
lifetime, also if its ten log lines are 14 kB each; with `evidence=true`
the matched lines must reach `obiectl`. The end of a ban, an unban by
request and `unban --all` must revoke the verdict; a restart of Fail2Ban
must neither revoke nor repeat it. The [filters for
websites](../guides/web-attacks.md) are tested there too:
`fail2ban-regex`, Fail2Ban's own rule test, must find exactly the attacker's
address in lines that Caddy 2.6.2 and 2.11.9 logged, forged ones included
(`TestWebFilters`), and lines of 500 kB must not hold it up
(`TestWebFiltersLongLine`). Run on 2026-12-24:

| Distribution (image) | Fail2Ban | Result |
|---|---|---|
| Ubuntu 22.04 | 0.11.2 | pass |
| Debian 12, Ubuntu 24.04 | 1.0.2 | pass |
| Debian 13, Ubuntu 26.04, Alpine 3.22, Rocky Linux 9 (EPEL) | 1.1.0 | pass |
| Ubuntu 18.04, run once by hand | 0.10.2 | the report carries no lifetime: Fail2Ban 0.10 does not pass the ban time to the action, so the verdict lives `decision.default_ttl` |

Debian 11 can no longer be checked: its package mirrors stopped serving
it when its long-term support ended in August 2026. CI runs the same tests
with the Fail2Ban of its Ubuntu runner on every pull request.

## Reloading a large roster

A reload of a [roster file](configuration.md#roster) with 5,002 peers, 50 of
them with an address, in a closed mesh with connected peers. The node ran on
Debian 13 in a virtual machine with one processor online and 1.5 GB of memory,
and systemd limited it to 1 GB (`MemoryMax=1G`), on 2026-12-24.

| Reload | Time from start to applied |
|---|---|
| First, all peers new | 144 ms |
| Again, every weight changed | 71 ms, 64 ms |

The node's memory peaked at 91 MiB, and the connections of the listed peers
stayed open. DNS names add the time to resolve them, 64 at once and at most
5 seconds each. `TestReloadOfALargeRoster` in `internal/daemon` reloads 5,000
peers that all have a DNS name, with a resolver that takes 20 ms each, and
fails above 5 seconds; `make test-timing` measures it without the race
detector.
