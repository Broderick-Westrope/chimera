// Command chimera is a fast mutation tester for Go. It compiles every
// mutant of a package into one test binary and switches them on one at a
// time, running only the tests that reach each mutant.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Broderick-Westrope/chimera/internal/engine"
	"github.com/Broderick-Westrope/chimera/internal/gocache"
	"github.com/Broderick-Westrope/chimera/internal/mutation"
	"github.com/Broderick-Westrope/chimera/internal/ratchet"
	"github.com/Broderick-Westrope/chimera/internal/report"
)

const usage = `Usage: chimera run [flags] [packages]

Mutation-tests the packages (default ./...) and exits 1 when a mutant
lives, isn't covered, or can't be judged.

Flags:
`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 && args[0] == gocache.Command {
		if err := gocache.Serve(os.Stdin, os.Stdout, filepath.SplitList(os.Getenv(gocache.EnvRead)), os.Getenv(gocache.EnvDir)); err != nil {
			fmt.Fprintf(os.Stderr, "chimera %s: %v\n", gocache.Command, err)
			return 1
		}
		return 0
	}
	if len(args) == 0 || args[0] != "run" {
		fmt.Fprint(os.Stderr, usage)
		newFlags(&options{}).PrintDefaults()
		return 2
	}
	var opts options
	fs := newFlags(&opts)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	cfg, err := opts.config(fs.Args())
	if err != nil {
		fmt.Fprintf(os.Stderr, "chimera: %v\n", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var rep *engine.Report
	if opts.ratchet {
		rep, err = ratchet.Run(ctx, cfg, copyRoot())
	} else {
		rep, err = engine.Run(ctx, cfg)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "chimera: interrupted")
			return 130
		}
		fmt.Fprintf(os.Stderr, "chimera: %v\n", err)
		return 2
	}
	// A check that errors leaves the mutation report it ran after intact,
	// so the report is still written, with the error in its warnings.
	checkFailed := false
	if opts.failToPass {
		rep.FailToPass, err = ratchet.FailToPass(ctx, cfg, ratchet.FailToPassOptions{CacheDir: copyRoot()}, rep)
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "chimera: interrupted")
			return 130
		}
		if err != nil {
			checkFailed = true
			msg := fmt.Sprintf("the fail-to-pass check failed, so the branch's tests weren't checked against the old code: %v", err)
			rep.Warnings = append(rep.Warnings, msg)
			fmt.Fprintf(os.Stderr, "chimera: %s\n", msg)
		}
	}
	text := os.Stdout
	if opts.json == "-" || opts.html == "-" || opts.mte == "-" {
		text = os.Stderr
	}
	report.Text(text, rep)
	if opts.json != "" {
		if err := report.JSON(opts.json, rep); err != nil {
			fmt.Fprintf(os.Stderr, "chimera: %v\n", err)
			return 2
		}
	}
	if opts.html != "" {
		if err := report.HTML(opts.html, rep); err != nil {
			fmt.Fprintf(os.Stderr, "chimera: %v\n", err)
			return 2
		}
	}
	if opts.mte != "" {
		if err := report.MTE(opts.mte, rep); err != nil {
			fmt.Fprintf(os.Stderr, "chimera: %v\n", err)
			return 2
		}
	}
	if checkFailed {
		return 2
	}
	if len(rep.Disagreements) > 0 || (rep.Failed() && !opts.noFail) {
		return 1
	}
	return 0
}

type options struct {
	diff        string
	ratchet     bool
	failToPass  bool
	mutant      string
	workers     int
	coefficient float64
	tags        string
	operators   string
	extended    bool
	disable     string
	skipFailing bool
	verify      int
	verifySeed  int64
	overhead    bool
	json        string
	html        string
	mte         string
	noFail      bool
	noCache     bool
	quiet       bool
	dir         string
	sharedCache bool
}

