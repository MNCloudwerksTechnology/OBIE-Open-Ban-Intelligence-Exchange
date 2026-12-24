# ADR 0051: One retention limit, erasure of an address, and a clean exit

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4033](https://openproject.niew.dev/work_packages/4033)
- **Amends:** [ADR 0015](0015-metrics-and-audit-log.md) (only logrotate
  rotated the audit log), [ADR 0023](0023-console-verdicts.md) and
  [ADR 0024](0024-console-overrides-allowlist-configuration.md) (how long ended
  verdicts and expired overrides stay), [ADR 0044](0044-counting-what-blocks-drop.md)
  (how long ended blocks stay)

## Context

Addresses can be personal data. A node kept them in several stores, each with a
retention of its own, and the audit log without any. Nothing removed a single
address, and an operator who left had to withdraw verdicts one by one.

## Decision

### The limit

- **`node.retention` limits every store of addresses**, `none` by default: a
  shorter default would cut the audit logs and summaries of existing nodes. It
  applies at a restart. Other settings, such as `store.ended_retention`, can
  only shorten it.
- **Age counts from the origin of the entry:** the issue time of an event, the
  end of a block or an override, the timestamp of an audit record. Counting
  events from their expiry would keep a verdict of 30 days for the limit and 30
  days.
- **The store has one function for the end of an entry** (`DB.expiry`), used for
  the TTL, the expiry index, the queue and every question whether a verdict is
  active. An event past the limit is refused like an expired one, so it does not
  come back from a peer. The decision engine caps the expiry the same way.
- **A changed limit is applied to what is stored** before the store opens. The
  pass rebuilds the expiry index, because its keys hold the time. It marks
  itself as unfinished first, so an interrupted one runs again. On a full disk
  the node starts with the limit it had.
- **The node issues no verdict that outlives its limit:** it can withdraw only
  what it still has.
- **The node rotates the audit log itself** if there is a limit. The file in use
  is renamed after an eighth of the limit. Old files are deleted when their
  first record is due, or rewritten if they span more, as logrotate's may.
  Relying on logrotate alone would leave the limit to a second configuration
  that nobody compares with the first.
- **Rules are exempt.** An override in effect and the allow-list
  (`allowlist.json`, `addresses.json`) hold addresses the operator chose.
  Ending them by age could lock the operator out.

A future ledger of evidence ([#1775](https://openproject.niew.dev/work_packages/1775))
must obey the limit.

### Erasure

- **`obiectl erase`** (`POST /v1/erasures`) removes an address, or a range up to
  /24 or /48 with all it contains. The order: withdraw this node's verdicts,
  erase the store, let the firewall follow, erase the blocks' counts, erase the
  audit log. The last two come after the block ended, because that end is
  recorded in both.
- **Event IDs stay as seen markers** until the event would have expired. They
  are random apart from their time. A keyed hash of the address would do the
  same for verdicts nobody sent yet, but would also refuse new reports.
- **A withdrawal that still waits is sent first** and erased then.
- **A withdrawal of a verdict that was seen but is not stored** leaves only its
  ID. It stored the address before, in case the verdict arrived later, which it
  could not any more.
- **The record `address-erased`** has counts, the origin and no address.
- The audit log in use is replaced, not moved: without a limit nothing would
  ever remove the moved file. A collector may read it twice.
- **An erasure covers what was written before it began.** The search and the
  rewrite each stop at the size the file had when they began, so a node under
  attack, which may write records faster than they can be searched, does not
  keep the command from ending. Later records are copied unsearched, in steps
  while the node goes on writing, as long as each step is smaller than the one
  before; only the last one, normally small, makes records and blocks wait
  ([#4196](https://openproject.niew.dev/work_packages/4196)).
- **A rewritten file takes the node along.** Between logrotate's rename and its
  signal the node writes on to the moved file. If an erasure or the limit
  rewrites that file, the node goes on in the new one, in the same place, until
  the signal comes; before, it wrote to the replaced file and the records were
  lost. A copy replaces only the file it was made of: if logrotate moved the
  files on meanwhile, the erasure looks for the address again where they are
  now ([#4202](https://openproject.niew.dev/work_packages/4202)). That
  check and the rename are two calls, so a few microseconds remain. Opening the log right away instead would make the new file
  before logrotate does, which then moves it out of the way under a name that
  no rotation and no erasure knows.

### The clean exit

- **`obiectl revoke --all`** withdraws in batches of 100 per call, so that
  reports and other calls get their turn, and follows `GET /v1/outgoing`
  ([ADR 0050](0050-paced-persistent-sending.md)) until no withdrawal waits. It
  gives up after a minute in which none was sent, not after a total time:
  thousands take minutes. The waiting ones survive on disk.

## Consequences

- With a limit below 62 days, a summary of a past month may be incomplete; it
  says so.
- A block of a long verdict ends at the limit.
- An audit record is kept for about seven eighths of the limit at least.
- Raising the limit does not bring back what was removed.
- An older version ignores the limit. After a downgrade and an upgrade the pass
  does not run again for what the older version stored; those entries keep their
  own, bounded expiry.
- Erasing does not reach other nodes, the system journal, backups, or bytes in
  database files that were not rewritten yet. The
  [privacy page](../operations/privacy.md) says so.

## Alternatives considered

- **A limit per store** is what existed; nobody can answer how long an address
  stays by reading six settings.
- **A daily job** instead of expiry times leaves entries for up to a day and
  needs a scan of the whole database.
- **Encrypting per address and deleting the key** erases backups, too, but costs
  a key per address and does not suit the audit log, which other tools read.
