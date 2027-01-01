# Contract: cleat-5424-wfe-close

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after all four SDK children have merged. One PR, READY, branch `feature/cleat-5424-wfe-close`. The body carries `Closes #5424` on its own line, with a plain hash.

## Consumes

The merged state of `cleat-5424-wfe-rust-arms`, `cleat-5424-wfe-csharp-arms`, `cleat-5424-wfe-java-resumable` and `cleat-5424-wfe-ts-resumable`: their inventory listings, their known-failure entries, and any escalation outcome.

## Delivers

1. **The design doc.** Rewrite `docs/design/cross-sdk-conformance.md:961-962`, the `durable-wait-for-event` and `durable-wait-for-event-resumable` rows, from the merged inventory:
   - which SDKs measure each identity, and with which method;
   - which SDKs are permanent departures: Go (#5181), plus Java and TypeScript plain, with their reasons;
   - the shared timeout issue, if any known failures cite it.

   Keep the row's citation columns (`:607`, `:425` style) unchanged. Other files cite these lines, so the edit is line-neutral.
2. **The sweep.**
   - `git grep -n '5424' -- tests/hostcalls docs scripts packages crates python-sdk` returns no live `pending … #5424` listing and no "no arm yet (cleat#5424)" comment. Historical mentions ("added by cleat#5424") are fine.
   - Quote the command and its output.
   - Remove any straggler a sibling left.
   - If the TypeScript child took the escalation route and its identity is still pending, it must be pending on the shared issue, not #5424. Otherwise this PR cannot close #5424: escalate.
3. **Integration check.**
   - Run all six legs on the merged tree, sharing one `CLEAT_HOSTCALLS_INVOCATION`, then the aggregate.
   - Every wait-for-event tuple is `pass`, `unsupported` (Go, Java and TypeScript plain), or a declared known failure citing the shared issue.
   - A leg this host cannot run is UNMEASURED, with the reason. For example, an earlier session found Java failing here with TeaVM class version 70. CI's hostcalls jobs then arbitrate.

## Files

- `docs/design/cross-sdk-conformance.md`
- Straggler `#5424` comments in `tests/hostcalls/runner/*.go`, `tests/hostcalls/guard/*.go`, `tests/hostcalls/inventory.json` (comment and reason text only)
- **Not:** arms, case files, SDK bindings.

## Coupling

All four SDK children are MEDIUM parents whose merged output this child describes. No sibling runs beside it.

## Verification

- `go test ./tests/hostcalls/... -count=1 -json`. Test and package fail events must both be 0.
- The six legs and the aggregate, as above, each with its result line. No database (`runner/doc.go:24`).
- **Known-positive for the sweep.** Before the cleanup, the grep must return at least one line on the pre-merge tree, e.g. `git show <foundation-base>:tests/hostcalls/guard/check_test.go | grep -c 5424` is non-zero. This shows the grep can see what it looks for.
- `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>` (docs and comments only, so no fragment), `python3 scripts/sdk-host-call-coverage.py --check`.
- After opening the PR, check that `closingIssuesReferences` is exactly #5424.
- **Sacrifice order.** At 2 h, drop the local Java, then the Rust, then the C# leg, leaning on CI. Never drop the Go, Python or TypeScript legs (tier 1, `tiers.yaml:522`).

## Not in scope

New arms, engine semantics, #5181, #5185.

## PR body and safety

As the parent contract requires: the per-SDK summary of the whole split, commands with their result lines, per-claim status, Deviations (the split, the Java and TypeScript permanent departures, the C# guest path, the missing `scripts/lint.sh` and `scripts/check-changelog.sh`), Not done, containers (none), public wording, `Signed-off-by:`, never merge on red.
