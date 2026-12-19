# Chimera

Chimera is a mutation tester for Go that compiles every mutant of a package into one test binary and switches them on one at a time at run time. A mutant costs a test run, not a compile, a link and a test run, and each mutant runs only the tests that actually reach it, fastest and most-killing first.

On Anvil's `internal/agent` package (760 tests, a 5,400-line branch, 413 runnable mutants) a run takes 4-5 minutes on an M-series laptop, and the rewritten suite runs at 1.03x the original's time. gremlins v0.6.0 needed eleven CI jobs of 5-22 minutes each for the same diff, and reported no survivors where Chimera found two that survive the full suite under a plain rebuild.

## Usage

```sh
go install github.com/Broderick-Westrope/chimera/cmd/chimera@latest

chimera run ./...                          # every mutant in the module
chimera run --diff origin/main ./...       # only lines the branch added
chimera run --extended --diff origin/main ./...   # add the Go operators
chimera run --mutant 'internal/agent/chief.go:coordinator.isChief:INVERT_LOGICAL#2'
chimera run --diff origin/main --verify 200 --json report.json ./...
chimera run --diff origin/main --ratchet ./...   # also fail on weakened tests
chimera run --diff origin/main --fail-to-pass ./...   # also fail on a change no test needs
```

`--html report.html` writes a page that shows every mutant on its source line, in [Stryker's mutation-testing-elements](https://github.com/stryker-mutator/mutation-testing-elements) viewer (the viewer's script loads from unpkg). `--mte report.json` writes the same data in that schema, which the Stryker Dashboard accepts as an upload. Either takes `-` for stdout, like `--json`, and the text report then goes to stderr.

It exits 1 when any mutant is LIVED, NOT COVERED or FLAKY, so it can gate CI. `chimera run -h` lists every flag.

## Why a mutant lived

Every LIVED mutant comes with a gap and a hint: what its tests are missing, or why the trace can't tell. That makes the fix a decision rather than a guess:

```text
LIVED       gaps/gaps.go:6:41 CONDITIONALS_BOUNDARY
            id: gaps/gaps.go:Over:CONDITIONALS_BOUNDARY#1
            - func Over(x, limit int) bool { return x > limit }
            + func Over(x, limit int) bool { return x >= limit }
            reached by TestOver
            input gap: no test runs this with `x` equal to `limit`: add one, or the code behaves the same there
LIVED       gaps/gaps.go:9:37 ARITHMETIC_BASE
            id: gaps/gaps.go:Scale:ARITHMETIC_BASE#1
            - func Scale(a, b int) int { return a + b }
            + func Scale(a, b int) int { return a - b }
            reached by TestScale
            propagation gap: TestScale changed this value, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)
```

- **input:** no test feeds the site a value the mutant would change (for a negated condition: the condition only ever went one way where it decides the result). Add a case with the input the hint names. Runs where `&&` or `||` short-circuited can't be told apart and are left out, since on Anvil's own survivors the fix was the missing combination every time.
- **propagation:** a test did change the value, or ran the condition both ways, and nothing it checks noticed. The fix is a case where the change reaches a result the test checks, or an assertion on what it affects. On Anvil's own survivors it was usually the first.
- **unknown:** the trace couldn't tell, and the hint says why: the mutant skips an operand with side effects, the site is a statement whose operands the guard can't see, a float result was a signed zero or NaN, or the classic engine judged it.

An equivalent mutant can land in either gap, which is why every hint ends by allowing that the code is redundant or behaves the same. The trace learns this for free: each helper already holds its operands, so while tracing it also compares the original and mutated results (the infection step of the reach, infect, propagate, reveal model). The JSON report has `gap`, `hint` and `infected_by` per mutant and gap counts per operator.

## Catching weakened tests

`--ratchet` is experimental. On Anvil's `internal/agent` it took over an hour on a branch that changed shared test helpers, since every base test then counts as changed, and on a UI branch whose base tests no longer compiled against the branch it compared nothing.

A `--diff` gate only looks at mutants on changed lines, so it can be passed by loosening a test somewhere else: deleting an assertion or a table row, adding `t.Skip`, tagging a test file out of the build, or truncating a golden file. `--ratchet` checks that the branch's tests still kill every mutant the base's tests kill:

```text
WEAKENED    add/add.go:5:35 ARITHMETIC_BASE
            id: add/add.go:Add:ARITHMETIC_BASE#1
            - func Add(a, b int) int { return a + b }
            + func Add(a, b int) int { return a - b }
            killed on the base by TestAdd; the branch's tests don't catch it
            reached by TestAdd
            propagation gap: TestAdd changed this value, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)
```

