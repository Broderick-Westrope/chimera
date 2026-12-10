// Package loop sums, with a mutant that loops forever.
package loop

// Count returns 0 + 1 + ... + n-1.
func Count(n int) int {
	s := 0
	for i := 0; i < n; i++ {
		s += i
	}
	return s
}
