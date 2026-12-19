package calc

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestAdd(t *testing.T) {
	if Add(2, 3) != 5 {
		t.Fatal("Add")
	}
}

func TestClamp(t *testing.T) {
	cases := map[string]struct{ x, want int }{
		"below": {-5, 0}, "above": {50, 10}, "inside": {5, 5}, "low edge": {0, 0}, "high edge": {10, 10},
	}
	for name, tc := range cases {
		if got := Clamp(tc.x, 0, 10); got != tc.want {
			t.Errorf("%s: got %d", name, got)
		}
	}
}

func TestLogic(t *testing.T) {
	if Both(true, false) || !Both(true, true) {
		t.Fatal("Both")
	}
	if !Either(false, true) || Either(false, false) {
		t.Fatal("Either")
	}
}

func TestIsNil(t *testing.T) {
	x := 1
	if !IsNil(nil) || IsNil(&x) {
		t.Fatal("IsNil")
	}
}

func TestShift(t *testing.T) {
	if Shift(3) != 8 || Unshift(16, 2) != 4 {
		t.Fatal("Shift")
	}
}

func TestSum(t *testing.T) {
	if Sum([]int{1, 2, 3}) != 6 {
		t.Fatal("Sum")
	}
}

func TestNeg(t *testing.T) {
	if Neg(3) != -3 {
		t.Fatal("Neg")
	}
}

func TestMask(t *testing.T) {
	if Mask(0b1110, 0b0110) != 0b0111 {
		t.Fatal("Mask")
	}
}

func TestFirstNegative(t *testing.T) {
	if FirstNegative([]int{1, -2, -3}) != 1 {
		t.Fatal("FirstNegative")
	}
}

func TestCountNonZero(t *testing.T) {
	if CountNonZero([]int{0, 1, 0, 2}) != 2 {
		t.Fatal("CountNonZero")
	}
}

func TestOrder(t *testing.T) {
	got := Order()
	if got != 2 && got != 20 {
		t.Fatalf("Order = %d", got)
	}
}

func TestMax(t *testing.T) {
	if Max(2, 3) != 3 || Max(2.5, 1.5) != 2.5 {
		t.Fatal("Max")
	}
}

func TestStep(t *testing.T) {
	if Step(0) != 12 {
		t.Fatal("Step")
	}
}

func TestCountdown(t *testing.T) {
	if Countdown(3) != 3 {
		t.Fatal("Countdown")
	}
}

func TestDurations(t *testing.T) {
	if Durations(2) != 2*time.Second {
		t.Fatal("Durations")
	}
}

func TestChain(t *testing.T) {
	if !Chain(true, true, true, false) || Chain(true, false, true, false) || !Chain(false, false, false, true) {
		t.Fatal("Chain")
	}
}

func TestWindow(t *testing.T) {
	if !Window(5) || Window(1) || Window(9) {
		t.Fatal("Window")
	}
}

func TestScale(t *testing.T) {
	if Scale(4) != 1 {
		t.Fatal("Scale")
	}
}

func TestShrink(t *testing.T) {
	if Shrink(10) != 17 {
		t.Fatalf("Shrink = %d", Shrink(10))
	}
}

func TestKind(t *testing.T) {
	if Kind(-1) != "negative" || Kind(0) != "zero" || Kind(5) != "positive" {
		t.Fatal("Kind")
	}
}

func TestConcat(t *testing.T) {
	if Concat("a", "b") != "ab" {
		t.Fatal("Concat")
	}
}

func TestTotal(t *testing.T) {
	if Total([]int{1, 2, 3}) != 6 {
		t.Fatal("Total")
	}
}

func TestCallerLine(t *testing.T) {
	src, err := os.ReadFile("calc.go")
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "runtime.Caller(0)") {
			want = i + 1
		}
	}
	if got := Caller(); got != want {
		t.Fatalf("Caller reported line %d, want %d", got, want)
	}
}

func TestFlags(t *testing.T) {
	if !Positive(1) || Positive(0) || !Same(1, 1) || Same(1, 2) {
		t.Fatal("flags")
	}
}

func TestConstants(t *testing.T) {
	if Timeout(2) != time.Minute || Folded(1) != 7 || Ratio() != 0.1*3 {
		t.Fatal("constants")
	}
}

func TestRotate(t *testing.T) {
	if Rotate(3) != 6 {
		t.Fatal("Rotate")
	}
}

func TestRepeat(t *testing.T) {
	if Repeat("ab", 2) != "abab" {
		t.Fatal("Repeat")
	}
}

func TestForever(t *testing.T) {
	if Forever([]int{-1, -2, 3}) != 2 {
		t.Fatal("Forever")
	}
}

func TestFused(t *testing.T) {
	if !Fused(1, 5) || Fused(4, 5) {
		t.Fatal("Fused")
	}
}

func TestLabelled(t *testing.T) {
	if Labelled([][]int{{1, 2}, {0, 9}, {3}}) != 3 {
		t.Fatal("Labelled")
	}
}

// TestNoStrayArgs fails when the test binary gets a flag's value as a
// separate argument, which code reading os.Args (a CLI under test) would
// take as a positional argument. go test always passes -test.run=PATTERN.
func TestNoStrayArgs(t *testing.T) {
	for _, arg := range os.Args[1:] {
		if !strings.HasPrefix(arg, "-") {
			t.Fatalf("stray argument %q in %q", arg, os.Args)
		}
	}
}

func TestJoin(t *testing.T) {
	if got := Join(1, 2, 2); got != 3 {
		t.Fatalf("Join(1, 2, 2) = %d", got)
	}
}
