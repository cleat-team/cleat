# Contract: cleat-3945-reseal-test-isolation: a leaked live worker row fails as a named test-isolation error

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleatctl`'s reseal tests (the two named), and only if cheap the registering side's test helper; one `changelog.d/` fragment only if the rules count a test change (say which).
- **Not** production code, the production refusal's semantics, #3944's fix, other packages' tests beyond the cheap probe, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy a credential or a sealed value.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle".
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, the tree-scanning guards. A guard you did not run is UNMEASURED.
- **Tests that need a database: one container at a time, named `cleat-{tid}-<random>`, removed on every exit path**; per-dialect with the skip-ledger rule.
- **Start no container beyond those the existing tests start**, and say what you started.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #3945` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the probe and the message with its fields; the production assertion's unchanged status with its test; the synthetic-leak and clean cases with output; the registering-side probe if added; every cited file:line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 180-minute limit; over 150 minutes, stop at plan review and say what you would cut. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-3945-reseal-test-isolation`** and nothing else. **Merge is by the agent.**
