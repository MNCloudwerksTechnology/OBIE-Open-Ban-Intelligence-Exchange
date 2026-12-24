package fail2ban_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// serverJails are the jails of the real Fail2Ban below. OBIECTL, DBFILE and
// LOGDIR are replaced; every jail bans after the failures of one attack.
const serverJails = `[DEFAULT]
backend  = polling
filter   = obie-check
findtime = 600
bantime  = 900
maxretry = 2

[obie-default]
enabled  = true
logpath  = LOGDIR/obie-default.log
maxretry = 10
action   = obie[obiectl=OBIECTL]

[obie-evidence]
enabled  = true
logpath  = LOGDIR/obie-evidence.log
action   = obie[obiectl=OBIECTL, evidence=true]

[obie-revoke]
enabled  = true
logpath  = LOGDIR/obie-revoke.log
action   = obie[obiectl=OBIECTL, revoke_on_unban=true, dbfile=DBFILE]

[obie-expire]
enabled  = true
logpath  = LOGDIR/obie-expire.log
bantime  = 5
action   = obie[obiectl=OBIECTL, revoke_on_unban=true, dbfile=DBFILE]
`

// TestActionWithRealFail2Ban lets a real fail2ban-server, without root and
// with a fake obiectl, ban and unban addresses through the action. It is
// skipped unless Fail2Ban is installed; OBIE_REQUIRE_FAIL2BAN=1 makes that
// a failure (make fail2ban-versions).
func TestActionWithRealFail2Ban(t *testing.T) {
	s := startFail2Ban(t, serverJails, "obie-default.log", "obie-evidence.log", "obie-revoke.log", "obie-expire.log")
	pwned := filepath.Join(s.dir, "pwned")
	hostile := `"; touch ` + pwned + `; $(touch ` + pwned + ") `touch " + pwned + "` ' <ip> <name> %s \\"

	t.Run("reports a ban", func(t *testing.T) {
		// The attacker chooses parts of the line; the shell must not run them.
		s.attack(t, "obie-evidence", "203.0.113.7", 2, hostile)
		s.wantCall(t, "report", "--ip", "203.0.113.7", "--protocol", "obie-evidence", "--reason", "bruteforce",
			"--events", "2", "--mitre", "T1110", "--ttl", "900s", "--evidence-from-stdin")
		within(t, "obiectl reads the 2 matched lines", func() bool {
			return strings.Count(s.env.stdin(t), "failed login from 203.0.113.7 "+hostile) == 2
		})
		if _, err := os.Stat(pwned); err == nil {
			t.Error("the shell ran a command of a log line")
		}
	})

	// 10 lines of 14 kB are more than the 128 KiB Linux allows a single
	// argument of a program.
	t.Run("reports a ban with very long matched lines", func(t *testing.T) {
		s.attack(t, "obie-default", "203.0.113.8", 10, strings.Repeat("A", 14_000))
		s.wantCall(t, "report", "--ip", "203.0.113.8", "--protocol", "obie-default", "--reason", "bruteforce",
			"--events", "10", "--mitre", "T1110", "--ttl", "900s")
	})

	t.Run("revokes when the ban ends", func(t *testing.T) {
		s.attack(t, "obie-expire", "203.0.113.9", 2, "")
		s.wantCall(t, "revoke", "--reason", "unbanned", "203.0.113.9")
	})

	t.Run("a restart keeps the verdicts of continuing bans", func(t *testing.T) {
		ips := []string{"203.0.113.10", "203.0.113.11", "203.0.113.12", "2001:db8::13"}
		for _, ip := range ips {
			s.attack(t, "obie-revoke", ip, 2, "")
			within(t, "a report on "+ip, func() bool { return s.count(t, "report", ip) == 1 })
		}
		s.stop(t)
		s.start(t)
		within(t, "Fail2Ban restores the bans", func() bool {
			status := s.client(t, "status", "obie-revoke")
			return !slices.ContainsFunc(ips, func(ip string) bool { return !strings.Contains(status, ip) })
		})
		for _, ip := range ips {
			if n := s.count(t, "revoke", ip); n != 0 {
				t.Errorf("the restart revoked the verdict on %s, which is still banned", ip)
			}
			if n := s.count(t, "report", ip); n != 1 {
				t.Errorf("%s was reported %d times, want once: a restored ban was reported before", ip, n)
			}
		}

		// Bans restored after the restart are revoked by a real unban.
		s.client(t, "set", "obie-revoke", "unbanip", ips[0])
		s.wantCall(t, "revoke", "--reason", "unbanned", ips[0])
		if n := s.count(t, "revoke", ips[1]); n != 0 {
			t.Errorf("unbanning %s revoked the verdict on %s", ips[0], ips[1])
		}
		s.client(t, "unban", "--all")
		for _, ip := range ips[1:] {
			s.wantCall(t, "revoke", "--reason", "unbanned", ip)
		}
	})

	for line := range strings.Lines(s.env.logged(t)) {
		if !strings.HasPrefix(line, "-t obie-fail2ban -p daemon.info -- reported ") {
			t.Errorf("the action logged a failure: %s", line)
		}
	}
}

