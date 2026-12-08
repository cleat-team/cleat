# Contract: cleat-4838-mysql-truncated-compaction-state: cleat#4838: MySQL's truncated compaction state loads with the wrong first retained step

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/mysql_ops.go` (`MySQLStore.LoadCompactionState`), tests beside it (a per-store past-the-cap case and the mutation), one `changelog.d/4838-*.md` fragment.
- **Not** the candidate query / refusal agreement (#4318-2), `engine/compaction.go`'s algorithm, the PostgreSQL/SQL Server loaders, any migration, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **Containers: at most two database containers for this task at once; remove every container you created before the final push; `docker ps -a` before/after in the PR.**
- A test that waits has a bounded timeout and prints what it was waiting for; an open transaction is closed on every exit path. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./engine/` with ONLY the MySQL DSN set, the skips read, the `scripts/skip-ledger.d/` fragment in the same commit, and the guards. A guard you did not run is UNMEASURED.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4838` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the #188 evidence; the before/after numbers on MySQL; the mutant with its red name; the skip names; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4838-mysql-truncated-compaction-state`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
