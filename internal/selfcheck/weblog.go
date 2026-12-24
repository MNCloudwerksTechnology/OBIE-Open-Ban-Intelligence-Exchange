package selfcheck

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// How much of an access log the self-check reads, and how far back it looks:
// a proxy that was set right must not be reported for long.
const (
	webLogTail   = 4 << 20
	webLogWindow = time.Hour
	// webLogMajority is how many requests it takes to judge by their share.
	webLogMajority = 20
)

// Next steps for a web jail (ADR 0049).
const (
	webGuide = "documentation/guides/web-attacks.md"

	nextWebLogFormat = "log in Caddy's default form, JSON with the time as a number and the request headers (" + webGuide + "#let-caddy-write-an-access-log), " +
		"then test the filter: sudo fail2ban-regex %s obie-caddy-scan"
	nextWebLogEmpty   = "open the website, then run the self-check again; if the log stays empty, Caddy logs elsewhere: set logpath in the jail (" + webGuide + ")"
	nextFilterValue   = "correct the jail's filter: proxy is none, chain or left out, page is xmlrpc or left out (" + webGuide + "#say-what-is-in-front-of-caddy); then restart Fail2Ban"
	nextTrustProxy    = "name the proxy in trusted_proxies in the Caddyfile and reload Caddy (" + webGuide + "#behind-a-proxy)"
	nextTrustOrDirect = "if %s is a proxy or a content delivery network, name it in trusted_proxies in the Caddyfile and on the allow-list; " +
		"if nothing is in front of Caddy, a client forges the header: set proxy=none in the jail's filter (" + webGuide + "#say-what-is-in-front-of-caddy)"
	nextStrictProxy = "set trusted_proxies_strict next to trusted_proxies in the Caddyfile; behind several proxies in a row, set proxy=chain " +
		"in the jail's filter as well (" + webGuide + "#behind-a-proxy)"
	nextProxyBanned = "if it is a proxy, Caddy logs it in place of the visitors: name it in trusted_proxies in the Caddyfile (" + webGuide + "#behind-a-proxy); " +
		"if it is one of your own addresses, add it to ignoreip of the jail; lift the ban: sudo fail2ban-client set %s unbanip %s"
)

// webJail is a jail with a filter of OBIE for Caddy's access log.
type webJail struct {
	name string
	logs []string
	// skipsUntrusted and skipsInvented say what the filter leaves out, by its
	// parameter proxy: undeclared both, chain the first, none neither.
	skipsUntrusted, skipsInvented bool
	// unknown is a parameter of the filter with a value it does not know.
	unknown string
}

// jailSetting matches a setting of a jail in the dump of fail2ban-client -d.
var jailSetting = regexp.MustCompile(`^\['(?:multi-)?set', '([^']+)', '(addfailregex|addignoreregex|addlogpath)', (.*)\]$`)

// unknownValue matches what Fail2Ban leaves of a filter's parameter whose
// value the filter does not know.
var unknownValue = regexp.MustCompile(`<_(?:known|(page))_([^<>]*)>`)

// webJails returns the jails among names whose filter reads Caddy's access
// log, from the dump of fail2ban-client -d.
func webJails(dump string, names []string) []webJail {
	jails := make([]webJail, len(names))
	web := make([]bool, len(names))
	for line := range strings.Lines(dump) {
		m := jailSetting.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		i := slices.Index(names, m[1])
		if i < 0 {
			continue
		}
		switch m[2] {
		case "addfailregex":
			web[i] = web[i] || strings.Contains(m[3], `"logger":"http\\.log\\.access`)
			if u := unknownValue.FindStringSubmatch(m[3]); u != nil {
				jails[i].unknown = cmp.Or(u[1], "proxy") + "=" + u[2]
			}
		case "addignoreregex":
			jails[i].skipsUntrusted = jails[i].skipsUntrusted || strings.Contains(m[3], "(?P<peer>")
			jails[i].skipsInvented = jails[i].skipsInvented || strings.Contains(m[3], "(?P<client>")
		case "addlogpath":
			if path, _, ok := strings.Cut(strings.TrimPrefix(m[3], "'"), "'"); ok {
				jails[i].logs = append(jails[i].logs, path)
			}
		}
	}
	var found []webJail
	for i, jail := range jails {
		if web[i] {
			jail.name = names[i]
			found = append(found, jail)
		}
	}
	return found
}

