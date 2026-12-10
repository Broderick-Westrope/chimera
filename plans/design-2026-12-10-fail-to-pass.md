# Fail-to-Pass Check Design Doc

**TL;DR:** `chimera run --diff <ref> --fail-to-pass` asks the question SWE-bench asks of every fix: do the branch's tests fail on the code from before the change? Chimera copies the module, puts the merge base's non-test code back into the copy while keeping the branch's tests, and runs each changed package's suite there. A package whose tests all still pass gets reported as "no test fails when this change is undone", and the run fails. It reuses the ratchet's copy machinery, with the roles of test and non-test files swapped.

**Problem:** Mutation testing on changed lines checks that the tests notice small edits to the new code; it doesn't check that the change itself is tested. A fix that adds a call, changes a literal or adds a statement can have no test of its own while every operator around it is killed. Agents in particular write the fix and the tests together, and a test written against the fixed code often passes on the broken code too.

**Goal:** For each package whose non-test code the branch changed, the report says which of the branch's tests fail on the old code (the change's regression tests) or that none does, and a run with none fails. A branch whose tests need its new code to compile counts as tested.

**Scope:**
- In: `--fail-to-pass` (needs `--diff`); restoring the merge base's version of every non-test file the branch changed in the module; running the tests of the packages in the run's patterns whose code or tests changed; checking each failing test passes again on the branch's code; the report, JSON and exit code.
- Out: per-hunk reverts. An earlier draft undid each `-U0` hunk on its own as a mutant. Review found that this produces mixed old-and-new files that never existed, that hunks which guard each other mask each other, and that git's hunk boundaries split statements. Per-hunk attribution ("which part of the change no test needs") is a possible follow-up that would report, not gate.
- Out: refactor branches. Their tests are meant to pass on the old code, so the flag is for fix and feature branches, chosen by whoever runs it.
- Out: other platforms. Changes only in files this platform doesn't compile (`_linux.go` on a Mac) are listed as not checked here.

**Constraints:**
- The working tree is never written to. The check uses the ratchet's copy and lock under the user cache directory: one copy, moved between states in turn, since the sync is incremental and the build cache is content-addressed. Builds go through the cache program like every other go command.
- The copy keeps the branch's `go.mod`, `go.sum` and `vendor/`, since the branch's tests may import new dependencies, unless the old code imports a dependency the branch removed: then it takes the merge base's and leaves out test files that need the new dependencies. It keeps the branch's `go` line either way, so the old code builds with the branch's language version (loop-variable semantics, `GODEBUG` defaults). Every other changed build input goes back to the merge base: Go files, and the files go list maps to a package (embedded assets, `.c`, `.s`, `.syso`; deleted ones through the package's embed patterns). Other changed files keep the branch's version and are listed as kept, since deleting a new fixture would make its test look like a regression test.
- A run without `--fail-to-pass` is unchanged.

**Design:**

```mermaid
sequenceDiagram
    participant C as chimera run --fail-to-pass
    participant X as copy
    C->>X: old non-test files, branch tests
    C->>X: build each package's tests, dropping test files that need new code
    C->>X: run the suites, timeout from the branch's timings
    X-->>C: tests that failed (or timed out)
    C->>X: branch non-test files back
    C->>X: rebuild, run only the failed tests
    X-->>C: those that pass now are regression tests
```

