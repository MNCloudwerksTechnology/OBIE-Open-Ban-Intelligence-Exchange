package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/memory"
	"github.com/MNCloudwerksTechnology/obie/internal/published"
	"github.com/MNCloudwerksTechnology/obie/internal/setup"
)

// Peer IDs of the documentation's examples.
const (
	friendPeerID  = "12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf"
	partnerPeerID = "12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd"
	// colleaguePeerID is another node's.
	colleaguePeerID = "12D3KooWPqtsL3NjMswRrqG8xYAsfMjPgfajfvg9625cc6Y9WmiD"
)

// testSetupEnv is a host with an SSH session from sessionAddr ("" for
// none) that lets the test write anywhere it may.
func testSetupEnv(sessionAddr string) setupEnv {
	return setupEnv{
		session: func() (netip.Addr, bool) {
			if sessionAddr == "" {
				return netip.Addr{}, false
			}
			return netip.MustParseAddr(sessionAddr), true
		},
		checkWritable: setup.CheckWritable,
		group:         "obie-test-no-such-group",
		groupExists:   func(string) bool { return true },
		euid:          func() int { return 1000 },
		userName:      func() string { return "alice" },
		terminal:      func() bool { return true },
		published:     func() []published.Port { return nil },
		memory:        func() config.Size { return 16 << 30 },
	}
}

// runSetupTest runs obied setup with stdin as the operator's input.
func runSetupTest(t *testing.T, env setupEnv, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = runSetupWith(args, strings.NewReader(stdin), &out, &errOut, env)
	return code, out.String(), errOut.String()
}

