// Package setup computes a value while the package initialises, so every
// test process changes it before any test runs.
package setup

var Table = build(3)

func build(n int) int { return n + 1 }
