# Test Ratchet Design Doc

**TL;DR:** `chimera run --diff <ref> --ratchet` also checks that the branch didn't weaken the tests: every mutant the base branch's tests kill must still be killed by the branch's tests. Chimera copies the module to a temporary directory, puts the base's test files and testdata back into the copy, runs the branch's code there against them, and then reports any mutant only the base's tests caught as WEAKENED, naming the base test that used to kill it. Schemata makes whole-package runs cheap enough to do on every push.

**Problem:** A mutation gate on changed lines can be passed by weakening tests elsewhere. An agent stuck on a red check can loosen an assertion, delete a table case, skip a test or regenerate a golden file, and `--diff` never looks at mutants on unchanged lines, so nothing notices. Absolute mutation scores hide it too, since a few lost kills barely move a percentage. Anvil's merge gates rely on agents keeping tests honest without anything checking it.

**Goal:** A branch that changes test files or testdata gets a list of every mutant in those packages that the base's tests killed and the branch's don't, each with the base test that killed it, and the run fails. It also lists the base tests that fail against the branch's code (changed expectations) and the base test files that no longer compile, so a reviewer sees every test the comparison couldn't cover. A branch that changes no tests pays nothing.

**Scope:**
- In: `--ratchet` (needs `--diff`); finding packages whose `_test.go` files or `testdata` the branch changed (added, modified, deleted, renamed); the base copy; one branch run that judges both the `--diff` mutants and the base's kills; WEAKENED in the text and JSON reports; the exit code.
- Out: test helpers in non-test files, including test-only packages such as `internal/testutil`. Their base versions would change the code under test for other packages too. If weakened helpers show up, the copy can take base versions of packages only tests import.
- Out: subtest granularity. A base test that fails against the branch is dropped whole, so a table test with one changed row loses every row's comparison. The report names the test, which is the review signal; skipping single rows with `-test.skip` is the follow-up if it hides real weakening.
- Out: golden files regenerated because the code's output changed. The base golden then fails against the branch, so its test is listed as dropped, not compared. The ratchet catches a golden made weaker while the base golden still passes (truncated, loosened), not a regenerated one.
- Out: caching the base run across pushes, keyed by base commit and package hash, until run time matters.

**Constraints:**
- The branch's non-test code is byte-identical in the copy, and stable IDs are module-relative, so mutants match one to one between the copy and the working tree.
- The working tree is never written to. The copy is of the git toplevel, keeping its layout and symlinks so `replace ../x` directives resolve, from `git ls-files --cached --others --exclude-standard` minus files missing from the working tree, so uncommitted work is included as in a normal run. It lives at a stable path under the user cache directory (the temporary directory when there is none), keyed by module, and is resynced each run, so the build cache (which keys packages on their directory) stays warm across pushes. An exclusive lock on the copy's directory is held from syncing the copy until the base run returns, so a second run on the same module waits rather than rewriting the copy under the first; copies whose module directory is gone are pruned at the start of every run. When the plan has packages to compare and `go env GOWORK` names a file outside the toplevel, or a `replace` directive points outside it, the ratchet refuses with an error.
- The base run gets the same `Tags`, `Operators` and `TimeoutCoefficient` as the branch run, since a different operator set changes the stable IDs, and the two runs are sequential so neither starves the other into timeouts.
- A normal run without `--ratchet` behaves exactly as today.

**Design:**

```mermaid
sequenceDiagram
    participant C as chimera run --ratchet
    participant G as git
    participant A as engine in base copy
    participant B as engine in working tree
    C->>G: test files and testdata changed since merge-base
    G-->>C: packages P
    C->>C: copy module, restore base tests and testdata in P
    C->>A: all mutants in P, skip failing tests, no cache, no verify
    A-->>C: K = KILLED, with killing test
    C->>B: --diff mutants plus K, each with its killing test to confirm
    B-->>C: K mutants still LIVED or NOT COVERED are WEAKENED
```

