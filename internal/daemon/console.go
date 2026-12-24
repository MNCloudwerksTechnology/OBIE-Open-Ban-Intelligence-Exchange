package daemon

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/MNCloudwerksTechnology/obie/internal/admin"
	"github.com/MNCloudwerksTechnology/obie/internal/audit"
	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
	"github.com/MNCloudwerksTechnology/obie/internal/config"
	"github.com/MNCloudwerksTechnology/obie/internal/console"
	"github.com/MNCloudwerksTechnology/obie/internal/decision"
	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
	"github.com/MNCloudwerksTechnology/obie/internal/gossip"
	"github.com/MNCloudwerksTechnology/obie/internal/mesh"
	"github.com/MNCloudwerksTechnology/obie/internal/sovereignty"
	"github.com/MNCloudwerksTechnology/obie/internal/store"
	"github.com/MNCloudwerksTechnology/obie/internal/tally"
	"github.com/MNCloudwerksTechnology/obie/pkg/obieproto"
)

// consoleConfig returns cfg with the test hook Testing.ConsoleListen
// applied.
func consoleConfig(cfg config.Console, t Testing) config.Console {
	if t.ConsoleListen != "" {
		cfg.Listen = t.ConsoleListen
	}
	return cfg
}

// consoleService is the admin API's view of the web console.
type consoleService struct {
	console *console.Console
}

func (s consoleService) Console() admin.ConsoleResponse {
	return consoleResponse(s.console.State(), s.console.Token())
}

func (s consoleService) RotateConsoleToken() admin.ConsoleResponse {
	token := s.console.RotateToken()
	return consoleResponse(s.console.State(), token)
}

// consoleResponse converts the console's state into its admin API wire
// type.
func consoleResponse(st console.State, token string) admin.ConsoleResponse {
	resp := admin.ConsoleResponse{Enabled: st.Enabled, Listen: st.Listen, URL: st.URL, Token: token}
	if st.Err != nil {
		resp.Error = st.Err.Error()
	}
	return resp
}

// consoleFacts reads the node's numbers for the console's overview, with
// cheap reads only: counts the subsystems keep and the short list of
// overrides (ADR 0020). Every read works while its subsystem is stopped.
type consoleFacts struct {
	mesh       *mesh.Mesh
	engine     *decision.Engine
	reconciler *enforce.Reconciler
	store      *store.DB
	loads      *configLoads
	enforce    config.Enforce
	blocking   *blocking.Control
	now        func() time.Time
}

func (f *consoleFacts) read() console.Facts {
	peers := f.mesh.PeerCounts()
	counts := f.engine.Counts()
	overrides, overridesErr := f.store.Overrides(f.now())
	return console.Facts{
		Peers: console.PeerFacts{Connected: peers.Connected, Bootstrap: peers.Bootstrap, Configured: peers.Configured},
		Decisions: console.DecisionFacts{
			Block:      counts.Decisions[decision.StateBlock],
			None:       counts.Decisions[decision.StateNone],
			Allowed:    counts.Decisions[decision.StateAllowed],
			Indicators: counts.Indicators,
			Verdicts:   counts.Verdicts,
		},
		Enforce:  enforceFacts(f.reconciler.Status(), f.enforce),
		Blocking: blockingFacts(f.blocking.Status()),
		Store: console.StoreFacts{Overrides: len(overrides), OverridesErr: overridesErr,
			VerdictRecords: f.store.Verdicts(), EventsAccepted: f.store.Stats().Accepted},
		Config: configFacts(f.loads.record()),
	}
}

// enforceFacts converts the reconciler's status and the enforce settings
// cfg for the console.
func enforceFacts(st enforce.Status, cfg config.Enforce) console.EnforceFacts {
	e := console.EnforceFacts{
		Backend:    string(cfg.Backend),
		MaxEntries: cfg.MaxEntries,
		Mode:       string(st.Mode),
		Applied:    st.Applied,
		Blocks:     st.Blocks,
		Covered:    st.Covered,
		Refused:    st.SkippedBlocks[enforce.SkipAllowlist],
		Capped:     st.SkippedBlocks[enforce.SkipMaxEntries],
		Failures:   st.Failures,
		RetryIn:    st.RetryIn,
	}
	if st.Err != nil {
		e.Err = st.Err.Error()
	}
	return e
}