1. **What runs.** The packages matching the run's patterns whose non-test code or tests the branch changed, so a regression test in an integration package with only `_test.go` files counts.
2. **Old state.** The copy gets the merge base's version of every changed build input in the module (files the branch added are deleted, deleted ones come back), and the branch's tests, testdata and other files. A check fails the run with an error if any restored file differs from `git show <base>:<path>` or any test file from the working tree, less those left out.
3. **Build.** `go test -c` per package. Errors in `_test.go` files name test files that need the new code; those files are left out (iterating, as the ratchet's restore loop does, up to five rounds) and listed, with files that fail only because they use one left out listed apart. Errors in non-test files mean the copy is broken and fail the run with an error, since every changed package has its old code. A package is **tested by compilation**, its own verdict listing the errors, when a file left out for needing the new code declares a test, fuzz target or example the base's package didn't; an `export_test.go` or a transitively left-out file counts for nothing. A package still failing to build after five rounds is not checked, which fails closed.
4. **Old run.** Each run's timeout is five times the branch's traced durations of the tests it runs plus 30 s (packages the engine didn't trace are timed per test in the working tree first, as the trace is, and no run of theirs counts more than the suite's wall time, since parallel tests' durations overlap), so an old deadlock times out quickly; a timeout counts as a failure. A suite that fails without naming a test (`TestMain` exiting early) counts every test it ran as failed. Each failure runs again on the same old binary and counts only if it fails twice. The whole check has a deadline (30 minutes by default).
5. **New run.** The copy's build inputs go back to the branch's, with the same test files left out as in the old run, so the code is the one thing that changed; each package with failed tests is rebuilt, and only those tests run, by name. A test that fails on the old code and passes on the new is a **regression test**. If the branch's code doesn't build in the copy, the copy is broken and the run errors. Tests that fail on both are listed as failing for other reasons (the copy has no `.git` and no gitignored files).
6. **Verdict.** The branch passes when some test anywhere is a regression test or some package is tested by compilation; otherwise it fails with "no test fails when this change is undone", listing the changed files. Per package the report shows regression tests (up to five, then a count), test files left out, tests failing for other reasons or flaky on the old code, packages with no tests or not built, and whether test output was cut. It lists files not checked on this platform, files undone in no package whose tests ran, and files kept as the branch has them, and sums up how many changed packages have no regression test. A branch with nothing to undo passes, with those lists printed. The JSON gains `fail_to_pass`. If the check itself errors, the mutation report is still written, with the error in its warnings, and the run exits 2. The accept path for an intended untested change is rerunning without the flag.

**Decisions:**

### Why the whole change rather than each hunk?

**Because the whole change is what the question is about, and it's one build and two test runs per package.** Single-hunk reverts answer "is every part of this change needed", which refactors, defensive guards and masking hunks all answer "no" for good reasons; gating on that would be noise.

### Why per branch, not per package?

**Because regression tests often live elsewhere.** An integration package's test can be the only one that fails on the old code, so gating per package would fail a change whose tests sit in another package. The cost is that per-branch gating lets a tested change in one package hide an untested one beside it; the summary's "N of M changed packages have no regression test" and the per-package breakdown surface that, so a reviewer sees it even when the gate passes.

### Why does a test file that needs the new code get dropped instead of passing the package?

**Because Go builds a package's tests as one unit.** One `export_test.go` exposing a new internal would otherwise mark every test in the package as tested, and referencing any new symbol from any test would pass the gate. Dropping those files and running the rest keeps the runtime check for everything else; "tested by compilation" is left for a new test that can't build without the new code, since only a new test is evidence the change was tested.

**Risks and Tradeoffs:**
- **Flaky passes.** A regression test that only sometimes fails on the old code would read as untested, and one that fails only once there is not counted: each old failure must repeat on the same binary. The new-run check guards against tests failing for other reasons.
- **Cost.** Restoring the whole changed tree rebuilds every package that depends on it, once per state. If that's over a minute on Anvil, the follow-up is restoring only the changed packages the tests import.

**Success Criteria:**
- [ ] Fixtures (git history built in the test): a bug fixed with a regression test reports that test and passes; the same fix without the test fails; a fix whose regression test lives in another package passes; a package whose only new-code reference is in `export_test.go` still runs its other tests; a new function tested only through it is tested by compilation; a test that needs `.git` is listed as failing for other reasons, not as a regression test; old code that deadlocks times out within the budget and counts; `TestMain` failing on the old code counts; a changed package with no tests is listed; a change only in an embedded asset is restored and checked; a change only in a build-tagged file this platform excludes is listed as not checked; a refactor fails, as documented.
- [ ] On Anvil, each commit checked against its own parent (`--diff <c>^`): three #218 or #220 commits that added a test for a fix pass, naming those tests; `c2a021509` (removed dead checks) is read and explained; and at least one agent-written test from those PRs that passes on the old code is found and reported, or the build note says none existed.
- [ ] On `c2a021509` with `--diff c2a021509^ ./internal/agent`, `--fail-to-pass` adds under a minute on the Mac.

**Context Files:**
- `internal/ratchet/copy.go`, `lock.go`, `checks.go`: `copyBase`, `syncTree`, `copyPath` and the lock carry over; the restore loop and `checkCopy` need mirrored versions.
- `internal/diff/branch.go`: the changed files.
- `internal/engine/execute.go`: `budget`, the timeout rule.
- `cmd/chimera/main.go`: the flag.
- `internal/report/report.go`: the section and JSON.
