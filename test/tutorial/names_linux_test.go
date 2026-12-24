package tutorial

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// ownerLabel is the label of a check's server image that says which process
// runs the check.
const ownerLabel = "obie.check.owner"

// runName returns the name of one run of a check, which every container,
// volume and image of the run starts with: runs on the same Docker daemon
// share none.
func runName(check string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return check + "-" + hex.EncodeToString(b)
}

// processSpace names the machine and the PID namespace of this process,
// within which its process ID means something: another CI container may use
// the same Docker daemon.
func processSpace() string {
	host, _ := os.Hostname()
	ns, _ := os.Readlink("/proc/self/ns/pid")
	return host + "/" + ns
}

// owner is the owner label of the runs of this process.
func owner() string { return fmt.Sprintf("%s/%d", processSpace(), os.Getpid()) }

// abandoned reports whether the process that label names has ended. It says
// no when it cannot tell: that run may still be going.
func abandoned(label string) bool {
	number, ok := strings.CutPrefix(label, processSpace()+"/")
	if !ok {
		return false
	}
	pid, err := strconv.Atoi(number)
	return err == nil && pid > 0 && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func TestRunNamesDiffer(t *testing.T) {
	a, b := runName("check"), runName("check")
	if a == b || !strings.HasPrefix(a, "check-") {
		t.Errorf("two runs are named %q and %q", a, b)
	}
}

// TestAbandoned: only a run whose process is known to have ended is cleaned
// up by the next one.
func TestAbandoned(t *testing.T) {
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, label string
		want        bool
	}{
		{"this process", owner(), false},
		{"a process that ended", fmt.Sprintf("%s/%d", processSpace(), ended.Process.Pid), true},
		{"a process of root", processSpace() + "/1", false},
		{"another machine", "elsewhere/pid:[1]/" + strconv.Itoa(ended.Process.Pid), false},
		{"no process ID", processSpace() + "/x", false},
		{"no owner", "", false},
	} {
		if got := abandoned(tt.label); got != tt.want {
			t.Errorf("%s: abandoned(%q) = %v, want %v", tt.name, tt.label, got, tt.want)
		}
	}
}
