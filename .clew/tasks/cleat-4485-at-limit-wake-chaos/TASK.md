cleat#4485: a PR-time chaos test that a real worker at its --concurrency limit wakes for a freed slot — the parked test and its helper split, landed

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `tests/chaos/` (the new test file, a new `tests/chaos/signal_over_http_test.go` holding the moved helpers, and the timing file they move out of) and `.github/workflows/chaos.yml` (the Chaos sample step's `-run` pattern and its pass-event check). It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration. The workflow edit meets the owner-push lane described below.**

## Why this task exists

cleat#4485 (filed with a parked, measured test): cleat#4311's fix — a worker at its `--concurrency` limit wakes when a slot is freed instead of at its next `--poll` tick — is held at PR time only by `TestTheDispatchLoopClaimsAgainWhenASlotIsFreedWithAnHourlyPoll` (`cmd/cleat-worker/slot_freed_wake_test.go:114`), which drives `dispatchLoop` on `mockStore` with a one-hour poll: no database, no real worker binary, no NOTIFY path. The end-to-end version was written and parked (it passed and failed correctly) because running it on a PR needed two changes outside that issue's scope. The issue body carries the full source of both the test and the moved helpers, and its measurements (PostgreSQL 16, Apple M4, arm64):

- with the wake: **116 ms** to the guest's next step (13.1 s wall);
- the at-capacity branch put back to `time.Sleep(w.pollInterval)`: fails at the 30 s budget, 44.3 s wall;
- the slot-freed send in `deregisterExecution` removed: fails the same way, 39.8 s wall.

**Read at your head, and quote what you find:** the issue body's parked test and the moved-helper block (copy from there — it is the measured version); `cmd/cleat-worker/setup.go`'s `newSlotFreedChannel`/`waitForSlot` (~4128-4152), `deregisterExecution`'s send (~4184-4199) and `dispatchLoop` (~3936-3943); `tests/chaos/a_held_signal_wait_resumes_no_later_than_a_suspended_one_timing_test.go` (`//go:build chaos && timing`) where `signalOverHTTP` and `apiKey` live; `.github/workflows/chaos.yml`'s Chaos sample step (~196) and its at-capacity row's pass-event check; `tests/guards`' timeout-ordering pin (`go test -timeout` < step `timeout-minutes` < job `timeout-minutes`).

## For this task

**Deliverable: the test, the helper split and the sample wiring. ONE branch; read the push caveat before you claim a PR.**

1. **Land the parked test** as `tests/chaos/a_worker_at_its_concurrency_limit_wakes_for_a_freed_slot_test.go` (`//go:build chaos` only), exactly the issue's version: real worker binary on real PostgreSQL, `await_signal_then_call`, `--resident-max-runs 0`, `--concurrency 1`, `--poll 1h`, park budget 120 s reporting `UNMEASURED`, then a 30 s one-directional budget from the signal to `HIT`. Keep its doc comment and its "WHAT THIS DOES NOT SHOW" paragraph.
2. **The helper split:** move `signalOverHTTP` and `apiKey` to `tests/chaos/signal_over_http_test.go` (untagged), with their own constant replacing `timingStepWait`; remove the four imports the timing file no longer uses (`bytes`, `net/http`, `os/exec`, `strings`); `go vet ./tests/chaos` under **both** `-tags chaos` and `-tags 'chaos timing'` must pass (show both commands and their result lines).
3. **Wire it into the PR-time sample** in `.github/workflows/chaos.yml`: add the test's name to the Chaos sample step's `-run` pattern, and add the "require the pass event" check that the at-capacity row already has — `go test -run` that selects nothing exits 0, so without it a renamed test goes silently unselected. Do not touch `chaos-full`: its `-skip 'TestChaosSeeded'` already selects the new test in the scheduled sweep. Confirm `scripts/chaos-sample-relevant.sh` already lists `cmd/cleat-worker/*` (it does), and check the guards' timeout ordering still holds with 20 m/25 m.
4. **Falsify it, on a real PostgreSQL, and report each:** the issue's two mutants — (a) put back `time.Sleep(w.pollInterval)` in the at-capacity branch → the test fails at the 30 s budget with its message; (b) remove the slot-freed send in `deregisterExecution` → fails the same way. Apply each to your working tree only, show the red, revert with `diff -q` against a copy. If a mutant cannot be reproduced in your time box, say UNMEASURED and why.
5. **The push caveat — read it twice.** No agent token has pushed a `.github/workflows/` change; every workflow-touching PR this cycle came from the owner's clone. Make the whole change and commit it; attempt the push. If it succeeds, open the PR READY (`Refs #4485`, body "Closes nothing.") and report its number. **If it is refused for workflow scope, stop: leave the branch and commit untouched and report in your result the branch, the full commit sha, the exact refused push command, and the PR you would have opened.** Never claim a PR you could not push.

**Not for this task:** changing `chaos-full`, the timing row's thresholds or scenario, `cmd/cleat-worker` production code (the wake is fixed — the test proves it), MySQL/SQL Server variants (no NOTIFY; poll-bound by design), any migration.

## Acceptance

- The test lands as the issue's measured version; the helper move leaves both tag builds vetting clean; the sample step selects it and requires its pass event; at least one mutant shown red with its message (or UNMEASURED and why); the guards' ordering still holds.
- The push outcome is stated exactly: a PR number, or the refused push verbatim with the commit sha and branch.
- What the task asks for is built, or the PR/result says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
