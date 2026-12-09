package gaps

import "testing"

func TestOver(t *testing.T) {
	if !Over(5, 1) || Over(0, 1) {
		t.Fatal("Over")
	}
}

func TestScale(t *testing.T) {
	_ = Scale(1, 2)
}

func TestName(t *testing.T) {
	s := "a"
	_ = Name(&s)
}

func TestSign(t *testing.T) {
	_ = Sign(0)
	_ = Sign(1)
}

func TestFlip(t *testing.T) {
	if Flip(0) != 0 {
		t.Fatal("Flip")
	}
}

func TestTimes(t *testing.T) {
	if Times(3, 0) != 0 {
		t.Fatal("Times")
	}
}

func TestGuard(t *testing.T) {
	x := 1
	if Guard(&x, false) {
		t.Fatal("Guard")
	}
}

func TestPair(t *testing.T) {
	_ = Pair(false, true)
}

func TestChain(t *testing.T) {
	_ = Chain(1, 1, 1)
}

func TestInverse(t *testing.T) {
	_ = Inverse(1, 2, true)
}
