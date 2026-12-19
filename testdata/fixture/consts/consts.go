// Package consts holds mutants in constant declarations, which the classic
// engine judges with the tests its probes see reach them.
package consts

import "time"

const (
	// Wait is read through Double.
	Wait   = 2 * time.Millisecond
	Double = Wait * 2
)

const (
	A = 1 << iota
	B
	C
)

// Limit is read only by a test.
const Limit = 10 + 5

// table reads C outside any function.
var table = map[string]int{"c": C}

func Deadline() time.Duration { return Double }

func Flags() int {
	return B
}

func Lookup(k string) int { return table[k] }

// Ratio is a float constant expression in a function.
func Ratio() float64 { return 1.5 * 2 }

type Counter struct{ m map[string]uint }

func NewCounter() *Counter { return &Counter{m: map[string]uint{}} }

func (c *Counter) Hold(k string) { c.m[k] = c.m[k] + 1 }

// Release reports whether k's last hold went.
func (c *Counter) Release(k string) bool {
	if c.m[k]--; c.m[k] == 0 {
		delete(c.m, k)
		return true
	}
	return false
}

// Pause's constant is read by a test that checks nothing about it, so its
// mutant lives after the whole suite passes.
const pauseFor = 3 * time.Millisecond

func Pause() time.Duration { return pauseFor }

// size makes buf's length negative when its * becomes /, which doesn't
// compile.
const size = 4 * 2

var buf [size - 7]byte

func Buf() int { return len(buf) }

type level int8

// Steps moves each kind of map element by one in an if's init.
func Steps(f map[string]float64, c map[string]complex128, l map[string]level) bool {
	if f["a"]++; f["a"] != 2 {
		return false
	}
	if c["a"]--; c["a"] != 0 {
		return false
	}
	if l["a"]--; l["a"] != -1 {
		return false
	}
	return true
}
