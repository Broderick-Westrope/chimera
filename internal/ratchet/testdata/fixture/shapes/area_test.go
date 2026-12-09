package shapes

import "testing"

func check(t *testing.T, name string, got, want int) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %d, want %d", name, got, want)
	}
}

func TestArea(t *testing.T) {
	check(t, "Area(2, 3)", Area(2, 3), 6)
}