// blockingFacts converts the state of the blocking switch for the console.
func blockingFacts(s blocking.Status) console.BlockingFacts {
	change := func(action audit.Action, a blocking.Actor) console.BlockingChange {
		return console.BlockingChange{Action: string(action), Origin: a.Origin, UserID: a.UserID, UserName: a.UserName, Note: a.Note, At: a.At}
	}
	f := console.BlockingFacts{State: string(s.State), ConfiguredMode: string(s.ConfiguredMode), WithdrawErr: s.WithdrawError, SaveErr: s.SaveError}
	switch s.State {
	case blocking.StateTrial:
		f.Until, f.Change = s.Trial.Until, change(audit.ActionBlockingTrialStarted, s.Trial.Actor)
	case blocking.StateStopped:
		f.Change = change(audit.ActionBlockingStopped, s.Stop.Actor)
		if s.Stop.Until != nil {
			f.Until = *s.Stop.Until
		}
	}
	if s.Last != nil {
		f.Last = change(s.Last.Action, s.Last.Actor)
	}
	return f
}

// configFacts converts the record of the configuration loads for the
// console.
func configFacts(rec loadRecord) console.ConfigFacts {
	c := console.ConfigFacts{LoadedAt: rec.LoadedAt, Reloaded: rec.Reloaded, RejectedAt: rec.RejectedAt, RestartKeys: rec.RestartKeys}
	if rec.Rejected != nil {
		c.Rejected = rec.Rejected.Error()
	}
	return c
}

// consolePeers reads the node's peers for the console's peers view: the
// mesh's known peers and the engine's verdict counts per publisher, both
// cheap, and on request one publisher's verdicts from the store
// (ADR 0021). Every read works while its subsystem is stopped.
type consolePeers struct {
	mesh *mesh.Mesh
	// external are the external peers; nil without them.
	external *externalGroup
	engine   *decision.Engine
	store    *store.DB
	now      func() time.Time
}

func (p *consolePeers) read() console.PeerSet {
	known := append(p.mesh.KnownPeers(), p.external.knownPeers()...)
	counts := p.engine.PublisherCounts()
	set := console.PeerSet{
		Peers:         make([]console.Peer, len(known)),
		DefaultWeight: p.mesh.DefaultWeight(),
		LocalWeight:   p.engine.Policy().LocalWeight,
		Verdicts:      make(map[string]console.VerdictCount, len(counts)),
		EventWindow:   gossip.TallyWindow,
	}
	for i := range known {
		set.Peers[i] = consolePeer(&known[i])
	}
	for id, c := range counts {
		set.Verdicts[id] = console.VerdictCount{Held: c.Verdicts, Counting: c.Counting}
	}
	return set
}

// verdicts reads up to limit of the active verdicts held from the
// publisher id, after the indicator key after.
func (p *consolePeers) verdicts(id, after string, limit int) (console.VerdictPage, error) {
	page, err := p.store.PublisherVerdicts(id, p.now(), store.Page{After: after, Limit: limit})
	if err != nil {
		return console.VerdictPage{}, err
	}
	out := console.VerdictPage{Verdicts: make([]console.Verdict, len(page.Verdicts)), Next: page.Next}
	for i, ev := range page.Verdicts {
		out.Verdicts[i] = consoleVerdict(ev)
	}
	return out, nil
}

// consolePeer converts a peer the mesh knows for the console.
func consolePeer(k *mesh.KnownPeer) console.Peer {
	return console.Peer{
		ID:             k.ID,
		Name:           k.Name,
		Bootstrap:      k.Bootstrap,
		Publisher:      k.Publisher,
		Connected:      k.Connected,
		Addrs:          k.Addrs,
		ConnectedSince: k.ConnectedSince,
		Latency:        k.Latency,
		LastSeen:       k.LastSeen,
		DialError:      k.DialError,
		DialFailedAt:   k.DialFailedAt,
		Weight:         k.TrustWeight,
		Events:         eventCounts(k.Events),
		GossipScore:    consoleGossipScore(k.GossipScore),
	}
}

// consoleGossipScore converts a peer's GossipSub score for the console;
// nil for none.
func consoleGossipScore(s *gossip.PeerScore) *console.GossipScore {
	if s == nil {
		return nil
	}
	return &console.GossipScore{Score: s.Score, Below: s.Below(), TimeInMesh: s.TimeInMesh,
		FirstMessageDeliveries: s.FirstMessageDeliveries, InvalidMessageDeliveries: s.InvalidMessageDeliveries,
		IPColocationFactor: s.IPColocationFactor, BehaviourPenalty: s.BehaviourPenalty,
		AppSpecificScore: s.AppSpecificScore, ReadAt: s.ReadAt}
}

