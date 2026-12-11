cleat#4919 (guard half): the RLS guard must flag an in-statement set_config, not whitelist it — the CTE form worked only by correlation

**Only the part under "For this task" is yours.**

**Scope, first line: test-and-prose only — `engine/postgres_rls_reachability_test.go`, comment-only lines in `engine/adaptive_flush.go:304-306`, `engine/flush.go:168-172`/`:436-442`, the fence test's header, the guard's own comment at `1115-1124`, and prose edits in `IMPROVEMENT-PLAN.md`. It must not touch `.github/workflows/`, `go.mod`/`go.sum`, or the dogfood box. There is NO serial hold: other open PRs (#4922, #4925) touch none of these except their own files. If and only if an open PR is editing a file this task must edit, stop and say which.** **Your phase is not done until the branch is committed and pushed; do not exit after writing STATUS.md.**

## Why this task exists

`engine/postgres_rls_reachability_test.go` whitelists `set_config('cleat.tenant_id', …)` **inside the statement** (`reSetConfigInSQL`, `setsTenantInSQL`) as establishing the tenant, and its self-test pins that as a good shape. cleat#4919 proved the opposite: the CTE form (`WITH cfg AS (SELECT set_config(...))`) establishes the tenant **only when the plan contains no other scan of the target table** — with the batch INSERT's `NOT EXISTS (… event_history …)` subquery, the RLS policy is evaluated before the CTE's setting takes effect and the write is refused. The whitelist was keyed on a dynamic correlation, not the deciding variable, so the guard blessed the very idiom that broke.

**READ at your head, and quote what you find:** the guard file (the two whitelist helpers and their acceptance path, the self-test case "set_config in the statement itself does establish the tenant", and the header's claims including "every CI job hands the Go suite a superuser DSN" — the e2e job uses `cleat_app`); cleat#4919's evidence; the fix's shipped shape (`engine/adaptive_flush.go` after #4923 — the explicit transaction with `setRLSOnFlushTx`).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4924` on a line of its own (this is the guard-whitelist issue; it closes it).**

1. **Delete `reSetConfigInSQL` and `setsTenantInSQL`** and their acceptance path: an in-statement `set_config` no longer counts as establishing the tenant.
2. **Invert the self-test**: replace "set_config in the statement itself does establish the tenant" with assertions that an in-statement `set_config` **is a fault**, through the real scan path, covering: the old CTE flusher statement on the pool is flagged on `event_history`; the same SQL on an unscoped transaction is flagged; the shipped shape (`BeginTx` → `setRLSOnFlushTx` → `INSERT`) is not flagged. Show it **failing against a scratch copy with the CTE idiom restored** (mutation: put the whitelist back, the cases go red; revert).
3. **Update the header**: the reason is cleat#4919 — the CTE form establishes the tenant only when the plan has no other scan of the target table, so the whitelist was keyed on a correlation, not the deciding variable. Fix the stale "superuser DSN" lines: say a **superuser connection bypasses RLS even under FORCE**, and `testutil.TestDB` is what connects as a superuser — do NOT write "the schema owner" (the owner gap is closed by FORCE).
4. **Fix the five stale-prose sites** listed in #4924's body (comments/doc only): each states or implies the CTE form is fine. In `IMPROVEMENT-PLAN.md`, annotate rather than rewrite history: a dated SUPERSEDED note on the bullet at `:7016-7019` (not `:7015`, which is the tail of the preceding bullet), and a dated note after the "every job hands the Go suite a superuser DSN" sentence at `:7006-7007`. **Commit the prose edits before running any mutation**, so a restore cannot overwrite them. Record the `:7006-7007` edit under Deviations in the PR body (it is outside CONTRACT.md's Files list); name `IMPROVEMENT-PLAN-CLOSED.md:371` under Not done.
5. **Prove the guard is green on develop after the fix**: zero faults, and the two CTE sites gone.

**Not for this task:** any semantic code change; the flusher; the retry window; other guard rules; `IMPROVEMENT-PLAN-CLOSED.md` (Not done only).

## Acceptance

- Guard green on develop after the fix, with its output; the inverted self-test red against the scratch copy with the CTE idiom (`TestTheRLSGuardsPartsCanDisagree`) and green as shipped; `go test ./engine -run 'RLS|Reachab|Disagree'` green.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.
- The branch is pushed and the PR is open and READY before the phase ends.

CONTRACT.md is binding and wins where this file and it disagree.
