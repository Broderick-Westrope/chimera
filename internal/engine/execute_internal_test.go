package engine

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
)

// TestSettledTimeouts checks which timed-out runs are retried with a longer
// budget: only a starved one, on its first run.
func TestSettledTimeouts(t *testing.T) {
	tests := map[string]struct {
		res        gotest.Result
		multiplier float64
		want       stageKind
	}{
		"spinning":         {res: gotest.Result{TimedOut: true, Spinning: true}, multiplier: 1, want: stageTimedOut},
		"hung":             {res: gotest.Result{TimedOut: true, Hung: true}, multiplier: 1, want: stageTimedOut},
		"starved":          {res: gotest.Result{TimedOut: true}, multiplier: 1, want: stageStarved},
		"starved on retry": {res: gotest.Result{TimedOut: true}, multiplier: 2, want: stageTimedOut},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tc.res.Wall = time.Second
			out, ok := (&engine{}).settled(stageRun{res: tc.res}, tc.multiplier)
			if !ok || out.kind != tc.want {
				t.Errorf("got %v (settled %v), want %v", out.kind, ok, tc.want)
			}
		})
	}
}