func configPathIn(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "etc", "obie", "obie.yaml")
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test file.
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestSetupInteractiveMatchesNonInteractive answers every question — with
// a wrong answer to each first — and checks that the flags carrying the
// same answers write the same bytes, a configuration obied accepts.
func TestSetupInteractiveMatchesNonInteractive(t *testing.T) {
	path := configPathIn(t)
	env := testSetupEnv("85.10.0.7")
	input := strings.Join([]string{
		"var/lib/obie", "/var/lib/obie", // 1: relative, then absolute
		"audit.jsonl", "", // 2: relative, then the default
		"obie.friend.example:4001", // 3: not a multiaddr
		"/dns4/obie.friend.example/tcp/4001/p2p/" + friendPeerID, "friend", "2", "1",
		"/dns4/obie.friend.example/tcp/4002/p2p/" + friendPeerID, // the same peer again
		"/ip4/198.51.100.20/tcp/4001/p2p/" + partnerPeerID, "", "",
		"",                // done with the peers
		"maybe", "n", "y", // 4: enforce, confirmed
		"198.51.100.7/24", "85.10.0.7 198.51.100.0/24", // 5: host bits, then two entries
		"", // write
	}, "\n") + "\n"
	code, stdout, stderr := runSetupTest(t, env, input, "--config", path)
	if code != ExitOK {
		t.Fatalf("interactive setup: exit code %d\n%s\n%s", code, stdout, stderr)
	}
	for _, want := range []string{
		"1/5  Where should the node keep its state?", "2/5  Where should the node write its audit log?",
		"3/5  Which peers should this node connect to?", "4/5  Should the node start in observe mode?",
		"5/5  Which addresses must never be blocked?",
		"State directory [/var/lib/obie]: ", "Audit log [/var/log/obie/audit.jsonl]: ",
		"is not an absolute path", "is not an absolute file path", "is not a peer address",
		"is not a trust weight", "is already listed", "Please answer y or n.", "has host bits set",
		"Your SSH session comes from 85.10.0.7, which is not protected yet.",
		"Addresses or networks, separated by spaces, or none [85.10.0.7/32]: ",
		"Start in enforce mode anyway? [y/N]: ",
		"friend (trust 1) /dns4/obie.friend.example/tcp/4001/p2p/" + friendPeerID,
		"Write " + path + "? [Y/n]: ", "Wrote " + path + ".",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("interactive output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "LOCKOUT RISK") {
		t.Errorf("the protected session gets a lockout warning:\n%s", stdout)
	}
	interactive := readText(t, path)
	if code, _, stderr := runObied(t, "--config", path, "--check-config"); code != ExitOK {
		t.Fatalf("obied --check-config rejects the written file: %s\n%s", stderr, interactive)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runSetupTest(t, env, "", "--config", path, "--non-interactive",
		"--state-dir", "/var/lib/obie", "--mode", "enforce",
		"--peer", "/dns4/obie.friend.example/tcp/4001/p2p/"+friendPeerID+",name=friend,weight=1",
		"--peer", "/ip4/198.51.100.20/tcp/4001/p2p/"+partnerPeerID,
		"--allow", "85.10.0.7", "--allow", "198.51.100.0/24")
	if code != ExitOK {
		t.Fatalf("non-interactive setup: exit code %d\n%s\n%s", code, stdout, stderr)
	}
	if got := readText(t, path); got != interactive {
		t.Errorf("the same answers wrote different files:\ninteractive:\n%s\nnon-interactive:\n%s", interactive, got)
	}
}

// TestSetupEnterTakesSafeDefaults checks that pressing Enter everywhere
// writes an observe-mode node that protects the SSH session, and that the
// next steps follow.
func TestSetupEnterTakesSafeDefaults(t *testing.T) {
	path := configPathIn(t)
	code, stdout, stderr := runSetupTest(t, testSetupEnv("85.10.0.7"), strings.Repeat("\n", 7), "--config", path)
	if code != ExitOK {
		t.Fatalf("exit code %d\n%s\n%s", code, stdout, stderr)
	}
	written := readText(t, path)
	for _, want := range []string{"  mode: observe\n", "  state_dir: \"/var/lib/obie\"\n", "  path: \"/var/log/obie/audit.jsonl\"\n",
		"  bootstrap: []\n", "    - \"85.10.0.7/32\"\n"} {
		if !strings.Contains(written, want) {
			t.Errorf("written file lacks %q:\n%s", want, written)
		}
	}
	assertNextSteps(t, stdout, path)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != setup.FileMode {
		t.Errorf("file mode = %v, %v; want %04o", info.Mode(), err, setup.FileMode)
	}
}

// TestSetupProposesPublishedPorts: on a server whose containers publish
// ports the assistant proposes to protect them, says why, and takes no for
// an answer; without questions it protects them unless told otherwise.
func TestSetupProposesPublishedPorts(t *testing.T) {
	web := []published.Port{{Protocol: "tcp", Port: "80"}}
	const forward = "  nftables:\n"
	tests := []struct {
		name  string
		ports []published.Port
		stdin string
		args  []string
		// forward is enforce.nftables.forward in the file written.
		forward bool
		out     []string
		silent  bool // nothing about containers is said
	}{
		{name: "proposed", ports: web, stdin: strings.Repeat("\n", 7), forward: true,
			out: []string{"It asks 6 questions.", "6/6  Should blocks cover the ports of your containers too?",
				"Containers publish 80/tcp on this server.", "enforce.nftables.forward", "Protect the published ports too? [Y/n]: ",
				"Published ports: protected too"}},
		{name: "declined", ports: web, stdin: strings.Repeat("\n", 5) + "n\n\n",
			out: []string{"Published ports: not protected: blocked addresses still reach them"}},
		{name: "nothing published", stdin: strings.Repeat("\n", 6), out: []string{"It asks 5 questions."}, silent: true},
		{name: "without questions", ports: web, args: []string{"--non-interactive", "--mode", "enforce"}, forward: true,
			out: []string{"Containers publish 80/tcp on this server.", "enforce.nftables.forward", "--protect-published no"}},
		{name: "without questions, no", ports: web, args: []string{"--non-interactive", "--protect-published", "no"}, silent: true},
		{name: "without questions, yes", args: []string{"--non-interactive", "--protect-published", "yes"}, forward: true, silent: true},
		{name: "without questions, nothing published", args: []string{"--non-interactive"}, silent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := configPathIn(t)
			env := testSetupEnv("")
			env.published = func() []published.Port { return tt.ports }
			code, stdout, stderr := runSetupTest(t, env, tt.stdin, append([]string{"--config", path}, tt.args...)...)
			if code != ExitOK {
				t.Fatalf("exit code %d\n%s\n%s", code, stdout, stderr)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Enforce.NFTables.Forward != tt.forward || strings.Contains(readText(t, path), forward) != tt.forward {
				t.Errorf("enforce.nftables.forward = %v, want %v:\n%s", cfg.Enforce.NFTables.Forward, tt.forward, readText(t, path))
			}
			for _, want := range tt.out {
				if !strings.Contains(stdout, want) {
					t.Errorf("output lacks %q:\n%s", want, stdout)
				}
			}
			if tt.silent && strings.Contains(strings.ToLower(stdout), "containers") {
				t.Errorf("output mentions containers:\n%s", stdout)
			}
		})
	}
	code, _, stderr := runSetupTest(t, testSetupEnv(""), "", "--config", configPathIn(t), "--non-interactive", "--protect-published", "maybe")
	if code != ExitUsage || !strings.Contains(stderr, `--protect-published: "maybe" is not an answer`) {
		t.Errorf("exit code %d, stderr %q", code, stderr)
	}
}

// assertNextSteps checks the steps after a successful setup of the file at
// path: start the service, run the self-check of that file, open the
// tutorial.
func assertNextSteps(t *testing.T, stdout, path string) {
	t.Helper()
	i := strings.Index(stdout, "Next steps:")
	if i < 0 {
		t.Fatalf("no next steps:\n%s", stdout)
	}
	rest := stdout[i:]
	start := strings.Index(rest, "sudo systemctl enable --now obied")
	check := strings.Index(rest, "sudo obied self-check"+config.PathFlag(path)+"\n")
	tutorial := strings.Index(rest, TutorialURL)
	if start < 0 || check < start || tutorial < check {
		t.Errorf("next steps are not start, self-check, tutorial:\n%s", rest)
	}
}

// TestNextSteps checks that the next steps select the file written: the
// self-check checks it, and the shipped service, which reads the default
// file, is changed before it starts.
func TestNextSteps(t *testing.T) {
	steps := nextSteps(config.DefaultPath)
	if strings.Contains(steps, "systemctl edit") || !strings.Contains(steps, "       sudo obied self-check\n") {
		t.Errorf("next steps for the default file:\n%s", steps)
	}
	steps = nextSteps("/srv/obie.yaml")
	edit := strings.Index(steps, "The shipped\n     service reads /etc/obie/obie.yaml, so first set both --config in it")
	start := strings.Index(steps, "sudo systemctl edit --full obied\n       sudo systemctl enable --now obied")
	if edit < 0 || start < edit || !strings.Contains(steps, "       sudo obied self-check --config /srv/obie.yaml\n") {
		t.Errorf("next steps for another file:\n%s", steps)
	}
}

// TestSetupNeverReplacesWithoutAsking checks the final question when a
// configuration exists: No by default for a file of the operator's own,
// Yes for the unchanged example; a replaced file is kept as a backup.
func TestSetupNeverReplacesWithoutAsking(t *testing.T) {
	path := configPathIn(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	const own = "node:\n  mode: enforce\n"
	if err := os.WriteFile(path, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	env := testSetupEnv("")
	answers := strings.Repeat("\n", 5) // state, audit, peers done, observe, allow

	code, stdout, _ := runSetupTest(t, env, answers+"\n", "--config", path)
	if code != ExitOK || !strings.Contains(stdout, "exists already (with settings of your own)") ||
		!strings.Contains(stdout, "? The old file is kept as a backup. [y/N]: ") || !strings.Contains(stdout, "Nothing was written.") {
		t.Errorf("declined replacement: exit code %d\n%s", code, stdout)
	}
	if got := readText(t, path); got != own {
		t.Fatalf("the configuration was replaced without consent:\n%s", got)
	}

	code, stdout, stderr := runSetupTest(t, env, answers+"y\n", "--config", path)
	if code != ExitOK {
		t.Fatalf("accepted replacement: exit code %d\n%s\n%s", code, stdout, stderr)
	}
	if got := readText(t, path+".bak"); got != own || !strings.Contains(stdout, "The previous file is kept as "+path+".bak.") {
		t.Errorf("backup holds %q; output:\n%s", got, stdout)
	}

	// The unchanged example is offered for replacement by default.
	if err := os.WriteFile(path+".example", []byte(readText(t, path)), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ = runSetupTest(t, env, answers+"\n", "--config", path)
	if code != ExitOK || !strings.Contains(stdout, "(the unchanged example that install.sh installed)") ||
		!strings.Contains(stdout, "kept as a backup. [Y/n]: ") || !strings.Contains(stdout, "kept as "+path+".bak.1.") {
		t.Errorf("unchanged example: exit code %d\n%s", code, stdout)
	}
}

// ownConfig is a configuration with a value of its own for what the
// assistant asks about and for much of what it does not.
const ownConfig = `# my notes
node:
  state_dir: /srv/obie
  mode: enforce
  shutdown_timeout: 20s
admin:
  socket_group: "1000"
mesh:
  listen: [/ip4/0.0.0.0/tcp/4001]
  bootstrap:
    - /dns4/obie.friend.example/tcp/4001/p2p/` + friendPeerID + `
    - /ip4/198.51.100.20/tcp/4001/p2p/` + partnerPeerID + `
    - /dns4/obie.friend.example/udp/4001/quic-v1/p2p/` + friendPeerID + `
  membership: closed
  rate_limit:
    publisher:
      events_per_second: 2.5
      burst: 20
    peer: {burst: 300}
store:
  ended_retention: 60d
trust:
  publishers:
    - {peer_id: ` + friendPeerID + `, name: "friend: one", weight: 0.9}
    - {peer_id: ` + colleaguePeerID + `, name: colleague, weight: 1}
  local_weight: 0.5
decision:
  quorum: 3
  local_autoblock: false
allowlist:
  cidrs: [198.51.100.0/24, 2001:db8:1::/48]
  files: [%s]
enforce:
  backend: nftables
  max_entries: 5000
  nftables:
    teardown_on_stop: true
metrics:
  listen: 127.0.0.1:9999
console:
  enabled: true
audit:
  path: /srv/log/audit.jsonl
log:
  level: debug
`

// writeOwnConfig writes ownConfig, with an allow-list file that protects
// 85.10.0.0/24, and returns the paths of both.
func writeOwnConfig(t *testing.T) (path, allowFile string) {
	t.Helper()
	path = configPathIn(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	allowFile = filepath.Join(filepath.Dir(path), "allow.txt")
	if err := os.WriteFile(allowFile, []byte("85.10.0.0/24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, fmt.Appendf(nil, ownConfig, allowFile), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, allowFile
}

func loadConfig(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestSetupKeepsAnExistingConfiguration: pressing Enter at every question
// and agreeing to replace the file changes no setting, whether the assistant
// asks about it or not; a second time neither.
func TestSetupKeepsAnExistingConfiguration(t *testing.T) {
	path, _ := writeOwnConfig(t)
	want := loadConfig(t, path)
	var first string
	for run := range 2 {
		// State, audit, keep the peers, no more peers, not observe, allow, replace.
		code, stdout, stderr := runSetupTest(t, testSetupEnv("85.10.0.7"), strings.Repeat("\n", 6)+"y\n", "--config", path)
		if code != ExitOK {
			t.Fatalf("run %d: exit code %d\n%s\n%s", run, code, stdout, stderr)
		}
		if changed := config.Changed(want, loadConfig(t, path)); run == 0 && !slices.Equal(changed, []string{"mesh.bootstrap"}) {
			// The addresses of a peer come together; none is lost.
			t.Errorf("changed settings: %q\n%s", changed, readText(t, path))
		}
		if got, had := slices.Sorted(slices.Values(loadConfig(t, path).Mesh.Bootstrap)), slices.Sorted(slices.Values(want.Mesh.Bootstrap)); !slices.Equal(got, had) {
			t.Errorf("run %d: mesh.bootstrap = %q, want %q", run, got, had)
		}
		for _, text := range []string{
			"Each suggestion in [brackets] is what the file sets now", "comments are not",
			"State directory [/srv/obie]: ", "Audit log [/srv/log/audit.jsonl]: ",
			"friend: one (trust 0.9) /dns4/obie.friend.example/tcp/4001/p2p/" + friendPeerID + " /dns4/obie.friend.example/udp/",
			partnerPeerID + " (not trusted) /ip4/198.51.100.20/", "colleague (trust 1) " + colleaguePeerID + ", without an address",
			"Keep them? [Y/n]: ", "Start in observe mode? [y/N]: ", "Your SSH session comes from 85.10.0.7, which is protected already.",
			"or none [198.51.100.0/24 2001:db8:1::/48]: ", "Kept as well:    node.shutdown_timeout admin.socket_group mesh.listen ",
		} {
			if !strings.Contains(stdout, text) {
				t.Errorf("run %d: output lacks %q:\n%s", run, text, stdout)
			}
		}
		if strings.Contains(stdout, "Changes the present file") || strings.Contains(stdout, "LOCKOUT RISK") || strings.Contains(stdout, "enforce mode anyway") {
			t.Errorf("run %d: something changes:\n%s", run, stdout)
		}
		if run == 0 {
			first = readText(t, path)
		} else if again := readText(t, path); again != first {
			t.Errorf("the second run wrote another file:\n%s\nthan the first:\n%s", again, first)
		}
	}
}

// TestSetupAddsAPeer runs the assistant twice, each time as the tutorial has
// it: Enter everywhere, except for the peer and the replacement.
func TestSetupAddsAPeer(t *testing.T) {
	path := configPathIn(t)
	env := testSetupEnv("85.10.0.7")
	friend, partner := "/dns4/obie.friend.example/tcp/4001/p2p/"+friendPeerID, "/ip4/198.51.100.20/tcp/4001/p2p/"+partnerPeerID
	for _, answers := range [][]string{
		{"", "", friend, "friend", "", "", "", "85.10.0.7 192.0.2.0/24", ""},
		{"", "", "", partner, "partner", "0.5", "", "", "", "y"},
	} {
		if code, stdout, stderr := runSetupTest(t, env, strings.Join(answers, "\n")+"\n", "--config", path); code != ExitOK {
			t.Fatalf("exit code %d\n%s\n%s", code, stdout, stderr)
		}
	}
	cfg := loadConfig(t, path)
	if !slices.Equal(cfg.Mesh.Bootstrap, []string{friend, partner}) {
		t.Errorf("mesh.bootstrap = %q", cfg.Mesh.Bootstrap)
	}
	if want := []config.Publisher{{PeerID: friendPeerID, Name: "friend", Weight: 0.8}, {PeerID: partnerPeerID, Name: "partner", Weight: 0.5}}; !slices.Equal(cfg.Trust.Publishers, want) {
		t.Errorf("trust.publishers = %+v", cfg.Trust.Publishers)
	}
	if !slices.Equal(cfg.Allowlist.CIDRs, []string{"85.10.0.7/32", "192.0.2.0/24"}) {
		t.Errorf("allowlist.cidrs = %q", cfg.Allowlist.CIDRs)
	}

	// The peer moved: its name and weight are the suggestions, and the new
	// address takes the place of the old one.
	moved := "/ip4/198.51.100.21/tcp/4001/p2p/" + partnerPeerID
	code, stdout, stderr := runSetupTest(t, env, strings.Join([]string{"", "", "", moved, "", "", "", "", "", "y"}, "\n")+"\n", "--config", path)
	if code != ExitOK || !strings.Contains(stdout, "knows that peer already; the address replaces "+partner) ||
		!strings.Contains(stdout, "Name of this peer [partner]: ") || !strings.Contains(stdout, "Trust weight [0.5]: ") ||
		!strings.Contains(stdout, "Changes the present file:\n                   mesh.bootstrap: without "+partner) {
		t.Errorf("moved peer: exit code %d\n%s\n%s", code, stdout, stderr)
	}
	if cfg = loadConfig(t, path); !slices.Equal(cfg.Mesh.Bootstrap, []string{friend, moved}) || len(cfg.Trust.Publishers) != 2 {
		t.Errorf("after the move: %q, %+v", cfg.Mesh.Bootstrap, cfg.Trust.Publishers)
	}
}

// TestSetupNamesWhatAnAnswerTakesAway: answers that differ from the file
// take effect, but not unnoticed.
func TestSetupNamesWhatAnAnswerTakesAway(t *testing.T) {
	path, _ := writeOwnConfig(t)
	own := readText(t, path)
	// Remove the peers, observe, and an allow-list without the old networks:
	// first kept after the question, then removed.
	for remove, cidrs := range map[string][]string{
		"":  {"198.51.100.0/24", "2001:db8:1::/48", "192.0.2.0/24"},
		"y": {"192.0.2.0/24"},
	} {
		if err := os.WriteFile(path, []byte(own), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runSetupTest(t, testSetupEnv(""), strings.Join([]string{"", "none", "n", "", "y", "192.0.2.0/24", remove, "y"}, "\n")+"\n", "--config", path)
		if code != ExitOK {
			t.Fatalf("exit code %d\n%s\n%s", code, stdout, stderr)
		}
		cfg := loadConfig(t, path)
		if cfg.Node.Mode != config.ModeObserve || cfg.Audit.Path != "" || len(cfg.Mesh.Bootstrap)+len(cfg.Trust.Publishers) != 0 ||
			!slices.Equal(cfg.Allowlist.CIDRs, cidrs) || cfg.Enforce.Backend != config.BackendNFTables {
			t.Errorf("remove %q: %+v", remove, cfg)
		}
		for _, want := range []string{"Your answer leaves out 198.51.100.0/24 2001:db8:1::/48, which the file protects now. Remove it? [y/N]: ",
			"node.mode: enforce becomes observe", "mesh.bootstrap: without /ip4/198.51.100.20/", "trust.publishers: without {peer_id: " + colleaguePeerID,
			`audit.path: /srv/log/audit.jsonl becomes ""`} {
			if !strings.Contains(stdout, want) {
				t.Errorf("remove %q: output lacks %q:\n%s", remove, want, stdout)
			}
		}
		if strings.Contains(stdout, "allowlist.cidrs: without 198.51.100.0/24") != (remove == "y") {
			t.Errorf("remove %q: wrong losses:\n%s", remove, stdout)
		}
	}
}

// TestSetupKeepsTheBackendAndForwarding: a node that enforces with the
// dryrun backend goes on doing so, and enforce.nftables.forward stays as the
// file has it. In observe mode only a backend the file names is kept: the
// default would block nothing after the switch to enforce mode.
func TestSetupKeepsTheBackendAndForwarding(t *testing.T) {
	web := []published.Port{{Protocol: "tcp", Port: "80"}}
	for _, tt := range []struct {
		name, file string
		ports      []published.Port
		stdin      string
		want       config.Enforce // Backend and NFTables only
	}{
		{"dryrun", "node:\n  mode: enforce\n", nil, "", config.Enforce{Backend: config.BackendDryRun}},
		{"observing, dryrun chosen", "enforce:\n  backend: dryrun\n  max_entries: 5000\n", nil, "", config.Enforce{Backend: config.BackendDryRun}},
		{"observing, no backend named", "enforce:\n  max_entries: 5000\n", nil, "", config.Enforce{Backend: config.BackendNFTables}},
		{"forwarding without ports now", "enforce:\n  backend: nftables\n  nftables:\n    forward: true\n", nil, "",
			config.Enforce{Backend: config.BackendNFTables, NFTables: config.NFTables{Forward: true}}},
		{"forwarding declined before", "enforce:\n  backend: nftables\n  nftables:\n    forward: false\n", web, "\n",
			config.Enforce{Backend: config.BackendNFTables}},
		{"forwarding not decided yet", "node:\n  mode: enforce\n", web, "\n",
			config.Enforce{Backend: config.BackendNFTables, NFTables: config.NFTables{Forward: true}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := configPathIn(t)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tt.file), 0o600); err != nil {
				t.Fatal(err)
			}
			env := testSetupEnv("")
			env.published = func() []published.Port { return tt.ports }
			code, stdout, stderr := runSetupTest(t, env, strings.Repeat("\n", 5)+tt.stdin+"y\n", "--config", path)
			if code != ExitOK {
				t.Fatalf("exit code %d\n%s\n%s", code, stdout, stderr)
			}
			if cfg := loadConfig(t, path); cfg.Enforce.Backend != tt.want.Backend || cfg.Enforce.NFTables != tt.want.NFTables {
				t.Errorf("enforce = %+v, want %+v\n%s", cfg.Enforce, tt.want, readText(t, path))
			}
		})
	}
}

// TestSetupReplacesAnInvalidConfiguration: the settings of a file the node
// refuses are not suggested, and the assistant says so.
func TestSetupReplacesAnInvalidConfiguration(t *testing.T) {
	path := configPathIn(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("node:\n  mode: enforced\n  state_dir: /srv/obie\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runSetupTest(t, testSetupEnv(""), strings.Repeat("\n", 6), "--config", path)
	if code != ExitOK || !strings.Contains(stdout, "It cannot be used as it is, so none of its settings are suggested or kept:\n  invalid configuration:\n    node.mode") ||
		!strings.Contains(stdout, "State directory [/var/lib/obie]: ") || !strings.Contains(stdout, "[y/N]: Nothing was written.") {
		t.Errorf("exit code %d\n%s", code, stdout)
	}
	code, _, stderr := runSetupTest(t, testSetupEnv(""), "", "--config", path, "--non-interactive")
	if code != ExitFailure || !strings.Contains(stderr, "what it sets now cannot be listed, because it cannot be used: invalid configuration: node.mode") {
		t.Errorf("without questions: exit code %d\n%s", code, stderr)
	}
}

// TestSetupNonInteractiveNamesLosses: without questions the flags alone make
// the file, so the assistant names what the present one loses, before it
// refuses or replaces it.
func TestSetupNonInteractiveNamesLosses(t *testing.T) {
	path, allowFile := writeOwnConfig(t)
	args := []string{"--config", path, "--non-interactive", "--allow", "198.51.100.0/24"}
	losses := []string{"node.mode: enforce becomes observe", "mesh.bootstrap: without /ip4/198.51.100.20/", "decision.quorum: 3 becomes 2",
		"allowlist.cidrs: without 2001:db8:1::/48", "allowlist.files: without " + allowFile, "metrics.listen: 127.0.0.1:9999 becomes 127.0.0.1:9464"}
	code, stdout, stderr := runSetupTest(t, testSetupEnv(""), "", args...)
	if code != ExitFailure || stdout != "" || !strings.Contains(stderr, "to keep these settings, run obied setup in a terminal") {
		t.Errorf("without --force: exit code %d\n%s\n%s", code, stdout, stderr)
	}
	forced, out, errOut := runSetupTest(t, testSetupEnv(""), "", append(args, "--force")...)
	if forced != ExitOK {
		t.Errorf("with --force: exit code %d\n%s", forced, errOut)
	}
	for _, want := range losses {
		if !strings.Contains(stderr, "\n  "+want) || !strings.Contains(out, "\n  "+want) || strings.Index(out, want) > strings.Index(out, "Wrote ") {
			t.Errorf("%q is not named:\n%s\n%s", want, stderr, out)
		}
	}
	if strings.Contains(stderr+out, "without 198.51.100.0/24") {
		t.Errorf("a kept network is named:\n%s", stderr)
	}
}

func TestSetupNonInteractiveNeedsForce(t *testing.T) {
	path := configPathIn(t)
	env := testSetupEnv("")
	if code, _, stderr := runSetupTest(t, env, "", "--config", path, "--non-interactive"); code != ExitOK {
		t.Fatalf("first run: exit code %d: %s", code, stderr)
	}
	first := readText(t, path)
	code, _, stderr := runSetupTest(t, env, "", "--config", path, "--non-interactive", "--mode", "enforce")
	if code != ExitFailure || !strings.Contains(stderr, "exists already") || !strings.Contains(stderr, "Next: to replace it, add --force") {
		t.Errorf("second run without --force: exit code %d: %s", code, stderr)
	}
	if readText(t, path) != first {
		t.Fatal("the configuration was replaced without --force")
	}
	code, stdout, stderr := runSetupTest(t, env, "", "--config", path, "--non-interactive", "--mode", "enforce", "--force")
	if code != ExitOK || readText(t, path+".bak") != first || !strings.Contains(readText(t, path), "mode: enforce") {
		t.Errorf("run with --force: exit code %d\n%s\n%s", code, stdout, stderr)
	}
	assertNextSteps(t, stdout, path)
}

// TestSetupWithoutPermission checks that the assistant says it needs root
// before it asks anything.
func TestSetupWithoutPermission(t *testing.T) {
	env := testSetupEnv("")
	env.checkWritable = func(string) error {
		return &fs.PathError{Op: "write", Path: "/etc/obie", Err: syscall.EACCES}
	}
	for path, want := range map[string][]string{
		"/etc/obie/obie.yaml": {"cannot write /etc/obie/obie.yaml as user alice: permission denied", "run it as root: sudo obied setup\n"},
		"/srv/obie.yaml":      {"cannot write /srv/obie.yaml as user alice", "run it as root: sudo obied setup --config /srv/obie.yaml\n"},
	} {
		code, stdout, stderr := runSetupTest(t, env, "\n\n\n\n\n\n", "--config", path)
		if code != ExitFailure || stdout != "" {
			t.Errorf("%s: exit code %d, stdout %q", path, code, stdout)
		}
		for _, w := range want {
			if !strings.Contains(stderr, w) {
				t.Errorf("stderr lacks %q: %s", w, stderr)
			}
		}
	}
}

// TestSetupAsRootWithoutPermission checks that root, who cannot write the
// file either (on a read-only file system), is not told to run it as root.
func TestSetupAsRootWithoutPermission(t *testing.T) {
	env := testSetupEnv("")
	env.euid = func() int { return 0 }
	env.userName = func() string { return "root" }
	env.checkWritable = func(string) error {
		return &fs.PathError{Op: "write", Path: "/etc/obie", Err: syscall.EROFS}
	}
	code, stdout, stderr := runSetupTest(t, env, "", "--config", "/etc/obie/obie.yaml")
	if code != ExitFailure || stdout != "" || strings.Contains(stderr, "as root") ||
		!strings.Contains(stderr, "cannot write /etc/obie/obie.yaml as user root: read-only file system") ||
		!strings.Contains(stderr, "Next: choose a place it can write: --config <file>") {
		t.Errorf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// TestSetupRefusesAPathBeforeAsking checks that a configuration path the
// file cannot be written to fails before the first question.
func TestSetupRefusesAPathBeforeAsking(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "managed.yaml")
	if err := os.WriteFile(target, []byte("node: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "obie.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		link:                            "is not a regular file (a symbolic link?)",
		filepath.Join(dir, "a\nb.yaml"): "holds a line break",
	} {
		code, stdout, stderr := runSetupTest(t, testSetupEnv(""), "\n\n\n\n\n\n", "--config", path)
		if code != ExitFailure || stdout != "" || !strings.Contains(stderr, want) {
			t.Errorf("%q: exit code %d, stdout %q, stderr %q; want %q", path, code, stdout, stderr, want)
		}
	}
	if got := readText(t, target); got != "node: {}\n" {
		t.Errorf("the file behind the link holds %q", got)
	}
}

func TestSetupInputEnds(t *testing.T) {
	path := configPathIn(t)
	code, _, stderr := runSetupTest(t, testSetupEnv(""), "\n\n", "--config", path)
	if code != ExitFailure || !strings.Contains(stderr, "the input ended before every question was answered; nothing was written") ||
		!strings.Contains(stderr, "--non-interactive") {
		t.Errorf("exit code %d: %s", code, stderr)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a file was written")
	}
}

func TestSetupUsageErrors(t *testing.T) {
	path := configPathIn(t)
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"--peer", "/ip4/198.51.100.20/tcp/4001/p2p/" + partnerPeerID}, "--peer answers a question up front and needs --non-interactive"},
		{[]string{"--force"}, "--force answers a question up front"},
		{[]string{"--non-interactive", "--mode", "block"}, "--mode: \"block\" is not a mode"},
		{[]string{"--non-interactive", "--peer", "/ip4/198.51.100.20/tcp/4001"}, "--peer: "},
		{[]string{"--non-interactive", "--allow", "example.org"}, "--allow: "},
		{[]string{"--non-interactive", "--state-dir", "obie"}, "--state-dir: "},
		{[]string{"--non-interactive", "--audit-log", "log"}, "--audit-log: "},
		{[]string{"--non-interactive", "--peer", "/ip4/198.51.100.20/tcp/4001/p2p/" + partnerPeerID,
			"--peer", "/ip4/198.51.100.21/tcp/4001/p2p/" + partnerPeerID}, "peer already added"},
		{[]string{"surplus"}, "unexpected argument"},
	}
	for _, tt := range tests {
		code, _, stderr := runSetupTest(t, testSetupEnv(""), "", append([]string{"--config", path}, tt.args...)...)
		if code != ExitUsage || !strings.Contains(stderr, tt.want) {
			t.Errorf("%v: exit code %d, stderr %q; want %q", tt.args, code, stderr, tt.want)
		}
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a usage error wrote a file")
	}
}

// TestSetupLockoutWarning checks the banner for a session the written
// configuration leaves unprotected, and the notes for paths the service
// cannot write and for a missing group.
func TestSetupLockoutWarning(t *testing.T) {
	path := configPathIn(t)
	env := testSetupEnv("85.10.0.7")
	env.groupExists = func(string) bool { return false }
	code, stdout, stderr := runSetupTest(t, env, "", "--config", path, "--non-interactive", "--mode", "enforce",
		"--state-dir", "/srv/obie")
	if code != ExitOK {
		t.Fatalf("exit code %d: %s", code, stderr)
	}
	for _, want := range []string{"LOCKOUT RISK: your SSH session comes from 85.10.0.7", "enforce mode: this can happen at any moment",
		"ReadWritePaths=/srv/obie", "The group obie-test-no-such-group does not exist"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
	if code, stdout, _ = runSetupTest(t, testSetupEnv("85.10.0.7"), "", "--config", path, "--non-interactive", "--force",
		"--allow", "85.10.0.0/24"); code != ExitOK || strings.Contains(stdout, "LOCKOUT RISK") {
		t.Errorf("protected session: exit code %d\n%s", code, stdout)
	}
}

func TestSetupHelp(t *testing.T) {
	code, stdout, _ := runSetupTest(t, testSetupEnv(""), "", "--help")
	if code != ExitOK || !strings.Contains(stdout, "obied setup --non-interactive") || !strings.Contains(stdout, "--peer address[,name=NAME][,weight=0..1]") {
		t.Errorf("exit code %d:\n%s", code, stdout)
	}
	if code, stdout, _ := runObied(t, "--help"); code != ExitOK || !strings.Contains(stdout, "  setup ") {
		t.Errorf("obied --help does not list setup:\n%s", stdout)
	}
}

// TestSetupAsksOnlyOnATerminal checks that the assistant asks nothing when
// its input or output is not a terminal, so that no question ends up in a
// pipe, and that --non-interactive still works there.
func TestSetupAsksOnlyOnATerminal(t *testing.T) {
	env := testSetupEnv("")
	env.terminal = func() bool { return false }
	path := filepath.Join(t.TempDir(), "obie.yaml")
	code, stdout, stderr := runSetupTest(t, env, "\n\n\n\n\n\n", "--config", path)
	if code != ExitUsage || stdout != "" ||
		!strings.HasPrefix(stderr, "obied setup: obied setup asks questions, but its input or output is not a terminal\n") ||
		!strings.Contains(stderr, "Next: run it in a terminal: sudo obied setup --config "+path+"\n") ||
		!strings.Contains(stderr, "Next: or give the answers as flags with --non-interactive") {
		t.Errorf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a file was written: %v", err)
	}
	if code, _, stderr := runSetupTest(t, env, "", "--config", path, "--non-interactive"); code != ExitOK {
		t.Errorf("--non-interactive: exit code %d, stderr %q", code, stderr)
	}
}

// TestSetupProposesMemoryLimits: on servers too small for the default
// limits the assistant proposes some that keep the node within its share
// of the memory, and leaves the others alone.
func TestSetupProposesMemoryLimits(t *testing.T) {
	const oneGB, twoGB = 967 * config.MiB, 1968 * config.MiB
	tests := []struct {
		name     string
		total    config.Size
		stdin    string
		args     []string
		limit    config.Size // 0: the defaults
		verdicts int
		out      []string
	}{
		{name: "1 GB", total: oneGB, stdin: strings.Repeat("\n", 7), limit: 290 * config.MiB, verdicts: 26_000,
			out: []string{"It asks 6 questions.", "6/6  Should OBIE stay within 290MiB of memory?", "Limit the memory? [Y/n]: ",
				"Memory limit:    290MiB (26000 verdicts, 26000 blocks)"}},
		{name: "2 GB", total: twoGB, stdin: strings.Repeat("\n", 7), limit: 590 * config.MiB, verdicts: 124_000},
		{name: "declined", total: oneGB, stdin: strings.Repeat("\n", 5) + "n\n\n", verdicts: 1_000_000},
		{name: "large", total: 16 << 30, stdin: strings.Repeat("\n", 6), verdicts: 1_000_000, out: []string{"It asks 5 questions."}},
		{name: "without questions", total: oneGB, args: []string{"--non-interactive"}, limit: 290 * config.MiB, verdicts: 26_000,
			out: []string{"This server has 967MiB of memory", "within 290MiB: at most 26000 verdicts and 26000 blocks", "--memory-limit"}},
		{name: "without questions, none", total: oneGB, args: []string{"--non-interactive", "--memory-limit", "none"}, verdicts: 1_000_000},
		{name: "without questions, a size", total: 16 << 30, args: []string{"--non-interactive", "--memory-limit", "1GiB"}, limit: 1024 * config.MiB, verdicts: 266_000},
		{name: "unknown memory", args: []string{"--non-interactive"}, verdicts: 1_000_000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := testSetupEnv("")
			env.memory = func() config.Size { return tt.total }
			path := configPathIn(t)
			args := append([]string{"--config", path, "--state-dir", t.TempDir()}, tt.args...)
			if tt.args == nil {
				args = []string{"--config", path}
			}
			code, stdout, stderr := runSetupTest(t, env, tt.stdin, args...)
			if code != ExitOK {
				t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
			}
			for _, want := range tt.out {
				if !strings.Contains(stdout, want) {
					t.Errorf("no %q in:\n%s", want, stdout)
				}
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Node.MemoryLimit != tt.limit || cfg.Store.MaxIndicators != tt.verdicts || cfg.Enforce.MaxEntries != min(tt.verdicts, 100_000) {
				t.Errorf("limits = %s", memory.Of(cfg))
			}
			if limited := strings.Contains(readText(t, path), "memory_limit"); limited != (tt.limit != 0) {
				t.Errorf("configuration:\n%s", readText(t, path))
			}
		})
	}
	for value, want := range map[string]string{"much": "is not an answer", "210MiB": "a node needs at least 226MiB"} {
		code, _, stderr := runSetupTest(t, testSetupEnv(""), "", "--config", configPathIn(t), "--non-interactive", "--memory-limit", value)
		if code != ExitUsage || !strings.Contains(stderr, "--memory-limit: ") || !strings.Contains(stderr, want) {
			t.Errorf("%s: exit %d, %s", value, code, stderr)
		}
	}
}

// TestSetupMemoryLimitsOfAnExistingConfiguration: limits that fit are kept
// without a question; others are replaced only if the operator agrees, and
// never by higher ones. Everything else in the file stays.
func TestSetupMemoryLimitsOfAnExistingConfiguration(t *testing.T) {
	const rest = "allowlist: {hosts: [{name: Office, host: office.example.org}], refresh_interval: 1m}\n"
	const tooMuch = "store: {max_indicators: 500000, ended_retention: 48h}\nenforce: {max_entries: 1000}\n" + rest
	const fits = "node: {memory_limit: 280MiB}\nstore: {max_indicators: 20000, ended_retention: 48h}\nenforce: {max_entries: 1000}\n" + rest
	for _, tt := range []struct {
		name, old, stdin, out string
		want                  memory.Limits
	}{
		{name: "replaced", old: tooMuch, stdin: strings.Repeat("\n", 6) + "y\n", out: "With the limits in the file, a flood",
			want: memory.Limits{MemoryLimit: 290 * config.MiB, MaxIndicators: 26_000, MaxEntries: 1000}},
		{name: "declined", old: tooMuch, stdin: strings.Repeat("\n", 5) + "n\ny\n", out: "It asks 6 questions.",
			want: memory.Limits{MaxIndicators: 500_000, MaxEntries: 1000}},
		{name: "fitting", old: fits, stdin: strings.Repeat("\n", 5) + "y\n", out: "It asks 5 questions.",
			want: memory.Limits{MemoryLimit: 280 * config.MiB, MaxIndicators: 20_000, MaxEntries: 1000}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := testSetupEnv("")
			env.memory = func() config.Size { return 967 * config.MiB }
			path := configPathIn(t)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tt.old), 0o600); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runSetupTest(t, env, tt.stdin, "--config", path)
			if code != ExitOK || !strings.Contains(stdout, tt.out) {
				t.Fatalf("exit %d, want %q\n%s\n%s", code, tt.out, stdout, stderr)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := memory.Of(cfg); got != tt.want {
				t.Errorf("limits = %s, want %s", got, tt.want)
			}
			if cfg.Store.EndedRetention.Std() != 48*time.Hour || len(cfg.Allowlist.Hosts) != 1 || cfg.Allowlist.RefreshInterval.Std() != time.Minute {
				t.Errorf("settings are lost:\n%s", readText(t, path))
			}
		})
	}
}

// TestCheckConfigNamedAllowlist: --check-config names an unusable and a
// stale provider set and still accepts the configuration, so that systemd starts the node.
func TestCheckConfigNamedAllowlist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "obie.yaml")
	if err := os.WriteFile(path, []byte("allowlist: {sets: ["+filepath.Join(dir, "cdn.yaml")+", "+filepath.Join(dir, "old.yaml")+"]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := "name: Payments\nsource: https://pay.example/ips\nupdated: 2020-01-01\ncidrs: [192.0.2.0/24]\n...\n"
	if err := os.WriteFile(filepath.Join(dir, "old.yaml"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := RunDaemon([]string{"--config", path, "--check-config"}, &stdout, &stderr); code != ExitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "cdn.yaml cannot be used now") ||
		!strings.Contains(stderr.String(), "old.yaml (Payments) was updated 2020-01-01") || !strings.Contains(stdout.String(), "valid") {
		t.Errorf("stdout: %s\nstderr: %s", stdout.String(), stderr.String())
	}
}