// webFindings say whether the web jails can tell the visitors apart in the
// logs they read.
func (r *run) webFindings(jails []webJail) []finding {
	var findings []finding
	// Jails share a log; what one of them leaves out is worth a warning.
	logs := map[string]webJail{}
	for _, jail := range jails {
		if jail.unknown != "" {
			findings = append(findings, problem(fmt.Sprintf("the jail %s detects nothing: its filter does not know %s", jail.name, jail.unknown), nextFilterValue))
			continue
		}
		for _, path := range jail.logs {
			l := logs[path]
			l.skipsUntrusted = l.skipsUntrusted || jail.skipsUntrusted
			l.skipsInvented = l.skipsInvented || jail.skipsInvented
			logs[path] = l
		}
	}
	for _, path := range slices.Sorted(maps.Keys(logs)) {
		findings = append(findings, r.webLogFindings(path, logs[path])...)
	}
	return findings
}

// webLogFindings judge the end of an access log. What a client sends, such
// as a forwarding header, is at most a warning: it may be forged.
func (r *run) webLogFindings(path string, jail webJail) []finding {
	data, err := readTail(path, webLogTail)
	if err != nil {
		return []finding{warn(fmt.Sprintf("cannot read the access log %s: %v", path, err), "check the logpath of the jail ("+webGuide+")")}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return []finding{warn(fmt.Sprintf("the access log %s is empty, so the web jails detect nothing yet", path), nextWebLogEmpty)}
	}
	s := readWebLog(data, r.env.Now().Add(-webLogWindow))
	if !s.usable {
		return []finding{problem(fmt.Sprintf("the web jails detect nothing: no line at the end of %s is a request in the form they read", path),
			fmt.Sprintf(nextWebLogFormat, path))}
	}
	var findings []finding
	in := fmt.Sprintf("of %d requests in the past hour in %s", s.requests, path)
	if n := s.privateForwarded.total(); n > 0 {
		findings = append(findings, warn(fmt.Sprintf("Caddy does not trust the proxy %s: %d %s came through it, and attacks among them are not detected",
			s.privateForwarded.top(), n, in), nextTrustProxy))
	} else if n := s.private.total(); s.requests >= webLogMajority && 2*n > s.requests {
		findings = append(findings, warn(fmt.Sprintf("%d %s came from a private address, mostly %s: if that is a proxy or a container gateway, "+
			"Caddy does not see the visitors, and attacks are not detected", n, in, s.private.top()), nextTrustProxy))
	}
	if n := s.untrusted.total(); n > 0 && (jail.skipsUntrusted || s.requests >= webLogMajority && 2*n > s.requests) {
		top := s.untrusted.top()
		text := fmt.Sprintf("%d %s name another client in a header that Caddy does not trust, mostly from %s", n, in, top)
		if jail.skipsUntrusted {
			text += "; the web jails do not count them, so that they do not report a proxy"
		} else {
			text += ", although the web jails say that no proxy is in front of Caddy: they may report a proxy"
		}
		findings = append(findings, warn(text, fmt.Sprintf(nextTrustOrDirect, top)))
	}
	if s.invented > 0 && jail.skipsInvented {
		findings = append(findings, warn(fmt.Sprintf("for %d %s, Caddy took the client from a part of X-Forwarded-For that the client can choose; "+
			"the web jails do not count them, so that they do not report someone else", s.invented, in), nextStrictProxy))
	}
	if len(findings) == 0 {
		findings = append(findings, ok(fmt.Sprintf("the web jails can read %s (%d requests in the past hour)", path, s.requests)))
	}
	return findings
}

// bannedProxies warns about the last bans of web jails that the node refused
// to publish because it protects the address: likely a proxy.
func bannedProxies(jails []webJail, lastOf map[string]string) []finding {
	var findings []finding
	for _, jail := range jails {
		m := refusedBan.FindStringSubmatch(lastOf[jail.name])
		if m == nil {
			continue
		}
		findings = append(findings, warn(fmt.Sprintf("the jail %s banned %s, which this node protects, and so did not report it", jail.name, m[1]),
			fmt.Sprintf(nextProxyBanned, jail.name, m[1])))
	}
	return findings
}

// refusedBan matches a report refused by the allow-list (ADR 0041).
var refusedBan = regexp.MustCompile(`^could not report ([0-9a-fA-F.:]+) of jail .* overlaps `)

// addrCounts counts requests by address.
type addrCounts map[netip.Addr]int

func (c addrCounts) total() int {
	n := 0
	for _, v := range c {
		n += v
	}
	return n
}

// top returns the address with the most requests.
func (c addrCounts) top() netip.Addr {
	var top netip.Addr
	for addr, n := range c {
		if n > c[top] || n == c[top] && addr.Less(top) {
			top = addr
		}
	}
	return top
}

