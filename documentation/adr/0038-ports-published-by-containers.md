# ADR 0038: Ports published by containers

- **Status:** Accepted
- **Date:** 2026-12-24
- **Work package:** [#4038](https://openproject.niew.dev/work_packages/4038)
- **Amends:** [ADR 0015](0015-nftables-enforcement-backend.md) (nftables
  backend), [ADR 0027](0027-setup-assistant-and-self-check.md) (setup and
  self-check)

## Context

Docker publishes a port with a destination NAT rule. The packets are then
forwarded and pass the `forward` hook, never the `input` hook. The table
`inet obie` has a forward chain only with `enforce.nftables.forward`, which
is off by default. On a server whose website runs in a container, the node
therefore listed attackers as blocked and applied while each of their
requests was answered, and the self-check reported no problem.

## Decision

- **The default stays `false`.** A new default would change what existing
  nodes filter at their next restart: on a router or VPN gateway they would
  start to drop traffic between other machines, and possibly an operator's
  own way in. The setting is proposed where it is needed instead.
- **Detection** (`internal/published`) reads the NAT rules: the output of
  `iptables-save -t nat` and `ip6tables-save -t nat`, which covers both
  iptables variants, and native nftables rules over netlink. A rule with
  destination NAT publishes a port unless its destination is loopback. It
  runs only as root in `obied setup` and `obied self-check`, and only if
  the kernel forwards packets. The daemon does not detect anything and
  never gets the container runtime's socket, which would make it root.
- **Setup** asks one more question on a server with published ports, with
  *yes* suggested. Without questions, `--protect-published auto` (the
  default) switches the setting on if there are such ports and says so. The
  file then also selects the nftables backend in observe mode, so that
  switching to enforce mode later needs nothing else.
- **Self-check** warns in enforce mode if there are published ports and the
  setting is off, if the running node was not restarted since it was
  switched on (the table has no forward chain), and if the rules cannot be
  read.
- **Test:** `make docker-check` runs a Docker daemon of its own in a
  privileged container, with a program on a host port, a container with a
  published port and two clients, over IPv4 and IPv6, and restarts Docker
  and removes the table in between. CI runs it.

## Consequences

- An upgraded node behaves as before; the self-check tells its operator
  what to switch on.
- With the setting on, answers of a blocked address to a connection a
  container opened are dropped as well.
- Containers that publish no port but have an address of their own are not
  detected; the guide says to set the option by hand.
