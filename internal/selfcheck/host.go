package selfcheck

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce/nft"
	"github.com/MNCloudwerksTechnology/obie/internal/published"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// commandTimeout bounds every program the checks run.
const commandTimeout = 10 * time.Second

// jailAction matches a jail that uses the obie action in the dump of
// `fail2ban-client -d`, e.g. ['set', 'sshd', 'addaction', 'obie'] or
// ['multi-set', 'sshd', 'action', 'obie', [...]].
var jailAction = regexp.MustCompile(`\['(?:multi-)?set', '([^']+)', '(?:add)?action', 'obie'`)

// refusedAsIntended are parts of obied's answers to reports it refuses by
// design; the getting-started tutorial tests the way from Fail2Ban with one
// of them.
var refusedAsIntended = []string{"is not a public address", "overlaps the allow-listed network",
	"overlaps this node's own address", "overlaps the bootstrap peer address"}

// Next steps of the Fail2Ban check.
const (
	nextInstallFail2Ban = "to report bans, install Fail2Ban (e.g. sudo apt install fail2ban), run install.sh from the release " +
		"again to add OBIE's action, and follow documentation/guides/fail2ban.md"
	nextAddJail = "add obie to the action of a jail in /etc/fail2ban/jail.local and restart Fail2Ban " +
		"(getting started, step 6: documentation/getting-started.md#6-connect-fail2ban)"
	nextTestBan = "test the way from Fail2Ban to the node: sudo fail2ban-client set sshd banip 203.0.113.7, " +
		"then sudo journalctl -t obie-fail2ban -n 1 -o cat (getting started, step 6)"
	nextStartFail2Ban = "start it, now and at every boot: sudo systemctl enable --now fail2ban; " +
		"if it does not start, see why: sudo journalctl -u fail2ban -n 20"
	nextReportsFail     = "see documentation/operations/troubleshooting.md#fail2ban-reports-do-not-arrive for every message and its fix"
	nextRestartFail2Ban = "restart Fail2Ban (a reload is not enough): sudo systemctl restart fail2ban"
)

// runningActions is how fail2ban-client get <jail> actions starts its
// answer: the actions follow, separated by commas.
var runningActions = regexp.MustCompile(`^The jail (\S+) has the following actions:\s*$`)

// checkFail2Ban: Fail2Ban has OBIE's action, a jail uses it, and its
// reports reach the node.
func (r *run) checkFail2Ban() Check {
	const id, name = "fail2ban", "Fail2Ban"
	client, lookErr := r.env.LookPath("fail2ban-client")
	info, statErr := os.Stat(r.env.Fail2BanDir)
	if lookErr != nil && (statErr != nil || !info.IsDir()) {
		return newCheck(id, name, warn("Fail2Ban is not installed, so this server reports no attacks of its own; "+
			"the node still acts on its peers' verdicts", nextInstallFail2Ban))
	}
	action := filepath.Join(r.env.Fail2BanDir, "action.d", "obie.conf")
	if _, err := os.Stat(action); err != nil {
		return newCheck(id, name, problem(fmt.Sprintf("Fail2Ban is installed, but OBIE's action %s is not", action),
			fmt.Sprintf("run install.sh from the release again, which adds it, or copy fail2ban/action.d/obie.conf from the release to %s", action)))
	}
	findings := r.jailFindings(client, lookErr)
	return newCheck(id, name, append(findings, ok("OBIE's action is installed: "+action))...)
}

