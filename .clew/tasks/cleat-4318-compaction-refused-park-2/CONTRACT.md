# Contract: cleat-4318-compaction-refused-park: cleat#4318: a permanent compaction refusal is parked

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/compaction.go` (the sentinel and the refusal returns), `engine/db.go` only if the candidate query must change, `cmd/cleat-worker/setup.go` (the compaction loop's park only), tests beside each, one `changelog.d/4318-*.md` fragment.
- **Not** the candidate SQL's per-shape exclusion (#3838's shape), `cmd/cleat-worker/server.go`, the dispatch loop, `engine/step_dispatcher.go`, any migration, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, and the guards this slice trips (`scripts/check-skips.sh`, `python3 scripts/check-changelog-fragments.py`, the doc-comment guard). A guard you did not run is UNMEASURED.
- State in the PR, with `docker ps -a` before/after, every container you created and that you removed only those.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4318` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the wrapped return sites; the park window and the still-refused behaviour; the starvation bound; the query/`firstRetainedStep` agreement test; each mutant with its red name; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4318-compaction-refused-park`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
