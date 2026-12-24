package sovereignty

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// States of a host name, as counted.
const hostUnresolved = "unresolved"

var (
	hostsGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "allowlist_hosts",
		Help: "Entries of allowlist.hosts by state: ok, or unresolved (the name does not resolve now; its last known " +
			"addresses stay protected).",
	}, []string{"state"})
	setsGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "allowlist_sets",
		Help: "Provider sets of allowlist.sets by state: ok, stale (older than the set's max_age) or unreadable; the " +
			"networks last read stay protected in every state.",
	}, []string{"state"})
)

func init() {
	prometheus.MustRegister(hostsGauge, setsGauge)
}

// PublishMetrics counts the states of the hosts and sets of a at now.
func (a *Allowlist) PublishMetrics(now time.Time) {
	hosts := map[string]int{setOK: 0, hostUnresolved: 0}
	for _, h := range a.Hosts() {
		if h.Err != nil {
			hosts[hostUnresolved]++
		} else {
			hosts[setOK]++
		}
	}
	for state, n := range hosts {
		hostsGauge.WithLabelValues(state).Set(float64(n))
	}
	sets := map[string]int{setOK: 0, setStale: 0, setUnreadable: 0}
	for _, s := range a.Sets() {
		sets[s.state(now)]++
	}
	for state, n := range sets {
		setsGauge.WithLabelValues(state).Set(float64(n))
	}
}
