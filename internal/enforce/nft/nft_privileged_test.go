//go:build privileged && linux

// Integration tests against the kernel. They run in a fresh network
// namespace: TestMain re-executes the test binary under `unshare -rn`
// (or `unshare -n` as root) and skips everything if that is impossible,
// so the host's firewall is never touched. See CONTRIBUTING.md.
package nft

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/testrights"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// netnsEnv marks the re-executed test binary running in its own namespace.
const netnsEnv = "OBIE_TEST_NETNS"

var isolated = os.Getenv(netnsEnv) == "1"

func TestMain(m *testing.M) {
	if !isolated {
		if code, ok := reexecIsolated(); ok {
			os.Exit(code)
		}
	}
	os.Exit(m.Run())
}

// reexecIsolated runs the test binary again in a new network namespace and
// returns its exit code; ok is false if no namespace can be created.
func reexecIsolated() (code int, ok bool) {
	for _, flags := range [][]string{{"-rn"}, {"-n"}} {
		if exec.Command("unshare", append(flags, "true")...).Run() != nil { // #nosec G204 -- fixed arguments.
			continue
		}
		args := append(append(flags, "--"), os.Args...)
		cmd := exec.Command("unshare", args...) // #nosec G204 G702 -- re-executes this test binary.
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), netnsEnv+"=1")
		err := cmd.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), true
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "re-exec in a network namespace: %v\n", err)
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// requireNetns skips tb outside a private network namespace, or fails it in
// CI.
func requireNetns(tb testing.TB) {
	tb.Helper()
	if !isolated {
		testrights.Missing(tb, "cannot create a network namespace (unshare -rn / unshare -n); not touching the host firewall")
	}
}

