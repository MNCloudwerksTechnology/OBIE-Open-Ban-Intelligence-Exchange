// Package store keeps the node's durable local state in BadgerDB: the events
// it accepted, the latest verdict of every publisher on every indicator,
// revocations and operator overrides.
//
// Events expire with their verdict's TTL. Replayed events, verdicts older than
// the publisher's current one and revocations by anyone but the verdict's
// publisher are ignored. Subscribers are notified whenever the set of active
// verdicts or the override of an indicator changes, including by expiry. See
// ADR 0008 for the key layout and the rules. Verdicts that were revoked or
// expired are kept for store.ended_retention (30 days by default) after
// their expiry, for the operator to see and to trace blocks back to them
// (ADR 0023, ADR 0032).
package store

import (
	"errors"
	"time"

	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// Name is the subsystem name of the store.
const Name = "store"

// DirName is the name of the database directory in node.state_dir.
const DirName = "db"

// Errors returned by the store.
var (
	// ErrNotFound is returned when an event or override does not exist or
	// has expired.
	ErrNotFound = errors.New("not found")
	// ErrClosed is returned when the database is not open.
	ErrClosed = errors.New("store is not open")
	// ErrNotSynced is returned for a change that took effect, but could not
	// be brought onto the disk.
	ErrNotSynced = errors.New("it took effect, but may not survive a power loss")
	// ErrInvalid is returned for events or overrides the store cannot hold.
	ErrInvalid = errors.New("invalid")
	// errCorrupt marks a stored value that cannot be decoded.
	errCorrupt = errors.New("corrupt value")
)

// Store is the node's local state, shared by the mesh, the admin API and the
// decision engine. Events passed to Put must have been validated, e.g. by
// obieproto.Decode.
type Store interface {
	// Put stores ev and reports whether it was accepted. Duplicates, expired
	// events, verdicts not newer than the publisher's current one on the
	// indicator and revocations by anyone but the verdict's publisher are
	// ignored (accepted is false, err is nil). A revocation of a verdict the
	// store has not seen yet is accepted and held until it expires, unless
	// the store holds the most of them (ADR 0042); it takes effect only if the verdict arrives from the same publisher for the same
	// indicator, and is counted as ignored otherwise. An event of this node
	// is on disk when Put returns; if only that failed, Put returns true and
	// the error. While the disk is full or read-only, Put stores nothing and
	// returns an error matching ErrDiskFull or ErrReadOnly (ADR 0037).
	Put(ev *obieproto.Event) (accepted bool, err error)
	// PutOutgoing is Put for an event of this node that is to be sent to its
	// peers. If it is accepted, it waits until Sent, across restarts, unless
	// it expires. The peers get only what they need: a verdict that replaces
	// a waiting one takes its place, and one withdrawn before any peer could
	// know of it is not sent, nor is its revocation (ADR 0050).
	PutOutgoing(ev *obieproto.Event) (accepted bool, err error)
	// PutLocal is Put for a verdict of this node that no peer is to learn of.
	// PutOutgoing of its revocation sends nothing either (ADR 0056).
	PutLocal(ev *obieproto.Event) (accepted bool, err error)
	// PeersHave reports whether the verdict with the given ID is local: one
	// that PutLocal stored. If so, instead is the ID of the verdict of this
	// node that it replaced here and peers may still count, "" for none.
	PeersHave(id string) (instead string, local bool, err error)
	// NextOutgoing returns the event to be sent next, or ErrNotFound if none
	// waits: revocations first, then verdicts, each in the order they were
	// put. It waits on until Sent.
	NextOutgoing() (*obieproto.Event, error)
	// Sent ends the wait of the event with the given ID, if it waits.
	Sent(id string) error
	// Waiting reports whether the event with the given ID waits to be sent.
	Waiting(id string) bool
	// Outgoing counts the events that wait to be sent.
	Outgoing() Outgoing
	// Get returns the stored, unexpired event with the given ID or
	// ErrNotFound. Of publishers that are not trusted only the events of
	// their latest verdicts are stored.
	Get(id string) (*obieproto.Event, error)
	// Seen reports whether Put already saw an event with the given ID that
	// has not expired, whether it was accepted or ignored; a Put of that ID
	// would be a duplicate.
	Seen(id string) (bool, error)
	// ActiveVerdicts returns the unrevoked verdicts on the indicator (by
	// obieproto.Indicator.Key) that are active at now, at most one per
	// publisher, ordered by publisher.
	ActiveVerdicts(indicatorKey string, now time.Time) ([]*obieproto.Event, error)
	// FirstReports returns when each publisher of an active verdict on the
	// indicator first reported it, by publisher: when it issued the first of
	// its verdicts that followed each other while active, since a repeated
	// report replaces the verdict before.
	FirstReports(indicatorKey string, now time.Time) (map[string]time.Time, error)
	// ListIndicators returns the indicators with at least one active verdict
	// at now that match filter, ordered by key, one page at a time.
	ListIndicators(now time.Time, filter Filter, page Page) (IndicatorPage, error)
	// Subscribe registers fn to be called after every change of an
	// indicator's active verdicts or override. It returns a function that
	// removes the subscription.
	Subscribe(fn func(Change)) (unsubscribe func())

	// SetOverride stores or replaces the operator override of an indicator,
	// on disk when it returns. It works while the disk is full, but not
	// while it is read-only.
	SetOverride(o Override) error
	// Override returns the override of the indicator that is in effect at
	// now or ErrNotFound.
	Override(indicatorKey string, now time.Time) (Override, error)
	// DeleteOverride removes the override of the indicator and reports
	// whether one existed.
	DeleteOverride(indicatorKey string) (bool, error)
	// Overrides returns every override in effect at now, ordered by key.
	Overrides(now time.Time) ([]Override, error)
}

// Reason says why an indicator changed.
type Reason string

// Change reasons.
const (
	// ReasonVerdict: a verdict was added or replaced by a newer one.
	ReasonVerdict Reason = "verdict"
	// ReasonRevoke: an active verdict was revoked by its publisher.
	ReasonRevoke Reason = "revoke"
	// ReasonExpiry: an active verdict or an override expired.
	ReasonExpiry Reason = "expiry"
	// ReasonOverride: an override was set or deleted.
	ReasonOverride Reason = "override"
	// ReasonEvict: an active verdict was evicted to keep the store within
	// its capacity (Options.MaxIndicators).
	ReasonEvict Reason = "evict"
)

// Change notifies that the state of an indicator changed. It carries no
// state; subscribers re-read the indicator.
type Change struct {
	// Key is the indicator's obieproto.Indicator.Key.
	Key    string
	Reason Reason
}

// Filter restricts ListIndicators. Zero fields match everything.
type Filter struct {
	// Kind matches the indicator kind, e.g. obieproto.KindIPv4.
	Kind string
	// Publisher matches indicators with an active verdict by this peer ID.
	Publisher string
}

// Page selects a page of ListIndicators.
type Page struct {
	// After is the key of the last indicator of the previous page; empty for
	// the first page.
	After string
	// Limit is the page size; 0 means DefaultPageLimit, larger values than
	// MaxPageLimit are capped.
	Limit int
}

// Page size limits.
const (
	DefaultPageLimit = 100
	MaxPageLimit     = 1000
)

// IndicatorState is an indicator with its active verdicts.
type IndicatorState struct {
	Key       string
	Indicator obieproto.Indicator
	// Verdicts are the active verdicts, one per publisher, by publisher.
	Verdicts []*obieproto.Event
}

// IndicatorPage is one page of ListIndicators.
type IndicatorPage struct {
	Items []IndicatorState
	// Next is the Page.After of the following page; empty on the last page.
	Next string
}

// VerdictPage is one page of DB.PublisherVerdicts.
type VerdictPage struct {
	// Verdicts are active verdicts of one publisher, by indicator key.
	Verdicts []*obieproto.Event
	// Next is the Page.After of the following page; empty on the last page.
	Next string
}

// Action is what an operator override enforces.
type Action string

// Override actions.
const (
	ForceAllow Action = "force_allow"
	ForceBlock Action = "force_block"
)

// Override is an operator decision on an indicator that takes precedence
// over the verdicts of the mesh.
type Override struct {
	Indicator obieproto.Indicator `json:"indicator"`
	Action    Action              `json:"action"`
	Note      string              `json:"note,omitempty"`
	CreatedAt time.Time           `json:"created_at"`
	// ExpiresAt is when the override ends; zero means never.
	ExpiresAt time.Time `json:"expires_at"`
}

// Active reports whether the override is in effect at now.
func (o *Override) Active(now time.Time) bool {
	return o.ExpiresAt.IsZero() || now.Before(o.ExpiresAt)
}

// Stats counts the outcomes of Put since the DB was started; the counts are
// not persisted. Early revocations found to be ignored when their verdict
// arrives are counted in ForeignRevoke or InvalidRevoke although Put had
// accepted them.
type Stats struct {
	Accepted      uint64
	Duplicate     uint64
	Stale         uint64
	Expired       uint64
	ForeignRevoke uint64
	InvalidRevoke uint64
	// Full counts new verdicts refused because the store was full and
	// every stored verdict expires later.
	Full uint64
	// Evicted counts stored verdicts evicted to make room.
	Evicted uint64
	// Refused counts events not stored because the disk was full or
	// read-only.
	Refused uint64
	// RevokeFull counts revocations of verdicts the store had not seen that
	// it did not keep, because it keeps the most of them.
	RevokeFull uint64
}
