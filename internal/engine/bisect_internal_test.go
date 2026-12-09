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
