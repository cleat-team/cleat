cleat#4176: generate `worker-config.md`'s flag table from `flag.VisitAll` and fail a guard when the committed table is stale or a flag has no row

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new generator under `scripts/`, `docs/reference/worker-config.md` (the table and its markers only), `cmd/cleat-worker/a_documented_default_matches_the_code_test.go` (or its sibling), the guard registration that the Lint job already runs (`scripts/check-doc-consistency.sh`'s list or the Makefile target), their tests, and one `changelog.d/` fragment if the guard change ships. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4176 (decision relayed 2026-11-19): `docs/reference/worker-config.md` is handwritten and checked in one direction only — `TestEveryDocumentedFlagDefaultMatchesTheCode` compares each `### --flag` row's Default cell with `flag.VisitAll`, and **skips flags with no row**, so a flag can be added undocumented, and a row's Type, units and description can say anything. cleat#4172 made flags and engine constants comparable; the table itself is still text a person edits.

**Read at your head, and quote what you find:** `docs/reference/worker-config.md`'s table structure and any markers; `cmd/cleat-worker/a_documented_default_matches_the_code_test.go` (what it parses and what it skips); `scripts/check-doc-consistency.sh` (the "committed output matches the generator" shape the issue names) and how the Lint job's guard list is assembled; how the pre-push battery registers guards.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4176` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **A generator** that walks `flag.VisitAll` and writes each flag's name, type, default and usage into the table **between markers**, leaving the human prose around it untouched; the generator is deterministic (same output on a second run).
2. **A check that regenerates and fails when the committed file differs** — the shape `check-doc-consistency.sh` already uses for ABI.md — registered where the Lint job's guard list already runs. **If registering it needs a `.github/workflows/` edit, stop and say so** (that is an owner push); the pre-push battery and the guard script are enough for this task's acceptance, with the workflow registration named as the follow-up.
3. **A flag with no row is a failure**, not a silent omission — the exact gap the current test leaves.
4. **Tests:** the generator's output is byte-identical on a second run; mutate a Default cell → the check red; add a flag without a row → the check red; the existing default test still passes.
5. **One `changelog.d/` fragment** only if the guard ships (`changed:`/none — say which).

**Not for this task:** the flags' semantics, `every_engine_default_has_one_owner_test.go`, any workflow file (see step 2), any migration.

## Acceptance

- The table is generated between markers; a stale table or an unlisted flag fails the check, shown red with the mutant; the prose is unchanged.
- The check runs in the guard set the Lint job already uses, or the needed workflow registration is named as a follow-up with the reason.
- `gofmt`, `go vet`, the touched packages' tests, `scripts/check-doc-consistency.sh`, the guards.

CONTRACT.md is binding and wins where this file and it disagree.
