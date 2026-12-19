# Chimera Design Doc

**TL;DR:** Chimera is a Go mutation tester that compiles every mutant of a package into one test binary and switches them on one at a time at runtime, so a mutant costs a test run instead of a compile, a link and a test run. The same switches record exactly which tests reach each mutant, and each mutant first runs only the fastest few of those, so the common case (a mutant the first test kills) costs about a tenth of a second. The bet is that this takes Anvil's slowest mutation run from 11 CI jobs of 7-17 minutes to a few minutes on a laptop.

**Problem:** Go mutation testing is slow because every tool rebuilds the test binary for every mutant. gremlins v0.6.0, which Anvil's CI uses, also runs `go vet` and the package's whole suite per mutant: about 18 s per mutant locally on `internal/agent`, 30 s on a 4-vCPU CI runner. A 5,400-line PR touching `internal/agent` produced about 1,100 mutants, timed out a 60-minute job, and forced file-level sharding (anvil#219). gremlins v0.8.0's `--test-selection` cuts the test part, but measured on the same diff a mutant still costs about 4 s, 2.7 s of it compile and link, and the 16% of changed lines reached by more than 100 tests fall back to the whole suite. Agents fix survivors in rounds, so each round is a push and a 15-35 minute wait (tooling `notes.md` § T70 and § T57 have the measurements).

**Goal:** A developer or agent runs `chimera run --diff origin/main ./...` before pushing and gets a verdict on every mutant on the changed lines within a few minutes for a large PR, with verdicts that agree with a rebuild-per-mutant run of the same mutants. Fixing one survivor and re-checking it takes seconds. CI can run the same command as one job.

**Scope:**
- In (this build, M1): loading packages; gremlins' eleven operators with the same token-replacement meaning, IDs and statuses; static viability; the schemata rewrite with an in-process type check and per-site fallback; per-test reach tracing with a baseline check against the original code; staged test execution with kill and timeout confirmation; a classic rebuild-per-mutant engine for fallback and for a stratified `--verify` check; `--mutant <id>` to re-run one mutant; text and JSON reports; `--diff` scoping; an exit code for CI.
- Out, next (M2): mutants reached by other packages' tests (the trace already sees them), a verdict cache and killer memo across runs, sharding, GitHub annotations. Each waits for M1's numbers.
- Out, later (M3): new operators (statement removal, return zero values, forcing conditions true or false), which the speed makes affordable, and anything LLM-based such as equivalent-mutant triage. Chimera stays deterministic.
- Out: replacing Anvil's CI script. That's a separate change once Chimera's verdicts are trusted.

**Constraints:**
- Chimera must be built with a Go toolchain at least as new as the target module's, because it type-checks the target with its own `go/types`. Its `go.mod` says `go 1.27.4`, matching Anvil, and the default `GOTOOLCHAIN=auto` fetches it.
- Mutants are compiled by the target's own `go` command through `-overlay`. The working tree is never written to.
- Line numbers in test output and `runtime.Caller` match the original. Forms add no newlines of their own; where a statement form copies a multi-line operand, a `/*line*/` directive restores the original numbering after the copy. Columns after a rewritten operator shift; nothing Chimera found in Anvil depends on columns.
- Only files in the current platform's build are mutated, as with gremlins. Generated files (`ast.IsGenerated`) are skipped, which is Chimera's choice; Anvil's script excludes its generated files by pattern for the same reason.
- No third-party runtime dependencies beyond `golang.org/x/tools`.
- Tests that start child processes must pass the environment on for the child to see the mutant. A child given a fresh `cmd.Env` runs unmutated code. Anvil's self-exec test (`internal/agent/background_adopt_test.go`) inherits it.

**Design:**

```mermaid
flowchart LR
    A[Load<br/>go/packages + types] --> B[Find sites<br/>viable mutants on changed lines]
    B --> C[Rewrite<br/>schemata overlay]
    C --> D[Type-check in process]
    D -->|errors on a site| C
    D --> E[Compile once per package<br/>go test -c -overlay]
    E --> F[Trace<br/>each test alone,<br/>record mutants reached]
    F --> G[Execute<br/>fastest reaching tests first,<br/>then the rest]
    G --> H[Confirm<br/>kills and timeouts]
    C -.->|sites the rewrite can't express| I[Classic engine<br/>overlay rebuild per mutant]
    H --> J[Report]
    I --> J
```

1. **Load.** `go/packages` loads the requested patterns with syntax and types. With `--diff <ref>`, `git diff --merge-base <ref> -U0` gives the added lines per file, and only sites whose operator is on those lines are kept. `_test.go` files are never mutated.
2. **Find sites.** A site is one operator; it can carry several mutants (`<` has a boundary mutant `<=` and a negation mutant `>=`). A replacement that wouldn't compile (`+` to `-` on strings, `break L` to `continue L` when `L` labels a switch, `x <<= n` to `x = n` when the types differ, `x * 0` to `x / 0` or `x *= 0` to `x /= 0` where the divisor is an integer constant zero; a float divided by a constant zero is legal) is recorded as NOT VIABLE from `go/types` alone and never built. Constant expressions are mutated as gremlins does: the outermost operator of an integer constant expression in a function body goes through the schemata with an explicit type argument (run-time integer arithmetic matches the compiler's when nothing overflows, and an overflow fails the type check), and everything else constant (const declarations, float constants, operators nested inside a constant expression) goes to the classic engine. Each mutant gets a run-local integer ID (from 1) and gremlins' stable ID format, `path:decl:OPERATOR#n`, where `decl` includes the receiver for methods and `n` counts that operator within the declaration. To keep the ordinals identical, Chimera skips what gremlins skips: type-set expressions in constraints and the unlabelled `break` or `continue` that ends a switch or select case at the end of a loop body, where inverting it changes nothing (gremlins `loopctrl.go`).
3. **Rewrite.** Each mutated file gets an overlay copy, and the package gets one extra file holding the runtime: the active mutant ID read from `CHIMERA_MUTANT` in a package-level `var` initializer, a trace hook, and the helpers below. Every runtime identifier starts with `_chimera`, and the rewrite refuses a file that already uses that prefix. Every form evaluates each operand exactly as often as the original and copies no operand text, so nested sites compose without growth:

   | Site | Form |
   |---|---|
   | `a + b`, `a & b` and the other arithmetic and bitwise operators | `_chimeraAdd(12, a, b)`: a generic helper returns `a - b` when mutant 12 is on, else `a + b` |
   | `a << n`, `a >> n` | `_chimeraShl(13, a, n)` with two type parameters; an untyped constant `a` gets an explicit type argument from `go/types`, and the site falls back if that type can't be named in the file |
   | `a < b` and the other ordered comparisons | `_chimeraLss(7, 8, a, b)`: boundary mutant 7 gives `a <= b`, negation mutant 8 gives `a >= b` |
   | `a == b`, `a != b` | `_chimeraNot(9, a == b)`, since `!=` is exactly the negation of `==`, NaN included |
   | `A && B`, `A \|\| B` | `_chimeraNot(10, _chimeraNot(10, A) && _chimeraNot(10, B))`, keeping the original operator in the middle. Off, it is the original. On, `&&` becomes `!(!A && !B)`, which is `A \|\| B` and evaluates `B` only when `A` is false, as `\|\|` does; `\|\|` becomes `!(!A \|\| !B)`, which is `A && B` and evaluates `B` only when `A` is true |
   | `-x` (INVERT_NEGATIVES) | `_chimeraNeg(14, x)` returns `x` when on |
   | `+x` (ARITHMETIC_BASE) | `_chimeraPos(14, x)` returns `-x` when on |
   | `x++`, `x op= y`, `break`, `continue` in a block | `if _chimeraHit1(15) == 1 { x-- } else { x++ }` on the same line; an assignment with two mutants uses a two-way `if`/`else if` |
   | `x++`, `x op= y` where only a simple statement is allowed (for post, `if` or `switch` init) | `x = _chimeraInc(15, x)` when `x` is an identifier or a selector of identifiers; otherwise `x += _chimeraStep[T](15, 1)` (since 19 Dec), with assignments still going to the classic engine |

   `_chimeraNot` is generic over `~bool`, so named boolean types keep their type. Helpers take mutant IDs as plain arguments, never varargs, so they don't allocate.
