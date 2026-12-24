# How do I uninstall OBIE completely, firewall rules included?

Remove OBIE from your server: its [node](../glossary.md#node), its
firewall table with every block in it, its Fail2Ban action, its files and
its user. Your own firewall rules and Fail2Ban stay as they are.

> **Warning:** This lifts every block of OBIE at once, and your server no
> longer learns of attackers from your [peers](../glossary.md#peer).
> Fail2Ban keeps banning on its own.

## Before you start

- OBIE was installed from the release archive, as
  [Get started](../getting-started.md#10-switch-to-enforcement-optional)
  leaves it after step 10. The steps work the same after any earlier
  step.
- If you installed with another `PREFIX`, the programs, the manual pages
  and the completions are below it instead of `/usr/local`.

## Undo

There is no undo. To come back, install OBIE again as in
[Get started](../getting-started.md#2-install-obie). To keep your node's
peer ID, restore the key you back up below before the node's first
start, as
[How do I back up and restore the node identity?](back-up-the-identity.md)
shows.

## Steps

Disconnect Fail2Ban from OBIE first, so that your node reports nothing
new: delete the file that adds OBIE's action to
the `sshd` jail, the action, and OBIE's filters and jails for websites, and
restart Fail2Ban. If you added `obie`
to a jail's `action` elsewhere, or switched on a jail of OBIE, such as in
`/etc/fail2ban/jail.local`, delete those lines too, or Fail2Ban does not start:

```sh
sudo rm -f /etc/fail2ban/jail.d/obie.local /etc/fail2ban/action.d/obie.conf
sudo rm -f /etc/fail2ban/jail.d/obie-web.conf /etc/fail2ban/filter.d/obie-caddy-*.conf
sudo systemctl restart fail2ban
```

While your node is still connected, withdraw every
[verdict](../glossary.md#verdict) it published, or your peers count them
until they expire. The command returns once the
[revocations](../glossary.md#revocation) were sent, about 8 a second:

```sh
sudo obiectl revoke --all
```

```text
Withdrew 1 active verdict of this node.
No withdrawal waits any more: every connected peer was told of the verdicts it had.
```

If it lists addresses instead, no peer took their withdrawal: connect to a
peer and run it again, or go on and let the verdicts expire.

> **Other nodes keep copies.** Nobody can delete what your node already sent.
> A node that received a verdict keeps it with its withdrawal, 30 days beyond
> the date it would have expired by default, and longer in its audit log and
> its backups. A node that is offline now misses the withdrawal and counts the
> verdict until it expires, after at most 30 days. Ask the operator of that
> node if an address has to go earlier
> ([Privacy](../operations/privacy.md#what-other-nodes-keep)).

If you may come back, back up the node's key, which the steps below
delete:

```sh
sudo install -d -m 0700 /root/obie-backup
sudo install -m 0600 /var/lib/obie/node.key /root/obie-backup/node.key
```

Stop the node for good:

```sh
sudo systemctl disable --now obied
```

```text
Removed "/etc/systemd/system/multi-user.target.wants/obied-restore.service".
Removed "/etc/systemd/system/multi-user.target.wants/obied.service".
```

Remove OBIE's firewall table. Blocks stay in it after the node stops,
until their time runs out; this lifts them all at once and touches no
other rule:

```sh
sudo obied teardown-firewall
```

```text
obied teardown-firewall: table inet obie removed; nothing is blocked by OBIE anymore
```

Remove the programs, the service, the manual pages and the shell
completions:

```sh
sudo rm /etc/systemd/system/obied.service /etc/systemd/system/obied-restore.service
sudo rm /usr/local/bin/obied /usr/local/bin/obiectl
(cd /usr/local/share && sudo rm -f man/man1/obied.1 man/man1/obiectl.1 \
  bash-completion/completions/obied bash-completion/completions/obiectl \
  zsh/site-functions/_obied zsh/site-functions/_obiectl \
  fish/vendor_completions.d/obied.fish fish/vendor_completions.d/obiectl.fish)
sudo systemctl daemon-reload
```

Remove the node's state, its configuration, its logs and its user. The
state holds the node's key and every address it knew, the logs the audit
trail:

```sh
sudo rm -r /var/lib/obie /etc/obie /var/log/obie
sudo userdel obie
sudo groupdel obie 2>/dev/null || true
```

Last, delete what you downloaded in step 2 of Get started:

```sh
rm -r obie-0.1.0-linux-amd64 obie-0.1.0-linux-amd64.tar.gz SHA256SUMS
```

Ask your peers' operators to remove your node from their configuration
([leaving a federation](../operations/federation.md#leave-a-federation)),
and close port 4001 in your firewall if you opened it for OBIE.

## Check that it worked

OBIE's firewall table `inet obie` is gone. The tables left are not OBIE's,
such as Fail2Ban's:

```sh
sudo nft list tables
```

```text
table inet f2b-table
```

No file of OBIE is left; the command counts them:

```sh
sudo find /etc /usr/local /var/lib /var/log /run -name '*obie*' | wc -l
```

```text
0
```

Only your backups remain, if you made them: the key in `/root/obie-backup`,
and the state from an upgrade, `/root/obie-state-before-upgrade.tar.gz`.
Both hold the node's key; delete them unless you may come back. Addresses
you told Fail2Ban to ignore, in
`/etc/fail2ban/jail.d/trusted-addresses.local`, stay ignored. The system
journal keeps the node's own messages, some of which name addresses, for as
long as it is set up to.