// jailFindings say which jails use the obie action, whether Fail2Ban runs
// them, and whether their reports reach the node.
func (r *run) jailFindings(client string, lookErr error) []finding {
	if lookErr != nil {
		return []finding{warn("fail2ban-client is not on the PATH, so the jails that use OBIE's action cannot be listed",
			`check them yourself: sudo fail2ban-client -d | grep "'obie'"`)}
	}
	out, err := r.command(client, "-d")
	if err != nil {
		next := "check the Fail2Ban configuration: sudo fail2ban-client -t"
		if r.env.Euid() != 0 {
			next = r.asRoot()
		}
		return []finding{warn(fmt.Sprintf("cannot list the jails with fail2ban-client -d: %v", err), next)}
	}
	var names []string
	for _, m := range jailAction.FindAllStringSubmatch(string(out), -1) {
		if !slices.Contains(names, m[1]) {
			names = append(names, m[1])
		}
	}
	// The configuration says nothing about the running Fail2Ban: -d reads
	// the files only.
	_, pingErr := r.command(client, "ping")
	down := fmt.Sprintf("Fail2Ban does not run or does not answer (fail2ban-client ping: %v)", pingErr)
	if len(names) == 0 {
		// As without Fail2Ban, the node works; the tutorial connects a jail
		// only after the first start.
		findings := []finding{warn("no Fail2Ban jail uses OBIE's action yet, so no ban is reported", nextAddJail)}
		if pingErr != nil && r.env.Euid() == 0 {
			findings = append(findings, warn(down, nextStartFail2Ban))
		}
		return findings
	}
	list := strings.Join(names, ", ")
	switch {
	case pingErr != nil && r.env.Euid() != 0:
		// Its socket is open to root only.
		return []finding{warn(fmt.Sprintf("cannot ask Fail2Ban as user %s whether it runs the jails that use OBIE's action: %s", r.me(), list), r.asRoot())}
	case pingErr != nil:
		return []finding{problem(down+", so this server detects and reports no attacks", nextStartFail2Ban)}
	}
	// Fail2Ban adds an action to a running jail only when it restarts: a
	// reload keeps the jail's actions as they were.
	var stale, stopped []string
	for _, name := range names {
		actions, known, err := r.runningActions(client, name)
		switch {
		case err != nil:
			stopped = append(stopped, name)
		case known && !slices.Contains(actions, "obie"):
			stale = append(stale, name)
		}
	}
	jails := ok("jails that report every ban to the node: " + list)
	switch {
	case len(stopped) > 0:
		jails = problem(fmt.Sprintf("Fail2Ban runs without the jail %s, although its configuration enables it: "+
			"attacks on it are neither detected nor reported", strings.Join(stopped, ", ")), nextRestartFail2Ban)
	case len(stale) > 0:
		jails = warn(fmt.Sprintf("Fail2Ban's configuration gives %s OBIE's action, but the running jail does not use it yet, "+
			"so its bans are not reported", strings.Join(stale, ", ")), nextRestartFail2Ban)
	}
	web := webJails(string(out), names)
	// What keeps attacks from being seen explains why no report arrived.
	findings := append([]finding{jails}, r.webFindings(web)...)
	return append(findings, r.reportFindings(names, web)...)
}

// command runs a program within commandTimeout.
func (r *run) command(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(r.ctx, commandTimeout)
	defer cancel()
	return r.env.Command(ctx, name, args...)
}

// runningActions returns the actions the running Fail2Ban uses in a jail;
// known is false if it answers in another form, and err is set if it has no
// such jail.
func (r *run) runningActions(client, jail string) (actions []string, known bool, err error) {
	out, err := r.command(client, "get", jail, "actions")
	if err != nil {
		return nil, false, err
	}
	head, list, _ := strings.Cut(string(out), "\n")
	if m := runningActions.FindStringSubmatch(head); m == nil || m[1] != jail {
		return nil, false, nil
	}
	return strings.FieldsFunc(list, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }), true, nil
}

// reportMessage matches what the Fail2Ban action logs about a ban it reported
// or withdrew. The jail is the first one named: what follows quotes obiectl.
var reportMessage = regexp.MustCompile(`^(reported|could not report|could not revoke) .*? of jail (\S+)`)

