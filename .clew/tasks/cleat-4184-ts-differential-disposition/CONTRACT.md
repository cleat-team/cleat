# Contract: cleat#4184 — TypeScript sweep dispositions, CI wiring and rerun

The base is current `develop` (includes PR #5062's harness and Stage 1 corpus, `36ca2c08`). The PR targets `develop`. Read cleat#4184 (owner decision comment 2026-12-17), #4185, `task_state/cleat-4184-ts-differential-sweep-2/artifacts/plan.md` and `escalation.md` in full before planning.

## Scope

- F-post fixes in `packages/cleat-ts/builtins.ts` per P1–P5 (one original call first, stated predicate, equivalence argument, ≥2,000 seeded family agreeing in full, broad-class controls) for the common default shapes: Number#toLocaleString; Date#toLocale{,Date,Time}String; ASCII localeCompare; Date#toString/toTimeString/Date+1/Symbol.toPrimitive("default") and template interpolation's ` (Coordinated Universal Time)` suffix. Build/prelude/pin/scrub edits per plan if the file ships.
- Loud throws (G1–G7 wrapper form; `RangeError` `cleat: <method>: ...`) for option objects, locale arrays, non-default locale spellings/time zones, non-ASCII collation, and `new RegExp` `v`-flag set operations. No agreeing call changes. Per-spelling de-DE/tr guards not needed.
- V exception where (a)–(d) hold: exact pin, `DIVERGENCES.md` silent row, PR-body finding.
- CI wiring: remove `sweepwip`, `needNodeAtLeast(24)`, Node-absent skip fragment under `scripts/skip-ledger.d/`; rerun the full sweep under Node 24 and 26; pins in `sweepAccepted`/`sweepFixes`/`sweepVendorReported`; `DIVERGENCES.md`, `tiers.yaml`, changelog, workflow timeout projection only if Step 9 needs it.
- Never-cut mutants/tests from the plan (M1, M4, M10a, M15; M8b, M11, M12, M14, M16–M20 where applying; `TablesAreConsistent`, error-prelude/load-failure tests), red-before and restored.
- **Not:** Intl subset (#5131), `crates/**`, `packages/cleat-ts/package.json` and lock, other workflows, engine/other SDKs, design docs; Stage 2 only per the plan's cut order.

## Files

`packages/cleat-ts/builtins.ts`, `packages/cleat-ts/build.sh`, `packages/cleat-ts/DIVERGENCES.md`, `tests/typescript/typescript_sweep_test.go`, `tests/typescript/typescript_conformance_test.go`, `tests/typescript/testdata/conformance/sweep/`, `tests/typescript/testdata/conformance/sweep_builtins.ts`, `tests/typescript/testdata/sweep_npm/`, `cmd/cleat/build_ts.go`, `cmd/cleat/build_ts_test.go`, `tiers.yaml`, `.github/workflows/typescript-tier2.yml`, `.github/workflows/full-matrix.yml`, `scripts/skip-ledger.d/typescript-sweep-node24.tsv`, `changelog.d/4184-*.md`. Nothing else without a recorded deviation.

## Tests and safety

- F-post blocks: predicate, seeded family agreement, controls; mutants per the plan (M1, M4, M10a, M15 and the applicable others) red then restored. Run the sweep under Node 24 and 26 and record the commands, counts and pins. Read any skips and add the skip-ledger fragment; before the first push run the repo's tree-scanning guards (testdata fixtures, t.Skip/skip-ledger, docs consistency, workflow guards) and regenerate `full-matrix.yml` with `scripts/ci-path-groups.py --write` if edited.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials.
- Reviewers read: each disposition against the owner decision and the plan's rules; no agreeing call changed (G1–G7); the seeded families and controls; DIVERGENCES/tiers rows; CI wiring and skip-ledger; nothing from the Not list.

## Other

- `Refs #4184` and `Refs #4185` on their own lines; `Closes nothing.`; READY PR; body with summary, differences table + dispositions, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
serial-after: cleat-4421-maymorestack-ci

The line above is the preflight allowance only for the in-flight 4421 task's broad `github/workflows/` pattern; its branch edits only `.github/workflows/engine-stack-move.yml`, not the two workflow files this task may edit (`typescript-tier2.yml`, `full-matrix.yml`). Do not hold on its files.
