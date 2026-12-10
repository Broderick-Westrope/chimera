package loop

import "testing"

func TestCount(t *testing.T) {
	if got := Count(4); got != 6 {
		t.Errorf("Count(4) = %d, want 6", got)
	}
}
