package sovereignty

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// namedFixture is a node with one host name and one provider set.
type namedFixture struct {
	t     *testing.T
	dir   string
	set   string
	cfg   config.Config
	env   Env
	now   time.Time
	addrs []string
	err   error
	logs  bytes.Buffer
}

func newNamedFixture(t *testing.T) *namedFixture {
	f := &namedFixture{t: t, dir: t.TempDir(), cfg: config.Default(), now: time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC),
		addrs: []string{"185.0.5.1"}}
	f.set = filepath.Join(f.dir, "cdn.yaml")
	f.cfg.Allowlist.Hosts = []config.AllowHost{{Name: "Office", Host: "office.example.org"}}
	f.cfg.Allowlist.Sets = []string{f.set}
	f.env = Env{InterfaceAddrs: func() ([]netip.Addr, error) { return nil, nil },
		LookupIP: func(context.Context, string, string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range f.addrs {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, f.err
		}}
	f.writeSet("2026-12-24", "185.1.0.0/24")
	f.restart()
	return f
}

// restart forgets everything but the state directory.
func (f *namedFixture) restart() {
	f.env.Named = newNamed(f.dir, func() time.Time { return f.now }, slog.New(slog.NewTextHandler(&f.logs, nil)))
}

func (f *namedFixture) writeSet(updated string, cidrs ...string) {
	f.t.Helper()
	content := "name: Example CDN\nsource: https://cdn.example.com/ips\nupdated: " + updated + "\nmax_age: 10d\ncidrs: [" + strings.Join(cidrs, ", ") + "]\n...\n"
	f.write(content)
}

func (f *namedFixture) write(content string) {
	f.t.Helper()
	if err := os.WriteFile(f.set, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *namedFixture) build() *Allowlist {
	f.t.Helper()
	a, err := Build(context.Background(), &f.cfg, f.env, discardLogger())
	if err != nil {
		f.t.Fatal(err)
	}
	f.env.Named.Save(f.cfg.Allowlist)
	return a
}

func (f *namedFixture) refresh(a *Allowlist) (*Allowlist, []netip.Prefix) {
	next, changed := Refresh(context.Background(), a, f.cfg.Allowlist, f.env)
	f.env.Named.Save(f.cfg.Allowlist)
	return next, changed
}

// want checks which addresses a allows.
func (f *namedFixture) want(when string, a *Allowlist, allowed string, not ...string) {
	f.t.Helper()
	for _, s := range strings.Fields(allowed) {
		if _, ok := a.Match(netip.MustParsePrefix(s + "/32")); !ok {
			f.t.Errorf("%s: %s is not allowed", when, s)
		}
	}
	for _, s := range not {
		if e, ok := a.Match(netip.MustParsePrefix(s + "/32")); ok {
			f.t.Errorf("%s: %s is allowed by %+v", when, s, e)
		}
	}
}

func TestHostFollowsItsAddress(t *testing.T) {
	f := newNamedFixture(t)
	a := f.build()
	f.want("at start", a, "185.0.5.1", "185.0.5.2")
	e, _ := a.Match(netip.MustParsePrefix("185.0.5.1/32"))
	if e.Source != SourceHost || !strings.Contains(e.describe(), "Office, office.example.org") {
		t.Errorf("entry = %+v", e)
	}

	f.addrs = []string{"185.0.5.2", "::ffff:185.0.5.3"}
	a, changed := f.refresh(a)
	f.want("after a change", a, "185.0.5.1 185.0.5.2 185.0.5.3")
	if len(changed) != 2 {
		t.Errorf("changed = %v", changed)
	}
	f.now = f.now.Add(HostGrace + time.Second)
	a, changed = f.refresh(a)
	f.want("after the grace period", a, "185.0.5.2 185.0.5.3", "185.0.5.1")
	if len(changed) != 1 || changed[0].String() != "185.0.5.1/32" {
		t.Errorf("changed = %v", changed)
	}

	// Name resolution fails: with an error, or without an address.
	for _, answer := range []struct {
		addrs []string
		err   error
	}{{err: errors.New("server misbehaving")}, {}, {addrs: []string{"0.0.0.0", "::", "127.0.0.1", "::ffff:0.0.0.0"}}} {
		f.addrs, f.err = answer.addrs, answer.err
		f.now = f.now.Add(100 * 24 * time.Hour)
		a, changed = f.refresh(a)
		f.want("without name resolution", a, "185.0.5.2 185.0.5.3")
		if h := a.Hosts(); len(changed) != 0 || len(h) != 1 || h[0].Err == nil || len(h[0].Addrs) != 2 || !f.env.Named.Pending(f.cfg.Allowlist) {
			t.Errorf("changed = %v, hosts = %+v", changed, h)
		}
	}
	if n := strings.Count(f.logs.String(), "its last known addresses stay protected"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, f.logs.String())
	}
	f.restart()
	a = f.build()
	f.want("after a restart without name resolution", a, "185.0.5.2 185.0.5.3")

	f.addrs, f.err = []string{"185.0.5.4"}, nil
	a, _ = f.refresh(a)
	f.want("when it resolves again", a, "185.0.5.4 185.0.5.2")
	f.now = f.now.Add(HostGrace + time.Second)
	a, _ = f.refresh(a)
	f.want("an hour later", a, "185.0.5.4", "185.0.5.2")
	if !strings.Contains(f.logs.String(), "resolves again") || f.env.Named.Pending(f.cfg.Allowlist) {
		t.Errorf("recovery is not logged:\n%s", f.logs.String())
	}
}

