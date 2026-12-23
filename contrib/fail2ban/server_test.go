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

// serverJails are the jails of the real Fail2Ban below. OBIECTL and LOGDIR
// are replaced; every jail bans after the failures of one attack.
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

[obie-expire]
enabled  = true
logpath  = LOGDIR/obie-expire.log
bantime  = 5
action   = obie[obiectl=OBIECTL, revoke_on_unban=true]
`

// TestActionWithRealFail2Ban lets a real fail2ban-server, without root and
// with a fake obiectl, ban and unban addresses through the action. It is
// skipped unless Fail2Ban is installed; OBIE_REQUIRE_FAIL2BAN=1 makes that
// a failure (make fail2ban-versions).
func TestActionWithRealFail2Ban(t *testing.T) {
	s := startFail2Ban(t)

	t.Run("reports a ban", func(t *testing.T) {
		s.attack(t, "obie-evidence", "203.0.113.7", 2, "")
		s.wantCall(t, "report", "--ip", "203.0.113.7", "--protocol", "obie-evidence", "--reason", "bruteforce",
			"--events", "2", "--mitre", "T1110", "--ttl", "900s", "--evidence-from-stdin")
		if got := strings.Count(s.env.stdin(t), "failed login from 203.0.113.7"); got != 2 {
			t.Errorf("obiectl read %d matched lines, want 2:\n%s", got, s.env.stdin(t))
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

	if logged := s.env.logged(t); logged != "" {
		t.Errorf("the action logged failures: %s", logged)
	}
}

// f2bServer is a fail2ban-server with its configuration, socket, database
// and logs in a directory of its own.
type f2bServer struct {
	env                 *fakeEnv
	dir, conf, sock, db string
}

func startFail2Ban(t *testing.T) *f2bServer {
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
	action, err := os.ReadFile(actionFile)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"conf/action.d/obie.conf":       string(action),
		"conf/filter.d/obie-check.conf": "[Definition]\nfailregex = obie-check: failed login from <HOST>(?: .*)?$\n",
		"conf/fail2ban.local": fmt.Sprintf("[Definition]\nlogtarget = %s\nsocket = %s\npidfile = %s\ndbfile = %s\n",
			filepath.Join(dir, "fail2ban.log"), s.sock, filepath.Join(dir, "f2b.pid"), s.db),
		"conf/jail.local": strings.NewReplacer("OBIECTL", filepath.Join(s.env.bin, "obiectl"), "LOGDIR", dir).
			Replace(serverJails),
		"obie-default.log": "", "obie-evidence.log": "", "obie-expire.log": "",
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

// attack logs n failed logins from ip, each line ending with tail, in the
// log of jail.
func (s *f2bServer) attack(t *testing.T, jail, ip string, n int, tail string) {
	t.Helper()
	line := fmt.Sprintf("%s obie-check: failed login from %s %s\n", time.Now().Format("2006-01-02 15:04:05"), ip, tail)
	f, err := os.OpenFile(filepath.Join(s.dir, jail+".log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(strings.Repeat(line, n))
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
