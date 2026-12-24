# ADR 0041: Publishers of one group count once

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4031](https://openproject.niew.dev/work_packages/4031);
  amends [ADR 0011](0011-trust-weighted-decision.md)

## Context

The quorum counts distinct node keys (ADR 0011). That fits a federation in
which every operator runs one node. In a fleet that one operator runs for
several customers, three servers of one customer with the same faulty jail
look like three independent witnesses, and get an address blocked on every
server of the fleet.

[#1777](https://openproject.niew.dev/work_packages/1777) plans to require
different operators, shown by signed proofs and an address map. A fleet has
one operator, so its nodes would never act on each other's warnings under
that rule. What tells its servers apart is known to the operator alone.

## Decision

- **A label in the trust entry.** An entry in `trust.publishers` and in a
  roster file (ADR 0038) takes an optional `group`, at most 64 bytes of
  printable text without blanks at its ends. It is local: no event carries
  it, and no peer learns it. An entry without one counts on its own.
- **A group is one witness.** Of the contributing verdicts of a group only
  the one with the highest score (weight × confidence) is added to the
  score, and the group counts once towards `decision.quorum`. Everything
  else of the rule stays, including the expiry of a block: the latest of all
  contributing verdicts. Without groups, scores are summed in the same order
  as before, so existing configurations decide the same to the last bit.
- **This node has no group.** Its own verdicts count with
  `trust.local_weight` and block on their own (`decision.local_autoblock`)
  as before, also when a roster shared by the whole fleet names the node in a
  group.
- **The configuration file wins over a roster**, as for name and weight. An
  entry in the file that gives no group keeps the roster's: giving one server
  another weight must not turn it into a second witness.
- **Shown where a decision is explained.** The decision's reason names each
  group of which several publishers count, and says when it would be a block
  without groups. `GET /v1/decisions/{indicator}`, `obiectl explain` and the
  console list the groups; the API adds `publishers[].group`, `groups` and
  `groups_prevented_block`. `contributors`, and `obie.publishers` in the
  audit log, count a group once, because that number is compared with the
  quorum.
- **Audit log.** `obie.contributors[].group` and `obie.groups` say how the
  verdicts of a block counted. A new record `group-limited` is written when
  an indicator starts to be no block only because of a group: once, not for
  every further report. The engine keeps one flag per decision and the group
  of each contributor of a block (8 bytes) for that.

## Consequences

- An operator can trust every server of a fleet and still require that two
  customers agree. The [fleet example](../operations/federation.md#count-customers-not-servers)
  runs as an end-to-end test (`TestFleetExample`).
- A label is only as good as the list: a server without one, or with a
  misspelt one, counts on its own.
- Labels show in logs, the audit log and the console of every node that gets
  the roster. They should be as neutral as names.
- Every implementation that shares the fleet decides for itself; one that does
  not know groups still counts servers.

## Alternatives considered

- **Lower weights for servers of one customer:** the weight would have to
  change whenever the number of servers does, and the quorum would still
  count each of them.
- **Adding up a group's scores up to a cap:** three servers with the same
  mistake are no better evidence than one.
- **A group in the signed event:** any publisher could claim to be another
  customer.