func newBackend(tb testing.TB, forward bool) *Backend {
	tb.Helper()
	requireNetns(tb)
	b := New(Options{Forward: forward}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	tb.Cleanup(func() { _ = b.Teardown(context.Background()) })
	return b
}

func entry(prefix string, ttl time.Duration) enforce.Entry {
	return enforce.Entry{Prefix: netip.MustParsePrefix(prefix), Expires: time.Now().Add(ttl)}
}

// sample is 3 IPv4 addresses (two adjacent), 2 IPv6 addresses and a CIDR.
func sample() []enforce.Entry {
	return []enforce.Entry{
		entry("192.0.2.1/32", time.Hour),
		entry("192.0.2.2/32", 2*time.Hour),
		entry("198.51.100.7/32", 3*time.Hour),
		entry("2001:db8::1/128", time.Hour),
		entry("2001:db8::2:1/128", 30*time.Minute),
		entry("203.0.113.0/24", 90*time.Minute),
	}
}

// assertEntries checks got against want: the same prefixes, expiries
// within enforce.ExpiryTolerance.
func assertEntries(t *testing.T, got, want []enforce.Entry) {
	t.Helper()
	want = slices.Clone(want)
	slices.SortFunc(want, func(a, b enforce.Entry) int {
		if c := a.Prefix.Addr().Compare(b.Prefix.Addr()); c != 0 {
			return c
		}
		return a.Prefix.Bits() - b.Prefix.Bits()
	})
	if len(got) != len(want) {
		t.Fatalf("listed %d entries %v, want %d %v", len(got), got, len(want), want)
	}
	for i := range got {
		if got[i].Prefix != want[i].Prefix || got[i].Expires.Sub(want[i].Expires).Abs() > enforce.ExpiryTolerance {
			t.Errorf("entry %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func list(t *testing.T, b *Backend) []enforce.Entry {
	t.Helper()
	got, err := b.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return got
}

func TestSetupCreatesTheTable(t *testing.T) {
	b := newBackend(t, true)
	if err := b.Setup(context.Background()); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	conn := &nftables.Conn{}
	tbl, err := findTable(conn)
	if err != nil || tbl == nil {
		t.Fatalf("table inet obie: %v %v", tbl, err)
	}
	sets, err := conn.GetSets(tbl)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sets {
		if !s.Interval || !s.HasTimeout {
			t.Errorf("set %s: interval %v timeout %v, want both", s.Name, s.Interval, s.HasTimeout)
		}
	}
	for _, name := range []string{ChainInput, ChainForward} {
		c, err := conn.ListChain(tbl, name)
		if err != nil {
			t.Fatalf("chain %s: %v", name, err)
		}
		if c.Type != nftables.ChainTypeFilter || *c.Priority != Priority || *c.Policy != nftables.ChainPolicyAccept {
			t.Errorf("chain %s = %+v", name, c)
		}
		rules, err := conn.GetRules(tbl, c)
		if err != nil || len(rules) != 2 {
			t.Fatalf("rules of %s: %d %v", name, len(rules), err)
		}
	}
	ok, err := b.matches(conn, tbl)
	if err != nil || !ok {
		t.Errorf("matches = %v %v, want true", ok, err)
	}
}

func TestApplyListRemove(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	add := sample()
	if err := b.Apply(ctx, add, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertEntries(t, list(t, b), add)
	elems, err := (&nftables.Conn{}).GetSetElements(newSet(table(), families[0]))
	if err != nil {
		t.Fatal(err)
	}
	for _, el := range elems {
		if a, _ := netip.AddrFromSlice(el.Key); !el.IntervalEnd && el.Comment != netip.PrefixFrom(a, 32).String() && el.Comment != "203.0.113.0/24" {
			t.Errorf("start element %v has comment %q, want its prefix", a, el.Comment)
		}
	}

	// Replace one with a new expiry, remove two, in one call.
	moved := entry("192.0.2.2/32", 5*time.Hour)
	if err := b.Apply(ctx, []enforce.Entry{moved}, []enforce.Entry{add[1], add[3], add[5]}); err != nil {
		t.Fatalf("Apply replace/remove: %v", err)
	}
	assertEntries(t, list(t, b), []enforce.Entry{add[0], moved, add[2], add[4]})

	if err := b.Apply(ctx, nil, []enforce.Entry{add[0], moved, add[2], add[4]}); err != nil {
		t.Fatalf("Apply remove all: %v", err)
	}
	assertEntries(t, list(t, b), nil)
}

func TestSetupIsIdempotentAndKeepsEntries(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Apply(ctx, sample(), nil); err != nil {
		t.Fatal(err)
	}
	if err := New(Options{}, b.log).Setup(ctx); err != nil {
		t.Fatalf("second Setup: %v", err)
	}
	assertEntries(t, list(t, b), sample())
}

func TestSetupReplacesADifferentStructure(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	// A stale table inet obie: a set without timeouts and a foreign chain.
	conn := &nftables.Conn{}
	tbl := conn.AddTable(table())
	if err := conn.AddSet(&nftables.Set{Table: tbl, Name: SetV4, KeyType: nftables.TypeIPAddr}, nil); err != nil {
		t.Fatal(err)
	}
	conn.AddChain(&nftables.Chain{Name: "stale", Table: tbl})
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := b.Setup(ctx); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	ok, err := b.matches(conn, table())
	if err != nil || !ok {
		t.Fatalf("after Setup matches = %v %v", ok, err)
	}

	// Enabling the forward chain replaces the table too.
	fwd := New(Options{Forward: true}, b.log)
	if err := fwd.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ListChain(table(), ChainForward); err != nil {
		t.Errorf("forward chain: %v", err)
	}
}

func TestListDetectsDriftAndSetupHeals(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	conn := &nftables.Conn{}
	conn.FlushChain(&nftables.Chain{Name: ChainInput, Table: table()})
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(ctx); !errors.Is(err, ErrDrift) {
		t.Fatalf("List after a flushed chain: %v, want ErrDrift", err)
	}
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	list(t, b)

	if err := b.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(ctx); !errors.Is(err, ErrDrift) {
		t.Fatalf("List without the table: %v, want ErrDrift", err)
	}
}

func TestUnrelatedTableIsUntouched(t *testing.T) {
	b := newBackend(t, true)
	ctx := context.Background()
	conn := &nftables.Conn{}
	other := conn.AddTable(&nftables.Table{Name: "other", Family: nftables.TableFamilyINet})
	set := &nftables.Set{Table: other, Name: SetV4, KeyType: nftables.TypeIPAddr}
	if err := conn.AddSet(set, []nftables.SetElement{{Key: netip.MustParseAddr("192.0.2.9").AsSlice()}}); err != nil {
		t.Fatal(err)
	}
	accept := nftables.ChainPolicyAccept
	chain := conn.AddChain(&nftables.Chain{Name: ChainInput, Table: other, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
	conn.AddRule(&nftables.Rule{Table: other, Chain: chain, Exprs: []expr.Any{&expr.Counter{}}})
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.DelTable(other); _ = conn.Flush() })

	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Apply(ctx, sample(), nil); err != nil {
		t.Fatal(err)
	}
	if err := New(Options{}, b.log).Setup(ctx); err != nil { // replaces inet obie
		t.Fatal(err)
	}
	if err := b.Teardown(ctx); err != nil {
		t.Fatal(err)
	}

	elems, err := conn.GetSetElements(set)
	if err != nil || len(elems) != 1 {
		t.Errorf("elements of inet other %s: %v %v", SetV4, elems, err)
	}
	rules, err := conn.GetRules(other, chain)
	if err != nil || len(rules) != 1 {
		t.Errorf("rules of inet other input: %d %v", len(rules), err)
	}
}

func TestTeardown(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} { // a missing table is no error
		if removed, err := b.Remove(ctx); err != nil || removed != want {
			t.Fatalf("Remove = %v, %v, want %v", removed, err, want)
		}
	}
	if err := b.Teardown(ctx); err != nil {
		t.Fatalf("Teardown without a table: %v", err)
	}
	if tbl, err := findTable(&nftables.Conn{}); err != nil || tbl != nil {
		t.Errorf("table after Teardown: %v %v", tbl, err)
	}
}

// newNetNS creates a network namespace and returns a file descriptor of
// it, closed at the end of tb.
func newNetNS(tb testing.TB) int {
	tb.Helper()
	type result struct {
		fd  int
		err error
	}
	ch := make(chan result, 1)
	go func() {
		// The thread stays locked: it ends with the goroutine instead of
		// running other goroutines in the new namespace.
		runtime.LockOSThread()
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			ch <- result{err: err}
			return
		}
		fd, err := unix.Open("/proc/thread-self/ns/net", unix.O_RDONLY|unix.O_CLOEXEC, 0)
		ch <- result{fd: fd, err: err}
	}()
	r := <-ch
	if r.err != nil {
		tb.Fatalf("create a network namespace: %v", r.err)
	}
	tb.Cleanup(func() { _ = unix.Close(r.fd) })
	return r.fd
}

// TestNetNS programs another network namespace than the process's own.
func TestNetNS(t *testing.T) {
	requireNetns(t)
	fd := newNetNS(t)
	b := New(Options{NetNS: fd}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	want := []enforce.Entry{entry("198.51.100.7/32", time.Hour)}
	if err := b.Apply(ctx, want, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	assertEntries(t, list(t, b), want)
	if tbl, err := findTable(&nftables.Conn{}); err != nil || tbl != nil {
		t.Errorf("table in the process's own namespace: %v %v", tbl, err)
	}
	conn, err := nftables.New(nftables.WithNetNSFd(fd))
	if err != nil {
		t.Fatal(err)
	}
	if tbl, err := findTable(conn); err != nil || tbl == nil {
		t.Errorf("table in the other namespace: %v %v", tbl, err)
	}
	if err := b.Teardown(ctx); err != nil {
		t.Fatalf("Teardown: %v", err)
	}
	if tbl, err := findTable(conn); err != nil || tbl != nil {
		t.Errorf("table in the other namespace after Teardown: %v %v", tbl, err)
	}
}

// TestKernelExpiresEntries checks that the timeout reaches the kernel.
func TestKernelExpiresEntries(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Apply(ctx, []enforce.Entry{entry("192.0.2.1/32", 1500*time.Millisecond), entry("2001:db8::/64", time.Hour)}, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	assertEntries(t, list(t, b), []enforce.Entry{entry("2001:db8::/64", time.Hour)})

	// A range across the expired one fits.
	wide := entry("192.0.2.0/24", time.Hour)
	if err := b.Apply(ctx, []enforce.Entry{wide}, nil); err != nil {
		t.Fatal(err)
	}
	assertEntries(t, list(t, b), []enforce.Entry{wide, entry("2001:db8::/64", time.Hour)})
}

// TestRenewNearExpiry: an applied entry about to expire is replaced with its
// new expiry, also if it expires before the change reaches the kernel. Kernels
// before Linux 6.12 leave the timeout of an entry that is only added again.
func TestRenewNearExpiry(t *testing.T) {
	for _, tt := range []struct {
		name string
		wait time.Duration
	}{{"still applied", 0}, {"expired meanwhile", 700 * time.Millisecond}} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBackend(t, false)
			ctx := context.Background()
			if err := b.Setup(ctx); err != nil {
				t.Fatal(err)
			}
			prefixes := []string{"192.0.2.1/32", "192.0.2.2/32", "198.51.100.0/24", "2001:db8::1/128", "2001:db8:1::/48", "255.255.255.255/32"}
			var add []enforce.Entry
			for _, p := range prefixes {
				add = append(add, entry(p, 600*time.Millisecond))
			}
			lasting := entry("203.0.113.0/24", time.Hour)
			if err := b.Apply(ctx, append(add, lasting), nil); err != nil {
				t.Fatal(err)
			}
			have := list(t, b)
			if len(have) != len(prefixes)+1 {
				t.Fatalf("applied %v", have)
			}
			var renewed, dying []enforce.Entry
			for _, e := range have {
				if e.Prefix != lasting.Prefix {
					dying = append(dying, e)
					renewed = append(renewed, entry(e.Prefix.String(), time.Hour))
				}
			}
			time.Sleep(tt.wait)
			if err := b.Apply(ctx, renewed, dying); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			time.Sleep(time.Second)
			assertEntries(t, list(t, b), append(renewed, lasting))
		})
	}
}

// loopback brings up the loopback interface with the IPv6 addresses addrs.
func loopback(t *testing.T, addrs ...string) {
	t.Helper()
	commands := [][]string{{"link", "set", "lo", "up"}}
	for _, a := range addrs {
		commands = append(commands, []string{"addr", "replace", a + "/128", "dev", "lo", "nodad"})
	}
	for _, args := range commands {
		if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil { // #nosec G204 -- fixed arguments.
			testrights.Missing(t, "ip %v: %v %s", args, err, out)
		}
	}
}

// flow is an address that sends to itself.
type flow struct {
	in  net.PacketConn
	out net.Conn
}

// openFlow opens the flow of addr, which must not be blocked yet, and checks
// that a packet arrives.
func openFlow(t *testing.T, addr string) flow {
	t.Helper()
	in, err := net.ListenPacket("udp", net.JoinHostPort(addr, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	// A new address may not take the first packets of a socket.
	for tries := 0; ; tries++ {
		out, err := (&net.Dialer{LocalAddr: &net.UDPAddr{IP: net.ParseIP(addr)}}).Dial("udp", in.LocalAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = out.Close() })
		if _, err := out.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		_ = in.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, _, err = in.ReadFrom(make([]byte, 8)); err == nil {
			return flow{in, out}
		} else if tries == 20 {
			t.Fatalf("no packet from %s arrives before it is blocked: %v", addr, err)
		}
	}
}

// arrived counts the packets that wait to be read.
func (f flow) arrived() (n int) {
	for {
		_ = f.in.SetReadDeadline(time.Now().Add(10 * time.Millisecond))
		if _, _, err := f.in.ReadFrom(make([]byte, 8)); err != nil {
			return n
		}
		n++
	}
}

// TestRenewWithoutAGap sends from blocked addresses and ranges past the old
// end of their blocks: nothing gets through while they are renewed, and
// every packet is counted.
func TestRenewWithoutAGap(t *testing.T) {
	b := newBackend(t, false)
	loopback(t, "2001:db8:1::1")
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	// The prefixes, and an address in each that sends to itself.
	sources := map[string]string{"127.0.0.2/32": "127.0.0.2", "127.1.0.0/16": "127.1.0.1", "::1/128": "::1", "2001:db8:1::/48": "2001:db8:1::1"}
	var flows []flow
	for _, addr := range sources {
		flows = append(flows, openFlow(t, addr))
	}
	var entries []enforce.Entry
	for p := range sources {
		entries = append(entries, entry(p, 1500*time.Millisecond))
	}
	if err := b.Apply(ctx, entries, nil); err != nil {
		t.Fatal(err)
	}
	var sent uint64
	send := func(d time.Duration) {
		t.Helper()
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(time.Millisecond) {
			for _, f := range flows {
				if _, err := f.out.Write([]byte("x")); err != nil {
					t.Fatal(err)
				}
			}
			sent++
		}
	}
	send(700 * time.Millisecond)
	have := list(t, b)
	first := b.Reading()
	var renewed []enforce.Entry
	for _, e := range have {
		if e.Dropped.Packets != sent {
			t.Errorf("%s dropped %d packets of %d", e.Prefix, e.Dropped.Packets, sent)
		}
		renewed = append(renewed, entry(e.Prefix.String(), time.Hour))
	}
	before := sent
	if err := b.Apply(ctx, renewed, have); err != nil {
		t.Fatal(err)
	}
	send(1500 * time.Millisecond)
	for _, e := range list(t, b) {
		if e.Dropped.Packets != sent-before {
			t.Errorf("%s dropped %d packets of %d since it was renewed", e.Prefix, e.Dropped.Packets, sent-before)
		}
	}
	last, n := b.Reading(), 2*(sent-before)
	if got4, got6 := last.IPv4.Packets-first.IPv4.Packets, last.IPv6.Packets-first.IPv6.Packets; got4 != n || got6 != n {
		t.Errorf("the rules dropped %d and %d packets since then, want %d", got4, got6, n)
	}
	for _, f := range flows {
		if n := f.arrived(); n > 0 {
			t.Errorf("%d packets from %s got through", n, f.in.LocalAddr())
		}
	}
}

// TestWiderBlockWithoutAGap sends from addresses whose own blocks are in their
// last seconds when a range that contains them is blocked, until long after
// the own blocks have ended: the rules drop every packet.
func TestWiderBlockWithoutAGap(t *testing.T) {
	b := newBackend(t, false)
	loopback(t, "2001:db8:2::", "2001:db8:2::ffff")
	log := slog.New(slog.DiscardHandler)
	var rec *enforce.Reconciler
	gate := enforce.NewGate(config.ModeEnforce, func() { rec.Trigger() }, log)
	rec = enforce.NewReconciler(gate, b, enforce.Options{MaxEntries: 100, Interval: time.Hour}, log)
	block := func(prefix string, ends time.Time) {
		ind := obieproto.Indicator{Kind: obieproto.KindCIDR, Value: prefix}
		gate.Handle(decision.Change{Type: decision.ChangeAdded, Key: ind.Key(), Decision: decision.Decision{Indicator: ind,
			State: decision.StateBlock, Score: 1, ExpiresAt: ends}})
	}
	// The first and the last address of a range share a border with it.
	addrs := []string{"127.2.0.0", "127.2.0.255", "2001:db8:2::", "2001:db8:2::ffff"}
	var flows []flow
	for _, a := range addrs {
		flows = append(flows, openFlow(t, a))
	}
	ends := time.Now().Add(enforce.ExpiryTolerance - time.Second)
	for _, a := range addrs {
		addr := netip.MustParseAddr(a)
		block(netip.PrefixFrom(addr, addr.BitLen()).String(), ends)
	}
	if err := rec.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rec.Stop(context.Background()) })
	for start := time.Now(); rec.Status().Applied != len(addrs); time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > 2*time.Second {
			t.Fatalf("not applied: %+v", rec.Status())
		}
	}
	want := []enforce.Entry{entry("127.2.0.0/24", time.Hour), entry("2001:db8:2::/112", time.Hour)}
	for _, e := range want {
		block(e.Prefix.String(), e.Expires)
	}
	var sent uint64
	for time.Now().Before(ends.Add(enforce.ExpiryTolerance)) {
		for _, f := range flows {
			if _, err := f.out.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		sent++
		time.Sleep(time.Millisecond)
	}
	through := 0
	for _, f := range flows {
		through += f.arrived()
	}
	if err := rec.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertEntries(t, list(t, b), want)
	r := b.Reading()
	t.Logf("sent %d packets per family, dropped %d (IPv4) and %d (IPv6)", 2*sent, r.IPv4.Packets, r.IPv6.Packets)
	if r.IPv4.Packets != 2*sent || r.IPv6.Packets != 2*sent || through > 0 {
		t.Errorf("sent %d packets per family, dropped %d (IPv4) and %d (IPv6), %d arrived", 2*sent, r.IPv4.Packets, r.IPv6.Packets, through)
	}
}

// TestReplaceNearExpiry: entries about to expire make room for a range that
// contains them, or for one inside them, also if they expire before the change
// reaches the kernel.
func TestReplaceNearExpiry(t *testing.T) {
	const brief = 600 * time.Millisecond
	for _, tt := range []struct {
		name             string
		dying, live, add []string
	}{
		{"a wider range", []string{"192.0.2.0/32", "192.0.2.7/32", "192.0.2.255/32", "2001:db8::/128", "2001:db8::ffff/128"},
			[]string{"192.0.2.8/31", "192.0.3.0/24"}, []string{"192.0.2.0/24", "2001:db8::/112"}},
		{"ranges inside", []string{"192.0.2.0/24", "2001:db8::/64"}, []string{"192.0.3.0/32"},
			[]string{"192.0.2.0/32", "192.0.2.128/25", "2001:db8::/128", "2001:db8::ffff:ffff:ffff:ffff/128"}},
		{"at the top of the address space", []string{"255.255.255.255/32", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff/128"}, nil,
			[]string{"255.255.255.0/24", "ffff::/16"}},
	} {
		for wait, when := range map[time.Duration]string{0: "still applied", brief + 100*time.Millisecond: "expired meanwhile"} {
			t.Run(tt.name+", "+when, func(t *testing.T) {
				b := newBackend(t, false)
				ctx := context.Background()
				if err := b.Setup(ctx); err != nil {
					t.Fatal(err)
				}
				var before, add, want []enforce.Entry
				for _, p := range tt.dying {
					before = append(before, entry(p, brief))
				}
				for _, p := range tt.live {
					before = append(before, entry(p, time.Hour))
				}
				if err := b.Apply(ctx, before, nil); err != nil {
					t.Fatal(err)
				}
				var remove []enforce.Entry
				for _, p := range tt.add {
					add = append(add, entry(p, time.Hour))
				}
				for _, h := range list(t, b) {
					if slices.ContainsFunc(add, func(a enforce.Entry) bool { return a.Prefix.Overlaps(h.Prefix) }) {
						remove = append(remove, h)
					} else {
						want = append(want, h)
					}
				}
				time.Sleep(wait)
				if err := b.Apply(ctx, add, remove); err != nil {
					t.Fatalf("Apply: %v", err)
				}
				time.Sleep(brief)
				assertEntries(t, list(t, b), append(want, add...))
			})
		}
	}
}

// TestBlocksTraffic sends UDP over the loopback from a blocked source and
// checks that it is dropped and counted.
func TestBlocksTraffic(t *testing.T) {
	b := newBackend(t, false)
	if err := exec.Command("ip", "link", "set", "lo", "up").Run(); err != nil {
		testrights.Missing(t, "cannot bring up lo: %v", err)
	}
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pc.Close() }()
	send := func() bool {
		c, err := net.Dial("udp4", pc.LocalAddr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		_ = pc.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		_, _, err = pc.ReadFrom(make([]byte, 8))
		return err == nil
	}
	if !send() {
		t.Fatal("packet lost before blocking")
	}
	if err := b.Apply(ctx, []enforce.Entry{entry("127.0.0.0/8", time.Hour)}, nil); err != nil {
		t.Fatal(err)
	}
	if send() {
		t.Fatal("packet from a blocked source delivered")
	}
	conn := &nftables.Conn{}
	rules, err := conn.GetRules(table(), &nftables.Chain{Name: ChainInput, Table: table()})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rules[0].Exprs {
		if c, ok := e.(*expr.Counter); ok && c.Packets == 0 {
			t.Error("ip saddr @obie_v4 counter is 0")
		}
	}
}

// count reads the entries once more and returns what the one of prefix
// counted, and the reading.
func count(t *testing.T, b *Backend, prefix string) (enforce.Count, enforce.Reading) {
	t.Helper()
	for _, e := range list(t, b) {
		if e.Prefix == netip.MustParsePrefix(prefix) {
			return e.Dropped, b.Reading()
		}
	}
	t.Fatalf("%s is not applied", prefix)
	return enforce.Count{}, enforce.Reading{}
}

// TestCountsPerEntry: every entry counts what it drops, its family's rules
// all of it; a replaced entry begins at zero, a renewed one goes on, and a
// new table says so once.
func TestCountsPerEntry(t *testing.T) {
	b := newBackend(t, true)
	if err := exec.Command("ip", "link", "set", "lo", "up").Run(); err != nil {
		testrights.Missing(t, "cannot bring up lo: %v", err)
	}
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	v4, v6 := entry("127.0.0.0/8", time.Hour), entry("::1/128", time.Hour)
	if err := b.Apply(ctx, []enforce.Entry{v4, entry("192.0.2.1/32", time.Hour), v6}, nil); err != nil {
		t.Fatal(err)
	}
	send := func(network, addr string, n int) {
		t.Helper()
		c, err := net.Dial(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		for range n {
			if _, err := c.Write(make([]byte, 72)); err != nil {
				t.Fatal(err)
			}
		}
	}
	send("udp4", "127.0.0.1:9", 3)
	send("udp6", "[::1]:9", 2)
	want := func(when string, c4, c6 uint64, r4, r6 uint64) {
		t.Helper()
		got4, _ := count(t, b, "127.0.0.0/8")
		got6, r := count(t, b, "::1/128")
		if got4 != (enforce.Count{Packets: c4, Bytes: 100 * c4}) || got6 != (enforce.Count{Packets: c6, Bytes: 120 * c6}) {
			t.Errorf("%s: entries counted %+v and %+v, want %d and %d packets", when, got4, got6, c4, c6)
		}
		if r.IPv4 != (enforce.Count{Packets: r4, Bytes: 100 * r4}) || r.IPv6 != (enforce.Count{Packets: r6, Bytes: 120 * r6}) || !r.PerEntry {
			t.Errorf("%s: reading = %+v, want %d and %d packets", when, r, r4, r6)
		}
	}
	want("after sending", 3, 2, 3, 2)
	if c, _ := count(t, b, "192.0.2.1/32"); c != (enforce.Count{}) {
		t.Errorf("an entry nothing came from counted %+v", c)
	}
	if err := b.Apply(ctx, []enforce.Entry{v4, v6}, []enforce.Entry{v4}); err != nil {
		t.Fatal(err)
	}
	send("udp4", "127.0.0.1:9", 1)
	want("one replaced, one renewed", 1, 2, 4, 2)

	again := New(Options{Forward: true}, b.log) // obied restarts
	if err := again.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	b = again
	if _, r := count(t, b, "::1/128"); r.New {
		t.Error("a table in use was reported as new")
	}
	if err := b.Teardown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	list(t, b)
	if r := b.Reading(); !r.New || r.IPv4 != (enforce.Count{}) {
		t.Errorf("reading of a new table = %+v", r)
	}
	if list(t, b); b.Reading().New {
		t.Error("the table was reported as new twice")
	}
}

// TestTableOfAnEarlierVersion: a table whose entries do not count is
// replaced once.
func TestTableOfAnEarlierVersion(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	conn := &nftables.Conn{}
	tbl := conn.AddTable(table())
	var sets []*nftables.Set
	for _, f := range families {
		s := newSet(tbl, f)
		s.Counter = false
		if err := conn.AddSet(s, nil); err != nil {
			t.Fatal(err)
		}
		sets = append(sets, s)
	}
	for _, c := range b.chains(tbl) {
		conn.AddChain(c)
		for i, f := range families {
			conn.AddRule(&nftables.Rule{Table: tbl, Chain: c, Exprs: ruleExprs(f, sets[i].ID)})
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(ctx); !errors.Is(err, ErrDrift) {
		t.Fatalf("List = %v, want ErrDrift", err)
	}
	for _, isNew := range []bool{true, false} {
		if err := b.Setup(ctx); err != nil {
			t.Fatal(err)
		}
		if err := b.Apply(ctx, sample(), nil); err != nil {
			t.Fatal(err)
		}
		assertEntries(t, list(t, b), sample())
		if r := b.Reading(); r.New != isNew || !r.PerEntry {
			t.Errorf("reading = %+v, want a new table: %v", r, isNew)
		}
	}
}

// entries100k returns 100,000 distinct IPv4 addresses, every other one of
// 10.0.0.0/8, and a few IPv6 ranges.
func entries100k() []enforce.Entry {
	out := make([]enforce.Entry, 0, 100_000)
	exp := time.Now().Add(time.Hour)
	for i := range 99_000 {
		a := netip.AddrFrom4([4]byte{10, byte(i >> 15), byte(i >> 7), byte(i<<1) & 0xfe})
		out = append(out, enforce.Entry{Prefix: netip.PrefixFrom(a, 32), Expires: exp})
	}
	for i := range 1_000 {
		a := netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, byte(i >> 8), byte(i)})
		out = append(out, enforce.Entry{Prefix: netip.PrefixFrom(a, 48), Expires: exp})
	}
	return out
}

func TestApply100kUnder5s(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	entries := entries100k()
	start := time.Now()
	if err := b.Apply(ctx, entries, nil); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	took := time.Since(start)
	t.Logf("applied %d entries in %v", len(entries), took)
	if took >= 5*time.Second {
		t.Errorf("applying 100k entries took %v, want < 5s", took)
	}
	if got := list(t, b); len(got) != len(entries) {
		t.Errorf("listed %d entries, want %d", len(got), len(entries))
	}
}

// TestReplaceAndRemove100k replaces every one of 100k entries in one
// Apply, then removes them all: one ack per message must fit.
func TestReplaceAndRemove100k(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	old := entries100k()
	if err := b.Apply(ctx, old, nil); err != nil {
		t.Fatal(err)
	}
	renewed := entries100k()
	for i := range renewed {
		renewed[i].Expires = renewed[i].Expires.Add(time.Hour)
	}
	start := time.Now()
	if err := b.Apply(ctx, renewed, old); err != nil {
		t.Fatalf("replace all: %v", err)
	}
	applying := time.Since(start)
	start = time.Now()
	got := list(t, b)
	listing := time.Since(start)
	t.Logf("replaced %d entries in %v, listed them in %v", len(renewed), applying, listing)
	if len(got) != len(renewed) {
		t.Fatalf("after replace: %d entries, want %d", len(got), len(renewed))
	}
	// The kernel counts time left, not a time of day: from when it adds an
	// entry, which delays the expiry by at most the time Apply took, to when
	// it reads the entry, which List counts from its start. On a loaded
	// machine both take longer than enforce.ExpiryTolerance.
	if off := got[0].Expires.Sub(renewed[0].Expires); off < -listing-enforce.ExpiryTolerance || off > applying+enforce.ExpiryTolerance {
		t.Fatalf("after replace: the first entry %v expires %v off, want %v", got[0], off, renewed[0].Expires)
	}
	if err := b.Apply(ctx, nil, renewed); err != nil {
		t.Fatalf("remove all: %v", err)
	}
	if got := list(t, b); len(got) != 0 {
		t.Errorf("after remove: %d entries", len(got))
	}
}

// TestForeignElementIsReplaced: a range obied cannot have added makes
// List fail with ErrDrift, and Setup replaces the table.
func TestForeignElementIsReplaced(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	conn := &nftables.Conn{}
	err := conn.SetAddElements(newSet(table(), families[0]), []nftables.SetElement{
		{Key: netip.MustParseAddr("192.0.2.1").AsSlice(), Timeout: time.Hour},
		{Key: netip.MustParseAddr("192.0.2.4").AsSlice(), IntervalEnd: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.List(ctx); !errors.Is(err, ErrDrift) {
		t.Fatalf("List with a foreign range: %v, want ErrDrift", err)
	}
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	assertEntries(t, list(t, b), nil)
}

// TestDormantTableIsReplaced: a table with flags (dormant filters
// nothing) does not count as set up. Needs the nft tool to set the flag.
func TestDormantTableIsReplaced(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	// google/nftables always sends flags 0; set them with the nft tool.
	if out, err := exec.Command("nft", "add table inet "+Table+" { flags dormant; }").CombinedOutput(); err != nil {
		testrights.Missing(t, "nft: %v %s", err, out)
	}
	conn := &nftables.Conn{}
	if _, err := b.List(ctx); !errors.Is(err, ErrDrift) {
		t.Fatalf("List of a dormant table: %v, want ErrDrift", err)
	}
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if tbl, err := findTable(conn); err != nil || tbl.Flags != 0 {
		t.Errorf("table after Setup: %+v %v", tbl, err)
	}
}

// TestRenew100kNearExpiry renews 100k entries that are all about to expire,
// each of which takes an addition more than in TestReplaceAndRemove100k.
func TestRenew100kNearExpiry(t *testing.T) {
	b := newBackend(t, false)
	ctx := context.Background()
	if err := b.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	old := entries100k()
	if err := b.Apply(ctx, old, nil); err != nil {
		t.Fatal(err)
	}
	dying, renewed := slices.Clone(old), slices.Clone(old)
	for i := range old {
		dying[i].Expires = time.Now().Add(time.Second)
		renewed[i].Expires = old[i].Expires.Add(time.Hour)
	}
	start := time.Now()
	if err := b.Apply(ctx, renewed, dying); err != nil {
		t.Fatalf("renew all: %v", err)
	}
	took := time.Since(start)
	t.Logf("renewed %d entries in %v", len(renewed), took)
	if took >= 5*time.Second {
		t.Errorf("renewing 100k entries took %v, want < 5s", took)
	}
	got := list(t, b)
	if len(got) != len(renewed) || !got[0].Expires.After(old[0].Expires) || !got[len(got)-1].Expires.After(old[0].Expires) {
		t.Fatalf("after renewing: %d entries, first %v, last %v", len(got), got[0], got[len(got)-1])
	}
}

func BenchmarkApply100k(b *testing.B) {
	be := newBackend(b, false)
	ctx := context.Background()
	entries := entries100k()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		if err := be.Teardown(ctx); err != nil {
			b.Fatal(err)
		}
		if err := be.Setup(ctx); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := be.Apply(ctx, entries, nil); err != nil {
			b.Fatal(err)
		}
	}
}
