package external

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/MNCloudwerksTechnology/obie/internal/store"
)

// Values of the outcome label of obie_external_events_total.
const (
	outcomePassed   = "passed"
	outcomeWithheld = "withheld"
	outcomeExpired  = "expired"
	outcomeFull     = "full"
	outcomeFailed   = "failed"
)

var (
	eventsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "obie",
		Name:      "external_events_total",
		Help: "Events that were to pass between the mesh and the external peers, by way (out, in) and outcome (passed; withheld: the " +
			"policy changed while it waited; expired: it ended or was erased while it waited; full: too many wait; failed: it could not be recorded).",
	}, []string{"way", "outcome"})
	waitingGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "external_waiting",
		Help:      "Events that wait to pass between the mesh and the external peers, by way (out, in).",
	}, []string{"way"})
)

func init() {
	for _, way := range []store.Way{store.WayOut, store.WayIn} {
		waitingGauge.WithLabelValues(string(way))
		for _, o := range []string{outcomePassed, outcomeWithheld, outcomeExpired, outcomeFull, outcomeFailed} {
			eventsTotal.WithLabelValues(string(way), o)
		}
	}
	prometheus.MustRegister(eventsTotal, waitingGauge)
}
