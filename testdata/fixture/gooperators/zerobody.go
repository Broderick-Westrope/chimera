package gooperators

import (
	"context"
	"net/url"
	"strconv"
	"time"
)

// Describe's result is never checked by its test.
func Describe(n int) string {
	s := strconv.Itoa(n)
	return "n=" + s
}

// Split has named results, which its bare return gives back.
func Split(s string) (head, tail string) {
	if len(s) > 0 {
		head, tail = s[:1], s[1:]
	}
	return
}

// Largest is generic, with an unnamed result of the type parameter.
func Largest[T int | float64](xs ...T) T {
	var best T
	for _, x := range xs {
		best = max(best, x)
	}
	return best
}

// ParseURL's parameter shadows the url package its result type names.
func ParseURL(url string) (*url.URL, error) {
	if url == "" {
		return nil, ErrEmpty
	}
	return parseURL(url)
}

func parseURL(s string) (*url.URL, error) {
	return url.Parse(s)
}

// Deadline's result type is from another package.
func Deadline(d time.Duration) time.Time {
	return time.Unix(0, 0).Add(d)
}

// Wait cancels its context in a defer, which the classic form of its
// ZERO_BODY mutant must keep so cancel stays used.
func Wait(d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	<-ctx.Done()
	return ctx.Err()
}

// Touch has no results, and its test doesn't look at what it changes.
func Touch(seen map[string]int, key string) {
	seen[key]++
}
