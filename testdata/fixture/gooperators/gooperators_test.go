package gooperators

import (
	"errors"
	"testing"
	"time"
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

func TestDescribe(t *testing.T) {
	_ = Describe(3)
}

func TestSplit(t *testing.T) {
	if head, tail := Split("abc"); head != "a" || tail != "bc" {
		t.Fatalf("Split = %q, %q", head, tail)
	}
}

func TestLargest(t *testing.T) {
	if Largest(1, 3, 2) != 3 || Largest(0.5, 1.5) != 1.5 {
		t.Fatal("Largest")
	}
}

func TestParseURL(t *testing.T) {
	u, err := ParseURL("https://example.com/x")
	if err != nil || u.Host != "example.com" {
		t.Fatalf("ParseURL = %v, %v", u, err)
	}
	if _, err := ParseURL(""); err == nil {
		t.Fatal("ParseURL(\"\")")
	}
}

func TestDeadline(t *testing.T) {
	if Deadline(time.Hour).Unix() != 3600 {
		t.Fatal("Deadline")
	}
}

func TestWait(t *testing.T) {
	if Wait(time.Millisecond) == nil {
		t.Fatal("Wait")
	}
}

func TestTouch(t *testing.T) {
	Touch(map[string]int{}, "a")
}

func TestCounter(t *testing.T) {
	var c Counter
	c.Inc()
	if c.Inc() != 2 {
		t.Fatal("Inc")
	}
}

func TestGauge(t *testing.T) {
	var g Gauge
	g.Set(3)
	if g.v != 3 {
		t.Fatal("Set")
	}
}
