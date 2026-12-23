package blocking

import (
	"github.com/prometheus/client_golang/prometheus"
)

var (
	stateGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "blocking_state",
		Help: "1 for the current state of the blocking switch, 0 for the others: normal (node.mode decides), " +
			"stopped (emergency stop) or trial (blocking until a time limit).",
	}, []string{"state"})
	changeGauge = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "obie",
		Name:      "blocking_last_change_timestamp_seconds",
		Help:      "When the blocking switch last changed this way, by audit action and origin, in seconds since 1970.",
	}, []string{"action", "origin"})
)

func init() {
	prometheus.MustRegister(stateGauge, changeGauge)
}

// setMetrics publishes the state and the last change, if any.
func setMetrics(state State, last *Change) {
	for _, s := range []State{StateNormal, StateStopped, StateTrial} {
		v := 0.0
		if s == state {
			v = 1
		}
		stateGauge.WithLabelValues(string(s)).Set(v)
	}
	if last != nil {
		changeGauge.WithLabelValues(string(last.Action), last.Origin).Set(float64(last.At.UnixMilli()) / 1000)
	}
}
