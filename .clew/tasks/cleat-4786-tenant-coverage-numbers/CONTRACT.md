# Contract: cleat-4786-tenant-coverage-numbers: cleat#4786: the tenant-coverage numbers reconcile and are guarded

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `docs/reference/multi-tenancy.md`, `SECURITY.md`, `docs/contributor/plugins/plugin-contract.md`, `engine/the_documented_tenant_coverage_is_measured_test.go` (or a sibling), one `changelog.d/` fragment only if behaviour ships.
- **Not** any change-feed page (`docs/reference/change-feed.md`, `docs/design/change-feed.md`), any migration, any RLS policy, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every number is MEASURED at the head with the command that derives it (READ/MEASURED/UNMEASURED labels).**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `scripts/check-doc-consistency.sh`, `python3 scripts/check-plan-references.py`, `go test ./engine/` for the guard, and the doc guards. A guard you did not run is UNMEASURED.
- **This task needs no container beyond what its tests require; state in the PR (with `docker ps -a` before/after) what you created.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4786` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the derivation command and its output; the three documents' before/after; the guard's mutant with its red name; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4786-tenant-coverage-numbers`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
