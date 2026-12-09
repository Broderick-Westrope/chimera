package shapes

import "testing"

func TestPerim(t *testing.T) {
	check(t, "Perim(2, 3)", Perim(2, 3), 10)
}
