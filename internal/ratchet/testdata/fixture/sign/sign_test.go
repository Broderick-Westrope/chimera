package sign

import "testing"

func TestSign(t *testing.T) {
	if got := Sign(5); got != 1 {
		t.Errorf("Sign(5) = %d, want 1", got)
	}
}
