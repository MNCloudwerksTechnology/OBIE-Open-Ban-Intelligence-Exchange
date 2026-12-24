package mocknet

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
)

// TestStreamOnAClosingConnIsReset opens streams from both ends of a
// connection that is closed, or closes at the same moment, as gossip does
// when it loses its stream to a peer. Every stream is reset: with
// go-libp2p's mocknet the reads never returned, and the streams outlived the
// test.
func TestStreamOnAClosingConnIsReset(t *testing.T) {
	for _, tc := range []struct {
		name    string
		closing func(c network.Conn)
	}{
		{"closed before", func(c network.Conn) { _ = c.Close(); synctest.Wait() }},
		{"closes meanwhile", func(c network.Conn) { go func() { _ = c.Close() }() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 100 {
				synctest.Test(t, func(t *testing.T) {
					mn := New()
					defer func() { _ = mn.Close() }()
					a, b := linkedPair(t, mn, time.Millisecond)
					ends := []network.Conn{a.Network().ConnsToPeer(b.ID())[0], b.Network().ConnsToPeer(a.ID())[0]}
					var mu sync.Mutex
					var streams []network.Stream
					add := func(s network.Stream) {
						mu.Lock()
						defer mu.Unlock()
						streams = append(streams, s)
					}
					for _, n := range []network.Network{a.Network(), b.Network()} {
						n.SetStreamHandler(add)
					}
					tc.closing(ends[0])
					for _, c := range ends {
						s, err := c.NewStream(context.Background())
						if err != nil {
							t.Fatal(err)
						}
						add(s)
					}
					synctest.Wait()
					for _, s := range streams {
						read := make(chan error, 1)
						go func() {
							_, err := s.Read(make([]byte, 1))
							read <- err
						}()
						select {
						case err := <-read:
							if !errors.Is(err, network.ErrReset) {
								t.Errorf("a read returned %v, want ErrReset", err)
							}
						case <-time.After(time.Minute):
							t.Error("a stream outlived its connection")
							_ = s.Reset()
						}
					}
					for _, c := range ends {
						if n := len(c.GetStreams()); n != 0 {
							t.Errorf("the closed connection still has %d streams", n)
						}
					}
				})
			}
		})
	}
}
