package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const validSet = `name: Example CDN
source: https://cdn.example.com/ips
updated: 2026-12-24
cidrs:
  - 192.0.2.0/24
  - 2001:db8:100::/40
  - 198.51.100.7
...
`

func writeSet(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "set.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadProviderSet(t *testing.T) {
	set, err := ReadProviderSet(writeSet(t, validSet))
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8:100::/40"), netip.MustParsePrefix("198.51.100.7/32")}
	if set.Name != "Example CDN" || set.Source != "https://cdn.example.com/ips" || set.MaxAge != DefaultSetMaxAge ||
		!set.Updated.Equal(time.Date(2026, time.December, 24, 0, 0, 0, 0, time.UTC)) || !reflect.DeepEqual(set.Prefixes, want) {
		t.Errorf("set = %+v", set)
	}
	set, err = ReadProviderSet(writeSet(t, strings.Replace(validSet, "2026-12-24", "2026-12-24T06:00:00+02:00\nmax_age: 7d", 1)))
	if err != nil || set.MaxAge.Std() != 7*24*time.Hour || set.Updated.Hour() != 4 {
		t.Errorf("set = %+v, %v", set, err)
	}
}

func TestReadProviderSetRejects(t *testing.T) {
	many := strings.Builder{}
	for i := range MaxSetEntries + 1 {
		fmt.Fprintf(&many, "  - 10.%d.%d.%d\n", i>>16, i>>8&255, i&255)
	}
	tests := []struct {
		name, content, path, want string
	}{
		{"cut off", strings.TrimSuffix(validSet, "...\n"), "(document)", "..."},
		{"empty", "", "(document)", "..."},
		{"only comments", "# nothing\n...\n", "(document)", "parse config"},
		{"no name", strings.Replace(validSet, "name: Example CDN\n", "", 1), "name", "required"},
		{"no source", strings.Replace(validSet, "source: https://cdn.example.com/ips\n", "", 1), "source", "required"},
		{"no date", strings.Replace(validSet, "updated: 2026-12-24\n", "", 1), "updated", "required"},
		{"bad date", strings.Replace(validSet, "2026-12-24", "yesterday", 1), "updated", "invalid time"},
		{"bad age", strings.Replace(validSet, "cidrs:", "max_age: 0s\ncidrs:", 1), "max_age", "greater than 0"},
		{"unknown key", strings.Replace(validSet, "name:", "provider: x\nname:", 1), "provider", "unknown key"},
		{"no networks", "name: a\nsource: b\nupdated: 2026-12-24\ncidrs: []\n...\n", "cidrs", "at least one"},
		{"everything", strings.Replace(validSet, "192.0.2.0/24", "0.0.0.0/0", 1), "cidrs[0]", "wider than /8"},
		{"wide IPv6", strings.Replace(validSet, "2001:db8:100::/40", "2000::/3", 1), "cidrs[1]", "wider than /16"},
		{"host bits", strings.Replace(validSet, "192.0.2.0/24", "192.0.2.1/24", 1), "cidrs[0]", "host bits"},
		{"no network", strings.Replace(validSet, "192.0.2.0/24", "cdn.example.com", 1), "cidrs[0]", "invalid network"},
		{"two lines of name", strings.Replace(validSet, "Example CDN", `"a\nb"`, 1), "name", "one line"},
		{"too many", "name: a\nsource: b\nupdated: 2026-12-24\ncidrs:\n" + many.String() + "...\n", "cidrs", "may list"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set, err := ReadProviderSet(writeSet(t, tt.content))
			var invalid *Error
			if set != nil || !errors.As(err, &invalid) {
				t.Fatalf("ReadProviderSet = %+v, %v", set, err)
			}
			for _, p := range invalid.Problems {
				if strings.Contains(p.Path, tt.path) && strings.Contains(p.Message, tt.want) {
					return
				}
			}
			t.Errorf("no problem at %q containing %q: %v", tt.path, tt.want, err)
		})
	}
	if _, err := ReadProviderSet(filepath.Join(t.TempDir(), "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
	if _, err := ReadProviderSet(writeSet(t, validSet+strings.Repeat("#", maxSetFile))); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("a large file: %v", err)
	}
}

func FuzzParseProviderSet(f *testing.F) {
	f.Add([]byte(validSet))
	f.Add([]byte("name: [\n...\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		set, ps := parseProviderSet(data)
		if len(ps) > 0 {
			return
		}
		if set == nil || set.Name == "" || set.Source == "" || len(set.Prefixes) != len(set.CIDRs) || len(set.Prefixes) == 0 {
			t.Fatalf("accepted %+v", set)
		}
		for _, p := range set.Prefixes {
			if p != p.Masked() || p.Bits() < minSetBits4 {
				t.Fatalf("accepted network %s", p)
			}
		}
	})
}

func TestSize(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want Size
		out  string
	}{{"290MiB", 290 * MiB, "290MiB"}, {"1GiB", 1024 * MiB, "1GiB"}, {"1536MiB", 1536 * MiB, "1536MiB"}, {"none", 0, "none"}} {
		var s Size
		if err := s.UnmarshalText([]byte(tt.in)); err != nil || s != tt.want || s.String() != tt.out {
			t.Errorf("%s = %d (%s), %v", tt.in, s, s, err)
		}
	}
	for _, in := range []string{"", "0", "0MiB", "-1MiB", "290", "290MB", "99999999999GiB", "1.5GiB"} {
		var s Size
		if err := s.UnmarshalText([]byte(in)); err == nil {
			t.Errorf("%q accepted as %s", in, s)
		}
	}
}

func TestValidateNamedAllowlist(t *testing.T) {
	good := "allowlist:\n  hosts: [{name: Office, host: office.example.org}]\n  sets: [/etc/obie/cdn.yaml]\n  refresh_interval: 30s\nnode: {memory_limit: 290MiB}\n"
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ yaml, path string }{
		{"allowlist: {hosts: [{name: Office}]}", "allowlist.hosts[0].host"},
		{"allowlist: {hosts: [{host: a.example}]}", "allowlist.hosts[0].name"},
		{"allowlist: {hosts: [{name: a, host: 192.0.2.1}]}", "allowlist.hosts[0].host"},
		{"allowlist: {hosts: [{name: a, host: 'https://a.example/'}]}", "allowlist.hosts[0].host"},
		{"allowlist: {sets: [cdn.yaml]}", "allowlist.sets[0]"},
		{"allowlist: {sets: [/a, /a]}", "allowlist.sets[1]"},
		{"allowlist: {refresh_interval: 29s}", "allowlist.refresh_interval"},
		{"node: {memory_limit: 100MiB}", "node.memory_limit"},
	} {
		_, err := Parse([]byte(tt.yaml))
		if err == nil || !strings.Contains(err.Error(), tt.path) {
			t.Errorf("%s: %v, want a problem at %s", tt.yaml, err, tt.path)
		}
	}
}
