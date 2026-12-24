package mesh

import "github.com/prometheus/client_golang/prometheus"

// Values of the direction label of obie_peers_refused_total.
const (
	directionInbound  = "inbound"
	directionOutbound = "outbound"
)

// trimmedAboveHigh is the reason label of obie_peers_trimmed_total:
// mesh.connections.high was reached.
const trimmedAboveHigh = "above_high"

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
	externalConnected = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "external_peers_connected",
		Help:      "External peers (external.peers) this node is connected to.",
	})
	externalConfigured = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "external_peers_configured",
		Help:      "External peers this node dials: those in external.peers with an address.",
	})
	peersRefused = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "obie",
		Name:      "peers_refused_total",
		Help: "Connections this node refused, by direction (inbound, outbound) and reason (not_listed: the mesh is closed and " +
			"the peer is not listed; connection_limit: mesh.connections.max_inbound; address_limit: mesh.connections.per_address; " +
			"address_rate: too many new connections from one address; peer_limit: too many from one peer; other_limit).",
	}, []string{"direction", "reason"})
	peersTrimmed = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "obie",
		Name:      "peers_trimmed_total",
		Help: "Connections this node closed to make room, by reason (above_high: mesh.connections.high was reached). " +
			"Peers named in the configuration are never closed.",
	}, []string{"reason"})
)

// connectedGauge and configuredGauge are the gauges of the peers of m.
func (m *Mesh) connectedGauge() prometheus.Gauge {
	if m.opts.External {
		return externalConnected
	}
	return peersConnected
}

func (m *Mesh) configuredGauge() prometheus.Gauge {
	if m.opts.External {
		return externalConfigured
	}
	return peersConfigured
}

func init() {
	for _, dir := range []string{directionInbound, directionOutbound} {
		for _, why := range refusals {
			peersRefused.WithLabelValues(dir, string(why))
		}
	}
	peersTrimmed.WithLabelValues(trimmedAboveHigh)
	prometheus.MustRegister(peersConnected, peersConfigured, externalConnected, externalConfigured, peersRefused, peersTrimmed)
}
