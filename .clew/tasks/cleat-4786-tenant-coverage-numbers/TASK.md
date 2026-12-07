cleat#4786: the tenant-coverage numbers reconcile in all three documents, and a test derives M and the non-RLS set from the migrations so the documented coverage cannot drift

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/reference/multi-tenancy.md`, `SECURITY.md`, `docs/contributor/plugins/plugin-contract.md`, `engine/the_documented_tenant_coverage_is_measured_test.go` (or a sibling test), and one `changelog.d/` fragment if the change ships behaviour (a test change ships none — say which). It does not edit any change-feed page (`docs/reference/change-feed.md`, `docs/design/change-feed.md`) — cleat#4720 is a separate text and cleat#4553's feed texts own those files — and must not run beside a task changing them: if you find one open when you start, stop and say so.**

## Why this task exists

cleat#4786 (MEASURED at `origin/develop` 2026-12-05): after PR #4783 the sentence "PostgreSQL's 23 of 30 is deliberate" does not reconcile — 30 − 23 = 7 but five tables are named, and a static parse of `migrations/postgres/` finds **eight** tenant-bearing tables without RLS (`admin.tenants`, `admin.tenant_api_keys`, `admin.tenant_roles`, `admin.tenant_egress_allow`, `admin.tenant_service_grants`, **`public.queue_holders`**, **`public.queue_rate_tokens`**, **`public.slack_workspace`**). The numerator and denominator are over different universes (`event_history` is RLS-forced but partitioned, so it is in the 23 and outside the 30). And `SECURITY.md:226` and `docs/contributor/plugins/plugin-contract.md:69` still say "23 of 27". The guard test trusts M from the document itself.

**Read at your head, and quote what you find:** `docs/reference/multi-tenancy.md` (the table and the "23 of 30" paragraph), `SECURITY.md:226`, `docs/contributor/plugins/plugin-contract.md:69`, `engine/the_documented_tenant_coverage_is_measured_test.go` (its own comment saying M has no live derivation; the ratio test comparing only N), `migrations/postgres/` (the parse the issue gives: strip comments, pair each `CREATE TABLE`, keep public/admin tables with a `tenant_id` column, drop the partitioned parent).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4786` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **One sentence that reconciles:** state both universes explicitly — the 30 is `relkind='r' AND NOT relispartition`; the RLS count includes `event_history` (partitioned, forced) — and enumerate **all eight** non-RLS tenant-bearing tables with the command that derives them. Give the correct ratio for each universe (the issue measures 22 of 30 over the table's own universe plus `event_history` outside it; re-derive at your head and state the numbers you measured).
2. **The same M in the same change:** fix `SECURITY.md:226` and `plugin-contract.md:69` to the identical numbers; no document may state a different denominator afterwards (grep for the ratio and show the hits).
3. **The guard:** extend `TestTheDocumentedTenantCoverageIsMeasured` (or a sibling) to derive **M and the non-RLS set from `migrations/postgres/`** by the static parse (cheap; no database), failing when the documents disagree with the migrations — so a future tenant-bearing table without RLS fails a test instead of drifting a document. Keep the existing N derivation; state which test asserts which.
4. **Tests:** the new derivation is red if a document's M or set is wrong (mutate a number to show it); the existing coverage tests stay green.
5. **One `changelog.d/` fragment only if this ships behaviour** — a test + docs change ships none; if the guard change counts, say so with the reason.

**Not for this task:** any change-feed page (#4720), any migration, any RLS policy change, the four pre-existing misses' remediation (the documents say what is true; adding RLS is a separate decision).

## Acceptance

- The three documents agree, and a grep of the ratio shows no other denominator.
- The guard derives M and the non-RLS set from the migrations and fails on a disagreement (mutant shown).
- Every number is MEASURED at the head, with the command; `scripts/check-doc-consistency.sh` and the doc guards pass.

CONTRACT.md is binding and wins where this file and it disagree.
