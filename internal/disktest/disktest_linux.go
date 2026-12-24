package disktest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/MNCloudwerksTechnology/obie/internal/testrights"
)

// OnOwnDisk runs the calling test in a process with a mount namespace of its
// own and returns the mount point of a file system of size there, or false
// in the process that only started it. A store that dies with SIGBUS fails
// the test instead of ending the run. Where unprivileged user namespaces are
// not allowed, it skips the test, or fails it in CI (testrights.Missing).
func OnOwnDisk(t *testing.T, size string) (string, bool) {
	t.Helper()
	if os.Getenv(Env) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v") // #nosec G204 G702 -- this test binary.
		cmd.Env = append(os.Environ(), Env+"=1")
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case err != nil && !errors.As(err, &exit), strings.Contains(string(out), "cannot mount"):
			testrights.Missing(t, "no mount namespace here: %v %s", err, out)
		case err != nil:
			t.Fatalf("%v\n%s", err, out)
		}
		return "", false
	}
	dir := t.TempDir()
	if err := unix.Mount("tmpfs", dir, "tmpfs", 0, "size="+size); err != nil {
		testrights.Missing(t, "cannot mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })
	return dir, true
}

// Fill uses up the space of the file system of dir and returns a function
// that frees it.
func Fill(t *testing.T, dir string) (free func()) {
	t.Helper()
	path := filepath.Join(dir, "fill")
	f, err := os.Create(path) // #nosec G304 -- a test file.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	for _, n := range []int{1 << 20, 4096} {
		for buf := make([]byte, n); err == nil; {
			_, err = f.Write(buf)
		}
		if !errors.Is(err, syscall.ENOSPC) {
			t.Fatal(err)
		}
		err = nil
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
