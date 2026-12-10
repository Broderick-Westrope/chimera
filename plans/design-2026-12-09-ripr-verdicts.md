# RIPR Verdicts Design Doc

**TL;DR:** During the trace, each schemata helper already holds the operands of its site, so it can also record whether its mutant would have changed the value there and, for conditions, which way the condition went. Chimera uses that to say, for every LIVED mutant, which gap let it live: no test supplies an input that tells the mutant apart from the original (`input`), or tests do and nothing checks the difference (`assertion`). The key decision is to record this only while tracing, outside the judging path, and to leave every verdict unchanged.

**Problem:** A LIVED mutant tells an agent that something is untested, not what. Today the report gives the original and mutated line and the tests that reached it, so the agent has to work out for itself whether to write a new case, tighten an existing one, or delete redundant code. Anvil's #218 and #220 had about 330 survivors to clear that way, some by tests and some by rewriting equivalent lines (tooling `notes.md` § T43 "Landed 9 Dec"), and two of the last four #218 survivors turned out to be redundant conditions, which only became clear after reading the code by hand (anvil#222).

**Goal:** Every LIVED mutant judged by the schemata engine carries a gap (`input`, `assertion` or `unknown`) and a one-line hint naming the missing input or the tests whose assertions missed the change. On a labelled set of real Anvil survivors, the gap matches the kind of fix that was actually made often enough that an agent can act on it without reading the code first.

**Scope:**
- In: recording infection and condition outcomes in the trace for every schemata form; a gap and hint on each LIVED mutant in the text and JSON reports; the gap distribution per operator in the summary; keeping the trace facts in the last-run cache so `--mutant` reuses them; a labelled replay of Anvil survivors to measure the bet.
- Out: skipping the judging of mutants the trace says nothing could kill. The run logs how often that prediction is wrong; skipping waits for that number (see Decisions).
- Out: telling propagation failures from missing assertions. Both look the same from the site, so the `assertion` gap covers both.
- Out: trace facts for mutants the classic engine judges (fallback sites, const declarations, float constants). Their gap is `unknown`.
- Out: Anvil's `AGENTS.md` and `mutation-check.sh` telling agents how to use the gap, and an agent A/B trial of fixing survivors with and without hints. Both follow once the labelled replay passes.

**Constraints:**
- Statuses don't change. A run on the same commit gives every mutant the same status as Chimera `main`, allowing for the churn `main` itself shows between two runs. `KilledBy` and per-stage timings may shift, because traced durations set judging budgets and test order (`execute.go` `budget`, `order`) and the trace gets a little slower.
- An inactive guard still costs one compare. When tracing, the guard returns a value no form tests for, and the helper tests for it only inside its existing nonzero branch (`if h := hit(id); h != 0 { if h == 1 { return mutated }; record(...) }`, and the same inside the `switch` helpers), handing its operands to a separate `//go:noinline` recorder. A judging run (`CHIMERA_TRACE` unset) never enters that branch for an inactive mutant, and the helpers stay small for the planned inlining work.
- Recording must never panic or have side effects. Operands are already evaluated, so the recorder only compares results it computes from them; where the mutated result would panic (an integer divided by zero, as when `a * b` becomes `a / b` with `b == 0`), the mutant counts as infected without computing it.
- The JSON report stays readable by existing consumers: new fields only, `schema_version` unchanged.

**Design:**

The model is Ammann and Offutt's RIPR (reach, infect, propagate, reveal): a test kills a mutant only if it runs the site, the mutant changes the program's state there, the change reaches an output, and an assertion checks that output. Chimera already measures reach. This adds infection, first-order and local: did the mutated expression's value differ from the original's at least once while that test ran. Infection without a kill is what Howden (1982) called a weak-mutation kill. For a test traced alone in its own process, which is how the trace runs, an un-mutated run is identical to a mutated one up to the first infection, so the trace sees what a judging run of that test would see before it diverges.

```mermaid
flowchart TD
    L[LIVED mutant] --> E{judged by the<br/>schemata engine?}
    E -->|no| U[unknown]
    E -->|yes| C{CONDITIONALS_NEGATION?}
    C -->|yes| O{effective outcomes<br/>seen by reaching tests?}
    O -->|one or none,<br/>none undecidable| IN1["input<br/>hint: add a case where it is true"]
    O -->|one or none,<br/>some undecidable| U
    O -->|both| AS
    C -->|no| I{any reaching test<br/>infected it?}
    I -->|yes| AS["assertion<br/>hint: these tests changed it and passed"]
    I -->|no, but some runs<br/>were undecidable| U
    I -->|no| IN2["input<br/>hint: add a case where a equals b"]
```

