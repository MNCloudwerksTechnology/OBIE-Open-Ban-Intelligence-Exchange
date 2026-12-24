package external

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// side records what it is handed.
type side struct {
	mu     sync.Mutex
	peers  int
	fail   bool
	passed []string
}

func (s *side) Pass(_ context.Context, ev *obieproto.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("broken")
	}
	s.passed = append(s.passed, ev.ID)
	return nil
}

func (s *side) TopicPeers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peers
}

func (s *side) set(peers int, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peers, s.fail = peers, fail
}

func (s *side) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.passed)
}

// brokenLedger refuses to record while broken.
type brokenLedger struct {
	*store.DB
	broken bool
}

func (l *brokenLedger) SaveCrossing(way store.Way, ev *obieproto.Event, waiting, tried bool) error {
	if l.broken {
		return store.ErrDiskFull
	}
	return l.DB.SaveCrossing(way, ev, waiting, tried)
}

// hub is a node's store with an exchange on it and two recording sides.
type hub struct {
	t           *testing.T
	db          *brokenLedger
	x           *Exchange
	mesh, peers *side
	policy      Policy
	names       map[string]string
	count       int
}

const (
	alice = "alice" // opted in
	bob   = "bob"   // did not
	paul  = "paul"  // an external peer
)

var ids = map[string]string{}

func init() {
	for _, name := range []string{alice, bob, paul} {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			panic(err)
		}
		if ids[name], err = obieproto.PeerIDFromPublicKey(pub); err != nil {
			panic(err)
		}
	}
}

func newHub(t *testing.T, export config.ExportPolicy, imports bool) *hub {
	t.Helper()
	h := &hub{t: t, mesh: &side{peers: 1}, peers: &side{peers: 1}, names: map[string]string{},
		policy: Policy{Export: export, Import: imports, OptedIn: map[string]bool{ids[alice]: true}, Peers: map[string]bool{ids[paul]: true}}}
	h.db = &brokenLedger{DB: store.New(t.TempDir(), discard(), store.Options{Trusted: []string{ids[alice], ids[bob], ids[paul]}})}
	if err := h.db.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.start()
	t.Cleanup(func() {
		if err := errors.Join(h.x.Stop(context.Background()), h.db.Stop(context.Background())); err != nil {
			t.Error(err)
		}
	})
	return h
}

