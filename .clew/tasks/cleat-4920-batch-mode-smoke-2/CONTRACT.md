# Contract: cleat-4920-batch-mode-smoke-2: the batch-mode regression smoke, re-cut (cleat#4920/#4919 follow-up)

The base is current `develop` **with #4920 and the Go 1.27.5 bump (#4927) merged**; the branch **merges develop in** rather than re-implementing the bump. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `testdata/step-throughput/` (the smoke plus support), the benchmark's workflow (`.github/workflows/`, owner-push lane), one `changelog.d/` fragment only if the repo counts `testdata/`/workflow paths (read `changelog.d/README.md`).
- **Not** engine, worker or service code; the benchmark's doc or its numbers; the merge gate. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Start one PostgreSQL 17 container of your own**; remove it; state what ran. Start nothing else.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **A workflow push refused is not a reason to amend, squash or force-push: leave the commit and report branch + full sha + the refused command.**
- **Bound every wait.** A hang is a failure with its output.
- Before the FIRST push: the smoke green on the fixed head; `bash -n`/`python -m py_compile` on what you touch; the repo's guards. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4919` on a line of its own; the body says "Closes nothing."** READY when a PR exists; otherwise the result carries the same body plus the refused push and the sha.
- The body carries: the smoke's assertions (including the batch-mode line); the green output; the red from `04737cc9` or UNMEASURED with what would measure it; the workflow wiring; Deviations (or "none"); Not done; containers.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4920-batch-mode-smoke-2`** and nothing else. **Merge is by the agent** once a PR exists.
