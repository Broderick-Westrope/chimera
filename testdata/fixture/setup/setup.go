// Package setup computes a value while the package initialises, so every
// test process changes it before any test runs.
package setup

var Table = build(3)

func build(n int) int { return n + 1 }

var First = first([]int{1, -1, 2})

// first counts the leading non-negative numbers; only setup calls it.
func first(xs []int) int {
	n := 0
	for _, x := range xs {
		if x < 0 {
			break
		}
		n++
	}
	return n
}
