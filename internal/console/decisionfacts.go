package console

import (
	"context"
	"net/netip"
	"time"
)

// Firewall filters of the decisions list (ADR 0022).
const (
	FirewallApplied    = "applied"
	FirewallNotApplied = "not_applied"
)

// Skip reasons of a decided block the firewall does not apply, as the
// reconciler names them.
const (
	SkipAllowlist  = "allowlist"
	SkipMaxEntries = "max_entries"
)

// Decision states, as the decision engine names them.
const (
	StateBlock   = "block"
	StateNone    = "none"
	StateAllowed = "allowed"
)

// DecisionQuery selects and orders a page of the decisions the node holds
// (ADR 0022). The zero value is the first page of every decision, the
// last decided first.
type DecisionQuery struct {
	// State keeps the decisions in that state; Category those holding an
	// active verdict of that category ("reason/protocol"); Publisher those
	// holding one of the publisher with that peer ID; Firewall those the
	// firewall applies (FirewallApplied) or does not (FirewallNotApplied).
	// Empty keeps all.
	State, Category, Publisher, Firewall string
	// Search, if valid, keeps the decisions whose range overlaps it: for an
	// address, its own and those of the networks around it.
	Search netip.Prefix
	// Sort is the order: decided, address, state, score, publishers or
	// expires.
	Sort string
	// After and Before are cursors of the order: the page after or before
	// that decision. Last selects the last page. None selects the first.
	After, Before string
	Last          bool
	Limit         int
}

// DecisionPage is a page of the decisions the node holds.
type DecisionPage struct {
	Items []DecisionItem
	// Total counts the decisions the query selects; Offset is the position
	// of the first item among them.
	Total, Offset int
	// States counts the decisions the query selects without its State, by
	// state.
	States map[string]int
	// Generation is the decision engine's count of re-evaluations when the
	// page was read.
	Generation uint64
}

// DecisionItem is a decision the node holds, as the list shows it.
type DecisionItem struct {
	// Range is the address or network.
	Range netip.Prefix
	// State is StateBlock, StateNone or StateAllowed.
	State            string
	Score, Threshold float64
	// Contributors counts the contributing publishers.
	Contributors, Quorum int
	// Autoblock is set when this node's own verdict alone decided a block.
	Autoblock bool
	// Rule names the operator's rule that decides, if any: force_allow,
	// allowlist or force_block; Protected is set when a protected
	// allow-list entry (built-in, the node's own or a bootstrap peer's
	// address) decides.
	Rule      string
	Protected bool
	// Categories are the categories of its active verdicts, the most
	// counting first; Verdicts counts them.
	Categories []string
	Verdicts   int
	// DecidedAt is when it was last evaluated; ExpiresAt when a block
	// ends, zero otherwise.
	DecidedAt, ExpiresAt time.Time
	// Cursor is its place in the order of the query.
	Cursor string
	// Firewall is how the firewall's last pass left its range.
	Firewall Coverage
}

// Coverage is how the firewall's last successful pass left a range.
type Coverage struct {
	// Applied is set if an entry holds the range: Entry, its own if Entry
	// is the range, else a wider one, until EntryExpires.
	Applied      bool
	Entry        netip.Prefix
	EntryExpires time.Time
	// Skipped is why the pass did not apply the range, SkipAllowlist or
	// SkipMaxEntries; Within is the range it was skipped with: its own, or
	// a wider one it lies in.
	Skipped string
	Within  netip.Prefix
	// Deferred is set if its addition waits until an entry it overlaps
	// expired.
	Deferred bool
	// Gone is set if the last pass applied it but the backend holds it no
	// more, e.g. after the firewall was changed by hand; the next pass
	// adds it again.
	Gone bool
}

// Explanation is why the node decides as it does on one address or
// network, as obiectl explain tells it, with where the firewall stands.
type Explanation struct {
	Range netip.Prefix
	// State, Score, Threshold, Contributors, Quorum and Autoblock are the
	// decision's, evaluated at EvaluatedAt from the verdicts, the
	// overrides and the allow-list as stored then; Reason sums it up.
	State                string
	Score, Threshold     float64
	Contributors, Quorum int
	Autoblock            bool
	// Groups are the groups of publishers that count, by label;
	// GroupsPrevented is set if it is not blocked only because a group
	// counts once.
	Groups          []GroupTally
	GroupsPrevented bool
	// LocalAutoblock is decision.local_autoblock.
	LocalAutoblock bool
	Reason         string
	// ExpiresAt is when a block ends.
	ExpiresAt, EvaluatedAt time.Time
	// Verdicts are the active verdicts, one per publisher, by peer ID.
	Verdicts []Contribution
	// Ruling is what the allow-list and the overrides do to the range.
	Ruling Ruling
	// Kept is set if the node holds a decision on the range: KeptState,
	// as the decisions list shows it, last evaluated at KeptAt.
	Kept      bool
	KeptState string
	KeptAt    time.Time
	// Around are the decisions the node holds on the networks around the
	// range, the widest first.
	Around []DecisionItem
	// Firewall is how the firewall's last pass left the range.
	Firewall Coverage
	// First is the first report that counts. Block is what the entry that
	// holds the range did; nil without one, and if the backend drops
	// nothing.
	First FirstReport
	Block *BlockFacts
}

