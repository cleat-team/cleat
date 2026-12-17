cleat#5116 D-I design: enforced fleet-wide schedule coverage for the guarded drain (docs only)

## Why this task exists

Owner decision 2026-12-17 on cleat#3552 (recorded on that issue and in #5116): the guarded drain and its dependent slices (S5c/S5d/S5e/S5; S8 is not built) stay unbuilt until the D-I mechanism exists; the per-database seal is recorded as not recommended. This is the D-I design issue: design an enforced fleet-wide coverage mechanism that lets condition 3 of the schedule-guard rule hold on PostgreSQL and SQL Server alike, so a listing may be marked authoritative (`X-Cleat-Schedules-Guarded: true`).

The binding requirements (r1)-(r5), the D-I row of the decisions table, and the starting facts are on issue cleat#5116 and in `docs/design/tenant-provisioning-api.md` §6 Q5 step 1 (the "registry of an earlier draft (S5r)" passage) and §9 D-I. Read cleat#5116 and those passages in full before any design.

## For this task (docs-only design PR)

Deliver one new design document (e.g. `docs/design/schedule-coverage-guard.md`, linked from the design index if one exists) that:
1. Reads first, with `file:line` at the PR head, every code place the design leans on (the due-schedule read paths and `ShardedStore.GetDueSchedules`; the pool capability record and `engine/capability_record.go`; `probeDatabaseIdentity` and `plugin_db.go`; migration/list/unmigrated-shard startup; the listing routes, the header `X-Cleat-Schedules-Guarded`, and the guard rule's condition 3; the S5p never-marks legs and S5's helper variant). Every sentence that depends on the code is READ with `file:line`, DERIVED (with its reads), or UNMEASURED.
2. Designs both halves: (1) an **enforced exclusion** of every binary that does not apply the rule — something a released or unverified binary cannot bypass, not its cooperation and not a self-check — and (2) coverage of every non-co-located schedule backend (`--plugin-db` once #4879 releases it, and new sharded workers). It must meet (r1)-(r5) exactly as #5116 and the design state them, including the empty-registry-with-P-enabled case, zero headers and zero cancels, the `db` handle and runtime role on shard 0, a read error withholding the header, the positive control and negative legs as that role, rollout order and sharded startup (the recommendation: `--migrate-only` every shard first; a worker on an unmigrated shard refuses to start; the header fail-safe while absent), permanent marking and whether an operator can clear it, and the mixed-version case keeping the registry empty and the never-marks legs.
3. Compares the candidate mechanisms (at least the earlier draft's registry (S5r), a statement-level opted-in refusal of the released due-schedule read, and the insert-only capability-record shape) against the requirements and picks one, with a short paragraph a maintainer can overrule. States what a `42501` on `pg_catalog.pg_control_system()` does on each path.
4. Gives the failure table (condition, behaviour, repair owner, one named test or mutant for the later task), the ordered work slices that will implement it (each small enough to be one task, with deps, rough size marked UNMEASURED, done-when, deploy order and what a run in flight sees), the slices of #3552 it unlocks (S5c/S5d/S5e/S5) and what each then still needs, the open questions for the owner with recommendations, and the UNMEASURED list.
No code, no migration, no test, no workflow change.

## Acceptance
- `Closes #5116` and `Refs #3552` on their own lines; READY PR; body with summary, the reads list, the choice in one paragraph, open questions, UNMEASURED; Deviations (or none); changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
