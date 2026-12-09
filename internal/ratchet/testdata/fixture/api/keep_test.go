package api

import "testing"

func TestKeep(t *testing.T) {
	if got := Keep(2); got != 6 {
		t.Errorf("Keep(2) = %d, want 6", got)
	}
}
