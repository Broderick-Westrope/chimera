// Package sign has a mutant a branch test can turn from a kill into a
// timeout.
package sign

// Sign is 1 for a positive n and 0 otherwise.
func Sign(n int) int {
	if n > 0 {
		return 1
	}
	return 0
}