1. **Which packages.** `git diff --merge-base <ref> --name-status` filtered to `*_test.go` and paths under a `testdata` directory, plus untracked files matching the same, which count as added. Any status counts, including additions: a new test file's `init` can flip a package variable for every test. A package is in P when its test files or its `testdata` changed, it had tests at the base, and it matches the run's patterns. Every changed testdata path is restored in the copy; one that maps to no package in P (a shared `testdata` read through `../..`) is a warning.
2. **Base copy.** Copy the module's files into `<tmp>/base`. For every changed path in P, write its content at the merge base (`git show <base>:<path>`), delete paths the branch added, and for renames put the old path back and delete the new one. The copy keeps the module path, so the engine runs there unchanged with `Dir` set to the copy; every `go` call it makes, including triage, the classic engine and package loading, sees the base tests with no overlay plumbing.
3. **Base run.** In the copy: every mutant in P (no line filter), judged with `Config.JudgeTests` set to the changed tests, the Test, Fuzz and Example functions the modified, deleted or renamed base test files declare, so only the mutants they reach are judged, by them alone. A kill by an unchanged test still happens on the branch, whose code is the same, so only these kills can be lost. A package whose testdata changed, or whose changed test files declare `TestMain`, `init` or anything but tests in either version, has every test judged, since those can change what an unchanged test does. Also `SkipFailingTests`, `NoCache`, no `--verify` or `--overhead`. When a package's tests don't compile, the build is repeated with `-gcflags=-e` so every error shows, the restored test files it names get their branch versions back (or are deleted when the branch has none), and the build is retried, up to five rounds of give-backs each followed by a rebuild; those files are listed as not compared, and a package whose test files still don't compile is listed as not compared whole. A build that fails without naming a file, or in a non-test file or one outside the copy, means the copy itself is broken, and the ratchet fails with an error. Each base test dropped for failing is listed by name. K is every KILLED mutant, with its killing test, which is a changed test wherever the package was restricted. TIMED OUT mutants are left out, since a timeout on a loaded machine is too weak a signal to accuse the branch, and so are kills by the classic engine, since judging each again on the branch rebuilds the package and runs its whole suite; a warning lists each kind.
4. **Checks.** A copy that silently differs from what was intended would give no WEAKENED and a pass, so before trusting K the ratchet checks, and fails with an error otherwise: every restored path matches `git show <base>:<path>` byte for byte (except files the restore loop returned to the branch), every non-test `.go` file of each package in P is byte-identical to the working tree, the base binary's test list contains every test declared in the compared base files minus those dropped, and every stable ID in K exists in the branch run's sites.
5. **Branch run.** The normal run in the working tree, with the stable IDs in K passed as `Config.IncludeIDs`, which `Find` admits on lines the `--diff` filter leaves out and marks `IncludedOnly`, so one build and one trace cover both. `Config.ConfirmedBy` maps each to the base test that killed it: when a K mutant survives the branch's staged run, that test runs alone against it, and a confirmed failure there kills it, so a kill that depends on test order isn't called lost. A mutant in K still LIVED or NOT COVERED after that is WEAKENED: "killed on the base by TestFoo; the branch's tests don't catch it", with its RIPR gap and hint from the branch run. The report then drops the `IncludedOnly` mutants that are KILLED, the base's kills that still hold, and keeps everything else, including K mutants that end TIMED OUT or FLAKY on the branch.
6. **Report and exit.** WEAKENED mutants are listed under one header per base test that killed them, which says when that test's file is unchanged on the branch (the weakening is then in shared test code: helpers, `TestMain` or testdata), count as survivors in efficacy and the gap counts, and fail the run like LIVED. Below them, the report lists base tests that fail against the branch and base test files that don't compile against it, which don't fail the run: both are normal when behaviour or APIs change, and failing on them would leave a gate with no way to pass. The accept path for an intended weakening is rerunning without `--ratchet`, which keeps the normal `--diff` gate; `--no-fail` would drop that too. The JSON mutant gains `killed_on_base_by`, and the summary gains `ratchet` with packages compared, tests dropped, files not compared and the base run's time.

**Decisions:**

### How are the base's tests run against the branch's code?

**In a temporary copy of the module with base test files and testdata restored.** The first draft overlaid base test files with `-overlay`; review found that triage, the classic engine and `--verify` each make their own `go` calls, that an empty overlay entry is a compile error, that a mis-spelled overlay key (`/var` against `/private/var`) is silently ignored, and that `-overlay` can't reach testdata read at run time. A copy fixes all four at the cost of copying the module once per run.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| Temporary module copy with base tests and testdata | Every `go` call sees the base; testdata works; same mutant IDs | Copies the module (Anvil is small enough to copy in seconds) | **Yes** |
| Overlay base test files onto the branch | No copy | Every `go` call needs the overlay; silent key mismatches; no testdata | No |
| Run Chimera at the merge base and compare | Base tests always compile | Different code, so mutants don't line up | No |

### Why all mutants in the package, not only changed lines?

**Because weakening shows on unchanged code.** A loosened assertion stops killing mutants in code the branch never touched, which is exactly what `--diff` can't see.

### Why do dropped tests and uncompiled files warn rather than fail?

**Because they are what legitimate behaviour and API changes look like.** A renamed function breaks the base's tests of it, and a changed result breaks the base's assertion on it; failing the run there would make every refactor red with no fix available. Listing them by name puts the decision in front of a reviewer, and WEAKENED still catches weakening in every test that does compile and pass.

**Risks and Tradeoffs:**
- **Slow on big packages.** A whole-package base run of `internal/agent` is about 3,000 mutants. Measure `chimera run ./internal/agent` without `--diff` before building; if the ratchet adds more than 5 minutes on the Mac, cache the base run by base commit.
- **False WEAKENED.** A test moved to another package looks like a lost kill; it shows as WEAKENED for a reviewer to accept. A flaky base kill is already guarded, since the engine confirms every kill by rerunning the killing test alone.
- **Table tests with a changed row** hide the other rows from the comparison (Scope).

**Success Criteria:**
- [ ] Attack fixtures, each a branch of a fixture module whose base kills a mutant: a deleted assertion, a deleted table row, an added `t.Skip`, a deleted test file, a test file given a build tag that excludes it, and a golden file truncated while the base golden still passes. Each reports the mutant WEAKENED, naming the base test, and exits 1.
- [ ] A fixture branch with no test or testdata changes runs no base copy.
- [ ] A fixture branch whose modified base test fails against the branch lists that test as dropped and still compares the rest; one whose base test file doesn't compile lists the file as not compared and still compares the package's other test files.
- [ ] A test of the checks: a copy whose restored file doesn't match the base, or whose non-test code differs, fails the ratchet with an error.
- [ ] On the Anvil test-changing commits in anvil#218 and anvil#220, WEAKENED reports are counted and each is checked by hand against the commit; honest commits give none, and any that appear are explained in the build note.
- [ ] `--ratchet` on an Anvil commit that changed `internal/agent` tests adds at most 5 minutes on the Mac.

**Context Files:**
- `internal/engine/engine.go`: `Config`, `Run`; the stable-ID filter joins `findSites`.
- `internal/mutation/find.go`: stable IDs are assigned before the line filter, so the filter can admit IDs in K.
- `internal/engine/trace.go`: `triageFailures` and `SkipFailingTests`, which the base run relies on.
- `internal/diff/diff.go`: the git plumbing to extend with name-status and base contents.
- `cmd/chimera/main.go`: the flag and the two-run driver.
- `internal/report/report.go`: WEAKENED and the ratchet summary.
