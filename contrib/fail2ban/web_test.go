package fail2ban_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// webFilters are the filters with their parameters, by the names that
// testdata/caddy.log uses.
var webFilters = map[string]string{
	"login":       "obie-caddy-login",
	"login-none":  "obie-caddy-login[proxy=none]",
	"login-chain": "obie-caddy-login[proxy=chain]",
	"xmlrpc":      "obie-caddy-login[page=xmlrpc]",
	"scan":        "obie-caddy-scan",
	"scan-none":   "obie-caddy-scan[proxy=none]",
}

// webSample is a recorded line of Caddy's access log.
type webSample struct {
	name, line string
	wants      map[string]string // the address, by filter
}

// webSamples reads testdata/caddy.log, which testdata/record.sh writes.
func webSamples(t *testing.T) []webSample {
	t.Helper()
	data, err := os.ReadFile("testdata/caddy.log")
	if err != nil {
		t.Fatal(err)
	}
	var samples []webSample
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		if head, ok := strings.CutPrefix(line, "# "); ok {
			name, wants, ok := strings.Cut(head, " | ")
			if !ok {
				continue
			}
			s := webSample{name: name, wants: map[string]string{}}
			for _, want := range strings.Fields(wants) {
				filter, ip, ok := strings.Cut(want, "=")
				if webFilters[filter] == "" || !ok {
					t.Fatalf("%s: unknown want %q", name, want)
				}
				s.wants[filter] = ip
			}
			samples = append(samples, s)
			continue
		}
		last := &samples[len(samples)-1]
		if last.line != "" {
			t.Fatalf("%s: Caddy logged a second line %q", last.name, line)
		}
		last.line = line
	}
	return samples
}

// TestWebFilters runs Fail2Ban's own rule test, fail2ban-regex, on lines
// that real versions of Caddy logged: every filter must find exactly the
// attacker's address, whatever the client sends.
func TestWebFilters(t *testing.T) {
	conf := webConfig(t)
	samples := webSamples(t)
	var log strings.Builder
	for _, s := range samples {
		log.WriteString(s.line + "\n")
	}
	for name, filter := range webFilters {
		t.Run(name, func(t *testing.T) {
			found := 0
			got := matches(t, conf, filter, log.String())
			for _, s := range samples {
				if s.line == "" {
					t.Fatalf("%s: no line", s.name)
				}
				if s.wants[name] != "" {
					found++
				}
				if got[s.line] != s.wants[name] {
					t.Errorf("%s: found %q, want %q\n%s", s.name, got[s.line], s.wants[name], s.line)
				}
			}
			if found == 0 {
				t.Error("no sample for this filter")
			}
		})
	}
}

// TestWebFiltersUnknownValue: a typing error in proxy must not switch off
// the rules that keep a proxy from being reported.
func TestWebFiltersUnknownValue(t *testing.T) {
	conf := webConfig(t)
	var log strings.Builder
	for _, s := range webSamples(t) {
		log.WriteString(s.line + "\n")
	}
	for _, filter := range []string{"obie-caddy-login[proxy=direct]", "obie-caddy-scan[proxy=caddy]", "obie-caddy-login[page=login]"} {
		if got := matches(t, conf, filter, log.String()); len(got) != 0 {
			t.Errorf("%s: found %d lines, want none", filter, len(got))
		}
	}
}

// TestWebFiltersLongLine: a client can send almost 1 MB of headers, which
// must not occupy Fail2Ban for long.
func TestWebFiltersLongLine(t *testing.T) {
	conf := webConfig(t)
	samples := webSamples(t)
	i := slices.IndexFunc(samples, func(s webSample) bool { return strings.HasSuffix(s.name, ": front page") })
	last := samples[len(samples)-1].line // with X-Forwarded-For
	var log strings.Builder
	for _, unit := range []string{"a", "/", "../", "/.", `\"`, `\\`, ", ", "%2e", "/wp-content/plugins/"} {
		long := strings.Repeat(unit, 500_000/len(unit))
		log.WriteString(strings.Replace(samples[i].line, `"uri":"/"`, `"uri":"/`+long+`"`, 1) + "\n")
		log.WriteString(strings.Replace(last, `"X-Forwarded-For":["`, `"X-Forwarded-For":["`+long, 1) + "\n")
	}
	log.WriteString(strings.Replace(last, `"X-Forwarded-For":["`, `"X-Forwarded-For":["`+strings.Repeat(`x","`, 100_000), 1) + "\n")
	for name, filter := range webFilters {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			matches(t, conf, filter, log.String())
			if d := time.Since(start); d > 10*time.Second {
				t.Errorf("%d long lines took %v", strings.Count(log.String(), "\n"), d)
			}
		})
	}
}