4. **Type-check, then compile.** The rewritten package is type-checked in process with `go/types`, using the import graph already loaded. A site whose rewrite reports an error is removed from the schemata and sent to the classic engine, and the check repeats; it takes milliseconds. Then `go test -c -vet=off -overlay` builds one test binary per package. A compile error the type checker didn't predict (assembly-backed functions, `//go:linkname`, cgo) is bisected over the package's sites like a baseline failure (step 5); only if that fails does the whole package go to the classic engine, with a warning at the top of the report saying how many mutants that costs.
5. **Trace.** The binary lists its tests (`-test.list`, minus benchmarks), then runs each top-level test, example and fuzz seed corpus alone with `CHIMERA_TRACE=<file>`, `--workers` at a time. The runtime appends a mutant ID to the trace file the first time that process reaches it, which survives `os.Exit` and panics. A test that fails here is re-run from the original source (`go test -run '^Name$'`). If it passes there and fails again in the rewritten binary (so it isn't a flake), the rewrite broke it: the sites that test reached are bisected (rebuild with half of them, about 3 s a round) until the culprits are found, the culprits go to the classic engine, and the test is re-traced. If it fails there too, the run stops unless `--skip-failing-tests`, since verdicts against a failing test mean nothing.
6. **Execute.** A mutant with no reaching test is NOT COVERED without running anything. Otherwise it runs in up to two stages, each `pkg.test -test.run '^(A|B)$' -test.failfast -test.paniconexit0 -test.count=1` in the package directory with `CHIMERA_MUTANT=id`: first the three fastest reaching tests (by traced duration), then the rest if those passed. The run's output must show the selected tests ran; "no tests to run" is an error. Exit 0 after both stages is LIVED. The per-stage timeout is `--timeout-coefficient` (default 5) times the stage's traced durations plus 2 s, and processes run in their own group so a timeout kills test children too.
7. **Confirm.** A failed stage is only trusted as a kill once it repeats and the same tests pass without the mutant. Confirmation doesn't depend on reading which test failed, because many kills (a panic on another goroutine, `os.Exit` in the code under test, a `TestMain` failure) print no `--- FAIL` line; the first one printed is still reported as the killing test when there is one.
   - The stage is re-run with the mutant on. A pass means the first failure was a flake, and the stage counts as passed.
   - If neither failing run reached the mutant (the runtime writes `CHIMERA_REACHED` when the active mutant's guard runs), `-test.failfast` may have stopped before the tests that reach it, so the stage is handled like the interference case below.
   - A second failure is checked against the stage with no mutant on, cached per set of tests since stage-one sets repeat. A pass there makes the mutant KILLED.
   - A failure with no mutant on means the stage's tests interfere. The stage is then split, into chunks of 20 when it's bigger and then single tests, and each part judged the same way: a part that fails twice with the mutant on, reaches it and passes without it makes the mutant KILLED, and all parts passing counts as the stage passing. A single test that fails without ever reaching the mutant makes it FLAKY, and FLAKY fails the run, since nothing judged it.
   - A timed-out process that was spinning (CPU time close to wall time) is TIMED OUT at once; mutants that loop forever are common and retrying them is pure cost. One that was starved (CPU time well under wall time, the T57 load case) goes to a retry queue that runs after the pool drains, at half the workers, with twice the budget. With test processes' `GOMAXPROCS` capped so all workers together use about twice the CPUs, starved timeouts are rare, so the retry stays cheap. A pass there counts as the stage passing, a failure goes through the steps above, and a second timeout makes it TIMED OUT.
8. **Classic engine.** Writes the file with just the operator token replaced to an overlay and runs `go test -count=1 -vet=off -overlay <json> -failfast -run <reaching tests>`, or the whole suite when the site has no trace. It judges the sites the rewrite couldn't express, confirming a kill by repeating it once. (Since 19 Dec, `plans/design-2026-12-19-constant-schemata.md`: fallback sites get probes, and each fallback mutant is built once and judged in stages with the tests its probes saw reach it, running the whole suite only before a LIVED verdict; `--verify` still works as described here.) With `--verify N` it also re-judges a seeded, stratified sample: at least one mutant per operator and per rewrite form, the rest at random up to N, and every NOT COVERED mutant in the sample runs the whole suite, so missing reach shows up too. KILLED and TIMED OUT count as the same verdict, FLAKY mutants aren't sampled, and a disagreement is re-run once on the classic side before it's reported with both verdicts and fails the run.
9. **Report.** A text summary by package and status, with survivors shown as the original and mutated line; `--json <file>` with every mutant (stable ID, position, operator, original and mutated line, status, engine, tests run, killing test, duration). Every run also writes its JSON to the user cache directory, keyed by module, with a hash of each of the package's files. `--mutant <stable ID>` re-runs only that mutant: one build, then a trace of just the tests the last run saw reach it plus any test that's new or whose file changed since, then its stages. That catches the test an agent just wrote and takes a few seconds. If any non-test file of the package changed, or there's no previous run, the cached reach can't be trusted and it traces everything. Exit code 1 when any mutant is LIVED, NOT COVERED or FLAKY, matching `mutation-check.sh` for the first two; TIMED OUT counts as detected, and NOT VIABLE is listed but doesn't fail the run. `--no-fail` always exits 0 after a complete run.

**Decisions:**

### How are mutants switched on without rebuilding?

**Mutant schemata: every mutant compiled in, guarded by a runtime check on an environment variable.** This is the technique from Untch, Offutt and Harrold's 1993 "Mutation analysis using mutant schemata", used today by Stryker and Mull. A build takes about 2.7 s locally for `internal/agent` and happens once per package.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| Rebuild per mutant (gremlins, gomutants) | Simple and obviously faithful | Compile and link per mutant is now the floor, about 2.7 s locally | Kept as the fallback and the oracle |
| Schemata, one binary | One build per package; mutants cost a test run | Rewrite must preserve meaning exactly; inactive guards add a little overhead | **Yes** |
| Patch the binary or flip operators in a debugger | No rewrite | Inlining and SSA make operators unrecognisable in machine code | No |

### What decides how fast it is once the compile is gone?

**How quickly the first test kills a mutant, so execution runs the fastest reaching tests first.** The review pointed out that the 16% of mutants reached by more than 100 tests would still cost a whole-suite run each. Most mutants are killed, and a killed mutant usually dies to any of its reaching tests, so trying the three fastest alone first turns the common case into a 0.1-0.3 s process. Survivors pay for both stages, which is the cost of a real verdict. `-test.run` always runs tests in source order, so ordering needs separate processes.

### How does Chimera know which tests to run?

**The schemata guards record which mutants each test reaches.** The guard is the mutant itself, so reach is exact per mutant and needs no separate coverage build. gremlins `main` builds a coverage-instrumented binary and maps lines to tests, with its own fix for switch cases.

### What does a mutant mean, and what is it called?

**The same as gremlins: replacing one operator token, with the same eleven operators, ID format and statuses.** This keeps verdicts comparable with the tool Anvil uses today, so a switch can be judged on agreement, and it gives the classic engine a trivial definition to check the schemata against. Chimera adds FLAKY.

### Process per mutant, or many mutants per process?

**One process per stage.** Go has no fork, and package state (caches, `sync.Once`, globals) left over from one mutant could change the next one's verdict. Starting the `internal/agent` test binary and running one test takes a median of 0.115 s locally.

### Type-check in process, or loop on the compiler?

**In process, with the compiler as a final check.** The types are already loaded, so checking the rewrite costs milliseconds and points at the failing site directly. Mapping compiler errors back through rewritten columns would be slower and fragile, and "missing return" errors land on a function's closing brace, not on the site.

### Why a new tool rather than a gremlins executor mode?

**A new tool first, offered upstream if the numbers hold.** gremlins `main` already has stable IDs, a NOT VIABLE status, single-mutant reruns, a verdict cache and kill confirmation, so what Chimera adds is building once per package and staged execution. Both touch gremlins' mutation model, coverage and engine at once, and proving the speed-up is easier without that coupling. Keeping gremlins' meanings, IDs and statuses keeps a port possible.

### Rejected review findings

- **Measure the floor with gremlins before building.** Brodie chose to build. Chimera's own `--verify` and timing output are the floor experiment, and the success criteria compare against gremlins' CI result on the same commit.
- **`//line` directives to keep columns exact.** The forms no longer copy operand text and never add newlines, so lines are exact without directives.
- **Read `CHIMERA_MUTANT` in a `var` initializer rather than `init()`.** Already the design; Go orders package `var` initialization by references through function bodies, so guards in other initializers see the value.
- **Float fused multiply-add changing under helpers.** A float result that changes in the rewritten binary fails that test in the trace, and step 5 sends those sites to the classic engine.

**Risks and Tradeoffs:**
- **The rewrite could change behaviour when no mutant is on.** The trace runs every test against the rewritten binary and checks failures against the original source; `--verify` checks the forms against the classic engine. Any `--verify` disagreement on real code means a form is wrong.
- **Inactive guards slow tests down.** The guard's fast path inlines to a compare, but the generic helpers around it exceed Go's inlining budget, so each mutated operator costs a call. Anvil's suites run at 0.88x (`internal/agent`) and 1.06x (`internal/ui/model`) of the original; a CPU-bound loop made entirely of mutated operators runs about 19 times slower. If that shows up in real suites, the fix is two builds per package: a tracing build, and a judging build whose guards are a bare compare against a constant-folded ID.
- **Some sites can't be expressed.** They fall back to the classic engine at about 4 s each. If more than 10% of mutants fall back on Anvil, the forms need work.
- **Per-test tracing costs a process per test.** 760 tests took 20 s locally with 8 at a time. Packages with slow per-test setup pay more; caching the trace by binary build ID is M2.
- **Stage one might rarely kill.** If the three fastest tests kill less than about 70% of the mutants they're tried on, staging costs more than it saves, and the per-stage numbers in the report will show it.

**Success Criteria:**
- [ ] On Anvil's `feat/chief-and-leads` branch, `chimera run --diff origin/main ./internal/agent` finishes in under 5 minutes on Brodie's Mac, and the report gives total time, time per phase and stage-one kill rate.
- [ ] The same run with `--workers 4` and `GOMAXPROCS=4`, a stand-in for a 4-vCPU CI runner, finishes in under 15 minutes.
- [ ] Its survivors are compared with gremlins' CI report for the same commit, and every difference is explained (a Chimera bug, a gremlins timeout, FLAKY, or a viability difference).
- [ ] `--verify 200` on that run reports zero disagreements.
- [ ] At most 10% of its mutants fall back to the classic engine, and the rewritten suite with no mutant on runs within 1.5 times the original suite's time.
- [ ] `chimera run --diff origin/main ./internal/ui/model` (which has `TestMain` and a zero-allocation test) completes with every baseline test passing in the rewritten binary.
- [ ] `--mutant <stable ID>` re-judges one mutant of `internal/agent` in under 10 seconds.
- [ ] Interrupting a run with Ctrl-C leaves no test processes and no temporary directories behind.
- [ ] Chimera's own tests run every operator and form against a fixture module and require the classic and schemata engines to agree on every fixture mutant. The fixtures include an operand whose evaluation writes to the other operand, named boolean types, generics, shifts of untyped constants, and for-post statements.

**Context Files:**
- `~/dev/helse/anvil/scripts/mutation-check.sh`: the current CI flow, its exit-code rules and the survivor report format agents read.
- `~/dev/helse/anvil/.gremlins.yaml`: the operator set to match.
- gremlins `internal/engine/mappings.go`, `mutantid.go`, `viability.go` and `executor.go` (https://github.com/go-gremlins/gremlins): the operator meanings, ID format, viability rules and rebuild-per-mutant executor.
- `~/dev/topics/tooling/notes.md` § T70: the measurements this design rests on.
