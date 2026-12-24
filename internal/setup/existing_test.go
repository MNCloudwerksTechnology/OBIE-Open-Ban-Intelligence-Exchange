package setup

import (
	"slices"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// TestLossesOfNetworks: a network that is only written in another way is not
// reported as one that loses its protection.
func TestLossesOfNetworks(t *testing.T) {
	old, next := config.Default(), config.Default()
	old.Allowlist.CIDRs = []string{"2001:DB8::/48", "198.51.100.0/24"}
	next.Allowlist.CIDRs = []string{"2001:db8::/48"}
	want := []string{"allowlist.cidrs: without 198.51.100.0/24"}
	if got := Losses(&old, &next); !slices.Equal(got, want) {
		t.Errorf("Losses = %q, want %q", got, want)
	}
}
