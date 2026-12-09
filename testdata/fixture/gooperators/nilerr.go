// Package gooperators has the cases the Go operators (NIL_ERROR, ZERO_BODY
// and REMOVE_DEFER) must handle, for the tests of their forms and gaps.
package gooperators

import (
	"errors"
	"strconv"
)

// ErrEmpty is what Parse returns for an empty string.
var ErrEmpty = errors.New("empty")

// Parse's empty-string error is tested and checked.
func Parse(s string) (int, error) {
	if s == "" {
		return 0, ErrEmpty
	}
	return len(s), nil
}

// Atoi passes strconv's error on, the only other use of err, and no test
// gives it a bad number.
func Atoi(s string) (int, error) {
	n, err := strconv.Atoi(s)
	return n, err
}

// Run runs each task, errgroup style, and returns the first error.
func Run(tasks ...func() error) error {
	for _, task := range tasks {
		if err := task(); err != nil {
			return err
		}
	}
	return nil
}

// Fetch returns no error itself; its task's error return is judged by the
// function literal's own signature.
func Fetch(fail bool) int {
	n := 0
	err := Run(func() error {
		if fail {
			return errors.New("fetch failed")
		}
		n++
		return nil
	})
	if err != nil {
		return -1
	}
	return n
}

// MyErr is an error whose nil pointer is still a non-nil error.
type MyErr struct{}

func (*MyErr) Error() string { return "my error" }

// Lookup returns a typed nil *MyErr when found is true, which is a non-nil
// error. Its NIL_ERROR mutant must return a true nil all the same.
func Lookup(found bool) error {
	var e *MyErr
	if !found {
		e = &MyErr{}
	}
	return e
}

// Positive's only test passes a positive number, so Check never fails.
func Positive(n int) error {
	return Check(n)
}
