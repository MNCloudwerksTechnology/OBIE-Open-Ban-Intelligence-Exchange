package cli

import "testing"

// TestNoneWaits: revoke --all says that the peers were told only if there
// were peers and something to tell them.
func TestNoneWaits(t *testing.T) {
	const (
		nothing = "Nothing had to be withdrawn, and no withdrawal waits to be sent."
		alone   = "No withdrawal waits to be sent. The node is connected to no peer; a verdict that no peer got needs no withdrawal."
		told    = "No withdrawal waits any more: every connected peer was told of the verdicts it had."
	)
	tests := []struct {
		name             string
		withdrawn, peers int
		waited           bool
		want             string
	}{
		{"nothing published", 0, 2, false, nothing},
		{"nothing published, no peer", 0, 0, false, nothing},
		{"never sent, no peer", 3, 0, false, alone},
		{"withdrawn", 3, 2, false, told},
		{"withdrawn, it took a while", 3, 2, true, told},
		{"an earlier run's withdrawals were sent", 0, 2, true, told},
		{"sent, then the peers left", 3, 0, true, alone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := noneWaits(revokeAllResult{Withdrawn: tt.withdrawn, Peers: tt.peers}, tt.waited); got != tt.want {
				t.Errorf("noneWaits = %q, want %q", got, tt.want)
			}
		})
	}
}
