package store

import (
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/MNCloudwerksTechnology/obie/internal/disktest"
)

// TestMain fails the package if a goroutine outlives its tests.
// The process of a test with a disk of its own may leave a store open, as
// the node does when its disk is full.
func TestMain(m *testing.M) {
	if os.Getenv(disktest.Env) != "" {
		os.Exit(m.Run())
	}
	goleak.VerifyTestMain(m)
}
