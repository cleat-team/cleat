cleat#4919 follow-up (rework): the tenant-unset refusal is not retryable — with the gate's three findings as binding requirements

**Only the part under "For this task" is yours.**

**This is a rework. PR #4947 (`feature/cleat-flush-p0001-not-retryable-2`, head `2c379a58`) holds a change the gate accepted in substance and rejected on three findings; it is closed and its run cancelled. Read #4947's commit as prior art (read it; do not push to its branch and do not edit it) and carry its change onto your own branch with the three findings fixed. clew-agent fixes your branch from the task path, so you push to `feature/cleat-flush-p0001-not-retryable-3` and open a FRESH PR.**

**Serial hold, first line: this task edits `engine/flush_retry.go` (`errFlushRetryPointless` and the comment above `isTenantUnsetRefusal`), the test file `engine/an_event_flush_retries_to_a_deadline_test.go`, and one `changelog.d/` fragment. It must not touch the flusher (`engine/adaptive_flush.go`), `engine/flush.go`, `.github/workflows/`, `go.mod`/`go.sum`, or the dogfood box. If an open pull request touches `engine/flush_retry.go` or the test file when you start, stop and say so.**

## Why this task exists

#4919's fix removes the refusal it found, but the class is broader: a permanent configuration refusal (an RLS policy that cannot see the tenant) is indistinguishable to `errIsRetryable` from a transient error, so `retryFlushUntilDeadline` burns its whole window retrying something no retry can fix — 20 refusal lines and a suspended run in the 2026-12-10 evidence. This is a develop-only hardening (it is **not** cherry-picked into 0.7.1).

#4947 implemented it correctly in behaviour: `errFlushRetryPointless` exempts the tenant-unset refusal, matched as a `*pq.Error` with `Code == "P0001"` **and** the message prefix `cleat.tenant_id is not set`; the migration guard reads the real `RAISE` and refuses any other SQLSTATE; the narrowness tests and the quota/deadline mutants are present. The gate failed it on the truth of what the diff says and on what the PR body carries — not on the predicate.

**READ at your head, and quote what you find:** `engine/flush_retry.go` (`errFlushRetryPointless`, `retryFlushUntilDeadline`, `isTenantUnsetRefusal`, the WHY-A-RETRY-CANNOT-HELP comment); `engine/flush.go`'s **three** write paths — the quota path, the fenced path, and the untenanted path (find them; quote the `set_config`/`setRLSOnFlushTx` calls and the branch conditions around each); `engine/an_event_flush_retries_to_a_deadline_test.go`; and #4947's commit `2c379a58` as prior art.

## The gate's three findings — binding

**F1 — a false claim in the diff.** The comment above `isTenantUnsetRefusal` says *"Every flush path sets the tenant with a transaction-local `set_config` (`setRLSOnFlushTx`) inside a transaction it opens for that attempt."* That is false for the two paths that can raise exactly this refusal: the **quota path** opens a transaction but calls `setRLSOnFlushTx` only `if e.tenantID != ""`, so with an empty tenant no `set_config` runs; the **untenanted path** is a single auto-committing INSERT — no `BEGIN`/`COMMIT`, no `set_config` — carrying `e.tenantID` (possibly empty) into the RLS-policed table, which is precisely how the P0001 arises. **Rewrite the comment per path, in the past tense, describing what each path actually did at this head.** The conclusion still holds and must be stated as such: an empty tenant cannot change between attempts, so a retry cannot help. This is the same class #4945 failed on — a false claim in the diff — so the diff must be true about what it does, not merely correct in behaviour.

**F2 — the body is missing what the contract requires.** The body carried a summary and referenced the artifacts by path. The contract requires, in the body: the two tests' output; the mutation records, **including the clause-deleted → 8 attempts / 5.15 s record that exists only in #4922's body** (re-derive it rather than copy a claim you have not measured); the narrowness argument; Deviations (or "none"); Not done; containers (none). The content already exists in #4947's task artifacts — this is the clew#981 effort regression, not a missing investigation — but the body is what a reader sees.

**F3 — a self-contradictory escape.** #4947's body carried `no-changelog: internal flush-retry behaviour …` **while** the PR added a `changelog.d/` fragment. **Keep the fragment; drop the `no-changelog` line.** It is harmless to the guard and misleading to a reader.

## For this task

**Deliverable: ONE fresh PR to `develop`, created READY, `Refs #4919` on a line of its own, whose body says "Closes nothing."**

1. **Carry #4947's change onto your branch**, with F1, F2 and F3 fixed. Keep the predicate, the match shape (`errors.As`, code **and** message prefix), the migration guard (tail captured, `Fatalf("UNMEASURED: …")` on any SQLSTATE other than P0001), the narrowness tests, and the quota/deadline mutant records. Do not weaken any of them to make a finding go away.
2. **The comment F1 is about** must name each write path and what it actually does, with the line numbers you read.
3. **The body F2 is about** carries the evidence listed above, with the two tests' output pasted.
4. **One `changelog.d/` fragment** (`section: fixed`), per `changelog.d/README.md`; **no `no-changelog` line**.

**Not for this task:** any behaviour change beyond #4947's (this is a rework of documentation and body, not a redesign); the flusher or the batch path; the retry window or backoff constants; the #4919 fix (merged separately); other dialects.

## Acceptance

- The per-path comment, with the paths and line numbers it describes; the two tests with output; the mutation records including the clause-deleted record re-derived; `go test ./engine -run 'Flush|Retry'` green; `gofmt`, `go vet`; the guards.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
