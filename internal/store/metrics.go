package store

import (
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

// result is the outcome of Put.
type result int

const (
	resultAccepted result = iota
	resultDuplicate
	resultStale
	resultExpired
	resultForeignRevoke
	resultInvalidRevoke
	resultFull
	resultRefused
	resultRevokeFull
	numResults
)

var resultNames = [numResults]string{
	resultAccepted:      "accepted",
	resultDuplicate:     "duplicate",
	resultStale:         "stale",
	resultExpired:       "expired",
	resultForeignRevoke: "foreign_revoke",
	resultInvalidRevoke: "invalid_revoke",
	resultFull:          "full",
	resultRefused:       "refused",
	resultRevokeFull:    "revoke_full",
}

var eventsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "events_total",
	Help:      "Events passed to the store, by outcome.",
}, []string{"result"})

var evictionsTotal = prometheus.NewCounter(prometheus.CounterOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "evictions_total",
	Help:      "Stored verdicts evicted because the store reached store.max_indicators.",
})

// How a trusted publisher's verdict was lost for lack of room.
const (
	lossEvicted = "evicted"
	lossRefused = "refused"
)

var trustedLossTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "trusted_losses_total",
	Help:      "Verdicts of trusted publishers removed (evicted) or not taken (refused) because the store reached store.max_indicators.",
}, []string{"how"})

var verdictsGauge = prometheus.NewGauge(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "verdict_records",
	Help:      "Verdicts held by the store (one per publisher and indicator; active, revoked or expired but not yet swept), bounded by store.max_indicators.",
})

var endedGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "ended_verdicts",
	Help:      "Verdicts the store keeps for store.ended_retention after they ended, by how they ended; of other publishers at most a tenth of store.max_indicators each.",
}, []string{"state"})

var earlyGauge = prometheus.NewGauge(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "early_revocations",
	Help:      "Withdrawals the store keeps of verdicts it had not seen; of all publishers without trust together, and of each trusted one, at most a tenth of store.max_indicators.",
})

var waitingGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "waiting_events",
	Help:      "Events of this node that wait to be sent to its peers, by type; withdrawals (revoke) go first.",
}, []string{"type"})

var writableGauge = prometheus.NewGauge(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "writable",
	Help:      "Whether the event store takes new verdicts (1); 0 while its disk is full or read-only.",
})

var diskFreeGauge = prometheus.NewGauge(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "disk_free_bytes",
	Help:      "Free space of the file system that holds the event store.",
})

var diskReserveGauge = prometheus.NewGauge(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "store",
	Name:      "disk_reserve_bytes",
	Help:      "Free space below which the event store takes no new verdicts.",
})

func init() {
	for _, name := range resultNames {
		eventsTotal.WithLabelValues(name)
	}
	for _, state := range EndedStates {
		endedGauge.WithLabelValues(string(state))
	}
	for _, how := range []string{lossEvicted, lossRefused} {
		trustedLossTotal.WithLabelValues(how)
	}
	for _, t := range []string{"verdict", "revoke"} {
		waitingGauge.WithLabelValues(t)
	}
	prometheus.MustRegister(waitingGauge, eventsTotal, evictionsTotal, trustedLossTotal, verdictsGauge, endedGauge, earlyGauge, writableGauge, diskFreeGauge, diskReserveGauge)
}

// counters holds the per-database Put outcomes behind Stats.
type counters struct {
	results [numResults]atomic.Uint64
	evicted atomic.Uint64
}

func (c *counters) add(r result) {
	c.results[r].Add(1)
	eventsTotal.WithLabelValues(resultNames[r]).Inc()
}

// evict counts n evicted verdicts.
func (c *counters) evict(n int) {
	if n > 0 {
		c.evicted.Add(uint64(n))
		evictionsTotal.Add(float64(n))
	}
}

func (c *counters) stats() Stats {
	r := &c.results
	return Stats{
		Accepted:      r[resultAccepted].Load(),
		Duplicate:     r[resultDuplicate].Load(),
		Stale:         r[resultStale].Load(),
		Expired:       r[resultExpired].Load(),
		ForeignRevoke: r[resultForeignRevoke].Load(),
		InvalidRevoke: r[resultInvalidRevoke].Load(),
		Full:          r[resultFull].Load(),
		Refused:       r[resultRefused].Load(),
		RevokeFull:    r[resultRevokeFull].Load(),
		Evicted:       c.evicted.Load(),
	}
}