// webLogSummary is what the end of an access log says about the clients.
type webLogSummary struct {
	// usable is set if any line is a request in the form the filters read.
	usable   bool
	requests int
	// private counts requests of clients with a private address, by address,
	// privateForwarded those of them that name another client in a header.
	private, privateForwarded addrCounts
	// untrusted counts requests of public addresses that name another client
	// in a header that Caddy did not follow.
	untrusted addrCounts
	// invented counts requests whose client is not the last address of
	// X-Forwarded-For.
	invented int
}

// accessLine is a line of Caddy's access log.
type accessLine struct {
	Time    *float64 `json:"ts"`
	Logger  string   `json:"logger"`
	Request struct {
		RemoteIP string              `json:"remote_ip"`
		ClientIP *string             `json:"client_ip"`
		Headers  map[string][]string `json:"headers"`
	} `json:"request"`
	Status *int `json:"status"`
}

// readWebLog summarizes the requests in data since a time.
func readWebLog(data []byte, since time.Time) webLogSummary {
	s := webLogSummary{private: addrCounts{}, privateForwarded: addrCounts{}, untrusted: addrCounts{}}
	for line := range bytes.Lines(data) {
		var l accessLine
		if json.Unmarshal(line, &l) != nil || l.Time == nil || l.Status == nil || l.Request.Headers == nil ||
			!strings.HasPrefix(l.Logger, "http.log.access") {
			continue
		}
		peer, err := netip.ParseAddr(l.Request.RemoteIP)
		if err != nil {
			continue // a Unix socket
		}
		client := peer
		if l.Request.ClientIP != nil {
			if client, err = netip.ParseAddr(*l.Request.ClientIP); err != nil {
				continue
			}
		}
		s.usable = true
		if *l.Time < float64(since.Unix()) {
			continue
		}
		s.requests++
		forwarded := client == peer && names(l.Request.Headers)
		switch {
		case client.IsLoopback() && !forwarded: // a check of this server
		case isPrivate(client):
			s.private[client]++
			if forwarded {
				s.privateForwarded[client]++
			}
		case forwarded:
			s.untrusted[client]++
		case client != peer && !endsWith(l.Request.Headers["X-Forwarded-For"], client.String()):
			s.invented++
		}
	}
	return s
}

// sharedAddresses are the addresses of a provider's NAT (RFC 6598).
var sharedAddresses = netip.MustParsePrefix("100.64.0.0/10")

// isPrivate reports whether the filters never count addr.
func isPrivate(addr netip.Addr) bool {
	return addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsUnspecified() || sharedAddresses.Contains(addr)
}

// forwardingHeaders are the headers of _forwarding in
// contrib/fail2ban/filter.d/obie-caddy-common.conf, besides X-Forwarded-*.
var forwardingHeaders = []string{"Forwarded", "Via", "Cdn-Loop", "X-Real-Ip", "X-Client-Ip", "X-Cluster-Client-Ip", "True-Client-Ip",
	"Cf-Connecting-Ip", "Cf-Connecting-Ipv6", "Fastly-Client-Ip"}

// names reports whether headers hold one that a proxy adds.
func names(headers map[string][]string) bool {
	for name := range headers {
		if strings.HasPrefix(name, "X-Forwarded-") || slices.Contains(forwardingHeaders, name) {
			return true
		}
	}
	return false
}

// addressEnd is what may follow the client's address in X-Forwarded-For.
var addressEnd = regexp.MustCompile(`^\]?(?::\d+)?$`)

// endsWith reports whether client is the last address of X-Forwarded-For,
// as _last_is_client in the filter does; so it is without the header.
func endsWith(values []string, client string) bool {
	if len(values) == 0 {
		return true
	}
	last := values[len(values)-1]
	last = strings.TrimPrefix(last[strings.LastIndexAny(last, ", ")+1:], "[")
	rest, ok := strings.CutPrefix(last, client)
	return ok && addressEnd.MatchString(rest)
}

// readTail returns the whole lines in the last n bytes of a regular file.
func readTail(path string, n int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %w", fs.ErrInvalid)
	}
	f, err := os.Open(path) // #nosec G304 -- a log that Fail2Ban's configuration names.
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	defer func() { _ = f.Close() }()
	from := max(0, info.Size()-n)
	data, err := io.ReadAll(io.NewSectionReader(f, from, n))
	if err != nil {
		return nil, err
	}
	if from > 0 {
		_, data, _ = bytes.Cut(data, []byte("\n"))
	}
	return data, nil
}
