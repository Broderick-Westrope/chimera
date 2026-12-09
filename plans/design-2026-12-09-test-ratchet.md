# Test Ratchet Design Doc

**TL;DR:** `chimera run --diff <ref> --ratchet` also checks that the branch didn't weaken the tests: every mutant the base branch's tests kill must still be killed by the branch's tests. Chimera runs the branch's code twice, once against the base's test files (through `-overlay`) and once against the branch's, and reports any mutant only the base's tests caught as WEAKENED, naming the base test that used to kill it. Schemata makes the two whole-package runs cheap enough to do on every push.

**Problem:** A mutation gate on changed lines can be passed by weakening tests elsewhere. An agent stuck on a red check can loosen an assertion, delete a table case or remove a test, and `--diff` never looks at mutants on unchanged lines, so nothing notices. Absolute mutation scores hide it too, since a few lost kills barely move a percentage. Anvil's merge gates rely on agents keeping tests honest without anything checking it.

**Goal:** A branch that changes or deletes test files gets a list of every mutant in those packages that the base's tests killed and the branch's don't, each with the base test that killed it, and the run fails. A branch that only adds tests, or changes none, pays nothing.

**Scope:**
- In: `--ratchet` (needs `--diff`); finding packages whose test files the branch modified or deleted; building those packages against the base's test files; a WEAKENED status in the text and JSON reports; the exit code.
- Out: weakening through non-test code (a test helper in a non-test file, testdata files, build tags). Those change behaviour as well as tests, so the ratchet can't tell weakening from a real change. Testdata is the most likely gap; add it when it's seen.
- Out: packages whose base tests don't compile against the branch's code. They're reported as skipped, not compared.
- Out: caching the base run across pushes. The base tests only change when the base does, so a cache keyed by base commit and package hash is a natural follow-up once run time matters.

**Constraints:**
- The branch's code is the same in both runs, so stable IDs (which depend only on non-test source) match one to one between them.
- The working tree is never written to. Base test files go in through the same `-overlay` the rewrite uses; files the branch added are hidden from the base run with an empty overlay entry, which `go` treats as deleted.
- A normal `--diff` run without `--ratchet` behaves exactly as today.

**Design:**

```mermaid
sequenceDiagram
    participant C as chimera run --ratchet
    participant G as git
    participant A as engine (base tests)
    participant B as engine (branch tests)
    C->>G: test files modified or deleted since merge-base
    G-->>C: packages P, base contents
    C->>A: all mutants in P, base test overlay, skip failing tests
    A-->>C: K = mutants KILLED or TIMED OUT, with killing test
    C->>B: only mutants in K, branch tests
    B-->>C: LIVED or NOT COVERED in K means WEAKENED
```

1. **Which packages.** `git diff --merge-base <ref> --name-status -- '*_test.go'` lists test files. Only modified (`M`), deleted (`D`) and renamed (`R`) files can weaken; a package whose test files were only added is skipped. The packages are the directories of those files that are among the run's patterns.
2. **Base run.** The engine gets a test overlay: each modified or deleted test file maps to its content at the merge base (`git show <base>:<path>`), and each test file the branch added maps to empty. It runs every mutant in those packages (no `--diff` line filter) with `SkipFailingTests`, since base tests that check behaviour the branch deliberately changed will fail against the new code; each dropped test is a warning naming it. A package whose base tests don't compile against the branch is skipped with a warning. The killed set K is every KILLED or TIMED OUT mutant, with its killing test.
3. **Branch run.** The engine runs only the mutants in K (a stable-ID filter) with the branch's own test files. Any mutant there that is LIVED or NOT COVERED is WEAKENED. Its report entry names the base test that killed it ("killed on the base by TestFoo; the branch's tests don't catch it"), and its RIPR gap and hint come from the branch run, so the agent sees both what was lost and what's missing now.
4. **Report.** WEAKENED mutants are listed with the other mutants that need attention and fail the run like LIVED. The summary gives the packages compared, the packages skipped and why, and the two runs' times. The JSON mutant gains `killed_on_base_by`.

**Decisions:**

### How are the base's tests run against the branch's code?

**Through the build overlay, with the branch's code unchanged.** Checking out the base would change the code too and make stable IDs incomparable; the overlay keeps the code fixed so the only variable is the tests.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| Overlay base test files onto the branch | Same code, same mutant IDs; no checkout | Base tests may not compile or may fail on new behaviour | **Yes** |
| Run Chimera at the merge base and compare | Base tests always compile | Different code, so mutants don't line up | No |
| Compare per-test pass/fail only (no mutants) | Cheap | Misses weakened assertions that still pass | No |

### Why all mutants in the package, not only changed lines?

**Because weakening shows on unchanged code.** A loosened assertion stops killing mutants in code the branch never touched, which is exactly what `--diff` can't see. Schemata judges a killed mutant in about a tenth of a second, so a whole package is minutes, not hours.

### Why skip base tests that fail rather than stop?

**Because a branch that changes behaviour legitimately breaks the old tests of that behaviour.** Their kills can't be compared, and the warning names them so a reviewer can check the change was intended.

**Risks and Tradeoffs:**
- **Slow on big packages.** Two whole-package runs of `internal/agent` (about 3,000 mutants). If that's over 5 minutes on the Mac, the follow-up is caching the base run by base commit.
- **False WEAKENED from flaky kills.** A base kill that was a timeout under load could look lost. Kills are already confirmed by a rerun; TIMED OUT in the base run only counts if it spun, as the engine already decides.
- **Moved tests.** A test moved to a new file is a deletion plus an addition, which is fine: the base run sees the old file, the branch run sees the new one.

**Success Criteria:**
- [ ] A fixture branch that deletes an assertion from a test gets the mutant it used to kill reported as WEAKENED, naming the base test, and the run exits 1.
- [ ] A fixture branch that only adds a test file reports no packages compared and runs no extra build.
- [ ] A fixture branch whose base test fails against the branch's code warns with that test's name and still compares the rest.
- [ ] A fixture branch whose base tests don't compile against the branch skips that package with a warning.
- [ ] On an Anvil commit that changed `internal/agent` tests, `--ratchet` finishes within 5 minutes of the plain `--diff` run on the Mac, and its WEAKENED list is read and explained in the build note.

**Context Files:**
- `internal/engine/engine.go`: `Config`, `Run`, `rebuild`, where the test overlay joins the rewrite overlay.
- `internal/engine/classic.go`: the classic engine's overlay, which must include the test overlay too.
- `internal/diff/diff.go`: the git plumbing to extend with test-file status.
- `cmd/chimera/main.go`: flags and the two-run driver.
- `internal/report/report.go`: WEAKENED in the text and JSON reports.