// eventCounts sorts the outcomes of a peer's events into accepted ones,
// duplicates and rejected ones by reason.
func eventCounts(outcomes map[gossip.Outcome]int) console.EventCounts {
	var e console.EventCounts
	for o, n := range outcomes {
		switch o {
		case gossip.Accepted:
			e.Accepted += n
		case gossip.Duplicate:
			e.Duplicates += n
		default:
			if e.Rejected == nil {
				e.Rejected = map[string]int{}
			}
			e.Rejected[string(o)] += n
		}
	}
	return e
}

// consoleVerdict converts a verdict event for the console.
func consoleVerdict(ev *obieproto.Event) console.Verdict {
	v := console.Verdict{Key: ev.Key(), Address: ev.Indicator.Value, Protocol: ev.Protocol, ExpiresAt: ev.ExpiresAt()}
	if ev.Verdict != nil {
		v.Action, v.Confidence = ev.Verdict.SuggestedAction, ev.Verdict.Confidence
	}
	if ev.Evidence != nil {
		v.Reason = ev.Evidence.Reason
	}
	return v
}

// consoleDecisions reads the decisions, explanations and the firewall for
// the console's decisions and firewall views, with cheap reads only: a
// page of the engine's decisions, one indicator's verdicts, the
// reconciler's snapshot, and on request the backend's entries (ADR 0022).
// Every read works while its subsystem is stopped. The engine and the
// reconciler are set before anything starts.
type consoleDecisions struct {
	engine     *decision.Engine
	reconciler *enforce.Reconciler
	enforce    config.Enforce
	counts     *blockCounts
	blocking   *blocking.Control // nil in tests without one
}

var _ console.DecisionSource = (*consoleDecisions)(nil)

// Decisions reads the page of the kept decisions q selects; the firewall
// filter asks the reconciler's last pass.
func (d *consoleDecisions) Decisions(q console.DecisionQuery) console.DecisionPage {
	snap := d.reconciler.Snapshot()
	dq := decision.Query{State: decision.State(q.State), Category: q.Category, Publisher: q.Publisher, Overlapping: q.Search,
		Sort: decision.Sort(q.Sort), After: q.After, Before: q.Before, Last: q.Last, Limit: q.Limit}
	switch q.Firewall {
	case console.FirewallApplied:
		dq.Where = snap.Applies
	case console.FirewallNotApplied:
		dq.Where = func(p netip.Prefix) bool { return !snap.Applies(p) }
	}
	page := d.engine.Browse(dq)
	out := console.DecisionPage{Items: make([]console.DecisionItem, len(page.Items)), Total: page.Total, Offset: page.Offset,
		States: make(map[string]int, len(page.States)), Generation: page.Generation}
	for s, n := range page.States {
		out.States[string(s)] = n
	}
	for i := range page.Items {
		it := &page.Items[i]
		out.Items[i] = consoleDecisionItem(&it.Decision, snap)
		out.Items[i].Categories, out.Items[i].Verdicts, out.Items[i].Cursor = it.Categories, it.Verdicts, it.Cursor
	}
	return out
}

// Generation is the engine's count of re-evaluations.
func (d *consoleDecisions) Generation() uint64 { return d.engine.Generation() }

// Categories counts the kept decisions by the categories of their
// verdicts.
func (d *consoleDecisions) Categories() map[string]int { return d.engine.Categories() }

