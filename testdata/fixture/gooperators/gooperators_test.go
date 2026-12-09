package gooperators

import (
	"errors"
	"testing"
)

func TestParse(t *testing.T) {
	if _, err := Parse(""); !errors.Is(err, ErrEmpty) {
		t.Fatalf("Parse(\"\"): %v", err)
	}
	if n, err := Parse("abc"); n != 3 || err != nil {
		t.Fatalf("Parse(\"abc\") = %d, %v", n, err)
	}
}

func TestAtoi(t *testing.T) {
	if n, _ := Atoi("12"); n != 12 {
		t.Fatalf("Atoi(\"12\") = %d", n)
	}
}

func TestFetch(t *testing.T) {
	if Fetch(true) != -1 || Fetch(false) != 1 {
		t.Fatal("Fetch")
	}
}

func TestLookup(t *testing.T) {
	if Lookup(true) == nil {
		t.Fatal("a typed nil pointer is a non-nil error")
	}
	if Lookup(false) == nil {
		t.Fatal("Lookup(false)")
	}
}

func TestCheck(t *testing.T) {
	_ = Check(-1)
	if Check(1) != nil {
		t.Fatal("Check(1)")
	}
}

func TestPositive(t *testing.T) {
	if Positive(2) != nil {
		t.Fatal("Positive(2)")
	}
}
