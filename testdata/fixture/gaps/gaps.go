// Package gaps has one mutant per gap a surviving mutant can have, for the
// tests of how Chimera explains survivors.
package gaps

// Over's boundary mutant lives because no test has x equal to limit.
func Over(x, limit int) bool { return x > limit }

// Scale's mutant changes the result, but no test checks it.
func Scale(a, b int) int { return a + b }

// Name's condition only ever goes one way in the tests.
func Name(p *string) string {
	if p == nil {
		return "none"
	}
	return *p
}

// Sign's condition goes both ways, and no test checks either.
func Sign(x int) string {
	if x == 0 {
		return "zero"
	}
	return "nonzero"
}

// Flip at zero gives -0 or +0, which compare equal.
func Flip(x float64) float64 { return -x }

// Times's mutant divides by b, which the tests make zero.
func Times(a, b int) int { return a * b }

// Guard's comparison only decides when ok is true, which no test has.
func Guard(p *int, ok bool) bool { return p != nil && ok }

// Pair's only test short-circuits, so whether || would differ is unknown.
func Pair(a, b bool) bool { return a && b }

// Chain's first two comparisons sit inside a nested &&.
func Chain(a, b, c int) bool { return a > 0 && b > 0 && c > 0 }

// Inverse's comparison sits under a ! on the left of &&.
func Inverse(a, b int, ok bool) bool { return !(a == b) && ok }

// Any's comparison on the left of || only decides when ok is false.
func Any(p *int, ok bool) bool { return p == nil || ok }

// Gate's tests decide its comparison once and short-circuit it once.
func Gate(a, b int, ok bool) bool { return a == b && ok }

// Both3's test changes the result of && to || and ignores it.
func Both3(a, b bool) bool { return a && b }

// Loop's break and increment run in a test that checks nothing.
func Loop(xs []int) int {
	n := 0
	for _, x := range xs {
		if x > 5 {
			break
		}
		n++
	}
	return n
}

// Bump increments a float in a statement the guard can't see into.
func Bump(f float64) float64 {
	f++
	return f
}

// Acc's += is a statement the guard can't see into.
func Acc(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}

// Mask2 is only tested with equal operands, where & and | agree.
func Mask2(a, b uint8) uint8 { return a & b }

// Sh is only tested shifting zero.
func Sh(x, n uint) uint { return x << n }

// Note's right operand writes through a pointer, which || would skip.
func Note(ok bool, n *int) bool { return ok && count(n) }

func count(n *int) bool {
	*n++
	return true
}

// Drift is only tested with a NaN, which compares unequal to everything.
func Drift(a, b float64) float64 { return a + b }

// Below is only tested with a NaN, where x < y and x >= y are both false.
func Below(x, y float64) bool { return x < y }

// BelowOr's comparison on the left of || is only tested with a NaN.
func BelowOr(x, y float64, ok bool) bool { return x < y || ok }

// Nest's inner && is an operand of the outer one, so its change only
// matters where c is true.
func Nest(a, b, c bool) bool { return a && b && c }

// Edge's boundary on the left of && changes the result only where ok is
// true, which no test has.
func Edge(x int, ok bool) bool { return x >= 1 && ok }

// Or2's test changes the result of || to && and ignores it.
func Or2(a, b bool) bool { return a || b }

// Shout appends in an if's init, where only a simple statement fits.
func Shout(s string) string {
	if s += "!"; s == "" {
		return "?"
	}
	return s
}

// Back is only tested with a negative shift, which panics either way.
func Back(x, n int) int { return x << n }
