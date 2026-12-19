// Package calc exercises every rewrite form Chimera has.
package calc

import (
	"runtime"
	"time"
)

// Flag is a named boolean, which the logical form must keep.
type Flag bool

var offset = 2 + len(time.UTC.String())*0

func Add(a, b int) int { return a + b + offset - 2 }

func Clamp(x, lo, hi int) int {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

func Both(a, b Flag) Flag { return a && b }

func Either(a, b bool) bool { return a || b }

func IsNil(p *int) bool { return p == nil }

func NotEqual(a, b string) bool { return a != b }

func Shift(n uint) int64 {
	var x int64 = 1 << n
	return x
}

func Unshift(x uint32, n int) uint32 { return x >> n }

func Sum(xs []int) int {
	total := 0
	for i := 0; i < len(xs); i++ {
		total += xs[i]
	}
	return total
}

func Neg(x int) int { return -x }

func Pos(x int) int { return +x }

func Mask(x, m uint8) uint8 {
	x &= m
	return x | 1
}

func Bits(a, b uint16) uint16 { return (a ^ b) &^ 1 }

func FirstNegative(xs []int) int {
	idx := -1
	for i, x := range xs {
		if x < 0 {
			idx = i
			break
		}
	}
	return idx
}

func CountNonZero(xs []int) int {
	n := 0
	for i := range xs {
		if xs[i] == 0 {
			continue
		}
		n++
	}
	return n
}

// Order evaluates an operand that writes the other operand.
func Order() int {
	a := 1
	f := func() int {
		a = 10
		return 2
	}
	return a * f()
}

func Max[T int | float64](a, b T) T {
	if a >= b {
		return a
	}
	return b
}

func Half(f float64) float64 { return f / 2 }

func Concat(s, t string) string {
	s += t
	return s
}

func Step(i int) int {
	for ; i < 10; i += 3 {
	}
	return i
}

func Remainder(a, b int) int { return a % b }

func Countdown(n int) int {
	steps := 0
	for n > 0 {
		n--
		steps++
	}
	return steps
}

func Durations(n int) time.Duration { return time.Duration(n) * time.Second }

func Chain(a, b, c, d bool) bool { return a && b && c || d }

func Window(x int) bool { return x >= 3 && x <= 7 }

func Scale(x float64) float64 {
	x *= 2
	x /= 4
	return x - 1
}

func Shrink(x int) int {
	x -= 1
	x <<= 2
	x >>= 1
	x |= 1
	x ^= 2
	x &^= 4
	x %= 100
	return x
}

func Kind(x int) string {
	switch {
	case x < 0:
		return "negative"
	case x == 0:
		return "zero"
	}
	return "positive"
}

// Total adds a value computed over several lines, which statement forms
// copy, so line numbers after it must still match.
func Total(xs []int) int {
	total := 0
	total += func() int {
		sum := 0
		for _, x := range xs {
			sum += x
		}
		return sum
	}()
	return total
}

// Caller reports its own line, which a rewrite must not move.
func Caller() int {
	_, _, line, _ := runtime.Caller(0)
	return line
}

func Positive(x int) Flag { return x > 0 }

func Same(a, b int) Flag {
	var f Flag = a == b
	return f
}

func Timeout(n int) time.Duration { return 30 * time.Second * time.Duration(n) }

func Ratio() float64 { return 0.1 * 3 }

func Folded(n int) int { return n + 2*3 }

func Rotate(x uint8) uint8 {
	x <<= 1
	return x
}

func Repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; out += s {
		i++
	}
	return out
}

// Forever only returns from inside its loop, so turning the continue into
// a break would make it fall off the end.
func Forever(xs []int) int {
	i := 0
	for {
		if i < len(xs) && xs[i] < 0 {
			i++
			continue
		}
		return i
	}
}

func Fused(a, b int) bool { return a < b+-1 }

func Labelled(grid [][]int) int {
	found := 0
outer:
	for _, row := range grid {
		for _, v := range row {
			if v == 0 {
				continue outer
			}
			found++
		}
	}
	return found
}

// Join ORs three flags; swapping its second | for & must keep (a|b)&c,
// not let Go regroup it as a|(b&c).
func Join(a, b, c int) int { return a | b | c }
