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
- The copy keeps the branch's `go.mod`, `go.sum` and `vendor/`, since the branch's tests may import new dependencies; everything else non-test the branch changed goes back to the merge base, embedded assets and `.c`, `.s` and `.syso` files included. That is the tree SWE-bench tests against.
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
2. **Old state.** The copy gets the merge base's version of every changed non-test file in the module (files the branch added are deleted, deleted ones come back), and the branch's tests and testdata. A check fails the run with an error if any restored file differs from `git show <base>:<path>` or any test file from the working tree.
3. **Build.** `go test -c` per package. Errors in `_test.go` files name test files that need the new code; those files are left out (iterating, as the ratchet's restore loop does, up to five rounds) and listed. Errors in non-test files mean the copy is broken and fail the run with an error, since every changed package has its old code. A package where no test file builds without the new code is **tested by compilation**, its own verdict, listing the errors.
4. **Old run.** Each package's suite runs with a timeout of five times the branch's traced duration for its tests plus 30 s (the engine's budget rule), so an old deadlock times out quickly; a timeout counts as a failure. A suite that fails without naming a test (`TestMain` exiting early) counts every test of the package as failed.
5. **New run.** The copy's non-test files go back to the branch's, each package with failed tests is rebuilt, and only those tests run, by name. A test that fails on the old code and passes on the new is a **regression test**. If the branch's code doesn't build in the copy, the copy is broken and the run errors. Tests that fail on both are listed as failing for other reasons (the copy has no `.git` and no gitignored files).
6. **Verdict.** The branch passes when some test anywhere is a regression test or some package is tested by compilation; otherwise it fails with "no test fails when this change is undone", listing the changed files. Per package the report shows regression tests (up to five, then a count), test files left out, tests failing for other reasons, packages with no tests, and files not checked on this platform. The JSON gains `fail_to_pass`. The accept path for an intended untested change is rerunning without the flag.

**Decisions:**

### Why the whole change rather than each hunk?

**Because the whole change is what the question is about, and it's one build and two test runs per package.** Single-hunk reverts answer "is every part of this change needed", which refactors, defensive guards and masking hunks all answer "no" for good reasons; gating on that would be noise.

### Why per branch, not per package?

**Because regression tests often live elsewhere.** An integration package's test can be the only one that fails on the old code, and a tested change in one package would hide an untested one beside it if the gate were per package; per branch with a per-package breakdown keeps the gate honest and the report specific.

### Why does a test file that needs the new code get dropped instead of passing the package?

**Because Go builds a package's tests as one unit.** One `export_test.go` exposing a new internal would otherwise mark every test in the package as tested, and referencing any new symbol from any test would pass the gate. Dropping those files and running the rest keeps the runtime check for everything else; "tested by compilation" is left for packages where nothing builds without the new code.

**Risks and Tradeoffs:**
- **Flaky passes.** A regression test that only sometimes fails on the old code would read as untested. The new-run check guards against tests failing for other reasons, not against those.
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