// FirstReport is who reported an address or network first: ReportedByNode,
// ReportedByPeer, ReportedByOperator, or "" for nobody; and when, if known.
type FirstReport struct {
	By string
	At time.Time
}

// Values of FirstReport.By.
const (
	ReportedByNode     = "this_node"
	ReportedByPeer     = "other_node"
	ReportedByOperator = "operator"
)

// BlockFacts is what an entry of the firewall did.
type BlockFacts struct {
	// Since is when it was first applied.
	Since time.Time
	First FirstReport
	// Counted is set if the kernel counts per entry: Packets and Bytes were
	// dropped since, the last at LastDropped, zero for none.
	Counted        bool
	Packets, Bytes uint64
	LastDropped    time.Time
}

// DroppedFacts is what the firewall dropped since counting began, in
// packets; ReadAt is when it was last read, zero for never.
type DroppedFacts struct {
	IPv4, IPv6    uint64
	Since, ReadAt time.Time
}

// GroupTally is how a group of publishers counts: once, with the highest
// score of its publishers.
type GroupTally struct {
	Group      string
	Publishers int
	Score      float64
}

// Contribution is one publisher's active verdict in an explanation.
type Contribution struct {
	PeerID string
	// Name is the publisher's name in trust.publishers; empty if unlisted.
	Name string
	// Group is the publisher's group in trust.publishers, if any.
	Group string
	// Local is set for this node's own verdicts; Listed for publishers in
	// trust.publishers. Others carry trust.default_weight.
	Local, Listed bool
	// Action is ban or watch; Reason and Protocol say what it is about.
	Action, Reason, Protocol string
	Weight, Confidence       float64
	// Score is Weight × Confidence if the verdict contributes, else 0.
	Score       float64
	Contributes bool
	IssuedAt    time.Time
	ExpiresAt   time.Time
}

// Ruling is what the operator's allow-list and overrides do to a range.
type Ruling struct {
	// Effect is allow, block or empty if no rule applies; Rule is
	// force_allow, allowlist or force_block.
	Effect, Rule string
	// Source is where an allow-list entry comes from (builtin, self,
	// bootstrap, config, file, host, set) or "override"; Protected is set for the
	// built-in, own and bootstrap entries, which even a force-block cannot
	// overrule.
	Source    string
	Protected bool
	// Match is the allow-listed range or the override's indicator key;
	// Label describes an allow-list entry, Note an override.
	Match, Label, Note string
	// Set is the provider set of an entry that comes from one.
	Set ProviderSet
	// ExpiresAt is when an override ends; zero if it does not.
	ExpiresAt time.Time
	// Reason explains the ruling in one line.
	Reason string
}

// Firewall is the firewall's condition for the firewall view.
type Firewall struct {
	// Facts are the enforcement settings and the condition after the last
	// pass, as the overview shows them.
	Facts EnforceFacts
	// Blocking are the emergency stop and the trial.
	Blocking BlockingFacts
	// Pass is the last successful pass; nil before the first one.
	Pass *FirewallPass
	// ExpiryTolerance is how far an entry's expiry may drift from the
	// decided one before the reconciler replaces it.
	ExpiryTolerance time.Duration
	// Dropped is what the firewall dropped; nil if the backend drops
	// nothing.
	Dropped *DroppedFacts
}

// FirewallPass is what the last successful enforcement pass left.
type FirewallPass struct {
	// Mode is the node mode of the pass; At is when it ended.
	Mode string
	At   time.Time
	// Entries counts the entries the backend holds after it; Deferred the
	// additions that wait until an entry they overlap expired.
	Entries, Deferred int
	// Seq changes whenever what the pass left changes.
	Seq uint64
}

// FirewallEntry is an entry the backend applies, with the decision the
// node holds on the same range.
type FirewallEntry struct {
	Range   netip.Prefix
	Expires time.Time
	// Key, State and ExpiresAt are those of the decision on Range; Key is
	// empty if the node holds none.
	Key, State string
	ExpiresAt  time.Time
	// Block is what the entry did; nil if the backend drops nothing.
	Block *BlockFacts
}

// FirewallListing is what the backend applies right now, compared with
// the decided blocks.
type FirewallListing struct {
	// Entries are the backend's entries, ordered by range, each with the
	// decision on its range.
	Entries []FirewallEntry
	// Missing is the first page of the decided blocks that no listed entry
	// holds, with how the last pass left them.
	Missing DecisionPage
}

// DecisionSource reads the decisions and the firewall for the decisions,
// explanation and firewall views (ADR 0022). The daemon implements it with
// cheap reads only, and every read works while its subsystem is stopped.
type DecisionSource interface {
	// Decisions reads the page of the decisions q selects.
	Decisions(q DecisionQuery) DecisionPage
	// Generation is the decision engine's count of re-evaluations.
	Generation() uint64
	// Categories counts the decisions holding an active verdict of each
	// category.
	Categories() map[string]int
	// Explain re-evaluates the address or network p like obiectl explain;
	// it fails for a range that is no indicator, e.g. one broader than
	// /16, and when the verdicts cannot be read.
	Explain(p netip.Prefix) (Explanation, error)
	// Firewall reads the firewall's condition.
	Firewall() Firewall
	// FirewallEntries lists the entries the backend applies right now,
	// none in observe mode, and the first missing of the decided blocks
	// that none of them holds (none for 0).
	FirewallEntries(ctx context.Context, missing int) (FirewallListing, error)
}
