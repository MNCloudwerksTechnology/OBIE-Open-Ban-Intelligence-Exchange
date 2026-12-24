# Operating a node

Day-2 tasks for a [node](../glossary.md#node) installed with `install.sh`
and the systemd unit ([Get started](../getting-started.md)). For the container
image, see [Installing and upgrading](install.md#run-the-container-image).
The [how-to guides](../guides/README.md) take you through the routine
tasks step by step, with the output of every command.

## Metrics and health

`obied` serves Prometheus metrics on `metrics.listen` (default
`127.0.0.1:9464`, reachable only from the host): `/metrics`, and
`/healthz` and `/readyz` for health checks. [Monitoring](monitoring.md)
lists every metric and ships a Grafana dashboard. Alert on at least:

| Condition | PromQL | Means |
|-----------|--------|-------|
| Node down | `up{job="obie"} == 0` | `obied` is not running or not reachable. |
| Isolated | `obie_peers_connected == 0` for 15m | No [peer](../glossary.md#peer) is connected ([no peers](troubleshooting.md#no-peers)). |
| Enforcement failing | `rate(obie_enforcer_apply_total{result="error"}[5m]) > 0` | The firewall is not in line with the decisions. |
| Blocks dropped | `increase(obie_enforcer_skipped_total{reason="max_entries"}[1h]) > 0` | More blocks than `enforce.max_entries`; the lowest scores are left out. |
| Blocking stopped or on trial | `obie_blocking_state{state!="normal"} == 1` | The node does not do what `node.mode` says ([Stop blocking](stop-blocking.md)). |
| Peer sends garbage | `rate(obie_events_received_total{outcome=~"invalid_.*\|too_large"}[5m]) > 0` | A connected peer forwards forged or broken events. |
| Flood | `rate(obie_events_received_total{outcome="rate_limited"}[5m]) > 0` | A publisher or peer exceeds `mesh.rate_limit`. |

To scrape from another host, set `metrics.listen` to an address on a
management network (not `0.0.0.0` on a public interface) and restart.

`sudo obiectl status` gives the same picture interactively: the mode, and
per subsystem whether it runs and what it is doing.

## Web console

For an overview of the node in a browser — its health, key numbers,
what needs your attention, the peers it knows with the trust placed in
them, every decision with why it was made, and what the firewall
applies — switch on the opt-in
[web console](console.md): `console.enabled: true` and a reload. It
listens on `127.0.0.1:9465` only; `sudo obiectl console` shows its address
and the token to sign in with, and from another machine you forward the
port over SSH.

## Audit log

With `audit.path: /var/log/obie/audit.jsonl` every decision change is one
JSON line with Elastic Common Schema fields: blocks added, updated and
removed with their score and reason, [allow-list](../glossary.md#allow-list)
hits, [overrides](../glossary.md#override), local reports and
[revocations](../glossary.md#revocation).
[Monitoring](monitoring.md#audit-log) describes the fields, log rotation and
how to ship it to Loki or Elasticsearch.

The audit log answers "why was this address blocked at 03:12?". For the
current state, ask the node:

```sh
sudo obiectl decisions --state block
sudo obiectl explain 85.10.0.7
sudo obiectl overrides
```

The process log (start, stop, reloads, peers, errors) goes to the journal:
`sudo journalctl -u obied`.

## Change the configuration

Edit `/etc/obie/obie.yaml`, check it, and reload or restart as the
[configuration reference](configuration.md) says for the key:

```sh
sudo obied --config /etc/obie/obie.yaml --check-config
sudo systemctl reload obied     # node.mode, trust, decision, allowlist (with exceptions)
sudo systemctl restart obied    # everything else
```

`systemctl reload` fails if the node rejects the file, and the node keeps
running with its previous configuration. To see the outcome, use
`sudo obiectl reload` instead: it reloads as well and prints what changed,
which keys wait for a restart, or every problem. For a program that manages
nodes, see [Automation](automation.md).

Each command returns when it is done, so a script can go on at once and can
rely on the exit status: after a start or restart the node is ready, after a
reload the new configuration applies.

## Override the mesh

You have the last word over every address:

```sh
sudo obiectl allow 192.0.2.10 --note "partner monitoring"
sudo obiectl block 85.10.0.7 --ttl 24h --note "incident 42"
sudo obiectl unoverride 85.10.0.7
```

`allow` beats everything, including the allow-list and force-blocks;
`block` beats the mesh but never the built-in, own and bootstrap
addresses. Overrides survive restarts; `obiectl overrides` lists them.

## Stop blocking, or try it

`sudo obiectl stop-blocking` takes every block out of the firewall within
seconds, also with an invalid configuration, and keeps the node from
blocking until `sudo obiectl release-blocking`.
`sudo obiectl try-blocking --for 10m` blocks on trial and ends by itself
unless you confirm it. [Stop blocking at once, and try it out
first](stop-blocking.md) explains both.

## Upgrade

Back up the state directory, install the new release over the old one and
restart:

```sh
sudo systemctl stop obied
sudo tar -C /var/lib -czf /root/obie-state-before-upgrade.tar.gz obie
sudo ./obie-0.1.1-linux-amd64/install.sh
sudo systemctl start obied
sudo obiectl status
```

`install.sh` replaces the binaries, the units and the Fail2Ban action and
keeps `/etc/obie/obie.yaml`; compare it with the new
`/etc/obie/obie.yaml.example` and the [changelog](../../CHANGELOG.md). A
newer `obied` may migrate the state directory; an older one refuses to
start on it, so the backup is how you roll back ([state directory
format](install.md#state-directory-format)). Blocks in the firewall stay in
place while the node is stopped, unless it was started
with `enforce.nftables.teardown_on_stop`.

## Power loss and full disks

What `obiectl` and the console confirm is on disk: overrides, this node's own
reports and its withdrawals survive a power loss. The newest
[verdicts](../glossary.md#verdict) of peers may be missing afterwards.

The event store stops taking verdicts before its disk is full. It keeps
32 MiB free, plus the size of its tables up to 128 MiB, but at most a quarter
of the file system. Meanwhile the node runs and enforces on, and overrides
still work ([The disk is full](troubleshooting.md#the-disk-is-full)). Do not
give the service user a disk quota: the node cannot see it.
See [ADR 0037](../adr/0037-durable-writes-and-full-disks.md).

## Back up the node key

`/var/lib/obie/node.key` is the node's identity: its peer ID and the key its
[verdicts](../glossary.md#verdict) are signed with. Peers trust that key.
Lose it and your node becomes a stranger to them; leak it and someone else
can publish verdicts in your name. Back it up once, offline, readable only
by root:

```sh
sudo install -d -m 0700 /root/obie-backup
sudo install -m 0600 /var/lib/obie/node.key /root/obie-backup/node.key
sudo obied identity --state-dir /root/obie-backup
```

`obied identity` must print the same peer ID as `obiectl identity`
(`--state-dir` reads the file `node.key` in that directory). Move the copy
off the host, e.g. into your password manager or an
encrypted backup. The event store (`/var/lib/obie/db`) holds verdicts
that expire within `decision.max_ttl` and your overrides; losing it costs
the verdicts received so far (v0.1 has no catch-up, the node only learns of
new ones) and the overrides, so note down `obiectl overrides` if you rely
on them.

To **restore** the key on a new host, before the first start (or with
`obied` stopped):

```sh
sudo install -d -o obie -g obie -m 0700 /var/lib/obie
sudo install -o obie -g obie -m 0600 obie-backup/node.key /var/lib/obie/node.key
```

`obied` refuses a key file that another user owns or that the group or
others may read, and says how to fix it.

If the key may have been **stolen**, replace it: stop the node, move the
key away, and start it again; it creates a new key. Then give your peers
the new peer ID and ask them to remove the old one from
`trust.publishers`. v0.1 has no way to revoke a key on the mesh.

```sh
sudo systemctl stop obied
sudo mv /var/lib/obie/node.key /root/obie-node.key.stolen
sudo systemctl start obied
sudo obiectl identity
```

## Uninstall

First delete the `obie` lines from your Fail2Ban jails' `action` options
and run `sudo systemctl restart fail2ban`: a reload does not change the
actions of a running jail. Then withdraw what the node published, stop it,
remove its firewall table and its files
([step by step](../guides/uninstall.md)):

```sh
sudo obiectl revoke --all
sudo systemctl disable --now obied
sudo obied teardown-firewall
sudo rm /etc/systemd/system/obied.service /etc/systemd/system/obied-restore.service
sudo rm /usr/local/bin/obied /usr/local/bin/obiectl
sudo rm -f /etc/fail2ban/action.d/obie.conf /etc/fail2ban/jail.d/obie-web.conf \
  /etc/fail2ban/filter.d/obie-caddy-*.conf
cd /usr/local/share && sudo rm -f man/man1/obied.1 man/man1/obiectl.1 \
  bash-completion/completions/obied bash-completion/completions/obiectl \
  zsh/site-functions/_obied zsh/site-functions/_obiectl \
  fish/vendor_completions.d/obied.fish fish/vendor_completions.d/obiectl.fish
sudo systemctl daemon-reload
```

The `cd /usr/local/share` line removes the manual pages and shell
completions that `install.sh` put there (below `$PREFIX/share` if you
installed with another `PREFIX`).

`obied teardown-firewall` deletes the nftables table `inet obie` with
every block, or says that there is none to remove. Skip it and the blocks stay
in the kernel until their timeouts run out (up to `decision.max_ttl`).

To also remove the identity, the event store, the configuration, the logs
and the user (back up the key first if you may come back):

```sh
sudo rm -r /var/lib/obie /etc/obie /var/log/obie
sudo userdel obie
sudo groupdel obie 2>/dev/null || true
```

Tell your peers to remove your peer ID from `mesh.bootstrap` and
`trust.publishers` ([leaving a federation](federation.md#leave-a-federation)).
