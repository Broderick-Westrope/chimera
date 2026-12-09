package gaps

import (
	"math"
	"testing"
)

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

func TestAny(t *testing.T) {
	x := 1
	_ = Any(&x, false)
}

func TestGate(t *testing.T) {
	_ = Gate(1, 1, true)
	_ = Gate(1, 2, true)
}

func TestBoth3(t *testing.T) {
	_ = Both3(true, false)
}

func TestLoop(t *testing.T) {
	_ = Loop([]int{1, 9})
}

func TestBump(t *testing.T) {
	_ = Bump(1)
}

func TestAcc(t *testing.T) {
	_ = Acc([]int{1, 2})
}

func TestMask2(t *testing.T) {
	_ = Mask2(3, 3)
}

func TestSh(t *testing.T) {
	_ = Sh(0, 1)
}

func TestNote(t *testing.T) {
	n := 0
	if !Note(true, &n) {
		t.Fatal("Note")
	}
}

func TestDrift(t *testing.T) {
	_ = Drift(math.NaN(), 1)
}

func TestBelow(t *testing.T) {
	if Below(math.NaN(), 1) {
		t.Fatal("Below")
	}
}

func TestBelowOr(t *testing.T) {
	_ = BelowOr(math.NaN(), 1, false)
}

func TestNest(t *testing.T) {
	_ = Nest(true, false, false)
}

func TestEdge(t *testing.T) {
	_ = Edge(1, false)
}

func TestOr2(t *testing.T) {
	_ = Or2(false, true)
}

func TestShout(t *testing.T) {
	_ = Shout("a")
}

func TestBack(t *testing.T) {
	defer func() { _ = recover() }()
	_ = Back(1, -1)
}
