# Contract: cleat-4946-slice-3b-deploy-admission — the definition POST's capability check

**Parent:** cleat-4946-slice-3-admission

The base is `origin/develop` at your rebase, which contains 3a (`admin.registered_capabilities`, `engine/capability_record.go`, the registration write, the Worker fields). The PR targets `develop`.

## Scope

The definition POST's admission check, its declared refusal body, the override record, the unmeasured path, the shared required-set derivation helper, and the `cleat deploy` stderr print. Design: `docs/design/tier-capabilities.md` §9.9 item 2 and §9.10. The claim-time backstop is 3c's and is not yours.

## Files

- `migrations/{postgres,mysql,mssql}/` — one new migration per dialect (the override table)
- `engine/capability_admission.go` (new)
- `cmd/cleat-worker/capability_admission_gate.go` (new), `cmd/cleat-worker/capabilities_required.go` (new, the shared derivation helper), `cmd/cleat-worker/server.go` (`createDefRequest` + the POST handler + the 201 body)
- `cmd/cleat/main.go` (the unmeasured print only — declared Deviation, below)
- `docs/how-to/deploy-workflows.md` (a capability-admission paragraph beside the plugin-deps one at ~:263-281)
- `migration/the_shared_schema_surface_is_a_declared_list_test.go` — one entry
- `changelog.d/<issue>-capability-admission.md`
- tests under `engine/` and `cmd/cleat-worker/`
- **Not** `setup.go`'s pre-flight block, the bound, `engine/store_lifecycle.go`/`mysql_lifecycle.go`/`mssql_lifecycle.go`/`query_builder.go`/`store_types.go` (3c's), the registration write (3a's), `.github/workflows/`, `deploy/`, `CHANGELOG.md`, `tiers.yaml`

## Migrations — binding

- Next free number per dialect at your rebase (3a took PG 028 / MySQL 026 / MSSQL 043, so expect one higher — re-check; on a collision at the merge queue, renumber, do not merge around it).
- Table `admin.capability_admission_overrides`, shape copied from `admin.plugin_dep_overrides`: `override_id`, `occurred_at`, **`for_tenant_id`** (never `tenant_id` — SQL Server's `admin.drop_tenant` deletes every table with a `tenant_id` column, and this record is kept after a drop), `definition_name`, `definition_version`, `via`, `actor`, `missing_capabilities` as JSON text. Append-only by privilege (no DELETE granted). Add it to the declared shared-schema list with its reason.

## Engine code — `engine/capability_admission.go` (new)

- `type MissingCapability struct { ID, Code, Detail string }` **with json tags** `id`, `code`, `detail` (E9/#4935: the plugin precedent's `MissingPlugin` has none and leaks Go field names — do not copy that defect).
- `ErrUnmetCapabilities`; `UnmetCapabilitiesError{Missing []MissingCapability}` with `Is(ErrUnmetCapabilities)` and a way to read the ids.
- `ErrCapabilityRecordUnavailable` — the fail-closed analogue of `ErrPluginSourceUnavailable`.
- `ErrCapabilityOverrideNotRecordable`.
- `CheckCapabilities(ctx, src CapabilitySource, required []string) error` — zero required ids ⇒ no read, nil error. Per id: some `served` row ⇒ met; only `disabled` rows ⇒ `disabled-by-deployment` naming the source in `detail`; no row ⇒ `tier-lacks-capability`.
- `EnforceCapabilities(ctx, src, required, opts)` mirroring `EnforcePluginDeps`: runs the check; on refusal with the override asked for, logs WARN and writes the override record **before anything else**, then proceeds; asked-and-unwritable ⇒ `ErrCapabilityOverrideNotRecordable`. `CapabilityRecordAccess` / `CapabilityRecordSplit`, typed-nil safe, as `RegistrySplit` is.
- The override recorder mirrors `engine/plugin_dep_overrides.go`.

## Worker code

- `capabilities_required.go` (new): `requiredCallIDsFor(wasmBytes []byte) (ids []string, unmeasuredReason string, err error)` — **`contract/validate.DeriveImports`, then `validate.Resolve(loadedRegistry(), imports)`, filtered to `call.*`**. Never `wasm.StrictImportList` directly: on a component it returns 0 imports and **no error** (MEASURED 2026-12-12), which would read every component as "requires nothing". `unmeasuredReason` is non-empty for: not a wasm binary, a component, an unparseable import section, and an artefact ABI newer than the registry. **This function is 3c's consumed interface — name and signature exactly as written.**
- `capability_admission_gate.go` (new): the analogue of `cmd/cleat-worker/plugin_deps_gate.go`. Signature your choice, but it must return the unmeasured payload (nil when the required set was known) for the handler to put in the 201 body, alongside whether it refused — e.g. `capabilityAdmission(w, r, name, version, wasmBytes, allowMissing bool) (unmeasured *UnmeasuredCapabilitySet, refused bool)`. Its outcomes:
  - unmeasured ⇒ admit; WARN log naming the definition name and version; record nothing (no override row, no pool write); surface the `capability_check` payload to the 201 body;
  - ids to check and an unreadable record ⇒ **501** (`ErrCapabilityRecordUnavailable`) — fail closed;
  - missing and no override ⇒ **422**, body `{"error": …, "missing_capabilities":[{"id","code","detail"}]}`;
  - missing and override ⇒ run the check anyway (so the names are known), WARN with tenant/definition/version/via/actor, record the override, proceed; the override record cannot be written ⇒ **501** (`ErrCapabilityOverrideNotRecordable`), nothing else written.
  - The record is read from the same database the plugin gate reads (`s.db` / `s.factory.Dialect()`), including the sharded first-shard note.
- `server.go`: `createDefRequest` gains `AllowMissingCapabilities bool` with tag `json:"allow_missing_capabilities,omitempty"`; the gate is called beside `refusePluginDeps` (~:3781); the 201 body gains `capability_check: {"status":"unmeasured","reason":…}` when unmeasured. Note `decodeBody` does **not** set `DisallowUnknownFields`, so a misspelt override name silently means false — the docs paragraph must spell the exact name.
- `cmd/cleat/main.go`, beside the `plugin_deps_unknown` warning (~:1312): when the derivation for the artefact being deployed is unmeasured, print the reason to stderr as a warning (~10 lines; no HTTP — `cleat deploy` writes `workflow_defs` with raw SQL at ~:1359 and never sees a response body). **Declared Deviation**: TASK item 3 requires this and the parent contract's Files list does not name `cmd/cleat/`; state it under Deviations in the PR body.
- `docs/how-to/deploy-workflows.md`: a paragraph beside the plugin-deps section, stating the empty-pool consequence out loud: **once this lands, a deploy into a database whose pool record is empty is refused** — every core-module guest imports at least one `env.cleat_*`, the record is written by workers at registration, and "no row" is `tier-lacks-capability`, so "start a worker before the first deploy" becomes a prerequisite for every workflow, not just plugin-using ones; `allow_missing_capabilities` is the way out. Also state the `--enable-workflow-fetch` behaviour change (worked example 5: now refused at deploy where it previously deployed and failed at runtime).

## Tests — red-before each, on the parent commit

HTTP tests drive the definition POST per the repo's existing plugin-gate test pattern; the read paths need all three dialects via `engine/testutil`. Hygiene as in 3a's contract (no dogfood box, no `ws*`/`wt*`/`clew-*` containers, ephemeral ports, fresh database per run, unique ids, `-p 1`, remove everything you start on every exit path).

1. Met (a `served` row seeded by a registration-shaped write) ⇒ 201.
2. Only `disabled` rows ⇒ 422 with `code: disabled-by-deployment` and the source in `detail`.
3. No row ⇒ 422 with `code: tier-lacks-capability`.
4. Unreadable record with ids to check ⇒ 501; **zero required ids ⇒ no read at all, 201** (assert the read never happens — a spy or a missing-table variant).
5. Override ⇒ 201, exactly one `capability_admission_overrides` row carrying the missing ids, tenant, definition, version, via, actor; WARN logged. Override asked for and unwritable ⇒ 501 and nothing written anywhere.
6. Unmeasured (a component fixture and a truncated `.wasm`) ⇒ 201 with `capability_check.status == "unmeasured"` and a reason, a WARN naming the definition and version, and **no** override row and no pool write.
7. **Assert the refusal body's field names from the bytes a client reads** — decode into an anonymous struct with `id`/`code`/`detail` json tags — not from the Go type. This is the mutation that catches a missing json tag (E9/#4935).
8. `requiredCallIDsFor` unit tests: a core module yields its `call.*` imports; a component yields `unmeasured`, never an empty set; a truncated file yields `unmeasured`.

## PR rules (binding)

- `Refs #4946`, `Refs #4930` on their own lines.
- One changelog fragment, `changelog.d/4946-capability-admission.md`, carrying the empty-pool consequence and the `--enable-workflow-fetch` behaviour change.
- Red-before per test, with the mutation named per guard (drop a json tag, invert the fail-closed branch, skip the override write) and why that test and not an unrelated one.
- Deviations: the `cmd/cleat/main.go` edit and the `docs/how-to/deploy-workflows.md` paragraph (both above; the parent contract's Files list names neither, and both carry operator-visible behaviour TASK item 3 requires — say so). Not done: enforcing admission on the three direct-DB deploy writers (`cleatctl deploy workflow` ~:343, `deploy-workflow` ~:240, library install) — `EnforceCapabilities` is provided so adoption is one line each later, and the design mandates the definition POST only.
- No new skip without a skip-ledger line (none expected). Commits end with the trailers, contiguous and last. Public wording. Time: a child of a 180-minute parent — plan to fit.

## Coupling

- **3a TIGHT** — it consumes this table and these types; serialised by its parent edge.
- **3c TIGHT** — it consumes `requiredCallIDsFor` and edits `cmd/cleat-worker` beside you; serialised by its parent edge.
