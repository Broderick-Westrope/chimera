package gooperators

import "sync"

// Counter counts under a lock that a defer releases.
type Counter struct {
	mu sync.Mutex
	n  int
}

// Inc's test calls it twice, so without the defer the second Lock never
// returns.
func (c *Counter) Inc() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return c.n
}

// Gauge holds a value under a lock that a defer releases.
type Gauge struct {
	mu sync.Mutex
	v  int
}

// Set's test calls it once, so nothing notices the lock is kept.
func (g *Gauge) Set(v int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.v = v
}
