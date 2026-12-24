package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Bounds of a provider set (ADR 0046).
const (
	// MaxSetEntries bounds the networks of one set.
	MaxSetEntries = 20_000
	// maxSetFile bounds the size of its file.
	maxSetFile = 4 << 20
	// minSetBits4 and minSetBits6 are the widest networks a set may hold.
	// Whatever a set lists is never blocked, so one wrong line such as
	// 0.0.0.0/0 would end all blocking.
	minSetBits4, minSetBits6 = 8, 16
	// maxLabel bounds the names shown in explanations, in runes.
	maxLabel = 200
)

// DefaultSetMaxAge is how old a provider set without a max_age may get
// before the node warns about it.
const DefaultSetMaxAge = Duration(30 * day)

// ProviderSet is the content of a file of allowlist.sets: the networks of
// one provider, such as a CDN or a payment service, with where the list
// comes from and how current it is.
type ProviderSet struct {
	// Name is what the node calls the provider.
	Name string `yaml:"name,required"`
	// Source says where the list was taken from, usually a URL. The node
	// shows it and never fetches it.
	Source string `yaml:"source,required"`
	// Updated is when the list was last taken from, or compared with, its
	// source.
	Updated Timestamp `yaml:"updated,required"`
	// MaxAge is how long after Updated the list counts as current.
	MaxAge Duration `yaml:"max_age"`
	// CIDRs are the addresses and networks.
	CIDRs []string `yaml:"cidrs,required"`
	// Prefixes are the CIDRs, parsed.
	Prefixes []netip.Prefix `yaml:"-"`
}

// Timestamp is a point in time in a file: RFC 3339, or a date alone for
// its start in UTC.
type Timestamp struct{ time.Time }

// UnmarshalText implements encoding.TextUnmarshaler.
func (t *Timestamp) UnmarshalText(text []byte) error {
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if at, err := time.Parse(layout, string(text)); err == nil {
			t.Time = at.UTC()
			return nil
		}
	}
	return fmt.Errorf("invalid time %q: want a value like 2026-12-24T06:00:00Z or 2026-12-24", text)
}

// ReadProviderSet reads and checks the provider set at path. Its mistakes
// are returned as *Error. Like a roster file it must end with a line "...",
// so that a file cut off while it was copied is not taken for a shorter
// list.
func ReadProviderSet(path string) (*ProviderSet, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() { // reading a pipe or a device may never end
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > maxSetFile {
		return nil, fmt.Errorf("%s has %d bytes; a provider set may have %d", path, info.Size(), maxSetFile)
	}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- the operator names the set files.
	if err != nil {
		return nil, err
	}
	set, ps := parseProviderSet(data)
	if err := limitProblems(ps, path).err(); err != nil {
		return nil, err
	}
	return set, nil
}

// parseProviderSet decodes and checks a provider set.
func parseProviderSet(data []byte) (*ProviderSet, problems) {
	if !documentComplete(data) {
		return nil, incompleteDocument()
	}
	set := &ProviderSet{MaxAge: DefaultSetMaxAge}
	lines, ps, err := decode(data, set)
	var invalid *Error
	switch {
	case errors.As(err, &invalid):
		return nil, invalid.Problems
	case err != nil:
		return nil, problems{{Path: "(document)", Message: err.Error()}}
	}
	if _, ok := lines[""]; !ok { // nothing but comments
		return nil, problems{{Path: "(document)", Message: "the file is empty"}}
	}
	v := &validator{lines: lines, problems: ps, reported: make(map[string]bool, len(ps))}
	for _, p := range ps {
		v.reported[p.Path] = true
	}
	v.label("name", set.Name)
	v.label("source", set.Source)
	v.positive("max_age", set.MaxAge)
	if len(set.CIDRs) == 0 {
		v.addf("cidrs", "must list at least one network; to stop protecting the provider, remove the file from allowlist.sets")
	}
	if n := len(set.CIDRs); n > MaxSetEntries {
		v.addf("cidrs", "lists %d networks; a provider set may list %d", n, MaxSetEntries)
		return nil, v.problems
	}
	for i, s := range set.CIDRs {
		path := fmt.Sprintf("cidrs[%d]", i)
		p, err := parseNetwork(s)
		if err != nil {
			v.addf(path, "%v", err)
			continue
		}
		if least := map[bool]int{true: minSetBits4, false: minSetBits6}[p.Addr().Is4()]; p.Bits() < least {
			v.addf(path, "%s is wider than /%d, the widest network a provider set may list", p, least)
			continue
		}
		set.Prefixes = append(set.Prefixes, p)
	}
	return set, v.problems
}

// parseNetwork parses an address or a network without host bits.
func parseNetwork(s string) (netip.Prefix, error) {
	if addr, err := netip.ParseAddr(s); err == nil && addr.Zone() == "" {
		return netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("invalid network %q: want e.g. 192.0.2.0/24, 2001:db8::/32 or an address", s)
	}
	if masked := p.Masked(); masked != p {
		return netip.Prefix{}, fmt.Errorf("network %q has host bits set; did you mean %s?", s, masked)
	}
	return p, nil
}

// label requires text of one printable line, as it is shown in
// explanations and logs.
func (v *validator) label(path, s string) {
	if !v.nonEmpty(path, s) {
		return
	}
	if utf8.RuneCountInString(s) > maxLabel || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		v.addf(path, "must be one line of at most %d printable characters", maxLabel)
	}
}

// hostName requires a DNS name.
func (v *validator) hostName(path, s string) {
	if !v.nonEmpty(path, s) {
		return
	}
	if _, err := netip.ParseAddr(s); err == nil {
		v.addf(path, "%s is an address, not a host name; list it in allowlist.cidrs", s)
		return
	}
	name := strings.TrimSuffix(s, ".")
	labels := strings.Split(name, ".")
	bad := func(l string) bool {
		return l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' || strings.ContainsFunc(l, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
		})
	}
	if len(name) > 253 || slices.ContainsFunc(labels, bad) {
		v.addf(path, "%q is not a host name; want e.g. office.example.org, without a scheme, port or path", s)
	}
}
