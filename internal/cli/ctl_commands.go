package cli

import (
	"context"
	"io"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
)

// ctlName is the name of the operator CLI.
const ctlName = "obiectl"

// command is an obiectl command.
type command struct {
	commandHelp
	run func(ctx context.Context, client *admin.Client, args []string, stdout, stderr io.Writer) int
}

// ctlTool describes obiectl.
func ctlTool() *tool {
	t := &tool{
		name:    ctlName,
		summary: "control the OBIE node running on this server",
		usage:   []string{"[global flags] <command> [flags] [arguments]"},
		description: `obiectl talks to the node on this server, obied, through its admin socket.
It shows what the node knows and decides, lets you overrule it for single
addresses and ranges, and reports attacks to your peers as signed verdicts.

It needs a running node, and root or membership in the group that owns the
admin socket (admin.socket_group, obie by default). Members of
admin.read_only_group, if the node has one, may use what changes nothing.`,
		start: `Start here: sudo obiectl status shows whether the node runs and whether it
blocks (enforce mode) or only observes. Then sudo obiectl decisions --state block
lists what it blocks, or would block in observe mode.
Help on a command: obiectl help <command>, or obiectl <command> --help.`,
		globalFlags: true,
		flagsIntro:  "Global flags, before the command",
		run:         RunCtl,
	}
	for _, c := range ctlCommands() {
		t.commands = append(t.commands, c.commandHelp)
	}
	return t
}

// peerIDExample is a peer ID for the examples.
const peerIDExample = "12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf"

