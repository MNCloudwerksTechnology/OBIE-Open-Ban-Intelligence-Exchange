package config

import (
	"slices"
	"strings"
	"testing"
)

const externalMesh = "mesh: {membership: closed}\n"

func externalPeer(id, rest string) string {
	return "{peer_id: " + id + ", name: partner, weight: 0.5" + rest + "}"
}

func TestExternalValidation(t *testing.T) {
	const listen = "listen: [/ip4/0.0.0.0/tcp/4002]"
	for _, tt := range []struct {
		name, text string
		// path and msg name the problem; empty for a valid file.
		path, msg string
	}{
		{"off", "", "", ""},
		{"listening without peers yet", externalMesh + "external: {" + listen + "}", "", ""},
		{"with peers", externalMesh + "external: {" + listen + ", export: opted_in, import: true, peers: [" +
			externalPeer(peerA, ", group: g, addresses: [/ip4/192.0.2.1/tcp/4002]") + "]}", "", ""},
		{"open mesh", "external: {" + listen + "}", "mesh.membership", "must be closed"},
		{"peers without an address to listen on", externalMesh + "external: {peers: [" + externalPeer(peerA, "") + "]}", "external.listen", "must name an address"},
		{"the address of the mesh", externalMesh + "external: {listen: [/ip4/0.0.0.0/tcp/4001]}", "external.listen[0]", "mesh.listen too"},
		{"no multiaddr", externalMesh + "external: {listen: [4002]}", "external.listen[0]", ""},
		{"unknown policy", externalMesh + "external: {" + listen + ", export: some}", "external.export", "opted_in"},
		{"peer listed twice", externalMesh + "external: {" + listen + ", peers: [" + externalPeer(peerA, "") + ", " + externalPeer(peerA, "") + "]}",
			"external.peers[1].peer_id", "duplicate"},
		{"weight out of range", externalMesh + "external: {" + listen + ", peers: [{peer_id: " + peerA + ", name: a, weight: 2}]}",
			"external.peers[0].weight", ""},
		{"address of another peer", externalMesh + "external: {" + listen + ", peers: [" +
			externalPeer(peerA, ", addresses: [/ip4/192.0.2.1/tcp/4002/p2p/"+peerB+"]") + "]}", "external.peers[0].addresses[0]", "another peer"},
		{"dialed in the mesh too", "mesh: {membership: closed, bootstrap: [/ip4/192.0.2.1/tcp/4001/p2p/" + peerA + "]}\nexternal: {" + listen +
			", peers: [" + externalPeer(peerA, "") + "]}", "mesh.bootstrap[0]", "either in the mesh or external"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.text))
			if tt.path == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantProblem(t, err, tt.path, tt.msg)
		})
	}
}

// TestExternalPeersAreEffective: external peers are named and weighted like
// other publishers, but where to dial them stays out of the mesh.
func TestExternalPeersAreEffective(t *testing.T) {
	path, _ := writeMain(t, externalMesh+"trust: {publishers: [{peer_id: "+peerB+", name: mine, weight: 0.9}]}\n"+
		"external: {listen: [/ip4/0.0.0.0/tcp/4002], peers: ["+externalPeer(peerA, ", addresses: [/ip4/192.0.2.1/tcp/4002]")+", "+externalPeer(peerB, "")+"]}")
	f, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := f.Effective()
	want := []Publisher{{PeerID: peerB, Name: "mine", Weight: 0.9}, {PeerID: peerA, Name: "partner", Weight: 0.5}}
	if !slices.Equal(cfg.Trust.Publishers, want) {
		t.Errorf("publishers = %+v, want %+v", cfg.Trust.Publishers, want)
	}
	addr := "/ip4/192.0.2.1/tcp/4002/p2p/" + peerA
	if len(cfg.Mesh.Bootstrap) != 0 || !slices.Equal(cfg.Dialed(), []string{addr}) || !slices.Contains(cfg.Listens(), "/ip4/0.0.0.0/tcp/4002") {
		t.Errorf("bootstrap = %v, dialed = %v, listens = %v", cfg.Mesh.Bootstrap, cfg.Dialed(), cfg.Listens())
	}
	if v, _ := f.Config.Value("external.peers"); !strings.Contains(v.Items[0], "addresses: [/ip4/192.0.2.1/tcp/4002]") {
		t.Errorf("shown as %v", v.Items)
	}
}

// TestExportNeedsEveryEntry: a publisher that the file and a roster both list
// is exported only if both say so.
func TestExportNeedsEveryEntry(t *testing.T) {
	for _, tt := range []struct {
		own, roster string
		want        bool
	}{
		{"", ", export: true", false}, {", export: true", "", false}, {", export: true", ", export: true", true},
		{"-", ", export: true", true}, {"-", "", false}, {"-", ", export: false", false},
	} {
		text := ""
		if tt.own != "-" {
			text = "trust: {publishers: [{peer_id: " + peerA + ", name: a, weight: 0.5" + tt.own + "}]}"
		}
		path, _ := writeMain(t, text, "peers:\n"+peerEntry(peerA, tt.roster)+"...\n")
		f, err := LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.Effective().Trust.Publishers[0].Export; got != tt.want {
			t.Errorf("file %q, roster %q: exported = %v, want %v", tt.own, tt.roster, got, tt.want)
		}
	}
}
