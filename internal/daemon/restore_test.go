package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/logging"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/internal/tally"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

const (
	restoreFriend = "12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd"
	restorePeer   = "/dns4/peer.example.org/tcp/4001/p2p/" + restoreFriend
)

// restoreFixture is the state directory of a stopped node in enforce mode
// that blocks what restoreFriend reports.
type restoreFixture struct {
	cfg  config.Config
	self string
	logs *logging.Factory
}

func newRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := &restoreFixture{cfg: config.Default(), logs: logging.New(&syncBuffer{}, slog.LevelWarn)}
	f.cfg.Node.StateDir = filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(f.cfg.Node.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.cfg.Node.Mode = config.ModeEnforce
	f.cfg.Enforce.Backend = config.BackendNFTables
	f.cfg.Decision.Threshold, f.cfg.Decision.Quorum = 0.5, 1
	f.cfg.Trust.Publishers = []config.Publisher{{PeerID: restoreFriend, Name: "friend", Weight: 1}}
	f.cfg.Mesh.Listen = []string{"/ip4/185.0.0.1/tcp/4001"}
	f.cfg.Mesh.Bootstrap = []string{restorePeer}
	key, err := identity.Create(f.cfg.Node.StateDir, false)
	if err != nil {
		t.Fatal(err)
	}
	f.self = key.PeerID()
	f.learn(t, sovereignty.Learned{Interfaces: addrs("185.0.0.1", "2a01::1"),
		Names: map[string][]netip.Addr{"ip4 peer.example.org": addrs("185.0.0.2")}})
	return f
}

func addrs(list ...string) []netip.Addr {
	out := make([]netip.Addr, len(list))
	for i, s := range list {
		out[i] = netip.MustParseAddr(s)
	}
	return out
}

func (f *restoreFixture) learn(t *testing.T, l sovereignty.Learned) {
	t.Helper()
	if err := sovereignty.SaveLearned(f.cfg.Node.StateDir, l); err != nil {
		t.Fatal(err)
	}
}

func indicator(t *testing.T, address string) obieproto.Indicator {
	t.Helper()
	ind := obieproto.Indicator{Kind: obieproto.KindIPv4, Value: address}
	if strings.Contains(address, ":") {
		ind.Kind = obieproto.KindIPv6
	}
	if err := ind.Normalize(); err != nil {
		t.Fatal(err)
	}
	return ind
}

