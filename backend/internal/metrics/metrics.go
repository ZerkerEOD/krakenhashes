// Package metrics exposes a small set of Prometheus gauges for operational
// autoscaling of KrakenHashes agents (e.g. a KEDA ScaledObject scraping
// krakenhashes_agents_desired).
//
// The gauges are updated once per scheduler cycle from the data the cycle
// already computes (see scheduler.Cycle.publishStarvation); this package holds
// no scheduler logic and imports nothing from the scheduler, so there is no
// import cycle.
//
// Exposition is opt-in: the server only serves /metrics when KH_METRICS_ENABLED
// is set (see cmd/server/main.go). The gauges register unconditionally on the
// default registry so the values are correct whenever the endpoint is enabled.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const namespace = "krakenhashes"

var (
	// agentsDesired is the number of ADDITIONAL agents the scheduler wants right
	// now beyond idle on-prem capacity: max(0, jobs_starving - idle_onprem).
	// It is the recommended KEDA scale target for an ephemeral/burst agent pool
	// and falls to 0 when on-prem capacity covers demand (enabling scale-to-zero).
	agentsDesired = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "agents_desired",
		Help:      "Additional agents wanted now beyond idle on-prem capacity: max(0, jobs_starving - agents_idle_onprem). Suitable as a KEDA scale target for a burst agent pool.",
	})

	// agentsConnected is the count of agents currently connected over WebSocket.
	agentsConnected = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "agents_connected",
		Help:      "Number of agents currently connected to the backend over WebSocket.",
	})

	// jobsStarving is the count of distinct parent jobs that want at least one
	// more agent this cycle and are not already at their max_agents cap.
	jobsStarving = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "jobs_starving",
		Help:      "Distinct parent jobs that want another agent this scheduler cycle and are below max_agents.",
	})

	// agentsIdleOnprem is the count of on-prem agents left idle after allocation
	// this cycle (cloud agents excluded).
	agentsIdleOnprem = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace,
		Name:      "agents_idle_onprem",
		Help:      "On-prem agents left idle after allocation this scheduler cycle (cloud agents excluded).",
	})
)

func init() {
	prometheus.MustRegister(agentsDesired, agentsConnected, jobsStarving, agentsIdleOnprem)
}

// SetAgentDemand updates the agent-demand gauges from one scheduler cycle.
// connected is the WebSocket-connected agent count; starving is the number of
// starved parent jobs; idleOnPrem is the leftover idle on-prem agent count.
func SetAgentDemand(connected, starving, idleOnPrem int) {
	desired := starving - idleOnPrem
	if desired < 0 {
		desired = 0
	}
	agentsDesired.Set(float64(desired))
	agentsConnected.Set(float64(connected))
	jobsStarving.Set(float64(starving))
	agentsIdleOnprem.Set(float64(idleOnPrem))
}

// Handler returns the Prometheus exposition HTTP handler for /metrics.
func Handler() http.Handler {
	return promhttp.Handler()
}