// Explain re-evaluates the range p like obiectl explain, with the kept
// decisions on the networks around it and the firewall's last pass.
func (d *consoleDecisions) Explain(p netip.Prefix) (console.Explanation, error) {
	ind, err := indicatorOfRange(p)
	if err != nil {
		return console.Explanation{}, fmt.Errorf("%w: %w", console.ErrNoIndicator, err)
	}
	dec, err := d.engine.Explain(ind)
	if err != nil {
		return console.Explanation{}, err
	}
	snap := d.reconciler.Snapshot()
	policy := d.engine.Policy()
	cover := snap.Lookup(p)
	ex := console.Explanation{
		Range: p, State: string(dec.State), Score: dec.Score, Threshold: dec.Threshold,
		Contributors: dec.Contributors, Quorum: dec.Quorum, Autoblock: dec.Autoblock, LocalAutoblock: policy.LocalAutoblock,
		Reason: dec.Reason, ExpiresAt: dec.ExpiresAt, EvaluatedAt: dec.EvaluatedAt,
		Verdicts: make([]console.Contribution, len(dec.Publishers)), Ruling: consoleRuling(&dec.Sovereignty, dec.EvaluatedAt),
		Firewall: consoleCoverage(cover), GroupsPrevented: dec.GroupsPrevented,
	}
	first := dec.First
	if cover.Applied {
		var block tally.Block
		if ex.Block, block = d.counts.console(cover.Entry.Prefix); ex.Block != nil && cover.Entry.Prefix == p {
			first = block.First
		}
	}
	ex.First = consoleFirst(first)
	for _, g := range dec.Groups {
		ex.Groups = append(ex.Groups, console.GroupTally{Group: g.Group, Publishers: g.Publishers, Score: g.Score})
	}
	for i, c := range dec.Publishers {
		_, listed := policy.Weights[c.PeerID]
		ex.Verdicts[i] = console.Contribution{PeerID: c.PeerID, Name: c.Name, Group: c.Group, Local: c.Local, Listed: listed && !c.Local,
			Action: c.Action, Reason: c.Reason, Protocol: c.Protocol, Weight: c.Weight, Confidence: c.Confidence,
			Score: c.Score, Contributes: c.Contributes, IssuedAt: c.IssuedAt, ExpiresAt: c.ExpiresAt}
	}
	if kept, ok := d.engine.Decision(ind.Key()); ok {
		ex.Kept, ex.KeptState, ex.KeptAt = true, string(kept.State), kept.EvaluatedAt
	}
	for _, around := range d.engine.Covering(p) {
		ex.Around = append(ex.Around, consoleDecisionItem(&around, snap))
	}
	return ex, nil
}

// Firewall reads the reconciler's condition and its last pass.
func (d *consoleDecisions) Firewall() console.Firewall {
	fw := console.Firewall{Facts: enforceFacts(d.reconciler.Status(), d.enforce), ExpiryTolerance: enforce.ExpiryTolerance}
	if d.counts != nil && d.counts.tally != nil {
		t := d.counts.tally.Totals()
		fw.Dropped = &console.DroppedFacts{IPv4: t.IPv4.Packets, IPv6: t.IPv6.Packets, Since: t.Since, ReadAt: t.ReadAt}
	}
	if d.blocking != nil {
		fw.Blocking = blockingFacts(d.blocking.Status())
	}
	if snap := d.reconciler.Snapshot(); snap != nil {
		fw.Pass = &console.FirewallPass{Mode: string(snap.Mode), At: snap.At, Entries: len(snap.Entries),
			Deferred: len(snap.Deferred), Seq: snap.Seq}
	}
	return fw
}

// FirewallEntries lists the entries the backend applies right now, each
// with the kept decision on its range (one engine lock for all of them),
// and the first missing decided blocks that none of them holds: compared
// with what the backend lists, not with the last pass, so an entry lost
// since shows (ADR 0022).
func (d *consoleDecisions) FirewallEntries(ctx context.Context, missing int) (console.FirewallListing, error) {
	entries, err := d.reconciler.Entries(ctx)
	if err != nil {
		return console.FirewallListing{}, err
	}
	slices.SortFunc(entries, func(a, b enforce.Entry) int {
		return cmp.Or(a.Prefix.Addr().Compare(b.Prefix.Addr()), cmp.Compare(a.Prefix.Bits(), b.Prefix.Bits()))
	})
	listing := console.FirewallListing{Entries: make([]console.FirewallEntry, len(entries))}
	keys := make([]string, len(entries))
	for i, e := range entries {
		listing.Entries[i] = console.FirewallEntry{Range: e.Prefix, Expires: e.Expires}
		listing.Entries[i].Block, _ = d.counts.console(e.Prefix)
		keys[i] = keyOfRange(e.Prefix)
	}
	d.engine.Lookup(keys, func(i int, dec *decision.Decision) {
		listing.Entries[i].Key, listing.Entries[i].State, listing.Entries[i].ExpiresAt = keys[i], string(dec.State), dec.ExpiresAt
	})
	if missing > 0 {
		held := enforce.NewEntryIndex(entries)
		page := d.engine.Browse(decision.Query{State: decision.StateBlock, Limit: missing,
			Where: func(p netip.Prefix) bool { return !held.Holds(p) }})
		snap := d.reconciler.Snapshot()
		listing.Missing = console.DecisionPage{Items: make([]console.DecisionItem, len(page.Items)), Total: page.Total,
			Generation: page.Generation}
		for i := range page.Items {
			it := consoleDecisionItem(&page.Items[i].Decision, snap)
			if it.Firewall.Applied {
				it.Firewall = console.Coverage{Gone: true}
			}
			listing.Missing.Items[i] = it
		}
	}
	return listing, nil
}

