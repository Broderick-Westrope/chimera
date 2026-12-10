// Package shapes measures rectangles.
package shapes

// Area returns the area of a w by h rectangle.
func Area(w, h int) int { return w * h }

// Perim returns the perimeter of a w by h rectangle.
func Perim(w, h int) int { return (w + h) * 2 }
