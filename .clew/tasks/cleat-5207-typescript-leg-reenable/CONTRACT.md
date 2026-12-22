serial-after: cleat-5164-5165-5166-expressibility

The QuickJS interrupt poll (`core:cleat_interrupt_requested`, dispatched from the bytecode loop) lands inside step brackets in 25 of 278 TypeScript tuples and its position is nondeterministic, so the TypeScript leg is withheld (cleat#5207). Owner decided 2026-12-22: fix in 0.8.0; the TypeScript tier-1 move (#4185) depends on the required `hostcalls (typescript)` leg. Base: current `develop` (includes S5-TS PR #5220 with the guest and the re-enable recipe in `de17770bc`, S6a, S4d).

## Scope

One of the three routes #5207 names (engine trace does not see the soft-kill poll; suite "ambient anywhere" declaration; TS runtime stops polling in a step), with tests and a negative control; re-enable the `hostcalls (typescript)` leg as `required` (inventory leg line, workflow job + `needs:` from `de17770bc`, skip-ledger legs file); the previously masked TypeScript departures handled (SDK fix or `known-failures.json` rows on #5211/#5218/#5219); the TypeScript leg, the other legs and the aggregate green on the PR; `TestGatedMilestoneRealTree` and the promotion bar green with the leg required. Done when: the TypeScript leg runs in the aggregate as required and passes, and the PR is green.

**Not:** other SDKs' rows/sections, the Go/Python/C# legs' traces, engine behaviour beyond the trace exemption if route (a), the design document beyond a rule, #4185 itself (its own task).

## Files

`engine/hostcalltrace*.go`, `engine/wasmtime_hostbudget.go`, `engine/component_cgo.go` (only if route (a)); `crates/cleat-js-plugin/`, `packages/cleat-ts/` (only if route (c) or a TypeScript SDK fix); `tests/hostcalls/guard/` (schema, applicability, check, tests), `tests/hostcalls/runner/` (leg, templates, optable, tests), `tests/hostcalls/cases/*.json` (only the TypeScript departures' cases), `tests/hostcalls/calls.json` and `tests/hostcalls/inventory.json` (TypeScript rows only), `tests/hostcalls/known-failures.json` (TypeScript rows only), `scripts/skip-ledger.d/hostcalls-typescript-leg.tsv` (new), `scripts/skip-ledger.d/hostcalls-typescript-arms.tsv`, `scripts/skip-baseline.txt` only if a new skip site appears, `scripts/sdk-host-call-coverage.py` and its baseline (TypeScript only), `.github/workflows/hostcalls.yml` (the `hostcalls-typescript` job and its `needs:` entry), `docs/design/cross-sdk-conformance.md` only if a rule needs it, `ABI.md` only if route (a) needs a sentence, `changelog.d/`, new test files (name each in the PR body).

## Parallel wave (coordinator, 2026-12-22)

Dispatched as slots free after the S5/S6/expressibility wave; shared hub files stay append-only in this task's own section and the coordinator resolves union merge conflicts at merge time: `tests/hostcalls/runner/`, `tests/hostcalls/guard/`, `tests/hostcalls/cases/`, `calls.json`/`inventory.json`/`known-failures.json` (TypeScript rows only), `scripts/skip-ledger.d/`, `scripts/skip-baseline.txt`, `.github/workflows/hostcalls.yml` (only the TypeScript job and `needs:`), `docs/design`/`ABI.md` cites. Do not edit another task's files or reformat shared files. Do not force-push or rebase over another PR's files.

## Tests and safety

Run all four hostcalls legs as the workflow does (go, python, csharp, typescript), the aggregate over the four artifacts, `go vet ./...`, the guard/runner tests and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. No dialect-gated tests expected; if one is added, run per dialect with only that DSN, read skips, add the skip-ledger fragment. Every new conditional skip needs its skip-ledger fragment and baseline line; a `known-failures.json` row needs the exact measured departures and a filed issue. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the chosen route against #5207 and the other legs' traces; the re-enable diff against `de17770bc`; each TS departure against its issue or fix.

## PR

READY; `Closes #5207`, `Refs #4193`, `Refs #4185`, `Refs #5211`, `Refs #5218`, `Refs #5219` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent.
