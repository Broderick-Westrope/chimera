package engine

import (
	"slices"
	"testing"

	"github.com/Broderick-Westrope/chimera/internal/mutation"
)

func TestBisect(t *testing.T) {
	sites := make([]*mutation.Site, 8)
	for i := range sites {
		sites[i] = &mutation.Site{}
	}
	tests := map[string]struct {
		culprits []int
		want     []int
	}{
		"one":   {culprits: []int{5}, want: []int{5}},
		"two":   {culprits: []int{2, 5}, want: []int{2, 5}},
		"three": {culprits: []int{0, 3, 7}, want: []int{0, 3, 7}},
		"none":  {culprits: nil, want: nil},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			bad := map[*mutation.Site]bool{}
			for _, i := range tc.culprits {
				bad[sites[i]] = true
			}
			passes := func(exclude []*mutation.Site) bool {
				for s := range bad {
					if !slices.Contains(exclude, s) {
						return false
					}
				}
				return true
			}
			got := bisect(sites, passes)
			var idx []int
			for _, s := range got {
				idx = append(idx, slices.Index(sites, s))
			}
			slices.Sort(idx)
			if !slices.Equal(idx, tc.want) {
				t.Errorf("got %v, want %v", idx, tc.want)
			}
		})
	}
}

func TestBuildFailure(t *testing.T) {
	tests := map[string]struct {
		output     string
		wantStatus mutation.Status
		wantReason string
	}{
		"compile error in the mutated file": {
			output:     "# example.com/m/internal/agent\n./chief.go:97:12: invalid operation\nFAIL example.com/m/internal/agent [build failed]\n",
			wantStatus: mutation.NotViable,
			wantReason: "the mutant does not compile: ./chief.go:97:12: invalid operation",
		},
		"compile error in another file": {
			output:     "# example.com/m/p\np/b.go:3:10: array length N (untyped int constant -1) must be non-negative\nFAIL example.com/m/p [build failed]\n",
			wantStatus: mutation.NotViable,
			wantReason: "the mutant does not compile: p/b.go:3:10: array length N (untyped int constant -1) must be non-negative",
		},
		"the machine": {
			output:     "go: writing stat cache: no space left on device\nFAIL example.com/m/internal/agent [setup failed]\n",
			wantStatus: mutation.Flaky,
			wantReason: "the build failed without a compile error: go: writing stat cache: no space left on device\nFAIL example.com/m/internal/agent [setup failed]",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			status, reason := buildFailure(tc.output)
			if status != tc.wantStatus || reason != tc.wantReason {
				t.Errorf("got %s %q, want %s %q", status, reason, tc.wantStatus, tc.wantReason)
			}
		})
	}
}
