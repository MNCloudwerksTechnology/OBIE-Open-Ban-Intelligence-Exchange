# ADR 0038: Whom a node protects, what strangers may store, and blocks at boot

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
- Of a bootstrap peer only the addresses named in `mesh.bootstrap` are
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
