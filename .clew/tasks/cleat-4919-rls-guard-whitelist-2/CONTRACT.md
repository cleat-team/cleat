# Contract: cleat-4919-rls-guard-whitelist-2: the guard flags in-statement set_config (cleat#4919 guard half, re-cut)

The base is current `develop` (it contains the #4919 fix, #4923). The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/postgres_rls_reachability_test.go`; comment-only edits to `engine/adaptive_flush.go:304-306`, `engine/flush.go:168-172`/`:436-442`, the fence test header, the guard comment at `1115-1124`, and prose edits in `IMPROVEMENT-PLAN.md` (the bullet at `:7016-7019` and the superuser sentence at `:7006-7007`).
- Edits outside this list must be declared under Deviations or Not done, never made silently.
- **Not** any semantic code change (comments only), `.github/workflows/`, `go.mod`/`go.sum`, the dogfood box. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A mutation (the whitelist restored; the pre-#4923 flusher restored) is made in a scratch copy or your own worktree, shown red, reverted before the commit. Commit the prose edits before mutating.
- Before the FIRST push: `go test ./engine -run 'RLS|Reachab|Disagree'`; the guard itself; the repo's guards. A check you did not run is UNMEASURED.
- **This task needs the suite's Postgres**; start nothing else.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the red/green evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4924` on a line of its own** (the guard-whitelist issue, in milestone 0.7.2). READY, not a draft.
- The body carries: what was deleted; the inverted self-test's red (whitelist restored) and green; the guard's red with the pre-#4923 flusher and green on develop; the header change; the prose sites; Deviations (including the `IMPROVEMENT-PLAN.md:7006-7007` edit); Not done (including `IMPROVEMENT-PLAN-CLOSED.md:371`); containers.
- `no-changelog: test and comment changes only, no shipped behaviour changes` on a line of its own.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4919-rls-guard-whitelist-2`** and nothing else. **Merge is by the agent.**
