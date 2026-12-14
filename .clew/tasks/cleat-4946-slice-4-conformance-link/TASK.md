cleat#4946 slice 4: link the conformance suite to the capability set — demonstrated, failed, unmeasured

**Scope, first line: the conformance link from `docs/design/tier-capabilities.md` §10; no new capability ids.**

## Why this task exists

Slices 1-3 landed the registry, the validator and admission; slice 5 landed the component reader. The remaining slice is §10's link: the suite is what a second implementation runs, the capability set is what it declares, and nothing today connects them.

## For this task

1. Tag each `tests/contractsuite` scenario with the capability ids it exercises. A tag is **metadata beside the scenario** (a table in the package, or a per-test var) — the scenario stays black-box and asserts nothing about tables.
2. Build the reporting tool: given a suite run's results and an advertised set (a served form or a file form), report each advertised id as **`demonstrated`** (a passing tagged scenario), **`failed`** (a tagged scenario failed), or **`unmeasured`** (no scenario carries the tag). Print the `unmeasured` ids as a table.
3. Exit status per §10: **0** if nothing failed (unmeasured ids are printed, not fatal), **1** if any tagged scenario failed, **2** under `--require-demonstrated` when any id is unmeasured. Guarantee ids are demonstrated by the tagged scenarios here, not by the per-workflow validator (D12).
4. Tests: the three states from a synthetic result set (known-positive: an id with no tag is `unmeasured`; a failed tagged scenario is `failed`; `--require-demonstrated` turns the first into exit 2). Red-before for each.
5. Say in the tool's `--help` and in the design doc's §10 what the tool is **given**: a result file plus a form; it holds no served form of its own (the R4 row's caveat) and does not apply R4 unless a served form is passed to it — state which you chose.

## Not for this task

- New capability ids, registry changes, or admission changes (slices 1-3).
- Changing what any scenario asserts.

## Acceptance

- `Refs #4946`. A changelog fragment or `no-changelog: tooling behind the conformance link` with the reason.
- The body carries: the tagging shape, the three states with their tests and red-before, the exit-status table, Deviations (or "none"), Not done.
- The suite's own tests still pass; the tool runs on a real suite result file from CI or a recorded one.

CONTRACT.md is binding and wins where this file and it disagree.
