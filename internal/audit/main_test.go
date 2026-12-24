package audit

import (
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/MNCloudwerksTechnology/obie/internal/disktest"
)

// TestMain fails the package if a goroutine outlives its tests.
func TestMain(m *testing.M) {
	if os.Getenv(disktest.Env) != "" {
		os.Exit(m.Run())
	}
	goleak.VerifyTestMain(m)
}
