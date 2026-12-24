# ADR 0047: Memory limits for small servers

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4043](https://openproject.niew.dev/work_packages/4043)

## Context

A node holds up to 1,000,000 verdicts by default, which takes up to 3.6 GiB
of memory. Many servers that need OBIE have 1 or 2 GB and run a website with
a database. A flood of reports from a trusted peer could fill them long
before `store.max_indicators` applies, and the kernel would then end the
largest process, usually the database.

## Decision

- **Share.** The setup keeps the node below **40 %** of the server's
  memory: `node.memory_limit` is 30 %, and the rest is room for file pages of
  its database, which the kernel can take back, and for short peaks above the
  soft limit. The highest peak measured was 34 %, or 39 % with cached files.
  A configuration does not fit once the node's peak exceeds **half** of it.
- **`node.memory_limit`** (default `none`, at least `210MiB`) becomes the soft
  limit of the Go runtime, less 80 MiB for what the runtime does not manage
  (the program and the mapped parts of the database). The runtime then
  collects garbage instead of growing. It cannot make held data smaller, so
  `store.max_indicators` is what bounds the node.
- **Model**, from the [measurements](../operations/performance.md#on-a-server-with-1-or-2-gb):
  with a limit a node needs 210 MiB plus 3.1 KiB per verdict; without one
  it peaks at 240 MiB plus 3.5 KiB per verdict. `internal/memory` holds these
  figures, and setup and self-check share them. *Added with
  [#4203](https://openproject.niew.dev/work_packages/4203):* every connection
  of `mesh.connections.high` above the default of 128 adds 0.21 MiB, from the
  [measurements of a hub](../operations/performance.md#capacity-of-a-hub); of
  `max_inbound`, if only that was raised, since a node never trims the peers it
  knows. A normal node's proposal does not change.
- **`obied setup`** reads the memory from `/proc/meminfo`, or the limit of the
  container if that is lower. If the default limits do not fit, it proposes
  `node.memory_limit`, `store.max_indicators` and `enforce.max_entries`:
  as a question in a terminal, on its own with `--non-interactive`
  (`--memory-limit auto|none|<size>`). On a server with more memory it asks
  and writes what it did before. *Added with
  [#4207](https://openproject.niew.dev/work_packages/4207):* the section
  `enforce:` it writes for `enforce.max_entries` always names
  `enforce.backend` too, also in observe mode, so that enforce mode blocks
  once it is switched on.
- **`obied self-check`** warns if the limits do not fit the server or each
  other, and names values that do. It is part of the configuration check.
  `obied --check-config` (since #4203) warns only if `node.memory_limit` is too
  small for the other limits: the file may be meant for another server.
- **The systemd unit is the backstop**, in case the figures are wrong:
  `OOMScoreAdjust=500` makes `obied`, which starts again and loses nothing,
  the kernel's first choice, and `MemoryMax=80%` keeps the last fifth of the
  memory from it.

## Consequences

- Existing configurations keep their limits. An upgrade changes nothing but
  the unit; the self-check warns where the limits do not fit.
- At the limit, new verdicts evict those that expire first, also of trusted
  peers. A small server therefore sees the most recent part of a very large
  federation. *Changed by [ADR 0054](0054-what-a-full-store-keeps.md): it
  keeps the addresses that enough trusted publishers agree on.*
- Below about 750 MiB of memory 30 % is less than a node needs. The setup
  then proposes the least it can work with, 226 MiB and 5,000 verdicts.

## Alternatives considered

- **Lower the default of `store.max_indicators`.** It would change every
  existing node, and large servers would keep less for no reason.
- **Choose the limits at every start.** The configuration would no longer say
  what the node does, and a resized server would silently behave
  differently.
- **Only `MemoryMax` or `GOMEMLIMIT`.** The first ends the node in a flood,
  the second lets it spend the processor on collecting garbage. Neither
  bounds what is held.
