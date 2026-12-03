# Contract: cleat#4395: the Go heap's share of a loaded worker's memory under a mixed load, and what GOMEMLIMIT does to it (measurement only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- One results document (where `docs/` keeps measurement records: say where), the raw rows, and the measurement aids (drivers, guest sources, parsers), placed where the repository's tree-scanning guards accept them; a tooling test with no database and no Docker if you add a parser or a fit; a changelog entry only if the changelog rules ask for one for a docs-only change, otherwise a `no-changelog: <reason>` line.
- **Not** `cmd/cleat-worker/` (other than reading it), the chart, any `Dockerfile`, `engine/`, any SDK source, any store file or migration, `.github/workflows/`, `go.mod` / `go.sum`, the release notes on `release/v0.6.1`. **No behaviour change, and no `GOMEMLIMIT` or `SetMemoryLimit` anywhere in the repository's files.** `GOMEMLIMIT` is set only in the environment of the container you measure.
- **This is a measurement: the Acceptance rule "each new test is shown red before and green after" is met by the known positives named in the task** (the Python compile's non-Go memory; the low limit's GC storm; the cgroup reading). CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared and its memory is at its limit when eight tasks run. **This task runs a memory measurement: do not start one while another memory measurement is running on the machine** (look at `docker ps` and the load, and say what you saw), and never run two of your own runs at once.
- No cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **At most one PostgreSQL container, named `cleat-cleat-4395-gomemlimit-mixed-load-measurement-<random>`, and one worker container named the same way, each removed with `docker rm -f -v` on every exit path.** No MySQL, no SQL Server. The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). **Limit the containers' memory** (`--memory 2g` for the worker, `--memory 1g` for PostgreSQL) so the worst case holds 3 GiB of the Docker VM. Images and volumes you create are named `cleat-cleat-4395-gomemlimit-mixed-load-measurement-<something>` and removed at the end.
- **Stop rule: stop and say so in the PR body if the Docker VM's memory in use passes 8 GiB, the machine's free memory falls below 3 GiB, or free disk falls below 50 GiB (`df -k /System/Volumes/Data`). Do not start a container if free disk is below 55 GiB.** A heap-heavy or compile-heavy row can push the worker to its container limit on purpose: that is what `memory.events` is for; it must never push the host.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.** After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive.
- **The PR body says which containers, images and volumes you created and removed, or that none were left.**
- A run that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- Never read, print or copy a credential, a sealed state or a key, including the agent's own. A database password is never printed in a row or a log you commit.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4395`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4395" or any negated closing reference.
- **Public wording:** the PR, its commits, the document and the aids follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for setting a limit anywhere or any change to the worker, the chart or the Dockerfile: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
