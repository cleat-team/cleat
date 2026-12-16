cleat#3552 S5b: drop-plan reports unsettled_internal_runs

## Why this task exists

Slice S5b of `docs/design/tenant-provisioning-api.md` §Q5, §10. A tenant drop's plan must tell the operator whether internal (engine-owned) runs are still unsettled, separately from ordinary runs, so drained drops can distinguish them.

## For this task (design §10 S5b, §Q5)

- The worker's `drop-plan` reply reports `unsettled_internal_runs` beside `unsettled_runs`, counted with the same settled set (`internal/tenantdrop/plan.go:54-58`) restricted to internal definitions, on both PostgreSQL and SQL Server. The wire/reply carries the new optional count (an old worker omits it; clients treat absent as -1 per the design).
- Done when a tenant with one internal and one ordinary unsettled run reports 2 and 1. The stall timer still applies whatever the two counts are.

Files: `internal/tenantdrop/` plan extraction, `cmd/cleat-worker/` drop-plan route/reply and wire types, backendkit struct if the reply is typed there (follow the design), focused tests, `changelog.d/3552-s5b-*.md`. Not: backendkit drop helpers (S5a done), guarded drain (S5), other slices, `docs/design/**`.

## Acceptance

- `Refs #3552` on its own line; READY PR; targeted suites and guards green (per-dialect tests run with only that DSN and their skips read); red-before for the internal-only count and the ordinary-only control; PR body with Deviations (or none) and Not done; changelog fragment.
- CONTRACT.md is binding.