func (h *hub) start() {
	h.t.Helper()
	cfg := config.Default()
	h.x = New(Options{Ledger: h.db, Policy: h.policy, RateLimit: cfg.Mesh.RateLimit, SendLimit: cfg.Mesh.SendLimit}, discard())
	h.x.Connect(h.mesh, h.peers)
	if err := h.x.Start(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

// restart stops the exchange and the store and starts both again.
func (h *hub) restart() {
	h.t.Helper()
	if err := errors.Join(h.x.Stop(context.Background()), h.db.Stop(context.Background()), h.db.Start(context.Background())); err != nil {
		h.t.Fatal(err)
	}
	h.start()
}

// event returns an event of publisher on the address n, a revocation if
// revokes is set.
func (h *hub) event(name, publisher string, n int, revokes *obieproto.Event) *obieproto.Event {
	now := time.Now().Add(time.Duration(h.count) * time.Millisecond)
	h.count++
	ev := &obieproto.Event{ID: obieproto.NewID(now), Spec: obieproto.Spec, Type: obieproto.TypeVerdict, IssuedAt: obieproto.NewTimestamp(now),
		Indicator: obieproto.Indicator{Kind: obieproto.KindIPv4, Value: fmt.Sprintf("85.0.0.%d", n), Scope: "/32"}, Publisher: obieproto.Publisher{PeerID: ids[publisher]}}
	if revokes != nil {
		ev.Type, ev.Revokes, ev.Reason = obieproto.TypeRevoke, revokes.ID, "false_positive"
	} else {
		ev.Protocol, ev.Evidence = "ssh", &obieproto.Evidence{Events: 1, Reason: "password_bruteforce"}
		ev.Verdict = &obieproto.Verdict{SuggestedAction: obieproto.ActionBan, Confidence: 1, TTLSeconds: 3600}
	}
	h.names[ev.ID] = name
	return ev
}

// store puts ev into the store like the mesh, or like the external peers if
// they signed it, and tells the exchange.
func (h *hub) store(ev *obieproto.Event) {
	h.t.Helper()
	if ok, err := h.db.Put(ev); err != nil || !ok {
		h.t.Fatalf("Put(%s) = %v, %v", h.names[ev.ID], ok, err)
	}
	if ev.Publisher.PeerID == ids[paul] {
		h.x.FromPeers(ev)
	} else {
		h.x.FromMesh(ev)
	}
}

// verdict stores a verdict, withdraw the withdrawal of v.
func (h *hub) verdict(name, publisher string, n int) *obieproto.Event {
	h.t.Helper()
	ev := h.event(name, publisher, n, nil)
	h.store(ev)
	return ev
}

func (h *hub) withdraw(name string, v *obieproto.Event) {
	h.t.Helper()
	publisher := ""
	for p, id := range ids {
		if id == v.Publisher.PeerID {
			publisher = p
		}
	}
	r := h.event(name, publisher, 0, v)
	r.Indicator = v.Indicator
	h.store(r)
}

func (h *hub) setPolicy(change func(*Policy)) {
	change(&h.policy)
	h.x.SetPolicy(h.policy)
}

// want checks what the sides got, in order, once nothing waits any more.
func (h *hub) want(s *side, names ...string) {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for h.x.out.waiting()+h.x.in.waiting() > 0 {
		if time.Now().After(deadline) {
			h.t.Fatalf("still waiting: %s", h.x.Detail())
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := []string{}
	for _, id := range s.got() {
		got = append(got, h.names[id])
	}
	if !slices.Equal(got, append([]string{}, names...)) {
		h.t.Errorf("passed %v, want %v", got, names)
	}
}

func TestPolicyDecidesWhatPasses(t *testing.T) {
	for _, tt := range []struct {
		export   config.ExportPolicy
		imports  bool
		out, in  []string
		wantText string
	}{
		{config.ExportNone, false, nil, nil, "export none"},
		{config.ExportOptedIn, false, []string{"a", "a-"}, nil, "export opted_in"},
		{config.ExportAll, false, []string{"a", "b", "a-", "b-"}, nil, "import off"},
		{config.ExportNone, true, nil, []string{"p", "p-"}, "import on"},
	} {
		t.Run(fmt.Sprint(tt.export, tt.imports), func(t *testing.T) {
			h := newHub(t, tt.export, tt.imports)
			a, b, p := h.verdict("a", alice, 1), h.verdict("b", bob, 2), h.verdict("p", paul, 3)
			h.want(h.peers, slices.DeleteFunc(slices.Clone(tt.out), func(s string) bool { return strings.HasSuffix(s, "-") })...)
			h.withdraw("a-", a)
			h.withdraw("b-", b)
			h.withdraw("p-", p)
			if len(tt.out) != 4 { // else the order of two publishers is open
				h.want(h.peers, tt.out...)
			}
			h.want(h.mesh, tt.in...)
			if got := h.x.Detail(); !strings.Contains(got, tt.wantText) {
				t.Errorf("Detail = %q", got)
			}
		})
	}
}

// TestWithdrawalFollowsItsVerdict: whatever happens in between, the peers
// that got a verdict get its withdrawal, and those that did not get neither.
func TestWithdrawalFollowsItsVerdict(t *testing.T) {
	optOut := func(p *Policy) { p.OptedIn = nil }
	t.Run("after the opt-in ended", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		a := h.verdict("a", alice, 1)
		h.want(h.peers, "a")
		h.setPolicy(optOut)
		h.verdict("late", alice, 2)
		h.restart()
		h.withdraw("a-", a)
		h.want(h.peers, "a", "a-")
	})
	t.Run("the opt-in ended while it waits", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		h.peers.set(0, false)
		a := h.verdict("a", alice, 1)
		h.setPolicy(optOut)
		h.withdraw("a-", a)
		h.peers.set(1, false)
		h.want(h.peers)
	})
	t.Run("both wait over a restart", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		h.peers.set(0, false)
		a := h.verdict("a", alice, 1)
		h.withdraw("a-", a)
		h.restart()
		h.peers.set(1, false)
		h.want(h.peers, "a", "a-")
	})
	t.Run("sent but maybe not recorded", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		h.peers.set(1, true) // handing it over fails, or seems to
		a := h.verdict("a", alice, 1)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if c, err := h.db.Crossing(store.WayOut, a.ID); err == nil && c.Tried {
				break
			} else if time.Now().After(deadline) {
				t.Fatal("never tried")
			}
		}
		h.setPolicy(optOut)
		h.withdraw("a-", a)
		h.peers.set(1, false)
		h.want(h.peers, "a-")
	})
	t.Run("overtaking its verdict", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		a := h.event("a", alice, 1, nil)
		r := h.event("a-", alice, 1, a)
		for _, ev := range []*obieproto.Event{a, r} {
			if _, err := h.db.Put(ev); err != nil {
				t.Fatal(err)
			}
		}
		h.x.FromMesh(r)
		h.x.FromMesh(a)
		h.want(h.peers, "a", "a-")
	})
	t.Run("by somebody else", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		a := h.verdict("a", alice, 1)
		h.want(h.peers, "a")
		forged := h.event("forged", bob, 1, a)
		if h.x.WithdrawsExported(forged) {
			t.Error("bob withdraws the verdict of alice")
		}
		h.x.FromMesh(forged)
		h.want(h.peers, "a")
	})
	t.Run("the verdict cannot be recorded", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		h.db.broken = true
		a := h.verdict("a", alice, 1)
		h.want(h.peers)
		h.withdraw("a-", a)
		h.want(h.peers)
	})
	t.Run("the withdrawal cannot be recorded", func(t *testing.T) {
		h := newHub(t, config.ExportOptedIn, false)
		a := h.verdict("a", alice, 1)
		h.want(h.peers, "a")
		h.db.broken = true
		h.withdraw("a-", a)
		h.want(h.peers, "a", "a-")
	})
	t.Run("import switched off", func(t *testing.T) {
		h := newHub(t, config.ExportNone, true)
		p := h.verdict("p", paul, 1)
		h.want(h.mesh, "p")
		h.setPolicy(func(p *Policy) { p.Import = false })
		if h.x.Imports() || !h.x.WithdrawsImported(h.event("p-", paul, 1, p)) {
			t.Error("its withdrawal is not taken in")
		}
		h.withdraw("p-", p)
		h.want(h.mesh, "p", "p-")
	})
}

