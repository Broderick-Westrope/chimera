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
