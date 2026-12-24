package packaging

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestInteropRelease: the cross-test before a release stops if it is not
// told what to check against, in a named version, or if a check fails, and
// passes the program to release and the other one on.
func TestInteropRelease(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	// In place of go: "builds" a check that writes down how it was called.
	gocmd := filepath.Join(dir, "go")
	script := "#!/bin/sh\ncat >\"$3\" <<'EOF'\n#!/bin/sh\necho \"$OBIED $*\" >>" + log + "\ncase \"$*\" in *broken*) exit 1 ;; esac\nEOF\nchmod +x \"$3\"\n"
	if err := os.WriteFile(gocmd, []byte(script), 0o700); err != nil { // #nosec G306 -- a program of the test.
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		env  []string
		// want is in the output; empty if the script passes. calls are the
		// expected parts of the calls of the check.
		want  string
		calls []string
	}{
		{"nothing given", nil, "INTEROP_NAME must be", nil},
		{"no version", []string{"INTEROP_NAME=other", "INTEROP_TARGET=start"}, "names no version", nil},
		{"no program", []string{"INTEROP_NAME=other 1.2"}, "set INTEROP_TARGET", nil},
		{"two programs", []string{"INTEROP_NAME=other 1.2", "INTEROP_TARGET=start", "INTEROP_NODE=/ip4/1"}, "only one of", nil},
		{"command", []string{"INTEROP_NAME=other 1.2", "INTEROP_TARGET=start it"}, "", []string{"obied.sh' -target start it"}},
		{"node", []string{"INTEROP_NAME=other 1.2", "INTEROP_NODE=/ip4/1", "INTEROP_KEYS=k"}, "", []string{"obied.sh'", "-node /ip4/1 -keys k"}},
		{"failing command", []string{"INTEROP_NAME=other 1.2", "INTEROP_TARGET=broken"}, "do not release", []string{"broken"}},
		{"failing node", []string{"INTEROP_NAME=other 1.2", "INTEROP_NODE=broken"}, "do not release", []string{"obied.sh'", "broken"}},
		{"only the environment", []string{"INTEROP_NAME=other 1.2", "INTEROP_TARGET=broken", "INTEROP_CHECK=true"}, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_ = os.Remove(log)
			cmd := exec.Command("/bin/sh", "interop-release.sh", gocmd) // #nosec G204 -- test script.
			for _, v := range os.Environ() {
				if !strings.HasPrefix(v, "INTEROP_") {
					cmd.Env = append(cmd.Env, v)
				}
			}
			cmd.Env = append(append(cmd.Env, "GO="+gocmd), tt.env...)
			out, err := cmd.CombinedOutput()
			if (err == nil) != (tt.want == "") || !strings.Contains(string(out), tt.want) {
				t.Errorf("%v, output:\n%s", err, out)
			}
			data, _ := os.ReadFile(log) // #nosec G304 -- a file of the test.
			calls := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			if len(data) == 0 {
				calls = nil
			}
			if len(calls) != len(tt.calls) {
				t.Fatalf("calls = %q, want %q", calls, tt.calls)
			}
			for i, want := range tt.calls {
				if !strings.Contains(calls[i], want) || !strings.HasPrefix(calls[i], gocmd) {
					t.Errorf("call %d = %q, want %q", i+1, calls[i], want)
				}
			}
		})
	}
}