// TestRotatingHostAfterRestart: a name that answers with some of its
// addresses at a time keeps them all across a restart, although the state
// file is not written while they stay the same.
func TestRotatingHostAfterRestart(t *testing.T) {
	f := newNamedFixture(t)
	a := f.build()
	for range 6 { // three hours of alternating answers
		for _, addr := range []string{"185.0.5.2", "185.0.5.1"} {
			f.now, f.addrs = f.now.Add(15*time.Minute), []string{addr}
			a, _ = f.refresh(a)
		}
	}
	f.want("before the restart", a, "185.0.5.1 185.0.5.2")
	f.restart()
	f.want("after the restart", f.build(), "185.0.5.1 185.0.5.2")
}

func TestHostNeverResolved(t *testing.T) {
	f := newNamedFixture(t)
	f.addrs, f.err = nil, errors.New("no such host")
	a := f.build()
	if w := a.Warnings(); len(w) != 1 || w[0].Source != SourceHost || w[0].Subject != "Office (office.example.org)" || w[0].Err == nil {
		t.Errorf("warnings = %+v", w)
	}
	if !strings.Contains(f.logs.String(), "not protected until it resolves") {
		t.Errorf("log:\n%s", f.logs.String())
	}
}

func TestHostAddressesAreBounded(t *testing.T) {
	f := newNamedFixture(t)
	a := f.build()
	for i := range 3 {
		f.now = f.now.Add(time.Minute)
		f.addrs = nil
		for j := range 200 {
			f.addrs = append(f.addrs, netip.AddrFrom4([4]byte{185, 2, byte(i), byte(j)}).String())
		}
		a, _ = f.refresh(a)
	}
	if n := len(a.Hosts()[0].Addrs); n != maxHostAddrs {
		t.Errorf("%d addresses, want %d", n, maxHostAddrs)
	}
	f.want("the latest answer", a, strings.Join(f.addrs, " "))
}

