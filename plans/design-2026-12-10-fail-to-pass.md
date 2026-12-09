# Fail-to-Pass Check Design Doc

**TL;DR:** `chimera run --diff <ref> --fail-to-pass` asks the question SWE-bench asks of every fix: do the branch's tests fail on the code from before the change? Chimera copies the module, puts the merge base's non-test code back into the copy while keeping the branch's tests, and runs each changed package's suite there. A package whose tests all still pass gets reported as "no test fails when this change is undone", and the run fails. It reuses the ratchet's copy machinery, with the roles of test and non-test files swapped.

**Problem:** Mutation testing on changed lines checks that the tests notice small edits to the new code; it doesn't check that the change itself is tested. A fix that adds a call, changes a literal or adds a statement can have no test of its own while every operator around it is killed. Agents in particular write the fix and the tests together, and a test written against the fixed code often passes on the broken code too.

**Goal:** For each package whose non-test code the branch changed, the report says which of the branch's tests fail on the old code (the change's regression tests) or that none does, and a run with none fails. A branch whose tests need its new code to compile counts as tested.

**Scope:**
- In: `--fail-to-pass` (needs `--diff`); packages whose non-test `.go` files changed; a copy with the merge base's non-test files restored and the branch's test files and testdata kept; building and running each package's tests there; the report, JSON and exit code.
- Out: per-hunk reverts. An earlier draft undid each `-U0` hunk on its own as a mutant. Review found that this produces mixed old-and-new files that never existed, that hunks which guard each other mask each other, and that git's hunk boundaries split statements. Per-hunk attribution ("which part of the change no test needs") is a possible follow-up that would report, not gate.
- Out: refactor branches. Their tests are meant to pass on the old code, so the flag is for fix and feature branches, chosen by whoever runs it.

**Constraints:**
- The working tree is never written to; the copy lives beside the ratchet's under the user cache directory, with its own lock, and builds go through the cache program like every other go command.
- A run without `--fail-to-pass` is unchanged. With `--ratchet` too, both copies are made, one after the other.

**Design:**

```mermaid
sequenceDiagram
    participant C as chimera run --fail-to-pass
    participant G as git
    participant X as copy (old code, branch tests)
    C->>G: non-test .go files changed since merge-base
    G-->>C: packages P, base contents
    C->>X: restore base non-test files in P (delete added, restore deleted)
    C->>X: go test -c, then run each package's suite
    X-->>C: per package: doesn't compile / some tests fail / all pass
```

1. **Packages.** The changed non-test `.go` files (any status) from the same name-status diff the ratchet uses, grouped by directory, matching the run's patterns.
2. **Copy.** The ratchet's copy, with the roles swapped: changed non-test files get their merge-base content, files the branch added are deleted, deleted ones come back; test files and testdata stay as on the branch. The ratchet's path checks apply (no writes through symlinks, the toplevel only).
3. **Build.** `go test -c` per package in P. A build that fails because a test file uses something only the new code has (an error located in a `_test.go` file) means the tests need the change: **tested, by compilation**. A failure in a non-test file means the old code doesn't build against something else the branch changed (another package's API); that package is reported as **not checked**, with the error.
4. **Run.** Each built package's whole suite runs once, then the failing tests once more alone to rule out flakes. Tests that fail both times are the change's **regression tests**: **tested**. If none fails, the package is **untested by its own tests**, reported with the changed files and failing the run.
5. **Report.** A section per package with its verdict, the regression tests (up to five, then a count), or the build error. The JSON gains `fail_to_pass` with the same per package. The accept path for an intended untested change (a refactor slipped into a fix branch) is rerunning without the flag.

**Decisions:**

### Why the whole change rather than each hunk?

**Because the whole change is what the question is about, and it's one build and one suite run per package.** Single-hunk reverts answer "is every part of this change needed", which refactors, defensive guards and masking hunks all answer "no" for good reasons; gating on that would be noise. "Do the new tests fail on the old code" has one honest answer per package.

### Why does a test that needs the new code to compile count as tested?

**Because it can't pass on the old code.** A test of a new function or field fails to build there, which is the strongest form of failing; the failure is in the test file, which separates it from the old code simply not building.

**Risks and Tradeoffs:**
- **Cross-package changes.** A branch that changes an API in one package and its caller in another can make the old code of one fail to build against the other's new code, leaving it not checked. If that's common on Anvil, the follow-up restores every changed package's base code together.
- **Flaky passes.** A regression test that only fails sometimes on the old code would read as untested. The rerun only guards against flaky failures, not flaky passes.

**Success Criteria:**
- [ ] Fixtures (git history built in the test): a bug fixed with a regression test reports that test and passes; the same fix without the test fails with "no test fails when this change is undone"; a new function with a test of it is tested by compilation; a change whose old code doesn't build against another changed package is not checked, with the error; a refactor fails, as documented.
- [ ] On Anvil, run at the head of three #218 or #220 commits that added tests for a fix, and on c2a021509 (which removed dead checks): each verdict is checked by hand.
- [ ] `--fail-to-pass` adds under a minute to a `--diff` run of `internal/agent` on the Mac.

**Context Files:**
- `internal/ratchet/ratchet.go`, `copy.go`, `checks.go`, `lock.go`: the copy, restore, lock and checks to reuse.
- `internal/diff/branch.go`: the changed files.
- `cmd/chimera/main.go`: the flag.
- `internal/report/report.go`: the section and JSON.