// reportFindings say whether the bans of jails reach the node. The last
// message of the action about each jail decides: verdicts the node holds may
// be older than a report that failed, or come from elsewhere. web are the
// jails among them that read a web server's log.
func (r *run) reportFindings(jails []string, web []webJail) []finding {
	if r.denied() {
		return []finding{r.cannotAsk("whether bans reach it")}
	}
	if !r.running() {
		return []finding{warn("whether bans reach the node shows only while it runs", "start the node, then run the self-check again")}
	}
	messages, err := r.actionMessages()
	if err != nil {
		return []finding{warn(fmt.Sprintf("cannot read in the journal whether the last reports reached the node: %v", err),
			"look for messages of OBIE's action yourself: sudo grep obie-fail2ban /var/log/syslog")}
	}
	lastOf := map[string]string{} // by jail
	var last string
	arrived := false // any report, by the log
	for _, message := range messages {
		m := reportMessage.FindStringSubmatch(message)
		if m == nil || !slices.Contains(jails, m[2]) {
			continue
		}
		last, lastOf[m[2]] = message, message
		arrived = arrived || m[1] == "reported"
	}
	banned := bannedProxies(web, lastOf)
	var failed []finding
	for _, jail := range jails {
		message := lastOf[jail]
		if !strings.HasPrefix(message, "could not") || isRefusedAsIntended(message) {
			continue
		}
		what, next := "the last report failed: ", nextReportsFail
		if strings.HasPrefix(message, "could not revoke") {
			what = "the last withdrawal of a report failed: "
		}
		if !arrived {
			// Before OBIE's action logged reports that arrive, only failures
			// were in the log; Fail2Ban runs the old action until a reload.
			next += "; if bans have reached the node since, Fail2Ban runs an older version of OBIE's action, which logs only failures: " +
				"load the installed one with sudo fail2ban-client reload"
		}
		failed = append(failed, problem(what+message, next))
	}
	switch {
	case len(failed) > 0:
		return append(failed, banned...)
	case len(banned) > 0:
		return banned
	case isRefusedAsIntended(last):
		return []finding{ok("the last report reached the node, which refused it as intended: " + last)}
	case last != "":
		return []finding{ok("the last report reached the node: " + last)}
	}
	if n, err := r.ownVerdicts(); err == nil && n > 0 {
		return []finding{ok("the node holds verdicts of its own, and no report has failed in the past day")}
	}
	return []finding{warn("no ban has reached the node yet", nextTestBan)}
}

// isRefusedAsIntended reports whether message is about a report that the
// node refuses by design.
func isRefusedAsIntended(message string) bool {
	return slices.ContainsFunc(refusedAsIntended, func(part string) bool { return strings.Contains(message, part) })
}

// ownVerdicts counts (up to one) active verdicts this node published.
func (r *run) ownVerdicts() (int, error) {
	ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
	defer cancel()
	id, err := r.node.Identity(ctx)
	if err != nil {
		return 0, err
	}
	page, err := r.node.Indicators(ctx, admin.IndicatorsQuery{Publisher: id.PeerID, Limit: 1})
	if err != nil {
		return 0, err
	}
	return len(page.Indicators), nil
}

// actionMessages returns what the Fail2Ban action logged in the past day,
// oldest first.
func (r *run) actionMessages() ([]string, error) {
	out, err := r.command("journalctl", "--quiet", "--no-pager", "--output", "cat",
		"--identifier", "obie-fail2ban", "--since", "-24h", "--lines", "10000")
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n"), nil
}

// checkFirewall: in enforce mode, the backend can block.
func (r *run) checkFirewall() Check {
	const id, name = "firewall", "Firewall"
	if r.cfg == nil {
		return r.notChecked(id, name)
	}
	var findings []finding
	mode := r.cfg.Node.Mode
	blocks := mode == config.ModeEnforce
	if s := r.switched(); s != nil {
		findings = append(findings, r.switchFinding(s))
		blocks = blocks || s.State == blocking.StateTrial
		if s.ConfiguredMode != mode {
			findings = append(findings, warn(fmt.Sprintf("the configuration sets %s mode, but the node still uses %s mode", mode, s.ConfiguredMode),
				"reload the node to apply the configuration: sudo systemctl reload obied"))
		}
	} else if r.running() && r.status.Mode != string(mode) {
		findings = append(findings, warn(fmt.Sprintf("the configuration sets %s mode, but the node runs in %s mode", mode, r.status.Mode),
			"reload the node to apply the configuration: sudo systemctl reload obied"))
	}
	switch {
	case !blocks:
		findings = append(findings, ok("not needed yet: in observe mode the node blocks nothing"))
	case r.cfg.Enforce.Backend == config.BackendDryRun:
		findings = append(findings, warn("enforce mode with the dryrun backend blocks nothing: it only logs what it would block",
			"to block, set enforce.backend: nftables and restart: sudo systemctl restart obied"))
	default:
		findings = append(findings, r.nftablesFinding())
		findings = append(findings, r.publishedFindings()...)
	}
	return newCheck(id, name, findings...)
}

// switched returns the running node's emergency stop or trial; nil if
// node.mode decides, or the node is not known.
func (r *run) switched() *blocking.Status {
	if !r.running() || r.status.Blocking == nil || r.status.Blocking.State == blocking.StateNormal {
		return nil
	}
	return r.status.Blocking
}

