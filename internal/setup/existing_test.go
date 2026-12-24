package setup

import (
	"os"
	"path/filepath"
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
	cfg.Mesh.Membership = config.MembershipClosed
	cfg.Mesh.Bootstrap = []string{"/ip4/203.0.113.1/tcp/4001/p2p/" + id}
	// No entry can be both exported and external.
	pub := config.Publisher{PeerID: id, Name: "friend: one", Weight: 0.5, Group: "acme #1", Export: true}
	other := config.Publisher{PeerID: "12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf", Name: "partner", Weight: 0.5, External: true}
	for i := range reflect.TypeFor[config.Publisher]().NumField() {
		if reflect.ValueOf(pub).Field(i).IsZero() && reflect.ValueOf(other).Field(i).IsZero() {
			t.Fatalf("set %s in this test", reflect.TypeFor[config.Publisher]().Field(i).Name)
		}
	}
	cfg.Trust.Publishers = []config.Publisher{pub, other}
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

// TestExternalPeersSurvive: running the assistant again keeps the external
// group and reports that stay here.
func TestExternalPeersSurvive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "obie.yaml")
	text := "mesh: {membership: closed, publish: false}\nexternal:\n  listen: [/ip4/0.0.0.0/tcp/4002]\n  export: opted_in\n  import: true\n" +
		"  peers: [{peer_id: 12D3KooWEyoppNCUx8Yx66oV9fJnriXwCcXwDDUA2kj6vnc6iDEp, name: \"partner: one\", weight: 0.5, group: g, addresses: [/ip4/192.0.2.1/tcp/4002]}]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := config.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := Render(From(file), path)
	if err != nil {
		t.Fatal(err)
	}
	next, err := config.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(next.External, file.Config.External) || next.Mesh.Publish {
		t.Errorf("external = %+v, publish = %v; want %+v, false", next.External, next.Mesh.Publish, file.Config.External)
	}
}
