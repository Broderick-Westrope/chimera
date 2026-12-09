# RIPR Verdicts Design Doc

**TL;DR:** During the trace, each schemata helper already holds the operands of its site, so it can also work out whether its mutant would have changed the value there. Chimera records that per test and splits every LIVED mutant into "no test ever changed the value" (the tests need a new input) and "a test changed the value and still passed" (a test needs a stronger assertion, or the code is redundant). The key decision is to record infection only while tracing, with no new work on the judging path, and to leave every verdict unchanged.

**Problem:** A LIVED mutant tells an agent that something is untested, not what. Today the report gives the original and mutated line and the tests that reached it, so the agent has to work out for itself whether to write a new case, tighten an existing one, or delete redundant code. Anvil's #218 and #220 had about 330 survivors to clear that way, some by tests and some by rewriting equivalent lines (tooling `notes.md` § T43 "Landed 9 Dec"), and two of the last four #218 survivors turned out to be redundant conditions, which only became clear after reading the code by hand (anvil#222).

**Goal:** Every LIVED mutant judged by the schemata engine carries one of three classes, a one-line hint saying what kind of test would kill it, and for the "infected" class the tests that changed the value. A developer or agent can tell from the report alone whether to add an input or an assertion.

**Scope:**
- In: recording infection in the trace for every schemata form; a per-mutant class and hint on LIVED mutants in the text and JSON reports; keeping infection in the last-run cache so `--mutant` reuses it; a count of mutants the trace says were never infected but that a judging run killed.
- Out: skipping the judging of never-infected mutants. The count above measures whether that prediction holds; skipping waits for that number (see Decisions).
- Out: telling propagation failures from missing assertions. Both look the same from the site, so the "infected" class covers both, and its hint says so.
- Out: infection for mutants the classic engine judges (fallback sites, const declarations, float constants). They get the "unknown" class.
- Out: Anvil's `AGENTS.md` and `mutation-check.sh` telling agents how to use the class. That's a separate change once the hints have been read on real survivors.

**Constraints:**
- Verdicts don't change. A run on the same commit gives every mutant the same status as before this change.
- The judging path does no new work. The tracing signal rides on the value the guard already returns, so a judging run (`CHIMERA_TRACE` unset) takes the same branches as today.
- Computing the mutated value must never panic or have side effects. Operands are already evaluated, so the helper compares two results; where the mutated result would panic (an integer divided by zero, as when `a * b` becomes `a / b` with `b == 0`), the mutant counts as infected without computing it, since a panic is a changed state.
- The JSON report stays readable by existing consumers: new fields only, `schema_version` unchanged.

**Design:**

The model is Ammann and Offutt's RIPR (reach, infect, propagate, reveal): a test kills a mutant only if it runs the site, the mutant changes the program's state there, the change reaches an output, and an assertion checks that output. Chimera already measures reach. This adds infection, which is first-order and local: did the mutated expression's value differ from the original's at least once while that test ran. Infection without killing is what Howden (1982) called a weak-mutation kill.

```mermaid
flowchart TD
    L[LIVED mutant] --> E{judged by<br/>schemata engine?}
    E -->|no| U[unknown]
    E -->|yes| I{any reaching test<br/>infected it?}
    I -->|yes| INF["infected<br/>hint: assert on it, or the code is redundant<br/>infected_by: tests"]
    I -->|no| K{any execution<br/>undecidable?}
    K -->|yes| U
    K -->|no| N["not_infected<br/>hint: add a case where ..."]
```