// keyOfRange returns the key of the indicator naming the range p, as the
// engine keeps it; a range no indicator may name has no decision.
func keyOfRange(p netip.Prefix) string {
	return rangeIndicator(p).Key()
}

// indicatorOfRange returns the indicator naming the range p: an IPv4 or
// IPv6 address, or a CIDR range; it fails for a range no indicator may
// name, e.g. one broader than /16.
func indicatorOfRange(p netip.Prefix) (obieproto.Indicator, error) {
	ind := rangeIndicator(p)
	if err := ind.Normalize(); err != nil {
		return obieproto.Indicator{}, err
	}
	return ind, nil
}

// consoleDecisionItem converts a kept decision for the console, with how
// the firewall's last pass left its range.
func consoleDecisionItem(d *decision.Decision, snap *enforce.Snapshot) console.DecisionItem {
	p, _ := sovereignty.PrefixOf(d.Indicator)
	return console.DecisionItem{Range: p, State: string(d.State), Score: d.Score, Threshold: d.Threshold,
		Contributors: d.Contributors, Quorum: d.Quorum, Autoblock: d.Autoblock, Rule: string(d.Sovereignty.Rule),
		Protected: d.Sovereignty.Rule == sovereignty.RuleAllowlist && d.Sovereignty.Source.Protected(),
		DecidedAt: d.EvaluatedAt, ExpiresAt: d.ExpiresAt, Firewall: consoleCoverage(snap.Lookup(p))}
}

// consoleCoverage converts how the firewall's last pass left a range.
func consoleCoverage(c enforce.Coverage) console.Coverage {
	return console.Coverage{Applied: c.Applied, Entry: c.Entry.Prefix, EntryExpires: c.Entry.Expires, Skipped: c.Skipped,
		Within: c.Within, Deferred: c.Deferred}
}

// consoleRuling converts what the allow-list and the overrides do.
func consoleRuling(r *sovereignty.Ruling, now time.Time) console.Ruling {
	return console.Ruling{Effect: string(r.Effect), Rule: string(r.Rule), Source: string(r.Source), Protected: r.Source.Protected(),
		Match: r.Match, Label: r.Label, Set: consoleSet(r.Set, now), Note: r.Note, ExpiresAt: r.ExpiresAt, Reason: r.Reason}
}

// consoleVerdicts reads the verdicts for the console's verdicts view: a
// page of the engine's active verdicts, with their events from the store
// one indicator at a time, or a page of the verdicts the store kept once
// they ended, and the totals by publisher (ADR 0023). Every read works
// while its subsystem is stopped. The engine is set before anything
// starts.
type consoleVerdicts struct {
	engine *decision.Engine
	store  *store.DB
	now    func() time.Time
}

var _ console.VerdictSource = (*consoleVerdicts)(nil)

// Verdicts reads the page of the verdicts q selects, and counts those
// that match in every state.
func (v *consoleVerdicts) Verdicts(q console.VerdictQuery) (console.VerdictList, error) {
	var key string
	if q.Range.IsValid() {
		ind, err := indicatorOfRange(q.Range)
		if err != nil {
			return console.VerdictList{}, fmt.Errorf("%w: %w", console.ErrNoIndicator, err)
		}
		key = ind.Key()
	}
	// Both sources count their matches; only the one of q's state reads a
	// page.
	active := q.State == console.VerdictActive
	aq := decision.VerdictQuery{Publisher: q.Publisher, Except: q.Except, Category: q.Category, Key: key, Limit: 1}
	eq := store.EndedFilter{Key: key, Publisher: q.Publisher, Except: q.Except, Category: q.Category}
	ep := store.Page{Limit: q.Limit}
	if active {
		aq.After, aq.Limit = q.After, q.Limit
	} else {
		eq.State, ep.After = store.EndedState(q.State), q.After
	}
	page := v.engine.Verdicts(aq)
	ended, err := v.store.EndedVerdicts(eq, ep)
	if err != nil {
		return console.VerdictList{}, err
	}
	list := console.VerdictList{States: map[string]int{console.VerdictActive: page.Total,
		console.VerdictRevoked: ended.States[store.EndedRevoked], console.VerdictExpired: ended.States[store.EndedExpired]}}
	policy := v.engine.Policy()
	if !active {
		list.Total, list.Offset, list.Next = ended.Total, ended.Offset, ended.Next
		for _, e := range ended.Verdicts {
			it := consoleVerdictItem(e.Event, &policy)
			it.State, it.Cursor = q.State, e.Cursor
			if r := e.Revocation; r != nil {
				it.Revocation = &console.VerdictRevocation{ID: r.ID, Reason: r.Reason, At: r.At}
			}
			list.Items = append(list.Items, it)
		}
		v.decisionStates(list.Items)
		return list, nil
	}
	list.Total, list.Offset = page.Total, page.Offset
	if n := len(page.Verdicts); n > 0 && page.Offset+n < page.Total {
		list.Next = page.Verdicts[n-1].Cursor
	}
	items, err := v.activeItems(page.Verdicts, &policy)
	list.Items = items
	return list, err
}

