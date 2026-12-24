// Package testrights decides what a test does that lacks what it needs: the
// rights to create a network namespace or mount a file system, or a program.
package testrights

import (
	"os"
	"os/exec"
	"testing"
)

// Env makes Missing fail the test when set to 1. CI sets it, so that a test
// cannot go unnoticed there because the runner does not have what it needs.
const Env = "OBIE_REQUIRE_TEST_RIGHTS"

// Missing ends the test tb, which lacks what format and args name: it skips
// it, or fails it where Env is 1.
func Missing(tb testing.TB, format string, args ...any) {
	tb.Helper()
	if os.Getenv(Env) == "1" {
		tb.Fatalf("not run, and "+Env+" is set: "+format, args...)
	}
	tb.Skipf(format, args...)
}

// Program ends the test tb as Missing does unless the program name runs with
// args, which should print its version. Finding it is not enough: a program
// that is installed can still be broken.
func Program(tb testing.TB, name string, args ...string) {
	tb.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil { // #nosec G204 G702 -- fixed by the test.
		Missing(tb, "%s does not work here: %v\n%s", name, err, out)
	}
}
