package setup

import (
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
)

// Peer IDs of the documentation's examples.
const (
	friendID  = "12D3KooWKrKnKarP5Ne57JSKsV1sPmXitDQq7ijNTxgw7WSGqEXf"
	partnerID = "12D3KooWGzBX6MWMMz3kHmFfyT3vJxFoy4xQF8NbXN7xBAFhGyvd"
)

func TestParsePeer(t *testing.T) {
	tests := []struct {
		spec string
		want Peer
	}{
		{"/dns4/obie.friend.example/tcp/4001/p2p/" + friendID,
			Peer{Address: "/dns4/obie.friend.example/tcp/4001/p2p/" + friendID, PeerID: friendID, Name: "obie.friend.example", Weight: DefaultWeight}},
		{" /ip4/198.51.100.20/tcp/4001/p2p/" + friendID + ",name=friend,weight=1 ",
			Peer{Address: "/ip4/198.51.100.20/tcp/4001/p2p/" + friendID, PeerID: friendID, Name: "friend", Weight: 1}},
		{"/ip6/2001:db8::20/udp/4001/quic-v1/p2p/" + partnerID + ",weight=0",
			Peer{Address: "/ip6/2001:db8::20/udp/4001/quic-v1/p2p/" + partnerID, PeerID: partnerID, Name: "2001:db8::20", Weight: 0}},
	}
	for _, tt := range tests {
		got, err := ParsePeer(tt.spec)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ParsePeer(%q) = %+v, %v; want %+v", tt.spec, got, err, tt.want)
		}
	}
}

func TestParsePeerErrors(t *testing.T) {
	tests := []struct{ spec, want string }{
		{"obie.friend.example:4001", "is not a peer address"},
		{"/dns4/obie.friend.example/tcp/4001", "does not end in /p2p/<peer ID>"},
		{"/p2p/" + friendID, "does not end in /p2p/<peer ID> after a network address"},
		{"/ip4/198.51.100.20/tcp/4001/p2p/" + friendID + ",weight=2", "is not a trust weight"},
		{"/ip4/198.51.100.20/tcp/4001/p2p/" + friendID + ",name=", "is not a peer name"},
		{"/ip4/198.51.100.20/tcp/4001/p2p/" + friendID + ",trust=1", "unknown peer setting"},
	}
	for _, tt := range tests {
		if _, err := ParsePeer(tt.spec); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ParsePeer(%q) error = %v, want %q", tt.spec, err, tt.want)
		}
	}
}

