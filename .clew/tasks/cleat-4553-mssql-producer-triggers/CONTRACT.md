# Contract: cleat-4553-mssql-producer-triggers: cleat#4553 SQL Server producers, the triggers — migration 031

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- A new `migrations/mssql/031_*.sql` (PINNED; re-confirm at the head), the producer tests beside the SQL Server store, one `changelog.d/4553-*.md` fragment.
- **Not** the read or route, the sweeper/setter (032), the enable/disable endpoints, any other dialect, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any applied migration, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **Containers: at most two database containers for this task at once; remove every container you created before the final push; `docker ps -a` before/after in the PR.** A previous task left three stale `cleat4318-*` containers; none may be left behind now.
- A test that waits has a bounded timeout and prints what it was waiting for; an open transaction is closed on every exit path. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests with ONLY the SQL Server DSN set, the skips read, the `scripts/skip-ledger.d/` fragment in the same commit, `scripts/check-migration-versions.sh`, the migration guards (including the citation guard), and `python3 scripts/check-changelog-fragments.py`. A guard you did not run is UNMEASURED.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4553` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the pinned migration number and the state it was pinned against; which mechanism writes the rows (trigger vs explicit) and why; the slice-1 test list with red mutants; the skip names; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 240-minute implementation limit; over 210 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4553-mssql-producer-triggers`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
