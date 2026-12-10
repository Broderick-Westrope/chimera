package gooperators

import "fmt"

// Check's error, fmt's only use in this file, is returned to a test that
// never looks at it.
func Check(n int) error {
	if n < 0 {
		return fmt.Errorf("negative: %d", n)
	}
	return nil
}
