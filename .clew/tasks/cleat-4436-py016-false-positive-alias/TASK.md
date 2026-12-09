cleat#4436: PY016 stops warning on a default-argument clock call (a build-time constant) and stops missing a clock reached through a two-hop alias

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `python-sdk/cleat_sdk/vet.py` (`RealTimeClockChecker`, PY016) and `python-sdk/tests/test_vet_monotonic_clock.py`, one `changelog.d/` fragment if the repo's rules count the analyzer's behaviour (say which). It must not run beside another task or pull request changing those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4436 (two defects in one checker): PY016 (`python-sdk/cleat_sdk/vet.py:57`, checker :831-951) warns on a real-time clock reached from an entry point. **False positive:** a default argument `def f(t0=time.monotonic())` is warned, because `_check_function` (:929-933) sets `_depth` and calls `generic_visit(node)`, which traverses `ast.arguments`/defaults — but **a default is evaluated when the function is defined, at componentize-py build time**, exactly like the module-level call the checker already treats as a build-time constant (:868-870). **False negative:** `from time import perf_counter` is recorded (:864-867), then `clock = perf_counter` is **skipped** because the pre-pass (:871-880) only accepts an `ast.Attribute` value, not an `ast.Name`; a later `clock()` hits `visit_Name` (:949-951) with `clock` absent from `_functions`, so nothing is warned — a clock two hops from the import runs unpoliced.

**Read at your head, and quote what you find:** the rule's comment (:842-846), the build-time-constant branch (:868-870), the alias pre-pass (:871-880), `_check_function` (:929-933) and `visit_Attribute`/`visit_Name` (:941-951); the tests `monkey-level call` (:212-222) and the one-hop module-level reference (:225-248).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4436` on a line of its own, whose body says "Closes nothing."**

1. **The default-argument case stops warning:** visit only the function's **body**, not its arguments/defaults, so a default that evaluates a clock at definition time is a build-time constant like the module-level call. Keep a module-level clock call warned (it is: quote the existing test).
2. **The two-hop alias warns:** a `Name` whose value is already a recorded clock function chains — `clock = perf_counter` after `from time import perf_counter` followed by `clock()` must warn, in the file's own order. State how deep the chain is followed (one hop, or recursively) and what a cycle or an unknown name does.
3. **Tests, each falsified by a named mutant (red test names in the PR body):**
   - default-argument clock → **no** PY016. **Mutant: restore the full visit → red.**
   - two-hop alias call → PY016. **Mutant: the pre-pass accepts only `Attribute` (today) → red.**
   - the existing monkey-level and module-level cases stay exactly as they are (quote both).
4. **Changelog:** `changed:` if the analyzer's output changes (a false positive removed, a false negative added); say which.

**Not for this task:** other PY codes; the forbidden-API checker's scope; the Go `cmd/cleat` vet path; any migration.

## Acceptance

- The default argument is not warned, the two-hop alias is warned, the existing cases are unchanged, and each mutant is red and named; the chain depth and edge behaviour are stated.
- The Python SDK's own tests and the vet entry point's tests run; the docs that describe PY016 are updated if they claim the old behaviour (quote).
- Nothing is promoted or deployed.

CONTRACT.md is binding where this file and it disagree.
