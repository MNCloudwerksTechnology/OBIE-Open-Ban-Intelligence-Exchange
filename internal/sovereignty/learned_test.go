package sovereignty

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// learnedConfig names one peer that resolves with fakeEnv and one that
// does not.
func learnedConfig() *config.Config {
	cfg := config.Default()
	cfg.Mesh.Listen = []string{"/ip4/185.0.0.10/tcp/4001"}
	cfg.Mesh.Bootstrap = []string{"/dns4/seed.example.org/tcp/4001/p2p/" + peerID}
	return &cfg
}

func build(t *testing.T, cfg *config.Config, env Env) *Allowlist {
	t.Helper()
	a, err := Build(context.Background(), cfg, env, discardLogger())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestLearnedAnswersWithoutNetwork: the allow-list built from what the node
// recorded protects the same addresses, without asking the host or a DNS
// server (WP-4114).
func TestLearnedAnswersWithoutNetwork(t *testing.T) {
	dir := t.TempDir()
	cfg := learnedConfig()
	if err := SaveLearned(dir, build(t, cfg, fakeEnv()).Learned()); err != nil {
		t.Fatal(err)
	}
	l, err := LoadLearned(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := build(t, cfg, l.Env())
	if w := a.Warnings(); len(w) != 0 {
		t.Errorf("Warnings = %+v, want none", w)
	}
	for s, want := range map[string]Source{"185.0.0.10/32": SourceSelf, "2a01::10/128": SourceSelf, "185.0.0.30/32": SourceBootstrap} {
		if e, ok := a.MatchProtected(netip.MustParsePrefix(s)); !ok || e.Source != want {
			t.Errorf("%s: %+v, %v; want source %s", s, e, ok, want)
		}
	}
	if info, err := os.Stat(filepath.Join(dir, LearnedFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%s: %v, %v; want mode 0600", LearnedFile, info, err)
	}

	// A peer added since then is unknown, and said to be.
	cfg.Mesh.Bootstrap = append(cfg.Mesh.Bootstrap, "/dns/new.example.org/tcp/4001/p2p/"+peerID)
	if w := build(t, cfg, l.Env()).Warnings(); len(w) != 1 || w[0].Subject != cfg.Mesh.Bootstrap[1] {
		t.Errorf("Warnings = %+v, want one about the new peer", w)
	}
	if w := build(t, cfg, Learned{}.Env()).Warnings(); len(w) != 3 {
		t.Errorf("Warnings without anything learned = %+v, want 3", w)
	}
}

// TestSaveLearnedKeepsWhatIsUnknownNow: a failed lookup does not lose the
// addresses of an earlier one, and a name no longer configured goes.
func TestSaveLearnedKeepsWhatIsUnknownNow(t *testing.T) {
	seed := []netip.Addr{netip.MustParseAddr("185.0.0.30")}
	host := []netip.Addr{netip.MustParseAddr("185.0.0.10")}
	dir := t.TempDir()
	for _, l := range []Learned{
		{Interfaces: host, Names: map[string][]netip.Addr{"ip4 seed.example.org": seed, "ip old.example.org": seed}},
		{Names: map[string][]netip.Addr{"ip4 seed.example.org": nil, "ip never.example.org": nil}},
	} {
		if err := SaveLearned(dir, l); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LoadLearned(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Interfaces, host) || len(got.Names) != 1 || !slices.Equal(got.Names["ip4 seed.example.org"], seed) {
		t.Errorf("LoadLearned = %+v", got)
	}

	// A damaged file is an error to read, and replaced.
	if err := os.WriteFile(filepath.Join(dir, LearnedFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadLearned(dir); err == nil {
		t.Error("a damaged file was read")
	}
	if err := SaveLearned(dir, Learned{Interfaces: host}); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadLearned(dir); err != nil || !slices.Equal(got.Interfaces, host) {
		t.Errorf("LoadLearned = %+v, %v", got, err)
	}
}
