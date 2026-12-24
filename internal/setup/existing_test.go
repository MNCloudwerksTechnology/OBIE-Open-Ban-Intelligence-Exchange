package setup

import (
	"reflect"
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

// TestPublishersSurvive: writing a configuration again keeps everything it
// says about a publisher, such as the group, which decides how often its
// verdicts count. A field added to config.Publisher fails here until the
// assistant keeps it.
func TestPublishersSurvive(t *testing.T) {
	const id = "12D3KooWEyoppNCUx8Yx66oV9fJnriXwCcXwDDUA2kj6vnc6iDEp"
	cfg := config.Default()
	cfg.Mesh.Bootstrap = []string{"/ip4/203.0.113.1/tcp/4001/p2p/" + id}
	pub := config.Publisher{PeerID: id, Name: "friend: one", Weight: 0.5, Group: "acme #1", Export: true}
	for i := range reflect.TypeFor[config.Publisher]().NumField() {
		if reflect.ValueOf(pub).Field(i).IsZero() {
			t.Fatalf("set %s in this test", reflect.TypeFor[config.Publisher]().Field(i).Name)
		}
	}
	cfg.Trust.Publishers = []config.Publisher{pub}
	data, err := Render(From(&config.File{Config: &cfg}), "/etc/obie/obie.yaml")
	if err != nil {
		t.Fatal(err)
	}
	next, err := config.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(next.Trust.Publishers, cfg.Trust.Publishers) {
		t.Errorf("publishers = %+v, want %+v", next.Trust.Publishers, cfg.Trust.Publishers)
	}
	if lost := Losses(&cfg, next); len(lost) > 0 {
		t.Errorf("Losses = %q", lost)
	}
}
