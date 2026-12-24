package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/daemon"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce/nft"
	"github.com/MNCloudwerksTechnology/obie/internal/identity"
	"github.com/MNCloudwerksTechnology/obie/internal/lifecycle"
	"github.com/MNCloudwerksTechnology/obie/internal/statedir"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// checkProblem fails unless p has the id, what starts with what, why
// contains why, and every one of next is part of a next step.
func checkProblem(t *testing.T, p problem, id, what, why string, next ...string) {
	t.Helper()
	if p.id != id || !strings.HasPrefix(p.what, what) || !strings.Contains(p.why, why) || len(p.next) == 0 {
		t.Errorf("problem = %+v, want id %s, what %q, why containing %q and a next step", p, id, what, why)
	}
	steps := strings.Join(p.next, "\n")
	for _, want := range next {
		if !strings.Contains(steps, want) {
			t.Errorf("next steps %q lack %q", p.next, want)
		}
	}
}

func TestConfigProblems(t *testing.T) {
	invalid := writeConfig(t, "node:\n  mode: block\n")
	_, err := config.Load(invalid)
	p := configProblem(invalid, err)
	checkProblem(t, p, "config-invalid", "the configuration "+invalid+" is invalid:", "",
		"fix these settings, then check the file again: sudo obied --check-config --config "+invalid, "configuration.md")
	if len(p.details) != 1 || !strings.HasPrefix(p.details[0], invalid+":2: node.mode: must be one of") {
		t.Errorf("details = %q, want file:line: setting: message", p.details)
	}
	if got := configMistake("/etc/obie/obie.yaml", config.Problem{Path: "(document)", Message: "empty"}); got != "/etc/obie/obie.yaml: (document): empty" {
		t.Errorf("mistake without a line = %q", got)
	}

	missing := filepath.Join(t.TempDir(), "obie.yaml")
	_, err = config.Load(missing)
	checkProblem(t, configProblem(missing, err), "config-missing", "the configuration file "+missing+" does not exist", "",
		"sudo obied setup --config "+missing)
	_, err = config.Load(config.DefaultPath + ".no-such-file")
	checkProblem(t, configProblem(config.DefaultPath, err), "config-missing", "", "", "write it after a few questions: sudo obied setup")

	denied := fmt.Errorf("read config: open /etc/obie/obie.yaml: %w", fs.ErrPermission)
	checkProblem(t, configProblem(config.DefaultPath, denied), "config-unreadable",
		"cannot read the configuration file /etc/obie/obie.yaml as user "+currentUserName()+": permission denied",
		"only root and the group obie may read it", "with sudo in front of it")

	// A mistake in a roster file names that file, and a missing one is not
	// taken for a missing configuration file.
	roster := filepath.Join(t.TempDir(), "roster.yaml")
	if err := os.WriteFile(roster, []byte("peers:\n  - {peer_id: nope, name: a, weight: 1}\n...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withRoster := writeConfig(t, "roster: {files: ["+roster+"]}\n")
	_, err = config.LoadFile(withRoster)
	if p := configProblem(withRoster, err); p.id != "config-invalid" || len(p.details) != 1 ||
		!strings.HasPrefix(p.details[0], roster+":2: peers[0].peer_id: invalid peer ID") {
		t.Errorf("a mistake in a roster file: %+v", p)
	}
	if err := os.Remove(roster); err != nil {
		t.Fatal(err)
	}
	_, err = config.LoadFile(withRoster)
	checkProblem(t, configProblem(withRoster, err), "roster-file-unreadable",
		"cannot use a roster file: read roster file: open "+roster+": no such file or directory", "at start and on every reload", "roster.files")

	yaml := writeConfig(t, "node: [\n")
	_, err = config.Load(yaml)
	checkProblem(t, configProblem(yaml, err), "config-invalid", "the configuration "+yaml, "", "check the file again")
}

func TestIdentityProblems(t *testing.T) {
	dir := newStateDir(t)
	key := identity.Path(dir)
	_, err := identity.Load(dir)
	checkProblem(t, identityProblem(dir, "", err), "identity-missing", "this node has no identity yet: "+key+" does not exist",
		"the node creates its identity key the first time it starts",
		"sudo systemctl enable --now obied", "sudo -u obie obied keygen", "restore the key from your backup to "+key)
	// The commands it suggests keep the state directory the user named.
	checkProblem(t, identityProblem(dir, " --state-dir ./node-a", err), "identity-missing", "this node has no identity yet",
		"", "sudo -u obie obied keygen --state-dir ./node-a")

	gone := filepath.Join(dir, "gone")
	_, err = identity.Load(gone)
	checkProblem(t, identityProblem(gone, "", err), "identity-missing", "this node has no identity yet: its state directory "+gone+" does not exist",
		"state directory and identity key", "--state-dir <directory>")

	denied := fmt.Errorf("read key file: %w", fs.ErrPermission)
	checkProblem(t, identityProblem(dir, "", denied), "identity-unreadable", "cannot read the identity key in "+dir,
		"belongs to the user the node runs as", "with sudo in front of it")

	insecure := fmt.Errorf("%w: %s has mode 0644 and is accessible by group or others; fix with: chmod 600 %s", identity.ErrInsecure, key, key)
	checkProblem(t, identityProblem(dir, "", insecure), "identity-unusable", "insecure key file: "+key+" has mode 0644 and is accessible by group or others",
		"", "fix with: chmod 600 "+key)
	checkProblem(t, identityProblem(dir, "", errors.New("boom")), "identity-unusable", "boom", "", "sudo obied self-check")
}

func TestKeygenAndStateDirProblems(t *testing.T) {
	checkProblem(t, keygenProblem("/var/lib/obie", "", fmt.Errorf("write key file: %w", fs.ErrPermission)), "keygen-failed",
		"cannot create the identity key in /var/lib/obie: write key file: permission denied",
		"must belong to the user the node runs as", "sudo -u obie obied keygen")
	// Replacing a key names the state directory the user named, never the
	// default one of another node.
	checkProblem(t, keygenProblem("./node-a", " --state-dir ./node-a", identity.ErrKeyExists), "identity-exists",
		"node-a/node.key exists already", "", "obied identity --state-dir ./node-a shows its peer ID", "obied keygen --state-dir ./node-a --force")
	newer := fmt.Errorf("%w: /var/lib/obie/FORMAT has format 9, but obied dev only understands format 1 or older; run a newer obied", statedir.ErrNewerFormat)
	checkProblem(t, stateDirProblem(newer), "state-dir-unusable", "state directory has a newer format: /var/lib/obie/FORMAT has format 9", "", "run a newer obied")
	checkProblem(t, stateDirProblem(errors.New("read FORMAT: boom")), "state-dir-unusable", "read FORMAT: boom", "", "sudo obied self-check")
}

func TestTeardownProblems(t *testing.T) {
	checkProblem(t, teardownProblem(nft.ErrPermission), "teardown-failed", "cannot remove the table inet obie: the kernel refused",
		"needs root", "sudo obied teardown-firewall")
	checkProblem(t, teardownProblem(errors.New("netlink: boom")), "teardown-failed", "cannot remove the table inet obie: netlink: boom",
		"", "sudo nft delete table inet obie")
}

func TestRestoreProblems(t *testing.T) {
	checkProblem(t, restoreProblem(fmt.Errorf("store: %w", store.ErrInUse)), "restore-failed",
		"the stored blocks were not restored: store: it is in use", "a running node", "sudo obiectl enforced")
	checkProblem(t, restoreProblem(errors.New("store: boom")), "restore-failed", "the stored blocks were not restored: store: boom",
		"can connect", "sudo systemctl start obied")
	checkProblem(t, restoreProblem(fmt.Errorf("%w: boom", daemon.ErrUnknownAddresses)), "restore-failed",
		"the stored blocks were not restored: not every protected address is known yet: boom", "must know them all", "start the node once")
	checkProblem(t, restoreProblem(nft.ErrPermission), "restore-failed", "the stored blocks were not restored: ",
		"", "sudo systemctl restart obied-restore")
	checkProblem(t, restoreProblem(daemon.ErrNotOwner), "restore-failed",
		"the stored blocks were not restored: the store belongs to another user", "", "sudo systemctl restart obied-restore")
}

func TestStartNext(t *testing.T) {
	bindErr := func(errno syscall.Errno) error {
		return &net.OpError{Op: "listen", Net: "tcp4", Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443}, Err: os.NewSyscallError("bind", errno)}
	}
	// The mesh fails as libp2p does: with the reasons as text only.
	meshErr := func(errno syscall.Errno) error {
		return fmt.Errorf("mesh: start libp2p host: no listen address could be bound: %w",
			fmt.Errorf("failed to listen on any addresses: %s", []error{bindErr(errno), bindErr(errno)}))
	}
	// The self-check names the taken port, the newer format, the socket group,
	// the full disk of the store and the key; for anything else the log must
	// not send the operator there.
	const named = "sudo obied self-check names what is wrong"
	newer := fmt.Errorf("state directory: %w: /var/lib/obie has format 2; run a newer obied", statedir.ErrNewerFormat)
	for err, names := range map[error]bool{
		meshErr(syscall.EADDRINUSE):                            true,
		fmt.Errorf("metrics: %w", bindErr(syscall.EADDRINUSE)): true,
		newer: true,
		fmt.Errorf("start subsystem admin: %w", &admin.SocketGroupError{Group: "adm", Err: syscall.EPERM}): true,
		fmt.Errorf("start subsystem store: %w", &store.SpaceError{}):                                       true,
		fmt.Errorf("node identity: %w /var/lib/obie/node.key: not a key", identity.ErrCorrupt):             true,
		errors.New("something else"):                       false,
		fmt.Errorf("open audit log: %w", syscall.ENOSPC):   false,
		fmt.Errorf("open audit log: %w", syscall.EROFS):    false,
		fmt.Errorf("admin socket: %w", fs.ErrPermission):   false,
		fmt.Errorf("metrics: %w", bindErr(syscall.EACCES)): false,
	} {
		if got := startNext(err, config.DefaultPath); strings.Contains(got, "self-check") != names || strings.Contains(got, named) != names {
			t.Errorf("startNext(%v) = %q, want the self-check in it: %v", err, got, names)
		}
	}
	for err, want := range map[error]string{
		newer: "run the newer obied again",
		fmt.Errorf("start subsystem admin: %w", &admin.SocketGroupError{Group: "adm", Err: syscall.EPERM}): "set admin.socket_group to the group the service runs in",
		fmt.Errorf("mesh: listen: %w", syscall.EADDRINUSE):                                                 "another process uses the address",
		meshErr(syscall.EADDRINUSE):                                                "another process uses the address",
		fmt.Errorf("admin socket: %w", fs.ErrPermission):                           "obied lacks a permission for what the error names: run it as the service",
		fmt.Errorf("metrics: %w", bindErr(syscall.EACCES)):                         "only root may listen on a port below 1024",
		meshErr(syscall.EACCES):                                                    "only root may listen on a port below 1024",
		fmt.Errorf("start subsystem store: %w", &store.SpaceError{}):               "free up disk space",
		fmt.Errorf("open audit log: %w", syscall.ENOSPC):                           "free up disk space",
		fmt.Errorf("start subsystem store: %w", &store.SpaceError{ReadOnly: true}): "make the file system that the error names writable again",
		errors.New("something else"):                                               "documentation/operations/troubleshooting.md#obied-does-not-start",
		// A Unix socket is a file: its permission is the directory's.
		fmt.Errorf("admin: %w", &net.OpError{Op: "listen", Net: "unix", Err: os.NewSyscallError("bind", syscall.EACCES)}): "obied lacks a permission for what the error names",
		errors.New("listen unix /run/x/obie.sock: bind: permission denied"):                                               "documentation/operations/troubleshooting.md",
		fmt.Errorf("x: %w", fmt.Errorf("y: %w", syscall.EACCES)):                                                          "obied lacks a permission",
	} {
		if got := startNext(err, config.DefaultPath); !strings.HasPrefix(got, want) || !strings.Contains(got, "troubleshooting.md#obied-does-not-start") {
			t.Errorf("startNext(%v) = %q, want it to start with %q", err, got, want)
		}
	}
	// The self-check it suggests checks the configuration the node used.
	if got := startNext(newer, "/srv/node-a/obie.yaml"); !strings.Contains(got, "; sudo obied self-check --config /srv/node-a/obie.yaml names") {
		t.Errorf("startNext with --config = %q", got)
	}
}

// TestHintsOfAnEmptyOrUnreadyNode checks that obiectl points to the
// self-check when the node has no peers or is not ready.
func TestHintsOfAnEmptyOrUnreadyNode(t *testing.T) {
	dir, err := os.MkdirTemp("", "obie")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "obie.sock")
	info := admin.Info{
		Mode: func() string { return "observe" },
		Status: func() []lifecycle.Status {
			return []lifecycle.Status{{Name: "mesh", State: lifecycle.StateFailed, Error: "listen: address already in use"}}
		},
	}
	s := admin.New(socket, "obie-no-such-group", info, slog.New(slog.DiscardHandler))
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })

	for _, tc := range []struct{ command, stdout, hint string }{
		{"peers", "No peers connected.\n", "obiectl peers: if this node should have peers, sudo obied self-check tests"},
		{"status", "Ready:    no\n", "obiectl status: the node is not ready; sudo obied self-check says what to do"},
	} {
		var stdout, stderr bytes.Buffer
		if code := RunCtl([]string{"--socket", socket, tc.command}, &stdout, &stderr); code != ExitOK ||
			!strings.Contains(stdout.String(), tc.stdout) || !strings.HasPrefix(stderr.String(), tc.hint) {
			t.Errorf("%s: exit code %d, stdout %q, stderr %q", tc.command, code, stdout.String(), stderr.String())
		}
		stdout.Reset()
		stderr.Reset()
		if code := RunCtl([]string{"--socket", socket, tc.command, "--json"}, &stdout, &stderr); code != ExitOK || stderr.Len() > 0 {
			t.Errorf("%s --json: exit code %d, stderr %q; scripts get no hint", tc.command, code, stderr.String())
		}
	}
}
