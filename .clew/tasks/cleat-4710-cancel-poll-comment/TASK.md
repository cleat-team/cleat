cleat#4710: the cancel-poll test's header comment says what the test does not — it names unchanged develop as missing the cancel, when the measurement is a replay divergence

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/a_cancel_poll_after_a_resume_replays_on_a_real_worker_test.go` (the header comment at :7-12 and, only if needed, the required-imports line at :62); one `changelog.d/` fragment only if the repo's rules count a comment fix (say which). It must not run beside another task or pull request changing that file: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4710: the test's header comment (:7-12) claims three behaviours — "unchanged develop (the cancel is missed: the else branch), the frontier-only change (no record: a divergence in segment 3), and this change (clean)" — while the test's own assertions (:82-89) check only the clean case, and **cleat#4708 measured the opposite for unchanged develop: it diverges** (`replay divergence at step 1: expected call, got await_child`). The mechanism (read, quoted): the engine sleep records no event and is served by the clock while replay continues (`engine/durablecalls.go:947-989`), and the Go SDK is what leaves replay because `HostCallsImpl.DurableSleepMs` calls `DispatchUpdates` (`cleat/runtime_workflow.go:19-28`), reaching `poll_update` — which matters because the test's import list at :62 names `cleat_poll_cancellation`, `cleat_await_child`, `cleat_child_workflow_with_options` and `cleat_call`, **not `cleat_poll_update`**.

**Read at your head, and quote what you find:** the comment, the assertions, the import list; `engine/durablecalls.go:947-989`; `cleat/runtime_workflow.go:19-28`; `engine/a_cancel_poll_after_a_resume_sees_the_cancel_and_replays_test.go` (the engine-side counterpart).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4710` on a line of its own, whose body says "Closes nothing."**

1. **Correct the comment to the measured truth:** the clean case is what this test pins; unchanged develop diverges, and the divergence is what the engine-side test names. Delete the else-branch claim or state it as measured — quote the before/after.
2. **If `cleat_poll_update` is genuinely needed by the guest** (the SDK path above), add it to the import list at :62 and say whether the test passes with and without it — measured, not assumed.
3. **No behaviour change:** the test passes before and after; say so with the command.
4. **Changelog:** `none` unless the repo's rules count a comment fix; say which.

**Not for this task:** the engine's divergence handling; the engine-side test; the Go SDK's sleep; any production code.

## Acceptance

- The comment states what the test pins and what the measurement showed; every claim in it is READ/MEASURED-labelled in the PR body; the test's result is unchanged; an import added only if measured as needed.
- `gofmt`, `go vet`, `go test ./cmd/cleat-worker/ -run a_cancel_poll_after_a_resume` (or the exact name).
- Nothing is promoted or deployed.

CONTRACT.md is binding where this file and it disagree.
