// Package testrights decides what a test does that lacks the rights it
// needs, such as creating a network namespace or mounting a file system.
package testrights

import (
	"os"
	"testing"
)

// Env makes Missing fail the test when set to 1. CI sets it, so that a test
// cannot go unnoticed there because the runner does not allow what it needs.
const Env = "OBIE_REQUIRE_TEST_RIGHTS"

// Missing ends the test tb, which lacks the rights that format and args
// name: it skips it, or fails it where Env is 1.
func Missing(tb testing.TB, format string, args ...any) {
	tb.Helper()
	if os.Getenv(Env) == "1" {
		tb.Fatalf("not run for lack of rights, and "+Env+" is set: "+format, args...)
	}
	tb.Skipf(format, args...)
}
