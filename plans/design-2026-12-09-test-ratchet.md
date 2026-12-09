# Test Ratchet Design Doc

**TL;DR:** `chimera run --diff <ref> --ratchet` also checks that the branch didn't weaken the tests: every mutant the base branch's tests kill must still be killed by the branch's tests. Chimera copies the module to a temporary directory, puts the base's test files and testdata back into the copy, runs the branch's code there against them, and then reports any mutant only the base's tests caught as WEAKENED, naming the base test that used to kill it. Schemata makes whole-package runs cheap enough to do on every push.

**Problem:** A mutation gate on changed lines can be passed by weakening tests elsewhere. An agent stuck on a red check can loosen an assertion, delete a table case, skip a test or regenerate a golden file, and `--diff` never looks at mutants on unchanged lines, so nothing notices. Absolute mutation scores hide it too, since a few lost kills barely move a percentage. Anvil's merge gates rely on agents keeping tests honest without anything checking it.

**Goal:** A branch that changes test files or testdata gets a list of every mutant in those packages that the base's tests killed and the branch's don't, each with the base test that killed it, and the run fails. It also lists the base tests that fail against the branch's code (changed expectations) and the base test files that no longer compile, so a reviewer sees every test the comparison couldn't cover. A branch that changes no tests pays nothing.

**Scope:**
- In: `--ratchet` (needs `--diff`); finding packages whose `_test.go` files or `testdata` the branch changed (added, modified, deleted, renamed); the base copy; one branch run that judges both the `--diff` mutants and the base's kills; WEAKENED in the text and JSON reports; the exit code.
- Out: test helpers in non-test files, including test-only packages such as `internal/testutil`. Their base versions would change the code under test for other packages too. If weakened helpers show up, the copy can take base versions of packages only tests import.
- Out: subtest granularity. A base test that fails against the branch is dropped whole, so a table test with one changed row loses every row's comparison. The report names the test, which is the review signal; skipping single rows with `-test.skip` is the follow-up if it hides real weakening.
- Out: caching the base run across pushes, keyed by base commit and package hash, until run time matters.

**Constraints:**
- The branch's non-test code is byte-identical in the copy, and stable IDs are module-relative, so mutants match one to one between the copy and the working tree.
- The working tree is never written to. The copy holds `git ls-files --cached --others --exclude-standard` (so uncommitted work is included, as in a normal run) and lives in Chimera's temporary directory.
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
    A-->>C: K = KILLED or TIMED OUT, with killing test
    C->>B: --diff mutants plus K
    B-->>C: K mutants LIVED or NOT COVERED are WEAKENED
```

1. **Which packages.** `git diff --merge-base <ref> --name-status` filtered to `*_test.go` and paths under a `testdata` directory. Any status counts, including additions: a new test file's `init` can flip a package variable for every test. A package is in P when one of its directories' test files or its `testdata` changed and it had tests at the base.
2. **Base copy.** Copy the module's files into `<tmp>/base`. For every changed path in P, write its content at the merge base (`git show <base>:<path>`), delete paths the branch added, and for renames put the old path back and delete the new one. The copy keeps the module path, so the engine runs there unchanged with `Dir` set to the copy; every `go` call it makes, including triage, the classic engine and package loading, sees the base tests with no overlay plumbing. A self-check fails the ratchet with an error when the copy's `go test -list` for a package lacks a test that only the base defines, so a broken copy can't pass silently.
3. **Base run.** In the copy: every mutant in P (no line filter), `SkipFailingTests`, `NoCache`, no `--verify` or `--overhead`. When a package's tests don't compile, the files named in the compile errors get their branch versions back and the build is retried, up to five rounds; those files are listed as not compared. Each base test dropped for failing is listed by name. K is every KILLED or TIMED OUT mutant, with its killing test.
4. **Branch run.** The normal run in the working tree, with the stable IDs in K added to the `--diff` line filter, so one build and one trace cover both. A mutant in K that comes out LIVED or NOT COVERED is WEAKENED: "killed on the base by TestFoo; the branch's tests don't catch it", with its RIPR gap and hint from the branch run.
5. **Report and exit.** WEAKENED mutants are listed with the others that need attention and fail the run like LIVED. Below them, the report lists base tests that fail against the branch and base test files that don't compile against it, which don't fail the run: both are normal when behaviour or APIs change, and failing on them would leave a gate with no way to pass. `--no-fail` remains the accept path for an intended weakening. The JSON mutant gains `killed_on_base_by`, and the summary gains `ratchet` with packages compared, tests dropped, files not compared and the base run's time.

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
- **False WEAKENED.** A test moved to another package looks like a lost kill, and a flaky base kill could too. Each WEAKENED mutant is re-judged once in the copy before it's reported, which is cheap because there are few.
- **Table tests with a changed row** hide the other rows from the comparison (Scope).

**Success Criteria:**
- [ ] Attack fixtures, each a branch of a fixture module whose base kills a mutant: a deleted assertion, a deleted table row, an added `t.Skip`, a deleted test file, a test file given a build tag that excludes it, and regenerated testdata. Each reports the mutant WEAKENED, naming the base test, and exits 1.
- [ ] A fixture branch with no test or testdata changes runs no base copy.
- [ ] A fixture branch whose modified base test fails against the branch lists that test as dropped and still compares the rest; one whose base test file doesn't compile lists the file as not compared and still compares the package's other test files.
- [ ] A test of the self-check: a copy missing a base-only test fails the ratchet with an error.
- [ ] On the Anvil test-changing commits in anvil#218 and anvil#220, WEAKENED reports are counted and each is checked by hand against the commit; honest commits give none, and any that appear are explained in the build note.
- [ ] `--ratchet` on an Anvil commit that changed `internal/agent` tests adds at most 5 minutes on the Mac.

**Context Files:**
- `internal/engine/engine.go`: `Config`, `Run`; the stable-ID filter joins `findSites`.
- `internal/mutation/find.go`: stable IDs are assigned before the line filter, so the filter can admit IDs in K.
- `internal/engine/trace.go`: `triageFailures` and `SkipFailingTests`, which the base run relies on.
- `internal/diff/diff.go`: the git plumbing to extend with name-status and base contents.
- `cmd/chimera/main.go`: the flag and the two-run driver.
- `internal/report/report.go`: WEAKENED and the ratchet summary.
