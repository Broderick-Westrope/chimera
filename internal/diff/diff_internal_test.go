package diff

import (
	"maps"
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	out := []byte(`diff --git a/p/a.go b/p/a.go
--- a/p/a.go
+++ b/p/a.go
@@ -3,0 +4,2 @@ func A() {
+	x := 1
+	y := 2
@@ -10 +12 @@ func B() {
-	old
+	new
@@ -20,3 +23,0 @@ func C() {
diff --git a/gone.go b/gone.go
--- a/gone.go
+++ /dev/null
@@ -1,2 +0,0 @@
`)
	lines, err := parse("/root", out)
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(maps.Keys(lines["/root/p/a.go"]))
	if want := []int{4, 5, 12}; !slices.Equal(got, want) {
		t.Errorf("added lines = %v, want %v", got, want)
	}
	if len(lines) != 1 {
		t.Errorf("files = %v, want only p/a.go", slices.Collect(maps.Keys(lines)))
	}
}
