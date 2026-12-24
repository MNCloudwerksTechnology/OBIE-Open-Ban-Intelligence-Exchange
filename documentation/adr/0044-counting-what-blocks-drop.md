# ADR 0044: Counting what the blocks drop, and who reported first

- **Status:** Accepted
- **Amended by:** [ADR 0051](0051-retention-limit-and-erasure.md):
  `node.retention` limits how long ended blocks stay
- **Date:** 2026-12-24
- **Work package:** [#4042](https://openproject.niew.dev/work_packages/4042)

## Context

A node shows what it blocks, but not whether that achieves anything: whether
the blocked addresses came back, how much was dropped, and whether the node
would have found them itself or learned of them from another server. An
operator who runs OBIE for others needs these numbers for a report, and must
not have to explain a host name or a peer ID in it.

The kernel counts already: the rules of ADR 0015 have a counter that nobody
reads. It begins at zero whenever the table is created anew, and it does not
say whose packets it counted. A repeated report replaces the verdict before
(ADR 0008), so the time of the first one is lost.

## Decision

- **The kernel counts per entry.** The sets are created with a counter, which
  every element gets a copy of. `obied` does not see packets, only counters.
  The rules' counters stay, as the total of each address family. A table of
  an earlier version is replaced once, in one transaction, with its entries
  returning in the same pass; a comment on the rules tells the two apart.
  A kernel before Linux 5.8 may ignore the counter: the per-address numbers
  are then reported as unknown, not as zero.
- **Measured cost** of a counter on each of 100,000 entries, on 32 CPUs:
  applying them all takes 0.50 s instead of 0.40 s, listing them 0.85 s
  instead of 0.52 s, and they take 25 MiB more kernel memory, which grows
  with the number of CPUs
  ([performance](../operations/performance.md#counting-what-is-dropped)).
  That is well within the limits of ADR 0015, so there is no switch for it.
- **Package `tally` adds up.** Every pass of the reconciler lists the entries
  anyway; it hands the counters read to the Tally, also when the operator asks
  for the entries, before it withdraws them and when it stops. The Tally keeps
  for every entry a sum and the counter reading that is in it, and so knows
  what is new. An entry that is replaced begins at zero again, and so does its
  reading; one that is renewed counts on.
- **Kept in the event store** under a prefix of its own, `t/`, as opaque
  records: one per applied entry, one per ended one, the state of the table,
  one per day (UTC) and one per gap. Earlier versions ignore them. What is
  structural (a block begins, ends or is replaced) is saved with the pass, the
  counts every minute and at the stop. Sum and reading are in one record, so
  after a crash the kernel's counter still tells the rest. Records are not
  synced (ADR 0037): a power loss resets the kernel's counters too.
- **What may be missing is a gap.** If the table was created anew although the
  node had not withdrawn it, if a counter stands lower than before, or if the
  last counts could not be read, the time since the last reading is recorded
  as a gap, logged, counted (`obie_enforcer_count_gaps_total`) and part of
  every summary of that period. An emergency stop (ADR 0040) waits at most a
  quarter of a second for the last reading, which is too short for tens of
  thousands of entries on a small server, and writes to the store only once the blocks
  are gone. No other write holds it up either: a pass saves the counts after it
  has released the firewall
  ([#4192](https://openproject.niew.dev/work_packages/4192)). Records that cannot be read at the start are left out with a
  warning: the counts never keep a node from blocking. A counter that was reset and has passed its
  old reading since then cannot be told from one that went on.
- **Unassigned packets.** An entry that expires takes the packets since its
  last reading, at most `enforce.reconcile_interval` ago, with it. One that is
  replaced takes those since the reading at the start of the same pass: none
  to a few with a small table, about a tenth of a second's worth with 26,000
  entries on a small server. The rules
  have counted them: they are in the totals, and a summary says how many
  belong to no address.
- **The first report** is the earliest among the verdicts that count in the
  decision: this node's, another node's, or the operator's if a force-block
  stands alone. The store keeps with each verdict when its publisher first
  reported the indicator, as long as its verdicts follow each other without a
  break. The Tally keeps the earliest one of a block until the block ends. The
  time is the publisher's own clock; at the same second, this node is first.
- **The summary counts, it does not name.** `GET /v1/summary` and `obiectl
  summary` give for a period of whole days: the addresses and ranges blocked,
  those that sent packets while blocked, the share another node reported
  first, the dropped packets and the gaps. No address, peer ID, name or group.
- **Ended blocks are kept for `store.ended_retention`**, like ended verdicts,
  because an address is personal data and the operator has already decided how
  long to keep it. At most 200,000 are kept, those that ended first go first,
  and a summary says from when on it is complete.
- **No address in the metrics:** one time series per address would be
  unbounded. They have the totals per family.

## Consequences

- With the `dryrun` backend and in observe mode nothing is dropped, so nothing
  is counted; explanations show the first report all the same.
- A range counts as one, and a block inside a wider one is not counted apart:
  the firewall has one entry for them (ADR 0015).
- Packets dropped while the node was stopped count for the day it started.
- After a reboot `obied restore-firewall` (ADR 0042) makes the table before the
  node runs. It hands the new counters to the Tally in the same store, so that
  the node goes on from them and the gap is recorded there.
- The Tally takes about 180 bytes of memory per applied entry, and a pass over
  100,000 of them 15 ms.
- `obiectl enforced` is slower by the listing cost above.

## Alternatives considered

- **Only totals per family:** they do not say whether an address came back.
- **Logging dropped packets** (`nft log`): the volume is up to the attacker.
- **Restoring the counters into a new element:** the kernel's own numbers would
  look right in `nft list`, but a crash between reading and adding would still
  lose them, and the Tally is needed for ended blocks anyway.
- **Counting from the audit log:** it is optional, rotated and has no packets.
