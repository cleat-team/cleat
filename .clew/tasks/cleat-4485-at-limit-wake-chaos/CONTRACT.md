# Contract: cleat-4485-at-limit-wake-chaos: cleat#4485: the PR-time at-limit freed-slot chaos test, its helper split, and the sample wiring

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `tests/chaos/a_worker_at_its_concurrency_limit_wakes_for_a_freed_slot_test.go` (new), `tests/chaos/signal_over_http_test.go` (new, the moved helpers), `tests/chaos/a_held_signal_wait_resumes_no_later_than_a_suspended_one_timing_test.go` (the four unused imports removed), `.github/workflows/chaos.yml` (the Chaos sample step only).
- **Not** `cmd/cleat-worker/` production code, `tests/chaos`' other scenarios, `chaos-full`'s steps, `scripts/chaos-sample-relevant.sh` (it already lists `cmd/cleat-worker/*`), any other workflow file, `CHANGELOG.md`, `go.mod`/`go.sum`, any migration, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for; this test's park budget reports `UNMEASURED`, never a verdict, when it is not met. An open transaction a test holds is closed on every exit path.
- Use a `git worktree` of your own; never check out in a shared tree. **A failed workflow push is not a reason to amend, squash or force-push: leave the commit exactly as it is.**
- Before the FIRST push attempt: `go vet ./tests/chaos` under `-tags chaos` and `-tags 'chaos timing'`; the test run against a real PostgreSQL; the guards (`tests/guards`' timeout-ordering check, `scripts/check-skips.sh`). A check you did not run is UNMEASURED.
- **The chaos run starts ONE PostgreSQL container, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path, and no other database's container.** State in the PR (or result) what you created and that each is gone, with `docker ps -a` before/after.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the diff, the workflow step and the recorded runs, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4485` on a line of its own; the body says "Closes nothing."** READY when a PR exists; otherwise the result carries the same body plus the refused push and the commit sha.
- The body (or result) carries: the test's pass run with its logged duration; the mutants' red runs with their messages; both vet commands; the sample step's new pattern and pass-event check; the guards' result; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop and report what is done.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4485-at-limit-wake-chaos`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`) once a PR exists; the owner pushes a refused branch first.
