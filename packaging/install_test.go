// Package packaging_test tests install.sh: it lays out a release tarball
// the way `make release` does and installs it into a staging directory
// (DESTDIR), twice, to prove the script is idempotent.
package packaging_test

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// share is the share/ tree of a release tarball — the manual pages and
// shell completions — as packaging/gendocs writes it for release.sh.
var share string

// TestMain generates share once for all tests.
func TestMain(m *testing.M) {
	os.Exit(runWithShare(m))
}

func runWithShare(m *testing.M) int {
	dir, err := os.MkdirTemp("", "obie-share-")
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	share = filepath.Join(dir, "share")
	gendocs := exec.Command("go", "run", "./gendocs", "-out", share, "-version", "0.0.0-test") // #nosec G204 -- writes into a temporary directory.
	if out, err := gendocs.CombinedOutput(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "go run ./gendocs: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

// shareFiles returns the slash-separated paths of the files below dir.
func shareFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// tarballFiles maps the files of a release tarball to their sources in the
// repository; the binaries are stand-ins.
var tarballFiles = map[string]string{
	"install.sh":                    "install.sh",
	"etc/obie.yaml":                 "../documentation/examples/obie.yaml",
	"systemd/obied.service":         "systemd/obied.service",
	"systemd/obied-restore.service": "systemd/obied-restore.service",
	"fail2ban/action.d/obie.conf":   "../contrib/fail2ban/action.d/obie.conf",

	"fail2ban/filter.d/obie-caddy-common.conf": "../contrib/fail2ban/filter.d/obie-caddy-common.conf",
	"fail2ban/filter.d/obie-caddy-login.conf":  "../contrib/fail2ban/filter.d/obie-caddy-login.conf",
	"fail2ban/filter.d/obie-caddy-scan.conf":   "../contrib/fail2ban/filter.d/obie-caddy-scan.conf",
	"fail2ban/jail.d/obie-web.conf":            "../contrib/fail2ban/jail.d/obie-web.conf",
}

// units are the systemd units install.sh installs.
var units = []string{"obied.service", "obied-restore.service"}

// newTarball returns the directory of an extracted release tarball.
func newTarball(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for dst, src := range tarballFiles {
		data, err := os.ReadFile(src) // #nosec G304 -- repository file.
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, dst), string(data), 0o755)
	}
	for _, b := range []string{"obied", "obiectl"} {
		writeFile(t, filepath.Join(dir, "bin", b), "#!/bin/sh\necho "+b+"\n", 0o755)
	}
	for _, f := range shareFiles(t, share) {
		writeFile(t, filepath.Join(dir, "share", f), readFile(t, filepath.Join(share, f)), 0o644)
	}
	return dir
}

func writeFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil { // #nosec G306 G703 -- test file in a temporary directory.
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil { // WriteFile applies the umask.
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test file.
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// install runs install.sh from tarball with env and returns its output.
func install(t *testing.T, tarball string, env ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", filepath.Join(tarball, "install.sh")) // #nosec G204 -- test script.
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Error(err)
		return
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %04o, want %04o", path, got, want)
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	tarball := newTarball(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc/fail2ban/action.d"), 0o750); err != nil {
		t.Fatal(err)
	}
	out, err := install(t, tarball, "DESTDIR="+root)
	if err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	for path, mode := range map[string]os.FileMode{
		"usr/local/bin/obied":                      0o755,
		"usr/local/bin/obiectl":                    0o755,
		"etc/obie/obie.yaml":                       0o640,
		"etc/obie/obie.yaml.example":               0o644,
		"etc/systemd/system/obied.service":         0o644,
		"etc/systemd/system/obied-restore.service": 0o644,
		"etc/fail2ban/action.d/obie.conf":          0o644,
	} {
		assertMode(t, filepath.Join(root, path), mode)
	}
	// Every Fail2Ban file of the repository is installed, unchanged.
	installed := shareFiles(t, filepath.Join(root, "etc/fail2ban"))
	var f2b []string
	for _, dir := range []string{"action.d", "filter.d", "jail.d"} {
		for _, f := range shareFiles(t, filepath.Join("../contrib/fail2ban", dir)) {
			f2b = append(f2b, dir+"/"+f)
		}
	}
	if strings.Join(installed, " ") != strings.Join(f2b, " ") {
		t.Errorf("installed below etc/fail2ban:\n%v\nwant the files of contrib/fail2ban:\n%v", installed, f2b)
	}
	for _, f := range f2b {
		assertMode(t, filepath.Join(root, "etc/fail2ban", f), 0o644)
		if readFile(t, filepath.Join(root, "etc/fail2ban", f)) != readFile(t, filepath.Join("../contrib/fail2ban", f)) {
			t.Errorf("etc/fail2ban/%s differs from contrib/fail2ban", f)
		}
	}
	example := readFile(t, "../documentation/examples/obie.yaml")
	if got := readFile(t, filepath.Join(root, "etc/obie/obie.yaml")); got != example {
		t.Error("etc/obie/obie.yaml is not the example configuration")
	}
	for _, unit := range units {
		if got := readFile(t, filepath.Join(root, "etc/systemd/system", unit)); got != readFile(t, "systemd/"+unit) {
			t.Errorf("the installed unit differs from packaging/systemd/%s with the default PREFIX", unit)
		}
	}
	// Every manual page and completion script of the tarball is installed
	// where man and the shells find it, and nothing else.
	files := shareFiles(t, share)
	if installed := shareFiles(t, filepath.Join(root, "usr/local/share")); strings.Join(installed, " ") != strings.Join(files, " ") {
		t.Errorf("installed below usr/local/share:\n%v\nwant the tarball's share/:\n%v", installed, files)
	}
	for _, f := range files {
		assertMode(t, filepath.Join(root, "usr/local/share", f), 0o644)
		if readFile(t, filepath.Join(root, "usr/local/share", f)) != readFile(t, filepath.Join(share, f)) {
			t.Errorf("usr/local/share/%s differs from the tarball's", f)
		}
	}
	for _, step := range []string{"/usr/local/bin/obied setup", "systemctl enable --now obied", "/usr/local/bin/obied self-check", "man obiectl"} {
		if !strings.Contains(out, step) {
			t.Errorf("output does not name the next step %q:\n%s", step, out)
		}
	}

	// An operator's configuration survives a second run (an upgrade).
	const edited = "node:\n  mode: enforce\n"
	writeFile(t, filepath.Join(root, "etc/obie/obie.yaml"), edited, 0o640)
	writeFile(t, filepath.Join(tarball, "bin/obied"), "#!/bin/sh\necho obied v2\n", 0o755)
	out, err = install(t, tarball, "DESTDIR="+root)
	if err != nil {
		t.Fatalf("second install.sh: %v\n%s", err, out)
	}
	if got := readFile(t, filepath.Join(root, "etc/obie/obie.yaml")); got != edited {
		t.Errorf("second run replaced the configuration with:\n%s", got)
	}
	if !strings.Contains(out, "kept") {
		t.Errorf("second run does not say it kept the configuration:\n%s", out)
	}
	if got := readFile(t, filepath.Join(root, "usr/local/bin/obied")); !strings.Contains(got, "v2") {
		t.Error("second run did not upgrade obied")
	}
	if got := readFile(t, filepath.Join(root, "etc/obie/obie.yaml.example")); got != example {
		t.Error("etc/obie/obie.yaml.example is not the current example")
	}
	entries, err := os.ReadDir(filepath.Join(root, "etc/systemd/system"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(units) {
		t.Errorf("etc/systemd/system holds %d entries, want only %v", len(entries), units)
	}
}

// TestInstallReplacesDurably: a power loss during or after an upgrade leaves
// the old or the new program (WP-4194). Every file is on disk before it takes
// its name, and everything is before install.sh reports success.
func TestInstallReplacesDurably(t *testing.T) {
	const old, current = "#!/bin/sh\necho old\n", "#!/bin/sh\necho new\n"
	// upgrade replaces an installation of old programs, with a sync that
	// first runs the shell code hook. It returns the steps taken.
	upgrade := func(t *testing.T, hook string) (root, out string, steps []string, err error) {
		t.Helper()
		tarball, root, tools := newTarball(t), t.TempDir(), t.TempDir()
		journal := filepath.Join(tools, "journal")
		if err := os.MkdirAll(filepath.Join(root, "etc/fail2ban/action.d"), 0o750); err != nil {
			t.Fatal(err)
		}
		for _, b := range []string{"obied", "obiectl"} {
			writeFile(t, filepath.Join(root, "usr/local/bin", b), old, 0o755)
			writeFile(t, filepath.Join(tarball, "bin", b), current, 0o755)
		}
		// Each step is recorded with what the programs' names hold then.
		for _, tool := range []string{"sync", "mv"} {
			program, lookErr := exec.LookPath(tool)
			if lookErr != nil {
				t.Fatal(lookErr)
			}
			script := "#!/bin/sh\necho \"" + tool + " $* | $(cat '" + root + "'/usr/local/bin/obied '" + root +
				"'/usr/local/bin/obiectl | grep echo | tr '\\n' ' ')\" >>'" + journal + "'\n"
			if tool == "sync" {
				script += hook + "\n"
			}
			writeFile(t, filepath.Join(tools, tool), script+"exec "+program+" \"$@\"\n", 0o755)
		}
		out, err = install(t, tarball, "DESTDIR="+root, "PATH="+tools+":"+os.Getenv("PATH"))
		return root, out, strings.Split(strings.TrimSpace(readFile(t, journal)), "\n"), err
	}

	t.Run("order", func(t *testing.T) {
		root, out, steps, err := upgrade(t, "")
		if err != nil {
			t.Fatalf("install.sh: %v\n%s", err, out)
		}
		synced, moved := map[string]bool{}, map[string]bool{}
		for _, s := range steps {
			command, _, _ := strings.Cut(s, " | ")
			f := strings.Fields(command)
			switch {
			case f[0] == "sync" && len(f) == 2:
				synced[f[1]] = true
			case f[0] == "mv":
				from, to := f[len(f)-2], f[len(f)-1]
				if !synced[from] || filepath.Dir(from) != filepath.Dir(to) {
					t.Errorf("%s: not synced before, or not in the same directory", s)
				}
				moved[to] = true
			}
		}
		for _, dir := range []string{"usr/local", "etc"} {
			for _, f := range shareFiles(t, filepath.Join(root, dir)) {
				if path := filepath.Join(root, dir, f); !moved[path] {
					t.Errorf("%s was written in place", path)
				}
			}
		}
		if last := steps[len(steps)-1]; !strings.HasPrefix(last, "sync  | echo new echo new") {
			t.Errorf("last step %q, want everything synced after the last file is in place", last)
		}
	})
	t.Run("the disk fails", func(t *testing.T) {
		root, out, _, err := upgrade(t, `case "$*" in *obiectl*) echo "sync: Input/output error" >&2; exit 1;; esac`)
		if err == nil || strings.Contains(out, "done.") {
			t.Errorf("install.sh = %v, want a failure:\n%s", err, out)
		}
		if got := readFile(t, filepath.Join(root, "usr/local/bin/obiectl")); got != old {
			t.Errorf("obiectl = %q, want the old one", got)
		}
		if files := shareFiles(t, filepath.Join(root, "usr/local/bin")); len(files) != 2 {
			t.Errorf("left behind: %v", files)
		}
	})
	t.Run("the last sync fails", func(t *testing.T) {
		_, out, _, err := upgrade(t, `[ $# -gt 0 ] || exit 1`)
		if err == nil || strings.Contains(out, "done.") {
			t.Errorf("install.sh = %v, want a failure:\n%s", err, out)
		}
	})
}

func TestInstallPrefix(t *testing.T) {
	tarball := newTarball(t)
	root := t.TempDir()
	out, err := install(t, tarball, "DESTDIR="+root, "PREFIX=/opt/obie")
	if err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	assertMode(t, filepath.Join(root, "opt/obie/bin/obied"), 0o755)
	assertMode(t, filepath.Join(root, "opt/obie/share/man/man1/obiectl.1"), 0o644)
	for _, name := range units {
		unit := readFile(t, filepath.Join(root, "etc/systemd/system", name))
		if strings.Contains(unit, "/usr/local/bin") || !strings.Contains(unit, "ExecStart=/opt/obie/bin/obied ") {
			t.Errorf("%s does not use PREFIX /opt/obie:\n%s", name, unit)
		}
	}
	// Without /etc/fail2ban the action is not installed, only pointed to.
	if _, err := os.Stat(filepath.Join(root, "etc/fail2ban")); !os.IsNotExist(err) {
		t.Errorf("etc/fail2ban created although Fail2Ban is not installed: %v", err)
	}
	if !strings.Contains(out, "Fail2Ban not found") {
		t.Errorf("output does not mention the missing Fail2Ban:\n%s", out)
	}
}

func TestInstallRefuses(t *testing.T) {
	t.Run("incomplete tarball", func(t *testing.T) {
		tarball := newTarball(t)
		if err := os.Remove(filepath.Join(tarball, "bin/obiectl")); err != nil {
			t.Fatal(err)
		}
		out, err := install(t, tarball, "DESTDIR="+t.TempDir())
		if err == nil || !strings.Contains(out, "bin/obiectl is missing") {
			t.Errorf("install.sh = %v, want a missing-file error:\n%s", err, out)
		}
	})
	t.Run("no manual page", func(t *testing.T) {
		tarball := newTarball(t)
		if err := os.Remove(filepath.Join(tarball, "share/man/man1/obied.1")); err != nil {
			t.Fatal(err)
		}
		out, err := install(t, tarball, "DESTDIR="+t.TempDir())
		if err == nil || !strings.Contains(out, "share/man/man1/obied.1 is missing") {
			t.Errorf("install.sh = %v, want a missing-file error:\n%s", err, out)
		}
	})
	t.Run("not root", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("running as root")
		}
		out, err := install(t, newTarball(t), "DESTDIR=")
		if err == nil || !strings.Contains(out, "must run as root") {
			t.Errorf("install.sh = %v, want a root error:\n%s", err, out)
		}
	})
	for _, prefix := range []string{"relative", "/opt/o#bie", "/opt/o&bie", "/opt/o bie", "/home/me"} {
		t.Run("PREFIX "+prefix, func(t *testing.T) {
			root := t.TempDir()
			out, err := install(t, newTarball(t), "DESTDIR="+root, "PREFIX="+prefix)
			if err == nil || !strings.Contains(out, "PREFIX must") {
				t.Errorf("install.sh = %v, want a PREFIX error:\n%s", err, out)
			}
			if entries, _ := os.ReadDir(root); len(entries) != 0 {
				t.Errorf("install.sh installed %d entries despite the bad PREFIX", len(entries))
			}
		})
	}
	t.Run("argument", func(t *testing.T) {
		cmd := exec.Command("/bin/sh", filepath.Join(newTarball(t), "install.sh"), "--bogus") // #nosec G204 -- test script.
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "unexpected argument --bogus") {
			t.Errorf("install.sh --bogus = %v, want a usage error:\n%s", err, out)
		}
	})
}

func TestInstallHelp(t *testing.T) {
	cmd := exec.Command("/bin/sh", filepath.Join(newTarball(t), "install.sh"), "--help") // #nosec G204 -- test script.
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install.sh --help: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "sudo ./install.sh") || strings.Contains(string(out), "set -eu") {
		t.Errorf("unexpected help:\n%s", out)
	}
}