// f2bServer is a fail2ban-server with its configuration, socket, database
// and logs in a directory of its own.
type f2bServer struct {
	env                 *fakeEnv
	dir, conf, sock, db string
}

// fail2banConfig returns the configuration directory of the installed
// Fail2Ban. Without Fail2Ban it skips the test, or fails it with
// OBIE_REQUIRE_FAIL2BAN=1.
func fail2banConfig(t *testing.T) string {
	t.Helper()
	src := os.Getenv("OBIE_FAIL2BAN_CONFDIR")
	if src == "" {
		src = "/etc/fail2ban"
	}
	_, err := exec.LookPath("fail2ban-client")
	if err == nil {
		_, err = os.Stat(filepath.Join(src, "jail.conf")) // #nosec G703 -- the tester chooses the configuration directory.
	}
	if err != nil {
		if os.Getenv("OBIE_REQUIRE_FAIL2BAN") != "" {
			t.Fatalf("Fail2Ban is not installed: %v", err)
		}
		t.Skipf("Fail2Ban is not installed: %v", err)
	}
	return src
}

// startFail2Ban starts Fail2Ban with these jails, OBIE's own and logs, which
// are empty files in the server's directory.
func startFail2Ban(t *testing.T, jails string, logs ...string) *f2bServer {
	t.Helper()
	src := fail2banConfig(t)
	dir, err := os.MkdirTemp("", "obie-f2b") // short path: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	s := &f2bServer{env: newFakeEnv(t, 0, ""), dir: dir, conf: filepath.Join(dir, "conf"),
		sock: filepath.Join(dir, "f2b.sock"), db: filepath.Join(dir, "f2b.sqlite3")}
	t.Setenv("PATH", s.env.path)

	if err := os.CopyFS(s.conf, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	// Only the jails above: drop the distribution's own and local files.
	if err := os.RemoveAll(filepath.Join(s.conf, "jail.d")); err != nil {
		t.Fatal(err)
	}
	locals, _ := filepath.Glob(filepath.Join(s.conf, "*.local"))
	for _, local := range locals {
		if err := os.Remove(local); err != nil {
			t.Fatal(err)
		}
	}
	copyOwnFiles(t, s.conf)
	files := map[string]string{
		"conf/action.d/obie-check-ban.conf": "[Definition]\nactionban = true\nactionunban = true\n",
		"conf/filter.d/obie-check.conf":     "[Definition]\nfailregex = obie-check: failed login from <HOST>(?: .*)?$\n",
		"conf/fail2ban.local": fmt.Sprintf("[Definition]\nlogtarget = %s\nsocket = %s\npidfile = %s\ndbfile = %s\n",
			filepath.Join(dir, "fail2ban.log"), s.sock, filepath.Join(dir, "f2b.pid"), s.db),
		"conf/jail.local": strings.NewReplacer("OBIECTL", filepath.Join(s.env.bin, "obiectl"), "DBFILE", s.db, "LOGDIR", dir).
			Replace(jails),
	}
	for _, name := range logs {
		files[name] = ""
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.start(t)
	t.Cleanup(func() {
		_ = s.command("stop").Run() // already stopped if a test failed in between
		if t.Failed() {
			log, _ := os.ReadFile(filepath.Join(dir, "fail2ban.log")) // #nosec G304 -- a file of the test's directory.
			if len(log) > 8000 {
				log = log[len(log)-8000:]
			}
			t.Logf("end of Fail2Ban's log:\n%s", log)
		}
	})
	return s
}

// copyOwnFiles adds the Fail2Ban files of this directory to the
// configuration in conf.
func copyOwnFiles(t *testing.T, conf string) {
	t.Helper()
	for _, dir := range []string{"action.d", "filter.d", "jail.d"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.conf"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files in %s: %v", dir, err)
		}
		if err := os.MkdirAll(filepath.Join(conf, dir), 0o750); err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			data, err := os.ReadFile(file) // #nosec G304 -- a file of this directory.
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(conf, file), data, 0o600); err != nil { // #nosec G703 -- the names of files of this directory.
				t.Fatal(err)
			}
		}
	}
}

