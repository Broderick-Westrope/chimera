// Package render writes a small report.
package render

import "fmt"

// Report describes the sum and difference of a and b.
func Report(a, b int) string {
	return fmt.Sprintf("sum %d\ndiff %d\n", a+b, a-b)
}