// activeItems reads the events of the engine's active verdicts from the
// store, one indicator at a time. A verdict that ended since the engine
// was read is left out.
func (v *consoleVerdicts) activeItems(verdicts []decision.ActiveVerdict, policy *decision.Policy) ([]console.VerdictItem, error) {
	now := v.now()
	var items []console.VerdictItem
	var events []*obieproto.Event
	for i, a := range verdicts {
		if i == 0 || verdicts[i-1].Key != a.Key {
			var err error
			if events, err = v.store.ActiveVerdicts(a.Key, now); err != nil {
				return nil, err
			}
		}
		j := slices.IndexFunc(events, func(ev *obieproto.Event) bool { return ev.Publisher.PeerID == a.Publisher })
		if j < 0 {
			continue
		}
		it := consoleVerdictItem(events[j], policy)
		it.State, it.Counts, it.Decision, it.Cursor = console.VerdictActive, a.Counts, string(a.State), a.Cursor
		items = append(items, it)
	}
	return items, nil
}

// decisionStates sets the state of the decision the engine keeps on the
// range of every item, under one engine lock.
func (v *consoleVerdicts) decisionStates(items []console.VerdictItem) {
	keys := make([]string, len(items))
	for i := range items {
		keys[i] = keyOfRange(items[i].Range)
	}
	v.engine.Lookup(keys, func(i int, d *decision.Decision) { items[i].Decision = string(d.State) })
}

// Totals counts the active verdicts by publisher, which the engine keeps,
// and the ended ones, which the store counts as it keeps them.
func (v *consoleVerdicts) Totals() (console.VerdictTotals, error) {
	ended, err := v.store.EndedCounts()
	if err != nil {
		return console.VerdictTotals{}, err
	}
	t := console.VerdictTotals{ByPublisher: make(map[string]console.VerdictCounts, len(ended.ByPublisher)),
		Retention: v.store.EndedRetention(), EndedMax: ended.Max, EndedFull: map[string]bool{
			console.VerdictRevoked: ended.Full[store.EndedRevoked], console.VerdictExpired: ended.Full[store.EndedExpired]}}
	for id, c := range v.engine.PublisherCounts() {
		t.ByPublisher[id] = console.VerdictCounts{Active: c.Verdicts, Counting: c.Counting}
	}
	for id, c := range ended.ByPublisher {
		counts := t.ByPublisher[id]
		counts.Revoked, counts.Expired = c.Revoked, c.Expired
		t.ByPublisher[id] = counts
	}
	return t, nil
}

// Categories counts the kept decisions by the categories of their
// verdicts.
func (v *consoleVerdicts) Categories() map[string]int { return v.engine.Categories() }

// consoleVerdictItem converts a verdict event for the verdicts view, with
// its publisher's trust weight under policy.
func consoleVerdictItem(ev *obieproto.Event, policy *decision.Policy) console.VerdictItem {
	p, _ := sovereignty.PrefixOf(ev.Indicator)
	it := console.VerdictItem{Range: p, EventID: ev.ID, Publisher: ev.Publisher.PeerID, Local: ev.Publisher.PeerID == policy.Self,
		Weight: policy.Weight(ev.Publisher.PeerID), Protocol: ev.Protocol, IssuedAt: ev.IssuedAt.Time, ExpiresAt: ev.ExpiresAt()}
	if ev.Verdict != nil {
		it.Action, it.Confidence = ev.Verdict.SuggestedAction, ev.Verdict.Confidence
	}
	if ev.Evidence != nil {
		it.Reason, it.Events, it.LogHash = ev.Evidence.Reason, ev.Evidence.Events, ev.Evidence.LogHash
	}
	return it
}
