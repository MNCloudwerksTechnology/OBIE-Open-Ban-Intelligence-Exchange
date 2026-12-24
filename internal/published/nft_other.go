//go:build !linux

package published

import "context"

// nftPorts finds nothing: only Linux has nftables.
func nftPorts(context.Context) ([]Port, error) { return nil, nil }
