package ratchet

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

// PrepareFailToPassCopy moves the copy to the old state as FailToPass
// would, building its tests, and with old false on to the branch's state
// too, lets corrupt change it, and runs the checks FailToPass makes on that
// state before trusting it.
func PrepareFailToPassCopy(cfg engine.Config, cacheDir string, old bool, corrupt func(root string)) error {
	fp, err := newFailPlan(cfg, nil)
	if err != nil {
		return err
	}
	root, err := fp.syncCopy(cacheDir)
	if err != nil {
		return err
	}
	if err := fp.restoreBase(root); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "chimera-test-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for i, pk := range fp.pkgs {
		pk.bin = filepath.Join(tmp, fmt.Sprintf("pkg%d.test", i))
		if err := fp.buildOld(context.Background(), root, pk, cfg.Tags); err != nil {
			return err
		}
	}
	if old {
		corrupt(root)
		return fp.checkOld(root)
	}
	if _, err := fp.syncCopy(cacheDir); err != nil {
		return err
	}
	corrupt(root)
	return fp.checkNew(root)
}
