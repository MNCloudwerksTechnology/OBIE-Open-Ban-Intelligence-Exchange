# Privacy: what is stored, for how long, and how to erase it

The internet address of an attacker can be personal data, for example under
the GDPR in the EU. This page lists every place where a
[node](../glossary.md#node) keeps addresses, who gets them, how you limit the
time, and how you erase one. It describes the software and is no legal advice:
you decide whether and for how long you may keep and share addresses.

## What the node stores

Paths are those of the installation with systemd. *Default* is how long an
entry stays without [`node.retention`](#limit-how-long).

| What | Where | Purpose | Default | Who gets it |
|---|---|---|---|---|
| **[Verdicts](../glossary.md#verdict)**, this node's and those of other nodes: address or range, attacked service, reason, number of events, a hash of the log lines, times, the publisher's [peer ID](../glossary.md#peer-id) and signature | `/var/lib/obie/db` | Decide what to block | Until they expire: 7 days unless the publisher chose otherwise, at most 30 | This node's own: every node of the mesh. Those of others: relayed to connected peers once, when they arrive |
| **[Revocations](../glossary.md#revocation)**: address, reason, the withdrawn verdict's ID | the same | Stop counting a withdrawn verdict, also if it arrives later | 30 days | As above |
| **Ended verdicts**, withdrawn or expired | the same | Trace a past block back to its cause | 30 days after they would have expired (`store.ended_retention`) | Nobody |
| **IDs of events seen**, without an address | the same | Ignore repeated events | Until the event expires, at most 30 days | Nobody |
| **Events waiting to be sent** | the same | Send them after a restart | Until sent or expired, at most 30 days | Every node of the mesh |
| **Reports kept here**, with [`mesh.publish: false`](federation.md#keep-reports-to-yourself): the IDs of this node's verdicts that no peer has | the same | Never send them, and withdraw the earlier one that peers still have | Until the verdict expires, at most 30 days | Nobody |
| **What passed to and from [external peers](federation.md#exchange-with-other-operators)**: IDs of events and their publishers; the event itself, with its address, while it waits | the same | Send the withdrawal to everyone who got the verdict | Until the verdict expires, at most 30 days; `node.retention` ends only the part with the address | The event: the external peers, or the mesh if it came from them |
| **Blocks and their counts**: address or range, begin, end, dropped packets, who reported it first (this node, another, the operator) | the same | `obiectl enforced` and `obiectl summary` | While blocked, then 30 days (`store.ended_retention`) | Nobody. The totals per day name no address and stay |
| **[Overrides](../glossary.md#override)**: address or range, your note, times | the same; `db/OVERRIDES` while the disk is full | Your exceptions | Until they end or you remove them, then 7 days if they expired | Nobody |
| **Audit log**, if switched on: every decision, override, report and withdrawal with its address, and the operator's user name | `/var/log/obie/audit.jsonl` and the files it was rotated to | Explain afterwards who decided what | Until you rotate it | Your log collector, if you set one up |
| **The last 10,000 audit records** | Memory of `obied` | The web console's activity view | Until `obied` stops | Signed-in users of the console |
| **Blocked addresses** | Kernel, table `inet obie` | Block them | Until the block ends, at most 30 days (`decision.max_ttl`) | Nobody |
| **Messages of the node**, some with an address | System journal | Find faults | What `journald` is set up to | Your log collector, if any |
| **Addresses you protect**: networks, hosts and provider sets of the [allow-list](../glossary.md#allow-list), and the notes in your files | `/etc/obie/obie.yaml` and its backups `obie.yaml.bak`, the files it names, `/var/lib/obie/allowlist.json` | Never block them | Until you remove them; `allowlist.json` follows the configuration | Nobody |
| **This server's and its bootstrap peers' addresses** | `/var/lib/obie/addresses.json` | Never block them, also while the server boots | Replaced when they change | Nobody |
| **The node's key** | `/var/lib/obie/node.key` | Its identity | Until you delete it | Nobody |
| **An emergency stop or trial**: your note, user name, times | `/var/lib/obie` | Survive a restart | Until the next one | Nobody |
| **Trace of events**, off by default: event and peer IDs, no attacker's address | `mesh.trace_path` | Simulations | Until you delete it | Nobody |

Log lines never leave the server and are not stored: a report keeps only their
SHA-256 hash. The [metrics](monitoring.md#metrics) name no address. The
addresses of connected peers are only in memory and in the node's messages.
Fail2Ban keeps its own database and log.

Every node of the mesh gets your node's verdicts, also a node you never heard
of if the mesh is open. A [closed mesh](federation.md#run-a-closed-mesh) limits
them to the listed nodes, and [`mesh.publish:
false`](federation.md#keep-reports-to-yourself) to your own. A hub that
[exchanges with other operators](federation.md#exchange-with-other-operators)
sends them the verdicts of the publishers that agreed.

## Limit how long

One setting limits all of it:

```yaml
node:
  retention: 62d
```

It takes effect with a restart (`sudo systemctl restart obied`), also for what
is stored already. From then on:

- A verdict, a withdrawal and an ended verdict are gone once they are as old as
  the limit, counted from when they were **issued**. A block that needs the
  verdict ends then.
- The record of a block, and of an override that expired, goes at the latest
  that long after it **ended**. An audit record goes by its own **time**. Both
  can be younger than the report behind them: a block that lasted 30 days is
  recorded when it ends.
- The node [rotates the audit log](monitoring.md#rotation) and cleans the files
  it was rotated to.
- Your node's own verdicts live no longer at the peers either, because it could
  not withdraw them any more. Verdicts issued before you set a shorter limit
  keep their expiry there: withdraw them first if you want them gone.

Not limited are overrides in effect and the allow-list, because removing them
could lock you out; the system journal; copies outside the node such as backups
and log collectors; and the kernel's table, whose entries end with their block.

Which limit fits:

- **`none`** (default) keeps what the table above says.
- **At least `62d`** if you want `obiectl summary` for any whole month. It needs
  the blocks of up to 62 days, so set `store.ended_retention: 62d` as well: the
  shorter of the two settings decides.
- **Below `30d`**, blocks can end earlier than the verdicts say, and the summary
  covers only the days within the limit. It says from when it is complete.

A ledger of evidence for reports to providers is
[planned](https://openproject.niew.dev/work_packages/1775). It must obey the
same limit, whatever its own default is.

## Erase an address

If somebody asks you to erase their address:

```sh
sudo obiectl erase 203.0.113.7
```

```text
REMOVED                                       ENTRIES
active verdicts of this node, withdrawn first  1
latest verdicts of every publisher             2
ended verdicts                                 1
signed events                                  4
early withdrawals                              0
overrides                                      0
blocks and their packet counts                 1
audit records                                  5

Other nodes keep their copies until the verdicts expire. The system journal and backups are not
searched. A new report stores the address again.
```

It withdraws your node's own verdict from the peers, then removes every entry
of the address from the database, the firewall and the audit log with its
rotated files, also records whose note names it. A range, such as
`203.0.113.0/24`, is erased with every address in it.

- **The erasure is recorded without the address:** the audit log gets a record
  `address-erased` with who did it and how much was removed.
- **An erased verdict does not return.** The node remembers its ID, which says
  nothing about the address, until the verdict would have expired. A *new*
  report of the same address is new and is stored. To keep an address from
  being blocked again, use `sudo obiectl allow`; that stores it, of course.
- **Records that arrive meanwhile may stay.** The audit log is erased up to
  where it was when the command began, so that it ends during an attack, too. If
  the address is still attacking you, run the command again afterwards.
- **It needs disk space:** as much as the largest file of the audit log takes,
  for a copy without the address. If the disk is too full, the command says so
  and the address stays in the audit log; free up space and run it again.
- **Ranges stay.** A verdict or a rule on a wider range that contains the
  address is not removed. `sudo obiectl explain 203.0.113.7` shows whether one
  applies.
- **The allow-list stays.** The command says if it names the address. Remove it
  from the configuration yourself.
- **What it cannot reach:** the system journal
  (`sudo journalctl --vacuum-time=1d` shortens it), backups, log collectors,
  Fail2Ban, and audit files compressed other than with gzip, which it names.
  The bytes of deleted entries can stay in the database files until the
  database rewrites them; the node does not read them any more.
- A log collector that follows the audit log may read the file again from the
  start, because the node replaces it.

## Withdraw everything

Before you remove a node:

```sh
sudo obiectl revoke --all
```

It withdraws every verdict of the node, waits until the withdrawals were sent,
and lists those that reached no peer. The
[uninstall guide](../guides/uninstall.md) shows the whole way out.

## What other nodes keep

Your control ends at your node. Whatever it sent, other nodes hold a copy, and
no command of yours deletes it:

- A node that gets the withdrawal stops counting the verdict at once, but keeps
  it as an ended one: by default until 30 days after it would have expired.
- A node that is offline when you withdraw counts the verdict until it expires.
- Each operator sets their own limit, and may keep audit logs, backups and
  exports for longer.

Ask the operators of the nodes you share with to erase the address on theirs,
and agree with them on a retention before you start to share. Outside a
[closed mesh](federation.md#run-a-closed-mesh) you cannot know who they are.