1. **What the trace records.** Per mutant per test: reached (as today), infected, and undecidable (an execution where the recorder couldn't tell without code the original skipped). Per negation mutant per test: saw true and saw false, counting only effective outcomes (step 3). All facts are keyed by the mutant they describe, and each is written to the trace file the first time that process sees it, alongside the reach lines, so it survives `os.Exit` and panics as reach does. Once a mutant's settling facts are set (infected, or both outcomes for negation), the recorder checks them with an atomic load and returns, so a hot loop pays the comparison once; an undecidable bit doesn't settle anything, so later executions are still checked. Package setup gets its own trace process, `-test.run=^$`, which runs `init` and `TestMain` and no tests. It has its own run path that expects the binary's "no tests to run" warning (the test trace treats that as a failure and would send it to triage), and its facts are stored and cached apart from the per-test ones, never as a test that could be judged. `--mutant` re-runs it whenever it re-traces after a test file changed, since `TestMain` lives in one.
2. **How infection is decided.** The recorder computes both results and records infected when they differ, comparing with `!=` except that two NaNs count as equal. When both results are zero at a float or complex site, `-0` and `+0` compare equal but still differ (`1/x`, `math.Signbit`), so the recorder records undecidable. The table describes what that comparison amounts to for the hint text; the class always comes from the comparison itself.

   | Operator | Infected when | Gap `input` hint |
   |---|---|---|
   | `CONDITIONALS_BOUNDARY` (`a < b` to `a <= b`) | `a == b` | add a case where `a` equals `b` |
   | `CONDITIONALS_NEGATION` | always once reached; classed by outcome instead | add a case where `cond` is true (or false) |
   | `INVERT_LOGICAL` (`A && B` to `A \|\| B`) | `A` true and `B` false; `A` false is undecidable, since the original never evaluated `B` (`\|\|` mirrors it) | add a case where `A` is true and `B` is false |
   | `ARITHMETIC_BASE` `+` and `-`, `INVERT_NEGATIVES` | the two results differ (usually: the right operand, or `x`, is nonzero) | add a case where `b` is nonzero |
   | Other arithmetic, bitwise and assignment operators | the two results differ | add a case where `a * b` and `a / b` differ |
   | `INVERT_LOOPCTRL`, `INCREMENT_DECREMENT` on integers | always once reached, assuming `break` and `continue` differ (they don't on a loop's final iteration) | none: always `assertion` |
   | Statement forms whose operands the guard doesn't see (`x op= y` written as an `if`, float `x++`) | undecidable | none: always `unknown` |

   `INVERT_LOGICAL`'s form changes from `_chimeraNot(id, _chimeraNot(id, A) && _chimeraNot(id, B))` to an outer helper and distinct left and right helpers. All three behave exactly as `_chimeraNot` when the mutant is on; the outer one records only reach, since `b` and `!b` always differ, and the left and right ones record the operand values the infection rule needs. Both also take the ID of the negation mutant in the left operand, if there is one, so they can record that mutant's effective or undecidable outcome (step 3). The comparison helper in that position (`_chimeraLss` and the like, which carry a boundary and a negation ID) then records the negation's reach only, and still records the boundary mutant's infection as usual.
3. **How the gap is chosen.** Only LIVED mutants get a gap, by the diagram over the tests that reached them.
   - **Negation** is classed by effective outcome: an execution counts as "saw true" or "saw false" only when flipping the comparison would change what it decides. One that went both ways and still lived gets `assertion`. One with one effective outcome or none gets `input` when it had no undecidable executions, since a case taking the missing way changes the decision and, with an assertion on what follows, kills it; the existing tests also ran the flipped decision and passed, so tightening one of them is an equally valid fix. With undecidable executions it gets `unknown`. Position decides which outcomes count. A comparison's direct operand position is found after unwrapping parentheses and `!` (a `!` swaps which outcome counts), and a logical expression is only trusted to decide when its own result is not a direct operand of another `&&` or `||`:

     | Position | Effective when | Recorded by |
     |---|---|---|
     | Anywhere outside `&&` and `\|\|` (an `if`, `for` or `switch` condition, an assignment, a return, an argument) | always | the negation helper |
     | Right operand of an `&&` or `\|\|` whose result isn't itself an operand of another one | always, since it is evaluated only when it decides the result | the negation helper |
     | Left operand of such an `&&` | the left was true and the right was true; the left being false is undecidable, since the original never evaluated the right | the logical left helper (undecidable) and right helper (effective), from the negation mutant's ID |
     | Left operand of such an `\|\|` | the left was false and the right was false; the left being true is undecidable | the same, mirrored |
     | Any operand of an `&&` or `\|\|` that is itself an operand of another (all but the last of `a && b && c`, which parses as `(a && b) && c`), or a direct operand whose logical site isn't in the schemata (operator disabled, NOT VIABLE, off the `--diff` lines) | never decided | nothing: the gap is `unknown` |

     The hint names the sibling when there is one, e.g. "no test runs this with `err != nil` false and `tc.endState == Completed` true", or, for a left operand that was always masked, "no test runs this with `tc.endState == Completed` true".
   - **Masking for other mutants is treated as propagation.** A boundary mutant on the left of `&&`, or an `INVERT_LOGICAL` that is an operand of another logical, is classed by its local infection, because whether its flip reaches the decision depends on operand values the right helper can't see. When such a mutant lands in `assertion`, the rewrite knows its position, so the hint adds the sibling: "TestA saw `a` equal `b` and passed: assert on what it affects, or add a case where `y` is true".
   - **Logical operators** are classed by infection from the recorded left and right values. A survivor gets `assertion` when some test infected it, `input` when every execution was decidable and none infected it, and otherwise `unknown`, whose hint still names the combination no decidable execution reached.
   - **Everything else** gets `assertion` when some reaching test infected it, `input` when no execution infected it and none was undecidable, and `unknown` otherwise.
   - An equivalent mutant can land in either gap, so both hints end the same way. An `input` hint reads "no test runs this with `len(questionIDs)` equal to `0`: add one, or the code behaves the same there". An `assertion` hint reads "TestA and TestB changed this value and passed: assert on what it affects, or the code is redundant", naming at most five tests. When the setup process infected the mutant, or for a negation supplied one of its outcomes, the hint says "changed during package setup (`init` or `TestMain`); tests may also change it" instead of listing tests, since every test process runs that setup and per-process facts can't separate the two.
4. **Report and cache.** The text report adds the hint line under each LIVED mutant and a table of gap counts per operator in the summary. The JSON mutant gains `gap` (`input`, `assertion`, `unknown`), `infected_by` (test names) and `hint`; the summary gains the per-operator counts. The run log prints how many KILLED mutants the trace said nothing could kill (for negation, no effective outcome on the missing side and no undecidable execution; for the rest, no infecting or undecidable execution), the number that decides whether a later change may skip judging those. The last-run cache stores the new facts per test next to `reached`, so `--mutant` gaps a mutant from the cached trace plus whatever it re-traces.

**Decisions:**

### Where is infection measured?

**In the trace, from operands the helper already holds.** The trace already runs every test against the rewritten binary with no mutant on, so this costs no extra runs.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| Trace-time recording in helpers | No extra runs; exact per test | Statement forms are partly undecidable | **Yes** |
| A separate infection run per mutant | Could cover statement forms | One process per mutant per test, about the cost of judging again | No |
| Static analysis of operands | No runtime cost | Can't know runtime values, which is the whole question | No |

### Why class negation by outcome, and logical operators by their operands?

**Because both always infect once reached under a naive rule, which would call every such survivor an assertion gap.** In Anvil's last-run caches, `CONDITIONALS_NEGATION` is about 60% of mutants and `INVERT_LOGICAL` another 20-28%, so without this the gap would be meaningful on only 10-15% of survivors. A negated condition differs every time, so what tells an input gap from an assertion gap is whether tests saw both outcomes; a logical operator only differs when its operands disagree, which the left and right helpers can see. Which outcomes a condition took is per-condition branch coverage, which Go's block coverage can't give, and it says exactly which case is missing.

### Should mutants nothing could kill skip judging?

**Not yet: judge them as today and log how often the prediction is wrong.** For deterministic tests run alone, a mutant that is never infected must survive, and skipping it would save the most expensive mutants, since survivors run every stage. But judging runs several tests per process and some code is nondeterministic, so the trace's single run can miss an infecting execution. If the logged count stays at zero on Anvil, skipping is a small follow-up.

### What happens to undecidable executions?

**They make the gap `unknown` unless another execution settles it.** Calling them uninfected would send the agent after an input an existing test may already supply; calling them infected would claim a weak assertion with no evidence.

### Rejected review findings

- **Rewrite `x op= y` statements as `x = helper(x, y)` when `x` is a plain operand, so they become decidable.** That changes a form `--verify` already trusts, for about 2% of Anvil's mutants (9 of 435). The per-operator counts will show whether `unknown` from these matters.
- **Float and complex recorder variants that compare `1/r` to settle signed zeros exactly.** Anvil has few float sites, so the extra forms aren't worth it until the per-operator counts show float `unknown`s.

**Risks and Tradeoffs:**
- **Tracing gets slower.** Every reached helper calls the recorder until its bits are set. If the trace phase grows more than 20% (median of three runs) on `internal/agent`, the recorder's first-hit checks are the place to look.
- **Hints could mislead.** A hint names operand text, which may be an expression tests can't easily control. It states a condition, not a test to write, and `infected_by` points the agent at real code.
- **Infection is local.** A mutant can change a value that is overwritten before anything reads it; that lands in `assertion` and looks like a weak test. The labelled replay shows how often the gap disagrees with the real fix.
- **Logical forms change.** The new outer, left and right helpers replace a form `--verify` already trusts; the fixture agreement tests and a `--verify` run on Anvil guard it.

**Success Criteria:**
- [ ] Fixture tests cover each gap for each operator with a decidable rule: a test that reaches a boundary site without `a == b` gives `input`, one that infects without asserting gives `assertion` and names itself in `infected_by`, a bare negation reached only with its condition false gives `input`, a site whose only `&&` execution short-circuits gives `unknown`, a negation on the left of `X && Y` where `X` is always true and `Y` always false gives `input` with "`Y` true" in the hint, every operand but the last of `a && b && c` gives `unknown`, and a mutant infected only in `TestMain` gets the setup hint.
- [ ] A fixture where `a * b` becomes `a / b` with `b == 0` traces without panicking and records the mutant as infected, and a float `-x` with `x == 0` records undecidable.
- [ ] On Anvil `feat/chief-and-leads` at `c2a02150`, `chimera run --diff origin/main ./internal/agent` gives every mutant the same status as two runs of Chimera `main` on the same commit (where those two agree), `--verify 200` reports zero disagreements, and the trace phase's median over three runs is at most 1.2 times `main`'s.
- [ ] A labelled replay of at least 30 survivors from #218's and #220's PR commits (GitHub keeps them: 33 and 23). The labelling rule is fixed before any gap is read: a fix that adds a test function or table case whose scenario differs from the existing reaching tests' is `input`, one that edits an assertion in an existing test is `assertion`, one that removes or rewrites the code is `removed`, and a new test that pins inputs the reaching tests already used (such as #220's golden-file tests) is `ambiguous`. Each commit's cleared survivors come from running Chimera `main`, which prints no gaps, at the commit before and the commit itself and diffing statuses, matched by file, line and original text rather than stable ID (IDs renumber when a commit edits the declaration). Each survivor is labelled from its fix diff first, then its gap is read at the commit before, and the confusion matrix goes in `notes.md`. It passes when at least 70% of `input` fixes get `input`, at least 70% of `assertion` fixes get `assertion` (or `input` for a one-sided negation, where both fixes are valid), and no more than 25% of the scored survivors are `unknown`. `removed` and `ambiguous` fixes are reported but not scored.
- [ ] `--mutant <stable ID>` on an Anvil survivor prints its gap and hint, reusing the cached trace facts.

**Context Files:**
- `internal/schemata/runtime.go`: the helpers and `_chimeraHit1`/`_chimeraHit2`, where recording hooks in.
- `internal/schemata/rewrite.go`: the forms, including `INVERT_LOGICAL`'s nested `_chimeraNot`.
- `internal/engine/trace.go`: reading the trace file into per-mutant reach.
- `internal/engine/execute.go`: `budget` and `order`, which read traced durations.
- `internal/engine/cache.go`: the last-run cache `--mutant` reads.
- `internal/report/report.go`: the text and JSON reports.
- `plans/design-2026-12-09-chimera.md`: the forms, trace and confirmation this builds on.
- `~/dev/topics/tooling/notes.md` § T43 and § T70: the Anvil survivors and fixes the replay draws on.
