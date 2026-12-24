# ADR 0040: Emergency stop and blocking on trial

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4040](https://openproject.niew.dev/work_packages/4040)
- **Amends:** [ADR 0013](0013-local-sovereignty.md) (the
  gate and `node.mode`), [ADR 0014](0014-enforcement-reconciliation.md) (the
  reconciler)

## Context

To stop blocking, an operator had to edit the configuration and reload it.
That fails while the file is invalid, takes time when customers are cut
off, and leaves no record of why. Switching to enforce mode was
all-or-nothing: an operator whose own address was blocked had lost the way
to switch back, and a reboot did not help, because the node applied its
decisions again.

## Decision

- **A switch above `node.mode`** (`internal/blocking`). The mode in effect
  is *enforce* during a trial, *observe* while stopped, and `node.mode`
  otherwise. The gate and the reconciler keep working with one mode;
  everything before the gate does not notice. The configuration remains the
  only lasting source of the mode: a trial can be confirmed only with
  `node.mode: enforce`.
- **State directory, not configuration.** `blocking.json` holds the stop,
  the trial and the last change. It is written atomically and synced. The
  format version of the directory stays: older releases ignore the file.
- **A stop acts first and saves second**, and succeeds even if saving
  fails; the node retries both. A release, a trial and a confirmation save
  first and change nothing if that fails. A state that cannot be read counts
  as stopped.
- **The stop file** `stop-blocking` in the same directory does the same for
  anyone without a working `obiectl`. The node checks for it every second,
  from before its subsystems start until they stop. Only its existence
  matters; an unclear content never means *go on blocking*.
- **`obiectl stop-blocking` works without the node.** After 3 seconds
  without an answer (4 since
  [#4192](https://openproject.niew.dev/work_packages/4192)) it creates the
  stop file, then deletes the table
  itself. In the other order a slow node could put the table back.
- **The kernel ends the trial.** The gate carries the end of the trial, and
  the reconciler caps the timeout of every entry with it. No process has to
  be alive for access to return. The time elapsed and the clock both end the
  trial, whichever comes first.
- **A restart ends a trial.** A reboot may be the operator's attempt to get
  back in, and the clock may be wrong right after it.
- **An unconfirmed trial leaves a stop** if `node.mode` is enforce;
  otherwise the node would go on blocking at the end of the trial. It has
  no time limit, also if a stop from before the trial had one.
- **Withdrawing is synchronous.** The reconciler's loop may wait for a
  retry; a stop calls the backend directly, within 2 seconds, and says in
  its answer if that failed.
  *Changed with [#4192](https://openproject.niew.dev/work_packages/4192):*
  within 3 seconds, and it ends a pass in progress, which with tens of
  thousands of blocks on a busy server took longer than that. Only a change the
  kernel has begun is completed first.
- **A stop waits for no disk.** *Added with
  [#4192](https://openproject.niew.dev/work_packages/4192).* The state, the audit
  record and the packet counts are written once the blocks are gone, by
  goroutines of their own, and half a second later the stop answers without
  them and says so. The stop file is read apart from the time limits. A
  release or a trial that was waiting for the disk when the stop came is
  refused, so that it cannot undo the stop.

## Alternatives

- *Change `node.mode` in the configuration file.* obied may not write its
  configuration, and an invalid file is one of the cases to handle.
- *A separate watchdog process for the trial.* It can die as well; the
  timeouts are in the kernel already.
- *Let the trial survive a restart until its end.* Safer against
  surprises, but it keeps an operator out who power-cycles the server.

## Consequences

- `mode` in the status, the metric `obie_node_mode` and `obie.mode` in the
  audit log are the mode in effect; `blocking.configured_mode` is
  `node.mode`.
- During a trial the entries expire earlier than decided. The confirmation
  gives them their own expiry back.
- A downgrade to a release without the switch forgets a stop.
