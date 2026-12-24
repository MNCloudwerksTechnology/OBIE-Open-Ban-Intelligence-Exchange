package tally

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/MNCloudwerksTechnology/obie/internal/enforce"
)

// families are the values of the family label, as of obie_enforcer_entries.
var families = [2]string{"ipv4", "ipv6"}

var (
	packetsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "obie",
		Name:      "enforcer_dropped_packets_total",
		Help:      "Packets the enforcement backend dropped, by address family; kept across restarts.",
	}, []string{"family"})
	bytesTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "obie",
		Name:      "enforcer_dropped_bytes_total",
		Help:      "Bytes of the packets the enforcement backend dropped, by address family; kept across restarts.",
	}, []string{"family"})
	gapsTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "obie",
		Name:      "enforcer_count_gaps_total",
		Help:      "Times dropped packets may be missing from the counts, e.g. because the firewall table was created anew.",
	})
)

func init() {
	for _, f := range families {
		packetsTotal.WithLabelValues(f)
		bytesTotal.WithLabelValues(f)
	}
	prometheus.MustRegister(packetsTotal, bytesTotal, gapsTotal)
}

// publishTotals starts the counters at what earlier runs counted.
func publishTotals(totals [2]enforce.Count) { addDropped(totals[0], totals[1]) }

// addDropped raises the counters.
func addDropped(ipv4, ipv6 enforce.Count) {
	for i, c := range [2]enforce.Count{ipv4, ipv6} {
		packetsTotal.WithLabelValues(families[i]).Add(float64(c.Packets))
		bytesTotal.WithLabelValues(families[i]).Add(float64(c.Bytes))
	}
}
