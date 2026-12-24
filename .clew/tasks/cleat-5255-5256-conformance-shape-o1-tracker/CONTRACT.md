serial-after: cleat-5253-durable-defer-stop-decode (#5253 may also touch `packages/cleat-ts/index.ts`, `tests/typescript/`, `tests/hostcalls/inventory.json` and `tests/hostcalls/known-failures.json` if it adds a conformance tuple; this task is declared serial-after it, so whichever PR opens second waits at create_pr for the first to merge, and the coordinator resolves any union conflict on those files).

S1 and S4 of the 0.8.0 hostile review (cleat#5255, cleat#5256): the `u64` shape assertion accepts quoted and negative numbers, and the O1 known-failure carve-out cites closed #4537 while open #5185 is the tracker (design counts one pending identity, tree has three). Base: current `develop` (includes #5252). Owner disposition 2026-12-24: fix before RC1.

## Scope

Tighten `shapeHolds` (`tests/hostcalls/runner/leg.go`) per #5255 with negative controls, and handle the TypeScript `random` tuple this exposes (fix #5219 or declare it expected_unsupported pending #5219); re-point O1's tracker from #4537 to #5185 across ABI.md, known-failures.json, inventory.json, case cites, the design doc and the ledger test fixtures, with the design's three-identity/six-tuple count and #4185's acceptance recorded. Done when the shape controls pass, the TypeScript leg and the ledger guard are green with the new tokens, and the PR is green.

**Not:** O1's actual fix, the changelog fragments (the docs task owns them), other TS conformance issues, other hostile-review findings.

## Files

`tests/hostcalls/runner/leg.go` and its tests, `tests/hostcalls/cases/durable-random.json` only if the plan needs it, `packages/cleat-ts/index.ts` and `tests/typescript/` only if #5219 is fixed (name files in the PR body), `tests/hostcalls/inventory.json` (TypeScript random row if touched; python/csharp await-child rows), `tests/hostcalls/known-failures.json` (the 12 #4537 entries), `ABI.md`, `docs/design/cross-sdk-conformance.md`, `tests/hostcalls/cases/durable-await-child.json`, `tests/hostcalls/guard/ledger_test.go` (and `ledger.go` only if a fixture/rule needs it), `changelog.d/` only if shipped code changed, new test files (name each in the PR body). NOT `changelog.d/4193-s4c-k2-wait-cases.md` (docs task).

## Parallel wave (coordinator, 2026-12-24)

Runs with four sibling hostile-review fix tasks (#5253 crates/engine/tests, #5254 CI, #5257 wasm, #5258/#5259 docs). Files are disjoint except shared hub files append-only; coordinator resolves union conflicts. Do not edit another task's files or reformat shared files.

## Tests and safety

Run the runner tests and the new shape controls, the guard tests, the hostcalls legs affected (report legs this machine cannot run UNMEASURED with the reason), `go vet ./...`, and the tree-scanning guards before the first push. Mutations per changed rule, red for its own reason and restored by content. No dialect-gated test expected; if one is added, run per-dialect with only that DSN, read skips, add the skip-ledger fragment. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral containers removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the shape controls (quoted, negative, >MaxInt64); the TS random handling; the #4537→#5185 re-point line-by-line with the token rule; the design counts.

## PR

READY; `Closes #5255`, `Closes #5256` (+ `Closes #5219` if fixed), `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
