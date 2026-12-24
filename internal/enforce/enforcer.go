package enforce

import (
	"context"
	"net/netip"
	"slices"
	"time"
)

// Entry is one applied block: every address in Prefix is dropped until
// Expires.
type Entry struct {
	Prefix  netip.Prefix
	Expires time.Time
	// Dropped is what the entry dropped since the backend added it, in the
	// entries of a Meter's List only.
	Dropped Count
}

// Count is an amount of dropped traffic.
type Count struct{ Packets, Bytes uint64 }

// Plus returns c and o together.
func (c Count) Plus(o Count) Count { return Count{c.Packets + o.Packets, c.Bytes + o.Bytes} }

// Reading is what a backend counted, as of its last List.
type Reading struct {
	// New is set in the first reading after the backend's counters started
	// at zero, because its table was created anew.
	New bool
	// IPv4 and IPv6 are what every entry of the family dropped together,
	// those that are gone included.
	IPv4, IPv6 Count
	// PerEntry is set if Entry.Dropped counts, and not if the kernel does
	// not count per entry.
	PerEntry bool
}

// Meter is an Enforcer that counts what its entries drop.
type Meter interface {
	Enforcer
	// Reading returns what the last successful List read, and clears
	// Reading.New.
	Reading() Reading
}

// Enforcer is an enforcement backend, e.g. an nftables set. The Reconciler
// is its only caller and never calls it concurrently.
type Enforcer interface {
	// Setup creates what the backend needs, e.g. its own table; it must be
	// idempotent and keep entries that already exist.
	Setup(ctx context.Context) error
	// List returns the entries currently applied, without expired ones.
	List(ctx context.Context) ([]Entry, error)
	// Apply removes the entries in remove, then adds the ones in add, each
	// with its remaining timeout (Expires - now), so the backend drops
	// them on its own even if obied dies. An entry may be in both: it is
	// replaced with the new expiry, without a moment in which it is not
	// applied, also if it has less than ExpiryTolerance left or expired
	// meanwhile. An entry only in remove has at least that much left.
	// Adding an applied entry without removing it may leave its expiry.
	Apply(ctx context.Context, add, remove []Entry) error
	// Teardown removes everything Setup created, with every entry.
	Teardown(ctx context.Context) error
}

// comparePrefix orders prefixes: IPv4 before IPv6, then by address and
// length.
func comparePrefix(a, b netip.Prefix) int {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c
	}
	return a.Bits() - b.Bits()
}

// sortEntries orders entries by prefix.
func sortEntries(entries []Entry) {
	slices.SortFunc(entries, func(a, b Entry) int { return comparePrefix(a.Prefix, b.Prefix) })
}