// TestErasedVerdictsDoNotPass: an erasure also ends the wait.
func TestErasedVerdictsDoNotPass(t *testing.T) {
	h := newHub(t, config.ExportOptedIn, false)
	h.peers.set(0, false)
	h.verdict("a", alice, 1)
	if _, err := h.db.Erase(func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	h.peers.set(1, false)
	h.want(h.peers)
}

// TestOnePublisherDoesNotHoldUpOthers: each publisher is paced on its own,
// and a withdrawal of what passed overtakes what waits.
func TestOnePublisherDoesNotHoldUpOthers(t *testing.T) {
	h := newHub(t, config.ExportAll, false)
	first := h.verdict("first", alice, 1)
	h.want(h.peers, "first")
	h.peers.set(0, false)
	for i := range 40 {
		h.verdict(fmt.Sprintf("a%d", i), alice, 2+i)
	}
	h.withdraw("first-", first)
	h.verdict("b", bob, 200)
	h.peers.set(1, false)
	deadline := time.Now().Add(5 * time.Second)
	// Whose turn it is first is open, so wait for both.
	passed := func(name string) bool {
		return slices.ContainsFunc(h.peers.got(), func(id string) bool { return h.names[id] == name })
	}
	for !passed("b") || !passed("first-") {
		if time.Now().After(deadline) {
			t.Fatal("the verdict of bob or the withdrawal does not pass")
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := h.peers.got()
	if n := len(got); n > 30 {
		t.Errorf("%d events passed before the verdict of bob and the withdrawal", n)
	}
	if i := slices.IndexFunc(got, func(id string) bool { return h.names[id] == "first-" }); i != 1 && i != 2 {
		t.Errorf("the withdrawal passed as number %d", i)
	}
}

// TestPolicyReadsEveryFormOfAPeerID: events name a publisher in one form, the
// configuration may use the other.
func TestPolicyReadsEveryFormOfAPeerID(t *testing.T) {
	id, err := peer.Decode(ids[alice])
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.External.Export = config.ExportOptedIn
	cfg.Trust.Publishers = []config.Publisher{{PeerID: peer.ToCid(id).String(), Export: true}, {PeerID: ids[bob]}}
	if p := PolicyOf(&cfg); !p.exports(ids[alice]) || p.exports(ids[bob]) {
		t.Errorf("policy = %+v", p)
	}
	// What another hub took in from somebody else does not go out here.
	cfg.External.Export = config.ExportAll
	cfg.Trust.Publishers[1].External = true
	if p := PolicyOf(&cfg); !p.exports(ids[alice]) || p.exports(ids[bob]) {
		t.Errorf("export all: policy = %+v", p)
	}
}