// switchFinding says that the node does not do what node.mode says.
func (r *run) switchFinding(s *blocking.Status) finding {
	if s.State == blocking.StateTrial {
		return warn(fmt.Sprintf("blocking is on trial until %s; without a confirmation the node then removes its blocks",
			s.Trial.Until.UTC().Format(time.RFC3339)), "if you still reach everything, keep blocking: "+r.obiectl()+" confirm-blocking")
	}
	until := "until it is released"
	if s.Stop.Until != nil {
		until = "until " + s.Stop.Until.UTC().Format(time.RFC3339)
	}
	text := "blocking is stopped " + until + ": the node blocks nothing, whatever node.mode says"
	if s.Stop.Note != "" {
		text += " (note: " + s.Stop.Note + ")"
	}
	return warn(text, "to block again: "+r.obiectl()+" release-blocking")
}

// publishedFindings say whether the ports that containers publish on this
// host are protected: their traffic is forwarded and passes only the
// optional forward chain. A host that forwards nothing has none.
func (r *run) publishedFindings() []finding {
	if !r.env.Forwarding() {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
	defer cancel()
	ports, err := r.env.Published(ctx)
	switch {
	case errors.Is(err, fs.ErrPermission) && r.env.Euid() != 0:
		return []finding{warn(fmt.Sprintf("cannot check as user %s whether ports published by containers are protected", r.me()), r.asRoot())}
	case err != nil:
		return []finding{warn(fmt.Sprintf("cannot tell whether containers publish ports on this server: %v", err),
			"if they do, set enforce.nftables.forward: true in "+r.env.ConfigPath+" and restart: sudo systemctl restart obied")}
	case len(ports) == 0:
		return nil
	case !r.cfg.Enforce.NFTables.Forward:
		return []finding{warn(fmt.Sprintf("ports published by containers are not protected: blocked addresses still reach %s, "+
			"because this traffic is forwarded and enforce.nftables.forward is off", published.List(ports)),
			"set enforce.nftables.forward: true in "+r.env.ConfigPath+" and restart: sudo systemctl restart obied "+
				"(documentation/guides/nftables.md#containers-and-published-ports)")}
	}
	if r.running() && r.status.Mode == string(config.ModeEnforce) {
		if forwards, err := r.env.Forwards(ctx); err == nil && !forwards {
			return []finding{warn(fmt.Sprintf("ports published by containers are not protected yet: blocked addresses still reach %s, "+
				"because the running node does not use enforce.nftables.forward", published.List(ports)),
				"restart the node to apply the setting: sudo systemctl restart obied")}
		}
	}
	return []finding{ok("ports published by containers are protected too: " + published.List(ports))}
}

// nftablesFinding says whether the nftables backend works: as the running
// node reports it, or else as a probe of the kernel finds it.
func (r *run) nftablesFinding() finding {
	if r.running() && r.status.Mode == string(config.ModeEnforce) {
		sub, found := r.status.Subsystems["enforce"]
		switch {
		case found && strings.Contains(sub.Detail, string(config.BackendDryRun)):
			return warn("the running node still enforces with the dryrun backend, which blocks nothing",
				"restart the node to switch to nftables: sudo systemctl restart obied")
		case found && sub.Ready:
			return ok(strings.TrimSuffix("the nftables backend blocks through the table inet obie; "+sub.Detail, "; "))
		case found && strings.Contains(sub.Error, "CAP_NET_ADMIN"):
			return problem("the nftables backend cannot block: "+sub.Error,
				"run obied under the shipped systemd unit, which grants CAP_NET_ADMIN, and restart it")
		case found:
			return problem("the nftables backend cannot block: "+sub.Error,
				"see what the node says: "+r.obiectl()+" status; sudo journalctl -u obied -n 50")
		}
	}
	ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
	defer cancel()
	err := r.env.NFTables(ctx)
	switch {
	case err == nil:
		return ok("nftables is available: the node can block through its own table inet obie")
	case errors.Is(err, nft.ErrPermission) && r.env.Euid() != 0:
		return warn(fmt.Sprintf("cannot check nftables as user %s", r.me()), r.asRoot())
	case errors.Is(err, nft.ErrPermission):
		return problem(fmt.Sprintf("nftables cannot be used even by root: %v", err),
			"give obied CAP_NET_ADMIN (the shipped systemd unit does; a container needs it granted, e.g. --cap-add NET_ADMIN), or stay in observe mode")
	}
	return problem(fmt.Sprintf("nftables cannot be used: %v", err),
		"use a Linux kernel with nftables (load it with: sudo modprobe nf_tables), or stay in observe mode")
}

// checkSession: the address of the operator's SSH session is protected
// from being blocked; otherwise the report warns of a lockout.
func (r *run) checkSession() Check {
	const id, name = "session", "SSH session"
	addr, found := r.env.Session()
	if r.cfg == nil {
		return r.notChecked(id, name)
	}
	if !found {
		if r.managementDeclared() {
			return newCheck(id, name, ok("no SSH session found; the allow-list or an override names the addresses you manage this server from"))
		}
		return newCheck(id, name, warn("no SSH session found, and no address you manage this server from is declared: a block could lock you out",
			"add the addresses you connect from, such as your office or VPN, to allowlist.cidrs in "+r.env.ConfigPath+
				" and reload: sudo systemctl reload obied; or run the self-check in your SSH session, which then checks its address"))
	}
	how, protected, err := r.protection(addr)
	if err != nil {
		return newCheck(id, name, warn(fmt.Sprintf("cannot tell whether %s, your SSH session's address, is protected: %v", addr, err),
			fmt.Sprintf("ask the running node: %s explain %s", r.obiectl(), addr)))
	}
	if protected {
		return newCheck(id, name, ok(fmt.Sprintf("your SSH session comes from %s, which is protected (%s)", addr, how)))
	}
	enforcing := r.cfg.Node.Mode == config.ModeEnforce || r.running() && r.status.Mode == string(config.ModeEnforce)
	r.lockout, r.enforcing = addr, enforcing
	text := fmt.Sprintf("your SSH session comes from %s, which OBIE does not protect: a block would lock you out", addr)
	next := fmt.Sprintf("protect it: add %s to allowlist.cidrs in %s and reload: sudo systemctl reload obied; "+
		"on a running node also at once: %s allow %s --note \"my SSH session\"",
		netip.PrefixFrom(addr, addr.BitLen()), r.env.ConfigPath, r.obiectl(), addr)
	f := problem(text, next)
	if !enforcing {
		f = warn(text+" once the node enforces", next)
	}
	if r.denied() {
		// The allow-list of the configuration does not protect it; an
		// override on the running node might.
		return newCheck(id, name, f, r.cannotAsk("about overrides of "+addr.String()))
	}
	return newCheck(id, name, f)
}

// managementDeclared reports whether the operator allow-listed any address
// or network, in the configuration or with an override on the running
// node.
func (r *run) managementDeclared() bool {
	if len(r.cfg.Allowlist.CIDRs)+len(r.cfg.Allowlist.Files)+len(r.cfg.Allowlist.Hosts) > 0 {
		return true
	}
	if !r.running() {
		return false
	}
	ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
	defer cancel()
	resp, err := r.node.Overrides(ctx)
	return err == nil && slices.ContainsFunc(resp.Overrides, func(o admin.OverrideResponse) bool { return o.Action == admin.ActionForceAllow })
}

// protection says whether addr is never blocked, and why: as the running
// node explains it, overrides included, or else as the allow-list of the
// configuration has it.
func (r *run) protection(addr netip.Addr) (how string, protected bool, err error) {
	if r.running() {
		ctx, cancel := context.WithTimeout(r.ctx, callTimeout)
		d, err := r.node.Explain(ctx, addr.String())
		cancel()
		if err == nil {
			if d.State != admin.StateAllowed {
				return "", false, nil
			}
			if d.Sovereignty != nil && d.Sovereignty.Note != "" {
				return d.Sovereignty.Note, true, nil
			}
			return d.Reason, true, nil
		}
	}
	ctx, cancel := context.WithTimeout(r.ctx, sovereignty.ResolveTimeout)
	defer cancel()
	allow, err := sovereignty.Build(ctx, r.cfg, r.env.Allowlist, slog.New(slog.DiscardHandler))
	if err != nil {
		return "", false, err
	}
	kind := obieproto.KindIPv4
	if addr.Is6() {
		kind = obieproto.KindIPv6
	}
	ruling := sovereignty.Judge(obieproto.Indicator{Kind: kind, Value: addr.String()}, allow, nil, r.env.Now())
	return ruling.Reason, ruling.Effect == sovereignty.EffectAllow, nil
}
