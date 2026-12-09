# Go Operators Design Doc

**TL;DR:** Add three opt-in operators aimed at the mistakes agents make in Go, none of which gremlins' eleven token swaps can express: `NIL_ERROR` returns `nil` in place of an error, `ZERO_BODY` replaces a function's body with a return of zero values, and `REMOVE_DEFER` drops a `defer`. Each is a one-line schemata form, so they cost a test run per mutant like the rest, and each gets an exact RIPR gap. They're off by default so gremlins parity and existing gates don't move; `--operators` or `--extended` turns them on.

**Problem:** The eleven gremlins operators only swap operators and branch keywords. Untested error paths, functions whose results no test checks, and forgotten cleanup are the commonest gaps in agent-written Go, and none of them shows up: a `return nil, fmt.Errorf(...)` path can be entirely untested while every `!=` on its line is killed. PIT's Descartes ("pseudo-tested methods") and cargo-mutants ("replace function body with default") found that whole-body replacement is the highest-signal, lowest-noise mutation, because it asks one question per function: does any test notice if this does nothing?

**Goal:** `chimera run --extended --diff origin/main ./...` reports, for the changed lines, every error return no test exercises with a non-nil error, every function whose effects no test checks, and every `defer` whose removal no test notices, each with a gap and hint an agent can act on.

**Scope:**
- In: the three operators in mutation finding, viability, the schemata rewrite and runtime, the classic engine (for `--verify` and fallback), gap classification and hints; `--extended`; README.
- Out: removing calls whose results are unused (`wg.Done()`, `log.Printf`). Useful, but noisy without an "arid node" filter of logging and metrics calls (Google's approach); worth its own change once these three show the noise level.
- Out: `go f()` made synchronous, and channel operators. Their mutants mostly hang, which costs timeouts and teaches little.
- Out: turning any of these on by default. Anvil can opt in on its own schedule.

**Constraints:**
- Stable IDs for the eleven don't change: new operators count in their own `decl:OPERATOR#n` sequences.
- Forms add no newlines, so line numbers in test output don't move.
- With the mutant off, behaviour is unchanged: every operand is evaluated once, in order.

**Design:**

| Operator | Site | Mutant | Schemata form | Infected when |
|---|---|---|---|---|
| `NIL_ERROR` | an expression in a `return` whose result type is the universe `error` and which isn't the literal `nil` | that result is `nil` | `return a, _chimeraNilErr(id, err)`; the helper returns `nil` when on, else its argument | the error is non-nil |
| `ZERO_BODY` | a function or method body with at least one statement, outside `init`, `main` and bodies that only `panic` | `return` with each result's zero value (`*new(T)`), or a bare `return` for no results | `if _chimeraHit1(id) == 1 { return *new(T1), *new(T2) }` inserted after the body's `{`, on the same line | always, once reached (classed `assertion`, see below) |
| `REMOVE_DEFER` | a `defer` statement | it is skipped | `if _chimeraHit1(id) != 1 { defer f(x) }`, which defers to the function's end as before, since a defer belongs to the function, not the block | always, once reached |

- **NIL_ERROR** takes the place of gremlins-style error checking. Its gap is exact: `input` means no test reaches this return with a non-nil error ("no test returns an error from here: add a case where `parse` fails"), which is an untested error path; `assertion` means a test did and nothing noticed the error vanish.
- **ZERO_BODY** for a function with named results still returns zeros explicitly, since a bare `return` would return whatever the named results hold. A result type that can't be named in the file makes the mutant NOT VIABLE, as with the existing type arguments. A function whose body is already `return <zero>` is skipped, since the mutant would be equivalent. Its gap is `assertion` with the hint "TestA called this and passed with its body replaced by zero results: assert on what it returns or does", because the trace can't cheaply tell whether the original happened to return zeros.
- **REMOVE_DEFER** of `defer mu.Unlock()` usually deadlocks a later lock, which is a kill by timeout; one that lives means no test locks twice. Hint: "TestA ran this and passed without the defer".
- Classic engine: each mutant's `MutatedSource` is the same text edit applied to the file (the return expression replaced with `nil`, `return ...` inserted, the `defer` statement removed).
- `--extended` adds the three to whatever `--operators` and `--disable` select; `--operators NIL_ERROR` alone also works.

**Decisions:**

### Why these three first?

**They're the gaps agent-written Go has that the token operators can't see, and each has a low equivalent-mutant rate.** Untested error returns and pseudo-tested functions are the two most-cited findings of extreme mutation in PIT's Descartes work; a missing defer is the Go-specific cleanup bug. Call removal and concurrency operators are noisier and wait for numbers from these.

### Why opt-in?

**Because turning them on changes every existing gate's verdicts at once.** Anvil's CI fails on any survivor; three new operator families on every changed function would turn the next PR red for reasons unrelated to it. Opt-in lets Anvil try them on a branch and adopt them deliberately.

**Risks and Tradeoffs:**
- **ZERO_BODY is loud on small helpers.** A getter's body replaced with zero is killed by any test that reads it, but an unexported formatter used only in logs survives. If more than a third of its survivors on Anvil read as noise, the follow-up is skipping functions whose only callers are logging calls.
- **REMOVE_DEFER timeouts cost time.** Each deadlock costs a stage timeout (5x the tests' traced time plus 2 s). If that dominates run time on Anvil, lower its stage-one test count to one.

**Success Criteria:**
- [ ] Fixture tests: an error return no test makes non-nil gives NIL_ERROR `input`; one a test makes non-nil without checking gives `assertion`; a function whose result no test checks gives ZERO_BODY LIVED `assertion`; a function with named results, generics, and a result type from another package all rewrite and agree with the classic engine; a `defer mu.Unlock()` is killed by a test that locks twice and lives otherwise.
- [ ] `TestFixtureEnginesAgree` with `--verify` covers the three forms with zero disagreements.
- [ ] Stable IDs of the eleven operators are unchanged on the fixture with and without `--extended`.
- [ ] `chimera run --extended --diff 594006e4 ./internal/agent` on Anvil at `c2a02150` completes, and its survivors of the new operators are read and sorted into real gaps and noise in the build note.

**Context Files:**
- `internal/mutation/find.go`, `operator.go`, `mutant.go`: sites, operators, stable IDs, `MutatedSource`.
- `internal/schemata/rewrite.go`, `runtime.go`: forms and helpers.
- `internal/engine/gap.go`: gap classification and hints.
- `cmd/chimera/main.go`: `--extended`.