// stored lets change edit the store as the running node would.
func (f *restoreFixture) stored(t *testing.T, change func(*store.DB)) {
	t.Helper()
	db := nodeStore(&f.cfg, f.self, f.logs)
	if err := db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	change(db)
	if err := db.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// report stores a ban of restoreFriend on each address.
func (f *restoreFixture) report(t *testing.T, addresses ...string) {
	t.Helper()
	f.stored(t, func(db *store.DB) {
		for i, a := range addresses {
			ind := indicator(t, a)
			ev := &obieproto.Event{
				ID: "01900000-0000-7000-8000-00000000000" + string(rune('a'+i)), Spec: obieproto.Spec, Type: obieproto.TypeVerdict,
				IssuedAt: obieproto.NewTimestamp(time.Now().Add(-time.Minute)), Indicator: ind, Protocol: "ssh",
				Evidence:  &obieproto.Evidence{Events: 5, Reason: "password_bruteforce"},
				Verdict:   &obieproto.Verdict{SuggestedAction: obieproto.ActionBan, Confidence: 1, TTLSeconds: 3600},
				Publisher: obieproto.Publisher{PeerID: restoreFriend},
			}
			if ok, err := db.Put(ev); err != nil || !ok {
				t.Fatalf("Put(%s) = %v, %v", a, ok, err)
			}
		}
	})
}

// restored runs the restore into a backend in memory and returns what that
// holds.
func (f *restoreFixture) restored(t *testing.T) ([]string, error) {
	t.Helper()
	backend := enforce.NewDryRun(slog.New(slog.DiscardHandler))
	n, err := restore(context.Background(), &f.cfg, f.logs, Testing{}, backend)
	if err != nil {
		return nil, err
	}
	entries, err := backend.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != len(entries) {
		t.Errorf("restore reports %d entries, the backend holds %d", n, len(entries))
	}
	out := []string{}
	for _, e := range entries {
		if left := time.Until(e.Expires); left > time.Hour {
			t.Errorf("%s blocked for %v, longer than its verdict", e.Prefix, left)
		}
		out = append(out, e.Prefix.String())
	}
	return out, nil
}

// meter is a backend in memory that counts; created is set until its first
// reading.
type meter struct {
	*enforce.DryRun
	created bool
	ipv4    enforce.Count
}

func (m *meter) Reading() enforce.Reading {
	r := enforce.Reading{New: m.created, IPv4: m.ipv4, PerEntry: true}
	m.created = false
	return r
}

// TestRestoreKeepsTheCounts: the table the boot step makes counts from zero,
// and the node goes on with it. No packet is lost from the counts, and the
// summary shows the gap of the reboot.
func TestRestoreKeepsTheCounts(t *testing.T) {
	f := newRestoreFixture(t)
	f.report(t, "185.0.9.9")
	log := slog.New(slog.DiscardHandler)
	read := func(db *store.DB, m *meter) *tally.Tally {
		t.Helper()
		tl := newTally(m, db, &f.cfg, f.logs)
		if err := tl.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		entries, err := m.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		tl.Read(time.Now(), m.Reading(), entries)
		return tl
	}
	f.stored(t, func(db *store.DB) { // before the reboot
		if err := read(db, &meter{DryRun: enforce.NewDryRun(log), created: true, ipv4: enforce.Count{Packets: 5, Bytes: 300}}).
			Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	backend := &meter{DryRun: enforce.NewDryRun(log), created: true}
	if n, err := restore(context.Background(), &f.cfg, f.logs, Testing{}, backend); n != 1 || err != nil {
		t.Fatalf("restore = %d, %v", n, err)
	}
	backend.ipv4 = enforce.Count{Packets: 7, Bytes: 420} // more than before the reboot
	f.stored(t, func(db *store.DB) {
		tl := read(db, backend)
		s, err := tl.Summarize(time.Now().Add(-24*time.Hour), time.Now())
		if err != nil || s.IPv4.Packets != 12 || s.Blocked != 1 || s.ByReporter[decision.ReportedByPeer] != 1 ||
			len(s.Gaps) != 1 || s.Gaps[0].Reason != tally.GapStopped {
			t.Errorf("summary = %+v, %v; want 5 and 7 packets, the block of a peer and the gap of the reboot", s, err)
		}
		if err := tl.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

// TestRestoreAppliesStoredBlocks: the blocks the node stored come back
// without a network, and nothing the operator protects or allows is among
// them (WP-4114).
func TestRestoreAppliesStoredBlocks(t *testing.T) {
	f := newRestoreFixture(t)
	allowFile := filepath.Join(t.TempDir(), "allow.txt")
	if err := os.WriteFile(allowFile, []byte("185.0.4.4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.cfg.Allowlist.Files = []string{allowFile}
	f.cfg.Allowlist.CIDRs = []string{"185.0.3.0/24"}
	f.report(t,
		"185.0.9.9", "2a01:9::9", // attackers
		"185.0.0.1", "2a01::1", // this server's own
		"185.0.0.2", // the peer named by its DNS name
		"185.0.3.3", // allowlist.cidrs
		"185.0.4.4", // allowlist.files
		"185.0.5.5", // always-allow override
	)
	f.stored(t, func(db *store.DB) {
		for ind, action := range map[string]store.Action{"185.0.5.5": store.ForceAllow, "185.0.6.6": store.ForceBlock} {
			if err := db.SetOverride(store.Override{Indicator: indicator(t, ind), Action: action,
				ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
	})
	got, err := f.restored(t)
	if want := []string{"185.0.6.6/32", "185.0.9.9/32", "2a01:9::9/128"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("restored %v, %v; want %v", got, err, want)
	}
	// It leaves the store to the node that starts next.
	f.stored(t, func(*store.DB) {})
}

// TestRestoreKeepsNamedAllowlist: the hosts and provider sets of the
// allow-list count at boot as the node last knew them, although no name
// resolves yet and the set has been damaged since.
func TestRestoreKeepsNamedAllowlist(t *testing.T) {
	f := newRestoreFixture(t)
	set := filepath.Join(t.TempDir(), "cdn.yaml")
	if err := os.WriteFile(set, []byte("name: CDN\nsource: x\nupdated: 2026-12-24\ncidrs: [185.0.7.0/24]\n...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.cfg.Allowlist.Sets = []string{set}
	f.cfg.Allowlist.Hosts = []config.AllowHost{{Name: "Office", Host: "office.example.org"}}
	f.report(t, "185.0.9.9", "185.0.7.7", "185.0.8.8")

	// The node ran and found both.
	named := sovereignty.NewNamed(f.cfg.Node.StateDir, slog.New(slog.DiscardHandler))
	env := sovereignty.Env{Named: named, InterfaceAddrs: func() ([]netip.Addr, error) { return nil, nil },
		LookupIP: func(context.Context, string, string) ([]netip.Addr, error) { return addrs("185.0.8.8"), nil }}
	if _, err := sovereignty.Build(context.Background(), &f.cfg, env, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	named.Save(f.cfg.Allowlist)
	if err := os.WriteFile(set, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := f.restored(t)
	if want := []string{"185.0.9.9/32"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("restored %v, %v; want %v", got, err, want)
	}
}

// TestRestoreNeedsEveryProtectedAddress: without knowing an address it must
// not block, it blocks nothing.
func TestRestoreNeedsEveryProtectedAddress(t *testing.T) {
	for name, breakIt := range map[string]func(f *restoreFixture){
		"nothing recorded": func(f *restoreFixture) {
			_ = os.Remove(filepath.Join(f.cfg.Node.StateDir, sovereignty.LearnedFile))
		},
		"a peer added since": func(f *restoreFixture) {
			f.cfg.Mesh.Bootstrap = append(f.cfg.Mesh.Bootstrap, "/dns/new.example.org/tcp/4001/p2p/"+restoreFriend)
		},
		"an allow-listed host added since": func(f *restoreFixture) {
			f.cfg.Allowlist.Hosts = []config.AllowHost{{Name: "Office", Host: "office.example.org"}}
		},
		"a provider set never read": func(f *restoreFixture) {
			f.cfg.Allowlist.Sets = []string{"/nonexistent/cdn.yaml"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRestoreFixture(t)
			f.report(t, "185.0.9.9")
			breakIt(f)
			if got, err := f.restored(t); !errors.Is(err, ErrUnknownAddresses) {
				t.Errorf("restored %v, %v; want ErrUnknownAddresses", got, err)
			}
		})
	}
	t.Run("an allow-list file is missing", func(t *testing.T) {
		f := newRestoreFixture(t)
		f.report(t, "185.0.9.9")
		f.cfg.Allowlist.Files = []string{"/nonexistent/allow.txt"}
		if got, err := f.restored(t); err == nil || !strings.Contains(err.Error(), "allow-list") {
			t.Errorf("restored %v, %v; want an allow-list error", got, err)
		}
	})
}

// TestRestoreDoesNothing where there is nothing to restore; it must not
// touch the firewall or the state directory then.
func TestRestoreDoesNothing(t *testing.T) {
	for name, change := range map[string]func(*config.Config){
		"observe mode":   func(c *config.Config) { c.Node.Mode = config.ModeObserve },
		"dryrun backend": func(c *config.Config) { c.Enforce.Backend = config.BackendDryRun },
		"no store yet":   func(*config.Config) {},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Node.StateDir = filepath.Join(t.TempDir(), "state")
			cfg.Node.Mode = config.ModeEnforce
			cfg.Enforce.Backend = config.BackendNFTables
			change(&cfg)
			if n, err := RestoreFirewall(context.Background(), &cfg, logging.New(&syncBuffer{}, slog.LevelWarn), Testing{}); n != 0 || err != nil {
				t.Errorf("RestoreFirewall = %d, %v; want nothing done", n, err)
			}
			if _, err := os.Stat(cfg.Node.StateDir); !os.IsNotExist(err) {
				t.Errorf("the state directory was created: %v", err)
			}
		})
	}
}

// TestRestoreLeavesAnothersStoreAlone: run as root by hand, it must not
// leave files in the store that the node cannot read.
func TestRestoreLeavesAnothersStoreAlone(t *testing.T) {
	dir := t.TempDir()
	if err := checkOwner(dir, os.Geteuid()); err != nil {
		t.Errorf("own store: %v", err)
	}
	if err := checkOwner(dir, os.Geteuid()+1); !errors.Is(err, ErrNotOwner) {
		t.Errorf("another user's store: %v, want ErrNotOwner", err)
	}
}

type trustRecorder struct{ trusted []string }

func (r *trustRecorder) SetTrusted(peerIDs []string, _ store.Agreement) { r.trusted = peerIDs }

// TestReloadTellsTheStoreAndRecordsAddresses: a reload gives newly trusted
// publishers their room in the store and records the protected addresses for
// the next boot; a rejected one does neither.
func TestReloadTellsTheStoreAndRecordsAddresses(t *testing.T) {
	f := newReloadFixture(t)
	rec, learned := &trustRecorder{}, 0
	f.rl.store, f.rl.learned = rec, func(*sovereignty.Allowlist) { learned++ }
	f.next.Trust.Publishers = []config.Publisher{{PeerID: restoreFriend, Name: "friend", Weight: 1}}
	f.err = errors.New("boom")
	if err := f.rl.reload(context.Background()); err == nil || learned != 0 || rec.trusted != nil {
		t.Fatalf("rejected reload: %v, %d recorded, trusted %v", err, learned, rec.trusted)
	}
	f.err = nil
	if err := f.rl.reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if learned != 1 || !slices.Equal(rec.trusted, []string{restoreFriend}) {
		t.Errorf("%d recorded, trusted %v; want 1 and the new publisher", learned, rec.trusted)
	}
}

// TestRestoreRespectsTheEmergencyStop: what keeps the node from blocking
// after a restart keeps its blocks out at boot, too (ADR 0040).
func TestRestoreRespectsTheEmergencyStop(t *testing.T) {
	past, future := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for name, tt := range map[string]struct {
		file, content string
		stopped       bool
	}{
		"stop file":                         {blocking.StopFileName, "", true},
		"stop file that ended":              {blocking.StopFileName, "until: " + past + "\n", false},
		"stop by command":                   {blocking.FileName, `{"stop": {"at": "` + past + `", "origin": "admin-api"}}`, true},
		"stop with a time limit":            {blocking.FileName, `{"stop": {"at": "` + past + `", "origin": "admin-api", "until": "` + future + `"}}`, true},
		"stop whose time limit passed":      {blocking.FileName, `{"stop": {"at": "` + past + `", "origin": "admin-api", "until": "` + past + `"}}`, false},
		"trial, which ends with the reboot": {blocking.FileName, `{"trial": {"at": "` + past + `", "origin": "admin-api", "until": "` + future + `"}}`, true},
		"state that cannot be read":         {blocking.FileName, "{", true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRestoreFixture(t)
			f.report(t, "185.0.9.9")
			path := filepath.Join(f.cfg.Node.StateDir, tt.file)
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := f.restored(t)
			if tt.stopped && !errors.Is(err, ErrStopped) || !tt.stopped && (err != nil || len(got) != 1) {
				t.Errorf("restored %v, %v; want stopped %v", got, err, tt.stopped)
			}
			// The node finds the state as it was and records the change.
			if data, err := os.ReadFile(path); err != nil || string(data) != tt.content { // #nosec G304 -- test file.
				t.Errorf("%s = %q, %v; want it untouched", tt.file, data, err)
			}
		})
	}
}
