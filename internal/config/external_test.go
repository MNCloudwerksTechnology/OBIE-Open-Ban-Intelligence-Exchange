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

// TestExternalPublishers: a publisher marked external counts like any other;
// what would let it in, or send its events out, is a mistake that names the
// entry. If the file and a roster both list it, one mark is enough.
func TestExternalPublishers(t *testing.T) {
	const (
		closed = "mesh: {membership: closed}\n"
		own    = "trust: {publishers: [{peer_id: " + peerA + ", name: mine, weight: 0.9"
		at     = "/ip4/192.0.2.1/tcp/4001"
	)
	roster := func(rest string) string { return "peers:\n" + peerEntry(peerA, rest) + "...\n" }
	for _, tt := range []struct {
		name, main, roster string
		// path and msg name the problem; empty for a valid file.
		path, msg string
	}{
		{"in the roster", closed, roster(", external: true"), "", ""},
		{"in the file", closed + own + ", external: true}]}", "", "", ""},
		{"in the file with an address in the roster", closed + own + ", external: true}]}", roster(", addresses: [" + at + "]"), "", ""},
		{"in the roster listed in the file", closed + own + "}]}", roster(", external: true"), "", ""},
		{"open mesh", own + ", external: true}]}", "", "trust.publishers[0].external", "membership: closed"},
		{"open mesh roster", "", roster(", external: true"), "peers[0].external", "membership: closed"},
		{"exported", closed + own + ", external: true, export: true}]}", "", "trust.publishers[0].export", "external: true"},
		{"exported roster", closed, roster(", external: true, export: true"), "peers[0].export", "external: true"},
		{"dialed", "mesh: {membership: closed, bootstrap: [" + at + "/p2p/" + peerA + "]}\n" + own + ", external: true}]}", "",
			"trust.publishers[0].external", "mesh.bootstrap[0]"},
		{"dialed roster", "mesh: {membership: closed, bootstrap: [" + at + "/p2p/" + peerA + "]}", roster(", external: true"),
			"peers[0].external", "mesh.bootstrap[0]"},
		{"with an address", closed, roster(", external: true, addresses: [" + at + "]"), "peers[0].addresses", "must be empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var rosters []string
			if tt.roster != "" {
				rosters = append(rosters, tt.roster)
			}
			path, _ := writeMain(t, tt.main, rosters...)
			f, err := LoadFile(path)
			if tt.path != "" {
				wantProblem(t, err, tt.path, tt.msg)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			cfg := f.Effective()
			if p := cfg.Trust.Publishers; len(p) != 1 || !p[0].External || len(cfg.Mesh.Bootstrap) != 0 {
				t.Errorf("publishers = %+v, dialed = %v; want it external and never dialed", p, cfg.Mesh.Bootstrap)
			}
		})
	}
}
