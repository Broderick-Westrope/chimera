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