func TestParseAnswers(t *testing.T) {
	if got, err := ParseStateDir(" /srv/obie/ "); err != nil || got != "/srv/obie" {
		t.Errorf("ParseStateDir = %q, %v", got, err)
	}
	if _, err := ParseStateDir("var/lib/obie"); err == nil || !strings.Contains(err.Error(), "not an absolute path") {
		t.Errorf("ParseStateDir(relative) error = %v", err)
	}
	for in, want := range map[string]string{"none": "", " NONE ": "", "/var/log/obie/a.jsonl": "/var/log/obie/a.jsonl"} {
		if got, err := ParseAuditLog(in); err != nil || got != want {
			t.Errorf("ParseAuditLog(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "audit.jsonl", "/var/log/obie/"} {
		if _, err := ParseAuditLog(in); err == nil {
			t.Errorf("ParseAuditLog(%q) accepted", in)
		}
	}
	for in, want := range map[string]config.Mode{"observe": config.ModeObserve, " Enforce": config.ModeEnforce} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseMode("block"); err == nil {
		t.Error("ParseMode(block) accepted")
	}
	for _, in := range []string{"-0.1", "1.5", "NaN", "high", ""} {
		if _, err := ParseWeight(in); err == nil {
			t.Errorf("ParseWeight(%q) accepted", in)
		}
	}
	for in, want := range map[string]string{"85.10.0.7": "85.10.0.7/32", "2001:db8::7": "2001:db8::7/128", "198.51.100.0/24": "198.51.100.0/24"} {
		if got, err := ParseAllow(in); err != nil || got.String() != want {
			t.Errorf("ParseAllow(%q) = %v, %v; want %s", in, got, err, want)
		}
	}
	if _, err := ParseAllow("198.51.100.7/24"); err == nil {
		t.Error("ParseAllow accepted a range with host bits")
	}
	if _, err := ParseName("two\nlines"); err == nil {
		t.Error("ParseName accepted a line break")
	}
}

func TestAddPeerAndAllow(t *testing.T) {
	a := Defaults()
	p, err := ParsePeerAddress("/dns4/obie.friend.example/tcp/4001/p2p/" + friendID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(p); err != nil {
		t.Fatal(err)
	}
	p.Address = "/ip4/198.51.100.20/tcp/4001/p2p/" + friendID
	if err := a.AddPeer(p); !errors.Is(err, ErrDuplicatePeer) {
		t.Errorf("second peer with the same ID: %v, want ErrDuplicatePeer", err)
	}
	a.AddAllow(netip.MustParsePrefix("85.10.0.7/32"))
	a.AddAllow(netip.MustParsePrefix("85.10.0.7/32"))
	if len(a.Peers) != 1 || len(a.Allow) != 1 {
		t.Errorf("answers = %+v, want one peer and one network", a)
	}
}

func TestNotes(t *testing.T) {
	const dropIn = "  sudo install -d /etc/systemd/system/obied.service.d\n"
	const reload = " | sudo tee /etc/systemd/system/obied.service.d/obie-directories.conf\n"
	// restore gives the boot step the state directory, and only that.
	restore := func(dir string) string {
		return "  sudo install -d /etc/systemd/system/obied-restore.service.d\n  printf '%s\\n' '[Service]' ReadWritePaths=" + dir +
			" | sudo tee /etc/systemd/system/obied-restore.service.d/obie-directories.conf\n"
	}
	const load = "  sudo systemctl daemon-reload"
	for _, tt := range []struct {
		name, stateDir, auditLog string
		want                     []string // the commands, in order; none: no note
	}{
		{"defaults", ServiceStateDir, DefaultAuditLog, nil},
		{"no audit log", ServiceStateDir, "", nil},
		{"both", "/srv/obie", "/srv/log/audit.jsonl", []string{
			"-m 0700 /srv/obie ", "-m 0750 /srv/log ", dropIn +
				"  printf '%s\\n' '[Service]' ReadWritePaths=/srv/obie ReadWritePaths=/srv/log" + reload + restore("/srv/obie") + load}},
		{"state directory", "/srv/obie", DefaultAuditLog, []string{
			"-m 0700 /srv/obie ", dropIn + "  printf '%s\\n' '[Service]' ReadWritePaths=/srv/obie" + reload + restore("/srv/obie") + load}},
		{"log directory", ServiceStateDir, "/srv/log/audit.jsonl", []string{
			"-m 0750 /srv/log ", dropIn + "  printf '%s\\n' '[Service]' ReadWritePaths=/srv/log" + reload + load}},
		// The state directory stays closed to the group.
		{"one directory for both", "/srv/obie", "/srv/obie/audit.jsonl", []string{
			"-m 0700 /srv/obie ", dropIn + "  printf '%s\\n' '[Service]' ReadWritePaths=/srv/obie" + reload + restore("/srv/obie") + load}},
		{"log in the state directory", ServiceStateDir, ServiceStateDir + "/audit.jsonl", nil},
		{"below the service's own", ServiceStateDir + "/a", ServiceLogsDir + "/b/audit.jsonl", []string{
			"-m 0700 /var/lib/obie/a ", "-m 0750 /var/log/obie/b "}},
		{"quoted for shell and systemd", `/srv/o'b 100%`, "", []string{
			`-m 0700 '/srv/o'\''b 100%' `, `'[Service]' 'ReadWritePaths="/srv/o'\''b 100%%"' | sudo tee `}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			notes := (Answers{StateDir: tt.stateDir, AuditLog: tt.auditLog}).Notes()
			if len(tt.want) == 0 {
				if len(notes) != 0 {
					t.Errorf("notes = %q, want none", notes)
				}
				return
			}
			if len(notes) != 1 {
				t.Fatalf("notes = %q, want one", notes)
			}
			rest := notes[0]
			for _, want := range tt.want {
				_, after, ok := strings.Cut(rest, want)
				if !ok {
					t.Fatalf("note lacks %q in its place:\n%s", want, notes[0])
				}
				rest = after
			}
			if got := strings.Count(notes[0], "install -d -o obie"); got != strings.Count(strings.Join(tt.want, ""), "-m 07") {
				t.Errorf("%d directories to create:\n%s", got, notes[0])
			}
			if strings.Contains(notes[0], "[Service] ReadWritePaths") {
				t.Errorf("the section and its setting share a line, which systemd rejects:\n%s", notes[0])
			}
		})
	}
}

func TestProtects(t *testing.T) {
	a := Defaults()
	p, err := ParsePeerAddress("/ip4/85.10.0.20/tcp/4001/p2p/" + friendID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.AddPeer(p); err != nil {
		t.Fatal(err)
	}
	a.AddAllow(netip.MustParsePrefix("85.10.1.0/24"))
	for addr, want := range map[string]bool{
		"10.1.2.3":   true,  // private, built in
		"85.10.1.99": true,  // allow-list entry
		"85.10.0.20": true,  // a peer's address
		"85.10.0.7":  false, // nothing covers it
	} {
		if got := a.Protects(netip.MustParseAddr(addr)); got != want {
			t.Errorf("Protects(%s) = %v, want %v", addr, got, want)
		}
	}
}
