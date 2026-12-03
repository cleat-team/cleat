# Contract: cleat#4684: measure what held runs do to --concurrency and other work on a worker with the merged fix, and add the missing gauge test; no product change

The base is current `develop`, which must already contain cleat#4702 (`e25b7f49`: `heldSlots` and `reserveClaim` in `cmd/cleat-worker/setup.go`). **If your head has no `reserveClaim`, stop and say so in your result.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/*`.

## Files

- **`docs/benchmarks/held-runs-and-concurrency.md`** (new) and at most one small summary data file beside it (under 5 KB); no raw row file.
- **New test files** in `engine/` or `cmd/cleat-worker/` (the gauge test), and, if needed, one small fixture under `testdata/` (an `IdleHeld`-shaped guest, a few lines); `scripts/skip-ledger.d/` only for a dialect-gated test (prefer none).
- **Not** any non-test `.go` file, `engine/resident.go`, `engine/park.go`, `cmd/cleat-worker/setup.go`, the idle-backoff code, the claim code, `Dockerfile`, `charts/`, `.github/workflows/`, `CHANGELOG.md` or `changelog.d/` (use a `no-changelog: <reason>` line of its own in the PR body; READ `changelog.d/README.md`), `go.mod` / `go.sum`. **A test may read existing helpers; do not edit an existing test file except to export a helper you need, and say so under "Deviations".**
- **Acceptance's "each new test is shown red before and green after" is met by the named mutants.** CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **Containers:** the task starts one worker container and ONE PostgreSQL container at a time, named `cleat-cleat-4684-held-slots-post-merge-measurement-<random>`, each removed with `docker rm -f -v` (and its network and image if the task built them) on every exit path, and no MySQL and no SQL Server container. **If the Docker host already shows more than one other PostgreSQL container, do not start yours; say so and wait** (do not stop one that is not yours). **Disk gate: do not start a container, and do not build the worker image, if free disk is below 55 GiB** (the image build is large; say what it cost). Do not run more than one row at a time.
- **A mutant of a loop or a wait can make a guest or a test allocate without bound (one such run, a stop-bit mutant of a wait loop with no short timeout, filled this machine's swap to 28 GiB). Run every such mutant with `-run` naming only that test, a SHORT `-timeout` (two minutes, not ten), and a memory bound where the tool allows one (for example `GOMEMLIMIT` on the test binary, or `ulimit -v` in the shell that runs it); the worker container runs with `--memory 2g` and a stated CPU limit. If a mutant run reaches its timeout, say so in the PR body with what it cost (peak swap or memory if you can read it), and do not repeat it.** This task's subject is a wait that must wake: every row has its own bounded window and prints what it was waiting for when it expires.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers this task started.
- A mutant you apply is applied to a working-tree copy only, shown in the PR body, and reverted before the commit (`git diff --exit-code` on the touched files).
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4684` and `Refs #3552`** on lines of their own, a `no-changelog:` line of its own, and says **"Closes nothing."** Never write "does not close #4684" or any negated closing reference.
- **The branch is `feature/cleat-4684-held-slots-post-merge-measurement`** and nothing else: do not push a branch with another prefix (an extra branch opens a second pull request for one task).
- **Public wording:** the PR, its commits, the tests and the document follow CLAUDE.md rule 4 (no internal names, paths or strategy).
- **Time:** the implementation phase has a hard limit of 180 minutes; **after reading, estimate the total in the plan and CUT to fit 150 minutes** in the order Step 2 gives; say what you cut and mark it UNMEASURED.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a product change: that is "Not done" and a proposed issue.**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
