//go:build tutorial && linux

package tutorial

import (
	"regexp"
	"strings"
	"testing"
)

// noteCommand is a command of the block obied setup prints for other
// directories: indented by two blanks, unlike the numbered next steps.
var noteCommand = regexp.MustCompile(`(?m)^  ((?:sudo|printf) .*)$`)

// TestService installs the release on a systemd host in a container and
// checks what only systemd can show: that starting, restarting and
// reloading the service return with the real result (ADR 0043), and that the
// commands obied setup prints for other directories work as they are.
func TestService(t *testing.T) {
	if *cyclonedx == "" {
		t.Fatal("-tutorial.cyclonedx is not set; run the check with make tutorial-check")
	}
	const name = "obie-service-check"
	c := &check{t: t, root: absRoot(t), name: name, version: releaseOf(t, parsePage(readRepoFile(t, tutorialPath))), host: name}
	t.Cleanup(c.remove)
	c.removeContainers()
	c.release = t.TempDir()
	c.buildRelease(c.version)
	c.buildHostImage()
	c.startServer()
	c.asRoot(strings.ReplaceAll(`
tar -xzf /srv/release/VERSION/obie-VERSION-linux-amd64.tar.gz -C /srv
/srv/obie-VERSION-linux-amd64/install.sh`, "VERSION", c.version))

	// run runs a command as the administrator; what it prints must
	// contain want.
	run := func(cmd string, wantOK bool, want string) string {
		t.Helper()
		out, err := c.onServer(cmd)
		if (err == nil) != wantOK || !strings.Contains(out, want) {
			c.diagnose()
			t.Fatalf("%s: %v, want success %v and %q in:\n%s", cmd, err, wantOK, want, out)
		}
		return out
	}
	ok := func(cmd, want string) string { t.Helper(); return run(cmd, true, want) }
	fails := func(cmd, want string) string { t.Helper(); return run(cmd, false, want) }

	// The key belongs to obie, and root may read it nevertheless.
	ok("sudo obied setup --non-interactive --allow 192.0.2.0/24 --force", "Wrote /etc/obie/obie.yaml")
	ok("sudo systemctl start obied && sudo obiectl status", "Ready:    yes")
	ok("sudo obied identity", "12D3KooW")
	for range 3 {
		ok("sudo systemctl reset-failed obied; sudo systemctl restart obied && sudo obiectl status", "Ready:    yes")
	}

	// A reload returns when the new mode applies, in both directions.
	ok(`sudo obiectl block 85.10.0.7 --ttl 1h --note check`, "force_block")
	mode := func(mode, backend string) string {
		return "sudo sed -i -E 's/^  mode: .*/  mode: " + mode + "/; /^enforce:/,$d' /etc/obie/obie.yaml && " +
			"printf 'enforce:\\n  backend: " + backend + "\\n' | sudo tee -a /etc/obie/obie.yaml >/dev/null && "
	}
	ok(mode("observe", "nftables")+"sudo systemctl restart obied && sudo obiectl enforced", "observe mode")
	for range 3 {
		ok(mode("enforce", "nftables")+"sudo systemctl reload obied && sudo obiectl enforced", "85.10.0.7/32")
		ok("sudo nft list table inet obie", "85.10.0.7")
		ok(mode("observe", "nftables")+"sudo systemctl reload obied && sudo obiectl enforced", "No entries applied")
		if out := ok("sudo nft list tables", ""); strings.Contains(out, "inet obie") {
			t.Errorf("the table is still there after the reload:\n%s", out)
		}
	}

	// A rejected reload fails, and the node runs on.
	ok("sudo cp /etc/obie/obie.yaml /root/good.yaml", "")
	ok("sudo sed -i 's/^  mode: .*/  mode: enforced/' /etc/obie/obie.yaml", "")
	fails("sudo systemctl reload obied", "")
	fails("sudo obiectl reload", "node.mode")
	ok("sudo journalctl -u obied -n 30 --no-pager", "obiectl reload: the node rejected the configuration")
	ok("sudo obiectl status", "Mode:     OBSERVE")
	fails("sudo systemctl restart obied", "")
	ok("sudo cp /root/good.yaml /etc/obie/obie.yaml && sudo systemctl start obied && sudo systemctl reload obied", "")
	// SIGHUP reloads as before, for logrotate.
	ok("sudo systemctl kill --signal=HUP obied && sleep 1 && sudo obiectl status", "Ready:    yes")

	// A start that cannot succeed fails.
	ok("sudo systemctl stop obied", "")
	c.must(stepBound, "docker", "exec", "-d", c.host, "python3", "-m", "http.server", "9464", "--bind", "127.0.0.1")
	c.asRoot("for i in $(seq 50); do curl -fsS -o /dev/null http://127.0.0.1:9464/ && exit 0; sleep 0.2; done; exit 1")
	fails("sudo systemctl start obied", "")
	ok("sudo systemctl stop obied; sudo pkill -f 'http[.]server 9464' && sudo systemctl start obied && sudo obiectl status", "Ready:    yes")

	// A reload finds a node on another socket.
	ok("printf 'admin:\\n  socket: /run/obie/other.sock\\n' | sudo tee -a /etc/obie/obie.yaml >/dev/null && "+
		"sudo systemctl restart obied && sudo systemctl reload obied && sudo obiectl --socket /run/obie/other.sock status", "Ready:    yes")

	// The commands for other directories, run as they are printed.
	for _, dirs := range []struct{ name, args string }{
		{"state directory", "--state-dir /srv/obie/state"},
		{"audit log", "--audit-log /srv/obie-audit/audit.jsonl"},
		{"both, with a blank and a percent sign", "--state-dir '/srv/obie 2/state' --audit-log '/srv/obie 100%/audit.jsonl'"},
		{"below the service's own", "--state-dir /var/lib/obie/state --audit-log /var/log/obie/node/audit.jsonl"},
	} {
		t.Log(dirs.name)
		ok("sudo systemctl stop obied; sudo rm -rf /etc/systemd/system/obied{,-restore}.service.d && sudo systemctl daemon-reload", "")
		out := ok("sudo obied setup --non-interactive --force "+dirs.args, "Before you start the node")
		var commands []string
		for _, m := range noteCommand.FindAllStringSubmatch(out, -1) {
			commands = append(commands, m[1])
		}
		if len(commands) == 0 {
			t.Fatalf("no commands in:\n%s", out)
		}
		ok("set -e\n"+strings.Join(commands, "\n"), "")
		ok("sudo systemctl start obied && sudo obiectl status", "Ready:    yes")

		// The boot step may open the store there, too.
		ok(`sudo obiectl block 85.10.0.7 --ttl 1h --note check`, "force_block")
		ok(mode("enforce", "nftables")+"sudo systemctl stop obied && sudo systemctl restart obied-restore", "")
		ok("sudo journalctl -u obied-restore -n 20 --no-pager", "table inet obie holds 1 stored block")
	}
}
