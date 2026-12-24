# Stop blocking at once, and try it out first

Two switches stand above `node.mode`: the **emergency stop**, which takes
every block out of the firewall within seconds, and the **trial**, which
blocks for a limited time and ends by itself unless you confirm it. Both
work without editing the configuration, and neither stops the
[node](../glossary.md#node): it goes on receiving, storing and explaining
[verdicts](../glossary.md#verdict).

## Emergency stop

```sh
sudo obiectl stop-blocking --note "customers cannot reach the shop"
```

Every block is gone when the command returns, and the node blocks nothing
until you release it. Add `--for 2h` to let it block again by itself. The
stop holds through a restart, a reboot and a reload, and it works while the
configuration file is invalid. `sudo obiectl status` shows since when
blocking is stopped, by whom and why.

When the cause is fixed:

```sh
sudo obiectl release-blocking --note "office network allowed"
```

In [enforce mode](../glossary.md#enforce-mode) the node then applies the
blocks that are valid at that moment, not those from before the stop.

### If the node does not answer

`obiectl stop-blocking` waits 4 seconds for the node. Without an answer,
and as root, it does both parts itself: it creates the stop file, then
removes the table `inet obie`. Neither the node nor `obiectl` waits for a disk
that does not answer: the blocks go first, and a warning says that a restart
would lose the stop. It finds the state directory in
`/etc/obie/obie.yaml`, even if the file is invalid otherwise; name another
one with `--state-dir`.

### The stop file

You can stop blocking without `obiectl`, for example from a rescue system
or a configuration management tool: create the file `stop-blocking` in the
node's state directory.

```sh
sudo touch /var/lib/obie/stop-blocking
```

A running node notices it within a second or two and removes its blocks; a
node that is not running starts without blocking, and no blocks are restored at
boot. Removing the file, or
`sudo obiectl release-blocking`, which removes it as well, releases the
stop. The content is optional:

```text
until: 2026-12-24T18:00:00Z
note: ticket 4711
```

`until` is a time with its zone; after it the file has no effect any more.
Any other content counts as a stop without a limit.

If the node is not running, its blocks stay in the firewall until they
expire. Remove them too: `sudo obied teardown-firewall`.

## Blocking on trial

A block of your own address locks you out before you can switch back. A
trial ends by itself:

```sh
sudo obiectl try-blocking --for 10m --note "first time"
```

The node blocks as in enforce mode, whatever `node.mode` is. It needs
`enforce.backend: nftables`, and the node restarted since you set it; with
`dryrun` a trial only logs the blocks, like enforce mode. Check from
**another** terminal, and from everywhere you and your users connect from,
that the server is still reachable. Then keep it:

1. Set `node.mode: enforce` in `/etc/obie/obie.yaml`, if it is not set yet,
   and reload: `sudo systemctl reload obied`.
2. Confirm: `sudo obiectl confirm-blocking`.

Without a confirmation, blocking ends at the time given (at least 10
seconds, at most 7 days):

- The node removes its blocks and only observes. If `node.mode` is
  `enforce`, it stays stopped until `sudo obiectl release-blocking`, even
  if a stop from before the trial had a time limit. If `node.mode` is
  `observe`, a stop from before the trial goes on as it was.
- Every block in the firewall carries the end of the trial as its own
  expiry. The kernel removes it at that time even if the node has crashed
  or hangs.
- A restart of the node or a reboot ends the trial at once: you may have
  restarted the server because you could not reach it.

`sudo obiectl stop-blocking` ends a trial early.

## Where it shows

| Where | What |
|-------|------|
| `obiectl status` | whether blocking is stopped or on trial, until when, since when, by whom and the note; otherwise the last change. With `--json`, the object `blocking`. `mode` is the mode in effect, `blocking.configured_mode` is `node.mode`. |
| [Web console](console.md#the-overview) | a condition on the overview, the firewall view and the activity timeline |
| [Metrics](monitoring.md#metrics) | `obie_blocking_state` and `obie_blocking_last_change_timestamp_seconds` |
| [Audit log](monitoring.md#audit-log) | `blocking-stopped`, `blocking-released`, `blocking-trial-started`, `blocking-trial-confirmed` and `blocking-trial-ended`, with origin, user and note |
| `obied self-check` | a warning with the command that ends the state |

The origin says what made the change: `admin-api` (a command), `stop-file`,
`time-limit`, `restart`, `reload` (a reload to `node.mode: observe` ends a
trial), `trial` (the stop after an unconfirmed trial) or `state-file`.

## Admin API

`obiectl` uses these endpoints of the admin socket, which are
[stable](automation.md):

| Request | Effect |
|---------|--------|
| `GET /v1/blocking` | the state |
| `POST /v1/blocking/stop` | stop; body `{"for_seconds": 7200, "note": "…"}`, both optional |
| `POST /v1/blocking/release` | release; body `{"note": "…"}` or `{}` |
| `POST /v1/blocking/trial` | start a trial; `for_seconds` is required |
| `POST /v1/blocking/confirm` | confirm the trial |

Each answers with the state after the change; 400 means an invalid request,
409 one that does not fit the state. A stop succeeds even if the node could
not remove its blocks or save the state yet: `withdraw_error` and
`save_error` then say why, and the node keeps trying.

```sh
sudo curl --unix-socket /run/obie/obie.sock -d '{"note":"incident 42"}' http://obied/v1/blocking/stop
```

## Files

The node keeps the state in `blocking.json` in its state directory. If it
cannot read the file at start, it starts with blocking stopped and says so
in its log; `sudo obiectl release-blocking` starts over. A release of OBIE
without this feature ignores both files: after a downgrade, only
`node.mode` counts.

The reasons behind the design are in
[ADR 0040](../adr/0040-emergency-stop-and-trial.md).
