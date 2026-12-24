package sovereignty

import (
	"math/rand/v2"
	"net/netip"
	"testing"
)

// TestRangesMatchALinearScan compares the index with the scan it replaces
// on random ranges that often contain each other.
func TestRangesMatchALinearScan(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a repeatable test.
	small := func(n uint32) byte { return byte(r.Uint32N(n) & 0xff) }
	random := func() netip.Prefix {
		if r.IntN(2) == 0 {
			a := netip.AddrFrom4([4]byte{10, small(3), small(3), small(8)})
			return netip.PrefixFrom(a, 8+r.IntN(25)).Masked()
		}
		a := netip.AddrFrom16([16]byte{0x20, 1, small(3), 0, small(3), 15: small(8)})
		return netip.PrefixFrom(a, 16+r.IntN(113)).Masked()
	}
	for range 300 {
		list := make([]netip.Prefix, r.IntN(20))
		for i := range list {
			list[i] = random()
		}
		index := NewRanges(list)
		for range 100 {
			p, want := random(), -1
			for i, e := range list {
				if e.Overlaps(p) {
					want = i
					break
				}
			}
			if got := index.First(p); got != want {
				t.Fatalf("First(%s) in %v = %d, want %d", p, list, got, want)
			}
		}
	}
	if (Ranges{}).Overlaps(netip.MustParsePrefix("0.0.0.0/0")) {
		t.Error("the empty index overlaps something")
	}
}