When the branch changed any `_test.go` file or `testdata` (untracked files count), Chimera copies the git toplevel to the user cache directory, puts the merge base's versions of those files back in the copy, and runs the affected packages' mutants there against the branch's code. Only the changed tests can lose a kill, since an unchanged test runs the same code on the branch, so the base run judges only the mutants the changed tests reach, with those tests alone; a package whose testdata changed, or whose changed test files declare `TestMain`, `init` or helpers, has all its tests judged. Each mutant those base tests kill is judged again in the normal run, and one the branch's tests don't catch, even with the base's killing test run alone against it, is WEAKENED and fails the run. Mutants that only timed out on the base are left out, and a warning lists them: a timeout on a busy machine is too weak a signal to accuse a branch of. So are kills the classic engine made (constants and fallbacks), which would rebuild the package and run its whole suite for each one on the branch. WEAKENED mutants are listed under one header per base test that lost them; when that test's own file is unchanged, the header says so, since what weakened it is shared test code: helpers, `TestMain` or testdata. A branch that changes no tests pays nothing.

Base tests that fail in the copy (a changed expectation, or a test that needs files the copy doesn't have, such as `.git` or gitignored files) and base test files that no longer compile against it (a renamed API) are listed under the mutants, not failed on, since that is what legitimate changes look like; review them. To accept an intended weakening, rerun without `--ratchet`. The JSON report gains `killed_on_base_by` per mutant and a `ratchet` summary.

Before trusting the copy, Chimera checks that every restored file matches the merge base, that each package's non-test code matches the working tree, that the base's test binary lists every test the restored files declare, and that every base kill has a branch mutant; any mismatch is an error. It refuses a `go.work` outside the repository, or one named by `GOWORK`, and a `replace` pointing outside it, and a copy whose build fails anywhere but in a test file is an error rather than a package not compared. Not covered: test helpers in non-test files, single rows of a table test whose other rows fail against the branch (the whole test is dropped), and golden files regenerated because the output changed (their base test is dropped, not compared).

## Checking the change is tested

Mutation testing on changed lines checks that the tests notice small edits to the new code, not that the change itself is tested: a fix that changes a literal or adds a call can have no test of its own while every mutant around it is killed. `--fail-to-pass` asks what SWE-bench asks of every fix, whether the branch's tests fail on the code from before the change:

```text
UNTESTED    no test fails when this change is undone
            changed: clamp/clamp.go

Fail-to-pass example.com/demo/clamp:
  no test fails on the old code and passes on the branch's
```

Chimera puts the merge base's version of every build input the branch changed in the module back into the ratchet's copy: Go files, and the files go list maps to a package (embedded assets, `.c`, `.s` and `.syso` files; deleted ones through the package's embed patterns). It keeps the branch's tests, testdata, other files, `go.mod`, `go.sum` and `vendor/` (unless the old code imports a dependency the branch removed, when it takes the merge base's and leaves out test files that need the new dependencies), and runs the tests of each package in the run's patterns whose code or tests changed, so a regression test in an integration package counts. A test that fails there twice and passes again once the branch's code is back is a regression test, and the run passes when there's at least one anywhere. With none, it's UNTESTED and the run fails. To accept an intended untested change, such as a refactor, rerun without the flag.

- A test file that needs the branch's code to build (an `export_test.go` exposing a new internal) is left out of both runs and listed, files that fail only because they use one left out are listed apart, and the package's other tests still run. When a file left out for needing the new code declares a test the base's package didn't, the package is **tested by compilation**, which passes, with the errors listed. A package whose tests still don't build after five rounds of leaving files out is not checked.
- Each run's timeout is five times the branch's traced durations of the tests it runs plus 30 s (`--timeout-coefficient` sets the five), so old code that deadlocks times out quickly; a timeout counts as failing. Packages the engine didn't trace, having no mutants, are timed per test in the working tree first, as the trace times the rest, capped at the suite's wall time since parallel tests overlap; timing them in the copy would let a test that fails slowly there for want of `.git` stretch every budget. A suite that fails without naming a test, such as a `TestMain` that exits early, counts every test it ran as failing. A failure that doesn't repeat on the old code is listed as flaky and doesn't count. The whole check stops after 30 minutes.
- The copy keeps the branch's `go` line, so the old code builds with the branch's language version: a branch that raises it changes loop-variable semantics and `GODEBUG` defaults for the old code too.
- Tests that fail on both are listed as failing for other reasons: the copy has no `.git` and no gitignored files.
- Changed files this platform doesn't compile (`_linux.go` on a Mac), files undone that go into no package whose tests ran, and files kept as the branch has them are listed, so a pass with nothing to check is visible; such a branch passes. The summary says how many changed packages have no regression test, since one tested package passes the branch.

The copy and its lock are the ratchet's, moved between states in turn, and every file it restores or keeps is checked against the merge base or the working tree before its tests are trusted. If the check itself errors, the mutation report is still written, with the error among its warnings, and the run exits 2. The JSON report gains `fail_to_pass`.

## Go operators

gremlins' eleven operators only swap operators and branch keywords, so an untested error path or a function no test checks goes unseen. `--extended` adds three operators for those, which `--operators` can also name one by one:

| Operator | Mutant | Left alone |
|---|---|---|
| `NIL_ERROR` | An expression returned as an `error` is evaluated and `nil` returned in its place. A function literal is judged by its own signature. | The literal `nil`, and `return f()` of a tuple |
| `ZERO_BODY` | A function returns its results' zero values at once. Under `--diff` it's selected by a change to any line of the body. | `init`, `main`, `String`, `Error`, `GoString` and `Format` methods, a body that only returns identifiers, selectors or constants, or only calls `panic`, `os.Exit` or `log.Fatal` |
| `REMOVE_DEFER` | A `defer` is skipped. | `Close`, `End` and `Stop` methods, a `context.CancelFunc`, and logging calls |

```text
LIVED       gooperators/nilerr.go:25:12 NIL_ERROR
            - return n, err
            + return n, func(error) error { return nil }(err)
            input gap: no test returns a non-nil error here: add a case where `err` is non-nil, or the code behaves the same there
LIVED       gooperators/zerobody.go:11:30 ZERO_BODY
            - func Describe(n int) string {
            + func Describe(n int) (_ string) { if true { return };
            propagation gap: TestDescribe called this with its body replaced by zero results, but nothing it checks saw the difference: add a case where the change reaches a result, or assert on what it affects (or the code is redundant)
```

They're off by default so gremlins parity and existing gates don't move, and the eleven's stable IDs are the same either way. `--disable` applies after `--extended`. NIL_ERROR's helper sees the error, so its gap is exact; ZERO_BODY and REMOVE_DEFER change behaviour wherever they're reached, so a survivor's gap is always `propagation`. A removed `defer mu.Unlock()` usually deadlocks the next `Lock`, which ends as TIMED OUT. On `if err != nil { return nil, err }` the negation of `err != nil` already reports the same untested error path, so it shows twice.

## How it works

1. **Find mutants.** The same eleven operators, meanings, stable IDs (`path:decl:OPERATOR#n`) and statuses as [gremlins](https://github.com/go-gremlins/gremlins), so results compare one to one, plus the opt-in Go operators. Replacements that wouldn't compile (`-` on strings, integer division by a constant zero) are NOT VIABLE without building anything.
2. **Rewrite.** Each operator becomes a call to a small generic helper, or a one-line `if` for statements, that does the original thing unless its mutant is the active one. Every operand is evaluated exactly as often as before, `&&` and `||` keep short-circuiting, and no newlines are added, so line numbers in test output don't move. The rewrite goes to an `-overlay`; your files are never touched.
3. **Type-check, then build once.** The rewritten package is type-checked in process. A site that doesn't check, or that the compiler later rejects, falls back to the classic engine, as do constant declarations and float constants, which Go must evaluate exactly at compile time. Each fallback gets a probe before the statements that hold it (for a constant, the statements that read it), so the trace knows which tests reach it.
4. **Trace.** Each test runs alone against the rewritten binary and records the exact mutants it reaches, whether each mutant would have changed the value at its site, and which way each condition went. That's per mutant, not per line, and it reaches switch cases Go's coverage can't. Package setup (`init`, `TestMain`) is traced once on its own.
5. **Judge.** A mutant tries its 3 cheapest reaching tests, then the next 12, then the rest, where cheap means fast and good at killing so far. A failure only counts once the failing test fails again alone with the mutant on; tests that only fail together are split up, and a timeout is told apart by its CPU time: a mutant that spun on the CPU times out at once, and one that barely ran (a deadlock, or a process the busy machine never scheduled) or ran slowly is judged once more after the rest, with the same budget or twice it.
6. **Classic engine.** A fallback mutant is built on its own, with just its operator replaced, and judged like the rest with the tests its probes saw reach it. Only if none of them kills it does the whole suite run, so a classic LIVED still means the whole suite passed against the rebuilt package.
7. **Check itself.** `--verify N` re-judges a stratified sample by rebuilding the package with each mutant applied plainly, the way gremlins does, and fails the run on any disagreement.

## Your build cache

Every rebuild per mutant (the classic engine and `--verify`) compiles the package again, and the go command keeps each result. A `--verify 200` run on Anvil's `internal/agent` used to add about 12 GB to `~/Library/Caches/go-build`. Chimera now runs every go command it starts (loading packages, building the rewritten test binaries, the classic engine and `--verify`) with itself as the `GOCACHEPROG`, and test processes inherit it. Builds read your cache, so dependencies you've built before still hit, but what they add goes to a scratch directory under the run's temporary directory (`$TMPDIR/chimera-*/gocache`) and is deleted with it. Each classic or `--verify` rebuild keeps its own build in a directory of its own, removed once that mutant is judged, so scratch peaks at what the run's shared builds add plus one build per rebuild running at once, not at one per mutant.

`--shared-build-cache` turns this off, and it's off anyway when `go env` names a `GOCACHEPROG` of your own or `GOCACHE=off`. A CI job that saves `GOCACHE` between runs may prefer `--shared-build-cache`: with isolation, the dependencies a cold run compiles are thrown away rather than saved for the next one.

## Assumptions

- Tests that start child processes pass their environment on; a child given a fresh `cmd.Env` runs unmutated code.
- Chimera must be built with a Go toolchain at least as new as the module it tests.
- `--diff` reads `git diff`, so files git doesn't track yet aren't in scope. `--ratchet` does count untracked test files and testdata.
- Unix only (process groups).