// webConfig is Fail2Ban's configuration with OBIE's action and filters.
func webConfig(t *testing.T) string {
	t.Helper()
	conf := filepath.Join(t.TempDir(), "conf")
	if err := os.CopyFS(conf, os.DirFS(fail2banConfig(t))); err != nil {
		t.Fatal(err)
	}
	copyOwnFiles(t, conf)
	// Fail2Ban 1.1 would test the jail of the same name.
	if err := os.RemoveAll(filepath.Join(conf, "jail.d")); err != nil {
		t.Fatal(err)
	}
	return conf
}

// matches returns the address that the filter finds in each line of log.
func matches(t *testing.T, conf, filter, log string) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("fail2ban-regex", "-c", conf, "--usedns=no", "-o", "<ip> <matches>", path, filter).CombinedOutput() // #nosec G204 -- runs fail2ban-regex on the test's files.
	if err != nil && len(out) > 0 && !strings.Contains(string(out), "{") {
		t.Fatalf("fail2ban-regex %s: %v\n%s", filter, err, out)
	}
	found := map[string]string{}
	for line := range strings.Lines(string(out)) {
		ip, match, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok || !strings.HasPrefix(match, "{") {
			t.Fatalf("fail2ban-regex %s: %s", filter, line)
		}
		found[match] = ip
	}
	return found
}

// webJails switches OBIE's jails on, as the guide says. The ban itself needs
// root, so it is replaced.
const webJails = `[DEFAULT]
banaction = obie-check-ban
bantime   = 900

[obie-caddy-login]
enabled = true
logpath = LOGDIR/access.log

[obie-caddy-xmlrpc]
enabled = true
logpath = LOGDIR/access.log

[obie-caddy-scan]
enabled = true
logpath = LOGDIR/access.log
`

// timestamp is the time of a recorded line.
var timestamp = regexp.MustCompile(`"ts":[\d.]+`)

// TestWebJails lets a real fail2ban-server with OBIE's jails read what Caddy
// logs, and checks what it reports.
func TestWebJails(t *testing.T) {
	s := startFail2Ban(t, webJails, "access.log")
	samples := webSamples(t)
	// send logs the sample n times, now and from ip.
	send := func(n int, name, ip string) {
		t.Helper()
		i := slices.IndexFunc(samples, func(s webSample) bool { return s.name == "Caddy 2.11.9: "+name })
		if i < 0 {
			t.Fatalf("no sample %q", name)
		}
		line := strings.ReplaceAll(samples[i].line, "203.0.113.7", ip)
		line = timestamp.ReplaceAllString(line, fmt.Sprintf(`"ts":%.7f`, float64(time.Now().UnixMicro())/1e6))
		s.log(t, "access.log", strings.Repeat(line+"\n", n))
	}

	send(9, "failed login", "203.0.113.20") // a visitor who forgot the password
	send(1, "successful login", "203.0.113.20")
	send(50, "missing page", "203.0.113.21")
	send(4, "scan for /.env", "203.0.113.22")
	send(50, "untrusted proxy", "203.0.113.23")
	send(50, "loopback address", "")

	send(10, "failed login", "203.0.113.30")
	s.wantCall(t, "report", "--ip", "203.0.113.30", "--protocol", "http", "--reason", "password_bruteforce",
		"--events", "10", "--mitre", "T1110.001", "--ttl", "900s")
	send(20, "call of xmlrpc.php", "203.0.113.31")
	s.wantCall(t, "report", "--ip", "203.0.113.31", "--protocol", "http", "--reason", "password_bruteforce",
		"--events", "20", "--mitre", "T1110.001", "--ttl", "900s")
	send(3, "scan for /.env", "203.0.113.32")
	send(2, "scan for /phpmyadmin/", "203.0.113.32")
	s.wantCall(t, "report", "--ip", "203.0.113.32", "--protocol", "http", "--reason", "web_scan",
		"--events", "5", "--mitre", "T1595.002", "--ttl", "900s")
	send(10, "trusted proxy", "203.0.113.33")
	s.wantCall(t, "report", "--ip", "203.0.113.33", "--protocol", "http", "--reason", "password_bruteforce",
		"--events", "10", "--mitre", "T1110.001", "--ttl", "900s")

	if calls := s.calls(t); len(calls) != 4 {
		t.Errorf("obiectl was called %d times, want 4: %q", len(calls), calls)
	}
}

// TestWebJailsAreOff: installing OBIE's files changes nothing.
func TestWebJailsAreOff(t *testing.T) {
	data, err := os.ReadFile("jail.d/obie-web.conf")
	if err != nil {
		t.Fatal(err)
	}
	jails := regexp.MustCompile(`(?m)^\[.+\]\n(.*)$`).FindAllStringSubmatch(string(data), -1)
	if len(jails) != 3 {
		t.Fatalf("%d jails, want 3", len(jails))
	}
	for _, jail := range jails {
		if jail[1] != "enabled  = false" {
			t.Errorf("not switched off: %s", jail[0])
		}
	}
}