func TestSetKeepsItsLastContent(t *testing.T) {
	f := newNamedFixture(t)
	a := f.build()
	f.want("at start", a, "185.1.0.9")
	e, _ := a.Match(netip.MustParsePrefix("185.1.0.9/32"))
	if e.Source != SourceSet || e.Set.Name != "Example CDN" || e.Set.Source != "https://cdn.example.com/ips" ||
		!strings.Contains(e.describe(), `provider set "Example CDN" entry 185.1.0.0/24 (source https://cdn.example.com/ips, as of 2026-12-24)`) {
		t.Errorf("entry = %+v", e)
	}

	for name, damage := range map[string]func(){
		"missing": func() {
			if err := os.Remove(f.set); err != nil {
				t.Fatal(err)
			}
		},
		"a directory": func() {
			if err := errors.Join(os.Remove(f.set), os.Mkdir(f.set, 0o700)); err != nil {
				t.Fatal(err)
			}
		},
		"cut off":      func() { f.write("name: Example CDN\nsource: a\nupdated: 2026-12-24\ncidrs:\n  - 185.1.0.0/25\n") },
		"empty":        func() { f.write("") },
		"without nets": func() { f.writeSet("2026-12-24") },
		"invalid":      func() { f.writeSet("2026-12-24", "185.1.0.0/25", "0.0.0.0/0") },
	} {
		t.Run(name, func(t *testing.T) {
			f.logs.Reset()
			damage()
			next, changed := f.refresh(a)
			f.want(name, next, "185.1.0.9 185.1.0.200")
			s := next.Sets()
			if len(changed) != 0 || len(s) != 1 || s[0].Err == nil || s[0].Entries != 1 || s[0].Name != "Example CDN" {
				t.Errorf("changed = %v, sets = %+v", changed, s)
			}
			if n := strings.Count(f.logs.String(), "level=WARN"); n != 1 || !strings.Contains(f.logs.String(), "stay protected") {
				t.Errorf("log:\n%s", f.logs.String())
			}
			f.restart()
			f.want(name+", after a restart", f.build(), "185.1.0.9 185.1.0.200")
			_ = os.RemoveAll(f.set) // the directory
			f.writeSet("2026-12-24", "185.1.0.0/24")
			a, _ = f.refresh(next)
			if a.Sets()[0].Err != nil || !strings.Contains(f.logs.String(), "is current again") {
				t.Errorf("no recovery: %+v\n%s", a.Sets(), f.logs.String())
			}
		})
	}

	f.writeSet("2026-12-24", "185.1.1.0/24")
	a, changed := f.refresh(a)
	f.want("a new list", a, "185.1.1.9", "185.1.0.9")
	if len(changed) != 2 {
		t.Errorf("changed = %v", changed)
	}
}

func TestStaleSetStaysProtected(t *testing.T) {
	f := newNamedFixture(t)
	a := f.build()
	f.now = f.now.Add(20 * 24 * time.Hour)
	a, changed := f.refresh(a)
	f.want("stale", a, "185.1.0.9")
	s := a.Sets()[0]
	if len(changed) != 0 || s.Err != nil || !s.Stale(f.now) || !strings.Contains(f.logs.String(), "older than it may be") {
		t.Errorf("changed = %v, set = %+v\n%s", changed, s, f.logs.String())
	}
	f.writeSet("2027-06-01", "185.1.0.0/24")
	a, _ = f.refresh(a)
	if !a.Sets()[0].Stale(f.now) {
		t.Error("a set dated half a year ahead counts as current")
	}
}

func TestSetNeverRead(t *testing.T) {
	f := newNamedFixture(t)
	f.write("")
	a := f.build()
	if w := a.Warnings(); len(w) != 1 || w[0].Source != SourceSet || w[0].Subject != f.set || w[0].Err == nil {
		t.Errorf("warnings = %+v", w)
	}
}

func TestNamedStateFile(t *testing.T) {
	f := newNamedFixture(t)
	path := filepath.Join(f.dir, NamedFile)
	a := f.build()
	before, err := os.Stat(path)
	if err != nil || before.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v, %v", before, err)
	}
	// Nothing new: nothing is written.
	f.now = f.now.Add(time.Minute)
	a, _ = f.refresh(a)
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("the file was written again: %v", err)
	}
	// What the configuration no longer names is forgotten.
	f.cfg.Allowlist.Hosts, f.cfg.Allowlist.Sets = nil, nil
	a, changed := f.refresh(a)
	f.want("removed from the configuration", a, "", "185.0.5.1", "185.1.0.9")
	if data, err := os.ReadFile(path); err != nil || len(changed) != 2 || strings.Contains(string(data), "185.") { // #nosec G304 -- test file.
		t.Errorf("changed %v; state file: %s, %v", changed, data, err)
	}
	// A damaged file does not stop the node.
	if err := os.WriteFile(path, []byte(`{"hosts":{"a":null},"sets":{"b":{"cidrs":["x"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.logs.Reset()
	f.restart()
	if len(f.env.Named.hosts)+len(f.env.Named.sets) != 0 || !strings.Contains(f.logs.String(), "starting without them") {
		t.Errorf("log:\n%s", f.logs.String())
	}
	// A state directory that takes no writes is logged once.
	f.cfg.Allowlist.Sets = []string{f.set}
	f.env.Named.path = filepath.Join(f.dir, "missing", NamedFile)
	f.build()
	f.build()
	if n := strings.Count(f.logs.String(), "cannot save the last known addresses"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, f.logs.String())
	}
}
