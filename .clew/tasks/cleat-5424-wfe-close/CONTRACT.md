# Contract: cleat-5424-wfe-close

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-csharp-arms`, `cleat-5424-wfe-java-resumable` and `cleat-5424-wfe-ts-resumable` have merged (the foundation is already below them). One PR, READY, branch `feature/cleat-5424-wfe-close`. The body carries `Closes #5424` on its own line, with a plain hash.

Budget: about 2-4 h, mostly the six-leg integration run.

## Consumes

The merged state of the three SDK children and the foundation:
- their inventory listings, including which identities stayed `listed pending` on the shared timeout issue (Deviation D4);
- their known-failure entries;
- TypeScript's route (A: armed and covered; B: unarmed and pending on the shared issue).

## Delivers

1. **The design doc.** Rewrite `docs/design/cross-sdk-conformance.md:961-962`, the `durable-wait-for-event` and `durable-wait-for-event-resumable` rows, from the merged inventory. The rows say:
   - which SDKs measure each identity, and with which method;
   - for the plain wait, the two ops (`wait_for_event`, the inert route; `wait_for_event_in_handler`, the handler route), and why the inert route exists (the defer phase services no update);
   - which SDKs are permanent departures: Go (#5181), plus Java and TypeScript plain (cleat#4539 retired the import there);
   - which SDKs' identities are `listed pending` on the shared timeout issue rather than `covered`, and why: a known failure on a required credit keeps an identity pending (§7.5), and on TypeScript an SDK-produced departure cannot be a tier-1 entry at all.

   Keep the rows' citation columns unchanged. Other files cite these lines, so the edit must be line-neutral.
2. **The sweep.**
   - Run `git grep -n '#5424' -- tests/hostcalls docs/design scripts packages crates python-sdk ABI.md`. It must return no live `pending … #5424` listing or `expected_unsupported` reason, and no "no arm yet (cleat#5424)" comment. Historical mentions are fine.
   - Quote the command and its output, and remove any straggler.
   - Every wait-for-event identity must read `covered`, `permanent:`, or `listed pending` on an issue other than #5424. If any is still pending on #5424, this PR cannot close the issue: escalate.
3. **Integration check.**
   - Run all six legs on the merged tree, sharing one `CLEAT_HOSTCALLS_INVOCATION`, then the aggregate.
   - Every wait-for-event tuple must read one of:
     - `pass`;
     - `unsupported` (Go, Java and TypeScript plain; TypeScript resumable on route B);
     - a declared known failure on a tier-2 SDK, citing the shared issue or a C# issue, with its identity `listed pending` on that issue.
   - The aggregate must report no `covered with a known failure`.
   - A leg this host cannot run is UNMEASURED, with the error line (an earlier session saw Java's TeaVM class version 70 fail here). CI's hostcalls jobs then arbitrate.

## Files

- `docs/design/cross-sdk-conformance.md`
- Straggler `#5424` comments and reason text in `tests/hostcalls/runner/*.go`, `tests/hostcalls/guard/*.go` and `tests/hostcalls/inventory.json`
- **Not:** arms, case files, SDK bindings, `ABI.md`, `known-failures.json`.

## Coupling

- The three SDK children are MEDIUM parents whose merged output this child describes.
- The foundation is LOOSE, reached through them.
- No sibling runs beside this child.

## Verification

- `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0.
- The six legs and the aggregate, as above, each with its result line. No database (`runner/doc.go:24`).
- **Known-positive for the sweep.** Before the cleanup, the grep must find at least one line on a pre-merge tree: `git show 2eee868f4:tests/hostcalls/guard/check_test.go | grep -c '#5424'` must be non-zero.
- `make lint` and `make guards`.
- `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`. The PR is docs and comments only, so `no-changelog:`.
- `python3 scripts/sdk-host-call-coverage.py --check`.
- After opening the PR, `closingIssuesReferences` must be exactly #5424.
- **Sacrifice order.** At 2 h, drop the local Java leg, then C#, then Rust, and lean on CI for them. Never drop the Go, Python or TypeScript legs (tier 1, `tiers.yaml:522`).

## Not in scope

New arms, engine semantics, the TypeScript timeout policy, #5181, #5185.

## PR body and safety

- As the parent contract requires: the per-SDK summary of the whole split, each command with its result line, per-claim status, and Not done.
- The Deviations D1-D6 from the DAG description, plus the missing `scripts/lint.sh` and `scripts/check-changelog.sh`.
- Containers: none.
- Public wording. `Signed-off-by:`. Never merge on red.
