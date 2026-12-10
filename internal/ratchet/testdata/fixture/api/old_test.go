package api

import "testing"

func TestOld(t *testing.T) {
	if got := Old(5); got != 4 {
		t.Errorf("Old(5) = %d, want 4", got)
	}
}
