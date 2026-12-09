# Contract: cleat-4011-deploy-three-findings: the deploy refusal, the MySQL DSN swap and the how-to — re-derived

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleatctl/deploy.go`, the deploy tests (the DSN swap and a scratch-database assertion), `docs/how-to/deploy-workflows.md`, one `changelog.d/` fragment only if the rules count it (say which).
- **Not** deploy behaviour, other DSN handling beyond the swap, any workflow file, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy a credential or a DSN containing one — redact the DSN in logs and tests.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle".
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, the tree-scanning guards. A guard you did not run is UNMEASURED.
- **Tests that need a database: one container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path**; per-dialect runs with the skip-ledger rule where a dialect is skipped.
- **This task starts no container beyond those existing tests start**, and says what it started.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4011` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the three-finding table with the head's evidence; the rendered refusal message and its test; the DSN swap with the scratch-database assertion and its output; the how-to's measured claim; every cited file:line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 180-minute limit; over 150 minutes, stop at plan review and say what you would cut. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4011-deploy-three-findings`** and nothing else. **Merge is by the agent.**
