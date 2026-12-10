package engine

import (
	"testing"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/gotest"
)

// TestSettledTimeouts checks how a timed-out run is settled: a spinning one
// is TIMED OUT at once, a first low-CPU one is retried (with twice the
// budget when starved, the same budget when hung), a retry that times out
// again is TIMED OUT, and every reason gives the CPU, the wall time and the
// rule.
func TestSettledTimeouts(t *testing.T) {
	spinning := gotest.Result{TimedOut: true, Spinning: true, CPU: 1900 * time.Millisecond}
	hung := gotest.Result{TimedOut: true, Hung: true, CPU: 10 * time.Millisecond}
	starved := gotest.Result{TimedOut: true, CPU: 600 * time.Millisecond}
	tests := map[string]struct {
		res    gotest.Result
		at     attempt
		want   stageKind
		retry  attempt
		reason string
	}{
		"spinning": {
			res: spinning, at: firstAttempt, want: stageTimedOut,
			reason: "ran past 2s with 1.9s of CPU (95%): spinning, so it used most of its time on the CPU",
		},
		"hung":    {res: hung, at: firstAttempt, want: stageRetry, retry: attempt{multiplier: 1, after: "hung"}},
		"starved": {res: starved, at: firstAttempt, want: stageRetry, retry: attempt{multiplier: 2, after: "starved"}},
		"hung twice": {
			res: hung, at: attempt{multiplier: 1, after: "hung"}, want: stageTimedOut,
			reason: "ran past 2s with 10ms of CPU (0%): hung twice, so it used almost no CPU on a retry with the same budget too, as a deadlock does",
		},
		"hung, then starved": {
			res: starved, at: attempt{multiplier: 1, after: "hung"}, want: stageTimedOut,
			reason: "ran past 2s with 600ms of CPU (30%): hung, then timed out again on a retry with the same budget",
		},
		"starved twice": {
			res: starved, at: attempt{multiplier: 2, after: "starved"}, want: stageTimedOut,
			reason: "ran past 2s with 600ms of CPU (30%): starved, then timed out again with 2x the budget",
		},
		"starved, then hung": {
			res: hung, at: attempt{multiplier: 2, after: "starved"}, want: stageTimedOut,
			reason: "ran past 2s with 10ms of CPU (0%): starved, then hung on a retry with 2x the budget",
		},
		"spinning on a retry": {
			res: spinning, at: attempt{multiplier: 1, after: "hung"}, want: stageTimedOut,
			reason: "ran past 2s with 1.9s of CPU (95%): spinning, so it used most of its time on the CPU",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tc.res.Wall = 2 * time.Second
			out, ok := (&engine{}).settled(stageRun{res: tc.res}, tc.at)
			if !ok || out.kind != tc.want || out.retry != tc.retry {
				t.Errorf("got %v retry %+v (settled %v), want %v retry %+v", out.kind, out.retry, ok, tc.want, tc.retry)
			}
			if out.reason != tc.reason {
				t.Errorf("reason %q, want %q", out.reason, tc.reason)
			}
		})
	}
}