func (s *f2bServer) command(args ...string) *exec.Cmd {
	args = append([]string{"-c", s.conf, "-s", s.sock, "-p", filepath.Join(s.dir, "f2b.pid")}, args...)
	return exec.Command("fail2ban-client", args...) // #nosec G204 -- runs fail2ban-client on the test's configuration.
}

func (s *f2bServer) client(t *testing.T, args ...string) string {
	t.Helper()
	out, err := s.command(args...).CombinedOutput()
	if err != nil {
		t.Fatalf("fail2ban-client %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (s *f2bServer) start(t *testing.T) {
	t.Helper()
	s.client(t, "-x", "start")
}

// stop stops the server and waits until it is gone.
func (s *f2bServer) stop(t *testing.T) {
	t.Helper()
	s.client(t, "stop")
	within(t, "Fail2Ban stops", func() bool {
		_, err := os.Stat(filepath.Join(s.dir, "f2b.pid"))
		return os.IsNotExist(err)
	})
}

// attack logs n failed logins from ip, each line ending with tail, in the
// log of jail.
func (s *f2bServer) attack(t *testing.T, jail, ip string, n int, tail string) {
	t.Helper()
	line := fmt.Sprintf("%s obie-check: failed login from %s %s\n", time.Now().Format("2006-01-02 15:04:05"), ip, tail)
	s.log(t, jail+".log", strings.Repeat(line, n))
}

// log appends lines to a log of the server's directory.
func (s *f2bServer) log(t *testing.T, name, lines string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_APPEND|os.O_WRONLY, 0) // #nosec G304 -- a log of the test's directory.
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(lines)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
}

// calls returns the calls of obiectl without the flags for the connection.
func (s *f2bServer) calls(t *testing.T) [][]string {
	t.Helper()
	calls := s.env.calls(t)
	for i, c := range calls {
		calls[i] = c[min(4, len(c)):]
	}
	return calls
}

// count counts the calls of command on ip.
func (s *f2bServer) count(t *testing.T, command, ip string) int {
	t.Helper()
	n := 0
	for _, c := range s.calls(t) {
		if len(c) > 0 && c[0] == command && slices.Contains(c, ip) {
			n++
		}
	}
	return n
}

// wantCall waits until obiectl was called with exactly these arguments.
func (s *f2bServer) wantCall(t *testing.T, want ...string) {
	t.Helper()
	within(t, "obiectl "+strings.Join(want, " "), func() bool {
		return slices.ContainsFunc(s.calls(t), func(c []string) bool { return slices.Equal(c, want) })
	})
}

// within waits up to 30 seconds until done.
func within(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not within 30s: %s", what)
		}
	}
}
