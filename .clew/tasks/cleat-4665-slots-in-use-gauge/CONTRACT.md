# Contract: cleat-4665-slots-in-use-gauge: cleat#4665: a slots-in-use gauge beside the limit and target

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `monitoring/prometheus/metrics.go` (the gauge and setter, reusing #4664's zero-registration), `cmd/cleat-worker/setup.go` (accessor and record call), their tests, one `changelog.d/` fragment.
- **Not** the two existing gauges' semantics, residency's hold accounting, a clew-dashboard consumer, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle". A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the test set you state. A check you did not run is UNMEASURED.
- **A test that needs a real store starts ONE container, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path**; state what you created and that each is gone.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4665` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the name and definition; the record site and cadence; the three gauges' relationship; the exposition at zero; the mutants; the consumers as they are; each command with its result line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 150-minute limit; over 120 minutes, stop and report what is done. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4665-slots-in-use-gauge`** and nothing else. **Merge is by the agent.**
