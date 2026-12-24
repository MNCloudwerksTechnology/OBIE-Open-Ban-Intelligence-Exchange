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
