# ADR 0042: Whom a node protects, what strangers may store, and blocks at boot

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work packages:** [#4110](https://openproject.niew.dev/work_packages/4110),
  [#4111](https://openproject.niew.dev/work_packages/4111),
  [#4112](https://openproject.niew.dev/work_packages/4112),
  [#4114](https://openproject.niew.dev/work_packages/4114)

## Protected addresses

**Context.** The node protected its interface addresses only for the
unspecified listen addresses in `mesh.listen`, and only of their family
(ADR 0013). Binding the mesh to one address, a common hardening step,
removed the protection of every other address of the server without a word.
Of a bootstrap peer only the address named in the configuration is
protected, while the documentation promised it for the peer.

**Decision.**

- Every interface address is one of the node's own, whatever `mesh.listen`
  names. The addresses in `mesh.listen` stay protected, too.
- They are still read only at start and on every reload. The documentation
  says so where it makes the promise.
- Of a peer only the addresses named in `mesh.bootstrap` or a roster file are
  protected (with DNS names resolved), and the documentation says that.
  Addresses learned from a connected peer are not added: the peer announces
  them itself and nothing proves that they are its own, so a peer could
  exempt any address from blocking, on every node that connects to it. The
  address of the live connection is known for sure, but it is nearly always
  the configured one. Whoever wants the other addresses protected lists them
  in `allowlist.cidrs`.

## What strangers may store

**Context.** `store.max_indicators` bounds verdicts (ADR 0017). A
revocation of a verdict the store has not seen was kept in full until it
expired, 30 days, uncounted; so were a replaced verdict, every further
revocation of the same verdict and the marker of every ignored event. Keys
cost nothing, so per-publisher limits do not help: whoever reached the mesh
port could grow the database without limit.

**Decision.** What the store keeps for publishers the operator has not
given a weight above 0 (strangers) is bounded for all of them together.

- **Revocations of unknown verdicts** are capped at a tenth of
  `store.max_indicators`, at least 1,000, like ended verdicts (ADR 0023).
  The strangers share one such allowance, each trusted publisher has its
  own, and this node's are not capped. So strangers cannot use up a trusted
  publisher's room, and one trusted publisher not another's.
- **At the cap new ones are refused**, not old ones evicted: a flood
  should displace nothing. A refused revocation is still relayed, as the
  mesh relays every valid event. There is no setting; the cap follows
  `store.max_indicators`.
- **Only what a verdict record needs is stored of a stranger's event.** Of
  its revocations and of verdicts it replaced, the ID is kept, so that a
  replay stays a duplicate.
- **These markers are capped, too**, at `store.max_indicators`, at least
  1,000. Beyond it a stranger's event leaves none and is judged again when it
  is replayed. A stale event or a foreign revocation is ignored again; an
  evicted or replaced verdict could be stored again, with the weight of a
  stranger. Trusted publishers' markers are always written.
- The counts are kept in memory, initialised at start from the keys alone,
  and taken again by the sweep once a cap is reached, because Badger's TTL
  forgets entries silently. A reload that changes `trust` moves publishers
  between the allowances.

**Consequences.** If a trusted publisher withdraws more than its allowance
of verdicts this node never saw, the rest is lost, and such a verdict
counts if it still arrives. With `trust.default_weight` above 0, strangers
count in decisions but share the strangers' allowance. `Get` no longer
returns strangers' revocations and replaced verdicts; nothing used it.

## Blocks at boot

**Context.** A reboot empties the kernel's tables. `obied` starts after
`network-online.target`, because it listens and dials, and public services do
not wait for it: between their start and the first reconciler pass every
stored block was open, for as long as the network took to be complete.

**Decision.** A second unit, `obied-restore.service`, runs
`obied restore-firewall` before `network-pre.target`, when no interface has
an address yet.

- **The same decision as the node's.** The command opens the event store and
  runs the decision engine, the gate and one pass of the reconciler, then
  exits. Overrides, expiries, the allow-list and `enforce.max_entries` count
  as always, and there is no second copy of the blocks that could be stale.
- **The emergency stop and the end of a trial** (ADR 0040) keep the blocks
  out: the command asks the same switch as the node, without changing it.
- **Protected addresses without a network.** Interface addresses and those
  that the names of peers resolve to are unknown this early. The node
  records them in `<state_dir>/addresses.json` whenever it builds its
  allow-list, and keeps the last known ones for a name that does not resolve.
  The command adds the addresses the host has already.
- **It fails open.** If a protected address cannot be told, or anything else
  goes wrong, no block is restored and the boot goes on; `obied` applies the
  blocks when it starts. Locking the operator out is worse than the gap. For
  the same reason the unit has 60 s.
- **Ordering.** `DefaultDependencies=no`, since some systems configure the
  network before `sysinit.target`; after `nftables.service`, whose
  configuration usually starts with `flush ruleset`; and without
  `StateDirectory=` or `PrivateTmp=`, which would order the unit after the
  mount of `/var` and, if that needs the network, make a cycle.
- `obied.service` enables it with `Also=`. `install.sh` enables it on an
  upgrade where obied is enabled.

**Alternatives.** Starting `obied` before the network: the mesh, DNS lookups
and the interface addresses would all have to cope with a network that comes
later. A saved copy of the nftables table: it can hold addresses that were
allowed since. Making public services wait for `obied`: a node that does not
start would take them down, and OBIE does not know them all.

**Consequences.** The network starts later by the time the command takes to
open the store and decide. A block whose address became the server's or a
peer's while the server was off is restored until `obied` runs; addresses in
`allowlist.cidrs` never are. An older release does not know the command, so
whoever goes back to one disables the unit.
