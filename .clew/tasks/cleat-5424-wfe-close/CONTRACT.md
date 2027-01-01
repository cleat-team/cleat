# Contract: cleat-5424-wfe-close

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-csharp-arms`, `cleat-5424-wfe-java-resumable` and `cleat-5424-wfe-ts-resumable` have merged (the foundation is already below them). One PR, READY, branch `feature/cleat-5424-wfe-close`. The body carries `Closes #5424` on its own line, with a plain hash.

Budget: about 2-4 h, mostly the six-leg integration run.

## Consumes

The merged state of the three SDK children and the foundation:
- their inventory listings;
- their known-failure entries;
- TypeScript's ABI.md record, if one was made.

## Delivers

1. **The design doc.** Rewrite `docs/design/cross-sdk-conformance.md:961-962`, the `durable-wait-for-event` and `durable-wait-for-event-resumable` rows, from the merged inventory. The rows say:
   - which SDKs measure each identity, and with which method;
   - for the plain wait, the two routes (`via: inert` and `via: handler`) and why the inert route exists (the defer phase services no update);
   - which SDKs are permanent departures: Go (#5181), plus Java and TypeScript plain (cleat#4539 retired the import there);
   - the shared timeout issue, if any known failure cites it.

   Keep the rows' citation columns unchanged. Other files cite these lines, so the edit must be line-neutral.
2. **The sweep.**
   - `git grep -n '5424' -- tests/hostcalls docs scripts packages crates python-sdk ABI.md` must return no live `pending … #5424` listing and no "no arm yet (cleat#5424)" comment. Historical mentions are fine.
   - Quote the command and its output, and remove any straggler.
   - If any identity is still pending on #5424, this PR cannot close the issue: escalate.
3. **Integration check.**
   - Run all six legs on the merged tree, sharing one `CLEAT_HOSTCALLS_INVOCATION`, then the aggregate.
   - Every wait-for-event tuple reads one of: `pass`; `unsupported` (Go, Java and TypeScript plain); or a declared known failure citing the shared issue.
   - A leg this host cannot run is UNMEASURED, with the error line (Java's TeaVM class version 70 was seen here by an earlier session). CI's hostcalls jobs then arbitrate.

## Files

- `docs/design/cross-sdk-conformance.md`
- Straggler `#5424` comments and reason text in `tests/hostcalls/runner/*.go`, `tests/hostcalls/guard/*.go` and `tests/hostcalls/inventory.json`.
- **Not:** arms, case files, SDK bindings, `ABI.md`.

## Coupling

- The three SDK children are MEDIUM parents whose merged output this child describes.
- The foundation is LOOSE, reached through them.
- No sibling runs beside this child.

## Verification

- `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0.
- The six legs and the aggregate, as above, each with its result line. No database (`runner/doc.go:24`).
- **Known-positive for the sweep.** Before the cleanup, the grep returns at least one line on a pre-merge tree: `git show 2eee868f4:tests/hostcalls/guard/check_test.go | grep -c 5424` must be non-zero.
- `make lint` and `make guards`.
- `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`. Docs and comments only: `no-changelog:`.
- `python3 scripts/sdk-host-call-coverage.py --check`.
- After opening the PR, `closingIssuesReferences` must be exactly #5424.
- **Sacrifice order.** At 2 h, drop the local Java, then the C#, then the Rust leg, and lean on CI. Never drop the Go, Python or TypeScript legs (tier 1, `tiers.yaml:522`).

## Not in scope

New arms, engine semantics, #5181, #5185.

## PR body and safety

- As the parent contract requires: the per-SDK summary of the whole split, each command with its result line, per-claim status, and Not done.
- Deviations D1-D5 from the DAG description, plus the missing `scripts/lint.sh` and `scripts/check-changelog.sh`.
- Containers: none.
- Public wording. `Signed-off-by:`. Never merge on red.
