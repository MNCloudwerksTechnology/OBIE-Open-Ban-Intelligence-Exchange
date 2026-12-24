package selfcheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce/nft"
	"github.com/MNCloudwerksTechnology/obie/internal/published"
)

// installFail2Ban creates Fail2Ban's configuration directory, with OBIE's
// action if action is set.
func (h *testHost) installFail2Ban(t *testing.T, action bool) {
	t.Helper()
	dir := filepath.Join(h.env.Fail2BanDir, "action.d")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if action {
		if err := os.WriteFile(filepath.Join(dir, "obie.conf"), []byte("[Definition]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// fail2banDump is what fail2ban-client -d prints for two jails that report
// to OBIE, in the forms of different Fail2Ban versions, and one that does
// not.
const fail2banDump = `['set', 'sshd', 'addaction', 'obie']
['multi-set', 'sshd', 'action', 'obie', [['actionban', '...']]]
['set', 'recidive', 'addaction', 'iptables-allports']
['multi-set', 'nginx-http-auth', 'action', 'obie', [['reason', 'password_bruteforce']]]
`

func TestCheckFail2BanInstallation(t *testing.T) {
	h := newTestHost(t, "")
	assertCheck(t, h.run(t, "fail2ban"), Warning, "Fail2Ban is not installed, so this server reports no attacks of its own",
		"install Fail2Ban")

	h.installFail2Ban(t, false)
	action := filepath.Join(h.env.Fail2BanDir, "action.d", "obie.conf")
	assertCheck(t, h.run(t, "fail2ban"), Problem, "Fail2Ban is installed, but OBIE's action "+action+" is not", "run install.sh from the release again")

	h.installFail2Ban(t, true)
	c := h.run(t, "fail2ban")
	assertCheck(t, c, Warning, "fail2ban-client is not on the PATH", `sudo fail2ban-client -d | grep "'obie'"`)
	if len(c.Details) != 1 || c.Details[0] != "OBIE's action is installed: "+action {
		t.Errorf("details = %q", c.Details)
	}

	h.commands["fail2ban-client"] = func([]string) ([]byte, error) { return nil, errors.New("exit status 255") }
	assertCheck(t, h.run(t, "fail2ban"), Warning, "cannot list the jails with fail2ban-client -d: exit status 255", "sudo fail2ban-client -t")
	h.env.Euid = func() int { return 1000 }
	assertCheck(t, h.run(t, "fail2ban"), Warning, "cannot list the jails", "sudo obied self-check")

	h.commands["fail2ban-client"] = func([]string) ([]byte, error) { return []byte("['set', 'sshd', 'addaction', 'iptables']\n"), nil }
	// Not connected yet, as between steps 5 and 6 of the tutorial: the
	// node works, so it is no problem.
	assertCheck(t, h.run(t, "fail2ban"), Warning, "no Fail2Ban jail uses OBIE's action yet, so no ban is reported", "jail.local")
}

// TestCheckFail2BanStopped: the configuration of a Fail2Ban that does not
// run still names its jails, but nothing is detected.
func TestCheckFail2BanStopped(t *testing.T) {
	h := newTestHost(t, "")
	h.installFail2Ban(t, true)
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	h.node.indicators = 1
	h.commands["journalctl"] = func([]string) ([]byte, error) {
		return []byte("reported 85.10.0.7 of jail sshd to OBIE\n"), nil
	}
	dump := fail2banDump
	h.commands["fail2ban-client"] = func(a []string) ([]byte, error) {
		if a[0] == "-d" {
			return []byte(dump), nil
		}
		return nil, errors.New("exit status 255")
	}
	assertCheck(t, h.run(t, "fail2ban"), Problem, "Fail2Ban does not run or does not answer (fail2ban-client ping: exit status 255), "+
		"so this server detects and reports no attacks", "sudo systemctl enable --now fail2ban")

	// Before a jail is connected it is a warning like the missing jail.
	dump = "['set', 'sshd', 'addaction', 'iptables']\n"
	assertCheck(t, h.run(t, "fail2ban"), Warning, "no Fail2Ban jail uses OBIE's action yet", "jail.local", "sudo systemctl enable --now fail2ban")

	// Only root may ask Fail2Ban.
	dump = fail2banDump
	h.env.Euid = func() int { return 1000 }
	assertCheck(t, h.run(t, "fail2ban"), Warning, "cannot ask Fail2Ban as user alice whether it runs the jails that use OBIE's action: sshd, nginx-http-auth",
		"sudo obied self-check")
}

func TestCheckFail2BanReports(t *testing.T) {
	h := newTestHost(t, "")
	h.installFail2Ban(t, true)
	var args []string
	h.commands["fail2ban-client"] = func(a []string) ([]byte, error) {
		if args == nil {
			args = a
		}
		return []byte(fail2banDump), nil
	}
	c := h.run(t, "fail2ban")
	assertCheck(t, c, Warning, "whether bans reach the node shows only while it runs", "start the node")
	if strings.Join(args, " ") != "-d" || len(c.Details) != 2 || c.Details[0] != "jails that report every ban to the node: sshd, nginx-http-auth" {
		t.Errorf("fail2ban-client %q; details = %q", args, c.Details)
	}

	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	var journal string
	var journalArgs []string
	var journalErr error
	h.commands["journalctl"] = func(a []string) ([]byte, error) { journalArgs = a; return []byte(journal), journalErr }
	assertCheck(t, h.run(t, "fail2ban"), Warning, "no ban has reached the node yet", "sudo fail2ban-client set sshd banip 203.0.113.7")
	if got := strings.Join(journalArgs, " "); !strings.Contains(got, "--identifier obie-fail2ban") || !strings.Contains(got, "--since -24h") {
		t.Errorf("journalctl %s", got)
	}

	journal = "could not report 203.0.113.7 of jail sshd to OBIE (obiectl exit code 1): obiectl: 203.0.113.7 is not a public address\n"
	assertCheck(t, h.run(t, "fail2ban"), OK, "jails that report every ban to the node")
	if c := h.run(t, "fail2ban"); !strings.Contains(strings.Join(c.Details, "\n"), "which refused it as intended: could not report 203.0.113.7") {
		t.Errorf("details = %q", c.Details)
	}

	journal = "could not report 85.21.0.1 of jail sshd to OBIE (obiectl exit code 1): obiectl report: nothing was reported: " +
		"ipv4:85.21.0.1 overlaps this node's own address 85.21.0.1\n"
	assertCheck(t, h.run(t, "fail2ban"), OK, "jails that report every ban to the node")

	journal = "could not report 85.10.0.7 of jail sshd to OBIE (obiectl exit code 127): obiectl: not found"
	assertCheck(t, h.run(t, "fail2ban"), Problem, "the last report failed: could not report 85.10.0.7", "troubleshooting.md#fail2ban-reports-do-not-arrive")

	// Verdicts the node holds are no proof that the last report arrived: they
	// may be older, or come from elsewhere.
	h.node.indicators = 1
	assertCheck(t, h.run(t, "fail2ban"), Problem, "the last report failed: could not report 85.10.0.7", "older version of OBIE's action")

	journal = ""
	c = h.run(t, "fail2ban")
	assertCheck(t, c, OK, "jails that report every ban to the node: sshd, nginx-http-auth")
	if len(c.Details) != 2 || c.Details[0] != "the node holds verdicts of its own, and no report has failed in the past day" {
		t.Errorf("details = %q", c.Details)
	}

	journalErr = errors.New("executable file not found in $PATH")
	assertCheck(t, h.run(t, "fail2ban"), Warning, "cannot read in the journal whether the last reports reached the node: executable file not found", "/var/log/syslog")
}

// TestCheckFail2BanLastReport: the last message about each jail decides,
// whatever verdicts the node holds.
func TestCheckFail2BanLastReport(t *testing.T) {
	const (
		sshdFails  = "could not report 85.10.0.7 of jail sshd to OBIE (obiectl exit code 1): obiectl: obied is not running\n"
		sshdWorks  = "reported 85.10.0.8 of jail sshd to OBIE\n"
		nginxFails = "could not report 85.10.0.9 of jail nginx-http-auth to OBIE (obiectl exit code 127): obiectl: not found\n"
		nginxWorks = "reported 85.10.0.9 of jail nginx-http-auth to OBIE\n"
		refused    = "could not report 203.0.113.7 of jail sshd to OBIE (obiectl exit code 1): obiectl: 203.0.113.7 is not a public address\n"
	)
	for _, tt := range []struct {
		name, journal string
		status        Status
		text          string // of the summary or a detail
		next          []string
	}{
		{"only successes", sshdWorks + nginxWorks, OK, "the last report reached the node: reported 85.10.0.9", nil},
		{"failure, then success", sshdFails + sshdWorks, OK, "the last report reached the node: reported 85.10.0.8", nil},
		{"success, then failure", sshdWorks + sshdFails, Problem, "the last report failed: could not report 85.10.0.7", []string{"fail2ban-reports-do-not-arrive"}},
		{"failure, then a refusal", sshdFails + refused, OK, "which refused it as intended: could not report 203.0.113.7", nil},
		{"refusal, then a failure", refused + sshdFails, Problem, "the last report failed: could not report 85.10.0.7", []string{"load the installed one with sudo fail2ban-client reload"}},
		{"success of another jail", sshdFails + nginxWorks, Problem, "the last report failed: could not report 85.10.0.7", []string{"fail2ban-reports-do-not-arrive"}},
		{"two jails fail", sshdWorks + sshdFails + nginxFails, Problem, "the last report failed: could not report 85.10.0.9", []string{"fail2ban-reports-do-not-arrive"}},
		{"the answer names another jail", sshdWorks + "could not report 85.10.0.7 of jail sshd to OBIE (obiectl exit code 1): the peer of jail x is gone\n", Problem, "the last report failed: could not report 85.10.0.7", []string{"fail2ban-reports-do-not-arrive"}},
		{"failed withdrawal", sshdWorks + "could not revoke the OBIE verdict on 85.10.0.7 of jail sshd (obiectl exit code 1): x\n", Problem, "the last withdrawal of a report failed: could not revoke", []string{"fail2ban-reports-do-not-arrive"}},
		// The action revokes the verdict then, so nothing is missing.
		{"unreadable ban database", sshdWorks + "could not read whether Fail2Ban keeps the ban on 85.10.0.7 of jail sshd from its database x\n", OK, "the last report reached the node: reported 85.10.0.8", nil},
		{"a jail without the action", "could not report 85.10.0.7 of jail recidive to OBIE (obiectl exit code 1): x\n", OK, "no report has failed", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHost(t, "")
			h.installFail2Ban(t, true)
			h.commands["fail2ban-client"] = func([]string) ([]byte, error) { return []byte(fail2banDump), nil }
			h.commands["journalctl"] = func([]string) ([]byte, error) { return []byte(tt.journal), nil }
			h.node.status, h.node.statusErr, h.node.indicators = readyStatus("1.2.3", "observe"), nil, 1
			c := h.run(t, "fail2ban")
			assertCheck(t, c, tt.status, "", tt.next...)
			if all := strings.Join(append(c.Details, c.Summary), "\n"); !strings.Contains(all, tt.text) {
				t.Errorf("check = %+v, want %q", c, tt.text)
			}
		})
	}
}

// TestCheckFail2BanRunningJails checks that a jail whose configuration
// has OBIE's action, while the running Fail2Ban does not use it yet, is
// named with the fix: Fail2Ban adds an action to a running jail only on a
// restart, not on a reload.
func TestCheckFail2BanRunningJails(t *testing.T) {
	h := newTestHost(t, "")
	h.installFail2Ban(t, true)
	running := map[string]string{
		"sshd":            "The jail sshd has the following actions:\nnftables\n",
		"nginx-http-auth": "The jail nginx-http-auth has the following actions:\nnftables, obie\n",
	}
	h.commands["journalctl"] = func([]string) ([]byte, error) { return nil, nil }
	stopped := ""
	h.commands["fail2ban-client"] = func(a []string) ([]byte, error) {
		if len(a) == 3 && a[0] == "get" && a[2] == "actions" {
			if a[1] == stopped {
				return nil, errors.New("exit status 255: Sorry but the jail '" + stopped + "' does not exist")
			}
			return []byte(running[a[1]]), nil
		}
		return []byte(fail2banDump), nil
	}
	// The node runs and holds a verdict of its own, from nginx-http-auth.
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	h.node.indicators = 1
	assertCheck(t, h.run(t, "fail2ban"), Warning,
		"Fail2Ban's configuration gives sshd OBIE's action, but the running jail does not use it yet, so its bans are not reported",
		"restart Fail2Ban (a reload is not enough): sudo systemctl restart fail2ban")

	running["sshd"] = "The jail sshd has the following actions:\nnftables, obie\n"
	assertCheck(t, h.run(t, "fail2ban"), OK, "jails that report every ban to the node: sshd, nginx-http-auth")

	// An enabled jail that the running Fail2Ban does not have detects nothing.
	stopped = "sshd"
	assertCheck(t, h.run(t, "fail2ban"), Problem, "Fail2Ban runs without the jail sshd, although its configuration enables it", "sudo systemctl restart fail2ban")
	stopped = ""

	// A Fail2Ban that answers in another form leaves the configuration to
	// speak.
	delete(running, "sshd")
	assertCheck(t, h.run(t, "fail2ban"), OK, "jails that report every ban to the node: sshd, nginx-http-auth")
}
func TestCheckFirewall(t *testing.T) {
	h := newTestHost(t, "")
	assertCheck(t, h.run(t, "firewall"), OK, "not needed yet: in observe mode the node blocks nothing")

	h.writeConfigWith(t, "  mode: enforce\n", "enforce:\n  backend: dryrun\n")
	assertCheck(t, h.run(t, "firewall"), Warning, "enforce mode with the dryrun backend blocks nothing", "set enforce.backend: nftables")

	h.writeConfigWith(t, "  mode: enforce\n", "enforce:\n  backend: nftables\n")
	assertCheck(t, h.run(t, "firewall"), OK, "nftables is available")
	// Refused to root: the capability is missing, as in a container.
	h.nftErr = fmt.Errorf("%w: operation not permitted", nft.ErrPermission)
	assertCheck(t, h.run(t, "firewall"), Problem, "nftables cannot be used", "CAP_NET_ADMIN")
	h.env.Euid = func() int { return 1000 }
	assertCheck(t, h.run(t, "firewall"), Warning, "cannot check nftables as user alice", "sudo obied self-check")
	h.nftErr = errors.New("protocol not supported")
	assertCheck(t, h.run(t, "firewall"), Problem, "nftables cannot be used: protocol not supported", "modprobe nf_tables")

	// A running node reports its backend itself.
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "enforce"), nil
	h.node.status.Subsystems["enforce"] = admin.SubsystemStatus{Ready: true, Detail: "3 entries applied"}
	assertCheck(t, h.run(t, "firewall"), OK, "the nftables backend blocks through the table inet obie; 3 entries applied")
	h.node.status.Subsystems["enforce"] = admin.SubsystemStatus{Ready: true, Detail: "enforcing via dryrun"}
	assertCheck(t, h.run(t, "firewall"), Warning, "still enforces with the dryrun backend", "sudo systemctl restart obied")
	h.node.status.Subsystems["enforce"] = admin.SubsystemStatus{Error: nft.ErrPermission.Error()}
	assertCheck(t, h.run(t, "firewall"), Problem, "the nftables backend cannot block: nftables access denied", "grants CAP_NET_ADMIN")
	h.node.status.Subsystems["enforce"] = admin.SubsystemStatus{Error: "table inet obie is missing"}
	assertCheck(t, h.run(t, "firewall"), Problem, "cannot block: table inet obie is missing", h.obiectl()+" status")

	h.node.status = readyStatus("1.2.3", "observe")
	h.nftErr = nft.ErrPermission
	assertCheck(t, h.run(t, "firewall"), Warning, "the configuration sets enforce mode, but the node runs in observe mode",
		"sudo systemctl reload obied", "sudo obied self-check")
}

// TestCheckSessionMissing: without an SSH session the check asks for the
// addresses the server is managed from.
func TestCheckSessionMissing(t *testing.T) {
	const declared = "the allow-list or an override names the addresses you manage this server from"
	h := newTestHost(t, "")
	assertCheck(t, h.run(t, "session"), Warning, "no SSH session found, and no address you manage this server from is declared",
		"to allowlist.cidrs in "+h.config)
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	h.node.overrides = []admin.OverrideResponse{{Action: admin.ActionForceBlock}}
	assertCheck(t, h.run(t, "session"), Warning, "no address you manage this server from is declared", "to allowlist.cidrs in "+h.config)
	h.node.overrides = append(h.node.overrides, admin.OverrideResponse{Action: admin.ActionForceAllow})
	assertCheck(t, h.run(t, "session"), OK, declared)
	h.node.statusErr = admin.ErrDaemonNotRunning
	h.writeConfigWith(t, "", "allowlist:\n  cidrs: [85.10.0.0/24]\n")
	assertCheck(t, h.run(t, "session"), OK, declared)
}

// TestCheckBlockingSwitch: a stop and a trial are reported with the next
// step instead of a mode that differs from the configuration.
func TestCheckBlockingSwitch(t *testing.T) {
	h := newTestHost(t, "")
	h.writeConfigWith(t, "  mode: enforce\n", "enforce:\n  backend: nftables\n")
	until := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	status := readyStatus("1.2.3", "observe")
	status.Blocking = &blocking.Status{State: blocking.StateStopped, ConfiguredMode: "enforce",
		Stop: &blocking.Stop{Actor: blocking.Actor{Note: "ticket 4711"}}}
	h.node.status, h.node.statusErr = status, nil
	c := h.run(t, "firewall")
	assertCheck(t, c, Warning, "blocking is stopped until it is released: the node blocks nothing, whatever node.mode says (note: ticket 4711)",
		h.obiectl()+" release-blocking")
	if strings.Contains(strings.Join(c.Details, "\n"), "but the node") {
		t.Errorf("details = %q", c.Details)
	}
	status.Blocking.Stop.Until = &until
	assertCheck(t, h.run(t, "firewall"), Warning, "blocking is stopped until 2026-12-24T12:00:00Z", h.obiectl()+" release-blocking")

	h.writeConfigWith(t, "", "enforce:\n  backend: nftables\n")
	status.Mode = "enforce"
	status.Subsystems["enforce"] = admin.SubsystemStatus{Ready: true, Detail: "enforcing via nftables: 3 entries"}
	status.Blocking = &blocking.Status{State: blocking.StateTrial, ConfiguredMode: "observe", Trial: &blocking.Trial{Until: until}}
	assertCheck(t, h.run(t, "firewall"), Warning, "blocking is on trial until 2026-12-24T12:00:00Z", h.obiectl()+" confirm-blocking")
	h.forwarding, h.ports = true, []published.Port{{Protocol: "tcp", Port: "80"}}
	if c := h.run(t, "firewall"); len(c.NextSteps) != 2 {
		t.Errorf("next steps = %q, want the trial and the published ports", c.NextSteps)
	}
}

// TestCheckPublishedPorts: a node that blocks while containers publish
// ports says whether blocked addresses still reach those.
func TestCheckPublishedPorts(t *testing.T) {
	const off, on = "enforce:\n  backend: nftables\n", "enforce:\n  backend: nftables\n  nftables:\n    forward: true\n"
	web := []published.Port{{Protocol: "tcp", Port: "80"}, {Protocol: "tcp", Port: "443"}}
	running := readyStatus("1.2.3", "enforce")
	running.Subsystems["enforce"] = admin.SubsystemStatus{Ready: true, Detail: "enforcing via nftables: 3 entries"}
	tests := []struct {
		name, mode, enforce string
		host                func(*testHost)
		status              Status
		summary, detail     string
		next                []string
	}{
		{"setting off", "enforce", off, nil, Warning, "ports published by containers are not protected: blocked addresses still reach 80/tcp, 443/tcp", "",
			[]string{"set enforce.nftables.forward: true in "}},
		{"setting off, node running", "enforce", off, func(h *testHost) { h.node.status, h.node.statusErr = running, nil }, Warning,
			"ports published by containers are not protected", "", []string{"enforce.nftables.forward: true"}},
		{"setting on", "enforce", on, nil, OK, "nftables is available", "protected too: 80/tcp, 443/tcp", nil},
		{"setting on, not restarted", "enforce", on, func(h *testHost) { h.node.status, h.node.statusErr = running, nil }, Warning,
			"not protected yet: blocked addresses still reach 80/tcp, 443/tcp", "", []string{"restart the node"}},
		{"setting on, running", "enforce", on, func(h *testHost) { h.node.status, h.node.statusErr, h.forwards = running, nil, true }, OK,
			"the nftables backend blocks", "protected too: 80/tcp, 443/tcp", nil},
		{"nothing published", "enforce", off, func(h *testHost) { h.ports = nil }, OK, "nftables is available", "", nil},
		{"nothing forwarded", "enforce", off, func(h *testHost) { h.forwarding = false }, OK, "nftables is available", "", nil},
		{"observe mode", "observe", off, nil, OK, "not needed yet", "", nil},
		{"rules unreadable", "enforce", off, func(h *testHost) { h.portsErr = errors.New("iptables-save: exit status 1") }, Warning,
			"cannot tell whether containers publish ports on this server: iptables-save", "", []string{"enforce.nftables.forward: true"}},
		{"not root", "enforce", off, func(h *testHost) {
			h.portsErr = os.ErrPermission
			h.env.Euid = func() int { return 1000 }
		}, Warning, "cannot check as user alice whether ports published by containers are protected", "", []string{"sudo obied self-check"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHost(t, "")
			h.writeConfigWith(t, "  mode: "+tt.mode+"\n", tt.enforce)
			h.forwarding, h.ports = true, web
			if tt.host != nil {
				tt.host(h)
			}
			c := h.run(t, "firewall")
			assertCheck(t, c, tt.status, tt.summary, tt.next...)
			if !strings.Contains(strings.Join(c.Details, "\n"), tt.detail) {
				t.Errorf("details = %q, want %q", c.Details, tt.detail)
			}
			if tt.detail == "" && tt.status == OK && len(c.Details) > 0 {
				t.Errorf("details = %q, want none", c.Details)
			}
		})
	}
}

// TestChecksWhenTheNodeRefusesTheUser checks that the checks which ask the
// node say that this user may not ask it, rather than that it does not run.
func TestChecksWhenTheNodeRefusesTheUser(t *testing.T) {
	h := newTestHost(t, federatedConfig)
	h.env.Euid = func() int { return 1000 }
	h.node.statusErr = fmt.Errorf("%w on admin socket %s: run as root", os.ErrPermission, h.socket)
	h.dialer.up["198.51.100.20:4001"] = true
	h.dialer.up["obie.partner.example:4001"] = true
	c := h.run(t, "peers")
	assertCheck(t, c, Warning, "cannot ask the node which peers are connected as user alice", "sudo obied self-check")
	if len(c.Details) != 3 || c.Details[0] != "every peer in mesh.bootstrap answers (2 configured)" {
		t.Errorf("details = %q", c.Details)
	}

	h.writeConfig(t, "trust:\n  publishers:\n    - {peer_id: "+friendID+", name: friend, weight: 1}\n")
	c = h.run(t, "peers")
	assertCheck(t, c, Warning, "cannot ask the node which peers are connected", "sudo obied self-check")
	if len(c.Details) != 1 || c.Details[0] != "1 peer trusted, none in mesh.bootstrap: they connect to this node" {
		t.Errorf("details = %q", c.Details)
	}

	h.installFail2Ban(t, true)
	h.commands["fail2ban-client"] = func([]string) ([]byte, error) { return []byte(fail2banDump), nil }
	c = h.run(t, "fail2ban")
	assertCheck(t, c, Warning, "cannot ask the node whether bans reach it as user alice", "sudo obied self-check")
	if strings.Contains(strings.Join(append(c.Details, c.NextSteps...), "\n"), "start the node") {
		t.Errorf("the check asks to start a node that may run: %+v", c)
	}

	h.session = netip.MustParseAddr("85.10.0.7")
	assertCheck(t, h.run(t, "session"), Warning, "which OBIE does not protect", h.obiectl()+" allow 85.10.0.7", "sudo obied self-check")
	if c := h.run(t, "session"); len(c.Details) != 1 || c.Details[0] != "cannot ask the node about overrides of 85.10.0.7 as user alice" {
		t.Errorf("details = %q", c.Details)
	}
}

func TestCheckSession(t *testing.T) {
	h := newTestHost(t, "")
	h.session = netip.MustParseAddr("10.1.2.3")
	assertCheck(t, h.run(t, "session"), OK, "your SSH session comes from 10.1.2.3, which is protected (allow-listed: built-in range 10.0.0.0/8")

	h.session = netip.MustParseAddr("85.10.0.7")
	report := Run(context.Background(), h.env)
	c := report.Checks[len(report.Checks)-1]
	assertCheck(t, c, Warning, "your SSH session comes from 85.10.0.7, which OBIE does not protect: a block would lock you out once the node enforces",
		"add 85.10.0.7/32 to allowlist.cidrs in "+h.config)
	var text bytes.Buffer
	if err := WriteText(&text, report); err != nil {
		t.Fatal(err)
	}
	// The banner's command reaches the node's socket, as the finding's does.
	if !strings.Contains(text.String(), "!! LOCKOUT RISK: your SSH session comes from 85.10.0.7") || !strings.Contains(text.String(), "observe mode") ||
		!strings.Contains(text.String(), "or on a running node: "+h.obiectl()+" allow 85.10.0.7 --note") {
		t.Errorf("text report has no lockout banner:\n%s", text.String())
	}

	h.writeConfigWith(t, "  mode: enforce\n", "")
	assertCheck(t, h.run(t, "session"), Problem, "which OBIE does not protect: a block would lock you out", h.obiectl()+" allow 85.10.0.7")

	h.writeConfigWith(t, "  mode: enforce\n", "allowlist:\n  cidrs: [85.10.0.0/24]\n")
	assertCheck(t, h.run(t, "session"), OK, "which is protected (allow-listed: allowlist.cidrs entry 85.10.0.0/24)")

	// A running node's explanation counts, overrides included.
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "enforce"), nil
	h.node.allowed = map[string]string{}
	assertCheck(t, h.run(t, "session"), Problem, "which OBIE does not protect", h.obiectl()+" allow 85.10.0.7")
	h.node.allowed["85.10.0.7"] = "operator force-allow override on ipv4:85.10.0.7"
	assertCheck(t, h.run(t, "session"), OK, "which is protected (operator force-allow override on ipv4:85.10.0.7)")
	h.node.explainErr = errors.New("503 Service Unavailable")
	assertCheck(t, h.run(t, "session"), OK, "which is protected (allow-listed: allowlist.cidrs entry 85.10.0.0/24)")

	h.writeConfigWith(t, "", "allowlist:\n  files: ["+filepath.Join(h.dir, "missing.txt")+"]\n")
	h.node.statusErr = admin.ErrDaemonNotRunning
	assertCheck(t, h.run(t, "session"), Warning, "cannot tell whether 85.10.0.7, your SSH session's address, is protected", h.obiectl()+" explain 85.10.0.7")
}
