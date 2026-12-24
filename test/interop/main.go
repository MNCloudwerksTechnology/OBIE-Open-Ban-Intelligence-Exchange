// Command interop checks over the network that a program speaks obie/0.1:
// that it uses the topic, names messages by the id of their event, relays
// what it should and drops what it must. The program is given as a command
// that starts it or as the address of a node that runs. README.md in this
// directory explains the use.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// stringList is a flag that may be given several times.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ", ") }

func (l *stringList) Set(s string) error {
	if s == "" {
		return errors.New("empty")
	}
	*l = append(*l, s)
	return nil
}

type options struct {
	targets stringList
	node    string
	keys    string
	listen  string
	limits  limits
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("interop", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o := options{limits: defaultLimits}
	fs.Var(&o.targets, "target", "command that starts a program to check; twice: each alone, then both in a row")
	fs.StringVar(&o.node, "node", "", "address of a running node to check, with its peer ID: /ip4/.../tcp/.../p2p/...")
	fs.StringVar(&o.keys, "keys", "", "file with the keys of the probes, created if missing; default: new keys")
	fs.StringVar(&o.listen, "listen", "/ip4/127.0.0.1/tcp/0", "address the probes listen on")
	fs.DurationVar(&o.limits.connect, "wait", o.limits.connect, "how long a program may take to connect")
	show := fs.Bool("show-peer-ids", false, "print the peer IDs of the probes, which a closed mesh has to list, and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	keys, err := probeKeys(o.keys)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "interop:", err)
		return 1
	}
	if *show {
		_, _ = fmt.Fprintf(stdout, "%s\n%s\n", peerIDOf(keys[0]), peerIDOf(keys[1]))
		return 0
	}
	if len(o.targets) > 2 || (len(o.targets) == 0) == (o.node == "") || fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "interop: give one or two -target, or one -node")
		return 2
	}

	good := true
	try := func(title string, check func() ([]result, string, error)) {
		_, _ = fmt.Fprintf(stdout, "%s\n", title)
		results, output, err := check()
		for _, r := range results {
			if r.problem == "" {
				_, _ = fmt.Fprintf(stdout, "  ok    %-10s %s\n", r.rule, r.what)
			} else {
				_, _ = fmt.Fprintf(stdout, "  FAIL  %-10s %s: %s\n", r.rule, r.what, r.problem)
			}
		}
		if err != nil {
			_, _ = fmt.Fprintf(stdout, "  FAIL  %v\n", err)
		}
		if err != nil || failed(results) {
			good = false
			if output != "" {
				_, _ = fmt.Fprintf(stdout, "  The program printed last:\n%s\n", strings.TrimRight(output, "\n"))
			}
		}
	}
	if o.node != "" {
		try("The node "+o.node, func() ([]result, string, error) { return checkNode(ctx, o, keys) })
	}
	for i, command := range o.targets {
		try(fmt.Sprintf("Program %d", i+1), func() ([]result, string, error) { return checkTargets(ctx, o, keys, command) })
	}
	if len(o.targets) == 2 {
		try("Program 1 and program 2 in a row", func() ([]result, string, error) { return checkTargets(ctx, o, keys, o.targets[0], o.targets[1]) })
	}
	if !good {
		_, _ = fmt.Fprintln(stdout, "FAILED")
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "PASSED")
	return 0
}

// probeKeys returns the keys of the two probes, from the file if one is
// named.
func probeKeys(file string) ([2]ed25519.PrivateKey, error) {
	var keys [2]ed25519.PrivateKey
	if file != "" {
		data, err := os.ReadFile(filepath.Clean(file))
		if err == nil {
			seeds := strings.Fields(string(data))
			if len(seeds) != len(keys) {
				return keys, fmt.Errorf("%s does not hold two keys", file)
			}
			for i, s := range seeds {
				seed, err := hex.DecodeString(s)
				if err != nil || len(seed) != ed25519.SeedSize {
					return keys, fmt.Errorf("%s does not hold two keys", file)
				}
				keys[i] = ed25519.NewKeyFromSeed(seed)
			}
			return keys, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return keys, err
		}
	}
	text := ""
	for i := range keys {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return keys, err
		}
		keys[i] = key
		text += hex.EncodeToString(key.Seed()) + "\n"
	}
	if file == "" {
		return keys, nil
	}
	return keys, os.WriteFile(file, []byte(text), 0o600)
}

func newChecker(o options, keys [2]ed25519.PrivateKey) (*checker, func(), error) {
	a, err := newProbe("A", keys[0], o.listen)
	if err != nil {
		return nil, nil, err
	}
	b, err := newProbe("B", keys[1], o.listen)
	if err != nil {
		a.close()
		return nil, nil, err
	}
	return &checker{a: a, b: b, limits: o.limits}, func() { a.close(); b.close() }, nil
}

func checkNode(ctx context.Context, o options, keys [2]ed25519.PrivateKey) ([]result, string, error) {
	info, err := peer.AddrInfoFromString(o.node)
	if err != nil {
		return nil, "", fmt.Errorf("-node: %w", err)
	}
	c, done, err := newChecker(o, keys)
	if err != nil {
		return nil, "", err
	}
	defer done()
	for _, p := range []*probe{c.a, c.b} {
		if err := p.host.Connect(ctx, *info); err != nil {
			return nil, "", err
		}
	}
	return c.run(ctx), "", nil
}

// checkTargets starts one program, or two that are connected in a row, and
// checks what lies between the probes.
func checkTargets(ctx context.Context, o options, keys [2]ed25519.PrivateKey, first string, second ...string) ([]result, string, error) {
	c, done, err := newChecker(o, keys)
	if err != nil {
		return nil, "", err
	}
	defer done()
	publishers := []string{peerIDOf(keys[0]), peerIDOf(keys[1])}
	var running []*target
	defer func() {
		for _, t := range running {
			t.stop()
		}
	}()
	start := func(command string, dial ...string) (listen string, err error) {
		if listen, err = freeAddress(ctx); err != nil {
			return "", err
		}
		t, err := startTarget(command, listen, dial, publishers)
		if err == nil {
			running = append(running, t)
		}
		return listen, err
	}
	output := func() string {
		text := ""
		for _, t := range running {
			text += t.output.String()
		}
		return text
	}
	c.stop = func() error {
		for _, t := range running {
			if err := t.ended(); err != nil {
				return err
			}
		}
		return nil
	}
	if len(second) == 0 {
		_, err = start(first, c.a.address(), c.b.address())
	} else {
		var listen string
		if listen, err = start(first, c.a.address()); err == nil {
			// Its peer ID is known once it is connected. If it does not
			// connect, the checks say so.
			for end := time.Now().Add(o.limits.connect); time.Now().Before(end) && ctx.Err() == nil && c.stop() == nil; {
				if c.a.await(ctx, 500*time.Millisecond, c.a.onTopic) {
					break
				}
			}
			if c.a.onTopic() {
				c.a.mu.Lock()
				id := c.a.peer
				c.a.mu.Unlock()
				_, err = start(second[0], listen+"/p2p/"+id.String(), c.b.address())
			}
		}
	}
	if err != nil {
		return nil, output(), err
	}
	results := c.run(ctx)
	return results, output(), nil
}
