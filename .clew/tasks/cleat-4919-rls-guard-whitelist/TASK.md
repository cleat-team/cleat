cleat#4919 (guard half): the RLS guard must flag an in-statement set_config, not whitelist it — the CTE form worked only by correlation

**Only the part under "For this task" is yours.**

**Serial hold, first line: this is test-and-prose only — `engine/postgres_rls_reachability_test.go`, the stale comment lines it is about (`engine/adaptive_flush.go:304-306`, `engine/flush.go:168-172` and `:436-442`, the fence test's header, the guard's own comment at `1115-1124`), and `IMPROVEMENT-PLAN.md:7017` (prose edits only; no code semantics). It must not touch `.github/workflows/`, `go.mod`/`go.sum`, or the dogfood box. If an open pull request touches any of them when you start, stop and say so. It starts only after the cleat#4919 fix PR is MERGED on develop — on a tree that still has the two CTE sites the guard would go red.**

## Why this task exists

`engine/postgres_rls_reachability_test.go` whitelists `set_config('cleat.tenant_id', …)` **inside the statement** (`reSetConfigInSQL`, `setsTenantInSQL`) as establishing the tenant, and its self-test pins that as a good shape. cleat#4919 proved the opposite: the CTE form (`WITH cfg AS (SELECT set_config(...))`) establishes the tenant **only when the plan contains no other scan of the target table** — with the batch INSERT's `NOT EXISTS (… event_history …)` subquery, the RLS policy is evaluated before the CTE's setting takes effect and the write is refused. The whitelist was keyed on a dynamic correlation, not the deciding variable, so the guard blessed the very idiom that broke.

**READ at your head, and quote what you find:** the guard file (the two whitelist helpers and their acceptance path, the self-test case "set_config in the statement itself does establish the tenant", and the header's claims including the line about "every CI job hands the Go suite a superuser DSN" — the e2e job uses `cleat_app`); cleat#4919's evidence; the fix's shipped shape (`engine/adaptive_flush.go` after the fix — the explicit transaction with `setRLSOnFlushTx`).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4924` on a line of its own (this is the guard-whitelist issue; it closes it).**

1. **Delete `reSetConfigInSQL` and `setsTenantInSQL`** and their acceptance path: an in-statement `set_config` no longer counts as establishing the tenant.
2. **Invert the self-test**: replace "set_config in the statement itself does establish the tenant" with an assertion that an in-statement `set_config` **is a fault**, and that the flusher's old CTE form is flagged. Show it **failing against a scratch copy with the CTE idiom restored** (mutation: put the CTE form back, the guard now reports it; revert).
3. **Update the header**: the reason is cleat#4919 — the CTE form establishes the tenant only when the plan has no other scan of the target table, so the whitelist was keyed on a correlation, not the deciding variable. Fix the stale "superuser DSN" line.
4. **Fix the five stale-prose sites** listed in #4924's body (comments/doc only): each states or implies the CTE form is fine.
5. **Prove the guard is green on develop after the fix**: zero faults, and the two CTE sites gone.

**Not for this task:** any semantic code change; the flusher; the retry window; other guard rules.

## Acceptance

- Guard green on develop after the fix, with its output; the inverted self-test red against the scratch copy with the CTE idiom and green as shipped; `go test ./engine -run 'RLS|Reachab|Disagree'` green.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
