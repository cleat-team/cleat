# Contract: cleat-4176-worker-config-table-generated: cleat#4176: the worker-config flag table is generated and guarded

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- A new generator under `scripts/`, `docs/reference/worker-config.md` (the table and its markers only), `cmd/cleat-worker/a_documented_default_matches_the_code_test.go` (or a sibling), the guard registration the Lint job already runs, tests, one `changelog.d/` fragment only if the guard ships.
- **Not** any `.github/workflows/` file (a registration that needs one is named as a follow-up, not edited), the flags' semantics, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, `scripts/check-doc-consistency.sh`, the guards. A guard you did not run is UNMEASURED.
- **This task needs no container; state in the PR (with `docker ps -a` before/after) that you created none.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4176` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the generator's idempotence; the two mutants with red names; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section (the workflow registration, if owed); and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4176-worker-config-table-generated`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
