//go:build linux

package published

import (
	"net/netip"
	"testing"

	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

func TestPortOf(t *testing.T) {
	eq := func(data ...byte) expr.Any { return &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: data} }
	proto := &expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1}
	dport := &expr.Payload{Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2}
	daddr4 := &expr.Payload{Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4}
	daddr6 := &expr.Payload{Base: expr.PayloadBaseNetworkHeader, Offset: 24, Len: 16}
	dnat := &expr.NAT{Type: expr.NATTypeDestNAT}
	tests := []struct {
		name  string
		exprs []expr.Any
		want  string
		ok    bool
	}{
		{"tcp dport 80 dnat", []expr.Any{proto, eq(unix.IPPROTO_TCP), dport, eq(0, 80), &expr.Counter{}, dnat}, "80/tcp", true},
		{"dnat of every port", []expr.Any{dnat}, "any port", true},
		{"masquerade", []expr.Any{proto, eq(unix.IPPROTO_TCP), &expr.Masq{}}, "", false},
		{"source nat", []expr.Any{&expr.NAT{Type: expr.NATTypeSourceNAT}}, "", false},
		{"accept", []expr.Any{proto, eq(unix.IPPROTO_TCP), dport, eq(0, 80), &expr.Verdict{Kind: expr.VerdictAccept}}, "", false},
		{"to 127.0.0.1", []expr.Any{daddr4, eq(127, 0, 0, 1), proto, eq(unix.IPPROTO_TCP), dport, eq(0, 81), dnat}, "", false},
		{"to ::1", []expr.Any{daddr6, eq(netip.IPv6Loopback().AsSlice()...), dnat}, "", false},
		{"to a public address", []expr.Any{daddr4, eq(198, 51, 100, 4), proto, eq(unix.IPPROTO_UDP), dport, eq(0, 53), dnat}, "53/udp", true},
	}
	for _, tt := range tests {
		got, ok := portOf(tt.exprs)
		if ok != tt.ok || (ok && got.String() != tt.want) {
			t.Errorf("%s: portOf = %v, %v; want %s, %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}
