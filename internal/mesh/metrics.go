package mesh

import "github.com/prometheus/client_golang/prometheus"

// Values of the direction label of obie_peers_refused_total.
const (
	directionInbound  = "inbound"
	directionOutbound = "outbound"
)

var (
	peersConnected = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "peers_connected",
		Help:      "Mesh peers this node is connected to.",
	})
	peersConfigured = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "peers_configured",
		Help:      "Peers this node dials: those in mesh.bootstrap and those with an address in a roster file (without this node itself).",
	})
	peersRefused = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "obie",
		Name:      "peers_refused_total",
		Help: "Connections this node refused, by direction (inbound, outbound) and reason (not_listed: the mesh is closed and " +
			"the peer is not listed).",
	}, []string{"direction", "reason"})
)

func init() {
	for _, dir := range []string{directionInbound, directionOutbound} {
		for _, why := range refusals {
			peersRefused.WithLabelValues(dir, string(why))
		}
	}
	prometheus.MustRegister(peersConnected, peersConfigured, peersRefused)
}
