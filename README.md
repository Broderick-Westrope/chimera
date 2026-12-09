# Chimera

Chimera is a mutation tester for Go that compiles every mutant of a package into one test binary and switches them on one at a time at run time. A mutant costs a test run, not a compile, a link and a test run, and each mutant runs only the tests that actually reach it, fastest and most-killing first.

On Anvil's `internal/agent` package (760 tests, a 5,400-line branch, 413 runnable mutants) a run takes 4-5 minutes on an M-series laptop, and the rewritten suite runs at 1.03x the original's time. gremlins v0.6.0 needed eleven CI jobs of 5-22 minutes each for the same diff, and reported no survivors where Chimera found two that survive the full suite under a plain rebuild.

## Usage

```sh
go install github.com/Broderick-Westrope/chimera/cmd/chimera@latest

chimera run ./...                          # every mutant in the module
chimera run --diff origin/main ./...       # only lines the branch added
chimera run --mutant 'internal/agent/chief.go:coordinator.isChief:INVERT_LOGICAL#2'
chimera run --diff origin/main --verify 200 --json report.json ./...
```

It exits 1 when any mutant is LIVED, NOT COVERED or FLAKY, so it can gate CI. `chimera run -h` lists every flag.

## How it works

1. **Find mutants.** The same eleven operators, meanings, stable IDs (`path:decl:OPERATOR#n`) and statuses as [gremlins](https://github.com/go-gremlins/gremlins), so results compare one to one. Replacements that wouldn't compile (`-` on strings, integer division by a constant zero) are NOT VIABLE without building anything.
2. **Rewrite.** Each operator becomes a call to a small generic helper, or a one-line `if` for statements, that does the original thing unless its mutant is the active one. Every operand is evaluated exactly as often as before, `&&` and `||` keep short-circuiting, and no newlines are added, so line numbers in test output don't move. The rewrite goes to an `-overlay`; your files are never touched.
3. **Type-check, then build once.** The rewritten package is type-checked in process. A site that doesn't check, or that the compiler later rejects, falls back to the classic engine.
4. **Trace.** Each test runs alone against the rewritten binary and records the exact mutants it reaches. That's per mutant, not per line, and it reaches switch cases Go's coverage can't.
5. **Judge.** A mutant tries its 3 cheapest reaching tests, then the next 12, then the rest, where cheap means fast and good at killing so far. A failure only counts once the failing test fails again alone with the mutant on; tests that only fail together are split up, and a stuck mutant is told apart from a busy machine by its CPU time.
6. **Check itself.** `--verify N` re-judges a stratified sample by rebuilding the package with each mutant applied plainly, the way gremlins does, and fails the run on any disagreement.

## Assumptions

- Tests that start child processes pass their environment on; a child given a fresh `cmd.Env` runs unmutated code.
- Chimera must be built with a Go toolchain at least as new as the module it tests.
- `--diff` reads `git diff`, so files git doesn't track yet aren't in scope.
- Unix only (process groups).
