# ADR 0037: Durable writes, full disks and what a node leaves behind

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work packages:** [#4115](https://openproject.niew.dev/work_packages/4115),
  [#4116](https://openproject.niew.dev/work_packages/4116),
  [#4117](https://openproject.niew.dev/work_packages/4117),
  [#4118](https://openproject.niew.dev/work_packages/4118),
  [#4119](https://openproject.niew.dev/work_packages/4119)

## Context

The event store (ADR 0008) wrote without syncing: a power loss took back
overrides and withdrawals that `obiectl` had confirmed. Badger writes through
memory-mapped sparse files. When the file system cannot provide a page for
one, the kernel ends the process with `SIGBUS`, which no Go code can handle,
so a full disk took the node down with the next verdict of any peer. A start
on a full or read-only disk was reported as a corrupt database, with the
advice to move it away. The audit log lost records with only a log line, and
the first record after a failed write continued the line it had left half
written. `teardown_on_stop` was read from the configuration file when the
node stopped, so a mistake made in the file since then kept the blocks.

What a sync costs was measured first (`BenchmarkPut` in `internal/store`,
events one after another, NVMe SSD with ext4):

| Per event | Median | 99th percentile |
|---|---|---|
| no sync | 0.02–0.03 ms | 0.05 ms |
| sync of the write-ahead log | 1.7–2.4 ms | 6.8 ms |
| the same and a sync of the directory | 8 ms | |

## Decision

- **What this node confirms is on disk.** `Put` syncs an accepted event of
  this node's own, and every change of an override, before it returns and
  before subscribers are told. Verdicts of peers are not synced: nobody was
  promised them, they are what comes in bursts, and at 2 ms each a burst
  would be limited to about 500 a second. Badger's own `SyncWrites` would
  sync them all. The directory is synced only when a file was added to it.
- **The store keeps a reserve and stops before the disk is full.** It takes
  no new events while the file system has less free space than flushing its
  memory and one compaction need: 32 MiB, plus the size of the tables up to
  128 MiB, but never more than a quarter of the file system. It goes on once
  a quarter more than that is free. The disk is checked before every write.
  There is no setting: too small a value would bring the crash back.
- **Overrides work on a full disk.** They go to `db/OVERRIDES`, a file of
  256 KiB whose blocks are allocated at the start, and move to the database
  once there is space. Lifting a wrong block must not wait for a cleanup.
  Reports and withdrawals are refused with HTTP 507 and say why. What expires
  is still announced, without being removed, so that a block ends when the
  verdicts left no longer carry it. Peers' events are still relayed.
- **A change that could not be synced** took effect, so it is sent to peers
  and audited like any other; the caller gets an error, and the node is not
  ready until a sync works.
- **On a full or read-only disk the database is not closed** but left as
  after a crash, since closing it writes. The next start recovers it.
- **The cause of a failed start is named.** A full or read-only file system,
  missing permissions and exhausted limits are told apart from damage;
  "corrupt" is only said when the data is. Badger passes causes on as text,
  so the text is matched where the error value is lost.
- **Lost audit records make the node not ready**, until one is written
  again, and are counted (`obie_audit_records_lost_total`). What was written
  of a record that did not fit is taken back; where that is not possible, or
  a crash left half a line, the next record starts on a new line.
- **The node records its `teardown_on_stop`** in its runtime directory when
  it starts (`/run/obie/teardown-on-stop`), and
  `obied teardown-firewall --on-stop` follows that. The configuration file
  decides only when there is no record, e.g. of an older version. The
  setting needs a restart like the rest of `enforce.nftables` (ADR 0015).

## Consequences

- Each own report, withdrawal and override takes about 2 ms longer on an
  SSD, and as long as the disk needs for a sync elsewhere.
- After a power loss the newest verdicts of peers may be missing, like those
  published while the node was off.
- A node that starts on a completely full disk does not start, because the
  database cannot take its lock. The service manager retries, and it comes
  back by itself once there is space. The blocks in the firewall stay.
- Verdicts of peers that arrive while the disk is full are not kept, and are
  not fetched later.
- The reserve is checked, not allocated. Something else that takes all of it
  within the moment of a write or a compaction can still end the process. A
  quota for the service user is not seen; do not set one below the reserve.
- On a read-only disk no override can be changed. A file system that copies
  on write (btrfs, ZFS) needs free blocks even for `db/OVERRIDES`, so on a
  completely full one a change of an override can be refused, too.
- `/readyz` answers 503 while the disk is full or audit records are lost, so
  a monitor that restarts nodes on it should not.
