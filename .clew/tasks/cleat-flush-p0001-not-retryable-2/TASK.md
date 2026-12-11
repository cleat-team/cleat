cleat#4919 follow-up (rework): the tenant-unset refusal is not retryable — with the review's two findings as binding requirements

**Only the part under "For this task" is yours.**

**This is the rework of the open PR #4922 on the same branch (`feature/cleat-flush-p0001-not-retryable`): push to that branch and update its body; do not open a second PR. PR #4922's two SHOULD_FIX findings are binding here (below).**

**Serial hold, first line: this task edits `engine/flush_retry.go` (`errFlushRetryPointless`), adds a test beside the existing flush-retry tests, and adds one `changelog.d/` fragment. It must not touch the flusher (`engine/adaptive_flush.go`), `engine/flush.go`, `.github/workflows/`, `go.mod`/`go.sum`, or the dogfood box. If an open pull request touches `engine/flush_retry.go` when you start, stop and say so.**

## Why this task exists

#4919's fix removes the refusal it found, but the class is broader: a permanent configuration refusal (an RLS policy that cannot see the tenant) is indistinguishable to `errIsRetryable` from a transient error, so `retryFlushUntilDeadline` burns its whole window retrying something no retry can fix — 20 refusal lines and a suspended run in the 2026-12-10 evidence. This is a develop-only hardening (it is **not** cherry-picked into 0.7.1; the fix is what removes the refusal, this stops a future one burning the window).

**READ at your head, and quote what you find:** `engine/flush_retry.go`'s `errFlushRetryPointless` (`:109-114`) and `retryFlushUntilDeadline` (`:60`); `errIsRetryable` and the retry window constants above them; the existing tests `an_event_flush_retries_to_a_deadline_test.go` (and its comments on `errFlushRetryPointless` and the 750 ms/5-attempt default); `adaptive_flush.go:672-674` (where the predicate gates the retry).

## The review's two findings — binding

**F1 — the migration guard pins only the message half, not the SQLSTATE.** The test that exercises the real migration text must also capture the statement's tail and **`Fatalf("UNMEASURED: …")`** when the `ERRCODE` is anything other than `P0001` — a refusal that changes the SQLSTATE while keeping the text must not pass silently.

**F2 — `TestTheOtherFlushRetryExemptionsAreUnchanged` has no mutation record.** Add **mutant F**: delete the quota (or the deadline) clause from `errFlushRetryPointless`, watch the exemption test go **red**, record the failure output, and restore the clause **by content** (the committed tree carries all four exemptions). This is a scratch-copy mutation, reverted before the commit.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4919` on a line of its own, whose body says "Closes nothing."**

1. **Add the refusal**: `errFlushRetryPointless` returns true for the tenant-unset error — match on **`errors.As` to a `*pq.Error` with `Code == "P0001"` AND the message `cleat.tenant_id is not set`** (the RLS helper's text; a bare substring is not enough — say why in a comment). Do not match every P0001.
2. **The test**: `retryFlushUntilDeadline` with `fn` returning that exact error **returns after exactly one attempt with no backoff sleep** — assert the attempt count and that elapsed is below the base backoff (`flushRetryBaseBackoff`). Also pin that an unrelated P0001 (a different `RAISE EXCEPTION 'P0001'`) still **retries** (it is not exempted), so the predicate stays narrow.
3. **No other behaviour change**: the fence, quota, cancel and deadline exemptions stay as they are.
4. **One `changelog.d/` fragment** (`Fixed:`), per `changelog.d/README.md`.

**Not for this task:** the flusher or the batch path; the retry window or backoff constants; the #4919 fix (merged separately); other dialects.

## Acceptance

- The two tests with output; `go test ./engine -run 'Flush|Retry'` green; `gofmt`, `go vet`; the guards.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