// ctlCommands are the commands of obiectl, in the order the overview lists
// them within their group.
func ctlCommands() []command {
	return []command{
		{commandHelp: commandHelp{
			name: "status", group: groupLook,
			summary: "show whether the node runs, its mode and the state of its subsystems",
			usage:   []string{"[--json]"},
			description: `Shows the node's mode first: OBSERVE (it decides but blocks nothing) or
ENFORCE (it blocks through the firewall; with enforce.backend: dryrun it
says that nothing is blocked). Then its version, how long it has been
running, whether it is ready, and one row per subsystem with its
state and any error. If the last reload was rejected, a setting waits for a
restart or events wait to be sent to the peers, it says so. Run it first
when something seems wrong. --json also has the digest of the running
configuration and when it was loaded.`,
			examples: []example{
				{"See whether the node runs and whether it blocks:", "sudo obiectl status"},
				{"The same for a monitoring script:", "sudo obiectl status --json"},
			},
		}, run: runStatus},
		{commandHelp: commandHelp{
			name: "peers", group: groupLook,
			summary: "list the connected peers with their trust weight and latency",
			usage:   []string{"[--json]"},
			description: `Lists every peer the node is connected to right now: its peer ID, the name
and trust weight you gave it in trust.publishers, whether it is a bootstrap
peer, since when it is connected, the round-trip time and its addresses.
With --json, each peer also has its GossipSub score (gossip_score), once
read. A peer you configured that is not listed is not connected; obied
self-check tests whether it answers.`,
			examples: []example{
				{"See which peers are connected:", "sudo obiectl peers"},
				{"Only their peer IDs, for a script:", "sudo obiectl peers --json | jq -r '.peers[].peer_id'"},
			},
		}, run: runPeers},
		{commandHelp: commandHelp{
			name: "identity", group: groupLook,
			summary: "show this node's peer ID and key fingerprint",
			usage:   []string{"[--json]"},
			description: `Shows the peer ID that other operators put into their configuration to
connect to and trust this node, and the fingerprint of its key, never the
key itself. obied identity shows the same without a running node.`,
			examples: []example{
				{"Show the peer ID to give to a friend's node:", "sudo obiectl identity"},
			},
		}, run: runCtlIdentity},
		{commandHelp: commandHelp{
			name: "decisions", group: groupLook,
			summary: "list what the node decided for each address: block, allowed or none",
			usage:   []string{"[--state block|none|allowed] [--limit <n>] [--json]"},
			description: `Lists the node's decision on every address and range it holds verdicts or
overrides for: block (it blocks the address, or would in observe mode),
allowed (the allow-list or an override protects it) or none (not enough
trusted publishers agree), with the score, the number of publishers, when
the decision ends and why it was made. obiectl explain shows the details
of one address.

It starts with how many decisions there are in each state, then lists at
most --limit of them, blocks first; the last line says how to see the
others. --json always has every decision.`,
			examples: []example{
				{"See what the node blocks, or would block in observe mode:", "sudo obiectl decisions --state block"},
				{"List every decision, however many there are:", "sudo obiectl decisions --limit 0"},
				{"Every decision as JSON, for a script:", "sudo obiectl decisions --json"},
			},
			values: map[string][]string{"state": {"block", "none", "allowed"}},
		}, run: runDecisions},
		{commandHelp: commandHelp{
			name: "explain", group: groupLook, operand: "address or range",
			summary: "explain why an address or range is or is not blocked",
			usage:   []string{"[--json] <address | range>"},
			description: `Shows the decision on the address or range and the reason for it: the
score against the threshold, the number of publishers against the quorum,
whether local autoblock, the allow-list or an override applies, and one row
per publisher with its trust weight, confidence and share of the score.
Publishers of one group count once; it says how each group counts, and
whether that prevented a block. For a block it shows who reported the
address first and what the firewall dropped. The address may also be written as an
indicator key, such as ipv4:203.0.113.7.`,
			examples: []example{
				{"Ask why an address is blocked, or why not:", "sudo obiectl explain 203.0.113.7"},
				{"Ask about a whole range:", "sudo obiectl explain 198.51.100.0/24"},
			},
		}, run: runExplain},
		{commandHelp: commandHelp{
			name: "indicators", group: groupLook,
			summary: "list the addresses and ranges that have active verdicts",
			usage:   []string{"[--mine | --publisher <peer ID>] [--limit <n>] [--cursor <cursor>] [--json]"},
			description: `Lists the active verdicts the node holds, one row per verdict, grouped by
address or range, a page at a time. When more follow, the last line says
how to get the next page. Unlike the other listings, --limit is the size
of a page and --json holds one page too, with next_cursor for the next.`,
			examples: []example{
				{"See what this node has reported itself:", "sudo obiectl indicators --mine"},
				{"See what one peer has reported:", "sudo obiectl indicators --publisher " + peerIDExample},
			},
		}, run: runIndicators},
		{commandHelp: commandHelp{
			name: "show", group: groupLook, operand: "address or range",
			summary: "show every active verdict on one address or range",
			usage:   []string{"[--json] <address | range>"},
			description: `Lists the active verdicts on the address or range from every publisher,
with their action, confidence, number of events, reason, when they were
issued and end, and their event ID, which obiectl revoke accepts.`,
			examples: []example{
				{"See who reported an address and why:", "sudo obiectl show 203.0.113.7"},
			},
		}, run: runShow},
		{commandHelp: commandHelp{
			name: "overrides", group: groupLook,
			summary: "list your overrides: the addresses you always allow or always block",
			usage:   []string{"[--json]"},
			description: `Lists the overrides set with obiectl allow and obiectl block, with when each
ends and the note you gave it.`,
			examples: []example{
				{"See which addresses you overruled:", "sudo obiectl overrides"},
			},
		}, run: runOverrides},
		{commandHelp: commandHelp{
			name: "enforced", group: groupLook,
			summary: "list the blocks the firewall applies right now",
			usage:   []string{"[--limit <n>] [--json]"},
			description: `Lists the addresses and ranges the enforcement backend applies, with when
each block ends: first how many there are, then at most --limit of them.
With enforce.backend: nftables it also shows how many packets each one
dropped, and whether this node or another one reported the address first.
In observe mode the list is empty. With enforce.backend: dryrun it says
that nothing is blocked, and lists what the node would block.
sudo nft list table inet obie shows what the kernel holds.`,
			examples: []example{
				{"See what the firewall blocks right now:", "sudo obiectl enforced"},
			},
		}, run: runEnforced},
		{commandHelp: commandHelp{
			name: "summary", group: groupLook,
			summary: "sum up what the blocks did in a period, without naming anyone",
			usage:   []string{"[--from <day>] [--to <day>] [--json]"},
			description: `Counts, for a period of whole days (UTC), the addresses and ranges the
firewall blocked, how many of them sent packets while they were blocked, and
how many another node had reported first; and the packets dropped. It names
no address, peer or group, so that you can pass it on. The default is the
last 30 days with today.

Ended blocks are kept for store.ended_retention (30 days by default); set it
to 62d to sum up any whole month. It tells when the counts begin, and when
packets may be missing from them. It needs enforce.backend: nftables.`,
			examples: []example{
				{"Sum up the last 30 days:", "sudo obiectl summary"},
				{"Sum up one month:", "sudo obiectl summary --from 2026-11-01 --to 2026-11-30"},
				{"The same for a report:", "sudo obiectl summary --from 2026-11-01 --to 2026-11-30 --json"},
			},
		}, run: runSummary},
		{commandHelp: commandHelp{
			name: "allow", group: groupDecide, operand: "address or range",
			summary: "always allow an address or range: never block it",
			usage:   []string{"<address | range> [--ttl <duration>] [--note <text>] [--json]"},
			description: `Sets an override that never blocks the address or range, whatever the mesh
reports. It beats every other rule, including the allow-list and always-block
overrides on overlapping ranges. It stays until you remove it with obiectl
unoverride, or until --ttl ends it.`,
			examples: []example{
				{"Never block your office network:", `sudo obiectl allow 198.51.100.0/24 --note "office"`},
				{"Allow an address for a day while you look into a false alarm:",
					`sudo obiectl allow 203.0.113.7 --ttl 1d --note "false alarm, ticket 4711"`},
			},
		}, run: runAllow},
		{commandHelp: commandHelp{
			name: "block", group: groupDecide, operand: "address or range",
			summary: "always block an address or range, whatever its score",
			usage:   []string{"<address | range> [--ttl <duration>] [--note <text>] [--json]"},
			description: `Sets an override that blocks the address or range whatever the mesh
reports. It beats the networks you added to the allow-list (allowlist.cidrs
and allowlist.files), but never the protected addresses: the built-in
ranges, this node's own addresses and its bootstrap peers. In observe mode
nothing is blocked, but the decision shows it.`,
			examples: []example{
				{"Block a scanner for a week:", `sudo obiectl block 203.0.113.7 --ttl 7d --note "scans our web server"`},
			},
		}, run: runBlock},
		{commandHelp: commandHelp{
			name: "unoverride", group: groupDecide, operand: "address or range",
			summary: "remove your override of an address or range",
			usage:   []string{"<address | range> [--json]"},
			description: `Removes the override set with obiectl allow or obiectl block. The node then
decides on the address as before, by the allow-list and the verdicts, and
shows the decision now.`,
			examples: []example{
				{"Let the mesh decide on an address again:", "sudo obiectl unoverride 203.0.113.7"},
			},
		}, run: runUnoverride},
		{commandHelp: commandHelp{
			name: "report", group: groupReport, operand: "address or range",
			summary: "publish a signed verdict on an attacking address or range",
			usage: []string{
				"--protocol <service> --reason <class> [flags] <address | range>",
				"--protocol <service> --reason <class> [flags] --ip <address | range>",
			},
			description: `Turns a detection on this server into a verdict signed with the node's key
and sends it to the peers. With local autoblock (on by default) it counts
on this node at once. Log lines given as evidence are hashed on this
server: only the hash and the number of events leave it. Protected and
allow-listed addresses are never reported: not this node's own addresses,
its bootstrap peers' or internal ones, nor those on your allow-list as of
the last start or reload.

Reporting the same address again within a minute adds the events to the
next refresh of the verdict; later reports refresh it.`,
			examples: []example{
				{"Report an SSH brute force seen in 12 failed logins:",
					"sudo obiectl report --protocol ssh --reason password_bruteforce --events 12 203.0.113.7"},
				{"Report it with the log lines as evidence; only their hash leaves the server:",
					"grep 203.0.113.7 /var/log/auth.log | sudo obiectl report --protocol ssh --reason password_bruteforce --evidence-from-stdin 203.0.113.7"},
				{"Ask peers to watch, not block, a scanning range for 12 hours:",
					"sudo obiectl report --protocol http --reason scanning --action watch --ttl 12h 198.51.100.0/24"},
			},
			values: map[string][]string{"action": {"ban", "watch"}},
		}, run: runReport},
		{commandHelp: commandHelp{
			name: "revoke", group: groupReport, operand: "event ID, address or range",
			summary: "withdraw a verdict this node published, or all of them",
			usage: []string{"[--reason <reason>] [--json] <event ID | address | range>",
				"--all [--reason <reason>] [--wait <duration>] [--json]"},
			description: `Revokes this node's own active verdict with that event ID, or its verdicts
on that address or range, and tells the peers. Only the publisher of a
verdict can revoke it. obiectl show lists the event IDs.

--all revokes every active verdict of this node, for example before you
remove it, and waits until the withdrawals were sent to a peer. Peers accept
only so many a second, so many verdicts take a while. If none can be sent
for as long as --wait, it lists those that were not and exits with status 1;
they are sent later if the node keeps running. Stop what reports attacks
first, such as Fail2Ban, or there will be new verdicts.`,
			examples: []example{
				{"Withdraw a report that was a false alarm:", "sudo obiectl revoke 203.0.113.7"},
				{"Withdraw one verdict by its event ID:",
					"sudo obiectl revoke --reason incident_closed 1b4e28ba-2fa1-41d2-883f-0016d3cca427"},
				{"Withdraw everything before you remove the node:", "sudo obiectl revoke --all"},
			},
		}, run: runRevoke},
		{commandHelp: commandHelp{
			name: "erase", group: groupManage, operand: "address or range",
			summary: "erase everything this node stores about an address or range",
			usage:   []string{"[--json] <address | range>"},
			description: `Withdraws this node's own verdicts on the address, then removes everything
the node stores about it: the verdicts of every publisher, active and ended,
their signed events, overrides, the counts of its blocks and its records in
the audit log and the files that was rotated to. It prints what was removed.
The audit log records that an address was erased, but not which. An erased
verdict does not return; a new report stores the address again.

A range, of /24 or /48 at the widest, is erased with every address in it. A
wider range that covers the address is not touched, nor is the allow-list.
Other nodes keep their copies until they expire, and the system journal and
your backups are not searched.`,
			examples: []example{
				{"Erase an address on request:", "sudo obiectl erase 203.0.113.7"},
			},
		}, run: runErase},
		{commandHelp: commandHelp{
			name: "reload", group: groupManage,
			summary: "reload the configuration and say whether the node accepted it",
			usage:   []string{"[--json]"},
			description: `Lets the node read its configuration file again, with the roster and
allow-list files it names, and returns once the new settings apply, also in
the firewall. It then lists the settings that changed, and those that need a
restart. If a file has a mistake, the node keeps the configuration it runs
with; the command lists every problem and exits with status 1. --json prints
the outcome for a script: applied, restart_required and the digest of the
configuration, or error and problems.

sudo systemctl reload obied runs this command. SIGHUP reloads too, but gives
no answer.`,
			examples: []example{
				{"Apply a changed configuration:", "sudo obiectl reload"},
				{"See which settings wait for a restart, from a script:", "sudo obiectl reload --json | jq .restart_required"},
			},
		}, run: runReload},
		{commandHelp: commandHelp{
			name: "stop-blocking", group: groupManage,
			summary: "emergency stop: remove every block now and block nothing until released",
			usage:   []string{"[--for <duration>] [--note <text>] [--state-dir <directory>] [--json]"},
			description: `Removes every block from the firewall within seconds and keeps the node from
blocking until obiectl release-blocking, or until --for ends the stop. A
restart, a reboot and a reload of the configuration do not end it. The node
goes on receiving, storing and explaining verdicts meanwhile.

It works without a valid configuration, and also if the node does not
answer: run as root, obiectl then removes the table inet obie itself and
leaves the file stop-blocking in the state directory, which stops the node
as soon as it runs.`,
			examples: []example{
				{"Stop blocking at once:", `sudo obiectl stop-blocking --note "customers cannot reach the shop"`},
				{"Stop for an hour, then block again:", "sudo obiectl stop-blocking --for 1h"},
			},
		}, run: runStopBlocking},
		{commandHelp: commandHelp{
			name: "release-blocking", group: groupManage,
			summary: "end the emergency stop: do what node.mode says again",
			usage:   []string{"[--note <text>] [--json]"},
			description: `Ends the stop of obiectl stop-blocking, of the stop file or of a trial that
was not confirmed. In enforce mode the node applies the blocks that are
valid now, not those from before the stop.`,
			examples: []example{
				{"Let the node block again:", `sudo obiectl release-blocking --note "office network allowed"`},
			},
		}, run: runReleaseBlocking},
		{commandHelp: commandHelp{
			name: "try-blocking", group: groupManage,
			summary: "block on trial: without your confirmation it ends by itself",
			usage:   []string{"--for <duration> [--note <text>] [--json]"},
			description: `Blocks as in enforce mode for the time given, whatever node.mode is. Unless
you confirm with obiectl confirm-blocking, the node then removes its blocks
and only observes, so a block of your own address ends without your doing
anything. The firewall itself ends the blocks at that time, also if the
node has crashed; a restart or a reboot ends the trial at once.

If node.mode is enforce, blocking stays stopped after a trial that was not
confirmed, until obiectl release-blocking.`,
			examples: []example{
				{"Block for ten minutes and see whether everything still works:", "sudo obiectl try-blocking --for 10m"},
			},
		}, run: runTryBlocking},
		{commandHelp: commandHelp{
			name: "confirm-blocking", group: groupManage,
			summary: "confirm the trial: keep blocking",
			usage:   []string{"[--note <text>] [--json]"},
			description: `Ends the trial of obiectl try-blocking and lets the node go on blocking. It
needs node.mode: enforce in the configuration, which alone decides from then
on; set it and reload the node first.`,
			examples: []example{
				{"Keep blocking after a trial:", "sudo obiectl confirm-blocking"},
			},
		}, run: runConfirmBlocking},
		{commandHelp: commandHelp{
			name: "console", group: groupManage,
			summary: "show the web console's address and sign-in token",
			usage:   []string{"[--rotate] [--json]"},
			description: `Prints where the web console serves and the token to sign in with, and on
standard error how to open it, also from another machine. The console is
off unless console.enabled is true in the configuration.`,
			examples: []example{
				{"Get the address and the token to sign in:", "sudo obiectl console"},
				{"Issue a new token and sign every browser out:", "sudo obiectl console --rotate"},
			},
		}, run: runConsole},
		{commandHelp: completionHelp(ctlName), run: func(_ context.Context, _ *admin.Client, args []string, stdout, stderr io.Writer) int {
			return runCompletion(ctlName, args, stdout, stderr)
		}},
	}
}
