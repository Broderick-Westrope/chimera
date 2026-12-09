# Revert Mutants Design Doc

**TL;DR:** Add an opt-in `REVERT_CHANGE` operator: under `--diff`, each changed hunk of non-test Go code becomes one mutant that puts the hunk's old text back. A survivor means no test notices if the change is undone, which is the strongest check that a bug fix or feature has a test of its own. Hunks made of whole statements go through the schemata as an `if`; the rest use the classic engine.

**Problem:** Operator mutants only exist where the change has operators. A fix that adds a call, changes a literal, swaps an argument or adds a statement can be entirely untested while every operator around it is killed. SWE-bench-style evaluation asks the question agents' changes most need: does a test fail on the code before the change? Nothing in Chimera asks it.

**Goal:** `chimera run --diff origin/main --revert ./...` adds one mutant per changed hunk, named `path:decl:REVERT_CHANGE#n`, and reports each LIVED one as "no test fails when this change is undone", with the old and new text.

**Scope:**
- In: hunks in non-test `.go` files from `git diff --merge-base <ref> -U0`; replacing added and modified lines with the old ones, and re-adding deleted lines; a schemata form for hunks that are whole statements inside one block; the classic engine for the rest; the report.
- Out: reverting a hunk that adds a whole declaration (a new function, type or method). Removing it breaks every caller, so it's NOT VIABLE by construction; its body's own hunks still revert.
- Out: reverting several hunks together. A hunk whose revert doesn't compile on its own is NOT VIABLE with the compiler's first error, which names the hunk it depends on.
- Out: on by default. A pure refactor's hunks should survive (behaviour is meant to be unchanged), so the operator only makes sense on fix and feature branches, chosen by the person running it.

**Constraints:**
- The eleven default operators' stable IDs and verdicts don't change; `REVERT_CHANGE` counts in its own `decl:REVERT_CHANGE#n` sequence, in hunk order.
- Line numbers in test output stay those of the new code for every line outside the hunk; inside the reverted hunk they can't, and a `/*line*/` directive after it restores the rest.
- `--revert` without `--diff` is an error.

**Design:**

1. **Hunks.** The diff reader keeps, per file, each hunk's old lines (from `git show <merge-base>:<path>`) and new line range, alongside the added-line set it already returns. A hunk is attributed to the declaration that encloses its first new line, or the first line after it for a pure deletion.
2. **Mutant.** One `mutation.Edit` replacing the hunk's new byte range with its old text (for a deletion, an insertion at the deletion point). Viability: the file with the edit applied must parse; a hunk spanning two declarations, or adding a whole one, is NOT VIABLE.
3. **Schemata form.** When both the old and new text are a sequence of complete statements in the same block, the form is `if _chimeraHit1(id) == 1 { <old> } else { <new> }`, followed by a line directive. Declarations in the new text that later statements use (`x := ...`) would go out of scope inside the `else`, so a hunk that declares names used after it isn't eligible and uses the classic engine. The type check and the existing per-site fallback catch everything else.
4. **Classic engine.** The general edit as `MutatedSource`, judged as any classic mutant, with the reaching tests of operator mutants on the hunk's lines when there are any, and the whole suite otherwise.
5. **Gap.** A survivor is `propagation` when it went through the schemata and its guard was reached ("TestA ran this with the change undone, but nothing it checks saw the difference: ..."), `input` when no test reached it ("no test runs the changed code"), and `unknown` from the classic engine with the reason.

**Decisions:**

### Why one mutant per hunk rather than per line or per function?

**Because a hunk is the unit a reviewer reads and an agent wrote.** Per line breaks compilation constantly (half a statement), and per function merges unrelated changes. `git diff -U0` hunks are the smallest regions that change together.

### Why opt-in?

**Because surviving is correct for refactors.** A rename or extraction changes no behaviour, so its reverts should all live; failing those runs would make the operator noise on half of all branches.

**Risks and Tradeoffs:**
- **Many NOT VIABLE hunks.** Agent changes often add a helper and its call in separate hunks; reverting the call alone compiles, reverting the helper alone doesn't. If more than half of Anvil's hunks are NOT VIABLE, the follow-up is reverting a declaration's hunks together.
- **Classic cost.** Each classic hunk costs a build (about 4 s on `internal/agent`). A large diff has dozens of hunks, a few minutes on top.

**Success Criteria:**
- [ ] Fixture: a fixed bug with a regression test gives a KILLED revert; the same fix without the test gives LIVED with the old and new text in the report; a statement hunk goes through the schemata and agrees with the classic engine under `--verify`; a hunk that adds a function is NOT VIABLE; a pure refactor's hunk lives.
- [ ] The eleven operators' stable IDs on the fixture are unchanged with `--revert`.
- [ ] On Anvil at `c2a02150` with `--diff 594006e4 ./internal/agent`, the run completes, and the share of NOT VIABLE hunks and the LIVED reverts are read and explained in the build note.

**Context Files:**
- `internal/diff/diff.go`: hunk parsing to extend with old text.
- `internal/mutation/find.go`, `mutant.go`: the operator, sites and general edits.
- `internal/schemata/rewrite.go`: the statement form and line directives.
- `internal/engine/gap.go`: the gap.
