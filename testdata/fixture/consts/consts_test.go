package consts

import (
	"testing"
	"time"
)

func TestDeadline(t *testing.T) {
	if got := Deadline(); got != 4*time.Millisecond {
		t.Fatalf("Deadline() = %v", got)
	}
}

func TestFlags(t *testing.T) {
	if got := Flags(); got != 2 {
		t.Fatalf("Flags() = %d", got)
	}
}

func TestLookup(t *testing.T) {
	if got := Lookup("c"); got != 4 {
		t.Fatalf("Lookup(c) = %d", got)
	}
}

func TestLimit(t *testing.T) {
	if Limit != 15 {
		t.Fatalf("Limit = %d", Limit)
	}
}

func TestRatio(t *testing.T) {
	if got := Ratio(); got != 3 {
		t.Fatalf("Ratio() = %v", got)
	}
}

func TestRelease(t *testing.T) {
	c := NewCounter()
	c.Hold("k")
	c.Hold("k")
	if c.Release("k") {
		t.Fatal("released with a hold left")
	}
	if !c.Release("k") {
		t.Fatal("kept after the last hold")
	}
}

func TestPause(t *testing.T) { _ = Pause() }

func TestBuf(t *testing.T) {
	if Buf() != 1 {
		t.Fatal("buf")
	}
}

func TestSteps(t *testing.T) {
	if !Steps(map[string]float64{"a": 1}, map[string]complex128{"a": 1}, map[string]level{}) {
		t.Fatal("a step went the wrong way")
	}
}
