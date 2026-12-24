package selfcheck

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// webDump is what fail2ban-client -d prints for the jail obie-caddy-login
// with proxy=mode on log, shortened; the dump is of Fail2Ban 0.11 and 1.1.
func webDump(mode, log string) string {
	ignored := []string{`'^\\s*"logger":"http\\.log\\.access(?:0|10|127)'`}
	if mode != "none" {
		ignored = append(ignored, `'^\\s*"logger":"http\\.log\\.access(?P<peer>[^"]*)(?P=peer)'`)
	}
	if mode == "undeclared" {
		ignored = append(ignored, `'^\\s*"logger":"http\\.log\\.access(?P<peer>[^"]*)(?!(?P=peer)")(?P<client>[^"]*)'`)
	}
	return `['set', 'obie-caddy-login', 'addfailregex', '^\\s*"logger":"http\\.log\\.access(?:\\.[^"\\\\]*)?","msg":"handled request"']
['multi-set', 'obie-caddy-login', 'addignoreregex', [` + strings.Join(ignored, ", ") + `]]
['set', 'obie-caddy-login', 'addlogpath', '` + log + `', 'head']
['set', 'obie-caddy-login', 'addaction', 'obie']
['set', 'sshd', 'addaction', 'obie']
['set', 'sshd', 'addfailregex', '^Failed']
['set', 'sshd', 'addlogpath', '/nonexistent/auth.log', 'head']
`
}

// accessLog returns a line of Caddy's access log, minutes before the test
// host's time. client is empty for Caddy before 2.7.
func accessLog(minutes int, peer, client string, headers map[string][]string) string {
	request := map[string]any{"remote_ip": peer, "remote_port": "1", "headers": headers}
	if client != "" {
		request["client_ip"] = client
	}
	at := time.Date(2026, time.September, 29, 12, -minutes, 0, 0, time.UTC)
	line, _ := json.Marshal(map[string]any{"level": "info", "ts": float64(at.Unix()) + 0.25, "logger": "http.log.access.log0",
		"msg": "handled request", "request": request, "status": 200})
	return string(line) + "\n"
}

func TestCheckFail2BanWebLog(t *testing.T) {
	const reported = "reported 85.10.0.7 of jail obie-caddy-login to OBIE\n"
	plain := map[string][]string{"User-Agent": {"x"}}
	xff := func(values ...string) map[string][]string { return map[string][]string{"X-Forwarded-For": values} }
	visitors := strings.Repeat(accessLog(1, "85.10.0.7", "85.10.0.7", plain), 30)
	for _, tt := range []struct {
		name, mode, log string
		journal         string
		status          Status
		text            string
		next            []string
	}{
		{name: "visitors", log: visitors, status: OK, text: "(30 requests in the past hour)"},
		{name: "visitors behind a trusted proxy", log: accessLog(1, "198.18.0.1", "85.10.0.7", xff("85.10.0.7")), status: OK, text: "(1 requests in the past hour)"},
		{name: "empty", log: "", status: Warning, text: "is empty", next: []string{"open the website"}},
		{name: "another format", log: "85.10.0.7 - - [29/Sep/2026:12:00:00 +0000] \"GET / HTTP/1.1\" 200 1\n", status: Problem,
			text: "the web jails detect nothing", next: []string{"fail2ban-regex"}},
		{name: "time as text", log: strings.ReplaceAll(visitors, `"ts":`, `"ts":"2026-09-29","x":`), status: Problem,
			text: "the web jails detect nothing", next: []string{"JSON with the time as a number"}},
		{name: "no headers", log: accessLog(1, "85.10.0.7", "85.10.0.7", nil), status: Problem, text: "the web jails detect nothing", next: []string{"request headers"}},
		{name: "untrusted proxy", log: visitors + strings.Repeat(accessLog(1, "198.18.0.1", "198.18.0.1", xff("85.10.0.7")), 3), status: Warning,
			text: "3 of 33 requests in the past hour", next: []string{"if 198.18.0.1 is a proxy"}},
		{name: "untrusted proxy, old Caddy", log: accessLog(1, "198.18.0.1", "", map[string][]string{"Via": {"1.1 x"}}), status: Warning,
			text: "mostly from 198.18.0.1; the web jails do not count them", next: []string{"trusted_proxies"}},
		{name: "corrected proxy", log: accessLog(90, "198.18.0.1", "198.18.0.1", xff("85.10.0.7")) + accessLog(1, "198.18.0.1", "85.10.0.7", xff("85.10.0.7")),
			status: OK, text: "(1 requests in the past hour)"},
		{name: "forged header without a proxy", mode: "none", log: visitors + accessLog(1, "198.18.0.1", "198.18.0.1", xff("85.10.0.7")), status: OK,
			text: "(31 requests in the past hour)"},
		{name: "wrong claim that there is no proxy", mode: "none", log: strings.Repeat(accessLog(1, "198.18.0.1", "198.18.0.1", xff("85.10.0.7")), 30), status: Warning,
			text: "they may report a proxy", next: []string{"if 198.18.0.1 is a proxy"}},
		{name: "untrusted proxy in a chain", mode: "chain", log: accessLog(1, "198.18.0.1", "198.18.0.1", xff("85.10.0.7")), status: Warning,
			text: "do not count them", next: []string{"trusted_proxies"}},
		{name: "client the visitor can choose", log: accessLog(1, "198.18.0.1", "85.10.0.66", xff("85.10.0.66, 85.10.0.7")), status: Warning,
			text: "for 1 of 1 requests", next: []string{"trusted_proxies_strict"}},
		{name: "chain", mode: "chain", log: accessLog(1, "198.18.0.1", "85.10.0.7", xff("85.10.0.7, 198.18.0.2")), status: OK, text: "(1 requests"},
		{name: "proxy on this server", log: accessLog(1, "127.0.0.1", "127.0.0.1", xff("85.10.0.7")), status: Warning,
			text: "Caddy does not trust the proxy 127.0.0.1", next: []string{"trusted_proxies"}},
		{name: "health checks", log: strings.Repeat(accessLog(1, "127.0.0.1", "127.0.0.1", plain), 100), status: OK, text: "(100 requests"},
		{name: "container gateway", log: strings.Repeat(accessLog(1, "172.18.0.1", "172.18.0.1", plain), 30), status: Warning,
			text: "mostly 172.18.0.1", next: []string{"trusted_proxies"}},
		{name: "banned proxy", log: visitors, status: Warning, text: "the jail obie-caddy-login banned 198.18.0.1, which this node protects",
			journal: "could not report 198.18.0.1 of jail obie-caddy-login to OBIE (obiectl exit code 1): obiectl report: nothing was reported: " +
				"ipv4:198.18.0.1 overlaps the allow-listed network 198.18.0.0/24\n",
			next: []string{"sudo fail2ban-client set obie-caddy-login unbanip 198.18.0.1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHost(t, "")
			h.installFail2Ban(t, true)
			path := filepath.Join(h.dir, "access.log")
			if err := os.WriteFile(path, []byte(tt.log), 0o600); err != nil {
				t.Fatal(err)
			}
			mode := tt.mode
			if mode == "" {
				mode = "undeclared"
			}
			h.commands["fail2ban-client"] = func([]string) ([]byte, error) { return []byte(webDump(mode, path)), nil }
			h.commands["journalctl"] = func([]string) ([]byte, error) { return []byte(reported + tt.journal), nil }
			h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
			c := h.run(t, "fail2ban")
			assertCheck(t, c, tt.status, "", tt.next...)
			if all := strings.Join(append(c.Details, c.Summary), "\n"); !strings.Contains(all, tt.text) {
				t.Errorf("check = %+v, want %q", c, tt.text)
			}
		})
	}
}

