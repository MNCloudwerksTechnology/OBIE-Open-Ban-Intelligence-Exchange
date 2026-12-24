//go:build capacity && linux

package capacity

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/identity"
)

// The measurement; `make capacity` sets the most important ones.
var (
	binDir     = flag.String("capacity.bin", "../../bin", "directory holding the obied binary to measure (make build)")
	clients    = flag.Int("capacity.clients", 1000, "servers connected to the hubs")
	hubs       = flag.Int("capacity.hubs", 2, "hubs every server is connected to")
	steady     = flag.Duration("capacity.for", 5*time.Minute, "how long the fleet is measured in steady operation")
	lost       = flag.Duration("capacity.lost", 0, "then the first hub is killed for this long, and measured for twice as long after its return; 0 for never")
	rate       = flag.Float64("capacity.rate", 5, "events per second of the whole fleet")
	burst      = flag.Int("capacity.burst", 0, "servers that also report at the same moment, every -capacity.burst-every")
	burstEvery = flag.Duration("capacity.burst-every", 30*time.Second, "time between two bursts")
	delay      = flag.Duration("capacity.delay", 10*time.Millisecond, "network delay between a server and a hub, in each direction")
	joinIn     = flag.Duration("capacity.join", 20*time.Second, "time over which the servers start")
	gomaxprocs = flag.Int("capacity.gomaxprocs", 2, "GOMAXPROCS of every hub: the CPUs of the host it models")
	closed     = flag.Bool("capacity.closed", true, "the hubs list the servers in a roster and admit no others")
	meshConfig = flag.String("capacity.mesh", "connections: {low: 1200, high: 1500, max_inbound: 2000}, relay_peers: 2000",
		"the hubs' further mesh settings, as the inside of a YAML flow mapping")
	outFile = flag.String("capacity.out", "", "file the results are also written to, as Markdown")
)

// settle is how long the events of a phase may still arrive after it.
const settle = 10 * time.Second

// hub is one obied process in its network namespace.
type hub struct {
	index  int
	dir    string
	peerID string
	cmd    *exec.Cmd
	done   chan struct{}
}

// addr is where the hub listens.
func (h *hub) addr() string { return fmt.Sprintf("/ip4/%s/tcp/4001", hubAddr(h.index)) }

// phase is a part of the measurement.
type phase struct {
	name    string
	took    time.Duration
	latency histogram
	// before are the hubs' and clients' counters when it started.
	before      []usage
	disconnects int64
}

// usage is what a hub has used, or uses, at a moment.
type usage struct {
	up                         bool
	cpu                        time.Duration
	rss, peak                  uint64
	fds                        int
	received, sent             uint64
	peers, trimmed, refused    float64
	verdicts, dropped, limited float64
	reserved                   float64
}

