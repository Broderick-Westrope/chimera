# Staged Classic Engine Design Doc

**TL;DR:** Mutants the schemata can't express (constant declarations, float constants, operators inside a larger constant expression, and anything the rewrite fails to compile) are judged by the classic engine, which today rebuilds the package and runs the whole suite per mutant. On a 28k-line Anvil branch those 30 mutants took 30 of 52 minutes. This keeps the rebuild, so verdicts stay exactly what a rebuild gives, but adds probes so the trace knows which tests reach each classic mutant, and judges it with those tests first, in the schemata engine's stages. The whole suite runs only when none of them kills it. Inc/dec of a complex operand in a simple statement moves into the schemata.

**Problem:** Evidence from Anvil branch `feat/anvil-daemon` (`c4343bbd8`, 1,228 mutants in 24 packages, 14 workers, idle Mac, Chimera v0.2.0; tooling `research_notes/chimera-classic-engine/`):

| Phase | Time |
|---|---|
| load, build, trace | 5 min |
| execute (1,133 schemata mutants) | 17 min |
| classic engine (30 mutants) | **30 min** |

27 of the 30 classic mutants were `it is in a constant declaration` (timing constants such as `DefaultDrainDeadline = 2 * time.Minute`), one `inside a larger constant expression`, one `a non-integer constant expression`, one `an inc/dec of a complex operand where only a simple statement is allowed` (`if a.claiming[id]--; ...`). Two of them took 30 minutes each: the whole `internal/agent` suite slowed by the mutant until `go test -timeout` fired, then a second whole run to confirm. Anvil's CI `mutation` job has a 60-minute limit on a 4-vCPU runner, so the branch can't land as one PR, and any repo with timing constants pays the same.

**Goal:** On that branch the classic phase drops from 30 minutes to a few, with every classic verdict still the one a rebuild and whole-suite run gives, and `--verify` agreeing.

**Scope:**
- In: probes and staged judging for every classic mutant; the `stmt-step` schemata form for inc/dec of a complex operand.
- Out: judging constants without a rebuild (see Decisions). Changing the schemata engine's timeouts and retries.

**Design:**

1. **Probes.** For each classic site, the rewrite inserts `_chimeraHit1(id);` for each of its mutants before the innermost statement that holds the site. For a site in a constant declaration it does that before each innermost statement that reads a changed constant: the names whose value is the expression holding the site (with later names of the block that repeat it implicitly), then every constant whose value reads one of those, to a fixpoint, across the package's files. A read outside any statement (a package-level variable's initializer) gets the probe in an `init` function appended to the file, which every test process runs. Reads inside another constant's declaration are covered by that constant's reads. Probes go in the judging and trace builds, so the trace records reach for classic mutants as for any other; an inactive probe costs a compare. A file that already uses the `_chimera` prefix gets none.
2. **Probes never cost a mutant its rewrite.** A type error no site explains can only be a probe's; the rewrite then drops every probe and tries again, and those classic mutants are judged with the whole suite as before.
3. **Staged classic judging.** Each classic mutant is built once with `go test -c` and an overlay holding the mutated file, its own probes and the runtime, then run once to warm the binary. Its reaching tests run in the schemata engine's stages (3, 12, the rest, ordered by duration per kill) through the same `judgeStage`, so a kill is confirmed the same way: the killer fails alone with the mutant, reaches it, and passes alone without it. A stage timeout is retried at once with the schemata engine's rule. If no stage kills or times out, or a stage can't be judged (a failure the probes can't vouch for, such as a test that reads the constant directly), the whole suite runs against the build: passing is LIVED, a failing test is confirmed alone or by a second whole run, a timeout is TIMED OUT. So LIVED still means the whole suite passed against a rebuild.
4. **A build that fails with probes is rebuilt without them** before the mutant is called NOT VIABLE, so a probe can never be mistaken for a mutant that doesn't compile.
5. **`stmt-step`.** `if m[k]--; m[k] == 0 {` becomes `if m[k] += _chimeraStep[T](id, -1); m[k] == 0 {`. The helper returns `T(1)` or its negation, with the sign a run-time value so an unsigned type wraps (`+= max` is `-1`). `x op= y` evaluates `m[k]` once, as `x--` does. A type that can't be named in the file falls back.

**Decisions** (agent calls, Brodie delegated 19 Dec):
- **Keep the rebuild for constants.** The first draft judged constants without a rebuild: a twin constant holding the mutated value, and each read of the changed constant replaced by a helper choosing between the two. A devil's-advocate review found it gives verdicts a rebuild doesn't. A read wrapped in a call is no longer constant, so a mutated value that makes code elsewhere fail to compile (a division by a constant zero, a duplicate `case`, a negative shift count, an out-of-range constant index; `2 / time.Minute` is 0) builds and runs instead of being NOT VIABLE. And packages linked into the test binary that import the mutated package (Anvil's `internal/workspace` reads `agent.DefaultDrainDeadline`) see the mutated constant only in a rebuild. Fixing both needs a type check of every mutated package and its dependents per mutant. The time went on running the whole suite, not on building, so the staged rebuild gets the speed and keeps the rebuild's semantics for free.
- **Probes over-approximate reach** (a statement that holds a read may not evaluate it), which only adds tests to a stage. Under-approximation (a test that reads the constant from a test file, or through another package) is caught by the whole-suite run before any LIVED.
- **The first draft's change to retry hung mutants at full concurrency is dropped.** `Hung` reads the test binary's own CPU, which misses child processes, so at full width a saturated machine could turn starvation into a false kill.

**Verification:**
- `internal/schemata`: probes before each reading statement and in `init` for a package-level read, none inside const declarations; the classic overlay applies the mutant and its probes; `stmt-step` on an unsigned map element.
- `testdata/fixture/consts`: a transitive timing constant, an `iota` block read outside any function, a constant only a test reads (whole-suite path), a float constant, and the map-element release; `TestFixtureEnginesAgree` judges them all with `--verify` over every schemata mutant.
- The Anvil branch: per-mutant verdicts against the v0.2.0 run, and timings.
