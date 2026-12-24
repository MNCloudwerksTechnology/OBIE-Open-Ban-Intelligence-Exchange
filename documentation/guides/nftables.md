# Enforcing with nftables

With `enforce.backend: nftables` in
[enforce mode](../glossary.md#enforce-mode) (`node.mode: enforce`), the
[node](../glossary.md#node) `obied` drops traffic from blocked addresses
through its own nftables table. It never changes any other table, so it
coexists with an existing ruleset, firewalld, Docker or iptables-nft. See
ADR 0015 for the design.

## What obied creates

```text
table inet obie {
	set obie_v4 {
		type ipv4_addr
		flags interval,timeout
		counter
	}
	set obie_v6 {
		type ipv6_addr
		flags interval,timeout
		counter
	}
	chain input {
		type filter hook input priority -10; policy accept;
		ip saddr @obie_v4 counter drop comment "obie: counts per entry"
		ip6 saddr @obie_v6 counter drop comment "obie: counts per entry"
	}
}
```

Every element carries the remaining lifetime of its block, so the kernel
removes it on time even if `obied` is not running. Inspect it with
`nft list table inet obie` or `obiectl enforced`.

A block that is extended stays in force without a gap: the element is replaced
in one step. So is the element of an address when a whole range around it is
blocked. Two limits remain. An extension that arrives in the last moment
before the end, less than about half a second on a small table, is applied just
after it. And one that adds 5 seconds or less may only take effect with the next
extension.

The same tests pass on these kernels: Linux 5.15 (Ubuntu 22.04), 6.1
(Debian 12), 6.8 (Ubuntu 24.04), 6.12 (Debian 13) and 7.0. Older ones are not
tested; before Linux 5.8 there are no counts per address.

Every element and both rules count what they drop. The kernel's numbers begin
at zero whenever a block is replaced or the table is created anew; `obied` adds
them up, so use its numbers instead
([what the blocks did](../operations/monitoring.md#what-the-blocks-did)).

## Configuration

```yaml
node:
  mode: enforce
enforce:
  backend: nftables
  nftables:
    forward: false          # true: also drop in a forward chain (routers, container hosts)
    teardown_on_stop: false # true: remove the table when the service stops
```

A table `inet obie` with a different structure (an older version, a manual
edit) is replaced at start; a table deleted or changed by hand is restored
by the next reconciliation (`enforce.reconcile_interval`, plus a second).

## Containers and published ports

A port that a container publishes, for example with
`docker run -p 80:80`, is not a port of the server itself. Docker rewrites
the packets for it and forwards them to the container, so they pass the
`forward` hook and never the `input` hook. With `forward: false`, **a
blocked address still reaches every published port**, although
`obiectl enforced` lists it. Switch the forward chain on wherever
containers publish ports:

```yaml
enforce:
  backend: nftables
  nftables:
    forward: true
```

It takes a restart: `sudo systemctl restart obied`. OBIE proposes the
setting where it matters:

- `obied setup` looks for published ports and proposes to protect them, or
  does so on its own with `--non-interactive` (`--protect-published`).
- `obied self-check` warns in enforce mode while published ports are not
  protected, and names them.

Both read the server's NAT rules (Docker's, Podman's or your own, in
iptables or nftables) as root. OBIE never talks to Docker, and the node
itself does not look for containers. A port published on `127.0.0.1` only
is left out: other hosts cannot reach it. Containers with an address of
their own (macvlan, routed networks) publish no port, so nothing detects
them; set `forward: true` yourself.

What to expect with the setting on:

- Blocked addresses reach neither the server's own ports nor published
  ones, over IPv4 and IPv6.
- Everything else the server forwards is filtered as well: a blocked
  address also gets no traffic through a router or VPN gateway.
- The drop works by source address in both directions of a connection: when
  a container opens a connection to a blocked address, the answers are
  dropped and the connection fails.
- A restart of Docker does not touch OBIE's table. A reload of the
  firewall that flushes every table (`nft flush ruleset`, the default of
  the `nftables` service) removes it; the node puts it back with its next
  pass, `enforce.reconcile_interval` (10 seconds) plus about a second
  later. Such a flush removes Docker's own rules as well, until you restart
  Docker.

Fail2Ban's own ban does not necessarily cover published ports either; see
[the Fail2Ban guide](fail2ban.md#containers).

## Permissions

`obied` needs CAP_NET_ADMIN, nothing more. Without it every nftables call
fails with `nftables access denied: obied needs CAP_NET_ADMIN`. The shipped
unit [`packaging/systemd/obied.service`](../../packaging/systemd/obied.service)
(installed by `install.sh`, see
[install.md](../operations/install.md)) runs obied as the user `obie` with
exactly that:

```ini
[Service]
User=obie
AmbientCapabilities=CAP_NET_ADMIN
CapabilityBoundingSet=CAP_NET_ADMIN
ExecStopPost=-/usr/local/bin/obied teardown-firewall --on-stop --config /etc/obie/obie.yaml
```

`teardown-firewall --on-stop` only removes the table if the node was
started with `enforce.nftables.teardown_on_stop: true`; by default the blocks
stay across restarts until they expire. The node records the setting in its
runtime directory (the unit's `RuntimeDirectory=`) when it starts, so a
mistake made in the configuration since then does not keep the blocks.
Without that directory the configuration file decides.

After a reboot, the unit `obied-restore.service` puts the stored blocks back
before the network starts
([what happens at boot](../operations/troubleshooting.md#what-happens-at-boot)).

## Uninstall

Stop the service, then remove the table with every block:

```sh
sudo obied teardown-firewall
```

Switching the node to `observe` mode (`node.mode: observe` and a reload)
removes the table as well.
