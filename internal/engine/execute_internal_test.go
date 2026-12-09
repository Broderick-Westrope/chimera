package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
)

// TestSettledTimeouts checks which timed-out runs are retried with a longer
// budget, only a starved one on its first run, and that a timeout's reason
// gives its CPU and wall time and the rule that ended it.
func TestSettledTimeouts(t *testing.T) {
	tests := map[string]struct {
		res        gotest.Result
		multiplier float64
		want       stageKind
		reason     string
	}{
		"spinning": {
			res:        gotest.Result{TimedOut: true, Spinning: true, CPU: 1900 * time.Millisecond},
			multiplier: 1,
			want:       stageTimedOut,
			reason:     "ran past 2s with 1.9s of CPU (95%): spinning, so it used most of its time on the CPU",
		},
		"hung": {
			res:        gotest.Result{TimedOut: true, Hung: true, CPU: 10 * time.Millisecond},
			multiplier: 1,
			want:       stageTimedOut,
			reason:     "ran past 2s with 10ms of CPU (0%): hung, so it used almost no CPU, as a deadlock does",
		},
		"starved": {
			res:        gotest.Result{TimedOut: true, CPU: 600 * time.Millisecond},
			multiplier: 1,
			want:       stageStarved,
		},
		"starved on retry": {
			res:        gotest.Result{TimedOut: true, CPU: 600 * time.Millisecond},
			multiplier: 2,
			want:       stageTimedOut,
			reason:     "ran past 2s with 600ms of CPU (30%): starved, then timed out again with 2x the budget",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tc.res.Wall = 2 * time.Second
			out, ok := (&engine{}).settled(stageRun{res: tc.res}, tc.multiplier)
			if !ok || out.kind != tc.want {
				t.Errorf("got %v (settled %v), want %v", out.kind, ok, tc.want)
			}
			if !strings.Contains(out.reason, tc.reason) {
				t.Errorf("reason %q, want %q", out.reason, tc.reason)
			}
		})
	}
}
