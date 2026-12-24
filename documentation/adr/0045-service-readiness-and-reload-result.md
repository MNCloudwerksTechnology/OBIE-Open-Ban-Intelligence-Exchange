# ADR 0045: The service says when it is ready and what became of a reload

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4123](https://openproject.niew.dev/work_packages/4123)
- **Amends:** [ADR 0003](0003-daemon-lifecycle-and-admin-api.md) (the admin
  API), [ADR 0013](0013-local-sovereignty.md) (reload on SIGHUP),
  [ADR 0017](0017-packaging-and-state-format.md) (the unit)

## Context

`systemctl start obied` returned as soon as the program ran, and `systemctl
reload obied` as soon as the signal was sent. A command after a restart met
a node that did not answer yet. A start that failed, and a reload the node
rejected, looked like a success to a script. A command right after a reload
could still see the blocks of the old mode.

## Decision

- **`Type=notify`.** The node tells systemd `READY=1` once every subsystem
  has started and `STOPPING=1` when it shuts down. It speaks the protocol
  itself: one datagram to `NOTIFY_SOCKET`. Outside systemd nothing happens.
  A start may take five minutes, because opening a large event store on a
  slow disk takes longer than systemd's default allows.
- **A reload call.** `POST /v1/reload` on the admin socket reloads the
  configuration and answers once it applies: with the keys that changed and
  the keys that need a restart, or with status 422 and every problem.
  `obiectl reload` prints that and exits with status 1 on a rejection. The
  unit's `ExecReload` runs it.
- **One reload at a time.** The call and SIGHUP are served by the same loop
  and do the same, including reopening the audit log. SIGHUP stays for
  logrotate and for nodes without systemd; it has no answer.
- **Applied means in the firewall too.** After the reload the call runs one
  pass of the reconciler. If that fails, the configuration still applies and
  the node keeps trying; the answer says so in `firewall_error`, and
  `obiectl reload` exits with status 1.
- **The unit finds the socket.** The node records `admin.socket` in its
  runtime directory, as it does with the teardown setting, because a node may
  use another socket than the default. Only a process of the unit reads it.

## Alternatives

- *`Type=notify-reload`.* systemd then sends SIGHUP and waits for `READY=1`
  again. It needs systemd 253, and a rejected reload could not be reported:
  the protocol has no failed reload.
- *Watch the journal after SIGHUP.* Works with an older node, but guesses
  which line belongs to which reload.
- *Checking the file before SIGHUP (`ExecReload` with `--check-config`).*
  Two readings of the file may differ, and it says nothing about when the
  configuration applies.

## Consequences

- `systemctl reload obied` fails where it used to succeed: with a rejected
  configuration, and in enforce mode without access to the firewall. The
  node keeps running in both cases.
- An adapted copy of the unit with `Type=exec` and the signal keeps working
  as before, without these results.
- Right after an update, the old program still runs and does not know the
  call. `systemctl reload obied` then fails and says that the node needs a
  restart.
- The answer is internal like the rest of the admin API. A stable,
  machine-readable form can add to it
  ([#4032](https://openproject.niew.dev/work_packages/4032)).
- *Amended by [ADR 0048](0048-stable-admin-api-and-read-only-access.md)
  (2026-12-24): the answer is stable, and a rejection is JSON.*
