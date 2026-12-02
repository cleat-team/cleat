# Contract: cleat#4440: what the C# guest's GC settings do to a held instance's memory after large-object churn (measurement only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- One results document (where `docs/` keeps measurement records: say where), the raw run lines, and the measurement aids carried from `feature/resident-memory-percent-design` (a guest project variant, its build and run drivers, the fit script), placed where the repository's tree-scanning guards accept them; optionally a tooling test with no database and no Docker; a changelog entry only if the changelog rules ask for one for a docs-only change, otherwise a `no-changelog: <reason>` line.
- **Not** `packages/cleat-csharp/build/Cleat.Sdk.props`, anything under `engine/` that is compiled into the engine or its non-test sources, any SDK source, any store file or migration, `.github/workflows/`, `go.mod` / `go.sum`, the release notes on `release/v0.6.1`. **No behaviour change.** The measurement branch's patches to `engine/backend_wasmtime.go` and `engine/component_cgo.go` are for the measurement build only: do not commit them to `develop`; if the harness cannot run without them, keep it as files the guards do not compile and say so under "Deviations".
- **This is a measurement: the Acceptance rule "each new test is shown red before and green after" is met by the known positives named in the task** (the churn raises the shipped build; the default-segment build reads higher; each setting's control prints a changed value). CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared and its memory is at its limit when eight tasks run. **This task runs a measurement: do not start one while another memory measurement is running on the machine** (look at `docker ps` and the load, and say what you saw), and do not run two of your own builds or runs at once.
- No cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **No database container is needed: the harness holds the guests in one process with no store.** If you find you need one, say so in the plan first: at most one PostgreSQL container at a time, and the machine allows two PostgreSQL task containers in all, so you may be asked to wait. **Every container you start (the .NET build container, the Linux measurement container) is named `cleat-cleat-4440-csharp-gc-options-measurement-<random>`, runs one at a time, and is removed with `docker rm -f -v` on every exit path.** Do not mount or write the shared Go or NuGet caches of another task; a build cache volume you create is named `cleat-cleat-4440-csharp-gc-options-measurement-<something>` and removed at the end.
- **Disk gate: do not start a container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove your container and stop.** A .NET build needs several GiB: read the free space before each build.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive.
- **The PR body says which containers and volumes you created and removed, or that none were left.**
- A run that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.
- A mutant or a modified build you make for a measurement is applied to your working tree only and is not committed unless it is a documented measurement aid.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4440`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4440" or any negated closing reference.
- **Public wording:** the PR, its commits, the document and the aids follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a change to the SDK, the engine's charge or the build chain: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
