package selfcheck

import (
	"os"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/disktest"
)

// TestStoppedNodeWithAFullDisk: the check of a node that cannot start names
// the full disk, not only that it is stopped.
func TestStoppedNodeWithAFullDisk(t *testing.T) {
	disk, ok := disktest.OnOwnDisk(t, "16m")
	if !ok {
		return
	}
	h := newTestHost(t, "")
	h.node.statusErr = admin.ErrDaemonNotRunning
	if err := os.RemoveAll(h.stateDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(disk, h.stateDir); err != nil {
		t.Fatal(err)
	}
	h.stampFormat(t)
	free := disktest.Fill(t, disk)
	assertCheck(t, h.run(t, "node"), Problem, "the node is not running and cannot start: the disk is full", "free up disk space")
	free()
	assertCheck(t, h.run(t, "node"), Problem, "the node is not running: nothing answers on "+h.socket, "sudo systemctl start obied")
}