// TestCheckFail2BanUnknownFilterValue: with a value the filter does not know,
// Fail2Ban starts, and the jail matches nothing.
func TestCheckFail2BanUnknownFilterValue(t *testing.T) {
	for tag, text := range map[string]string{"<_known_direct>": "proxy=direct", "<_page_login>": "page=login"} {
		h := newTestHost(t, "")
		h.installFail2Ban(t, true)
		dump := strings.Replace(webDump("none", h.dir), `'^\\s*"logger"`, `'`+tag+`^\\s*"logger"`, 1)
		h.commands["fail2ban-client"] = func([]string) ([]byte, error) { return []byte(dump), nil }
		h.commands["journalctl"] = func([]string) ([]byte, error) {
			return []byte("reported 85.10.0.7 of jail obie-caddy-login to OBIE\n"), nil
		}
		h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
		assertCheck(t, h.run(t, "fail2ban"), Problem, "the jail obie-caddy-login detects nothing: its filter does not know "+text, "correct the jail's filter")
	}
}

func TestCheckFail2BanUnreadableWebLog(t *testing.T) {
	h := newTestHost(t, "")
	h.installFail2Ban(t, true)
	h.commands["fail2ban-client"] = func([]string) ([]byte, error) { return []byte(webDump("none", h.dir)), nil }
	h.commands["journalctl"] = func([]string) ([]byte, error) {
		return []byte("reported 85.10.0.7 of jail obie-caddy-login to OBIE\n"), nil
	}
	h.node.status, h.node.statusErr = readyStatus("1.2.3", "observe"), nil
	assertCheck(t, h.run(t, "fail2ban"), Warning, "cannot read the access log "+h.dir+": not a regular file", "logpath")
}

// TestWebLogAgreesWithFilters: on lines that Caddy really logged, the
// self-check warns about just those that the filters leave out (what they
// leave out is in the comments that contrib/fail2ban/web_test.go checks).
func TestWebLogAgreesWithFilters(t *testing.T) {
	data, err := os.ReadFile("../../contrib/fail2ban/testdata/caddy.log")
	if err != nil {
		t.Fatal(err)
	}
	attack := regexp.MustCompile(`^# (.*) \| (.*)\n(.*)\n$`)
	lines := slices.Collect(strings.Lines(string(data)))[1:]
	seen := map[string]int{}
	for i := 0; i+1 < len(lines); i += 2 {
		m := attack.FindStringSubmatch(lines[i] + lines[i+1])
		if m == nil {
			t.Fatalf("unexpected lines %q", lines[i:i+2])
		}
		s := readWebLog([]byte(m[3]), time.Unix(0, 0))
		if s.requests != 1 {
			t.Errorf("%s: %d requests, want 1", m[1], s.requests)
		}
		wants := map[string]bool{}
		for _, want := range strings.Fields(m[2]) {
			filter, _, _ := strings.Cut(want, "=")
			wants[filter] = true
		}
		// An attack that counts with proxy=none only came from an untrusted
		// proxy; with proxy=chain as well, its client may be invented.
		none, chain, plain := wants["login-none"] || wants["scan-none"], wants["login-chain"], wants["login"] || wants["scan"]
		if !none {
			continue
		}
		got := fmt.Sprint(s.untrusted.total() > 0, s.invented > 0)
		want := fmt.Sprint(!plain && !chain, !plain && chain)
		if got != want {
			t.Errorf("%s: untrusted, invented = %s, want %s", m[1], got, want)
		}
		seen[got]++
	}
	if len(seen) != 3 {
		t.Errorf("samples of %v, want of all three kinds", seen)
	}
}
