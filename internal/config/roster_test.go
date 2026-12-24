package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// peerEntry returns a roster entry of the peer id with further keys.
func peerEntry(id, rest string) string {
	return "  - {peer_id: " + id + ", name: a, weight: 0.5" + rest + "}\n"
}

// writeMain writes a configuration file with the given text that names a
// roster file per content, and returns its path and those of the rosters.
func writeMain(t *testing.T, text string, rosters ...string) (path string, files []string) {
	t.Helper()
	dir := t.TempDir()
	for i, content := range rosters {
		file := filepath.Join(dir, fmt.Sprintf("roster%d.yaml", i))
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	path = filepath.Join(dir, "obie.yaml")
	if err := os.WriteFile(path, []byte(text+"\nroster: {files: ["+strings.Join(files, ", ")+"]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, files
}

// TestEffectiveMergesRosters: the roster files add their peers to
// trust.publishers and their addresses to mesh.bootstrap; the file wins for
// names and weights, addresses add up, and the file's own configuration
// stays as it is written.
func TestEffectiveMergesRosters(t *testing.T) {
	addrA, addrB := "/ip4/192.0.2.1/tcp/4001/p2p/"+peerA, "/dns4/b.example.org/tcp/4001/p2p/"+peerB
	path, files := writeMain(t, "mesh: {bootstrap: ["+addrA+"]}\ntrust: {publishers: [{peer_id: "+peerA+", name: mine, weight: 1}]}",
		"peers:\n"+peerEntry(peerA, ", addresses: [/ip4/192.0.2.1/tcp/4001, /ip4/192.0.2.2/tcp/4001]")+"...\n",
		"# Written by the inventory.\npeers:\n"+peerEntry(peerB, ", addresses: ["+addrB+"]")+"...\n# end\n\n")
	f, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.Effective()
	if want := []Publisher{{PeerID: peerA, Name: "mine", Weight: 1}, {PeerID: peerB, Name: "a", Weight: 0.5}}; !slices.Equal(cfg.Trust.Publishers, want) {
		t.Errorf("publishers = %+v, want %+v", cfg.Trust.Publishers, want)
	}
	if want := []string{addrA, "/ip4/192.0.2.2/tcp/4001/p2p/" + peerA, addrB}; !slices.Equal(cfg.Mesh.Bootstrap, want) {
		t.Errorf("bootstrap = %q, want %q", cfg.Mesh.Bootstrap, want)
	}
	if len(f.Config.Trust.Publishers) != 1 || len(f.Config.Mesh.Bootstrap) != 1 {
		t.Errorf("Effective changed the file's configuration: %+v", f.Config)
	}
	if want := []RosterLoad{{files[0], 1}, {files[1], 1}}; !slices.Equal(f.Rosters(), want) || f.Overruled() != 1 {
		t.Errorf("Rosters = %+v, Overruled = %d; want %+v, 1", f.Rosters(), f.Overruled(), want)
	}
}

func TestEffectiveWithoutRoster(t *testing.T) {
	path, _ := writeMain(t, "node: {mode: enforce}")
	f, err := LoadFile(path)
	if err != nil || f.Effective() != f.Config || len(f.Rosters()) != 0 {
		t.Errorf("LoadFile = %+v, %v; want its configuration unchanged", f, err)
	}
	path, _ = writeMain(t, "", "peers: []\n...\n")
	if f, err := LoadFile(path); err != nil || f.Effective() != f.Config {
		t.Errorf("an empty roster: %+v, %v", f, err)
	}
}

// TestGroups: both kinds of trust entries take a group; a roster's group
// stays when the file gives the peer another weight but no group.
func TestGroups(t *testing.T) {
	roster := "peers:\n" + peerEntry(peerA, ", group: acme") + peerEntry(peerB, ", group: acme") + "...\n"
	path, _ := writeMain(t, "trust: {publishers: [{peer_id: "+peerA+", name: a, weight: 0.9}]}", roster)
	f, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []Publisher{{PeerID: peerA, Name: "a", Weight: 0.9, Group: "acme"}, {PeerID: peerB, Name: "a", Weight: 0.5, Group: "acme"}}
	if got := f.Effective().Trust.Publishers; !slices.Equal(got, want) {
		t.Errorf("publishers = %+v, want %+v", got, want)
	}
	if f.Config.Trust.Publishers[0].Group != "" {
		t.Error("Effective changed the file's configuration")
	}
	path, _ = writeMain(t, "trust: {publishers: [{peer_id: "+peerA+", name: a, weight: 0.5, group: globex}]}", roster)
	if f, err = LoadFile(path); err != nil || f.Effective().Trust.Publishers[0].Group != "globex" || f.Overruled() != 1 {
		t.Errorf("the file's own group: %+v, %v; want it to win", f, err)
	}
	if v, _ := f.Config.Value("trust.publishers"); v.Items[0] != "{peer_id: "+peerA+", name: a, weight: 0.5, group: globex}" {
		t.Errorf("shown as %s", v.Items[0])
	}
	for group, msg := range map[string]string{"' acme'": "blank", "\"ac\\u200bme\"": "printable", strings.Repeat("x", 65): "at most 64"} {
		path, _ = writeMain(t, "", "peers:\n"+peerEntry(peerA, ", group: "+group)+"...\n")
		_, err := LoadFile(path)
		wantProblem(t, err, "peers[0].group", msg)
		path, _ = writeMain(t, "trust: {publishers: [{peer_id: "+peerA+", name: a, weight: 0.5, group: "+group+"}]}")
		_, err = LoadFile(path)
		wantProblem(t, err, "trust.publishers[0].group", msg)
	}
}

// TestRosterRejected: one mistake rejects the roster as a whole and names
// its file.
func TestRosterRejected(t *testing.T) {
	good := peerEntry(peerB, "")
	for _, tt := range []struct{ name, content, path, msg string }{
		{"empty file", "", "(document)", "may be cut off"},
		{"cut off after an entry", "peers:\n" + good, "(document)", "may be cut off"},
		{"cut off in the end marker", "peers:\n" + good + "..", "(document)", "may be cut off"},
		{"only the end marker", "...\n", "(document)", "parse config"},
		{"no peers", "{}\n...\n", "peers", "required key is missing"},
		{"no YAML", "peers: [\n...\n", "(document)", "yaml"},
		{"two documents", "peers: []\n---\npeers: []\n...\n", "(document)", "exactly one YAML document"},
		{"unknown key", "peers:\n" + good + peerEntry(peerA, ", role: hub") + "...\n", "peers[1].role", "unknown key"},
		{"no weight", "peers:\n  - {peer_id: " + peerA + ", name: a}\n...\n", "peers[0].weight", "required key is missing"},
		{"weight too high", "peers:\n  - {peer_id: " + peerA + ", name: a, weight: 2}\n...\n", "peers[0].weight", "between 0 and 1"},
		{"empty name", "peers:\n  - {peer_id: " + peerA + ", name: '', weight: 1}\n...\n", "peers[0].name", "must not be empty"},
		{"invalid peer ID", "peers:\n" + peerEntry("nope", "") + "...\n", "peers[0].peer_id", "invalid peer ID"},
		{"peer listed twice", "peers:\n" + good + good + "...\n", "peers[1].peer_id", "duplicate peer"},
		{"address of another peer", "peers:\n" + peerEntry(peerA, ", addresses: [/ip4/192.0.2.1/tcp/4001/p2p/"+peerB+"]") + "...\n",
			"peers[0].addresses[0]", "another peer's ID"},
		{"address without transport", "peers:\n" + peerEntry(peerA, ", addresses: [/p2p/"+peerA+"]") + "...\n",
			"peers[0].addresses[0]", "transport address"},
		{"invalid address", "peers:\n" + peerEntry(peerA, ", addresses: [192.0.2.1]") + "...\n", "peers[0].addresses[0]", "invalid multiaddr"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path, files := writeMain(t, "", tt.content)
			_, err := LoadFile(path)
			wantProblem(t, err, tt.path, tt.msg)
			if !strings.Contains(err.Error(), files[0]) {
				t.Errorf("the error does not name the roster file: %v", err)
			}
		})
	}
}

func TestRosterDuplicateAcrossFiles(t *testing.T) {
	content := "peers:\n" + peerEntry(peerA, "") + "...\n"
	path, files := writeMain(t, "", content, content)
	_, err := LoadFile(path)
	wantProblem(t, err, "peers[0].peer_id", "already listed as peers[0] of "+files[0])
}

// TestRosterUnreadable: a missing roster file is told apart from a missing
// configuration file, and Load does not need it.
func TestRosterUnreadable(t *testing.T) {
	path, files := writeMain(t, "node: {mode: enforce}", "")
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	_, err := LoadFile(path)
	var rosterErr *RosterError
	if !errors.As(err, &rosterErr) || rosterErr.Path != files[0] || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LoadFile = %v, want a RosterError for %s", err, files[0])
	}
	if cfg, err := Load(path); err != nil || cfg.Node.Mode != ModeEnforce {
		t.Errorf("Load = %+v, %v; want the file alone", cfg, err)
	}
	if _, err := NewFile(&Config{Roster: Roster{Files: files}}); !errors.As(err, &rosterErr) {
		t.Errorf("NewFile = %v, want a RosterError", err)
	}
}

// TestRosterProblemsAreLimited: a program that writes every entry wrong
// does not fill the log.
func TestRosterProblemsAreLimited(t *testing.T) {
	path, _ := writeMain(t, "", "peers:\n"+strings.Repeat(peerEntry("nope", ""), 100)+"...\n")
	_, err := LoadFile(path)
	var invalid *Error
	if !errors.As(err, &invalid) || len(invalid.Problems) != maxRosterProblems+1 ||
		invalid.Problems[maxRosterProblems].Message != "80 more problems" {
		t.Errorf("LoadFile = %v", err)
	}
}

// TestRosterChanges: a changed roster counts as a change of roster.files,
// also when the file name stays; a reload takes the new roster over.
func TestRosterChanges(t *testing.T) {
	path, files := writeMain(t, "", "peers:\n"+peerEntry(peerA, "")+"...\n")
	before, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	same, err := LoadFile(path)
	if err != nil || before.RosterChanged(same) || len(before.ChangedOnReload(same)) != 0 {
		t.Errorf("an unchanged roster: %v, %v", before.ChangedOnReload(same), err)
	}
	if err := os.WriteFile(files[0], []byte("peers:\n"+peerEntry(peerB, "")+"...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	after.Config.Node.Mode, after.Config.Decision.Quorum, after.Config.Log.Level = ModeEnforce, 3, "debug"
	if got, want := before.ChangedOnReload(after), []string{"node.mode", "roster.files", "decision.quorum"}; !slices.Equal(got, want) {
		t.Errorf("ChangedOnReload = %q, want %q", got, want)
	}
	if got, want := before.Changed(after), []string{"node.mode", "roster.files", "decision.quorum", "log.level"}; !slices.Equal(got, want) {
		t.Errorf("Changed = %q, want %q", got, want)
	}
	if got := before.Reload(after).Effective().Trust.Publishers; len(got) != 1 || got[0].PeerID != peerB {
		t.Errorf("after Reload the publishers are %+v", got)
	}
}

// FuzzRoster checks that reading a roster file never panics, and that a
// cut-off copy of an accepted one is never accepted with other peers.
func FuzzRoster(f *testing.F) {
	f.Add([]byte("peers:\n"+peerEntry(peerA, ", addresses: [/ip4/192.0.2.1/tcp/4001]")+"...\n"), 40)
	f.Add([]byte("peers: []\n..."), 9)
	f.Add([]byte("..."), 1)
	f.Fuzz(func(t *testing.T, data []byte, cut int) {
		peers, ps := parseRoster(new(Config), data, "/roster.yaml", map[string]string{})
		if len(ps) > 0 || cut < 0 || cut >= len(data) {
			return
		}
		part, ps := parseRoster(new(Config), data[:cut], "/roster.yaml", map[string]string{})
		if len(ps) == 0 && !reflect.DeepEqual(part, peers) {
			t.Fatalf("%q was accepted with %+v, the whole file with %+v", data[:cut], part, peers)
		}
	})
}
