# Contract: cleat-4720-created-row-rule: cleat#4720: one consumer rule for a `created` feed row

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `docs/design/change-feed.md` (§5 only), `docs/reference/change-feed.md` (the consumer rule), `engine/the_change_feed_read_harness_test.go` (the harness consumer), a new/edited Go test, one `changelog.d/` fragment only if a behaviour change ships.
- **Not** `engine/store_change_feed.go`, the triggers, any migration, the store or route code (unless step 1 finds a real defect — then report, do not fix here), `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED; the interleaving is MEASURED or explicitly UNMEASURED with the reason.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for; an open transaction is closed on every exit path. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./engine/` with the PostgreSQL DSN, the skip-ledger fragments, `scripts/check-doc-consistency.sh`, and the guards. A guard you did not run is UNMEASURED.
- State in the PR, with `docker ps -a` before/after, every container you created and that you removed only those.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4720` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the interleaving result and its test; the chosen rule and each page's diff; the consumer change; the mutant with its red name; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4720-created-row-rule`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
