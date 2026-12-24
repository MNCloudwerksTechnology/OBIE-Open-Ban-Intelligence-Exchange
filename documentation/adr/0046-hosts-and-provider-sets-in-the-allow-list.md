# ADR 0046: Host names and provider sets in the allow-list

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work packages:** [#4041](https://openproject.niew.dev/work_packages/4041),
  [#1775](https://openproject.niew.dev/work_packages/1775) (data format)

## Context

The allow-list (ADR 0013) took networks and files of networks, both read at
start and on a reload only. Three things a server depends on do not fit:

- **Addresses that change.** An office with dynamic DNS, or a monitoring
  service known by name, is protected under yesterday's address only.
- **Providers.** A CDN or a payment service publishes hundreds of networks. As
  anonymous lines in a file nobody sees whose they are or how old the list is,
  and an outdated list ends protection silently.
- **Failures.** A file that is missing or cut off rejects the reload as a
  whole. For a list that a program rewrites, that turns a small mistake into
  a node that does not start.

## Decision

- **`allowlist.hosts`** names hosts. The node resolves them at start, on a
  reload and every `allowlist.refresh_interval` (default 5 minutes, at least
  30 seconds; every 30 seconds while one fails).
  - An address stays protected for an hour after the name last resolved to
    it: large services rotate their answers. A restart begins the hour anew,
    because the state file is not written for every lookup.
  - If the lookup fails, or answers without an address (an unspecified or
    loopback address is none), the last known
    addresses stay, for as long as that lasts. At most 256 per name.
  - *Added with [#4191](https://openproject.niew.dev/work_packages/4191):*
    the names in `mesh.bootstrap` and the roster files that do not resolve
    are treated alike: the last known addresses, from `addresses.json`
    (ADR 0042), stay protected, and the node tries again every 30 seconds. A
    name that resolves is not looked up again before the next reload.
- **`allowlist.sets`** names files, one per provider, in the format below. The
  node reads them as often. A file that cannot be read, is cut off or has any
  mistake is not used at all: what was last read from it stays protected. A
  list older than its `max_age` is used and warned about.
- **The node never fetches a list.** `source` is text for people. A program
  of the operator's writes the file. So no web server decides what a
  firewall does not block, and a node contacts nobody it did not before,
  except the operator's own resolver.
- **The last known state survives a restart** in
  `<state_dir>/allowlist.json`, written atomically and only when it changed.
  What the configuration no longer names is dropped from it: removing an
  entry and reloading ends its protection. A damaged file is ignored with a
  warning.
- **At boot** (ADR 0042) no name resolves yet, so `obied restore-firewall`
  uses the last known state. If nothing is known of a host or a set, it
  restores no block, as for any other protected address.
- **Operator level.** Both rank with `allowlist.cidrs` and
  `allowlist.files` (precedence of ADR 0013): a force-block beats them, and
  nothing allow-listed is blocked or reported (ADR 0041).
- **A refresh changes only what changed.** The engine swaps the allow-list and
  re-decides the indicators that overlap an added or removed range, with the
  cause `allowlist`. The allow-list is indexed by prefix, because decisions
  and blocks are checked against thousands of entries.
- **Warnings are visible where the operator looks:** log (once per change of
  state), console, `obied self-check`, `obied --check-config` (exit 0) and the
  metrics `obie_allowlist_hosts` and `obie_allowlist_sets`. Such a problem
  never stops the node or rejects a reload.

### Data format

A provider set is a YAML document that ends with `...`, like a roster file
(ADR 0038), so that a truncated copy is noticed:

```yaml
name: Example CDN                      # required, one line
source: https://cdn.example.com/ips    # required, one line, never fetched
updated: 2026-12-24                    # required, date or RFC 3339 time
max_age: 30d                           # optional, default 30d
cidrs:                                 # required, 1 to 20,000
  - 192.0.2.0/24
  - 2001:db8:100::/40
...
```

Networks have no host bits and are at most `/8` (IPv4) or `/16` (IPv6)
wide, so that one wrong line cannot end all blocking. Unknown keys are
errors. A file may have 4 MiB. The format says nothing about what a node does
with the networks, so a set of harmless addresses that a node uses privately
([#1775](https://openproject.niew.dev/work_packages/1775)) can be the same
kind of file, listed under a setting of its own.

## Consequences

- Whoever controls a host name's DNS decides which addresses this node does
  not block. The operator chooses names with that in mind.
- Protection of an address outlives the provider's use of it: by an hour for
  a host, until the next version of the file for a set. A block that comes
  late is the smaller harm.
- A set that is never updated protects for good, with a warning.
- Attacks that arrive through an allow-listed CDN are not blocked by address.

## Alternatives considered

- **Fetch the providers' published lists.** Convenient, but every node would
  trust those web servers and report itself to them. A program outside the
  daemon can do it and check the result first.
- **Metadata as comments in `allowlist.files`.** A mistake in a comment is
  not noticed, and those files reject a reload by design.
- **Expire a stale set.** Then a forgotten update blocks the payment
  provider, the very harm the set prevents.
