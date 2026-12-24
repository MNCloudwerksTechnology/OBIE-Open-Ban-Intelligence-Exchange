package sovereignty

import (
	"net/netip"
	"slices"
)

// Ranges finds the first of a list of ranges that overlaps an address or
// range without walking the list: provider sets hold thousands of ranges,
// and every decision and every block is checked against them. The zero
// value holds none.
type Ranges struct {
	// first is the position in the list of each distinct range.
	first map[netip.Prefix]int
	// bits are the distinct prefix lengths of each family, ascending.
	bits4, bits6 []int
	// sorted are the distinct ranges by address, then length.
	sorted []netip.Prefix
}

// NewRanges indexes prefixes, whose host bits must be masked.
func NewRanges(prefixes []netip.Prefix) Ranges {
	r := Ranges{first: make(map[netip.Prefix]int, len(prefixes))}
	for i, p := range prefixes {
		if _, dup := r.first[p]; dup {
			continue
		}
		r.first[p] = i
		r.sorted = append(r.sorted, p)
		bits := &r.bits6
		if p.Addr().Is4() {
			bits = &r.bits4
		}
		if at, found := slices.BinarySearch(*bits, p.Bits()); !found {
			*bits = slices.Insert(*bits, at, p.Bits())
		}
	}
	slices.SortFunc(r.sorted, comparePrefix)
	return r
}

func comparePrefix(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}

// First returns the position of the first range that overlaps p, or -1.
func (r Ranges) First(p netip.Prefix) int {
	p = p.Masked()
	best := -1
	take := func(i int) {
		if best < 0 || i < best {
			best = i
		}
	}
	// Those that contain p.
	bits := r.bits6
	if p.Addr().Is4() {
		bits = r.bits4
	}
	for _, n := range bits {
		if n > p.Bits() {
			break
		}
		outer, _ := p.Addr().Prefix(n)
		if i, ok := r.first[outer]; ok {
			take(i)
		}
	}
	// Those within p, which follow each other in sorted.
	at, _ := slices.BinarySearchFunc(r.sorted, p, comparePrefix)
	for _, inner := range r.sorted[at:] {
		if !p.Contains(inner.Addr()) {
			break
		}
		take(r.first[inner])
	}
	return best
}

// Overlaps reports whether one of the ranges overlaps p.
func (r Ranges) Overlaps(p netip.Prefix) bool { return r.First(p) >= 0 }
