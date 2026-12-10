// Package shared has a mutant only tests run together can kill, since each
// one changes state the next one sees.
package shared

var hits int

// Busy reports whether it has been called more than twice.
func Busy() bool {
	hits++
	return hits > 2
}
