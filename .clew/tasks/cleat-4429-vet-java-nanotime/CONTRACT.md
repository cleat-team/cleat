# Contract: cleat-4429-vet-java-nanotime: flag `System.nanoTime` after measuring it

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat/vet_java.go` (the table and, only if a shape needs it, the scanner), its tests, one `changelog.d/` fragment only if the rules count a vet rule (say which).
- **Not** other vets, the SDKs, any runtime, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle".
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./cmd/cleat/...`, the tree-scanning guards. A guard you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4429` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the replay measurement with its test and output; the rule's code, message and suggestion and why each is what the measurement justifies; the positive/negatives table with the test that pins each; the mutants' red runs; every cited file:line re-derived; the per-claim status; Deviations (or "none"); Not done; containers (none).
- **Time:** 180-minute limit; over 150 minutes, stop at plan review and say what you would cut. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4429-vet-java-nanotime`** and nothing else. **Merge is by the agent.**