// TestCapacity connects -capacity.clients servers to -capacity.hubs hubs,
// lets them report and withdraw addresses, and counts what reached whom and
// what each hub needed. It reports what it measures; it fails if a hub
// refused or trimmed a connection or if delivery stayed below 99.9 %.
func TestCapacity(t *testing.T) {
	obied, err := filepath.Abs(filepath.Join(*binDir, "obied"))
	if err != nil {
		t.Fatal(err)
	}
	version, err := exec.Command(obied, "--version").Output() // #nosec G204 -- the tester chooses the binary.
	if err != nil {
		t.Fatalf("%s --version: %v (run make build first)", obied, err)
	}
	buildNetwork(t, *clients, *hubs, *delay)
	f := newFleet(t, *clients)
	all := make([]*hub, *hubs)
	for i := range all {
		all[i] = newHub(t, i)
	}
	var bootstrap []string
	for _, h := range all {
		h.configure(t, bootstrap, f, all)
		bootstrap = append(bootstrap, h.addr()+"/p2p/"+h.peerID)
		h.start(t, obied)
	}
	t.Cleanup(func() {
		for _, h := range all {
			h.stop(syscall.SIGTERM)
		}
	})

	go f.watchStalls(t.Context())
	started := time.Now()
	f.start(t, bootstrap, *joinIn)
	awaitConnected(t, f, all, 2*time.Minute)
	t.Logf("%d servers connected to %d hubs after %s", *clients, *hubs, time.Since(started).Round(time.Second))
	time.Sleep(settle) // subscriptions and the topic's mesh

	var phases []*phase
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n\n%s", describe(strings.TrimSpace(string(version))), header)
	measure := func(name string, d time.Duration, act func()) {
		p := &phase{name: name, before: use(t, all), disconnects: f.disconnects.Load()}
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.traffic(ctx, p, *rate, *burst, *burstEvery)
		}()
		begin := time.Now()
		act()
		watch(ctx, t, f, all, name)
		<-done
		p.took = time.Since(begin)
		after := use(t, all)
		time.Sleep(settle)
		rows := p.rows(f, all, after)
		out.WriteString(rows)
		t.Log("\n" + header + rows)
		phases = append(phases, p)
	}
	measure("steady", *steady, func() {})
	if *lost > 0 {
		measure("one hub lost", *lost, func() {
			time.Sleep(*lost / 10)
			all[0].stop(syscall.SIGKILL)
		})
		// A server waits up to about as long as the hub was gone before it
		// tries again.
		measure("hub back", 2**lost, func() {
			all[0].start(t, obied)
			back := time.Now()
			if awaitConnected(t, f, all, 2**lost) {
				t.Logf("every server was connected to every hub again after %s", time.Since(back).Round(100*time.Millisecond))
			}
		})
	}

	fmt.Fprintf(&out, "\n%d events of %d bytes on average; %d failed to publish; %d copies rate limited and %d invalid at the servers\n",
		f.eventCount.Load(), f.eventBytes.Load()/max(1, f.eventCount.Load()), f.failed.Load(), f.outcomes[0].Load(), f.outcomes[1].Load())
	t.Log("\n" + out.String())
	if *outFile != "" {
		if err := os.WriteFile(*outFile, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range phases {
		verdicts, revocations := f.deliveries(p)
		for kind, d := range map[string]delivery{"verdicts": verdicts, "revocations": revocations} {
			if d.expected > 0 && d.share() < 0.999 {
				t.Errorf("%s: %.3f %% of the %s arrived, want at least 99.9 %%", p.name, 100*d.share(), kind)
			}
		}
	}
	for i, u := range use(t, all) {
		if u.trimmed > 0 || u.refused > 0 {
			t.Errorf("hub %d trimmed %.0f and refused %.0f connections", i+1, u.trimmed, u.refused)
		}
	}
}

// awaitConnected waits until every client is connected to every hub, and
// every hub knows it. It reports whether that happened within bound.
func awaitConnected(t *testing.T, f *fleet, all []*hub, bound time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(bound)
	for f.connected(len(all)) < len(f.clients) {
		if time.Now().After(deadline) {
			for i, u := range use(t, all) {
				t.Logf("hub %d: %+v\n%s", i+1, u, all[i].logTail())
			}
			t.Errorf("%d of %d servers are connected to all hubs after %s, %d to one or more",
				f.connected(len(all)), len(f.clients), bound, f.connected(1))
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// watch logs the state of the fleet once a minute until ctx ends.
func watch(ctx context.Context, t *testing.T, f *fleet, all []*hub, name string) {
	t.Helper()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			var b strings.Builder
			for i, u := range use(t, all) {
				if u.up {
					fmt.Fprintf(&b, "; hub %d: %.0f peers, %.0f trimmed, %.0f refused, RSS %d MiB, %d files",
						i+1, u.peers, u.trimmed, u.refused, u.rss>>20, u.fds)
				}
			}
			load, _ := os.ReadFile("/proc/loadavg")
			t.Logf("%s %s: %d events, %d servers connected to all hubs, %d disconnects, longest stall %s, load %.14s%s",
				time.Now().Format(time.TimeOnly), name, f.eventCount.Load(), f.connected(len(all)), f.disconnects.Load(),
				time.Duration(f.stall.Swap(0)).Round(time.Millisecond), load, b.String())
		}
	}
}

const header = "| Phase | Hub | Servers connected | RSS | Peak RSS | CPU (of one core) | Open files | Received | Sent | " +
	"Trimmed | Refused | Lost connections | Verdicts held | Verdicts delivered | Revocations delivered | Most servers one event missed | Median | 99 % | Longest |\n" +
	"|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n"

// rows returns the measurement of p, a table row per running hub.
func (p *phase) rows(f *fleet, all []*hub, after []usage) string {
	var b strings.Builder
	verdicts, revocations := f.deliveries(p)
	ms := func(d time.Duration) string { return fmt.Sprintf("%.0f ms", float64(d)/float64(time.Millisecond)) }
	delivered := func(d delivery) string {
		if d.expected == 0 {
			return "none sent"
		}
		return fmt.Sprintf("%.4f %% (%d of %d missing, %d events)", 100*math.Floor(d.share()*1e6)/1e6, d.missing, d.expected, d.events)
	}
	for i := range all {
		a := after[i]
		if !a.up {
			fmt.Fprintf(&b, "| %s | %d | down | | | | | | | | | | | | | | | | |\n", p.name, i+1)
			continue
		}
		before := p.before[i]
		if !before.up {
			before = usage{received: before.received, sent: before.sent}
		}
		seconds := p.took.Seconds()
		mbit := func(from, to uint64) string { return fmt.Sprintf("%.1f Mbit/s", float64(to-from)*8/1e6/seconds) }
		fmt.Fprintf(&b, "| %s | %d | %.0f | %d MiB | %d MiB | %.0f %% | %d | %s | %s | %.0f | %.0f | %d | %.0f | %s | %s | %d | %s | %s | %s |\n",
			p.name, i+1, a.peers, a.rss>>20, a.peak>>20, 100*float64(a.cpu-before.cpu)/float64(p.took), a.fds,
			mbit(before.received, a.received), mbit(before.sent, a.sent), a.trimmed-before.trimmed, a.refused-before.refused,
			f.disconnects.Load()-p.disconnects, a.verdicts, delivered(verdicts), delivered(revocations), max(verdicts.worst, revocations.worst),
			ms(p.latency.quantile(0.5)), ms(p.latency.quantile(0.99)), ms(time.Duration(p.latency.max.Load())))
		fmt.Fprintf(os.Stderr, "hub %d: %.0f MiB reserved by go-libp2p's accounting, %.0f copies of events not sent to a slow peer, %.0f rate limited\n",
			i+1, a.reserved/(1<<20), a.dropped-before.dropped, a.limited-before.limited)
	}
	return b.String()
}

// newHub creates the directory and the key of hub i.
func newHub(t *testing.T, i int) *hub {
	t.Helper()
	dir, err := os.MkdirTemp("", fmt.Sprintf("obie-capacity-%d-", i+1))
	if err != nil {
		t.Fatal(err)
	}
	h := &hub{index: i, dir: dir}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("hub %d kept in %s for inspection", i+1, dir)
			return
		}
		_ = os.RemoveAll(dir)
	})
	id, err := identity.Create(filepath.Join(dir, "state"), false)
	if err != nil {
		t.Fatal(err)
	}
	h.peerID = id.PeerID()
	return h
}

