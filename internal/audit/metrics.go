package audit

import "github.com/prometheus/client_golang/prometheus"

var lostTotal = prometheus.NewCounter(prometheus.CounterOpts{
	Namespace: "obie",
	Subsystem: "audit",
	Name:      "records_lost_total",
	Help:      "Audit records that could not be written to audit.path.",
})

var failingGauge = prometheus.NewGauge(prometheus.GaugeOpts{
	Namespace: "obie",
	Subsystem: "audit",
	Name:      "failing",
	Help:      "Whether the last audit record could not be written to audit.path (1) or could (0).",
})

func init() { prometheus.MustRegister(lostTotal, failingGauge) }
