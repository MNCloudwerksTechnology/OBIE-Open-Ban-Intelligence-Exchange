package sovereignty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
)

// LearnedFile is the file in node.state_dir that keeps what the node last
// learned about its host and its peers' names (ADR 0039).
const LearnedFile = "addresses.json"

// errNotLearned is why an address is unknown to the Env of a Learned.
var errNotLearned = errors.New("the node has not recorded it yet")

// Learned is what building the allow-list found out that is not in the
// configuration: the host's interface addresses and those the bootstrap
// peers' names resolved to. The node keeps it, so that the blocks can be
// restored at boot, before there is a network to ask (ADR 0039).
type Learned struct {
	// Interfaces are the interface addresses; nil if they are unknown.
	Interfaces []netip.Addr `json:"interfaces"`
	// Names holds the addresses by lookup network and name, e.g. "ip4
	// seed.example.org"; nil for a name that did not resolve.
	Names map[string][]netip.Addr `json:"names"`
}

func nameKey(network, host string) string { return network + " " + host }

// recording returns env with its answers recorded in l.
func (l *Learned) recording(env Env) Env {
	l.Names = map[string][]netip.Addr{}
	ifaces, lookup := env.InterfaceAddrs, env.LookupIP
	var mu sync.Mutex // Build resolves names at the same time
	env.InterfaceAddrs = func() ([]netip.Addr, error) {
		addrs, err := ifaces()
		if err == nil {
			l.Interfaces = append([]netip.Addr{}, addrs...)
		}
		return addrs, err
	}
	env.LookupIP = func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		addrs, err := lookup(ctx, network, host)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			l.Names[nameKey(network, host)] = nil
			return nil, err
		}
		l.Names[nameKey(network, host)] = append([]netip.Addr{}, addrs...)
		return addrs, nil
	}
	return env
}

// Env answers like the host did when l was learned, without a network. The
// current interface addresses, as far as there are any, are added to the
// learned ones. What was not learned is an error, so Build warns about it.
func (l Learned) Env() Env {
	return Env{
		InterfaceAddrs: func() ([]netip.Addr, error) {
			if l.Interfaces == nil {
				return nil, errNotLearned
			}
			now, err := interfaceAddrs()
			if err != nil {
				now = nil // the network may not be up; the learned ones count
			}
			return append(slices.Clone(l.Interfaces), now...), nil
		},
		LookupIP: func(_ context.Context, network, host string) ([]netip.Addr, error) {
			if addrs := l.Names[nameKey(network, host)]; addrs != nil {
				return addrs, nil
			}
			return nil, errNotLearned
		},
	}
}

// Learned returns what Build found out about the host.
func (a *Allowlist) Learned() Learned {
	if a == nil {
		return Learned{}
	}
	return a.learned
}

// SaveLearned keeps l in stateDir, on disk when it returns, with what was
// kept before for what could not be determined this time.
func SaveLearned(stateDir string, l Learned) error {
	old, err := LoadLearned(stateDir)
	if err != nil {
		old = Learned{} // missing or damaged: replace it
	}
	next := Learned{Interfaces: l.Interfaces, Names: map[string][]netip.Addr{}}
	if next.Interfaces == nil {
		next.Interfaces = old.Interfaces
	}
	for name, addrs := range l.Names {
		if addrs == nil {
			addrs = old.Names[name]
		}
		if addrs != nil {
			next.Names[name] = addrs
		}
	}
	if err == nil && reflect.DeepEqual(old, next) {
		return nil
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(stateDir, LearnedFile), append(data, '\n'))
}

// LoadLearned returns what SaveLearned kept in stateDir.
func LoadLearned(stateDir string) (Learned, error) {
	path := filepath.Join(stateDir, LearnedFile)
	data, err := os.ReadFile(path) // #nosec G304 -- in the state directory.
	if err != nil {
		return Learned{}, err
	}
	var l Learned
	if err := json.Unmarshal(data, &l); err != nil {
		return Learned{}, fmt.Errorf("%s: %w", path, err)
	}
	return l, nil
}

// replaceFile writes data to path so that a power loss leaves the old or
// the new content.
func replaceFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // fails harmlessly after the rename
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir) // #nosec G304 -- the state directory.
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
