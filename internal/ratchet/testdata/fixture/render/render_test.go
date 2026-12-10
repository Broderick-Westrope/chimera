package render

import (
	"os"
	"strings"
	"testing"
)

func TestReport(t *testing.T) {
	want, err := os.ReadFile("testdata/report.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got := Report(5, 3); !strings.HasPrefix(got, string(want)) {
		t.Errorf("Report(5, 3) = %q, want it to start with %q", got, want)
	}
}
