package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestSetAgentDemand(t *testing.T) {
	cases := []struct {
		name                                  string
		connected, starving, idleOnPrem       int
		wantDesired                           float64
		wantConnected, wantStarving, wantIdle float64
	}{
		{"unmet demand", 5, 3, 1, 2, 5, 3, 1},
		{"idle covers demand -> zero", 2, 1, 4, 0, 2, 1, 4},
		{"exact cover -> zero", 4, 2, 2, 0, 4, 2, 2},
		{"all zero", 0, 0, 0, 0, 0, 0, 0},
		{"demand no idle", 3, 4, 0, 4, 3, 4, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			SetAgentDemand(c.connected, c.starving, c.idleOnPrem)
			if got := testutil.ToFloat64(agentsDesired); got != c.wantDesired {
				t.Errorf("agents_desired = %v, want %v", got, c.wantDesired)
			}
			if got := testutil.ToFloat64(agentsConnected); got != c.wantConnected {
				t.Errorf("agents_connected = %v, want %v", got, c.wantConnected)
			}
			if got := testutil.ToFloat64(jobsStarving); got != c.wantStarving {
				t.Errorf("jobs_starving = %v, want %v", got, c.wantStarving)
			}
			if got := testutil.ToFloat64(agentsIdleOnprem); got != c.wantIdle {
				t.Errorf("agents_idle_onprem = %v, want %v", got, c.wantIdle)
			}
		})
	}
}
