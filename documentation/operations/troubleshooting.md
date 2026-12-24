# Troubleshooting

Start with the self-check. It looks at the configuration, the identity,
admin access, the [node](../glossary.md#node) itself, its
[peers](../glossary.md#peer), the clock,
Fail2Ban, the firewall and your SSH session, and names the next step for
everything that is not right
([Set up and check a node](setup.md#check-the-node)):

```sh
sudo obied self-check
```

Then look at the node's own view and its log:

```sh
sudo obiectl status
sudo journalctl -u obied -n 50
```

`obiectl status` names every subsystem that is not running or not ready,
with its error. The log is JSON; errors have `"level":"ERROR"`, and a
`next` attribute says what to do where you must act.
[Messages of obied and obiectl](messages.md) lists every error of the two
tools and every warning and error of the log, with what it means and what
to do. Every command explains itself: `obiectl --help`,
`obiectl help <command>`, `man obiectl`.

## The installation fails

The requirements check or the installation of
[Get started](../getting-started.md) stops with an error.

| What you see | Cause and fix |
|--------------|---------------|
| `ps -p 1 -o comm=` prints another program than `systemd` | The server does not run systemd, which the installed service needs. OBIE runs without it, but you have to start `obied` yourself, and no guide covers that yet ([what OBIE needs](../capabilities.md#what-it-needs)). |
| `fail2ban-client: command not found` | Fail2Ban is not installed. Go on without it, or install it first ([Get started without Fail2Ban](../getting-started.md#if-this-server-has-no-fail2ban)). |
| `curl: (22) The requested URL returned error: 404` | There is no file of that name. Check the version, which appears twice in the address (`v0.1.0` and `0.1.0`), and the processor (`amd64` or `arm64`, from `uname -m`). |
| `curl: (6) Could not resolve host` or `(7) Failed to connect` | The server cannot reach GitHub. Download the two files on another computer and copy them over, for example with `scp`. |
| `sha256sum` says `FAILED`, or `no file was verified` | The archive is incomplete, or its name does not match `SHA256SUMS`. Download both files again, into an empty directory. |
| `openssl` says `Verification failure` | `SHA256SUMS` is not what the maintainer signed, or `obie-release-key.pub` is another key. Do not install the archive. Download the files again; if it fails again, [report it](../../SECURITY.md#reporting-a-vulnerability). |
| `tar` says `Cannot open: No such file or directory` | The archive is not in the current directory. Run `tar` where you downloaded it. |
| `install.sh: must run as root` | Run it with `sudo`. |
| `install.sh: … is missing; run install.sh from an extracted release tarball` | The archive was not unpacked completely. Remove the directory `obie-<version>-linux-<arch>` and run `tar` again. |

## Locked out

You cannot reach the host any more, and suspect OBIE blocked you.
[How do I recover after locking myself out?](../guides/recover-from-a-lockout.md)
takes you through it step by step, with the output of every command.

1. **Get in another way**: the provider's console, IPMI/KVM, or from an
   address on the [allow-list](../glossary.md#allow-list) (private networks
   are never blocked, so a jump host on the same LAN works).
2. **Remove every OBIE block at once.** This removes OBIE's nftables
   table and nothing else; your own firewall rules stay:

   ```sh
   sudo obiectl stop-blocking --note "locked out"
   ```

   The node keeps running but blocks nothing until you release it
   ([Emergency stop](stop-blocking.md#emergency-stop)). Without `obiectl`,
   stop the node and remove the table:

   ```sh
   sudo systemctl stop obied
   sudo obied teardown-firewall
   ```

   If `obied` is not installed any more, `sudo nft delete table inet obie`
   does the same.
3. **Find out why** the address was blocked:
   the audit log has a `block-added` line with the reason, score and
   publishers (`grep '"ip":"198.51.100.7"' /var/log/obie/audit.jsonl`).
   Common causes: your address is not on the allow-list and your own
   Fail2Ban banned it (a local ban blocks at once), or
   [peers](../glossary.md#peer) reported it.
4. **Protect the address** before you let the node block again. Add your
   management networks to `allowlist.cidrs` in `/etc/obie/obie.yaml` and
   check the file. Then reload the node (or start it, if you stopped it) and
   make sure:

   ```sh
   sudo obied --config /etc/obie/obie.yaml --check-config
   sudo systemctl reload obied
   sudo obiectl allow 198.51.100.7 --note "admin workstation"
   sudo obiectl explain 198.51.100.7
   ```

   `explain` must show `Decision: allowed`. `obiectl allow` beats every
   other rule, even a force-block. Also add the address to Fail2Ban's
   `ignoreip`, so the local jail does not report it again. Then let the node
   block again: `sudo obiectl release-blocking`.

If you cannot get in at all: OBIE blocks expire with their
[verdicts](../glossary.md#verdict), at most after `decision.max_ttl` (30
days by default), even if `obied` is not running. A reboot does not remove
them while the node runs in [enforce mode](../glossary.md#enforce-mode): they
are back [before the network starts](#what-happens-at-boot).

To prevent it: switch on blocking [on trial](stop-blocking.md#blocking-on-trial),
which ends by itself unless you confirm it, keep the allow-list complete *before* switching to
`enforce`
([Get started, step 10](../getting-started.md#10-switch-to-enforcement-optional)),
keep a console path, and consider
`enforce.nftables.teardown_on_stop: true`, so that stopping the service
lifts every block. The setting the node was started with decides, so restart
it once after setting this.

## What happens at boot

A reboot empties the kernel's firewall tables. In enforce mode with the
nftables backend, OBIE fills its table again in two steps:

1. **`obied-restore` puts the stored blocks back before the network starts.**
   It runs `obied restore-firewall` once and exits. The unit is ordered
   before `network-pre.target`, so no address is configured yet and no public
   service can be reached; the network waits for it. It decides like the node:
   with your [overrides](../glossary.md#override) and allow-list, and only blocks that have not expired.
2. **`obied` starts once the network is up** and takes over. How long that
   takes no longer matters for the blocks: they are in the kernel already.

There is no network to ask in the first step. The addresses of this server
and of peers named by a DNS name come from the node's last start or reload,
which records them in `addresses.json` in the state directory; addresses the
server has already are added. If one is missing there, such as that of a peer
you added to the configuration without a reload, **no block is restored**:
the step fails, the server boots on, and `obied` applies the blocks when it
starts. Addresses that changed while the server was down are unknown until
then, too; list what you depend on in `allowlist.cidrs`, which always counts.

See what the last boot did:

```sh
sudo journalctl -b -u obied-restore
```

| Line | Meaning |
|------|---------|
| `table inet obie holds 1234 stored blocks` | The blocks were in the firewall before the network started. |
| `nothing to restore: the node does not block through nftables` | The node is in [observe mode](../glossary.md#observe-mode) or uses the `dryrun` backend. |
| `nothing to restore: blocking is stopped until you release it: …` | You [stopped blocking](stop-blocking.md), or the reboot ended a trial that was not confirmed. |
| `the stored blocks were not restored: not every protected address is known yet: …` | See above. Start the node once, or reload it; if a peer's name never resolves, correct or remove it in `mesh.bootstrap` or the roster file. |
| `the stored blocks were not restored: …` | The line names the cause; mostly `obied` does not start either then. |
| No entries at all | The unit is not enabled, `sudo systemctl enable obied-restore`, or `/etc/obie/obie.yaml` does not exist. |

The step has 60 seconds, and 10 more to end. If it takes longer, or `/var` is on a network file
system and the store is out of reach, the server boots without the stored
blocks until `obied` runs.

## Nothing is enforced

An address is reported, but not blocked. Ask the node why:

```sh
sudo obiectl explain 85.10.0.7
```

| `explain` or `status` shows | Cause and fix |
|-----------------------------|---------------|
| `Blocking: STOPPED …` | Someone stopped blocking, the stop file exists, or a trial was not confirmed; the line says when and why. `sudo obiectl release-blocking` ([Stop blocking](stop-blocking.md)). |
| `Decision: none`, `below consensus: score 0.64 < threshold 1.8` | Not enough trusted publishers agree. See [Federation](federation.md#choose-trust-weights-and-quorum) for [threshold](../glossary.md#threshold) and [quorum](../glossary.md#quorum). |
| A publisher with `WEIGHT 0` and `COUNTS no` | Its peer ID is not in `trust.publishers`, or not exactly. Compare it with `obiectl peers`. |
| `No active verdicts.` | The verdict never arrived: the publisher restarted before it had a peer to send it to, or it was dropped (see [no peers](#no-peers) and the event outcomes below). |
| `Decision: allowed` | The allow-list or a force-allow (`obiectl overrides`) covers the address. |
| `Decision: block…`, but `status` says `Mode: OBSERVE` | Observe mode never blocks. [Switch enforcement on](../guides/switch-enforcement.md#steps): `node.mode: enforce` with `enforce.backend: nftables`, then restart. |
| `Mode: ENFORCE, but nothing is blocked` in `status` | The `dryrun` backend only logs, and it is the default: the section `enforce:` of `/etc/obie/obie.yaml` has no line `backend: nftables`. Set it [as the guide shows](../guides/switch-enforcement.md#steps) and **restart**. |
| `enforce … N skipped over enforce.max_entries` | More blocks than `enforce.max_entries`; raise it. |
| `enforce` not ready, `nftables access denied: obied needs CAP_NET_ADMIN` | `obied` runs without the capability. Use the shipped unit, or grant `CAP_NET_ADMIN`. |

`obiectl enforced` lists what the backend applies, and `sudo nft list
table inet obie` what the kernel has. If the two differ, the node
corrects it within `enforce.reconcile_interval`.

Events can also be dropped on the way. Check the outcomes of received
events:

```sh
curl -s http://127.0.0.1:9464/metrics | grep '^obie_events_received_total'
```

- `expired` growing: the clocks differ. A verdict issued more than five
  minutes in the future, or already expired, is dropped. Run NTP (e.g.
  `systemd-timesyncd`) on every node.
- `rate_limited` growing: a publisher or peer sends more than
  `mesh.rate_limit` allows.
- `invalid_signature`, `invalid_schema`, `too_large` growing: a peer
  forwards broken or forged events. They are rejected and the peer is
  scored down; if it persists, stop trusting and connecting to it.

## No peers

`obiectl peers` says `No peers connected.`, or `status` shows `mesh …
degraded: 0 peers connected`.

- **Is the other node running and reachable?** From your host:
  `nc -vz obie.friend.example 4001`. Both sides must allow TCP (and UDP
  for QUIC) port 4001 from each other; cloud security groups count too.
- **Is the multiaddr right?** It must end in `/p2p/<peer ID>` with the
  peer ID the other node shows in `obiectl identity`. A wrong peer ID makes
  every connection fail after the handshake. `sudo journalctl -u obied | grep
  'bootstrap peer'` shows the dial errors (`bootstrap peer unreachable`).
- **Did you reload?** The node reads `mesh.bootstrap` and the
  [roster files](configuration.md#roster) at start and on `sudo systemctl
  reload obied`. `configuration reload rejected` in the log means that it
  still uses the previous list.
- **Is the mesh closed?** With `mesh.membership: closed`, a node refuses
  every peer it does not list, right after the handshake: the other side
  connects and loses the connection again and again. On the node that
  refuses, `obie_peers_refused_total` grows and the log shows `connection
  refused` with the peer ID to
  [list](federation.md#run-a-closed-mesh).
- **Is the other node full?** Its log then shows `connection refused` and
  `obie_peers_refused_total` grows with a reason that ends in `_limit` or
  `_rate`. With many servers behind one address, or a proxy in front of the
  node, it is `address_limit` or `address_rate`:
  [Size a hub](federation.md#size-a-hub). `sudo obied self-check` on that node
  names the trusted peers that may be refused. With `connection_limit` or
  `handshake_slow` in an open mesh, strangers use up its connections: let that
  node list your address, too, so that it dials you, open its port only to the
  nodes you know, or [close the mesh](federation.md#run-a-closed-mesh).
- **Does the other node list you with `external: true`?** Then it counts your
  verdicts and refuses your connection (`not_listed`). Connect to the hub of
  that operator.
- **Is the node listening where you think?** `sudo journalctl -u obied | grep
  'mesh listening'` shows the addresses. Behind NAT, forward port 4001 and
  give peers the public address.
- **Is the address resolvable?** A `/dns4/` name is resolved at every
  dial; check it with `getent hosts obie.friend.example`. Meanwhile the
  address it last resolved to stays protected from blocking.

After a failed dial the node retries with a backoff of up to five minutes,
so a fixed problem can take that long to heal; `sudo systemctl restart
obied` dials at once.

What this node reports or [revokes](../glossary.md#revocation) while no
peer is connected is not lost: it counts on this node at once, and the
node keeps it on disk and sends it as soon as a peer joins, also after a
restart (`obied` logs `no peer is on the topic; the event is sent when one
joins`). `sudo obiectl status` says how much
[waits to be sent](monitoring.md#events-waiting-to-be-sent). Verdicts about
to expire within a minute are not sent any more.

## Fail2Ban reports do not arrive

Fail2Ban bans, but `obiectl indicators --mine` stays empty, or `obied
self-check` says that the last report failed. The action logs every report,
arrived or failed, with the tag `obie-fail2ban`:

```sh
sudo journalctl -t obie-fail2ban -n 20
```

| Message contains | Fix |
|------------------|-----|
| `obied is not running` | Start `obied`, or pass the right socket: `obie[socket=/path/to/obie.sock]` (`admin.socket`). |
| `obied did not answer in time` | `obied` does not answer within 5 s; check `obiectl status` and the node's log. |
| `obiectl exit code 127` (`not found`) | Fail2Ban cannot find `obiectl` on its `PATH`; set `obie[obiectl=/usr/local/bin/obiectl]`. |
| `overlaps the allow-listed network`, `overlaps this node's own address`, `overlaps the bootstrap peer address` or `is not a public address` | Working as intended: `obied` never reports allow-listed, own, bootstrap or non-public addresses. If Fail2Ban bans one of them, add it to the `ignoreip` of your jails. If a [jail for websites](../guides/web-attacks.md) bans your proxy, Caddy does not know the proxy yet ([behind a proxy](../guides/web-attacks.md#behind-a-proxy)). |
| `could not read whether Fail2Ban keeps the ban` | The action did not find Fail2Ban's ban database, so a restart of Fail2Ban withdraws the verdicts of bans that continue. Set `obie[dbfile=…]` to the `dbfile` that `sudo fail2ban-client get dbfile` prints. |

No message at all, and `Argument list too long` in Fail2Ban's own log
(`/var/log/fail2ban.log`): the matched log lines of the ban exceed
128 KiB. Install the current action, or remove `evidence=true` from the
jail's `obie[…]`, then run `sudo fail2ban-client reload`.

Otherwise, check that the running jail uses the action.
`sudo fail2ban-client get sshd actions` must list `obie`. If it does
not, restart Fail2Ban (`sudo systemctl restart fail2ban`): a reload does
not add an action to a jail that is already running. The
[Fail2Ban guide](../guides/fail2ban.md#verify) has a step-by-step check.

## The web console does not open

`sudo obiectl console` says whether the console is switched on and
serving, and why not. It never keeps the node from running: a console that
cannot listen (port taken) is logged as `console not started; the node
runs without it`. A refusal in the browser names its cause — your user is
not in the group `obie`, or the console was opened under another name than
`127.0.0.1` or `localhost`. [Web console](console.md#when-it-does-not-work)
lists every message and its fix.

## The disk is full

While the disk of the state directory is nearly full or read-only, the node
keeps running and enforcing but is not ready: `sudo obiectl status` shows
`new verdicts are not stored: the disk is full: …` for `store`, and
`obie_store_writable` is 0. Blocks still expire. On a full disk
`obiectl allow`, `block` and `unoverride` work, so you can lift a wrong block;
reports and withdrawals are refused (`node-disk-full`). On a read-only disk
none of them works; `sudo obied teardown-firewall` still lifts every block.

Free up disk space; `sudo df -h /var/lib/obie` shows how much there is, and
the message how much the store needs. The node goes on by itself within
seconds. Verdicts peers sent in the meantime are not stored.

If the audit log's disk is full, `audit` is not ready, with the number of
records lost. After you freed space, `sudo systemctl reload obied` opens the
log again and writes a record; the node is ready once one was written. The
number stays in the detail until the next restart, because those records are
missing for good.

## obied does not start

`sudo systemctl status obied` and `sudo journalctl -u obied -n 20` show the reason:
a problem with the configuration comes with its next steps, anything else
is in the `obied failed` line, whose `next` says what to do. While the node
is stopped, `sudo obied self-check` names a taken port, a state directory of
a newer format, a socket group the service may not use, a full or read-only
disk and an unusable key, and the `next` of those points there. Common ones:

| Error | Fix |
|-------|-----|
| `the configuration /etc/obie/obie.yaml is invalid:` followed by `file:line: setting: problem` lines | Fix those settings; `sudo obied --check-config` lists every problem. |
| `… node.key has mode 0644 and is accessible by group or others` / `is owned by root` | The key was copied with the wrong mode or owner: `sudo chown obie:obie /var/lib/obie/node.key; sudo chmod 600 /var/lib/obie/node.key`. |
| `chgrp admin socket to … operation not permitted` | `admin.socket_group` differs from the unit's `Group=`; make them equal ([install.md](install.md#the-service-sandbox)). |
| `state directory has a newer format` | A newer `obied` used the state directory. Run that version again, or restore the backup taken before the upgrade. |
| `the disk is full: …; the stored verdicts and overrides are not damaged` / `the file system of … is read-only` | Free up disk space, or find out why the file system is read-only (`sudo dmesg`). The node then starts by itself; leave its data in place ([The disk is full](#the-disk-is-full)). |
| `address already in use` | Another process has port 4001 or 9464: `sudo ss -ltnp 'sport = :9464'` names it. Stop it, or change `mesh.listen` or `metrics.listen`. |
| `listen tcp …:80: bind: permission denied` | Only root may listen on a port below 1024, and the service runs as `obie`; use a port of 1024 or higher in `mesh.listen`, `metrics.listen` or `console.listen`. |
