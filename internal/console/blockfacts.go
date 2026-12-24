package console

import "math"

// firstReportText says who reported an address or network first, and when;
// empty for nobody.
func firstReportText(r FirstReport) string {
	var by string
	switch r.By {
	case ReportedByNode:
		by = "This node"
	case ReportedByPeer:
		by = "Another node"
	case ReportedByOperator:
		by = "The operator"
	default:
		return ""
	}
	if r.At.IsZero() {
		return by
	}
	return by + ", " + stamp(r.At).Text
}

// droppedText says what an entry dropped since it was applied; empty
// without one.
func droppedText(b *BlockFacts) string {
	switch {
	case b == nil:
		return ""
	case !b.Counted:
		return "Unknown: this kernel does not count per entry"
	case b.Packets == 0:
		return "No packets since " + stamp(b.Since).Text
	}
	return packets(b.Packets) + " since " + stamp(b.Since).Text + ", the last by " + stamp(b.LastDropped).Text
}

// packets names n packets.
func packets(n uint64) string {
	return plural(int(min(n, math.MaxInt)), "packet", "packets") // #nosec G115 -- clamped.
}
