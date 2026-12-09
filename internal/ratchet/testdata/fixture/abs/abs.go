// Package abs takes absolute values.
package abs

// Abs returns x without its sign.
func Abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
