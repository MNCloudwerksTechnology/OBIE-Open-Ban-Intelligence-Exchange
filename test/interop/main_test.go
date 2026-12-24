package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	pb "github.com/libp2p/go-libp2p-pubsub/pb"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// TestEventsAreValid: the events written here are what the protocol package
// calls valid, so a program that drops them is wrong, not the check.
func TestEventsAreValid(t *testing.T) {
	keys, err := probeKeys("")
	if err != nil {
		t.Fatal(err)
	}
	id, v := verdict(keys[0], time.Now(), nil)
	_, r := revocation(keys[0], id)
	for _, event := range []string{v, r} {
		if _, err := obieproto.Receive([]byte(event)); err != nil {
			t.Errorf("%v: %s", err, event)
		}
	}
}

// TestObied checks the node of this tree, started by the command that
// README.md names.
func TestObied(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and starts obied")
	}
	var out bytes.Buffer
	if code := run(context.Background(), []string{"-target", "./obied.sh"}, &out, &out); code != 0 {
		t.Errorf("exit status %d:\n%s", code, &out)
	}
}

// startFake starts a GossipSub node that is wrong in one way and returns its
// address.
func startFake(t *testing.T, topicName string, opts ...pubsub.Option) string {
	t.Helper()
	h, err := libp2p.New(libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"), libp2p.DisableRelay())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = h.Close()
	})
	ps, err := pubsub.NewGossipSub(ctx, h, opts...)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := ps.Join(topicName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := topic.Subscribe(); err != nil {
		t.Fatal(err)
	}
	return h.Addrs()[0].String() + "/p2p/" + h.ID().String()
}

// TestWrongProgramsFail: each program is wrong in one way, and the check
// names it.
func TestWrongProgramsFail(t *testing.T) {
	eventID := pubsub.WithMessageIdFn(func(m *pb.Message) string {
		var ev struct{ ID string }
		_ = json.Unmarshal(m.Data, &ev)
		return ev.ID
	})
	unsigned := pubsub.WithMessageSignaturePolicy(pubsub.StrictNoSign)
	check := pubsub.WithDefaultValidator(func(_ context.Context, _ peer.ID, m *pubsub.Message) bool {
		_, err := obieproto.Receive(m.Data)
		return err == nil
	})
	for _, tt := range []struct {
		name, topic string
		opts        []pubsub.Option
		// failures are the checks that fail, by the start of their text; nil
		// for none.
		failures []string
	}{
		{"right", topicName, []pubsub.Option{eventID, unsigned, check}, nil},
		{"another topic", "obie/verdicts", []pubsub.Option{eventID, unsigned, check}, []string{"subscribes to"}},
		{"IDs from the content", topicName, []pubsub.Option{unsigned, check, pubsub.WithMessageIdFn(func(m *pb.Message) string {
			return fmt.Sprintf("%x", sha256.Sum256(m.Data))
		})}, []string{"hands an event over", "does not ask for an event it has"}},
		{"no validation", topicName, []pubsub.Option{eventID, unsigned}, []string{
			"does not relay a verdict changed", "does not relay a verdict signed by another", "does not relay a verdict that has expired",
			"does not relay a verdict dated", "does not relay an event of another", "does not relay an event with", "does not relay a verdict on a private"}},
		{"wants signed messages", topicName, []pubsub.Option{eventID, check}, []string{"relays a verdict"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			keys, err := probeKeys("")
			if err != nil {
				t.Fatal(err)
			}
			l := limits{connect: 3 * time.Second, relay: 3 * time.Second, quiet: 1500 * time.Millisecond, settle: 500 * time.Millisecond}
			results, _, err := checkNode(context.Background(), options{node: startFake(t, tt.topic, tt.opts...), listen: "/ip4/127.0.0.1/tcp/0", limits: l}, keys)
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(tt.failures)
			for _, r := range results {
				if r.problem == "" {
					continue
				}
				i := slices.IndexFunc(want, func(w string) bool { return strings.HasPrefix(r.what, w) })
				if i < 0 {
					t.Errorf("fails %q: %s", r.what, r.problem)
					continue
				}
				want = slices.Delete(want, i, i+1)
			}
			if len(want) > 0 {
				t.Errorf("does not fail %q", want)
			}
		})
	}
}

// TestCommandThatEnds: a program that does not start is reported at once,
// with what it printed.
func TestCommandThatEnds(t *testing.T) {
	var out bytes.Buffer
	if code := run(context.Background(), []string{"-target", "echo no such setting; exit 3"}, &out, &out); code != 1 ||
		!strings.Contains(out.String(), "exit status 3") || !strings.Contains(out.String(), "no such setting") {
		t.Errorf("exit status %d:\n%s", code, &out)
	}
}

func TestArguments(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys")
	ids := func() string {
		var out, errs bytes.Buffer
		if code := run(context.Background(), []string{"-keys", keys, "-show-peer-ids"}, &out, &errs); code != 0 {
			t.Fatalf("exit status %d: %s", code, &errs)
		}
		return out.String()
	}
	first := ids()
	if strings.Count(first, "12D3KooW") != 2 || ids() != first {
		t.Errorf("peer IDs = %q, then %q", first, ids())
	}
	if info, err := os.Stat(keys); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the key file: %v, %v", info, err)
	}
	for _, args := range [][]string{{}, {"-target", "a", "-node", "b"}, {"-target", ""}, {"-target", "a", "-target", "b", "-target", "c"}, {"-target", "a", "b"}} {
		var out bytes.Buffer
		if code := run(context.Background(), args, &out, &out); code != 2 {
			t.Errorf("%q: exit status %d, want 2", args, code)
		}
	}
}
