# Contract: cleat-4550-audit-details-sealed: cleat#4550: audit `details` under payload encryption

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `plugins/auditlog/` (the `record_event` path, insert/migration only if the shape needs one), the sealing helper/accessor (`engine/encryption.go` or the sanctioned equivalent), `cmd/cleatctl/audit*` and the audit query route if a reader must decrypt, `docs/explanation/security-model.md`, the audit-log documentation, tests, one `changelog.d/4550-*.md` fragment if a behaviour change ships.
- **Not** `record_event`'s actor semantics (#4543), sealed-state search (#3776), the run payload/query-state path, any migration without the shape saying so first, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for; an open transaction is closed on every exit path. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, the plugin's and per-dialect tests with skip-ledger fragments, the doc guards (`scripts/check-doc-consistency.sh`, `python3 scripts/check-plan-references.py`), and the changelog guard. A guard you did not run is UNMEASURED.
- State in the PR, with `docker ps -a` before/after, every container you created for the per-dialect tests and that you removed only those.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4550` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the blast-radius list with file:line; the chosen shape and the cipher-access justification; the encryption-on test and mutant with red names; the doc statement of what ships; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 210-minute implementation limit; over 180 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4550-audit-details-sealed`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
