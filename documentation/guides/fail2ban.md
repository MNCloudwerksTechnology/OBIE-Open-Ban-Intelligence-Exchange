# Publishing Fail2Ban bans to OBIE

If you already run Fail2Ban, one extra line in a jail makes every ban of that
jail a signed [verdict](../glossary.md#verdict) of your OBIE
[node](../glossary.md#node). The action
[`contrib/fail2ban/action.d/obie.conf`](../../contrib/fail2ban/action.d/obie.conf)
calls `obiectl report` for each ban:

```sh
obiectl --socket /run/obie/obie.sock --timeout 5s report --ip <ip> \
    --protocol <protocol> --reason bruteforce --events <failures> \
    --mitre T1110 --ttl <bantime>s
```

- **Log lines never leave the host.** The published verdict carries the
  failure count. With `evidence = true` it also carries an
  [evidence hash](../glossary.md#evidence-hash) (`evidence.log_hash`): the
  matched log lines are piped to `obiectl` on stdin and handed to `obied`
  over the local admin socket, which hashes them and drops them. The lines,
  usernames or hostnames in them are never published.
- **The ban time is the verdict's lifetime.** It is rounded down to whole
  seconds and raised to at least 60 s, obied's minimum. A permanent ban
  (`bantime = -1`) uses `decision.default_ttl`. `obied` caps every TTL at
  `decision.max_ttl`.
- **Fail2Ban is never blocked.** `obiectl` gives up after 5 s. If `obied` is
  down, hung or refuses the report (for example for an address on its
  [allow-list](../glossary.md#allow-list) or this server's own), the action
  logs the error to syslog with the tag `obie-fail2ban` and still succeeds.
  The ban itself is not affected. A report that arrives is logged there too,
  with the priority `daemon.info`.
- **A manual ban counts as one event.** `fail2ban-client set <jail> banip`
  has no failures and no matched lines, so it reports one event without
  evidence.
- **Unbanning does nothing by default.** The verdict expires with its TTL.
  With `revoke_on_unban = true` the action
  [revokes](../glossary.md#revocation) the verdict when Fail2Ban lifts the ban:
  when it expires, or with `fail2ban-client unban` or `set <jail> unbanip`.
- **A restart of Fail2Ban changes nothing.** Bans that Fail2Ban restores after
  a restart were already reported, so they are not reported again, and their
  verdicts stay active, also with `revoke_on_unban = true`. Fail2Ban runs the
  unban action for every ban when it stops; the action recognizes the bans
  that continue because Fail2Ban keeps them in its ban database (`dbfile`).
  The same holds when you stop a jail: its verdicts then last until their TTL.
- **One verdict per address, shared by all jails.** If an address is banned
  again while its verdict is active, `obied` refreshes that verdict (new TTL,
  failure counts added up) instead of publishing a second one. A ban within
  60 s after the verdict was issued or last refreshed is only counted: its events go
  into the next refresh, but its TTL, reason and evidence are dropped. So a
  `recidive` ban seconds after an `sshd` ban does not extend the verdict (see
  [ADR 0012](../adr/0012-local-verdict-reporting.md)).
- **Every ban is reported, however long the log lines.** By default the
  action does not touch the matched lines. With `evidence = true`, all
  matched lines of a ban together must stay below 128 KiB: Fail2Ban passes
  them to the action's shell as one argument, and Linux starts no program
  with a longer one. A ban above that limit is **not reported**, and only
  Fail2Ban's own log says so (`Argument list too long`). Web servers log
  request lines, referrers and browser names of many kilobytes, so an
  attacker can exceed the limit at will: turn `evidence` on only for jails
  whose log lines are short, such as `sshd`.

## Requirements

- Fail2Ban 0.11 or newer. Its actions run as root, which may use the admin
  socket. `make fail2ban-versions` sends a real ban and unban through the
  action with the Fail2Ban of current distributions; the versions it
  passed are listed in
  [performance.md](../operations/performance.md#fail2ban-versions).
  Fail2Ban 0.10 reports bans as well, but does not pass the ban time to the
  action: the verdict then lives for `decision.default_ttl` (7 days).
- `obied` running on the same host, and `obiectl` on Fail2Ban's `PATH`
  (usually `/usr/local/bin` or `/usr/bin`). Otherwise set the action's
  `obiectl` parameter to the absolute path.
- `logger` (util-linux or bsdutils) for the syslog messages. Without it, the
  messages go to stderr, which Fail2Ban writes to its own log.

## Install

1. Copy the action into Fail2Ban's configuration:

   ```sh
   sudo install -m 0644 contrib/fail2ban/action.d/obie.conf /etc/fail2ban/action.d/obie.conf
   ```

2. Add `obie` to the actions of every jail that should report, in
   `/etc/fail2ban/jail.local` or a file in `/etc/fail2ban/jail.d/`. Keep the
   jail's existing ban action, which is `%(action_)s` by default. The indented
   second line is the one line OBIE needs:

   ```ini
   [sshd]
   enabled = true
   action  = %(action_)s
             obie
   ```

3. Check the configuration and restart Fail2Ban. A reload is not enough:
   it does not add an action to a jail that is already running.

   ```sh
   sudo fail2ban-client -t
   sudo systemctl restart fail2ban
   ```

If `admin.socket` in `obie.yaml` is not the default `/run/obie/obie.sock`, pass
it to the action: `obie[socket=/path/to/obie.sock]`.

To update the action later, copy the new file over the old one and let
Fail2Ban read it. For jails that use the action already, a reload is
enough, and it leaves their bans alone:

```sh
sudo fail2ban-client reload
```

## Jail parameters

Parameters are passed in brackets after the action name, for example
`obie[reason=password_bruteforce, confidence=0.9]`. All of them are optional.

| Parameter         | Default          | Meaning |
|-------------------|------------------|---------|
| `protocol`        | from jail name   | Attacked service, e.g. `ssh`, `http`, `smtp`. If empty, it is derived from the jail name: `*ssh*`/`*dropbear*` → `ssh`; `*postfix*`/`*exim*`/`*sendmail*`/`*smtp*` → `smtp`; `*dovecot*`/`*courier*`/`*imap*` → `imap`; `*ftp*` → `ftp`; `*nginx*`/`*apache*`/`*lighttpd*`/`*http*` → `http`; otherwise the jail name in lower case, with every character outside `a-z0-9_-` replaced by `_` and cut to 32 characters. |
| `reason`          | `bruteforce`     | Behavior class of the attack, `[a-z0-9_]+`, e.g. `password_bruteforce` or `web_scan`; use a name [other programs know](../spec/obie-0.1.md#43-names-of-services-and-reasons) where one fits. |
| `confidence`      | `0.8` (obiectl)  | Your confidence in the verdict, in `[0, 1]`. [Peers](../glossary.md#peer) weight it with the [trust weight](../glossary.md#trust-weight) they give your node. |
| `mitre`           | `T1110`          | Comma-separated MITRE ATT&CK technique IDs. `T1110` (Brute Force) fits authentication jails. For other jails, set it to something else, or to empty (`mitre=`) to send none. |
| `evidence`        | `false`          | `true`: add the hash of the matched log lines to the verdict. Only for jails whose log lines are short: bans with 128 KiB of matched lines or more are then not reported (see above). |
| `revoke_on_unban` | `false`          | `true`: revoke the verdict when Fail2Ban unbans the address. The verdict is shared by all jails, so this also withdraws it while another jail (e.g. `recidive`) still bans the address; enable it only where that is acceptable. |
| `dbfile`          | `/var/lib/fail2ban/fail2ban.sqlite3` | Fail2Ban's ban database, which `revoke_on_unban` reads. Set it if `sudo fail2ban-client get dbfile` prints another path, and to `None` if Fail2Ban runs without one: it then forgets its bans when it stops, so their verdicts are revoked. |
| `revoke_reason`   | `unbanned`       | Reason given for those revocations. |
| `obiectl`         | `obiectl`        | The `obiectl` binary, as a name on `PATH` or an absolute path. |
| `socket`          | `/run/obie/obie.sock` | `obied`'s admin socket (`admin.socket` in `obie.yaml`). |
| `obiectl_timeout` | `5s`             | How long `obiectl` waits for `obied`. |
| `syslog_priority` | `daemon.warning` | Syslog priority of failure messages. |

The jail's own `protocol` option (`tcp`/`udp`, used by the firewall actions)
does not reach this action. Only the brackets set `protocol` here.

## Example jails

These examples use the filters and log paths that ship with Fail2Ban. Put them
in `/etc/fail2ban/jail.local`.

```ini
[sshd]
enabled = true
action  = %(action_)s
          obie

[nginx-http-auth]
enabled = true
action  = %(action_)s
          obie[reason=password_bruteforce, confidence=0.9]

[postfix-sasl]
enabled = true
action  = %(action_)s
          obie[protocol=smtp, reason=password_bruteforce, revoke_on_unban=true]
```

- `sshd` reports with protocol `ssh` (from the jail name), reason
  `bruteforce` and MITRE `T1110`.
- `nginx-http-auth` reports failed HTTP basic authentication as `http`,
  reason `password_bruteforce`, with a higher confidence.
- `postfix-sasl` reports SASL login failures as `smtp` and revokes the
  verdict when Fail2Ban unbans the address.

For a jail that does not detect authentication failures, set a matching
`mitre`, e.g. `obie[reason=web_scan, mitre=T1595]` for `nginx-botsearch`.

For a WordPress behind Caddy, OBIE brings jails of its own:
[Detecting attacks on WordPress behind Caddy](web-attacks.md).

## Containers

Fail2Ban's own ban may not stop an attacker from reaching a container. Its
usual ban actions (`iptables-multiport`, `iptables-allports`, `nftables`)
add their rule to the `INPUT` chain or the `input` hook. Traffic to a port
that Docker publishes is forwarded and never gets there, so the jail
reports the address as banned while it still reaches your website.

Do one of these, and preferably the first:

- **Let OBIE block it.** With the `obie` action in the jail, [enforce mode](../glossary.md#enforce-mode)
  and [`enforce.nftables.forward: true`](nftables.md#containers-and-published-ports),
  the node drops the address in front of the server and of its containers.
  `sudo obied self-check` warns if the setting is missing.
- **Send Fail2Ban's rule to Docker's own chain.** With an iptables action,
  set `chain = DOCKER-USER` in the jail. Docker rewrites the port before
  that chain, so match every port with `iptables-allports`:

  ```ini
  banaction = iptables-allports
  chain     = DOCKER-USER
  ```

  This covers containers only: a jail for a service on the host itself
  keeps the chain `INPUT`.

Check it from another machine: ban its address, and request a page. The
jail also needs the container's log, and the client's real address in it,
not the proxy's or Docker's. A jail that reads a proxy's address bans and
reports the proxy, so put your proxies on the node's allow-list.

## Verify

1. Check that the running jail uses the action. The list must name `obie`;
   if it does not, restart Fail2Ban:

   ```sh
   sudo fail2ban-client get sshd actions
   ```

2. Test the path to `obied` without publishing anything by banning an address
   from a documentation range. `obied` refuses non-public addresses, so the
   action logs the refusal and publishes no verdict:

   ```sh
   sudo fail2ban-client set sshd banip 203.0.113.7
   journalctl -t obie-fail2ban -n 5     # or: grep obie-fail2ban /var/log/syslog
   sudo fail2ban-client set sshd unbanip 203.0.113.7
   ```

   The message `could not report 203.0.113.7 of jail sshd to OBIE (obiectl exit
   code 1): ...` should name the refusal. If it says `obied is not running`
   or `obied did not answer in time`, `obied` is down or not answering, or
   the `socket` parameter is wrong; the message goes on with what to do.

3. After the next real ban, list this node's active verdicts:

   ```sh
   sudo obiectl indicators --mine
   sudo obiectl show --json <banned ip> # details, such as the reason and its end
   ```

   Each ban appears as a verdict with the jail's protocol, reason and failure
   count, expiring at the end of the ban. `journalctl -t obie-fail2ban` shows
   every report: `reported <ip> of jail sshd to OBIE` for one that arrived,
   `could not report …` with the reason for one that did not. `sudo obied
   self-check` reports a jail whose last report failed, and a Fail2Ban that
   does not run.

## Remove

1. Delete the `obie` lines from the jails' `action` options, then remove the
   action and reload Fail2Ban:

   ```sh
   sudo rm /etc/fail2ban/action.d/obie.conf
   sudo fail2ban-client reload
   ```

2. Verdicts already published stay active until their TTL runs out. To
   withdraw them earlier, revoke them:

   ```sh
   sudo obiectl indicators --mine
   sudo obiectl revoke --reason operator_withdrawn <ip>
   ```
