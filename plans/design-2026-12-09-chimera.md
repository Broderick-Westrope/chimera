# Chimera Design Doc

**TL;DR:** Chimera is a Go mutation tester that compiles every mutant of a package into one test binary and switches them on one at a time at runtime, so a mutant costs a test run instead of a compile, a link and a test run. The same switches tell it exactly which tests reach each mutant, so each mutant runs only those tests. The bet is that this takes Anvil's slowest mutation run from 11 CI jobs of 7-17 minutes to a few minutes on a laptop.

**Problem:** Go mutation testing is slow because every tool rebuilds the test binary for every mutant. gremlins v0.6.0, which Anvil's CI uses, also runs `go vet` and the package's whole suite per mutant: about 18 s per mutant locally on `internal/agent`, 30 s on a 4-vCPU CI runner. A 5,400-line PR touching `internal/agent` produced about 1,100 mutants, timed out a 60-minute job, and forced file-level sharding (anvil#219). gremlins v0.8.0's `--test-selection` cuts the test part, but measured on the same diff a mutant still costs about 4 s, 2.7 s of it compile and link, and the 16% of changed lines reached by more than 100 tests fall back to the whole suite. Agents fix survivors in rounds, so each round is a push and a 15-35 minute wait (tooling `notes.md` § T70 and § T57 have the measurements).

**Goal:** A developer or agent runs `chimera run --diff origin/main ./...` before pushing and gets a verdict on every mutant on the changed lines within a few minutes for a large PR, with verdicts that agree with a rebuild-per-mutant run of the same mutants. CI runs the same command as one job.

**Scope:**
- In (this build, M1): loading packages, gremlins' eleven operators with the same token-replacement meaning, the schemata rewrite, compile validation with per-site fallback, per-test reach tracing, selected-test execution with timeouts, a classic rebuild-per-mutant engine used for fallback and for a `--verify` differential check, text and JSON reports, `--diff` scoping, GitHub annotations, and an exit code for CI.
- Out, next (M2): mutants reached by other packages' tests, a killer memo so a re-run tries the previous killing test first, single-mutant rerun by stable ID, sharding. Each needs M1's numbers first to know it's worth it.
- Out, later (M3): new operators (statement removal, return zero values, forcing conditions true or false), which the speed makes affordable, and anything LLM-based such as equivalent-mutant triage. Chimera stays deterministic.
- Out: replacing Anvil's CI script in this build. That's a separate change once Chimera's verdicts are trusted.

**Constraints:**
- Chimera must be built with a Go toolchain at least as new as the target module's, because it type-checks the target with its own `go/types`. Its `go.mod` says `go 1.27.4`, matching Anvil, and the default `GOTOOLCHAIN=auto` fetches it.
- Mutants are compiled by the target's own `go` command through `-overlay`. The working tree is never written to, so an interrupted run leaves nothing behind.
- Line numbers in rewritten files match the originals, so test failure output and `runtime.Caller` stay correct. Columns may shift.
- Only files in the current platform's build are mutated, as with gremlins.
- No third-party runtime dependencies beyond `golang.org/x/tools`.

**Design:**

```mermaid
flowchart LR
    A[Load packages<br/>go/packages + types] --> B[Find sites<br/>operators on changed lines]
    B --> C[Rewrite<br/>schemata overlay per package]
    C --> D[Compile<br/>go test -c -overlay -gcflags=-e]
    D -->|errors on a site| C
    D --> E[Trace<br/>each test alone,<br/>record mutants reached]
    E --> F[Execute<br/>one process per mutant,<br/>CHIMERA_MUTANT=id,<br/>-test.run reaching tests]
    C -.->|sites the rewrite can't express| G[Classic engine<br/>overlay rebuild per mutant]
    F --> H[Report<br/>text, JSON, annotations]
    G --> H
```

1. **Load.** `go/packages` loads the requested patterns with syntax and types. With `--diff <ref>`, `git diff --merge-base <ref> -U0` gives the added lines per file and only sites on those lines are kept. `_test.go` files are never mutated.
2. **Find sites.** A site is an AST node an operator applies to; one site can carry several mutants (`<` has a boundary mutant `<=` and a negation mutant `>=`). Each mutant gets a run-local integer ID and a stable ID made of the file, the enclosing function, the operator and its ordinal within that function, so the stable ID survives edits elsewhere in the file. Constant expressions (`types.Info` has a value for them) are skipped and reported as such, since a mutated constant is no longer constant and Go coverage could never reach them anyway.
3. **Rewrite.** Each mutated file gets an overlay copy in which every site keeps the original behaviour unless its mutant is switched on. The package gets one extra overlay file holding a tiny runtime: an `on(id)` check against a package variable read from `CHIMERA_MUTANT` at init, and a trace hook. The forms, chosen so each operand is evaluated exactly as often as in the original:
   - Boolean results (comparisons, `&&`, `||`) duplicate the expression, guarded: `(on(7) && (a <= b) || on(8) && (a >= b) || off(7, 8) && (a < b))`. Exactly one branch is evaluated, so side effects and short-circuiting are unchanged.
   - Arithmetic and bitwise operators call generic helpers that receive each operand once: `arith(a, b, opAdd, 12)` returns `a - b` when mutant 12 is on and `a + b` otherwise. Operand types are inferred; where an untyped constant takes its type from context (`int64(1) << n` written as `1 << n`), the helper gets an explicit type argument, and the site is skipped if that type can't be named from the file.
   - Statements (`x++`, `x += y`, `break`, `continue`) become `if on(id) { x-- } else { x++ }` on the same line. Inside a `for` post statement, where an `if` isn't allowed, `i++` becomes `i = incdec(i, 3)` when `i` is a plain identifier or field, and is skipped otherwise.
   - Nested sites compose: the rewrite of `a + b*c` puts the rewritten `b*c` inside the helper call for `+`.
4. **Compile.** `go test -c -vet=off -overlay <json> -gcflags=-e` builds one test binary per package. Compiler errors are mapped back to sites by their rewritten span; those sites are removed from the schemata and handed to the classic engine, and the package is rebuilt. A second failure aborts the package with the compiler output.
5. **Trace.** The binary lists its tests (`-test.list`), then runs each top-level test, example and fuzz seed corpus alone with `CHIMERA_TRACE=<file>`, `--workers` at a time. The runtime appends a mutant ID to the trace file the first time that process reaches it, so the record survives `os.Exit` and panics. This gives, per mutant, the tests that reach it, and per test, its duration under the same load the mutants will see. A test that fails here (with no mutant on) fails the run, since a verdict against a broken baseline means nothing; `--skip-failing-tests` downgrades that to a warning and drops the test.
6. **Execute.** Each mutant with at least one reaching test runs as `pkg.test -test.run '^(A|B)$' -test.failfast -test.paniconexit0 -test.count=1` with `CHIMERA_MUTANT=id`, in the package directory. Exit 0 is LIVED; a test failure or panic is KILLED; exceeding `--timeout-coefficient` (default 5) times the reaching tests' summed durations plus 2 s is TIMED OUT, which counts as killed but is reported separately. Mutants no test reaches are NOT COVERED without running anything.
7. **Classic engine.** Writes a plainly mutated copy of the file (just the token replaced) to an overlay and runs `go test -vet=off -run <reaching tests> -failfast`. It runs the sites the rewrite couldn't express, and with `--verify N` it re-runs a random N of the schemata mutants and fails the run if any verdict differs. That check is the main guard against the rewrite changing meaning.
8. **Report.** Text summary by package and status, survivors listed with the original and mutated line; `--json <file>` with every mutant (stable ID, position, operator, original and mutated source, status, tests reached, killing test, duration); `--github` prints `::error` annotations for survivors. Exit code 1 when any mutant LIVED or is NOT COVERED, unless `--no-fail`.

**Decisions:**

### How are mutants switched on without rebuilding?

**Mutant schemata: every mutant compiled in, guarded by a runtime check on an environment variable.** This is the technique from Untch, Offutt and Harrold's 1993 "Mutation analysis using mutant schemata", used today by Stryker and Mull. A build takes about 2.7 s locally for `internal/agent` and happens once per package instead of once per mutant.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| Rebuild per mutant (gremlins, gomutants) | Simple and obviously faithful | Compile and link per mutant is now the floor, about 2.7 s locally | Kept as the fallback and the oracle |
| Schemata, one binary | One build per package; mutants cost a test run | Rewrite must preserve meaning exactly; inactive guards add a little overhead | **Yes** |
| Patch the binary or use a debugger to flip operators | No rewrite | Inlining and SSA make operators unrecognisable in machine code | No |

### How does Chimera know which tests to run?

**The schemata guards record which mutants each test reaches.** Go's coverage works at block level and can't see constant declarations or switch case expressions, which is why Anvil keeps `scripts/mutation-const` to set those aside. The guard is the mutant itself, so reach is exact per mutant, including switch cases, and costs nothing extra to build. gremlins builds a separate coverage-instrumented binary for the same purpose.

### What does a mutant mean?

**The same as gremlins: replacing one operator token, with the same eleven operators.** This keeps verdicts comparable with the tool Anvil uses today, so the switch can be judged on agreement, and it gives the classic engine a trivial definition to check the schemata against. New operators wait for M3.

### Process per mutant, or many mutants per process?

**One process per mutant.** Go has no fork, and package state (caches, `sync.Once`, globals) left over from one mutant could change the next one's verdict. Starting the `internal/agent` test binary and running one test takes a median of 0.115 s locally, so process start isn't worth engineering around.

### Why a new tool rather than a gremlins executor mode?

**A new tool first, offered upstream if the numbers hold.** The rewrite, the trace and the executor are one design that touches gremlins' mutation model, coverage and engine at once, and proving the approach is faster on its own. Keeping the operator meaning identical keeps an upstream port possible.

**Risks and Tradeoffs:**
- **The rewrite could change behaviour when no mutant is on.** The baseline trace runs every test against the rewritten binary, so a change that breaks a test shows up before any verdict; `--verify` catches subtler differences. If `--verify` disagreements show up on real code, the schemata forms are wrong and need fixing before anything else.
- **Inactive guards slow tests down.** Each guard is a load and compare; helpers should inline. If the rewritten suite runs more than 1.5 times slower than the original, that's the signal to optimise the guard.
- **Some sites can't be expressed.** Named boolean types, unnameable contextual types and generic code may fail to compile in the rewrite. They fall back to the classic engine, so they cost time rather than verdicts. If more than about 10% of sites fall back on Anvil, the forms need work.
- **Per-test tracing costs a process per test.** 760 tests took 20 s locally with 8 at a time. Packages with slow per-test setup will pay more; M2's killer memo and a cached trace keyed by binary build ID would cut repeat runs.
- **Test interdependence.** A test that only passes after another test (shared state in `TestMain` or globals) fails when run alone in the trace and stops the run, which surfaces it instead of producing wrong verdicts.

**Success Criteria:**
- [ ] On Anvil's `feat/chief-and-leads` branch, `chimera run --diff origin/main ./internal/agent` finishes in under 5 minutes on Brodie's Mac and reports every mutant on the changed lines.
- [ ] `--verify 200` on that run reports zero verdict differences between the schemata and classic engines.
- [ ] On that run, at most 10% of sites fall back to the classic engine, and the rewritten suite with no mutant on runs within 1.5 times the original suite's time.
- [ ] A mutant in a `switch` case expression is reached and judged, not reported NOT COVERED.
- [ ] Interrupting a run (Ctrl-C) leaves `git status` clean in the target module.
- [ ] Chimera's own tests cover each operator's rewrite against a fixture module, including the classic engine agreeing with the schemata engine on every fixture mutant.
- [ ] `--json` output lists stable IDs that stay the same after an unrelated function is added above the mutated one.

**Context Files:**
- `~/dev/helse/anvil/scripts/mutation-check.sh`: the current CI flow Chimera should be able to replace, including the survivor report format agents read.
- `~/dev/helse/anvil/scripts/mutation-const/`: the coverage blind spots the trace removes.
- `~/dev/helse/anvil/.gremlins.yaml`: the operator set to match.
- gremlins `internal/engine/executor.go` and `internal/coverage/testmap.go` (https://github.com/go-gremlins/gremlins): the rebuild-per-mutant executor and per-test coverage map this replaces.
- `~/dev/topics/tooling/notes.md` § T70: the measurements this design rests on.
