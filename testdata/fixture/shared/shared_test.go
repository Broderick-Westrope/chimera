package shared

import "testing"

func TestFirst(t *testing.T) {
	_ = Busy()
}

func TestSecond(t *testing.T) {
	if Busy() {
		t.Fatal("busy on the second call")
	}
}
