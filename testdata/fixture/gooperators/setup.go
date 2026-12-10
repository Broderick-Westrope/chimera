package gooperators

// Loaded is set while the package initialises, so every test process runs
// load before any test, and no test checks it.
var Loaded = load(3)

var loads int

func load(n int) bool {
	defer countLoad()
	return n > 0
}

func countLoad() {
	loads++
}
