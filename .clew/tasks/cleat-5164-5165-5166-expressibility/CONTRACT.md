serial-after: cleat-4193-s4-k2-k4-go-python

The three hostcalls harness/guard expressibility gaps from #4193 (#5164, #5165, #5166), owner-prioritised for 0.8.0. Dispatched after S4 (so its K2/K4 case files are updated in the same task) and before S5.

## Scope

Schema + runner support for payload/response size limits (#5164), a way to leave the default promise/child stores out (#5165), and a legal per-ABI declaration for a fetch row (#5166); the case-file updates replacing the na entries that cited these issues; the fetch case/row flip if the rules allow; design-doc updates. No engine behaviour change (setting/restoring MaxWasmStringLen is harness-side).

## Files

`tests/hostcalls/guard/` (schema, applicability, check, tests), `tests/hostcalls/runner/` (leg, exec, stores, tests), `tests/hostcalls/cases/*.json` (the K1 and K2/K4 files carrying the na entries), `tests/hostcalls/calls.json` and `tests/hostcalls/inventory.json` (fetch row/identity only), `docs/design/cross-sdk-conformance.md`, `scripts/skip-ledger.d/`, `scripts/skip-baseline.txt` only for new conditional skips, plus new files the plan requires (name them in the PR body).


## Parallel wave (coordinator, 2026-12-21)

This task is dispatched together with `cleat-4193-s5-rust-guest`, `cleat-4193-s5-java-guest`,
`cleat-4193-s5-typescript-guest` and `cleat-4193-s6-csharp-migrate` — the owner's instruction to run
the post-S4 work in parallel. Every task branches from `develop` after S4 and edits only its own
files. They share these files and will meet as merge conflicts when a sibling merges first; the
coordinator resolves those by union at merge time. Keep this task's changes to them in its own
section/fetch row only and append-only:

- `tests/hostcalls/inventory.json` — the `fetch` listing only; do not touch other identities or
  another SDK's block.
- `tests/hostcalls/calls.json` — the `fetch` row only.
- `tests/hostcalls/runner/` (incl. `optable.go`) and `tests/hostcalls/guard/` — the S5/S6 tasks add
  their own SDK key to `OptTable` and touch these dirs only if a fixture needs it; keep edits to
  `optable.go` additive and do not change the go/python keys' meaning.
- `tests/hostcalls/cases/` — S6 edits case files for the C# migration at the same time; touch only
  the `na` entries this task replaces (and any new fetch case file), nothing else.

Do not edit another task's files or reformat shared files. If the merge phase reports a conflict
with the base, leave it to the coordinator — do not force-push or rebase over another PR's files.

## Tests and safety

Run both legs as the workflow does, the aggregate over both artifacts, `go vet ./tests/hostcalls/...`, the guard/runner tests and all repo tree guards; report unrun checks UNMEASURED with reason. No dialect-gated tests expected. Every new conditional skip needs its ledger fragment and baseline line.

## PR

READY; `Closes #5164`, `Closes #5165`, `Closes #5166` (or `Refs` where partial), `Refs #4193`; Summary, Verification, Deviations, Not done; trailers contiguous and last. Merge by the agent; never merge on red.
