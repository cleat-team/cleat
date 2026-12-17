cleat#4184: dispose the TypeScript sweep differences (default-shape fixes, loud throws), wire CI and rerun

## Why this task exists

PR #5062 (merged 12-15, `36ca2c08`) landed the TypeScript-vs-Node differential sweep harness and Stage 1 corpus behind the `sweepwip` build tag, with 47 differing cases recorded in the class-E escalation (`task_state/cleat-4184-ts-differential-sweep-2/artifacts/escalation.md`, `plan.md`). **Owner decision 2026-12-17** (comment on cleat#4184):
- **Loud throw by design** for the E shapes (option objects, locale arrays, non-default locale spellings/time zones, non-ASCII collation, `v`-flag set operations in `new RegExp`) — no silent rows.
- **Ship the planned F-post fixes for the common default shapes** — Number#toLocaleString defaults, Date#toLocale{,Date,Time}String defaults, ASCII `localeCompare`, and Date#toString/toTimeString/Date+1/Symbol.toPrimitive("default") / template interpolation's missing ` (Coordinated Universal Time)` suffix.
- Per-spelling `de-DE`/`tr` guards are not needed under the throw rule. Silent rows remain only under the plan's V exception. An Intl subset / real Intl is follow-up **#5131**, not this task.

This task implements the disposition, removes the gate, wires CI and reruns.

## For this task

Read cleat#4184 (the owner decision comment), #4185, `task_state/cleat-4184-ts-differential-sweep-2/artifacts/plan.md` in full (binding rules D/P/L/T, F-post P1–P5, wrapper guards G1–G7, the never-cut list, Step 5 dispositions, Step 7 mutations, Step 8 docs, Step 9 full runs/CI), `artifacts/escalation.md` (the 47 rows and the E list), and the merged tree from PR #5062 (`tests/typescript/typescript_sweep_test.go`, `tests/typescript/testdata/conformance/sweep/`, `tests/typescript/testdata/sweep_npm/`, `packages/cleat-ts/{build.sh,DIVERGENCES.md}`) before planning.

Then:
- **F-post fixes** in `packages/cleat-ts/builtins.ts` per P1–P5 (original called once first; stated predicate; equivalence argument; seeded ≥2,000-input differential family agreeing in full; controls inside the method's broad class): `Number#toLocaleString` default shape; `Date#toLocaleString`/`toLocaleDateString`/`toLocaleTimeString` default shape; ASCII `localeCompare`; `Date#toString`, `toTimeString`, `Date + 1`, `Date[Symbol.toPrimitive]("default")` and template interpolation's ` (Coordinated Universal Time)` suffix. Follow the plan's `build.sh` prelude import/define/pin and `CLEAT_TS_BUILTINS_OFF` scrub-list edits if `builtins.ts` exists.
- **Loud throws** for the E shapes: option objects, locale arrays, non-default locale spellings and time zones, non-ASCII collation, and `new RegExp` `v`-flag set operations — the plan's G1–G7 wrapper form (`RangeError`, message starts `cleat: <method>: `, names the row), changing no agreeing call.
- **V exception** where (a)–(d) hold (e.g. a regex literal with `v`-flag set operations: no call site/interception): exact pin + `DIVERGENCES.md` silent row + PR-body finding per the plan.
- **Wire CI and pin:** remove the `sweepwip` tag; `needNodeAtLeast(24)`; add the Node-absent skip in `scripts/skip-ledger.d/`; run the full sweep under Node 24 and 26 after fixes and record every pin in `sweepAccepted`/`sweepFixes`/`sweepVendorReported`; update `DIVERGENCES.md` and `tiers.yaml`'s sentence; changelog; the workflow timeout projection only if Step 9 shows it is needed.
- Mutants/tests from the plan's never-cut set (M1, M4, M10a, M15; M8b, M11, M12, M14, M16–M20 where they apply; `TablesAreConsistent`, error-prelude/load-failure tests), red-before and restored.
- **Not:** the Intl subset (#5131), `crates/**`, `packages/cleat-ts/package.json`/lock, other workflows, engine/other SDKs, the design; Stage 2 expansions may be cut only as the plan's Stage-2 cut order allows, listed under Not done.

## Acceptance

- `Refs #4184` and `Refs #4185` on their own lines; `Closes nothing.`; READY PR; body with the case list, differences table and dispositions (F-throw/F-post/loud/V), verification (red-before per fix/mutant, Node 24/26 runs), Deviations (or none), Not done; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