1. **Trace records three facts per mutant per test.** Reached (as today), infected (some execution changed the value), and undecidable (some execution where the helper couldn't tell without evaluating code the original skipped). Each is written to the trace file the first time that test process sees it, alongside the existing reach lines, so it survives `os.Exit` and panics the same way.
2. **Helpers decide infection by comparing results.** While tracing, a helper computes both the original and the mutated result from the operands it already has and records infected when they differ. Values compare with `!=`, except that two NaNs count as equal, so a float site that is NaN either way isn't infected. What that gives per operator:

   | Operator | Infected when |
   |---|---|
   | `CONDITIONALS_BOUNDARY` (`a < b` to `a <= b`) | `a == b` |
   | `CONDITIONALS_NEGATION`, `INVERT_LOOPCTRL`, `INCREMENT_DECREMENT` on integers | always, once reached |
   | `ARITHMETIC_BASE` `+` and `-`, `INVERT_NEGATIVES` | the right operand (or `x`) is nonzero |
   | Other arithmetic, bitwise and assignment operators | the two results differ; an integer division by zero in the mutated result counts as infected |
   | `INVERT_LOGICAL` | `&&` to `\|\|`: `A` is true and `B` is false. `A` false is undecidable, since the original never evaluated `B`. `\|\|` mirrors it |
   | Statement forms whose operands the guard doesn't see (`x op= y` written as an `if`, float `x++` written as an `if`) | undecidable |

   `INVERT_LOGICAL` needs the left and right guards to know which side they are on, so its form uses distinct left and right helpers in place of the two inner `_chimeraNot` calls. They behave exactly as `_chimeraNot` when the mutant is on, and the classic-agreement fixtures cover them like any other form.
3. **Classify after judging.** Only LIVED mutants get a class, using the rule in the diagram over the tests that reached them. The hint is built from the operator and the original operand text, for example "no test runs this with `len(questionIDs)` equal to `0`" for a boundary mutant, or "the value changed in TestA and TestB but no test failed: assert on it, or the code is redundant" for an infected one. A mutant the trace saw as never infected but a judging run killed is counted in the report as `not_infected_killed`. That happens when tests share state across a stage or the code is nondeterministic, and it's the number that decides whether a later change may skip judging these.
4. **Report and cache.** The text report adds the hint line under each LIVED mutant and a count per class in the summary. The JSON mutant gains `ripr` (`not_infected`, `infected`, `unknown`), `infected_by` (test names) and `hint`; the summary gains the per-class counts and `not_infected_killed`. The last-run cache stores infected and undecidable tests next to `reached`, so `--mutant` classifies from the cached trace plus whatever it re-traces.

**Decisions:**

### Where is infection measured?

**In the trace, from operands the helper already holds.** The trace already runs every test against the rewritten binary with no mutant on, and an un-mutated run is identical to a mutated one up to the first infection, so the trace sees every execution of the site that a judging run would see before diverging. Measuring during judging would need a mutant on and would see post-divergence behaviour, which is what the verdict already captures.

| Option | Pros | Cons | Verdict |
|---|---|---|---|
| Trace-time comparison in helpers | No extra runs; exact per test | Helpers grow a tracing branch; statement forms are partly undecidable | **Yes** |
| A separate infection run per mutant | Could cover statement forms | One process per mutant per test, about the cost of judging again | No |
| Static analysis of operands | No runtime cost | Can't know runtime values, which is the whole question | No |

### Should never-infected mutants skip judging?

**Not yet: judge them as today and count how often the prediction is wrong.** A first-order mutant that is never infected leaves execution unchanged, so for deterministic tests run alone it must survive, and skipping its stages would save the most expensive mutants (survivors run every stage). But judging runs several tests per process and some code is nondeterministic, so the trace's single run can miss an infecting execution. `not_infected_killed` shows how often that happens on real suites; if it stays at zero on Anvil, skipping is a small follow-up.

### What happens to undecidable executions?

**They make the class `unknown` unless another execution infected the mutant.** Calling them not infected would tell the agent to add an input when an existing input might already change the value; calling them infected would claim a weak assertion with no evidence. Unknown is the honest answer, and the hint falls back to today's "reached by" line.

### Why not split propagation from reveal?

**Because the site can't see the difference.** Telling them apart needs state comparison at the test's outputs (checked coverage, or diffing return values), which is a much bigger change. Equivalent mutants also land in "infected", which the hint covers with "or the code is redundant"; Anvil's #222 removed two such conditions by hand.

**Risks and Tradeoffs:**
- **Tracing gets slower.** Every reached helper computes a second result and may write a line. If the trace phase on `internal/agent` grows more than 20%, the fix is to record infection only for mutants on `--diff` lines (already the case) and batch the writes.
- **Hints could mislead.** A boundary hint names the operand text, which may be an expression with side effects or a value that tests can't easily control. The hint states the condition, not a test to write, and the infecting tests are named so the agent reads real code.
- **Infection is local.** A mutant can infect a value that is overwritten before anything reads it; that lands in "infected" and looks like a weak assertion. If many hints on real survivors point at assertions when the fix was a new input, the class is not pulling its weight.
- **Logical forms change.** New left and right helpers touch a form that `--verify` already trusts; the fixture agreement tests and a `--verify` run on Anvil guard it.

**Success Criteria:**
- [ ] Fixture tests cover each class for each operator with a decidable rule: a test that reaches a site without infecting it gives `not_infected`, one that infects without asserting gives `infected` and names itself in `infected_by`, and a short-circuited `&&` gives `unknown`.
- [ ] A fixture where `a * b` becomes `a / b` with `b == 0` traces without panicking and records the mutant as infected.
- [ ] On Anvil `feat/chief-and-leads` at `c2a02150`, `chimera run --diff origin/main ./internal/agent` gives every mutant the same status as Chimera `main` on the same commit, `--verify 200` reports zero disagreements, and the trace phase takes at most 1.2 times as long.
- [ ] The same run's JSON gives every LIVED mutant a `ripr` class and a `hint`, and the summary gives `not_infected_killed`.
- [ ] For the six Anvil survivors whose fixes are known (two in `notes.md` § T70 "Found two real survivors", four from #218 fixed in anvil#222), the class is checked against the fix that was made, run at the commits before the fixes, and the result is written down: a new input should match `not_infected`, a removed redundant condition or a new assertion should match `infected`.
- [ ] `--mutant <stable ID>` on an Anvil survivor prints its class and hint, reusing the cached infection data.

**Context Files:**
- `internal/schemata/runtime.go`: the helpers and `_chimeraHit1`/`_chimeraHit2`, where infection is recorded.
- `internal/schemata/rewrite.go`: the forms, including `INVERT_LOGICAL`'s nested `_chimeraNot`.
- `internal/engine/trace.go`: reading the trace file into per-mutant reach.
- `internal/engine/cache.go`: the last-run cache `--mutant` reads.
- `internal/report/report.go`: the text and JSON reports.
- `plans/design-2026-12-09-chimera.md`: the forms, trace and confirmation this builds on.
- `~/dev/topics/tooling/notes.md` § T70: the Anvil survivors and fixes the success criteria check against.
