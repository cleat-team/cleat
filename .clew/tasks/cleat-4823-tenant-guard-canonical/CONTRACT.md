# Contract: cleat-4823-tenant-guard-canonical: cleat#4823: canonical tenant-name guards and the drop plan's parsed id

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/mysql_store.go` (the three tenant-database functions and their comments), `engine/mssql_store.go` (the tenant-pool functions and the session-context comment), `cmd/cleat-worker/api_admin_drop_plan.go`, only if the caller audit requires it `cmd/cleat-worker/api_admin.go` / `server.go` (canonicalise at the HTTP boundary, as #3012 did), tests beside each, `docs/reference/` only where the tenant-name rule is stated, one `changelog.d/4823-*.md` fragment.
- **Not** any migration, the drop-plan feature, the default-tenant seeding, the store-factory interface, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for. An open transaction is closed on every exit path.
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit.
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, the per-dialect runs, and the guards this slice trips (`scripts/check-skips.sh`, `python3 scripts/check-changelog-fragments.py`, the doc-comment guard). A guard you did not run is UNMEASURED.
- **State in the PR, with `docker ps -a` before/after, every container you created for the per-dialect tests and that you removed only those.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4823` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft. The issue is closed only when the alert is dismissed after merge.
- The body carries: the caller audit with file/line evidence; the per-sink test and mutant list with red names; the demonstration that canonical inputs behave identically; each command with its result line; the per-claim status; the dismissal text and who dismisses; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4823-tenant-guard-canonical`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs and record each deviation.
- **Merge is by the agent** (merge policy `agent`).