func newFlags(o *options) *flag.FlagSet {
	fs := flag.NewFlagSet("chimera run", flag.ContinueOnError)
	fs.StringVar(&o.diff, "diff", "", "mutate only lines added since the merge base with this git `ref`")
	fs.BoolVar(&o.ratchet, "ratchet", false, "with --diff, also fail on mutants the base's tests kill and the branch's tests don't")
	fs.BoolVar(&o.failToPass, "fail-to-pass", false, "with --diff, also fail unless some test fails on the merge base's non-test code and passes on the branch's")
	fs.StringVar(&o.mutant, "mutant", "", "re-judge only the mutant with this stable `id` (or a unique prefix)")
	fs.IntVar(&o.workers, "workers", 0, "test processes to run at once (default: number of CPUs)")
	fs.Float64Var(&o.coefficient, "timeout-coefficient", engine.DefaultTimeoutCoefficient, "a stage times out after this many times its tests' traced duration, plus 2s")
	fs.StringVar(&o.tags, "tags", "", "build `tags` to pass to the go command")
	fs.StringVar(&o.operators, "operators", "", "comma-separated operators to enable (default: gremlins' eleven)")
	fs.BoolVar(&o.extended, "extended", false, "also enable the Go operators: "+operatorList(mutation.GoOperators()))
	fs.StringVar(&o.disable, "disable", "", "comma-separated operators to disable, after --operators and --extended")
	fs.BoolVar(&o.skipFailing, "skip-failing-tests", false, "leave out tests that fail with no mutant instead of stopping")
	fs.IntVar(&o.verify, "verify", 0, "re-judge `n` schemata mutants with the classic engine and fail on any disagreement")
	fs.Int64Var(&o.verifySeed, "verify-seed", 1, "seed for --verify's sample")
	fs.BoolVar(&o.overhead, "overhead", false, "time each package's whole suite with and without the rewrite")
	fs.StringVar(&o.json, "json", "", "write every mutant as JSON to this `file` (- for stdout)")
	fs.StringVar(&o.html, "html", "", "write an HTML report, viewed with Stryker's mutation-testing-elements, to this `file` (- for stdout)")
	fs.StringVar(&o.mte, "mte", "", "write the mutation-testing-elements JSON (for the Stryker Dashboard) to this `file` (- for stdout)")
	fs.BoolVar(&o.noFail, "no-fail", false, "exit 0 after a complete run even if mutants survive (engine disagreements still fail)")
	fs.BoolVar(&o.noCache, "no-cache", false, "don't read or write the last-run cache --mutant uses")
	fs.BoolVar(&o.quiet, "quiet", false, "don't print progress")
	fs.StringVar(&o.dir, "C", "", "run as if started in `dir`")
	fs.BoolVar(&o.sharedCache, "shared-build-cache", false, "let builds add to your Go build cache (by default they read it but keep what they build in a scratch directory deleted after the run)")
	return fs
}

func (o *options) config(patterns []string) (engine.Config, error) {
	stdout := 0
	for _, path := range []string{o.json, o.html, o.mte} {
		if path == "-" {
			stdout++
		}
	}
	if stdout > 1 {
		return engine.Config{}, errors.New("only one of --json, --html and --mte can write to stdout")
	}
	cfg := engine.Config{
		Dir:                o.dir,
		Patterns:           patterns,
		Diff:               o.diff,
		Mutant:             o.mutant,
		Workers:            o.workers,
		TimeoutCoefficient: o.coefficient,
		Tags:               o.tags,
		SkipFailingTests:   o.skipFailing,
		Verify:             o.verify,
		VerifySeed:         o.verifySeed,
		Overhead:           o.overhead,
		NoCache:            o.noCache,
		Log:                os.Stderr,
	}
	if o.quiet {
		cfg.Log = nil
	}
	if o.ratchet && o.diff == "" {
		return cfg, errors.New("--ratchet needs --diff")
	}
	if o.failToPass && o.diff == "" {
		return cfg, errors.New("--fail-to-pass needs --diff")
	}
	if o.failToPass && o.mutant != "" {
		return cfg, errors.New("--fail-to-pass can't be combined with --mutant")
	}
	if !o.sharedCache {
		prog, err := cacheProg()
		if err != nil {
			fmt.Fprintf(os.Stderr, "chimera: warning: builds will add to your Go build cache: %v\n", err)
		}
		cfg.CacheProg = prog
	}
	if o.operators != "" || o.extended || o.disable != "" {
		enabled := map[mutation.Operator]bool{}
		if o.operators == "" {
			for _, op := range mutation.DefaultOperators() {
				enabled[op] = true
			}
		}
		if o.extended {
			for _, op := range mutation.GoOperators() {
				enabled[op] = true
			}
		}
		for _, name := range splitList(o.operators) {
			op, err := mutation.ParseOperator(name)
			if err != nil {
				return cfg, err
			}
			enabled[op] = true
		}
		for _, name := range splitList(o.disable) {
			op, err := mutation.ParseOperator(name)
			if err != nil {
				return cfg, err
			}
			delete(enabled, op)
		}
		cfg.Operators = enabled
	}
	return cfg, nil
}

// cacheProg is the GOCACHEPROG command that runs this binary as the cache
// program. The run leaves it out when the user's go env already names one or
// turns the cache off.
func cacheProg() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find this binary: %w", err)
	}
	quoted, err := quoteArg(exe)
	if err != nil {
		return "", err
	}
	return quoted + " " + gocache.Command, nil
}

// quoteArg quotes s the way the go command splits GOCACHEPROG: a field
// opened by ' or " runs to the same quote, with no escapes.
func quoteArg(s string) (string, error) {
	if !strings.Contains(s, "'") {
		return "'" + s + "'", nil
	}
	if !strings.Contains(s, `"`) {
		return `"` + s + `"`, nil
	}
	return "", fmt.Errorf("the go command can't quote %s, which holds both kinds of quote", s)
}

// copyRoot is where the ratchet and the fail-to-pass check keep their copy
// of the module: the user cache directory, or the temporary directory when
// there's none.
func copyRoot() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return os.TempDir()
	}
	return dir
}

func operatorList(ops []mutation.Operator) string {
	names := make([]string, len(ops))
	for i, op := range ops {
		names[i] = op.String()
	}
	return strings.Join(names, ", ")
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
