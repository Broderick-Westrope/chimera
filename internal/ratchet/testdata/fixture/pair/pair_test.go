package pair

import "testing"

func TestInc(t *testing.T) {
	if got := Inc(2); got != 3 {
		t.Errorf("Inc(2) = %d, want 3", got)
	}
}

func TestDbl(t *testing.T) {
	if got := Dbl(3); got != 6 {
		t.Errorf("Dbl(3) = %d, want 6", got)
	}
}
