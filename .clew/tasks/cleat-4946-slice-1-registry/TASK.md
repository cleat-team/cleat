cleat#4946 slice 1: the capability registry, its loader with three read modes, and the served capabilities route

**Scope, first line: a new `contract/` package, the admin route that serves the advertisement, and the registry's closure guards. No workflow file, no engine behaviour, no schema migration.**

## Why this task exists

Slice 1 of the 5-slice decomposition in `docs/design/tier-capabilities.md` (§14), the critical path's first step. The owner decided §13 on 2026-12-12: **O1 all workflow-facing ids mandatory** (no `requirement` field), **O2 limits are operator data** (no contract floor), **O3 the registry lives at `contract/capabilities.yaml` with a Go package beside it**, **O4 names as proposed** (`GET /api/admin/capabilities`, field `deployment_tier`), **O5 WASI imports are a notice in v1**, **O6 record the change-feed variance with a shrink-only baseline**. **READ `docs/design/tier-capabilities.md` §3–§10 and §14 at your head** — it is the specification; this text is the scope and the binding decisions, not a substitute.

## For this task

1. **The registry** at `contract/capabilities.yaml`, embedded by a Go package beside it (O3, `go:embed`). Its schema is §6.1: `schema_version`, `registry_version`, `abi_version`, and one row per capability with `id`, `kind` (`call` | `guarantee`), `role` (`workflow-facing` | `plumbing` | `legacy-noop`), `spec:` (must resolve — R5), `since_registry`, optional `wit:`, optional `removed_registry`. One `call.*` id per export, one-to-one (E3/E27), with the three roles §3.1 assigns. Guarantee rows only where the contract text exists. **Re-run the anchor slugger for every `spec:`** (§6.1 says why: `ABI.md` anchors carry section numbers; do not copy them).
2. **One loader with three read modes**, as §8's read modes define (the registry file, the advertisement file form, the served JSON). An unknown id (or unknown limit name, R7) **fails closed in every mode** (D3, D6) — never silently ignored.
3. **The served form**: `GET /api/admin/capabilities`, registered through the same admin-API gate as `/api/admin/health` (E10), body a **declared Go wire type with json tags** (E9/#4935) — do not return an engine struct. Header plus `capabilities` / `disabled` / `unavailable` / `limits` per §6.2. `disabled` from a `database-setting` is read **per request** from the store (E25), never cached at startup.
4. **The file form** shipped with the implementation: `deploy/capabilities/database.yaml` (the slice-level path decision), stating what the database tier claims, with the `only:` qualifier for the change-feed guarantee exactly as §6.2/§6.3 describe (O6: `unavailable` is "not granted", not "not implemented").
5. **The closure guards**, following the repo's guard conventions (tests in the `contract` package and/or a `scripts/` checker; do not edit `.github/workflows`): R1 subset, R2 completeness (every live `workflow-facing` id present, qualified entries as declared variance with the shrink-only baseline file), R5 (`spec:` resolves, with a misspelt-anchor negative control), R6/R8 (registry closed against the exports and against the WIT, in the directions §8 defines — no rule closes id→WIT), R7 (closed limit vocabulary), R9 (an `(internal` heading must be `plumbing`), R10 (closed `only:` keys). Print the per-id coverage table with `partial` + excluded shapes for every qualified id.

## Acceptance

- **Mutations, each shown red then green**: an export with no registry entry fails; a registry entry with no export fails; a misspelt `spec:` anchor fails; a new qualified id fails against the baseline; an unknown id fails closed in all three read modes.
- The route returns the declared wire type, and a test asserts the json field names (the wire contract) rather than Go field names.
- `go build ./...`, `go vet`, `go test` for the packages touched; the repo's tree-scanning guards.
- One changelog fragment (a new operator-visible route and a contract file).
- If a `.github/workflows` change is genuinely needed to run a guard in CI, **STOP and report it**; do not edit a workflow file.

CONTRACT.md is binding and wins where this file and it disagree.
