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

| Operator | Site | Mutant | Schemata form | Classic form | Infected when |
|---|---|---|---|---|---|
| `NIL_ERROR` | an expression in a `return` whose result is the universe `error` in the innermost enclosing function (a `FuncLit` counts), other than the literal `nil` and a call returning a tuple (`return f()`, left alone) | the expression is evaluated and `nil` returned in its place | `_chimeraNilErr(id, expr)`, a non-generic `func(int, error) error`, so a typed nil can't become a non-nil interface | `func(error) error { return nil }(expr)` | the error is non-nil |
| `ZERO_BODY` | a function declaration's body with at least one statement, outside `init`, `main`, `String`, `Error`, `GoString` and `Format` methods, one-statement bodies returning an identifier, selector or constant, and bodies that only call `panic`, `os.Exit` or `log.Fatal` | the function returns its results' zero values at once | `if _chimeraHit1(id) == 1 { return }` inserted right after the body's `{`; a signature with unnamed results is rewritten in place to `(_ T1, _ T2)`, which keeps the type and makes the bare `return` legal. Named results are still zero at that point, since nothing has run | `if true { return }` and the same signature edit | always, once reached |
| `REMOVE_DEFER` | a `defer` statement, except of `Close`, `End`, `Stop`, a `context.CancelFunc` and logging calls, which tests rarely observe | the defer is skipped | `if _chimeraHit1(id) != 1 { defer f(x) }`; a defer belongs to the function, not the block, so it still runs at return | `if false { defer f(x) }` | always, once reached |

- **One kind of edit.** Today a mutant is a token swap (`Site.Tok` to `Mutant.To`), and `Original`, `Mutated`, `MutatedSource`, the gap hints' `mutatedSource` and the rewrite's `ids` all assume it. The new operators need text edits, so a mutant gains a general edit (byte range and replacement), the eleven express their swap as one, and those functions derive from the edit. New site kinds name the three.
- **Classic keeps every reference.** Go rejects unused variables and imports, so deleting `defer cancel()` or replacing `err` with `nil` would leave `cancel`, `err` or `fmt` unused and fail to compile. Each classic form is the schemata form with a constant guard, so both engines run the same code and `--verify` compares like with like.
- **ZERO_BODY's site** is the zero-width point after `{` plus the signature edit, not the whole body, so the type checker's innermost-span blame still lands on the site that caused an error inside the body. Under `--diff` it is selected when any line of the body was added, not only the line of its `{`. Function literals are left alone in this change.
- **Gaps.** NIL_ERROR's infection comes from its helper, so its gap is exact: `input` is an error path no test reaches with a non-nil error ("no test returns a non-nil error here: add a case where `parse(s)` fails"), and `assertion` is one a test reaches while nothing notices the error vanish. ZERO_BODY and REMOVE_DEFER record infection whenever their guard is reached while tracing, so a survivor is `assertion` ("TestA called this and passed with its body replaced by zero results: assert on what it returns or does"; "TestA ran this and passed without the defer"), and a kill is never counted as one the trace didn't predict.
- **Defaults.** A new `DefaultOperators()` holds the eleven. No operator flags means the default set, `--disable` starts from it, `--extended` adds the three, and `--disable` applies after `--extended`. `--operators NIL_ERROR` alone also works.
- **Known overlap.** On `if err != nil { return nil, err }`, the negation of `err != nil` already reports an `input` gap when no test makes `err` non-nil, so an untested error path shows twice. The fixture and the Anvil run show how often; merging the two hints is a follow-up if it's most of NIL_ERROR's survivors. NIL_ERROR also has equivalent mutants: `return v, err` after an earlier `if err != nil` return in the same block, where `err` is always nil. Those land in `input` with the "or the code behaves the same there" ending.
- **Timeouts.** A `defer mu.Unlock()` removed usually deadlocks the next `Lock`, which ends as TIMED OUT (the test timeout stops the runtime's deadlock report), counted as detected.

**Decisions:**

### Why these three first?

**They're the gaps agent-written Go has that the token operators can't see.** Untested error returns and pseudo-tested functions are the two most-cited findings of extreme mutation in PIT's Descartes work; a missing defer is the Go-specific cleanup bug. Call removal and concurrency operators are noisier and wait for numbers from these.

### Why opt-in?

**Because turning them on changes every existing gate's verdicts at once.** Anvil's CI fails on any survivor; three new operator families on every changed function would turn the next PR red for reasons unrelated to it. Opt-in lets Anvil try them on a branch and adopt them deliberately.

**Risks and Tradeoffs:**
- **ZERO_BODY is loud on small helpers.** A getter's body replaced with zero is killed by any test that reads it, but an unexported formatter used only in logs survives. If more than a third of its survivors on Anvil read as noise, the follow-up is skipping functions whose only callers are logging calls.
- **REMOVE_DEFER timeouts cost time.** Each deadlock costs a stage timeout (5x the tests' traced time plus 2 s). If that dominates run time on Anvil, lower its stage-one test count to one.

**Success Criteria:**
- [ ] Fixture tests: an error return no test makes non-nil gives NIL_ERROR `input`; one a test makes non-nil without checking gives `assertion`; a `FuncLit` passed to an `errgroup`-style runner is mutated by its own signature; a typed-nil `*MyErr` return stays nil-safe; a function whose result no test checks gives ZERO_BODY LIVED `assertion`; functions with named results, unnamed results, generics, a parameter shadowing a package (`func Parse(url string) (*url.URL, error)`) and a result type from another package all rewrite; a `defer mu.Unlock()` is TIMED OUT for a test that locks twice and LIVED otherwise.
- [ ] Classic parity: `defer cancel()` after `context.WithTimeout`, `return v, err` where `err` has no other use, and `return fmt.Errorf(...)` as `fmt`'s only use all compile under the classic engine, and `TestFixtureEnginesAgree` with `--verify` covers the three forms with zero disagreements.
- [ ] No operator flags, and `--disable X` alone, produce no mutants of the new operators, and the eleven's stable IDs on the fixture are unchanged with and without `--extended`.
- [ ] Under `--diff`, a change inside a function's body selects its ZERO_BODY mutant.
- [ ] The fixture's log reports 0 kills the trace didn't predict.
- [ ] On Anvil at `c2a02150`, `chimera run --extended --diff 594006e4 ./internal/agent` completes, and each new operator's survivors are sorted by hand into real gaps and noise; an operator whose survivors are more than half noise stays out of `--extended` until it's filtered.

**Context Files:**
- `internal/mutation/find.go`, `operator.go`, `mutant.go`: sites, operators, stable IDs, `MutatedSource`.
- `internal/schemata/rewrite.go`, `runtime.go`: forms and helpers.
- `internal/engine/gap.go`: gap classification and hints.
- `cmd/chimera/main.go`: `--extended`, `--disable`.
- `internal/report/report.go`: the original and mutated lines of each mutant.