// configure writes the hub's configuration and its roster, which lists the
// clients and all hubs; it connects to the hubs at bootstrap.
func (h *hub) configure(t *testing.T, bootstrap []string, f *fleet, all []*hub) {
	t.Helper()
	var list strings.Builder
	list.WriteString("peers:\n")
	for i, c := range f.clients {
		fmt.Fprintf(&list, "  - {peer_id: %s, name: node-%04d, weight: 1.0}\n", c.key.peerID, i)
	}
	for _, other := range all {
		fmt.Fprintf(&list, "  - {peer_id: %s, name: hub-%d, weight: 0}\n", other.peerID, other.index+1)
	}
	list.WriteString("...\n")
	if err := os.WriteFile(filepath.Join(h.dir, "roster.yaml"), []byte(list.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	membership, roster := "open", "[]"
	if *closed {
		membership, roster = "closed", fmt.Sprintf("[%s]", filepath.Join(h.dir, "roster.yaml"))
	}
	var peers strings.Builder
	for _, addr := range bootstrap {
		fmt.Fprintf(&peers, "%q,", addr)
	}
	config := fmt.Sprintf(`node: {state_dir: %[1]s/state}
admin: {socket: %[1]s/obie.sock, socket_group: obie-capacity-no-such-group}
mesh: {listen: [%[2]s], bootstrap: [%[3]s], membership: %[4]s, %[5]s}
roster: {files: %[6]s}
metrics: {listen: "%[7]s:9464"}
`, h.dir, h.addr(), peers.String(), membership, *meshConfig, roster, hubAddr(h.index))
	if err := os.WriteFile(filepath.Join(h.dir, "obie.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
}

// start starts the hub in its namespace and waits until it answers.
func (h *hub) start(t *testing.T, obied string) {
	t.Helper()
	logs, err := os.OpenFile(filepath.Join(h.dir, "obied.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	h.cmd = exec.Command("ip", "netns", "exec", hubLink(h.index), obied, "--config", filepath.Join(h.dir, "obie.yaml")) // #nosec G204 -- the tester chooses the binary.
	h.cmd.Env = append(os.Environ(), "GOMAXPROCS="+strconv.Itoa(*gomaxprocs))
	h.cmd.Stdout, h.cmd.Stderr = logs, logs
	if err := h.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done, cmd := make(chan struct{}), h.cmd
	h.done = done
	go func() { _ = cmd.Wait(); _ = logs.Close(); close(done) }()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := h.metrics(); err == nil {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("hub %d did not start: %v\n%s", h.index+1, err, h.logTail())
		}
	}
}

// running reports whether the hub's process runs.
func (h *hub) running() bool {
	if h.done == nil {
		return false
	}
	select {
	case <-h.done:
		return false
	default:
		return true
	}
}

// stop sends the hub sig and waits until it is gone.
func (h *hub) stop(sig syscall.Signal) {
	if !h.running() {
		return
	}
	_ = h.cmd.Process.Signal(sig)
	select {
	case <-h.done:
	case <-time.After(30 * time.Second):
		_ = h.cmd.Process.Kill()
		<-h.done
	}
}

// logTail returns the last lines of the hub's log.
func (h *hub) logTail() string {
	data, err := os.ReadFile(filepath.Join(h.dir, "obied.log"))
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return strings.Join(lines[max(0, len(lines)-10):], "\n")
}

// use reads what every hub has used, and resets their peak memory.
func use(t *testing.T, all []*hub) []usage {
	t.Helper()
	out := make([]usage, len(all))
	for i, h := range all {
		u := &out[i]
		var err error
		if u.received, u.sent, err = traffic(i); err != nil {
			t.Fatal(err)
		}
		if !h.running() {
			continue
		}
		m, err := h.metrics()
		if err == nil {
			err = u.read(h.cmd.Process.Pid)
		}
		if err != nil {
			t.Errorf("hub %d: %v", i+1, err)
			continue
		}
		u.up = true
		u.peers = m["obie_peers_connected"]
		u.verdicts = m["obie_store_active_verdicts"]
		for sample, v := range m {
			switch name, _, _ := strings.Cut(sample, "{"); {
			case name == "obie_peers_trimmed_total":
				u.trimmed += v
			case name == "obie_peers_refused_total":
				u.refused += v
			case name == "obie_gossip_unsent_total":
				u.dropped += v
			case strings.HasPrefix(sample, `obie_events_received_total{outcome="rate_limited"`):
				u.limited += v
			case strings.HasPrefix(sample, `libp2p_rcmgr_memory{`) && strings.Contains(sample, `scope="system"`):
				u.reserved += v
			}
		}
	}
	return out
}

// read reads the memory, processor time and open files of the process pid.
func (u *usage) read(pid int) error {
	proc := fmt.Sprintf("/proc/%d/", pid)
	status, err := os.ReadFile(proc + "status") // #nosec G304 -- a file in /proc.
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(status), "\n") {
		key, value, _ := strings.Cut(line, ":")
		kib, _ := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(value), " kB"), 10, 64)
		switch key {
		case "VmRSS":
			u.rss = kib << 10
		case "VmHWM":
			u.peak = kib << 10
		}
	}
	stat, err := os.ReadFile(proc + "stat") // #nosec G304 -- a file in /proc.
	if err != nil {
		return err
	}
	// utime and stime are fields 14 and 15, in hundredths of a second; the
	// fields after the command name start behind the last ')'.
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	for _, field := range fields[11:13] {
		ticks, err := strconv.ParseInt(field, 10, 64)
		if err != nil {
			return err
		}
		u.cpu += time.Duration(ticks) * 10 * time.Millisecond
	}
	fds, err := os.ReadDir(proc + "fd")
	if err != nil {
		return err
	}
	u.fds = len(fds)
	// 5 resets the peak to the current memory.
	return os.WriteFile(proc+"clear_refs", []byte("5"), 0)
}

// metrics reads the hub's /metrics: every sample with its labels.
func (h *hub) metrics() (map[string]float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+hubAddr(h.index)+":9464/metrics", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out := map[string]float64{}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.LastIndexByte(line, ' '); i > 0 && !strings.HasPrefix(line, "#") {
			if v, err := strconv.ParseFloat(line[i+1:], 64); err == nil {
				out[line[:i]] = v
			}
		}
	}
	return out, sc.Err()
}

// describe describes the machine, the build and the load.
func describe(version string) string {
	cpu := "unknown CPU"
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if name, ok := strings.CutPrefix(line, "model name"); ok {
				cpu = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), ":"))
				break
			}
		}
	}
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return fmt.Sprintf("%s on %s, Linux %s, %d CPUs, each hub GOMAXPROCS=%d; %d servers, %d hubs with {%s}, closed mesh %v; "+
		"%g events/s, bursts of %d every %s; %s delay each way; %s",
		version, cpu, strings.TrimSpace(string(kernel)), runtime.NumCPU(), *gomaxprocs, *clients, *hubs, *meshConfig, *closed,
		*rate, *burst, *burstEvery, *delay, time.Now().Format(time.DateOnly))
}
