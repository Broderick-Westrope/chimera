package ratchet

import (
	"context"
	"time"

	"github.com/Broderick-Westrope/chimera/internal/engine"
)

// PrepareCopy builds the base copy as Run would, lets corrupt change it,
// and runs the checks Run makes on the copy before trusting it.
func PrepareCopy(cfg engine.Config, cacheDir string, corrupt func(root string)) error {
	p, err := newPlan(cfg, nil)
	if err != nil {
		return err
	}
	root, err := p.copyBase(cacheDir)
	if err != nil {
		return err
	}
	if _, err := p.compileBase(context.Background(), root, cfg.Tags); err != nil {
		return err
	}
	corrupt(root)
	return p.checkCopy(root)
}

// CheckTests builds the base copy as Run would and checks a base run that
// listed these tests, by import path, and left out none.
func CheckTests(cfg engine.Config, cacheDir string, listed map[string][]string) error {
	p, err := newPlan(cfg, nil)
	if err != nil {
		return err
	}
	root, err := p.copyBase(cacheDir)
	if err != nil {
		return err
	}
	if _, err := p.compileBase(context.Background(), root, cfg.Tags); err != nil {
		return err
	}
	return p.checkTests(root, cfg.Tags, &engine.Report{Tests: listed})
}

// SetRunAllowance changes what every fail-to-pass run's timeout adds to the
// traced durations, and returns a func that puts it back.
func SetRunAllowance(d time.Duration) func() {
	old := runAllowance
	runAllowance = d
	return func() { runAllowance = old }
}
