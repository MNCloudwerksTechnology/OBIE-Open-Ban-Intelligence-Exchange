//go:build linux

package published

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"strconv"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"
)

// protocols name the transport protocols that have ports.
var protocols = map[byte]string{unix.IPPROTO_TCP: "tcp", unix.IPPROTO_UDP: "udp", unix.IPPROTO_SCTP: "sctp"}

// nftPorts returns the ports of the destination NAT rules written natively
// in nftables, as Docker's nftables backend and Podman write them.
func nftPorts(ctx context.Context) ([]Port, error) {
	var opts []nftables.ConnOption
	if deadline, ok := ctx.Deadline(); ok {
		opts = append(opts, nftables.WithSockOptions(func(c *netlink.Conn) error { return c.SetDeadline(deadline) }))
	}
	conn, err := nftables.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("open netlink: %w", err)
	}
	chains, err := conn.ListChains()
	if err != nil {
		return nil, permission(fmt.Errorf("list the nftables chains: %w", err))
	}
	var ports []Port
	for _, c := range chains {
		switch c.Table.Family {
		case nftables.TableFamilyIPv4, nftables.TableFamilyIPv6, nftables.TableFamilyINet:
		default:
			continue
		}
		rules, err := conn.GetRules(c.Table, c)
		if errors.Is(err, unix.ENOENT) {
			continue // deleted in the meantime
		}
		if err != nil {
			return ports, permission(fmt.Errorf("list the rules of chain %s: %w", c.Name, err))
		}
		for _, r := range rules {
			if p, ok := portOf(r.Exprs); ok {
				ports = append(ports, p)
			}
		}
	}
	return ports, nil
}

// portOf returns the port that a rule with exprs publishes; ok is false for
// a rule without destination NAT and one for a loopback destination.
func portOf(exprs []expr.Any) (p Port, ok bool) {
	var loaded expr.Any // what the last load put into the register
	for _, e := range exprs {
		switch e := e.(type) {
		case *expr.Payload, *expr.Meta:
			loaded = e
		case *expr.Cmp:
			if e.Op != expr.CmpOpEq {
				continue
			}
			switch l := loaded.(type) {
			case *expr.Meta:
				if l.Key == expr.MetaKeyL4PROTO && len(e.Data) == 1 {
					p.Protocol = protocols[e.Data[0]]
				}
			case *expr.Payload:
				if l.Base == expr.PayloadBaseTransportHeader && l.Offset == 2 && len(e.Data) == 2 {
					p.Port = strconv.Itoa(int(binary.BigEndian.Uint16(e.Data)))
				}
				if destination(l) && loopbackBytes(e.Data) {
					return Port{}, false
				}
			}
		case *expr.NAT:
			ok = ok || e.Type == expr.NATTypeDestNAT
		}
	}
	return p, ok
}

// destination reports whether l loads (the start of) the destination
// address of an IPv4 or IPv6 header.
func destination(l *expr.Payload) bool {
	return l.Base == expr.PayloadBaseNetworkHeader && (l.Offset == 16 && l.Len <= 4 || l.Offset == 24)
}

// loopbackBytes reports whether data is a loopback address or the start of
// an IPv4 one.
func loopbackBytes(data []byte) bool {
	if len(data) <= 4 {
		return len(data) > 0 && data[0] == 127
	}
	return bytes.Equal(data, netip.IPv6Loopback().AsSlice())
}

// permission makes a refusal by the kernel wrap fs.ErrPermission.
func permission(err error) error {
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		return fmt.Errorf("%w: %w", fs.ErrPermission, err)
	}
	return err
}
