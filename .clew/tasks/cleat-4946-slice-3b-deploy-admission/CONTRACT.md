# Contract: cleat-4946-slice-3b-deploy-admission — the definition POST's capability check

**Parent:** cleat-4946-slice-3-admission

The base is `origin/develop` at your rebase, which contains 3a (`admin.registered_capabilities`, `engine/capability_record.go`, the registration write, the Worker fields). The PR targets `develop`.

## Scope

The definition POST's admission check, its declared refusal body, the override record, the unmeasured path, the shared required-set derivation, and the `cleat deploy` stderr print. Design: `docs/design/tier-capabilities.md` §9.9 item 2 and §9.10. The claim-time backstop is 3c's and is not yours.

## Files

- `migrations/{postgres,mysql,mssql}/` — one new migration per dialect (the override table)
- `engine/capability_admission.go` (new), `engine/capability_required.go` (new, the shared derivation — see Engine code)
- `cmd/cleat-worker/capability_admission_gate.go` (new), `cmd/cleat-worker/capabilities_required.go` (new, the thin wrapper over the engine derivation), `cmd/cleat-worker/server.go` (`createDefRequest` + the POST handler + the 201 body)
- `cmd/cleat/main.go` (the unmeasured print only — declared Deviation, below)
- `docs/how-to/deploy-workflows.md` (a capability-admission paragraph beside the plugin-deps one at ~:263-281)
- `migration/the_shared_schema_surface_is_a_declared_list_test.go` — one entry
- `engine/testutil/schema.go` — the `PostgresRLSTestRole` grant block only (`:810-819`): one explicit grant for the override table beside 3a's. `admin` has no blanket table grant, so without it an RLS-backed test writing an override fails with `permission denied for table …`.
- `changelog.d/<issue>-capability-admission.md`
- `scripts/skip-ledger.d/` — one fragment per new per-dialect test (see Skip ledger, below)
- tests under `engine/` and `cmd/cleat-worker/`
- **Not** `setup.go`'s pre-flight block, the bound, `engine/store_lifecycle.go`/`mysql_lifecycle.go`/`mssql_lifecycle.go`/`query_builder.go`/`store_types.go` (3c's), the registration write (3a's), `contract/validate/` (reused as-is — the parent contract forbids editing it; that is why the derivation helper lives in `engine/`), `.github/workflows/`, `deploy/`, `CHANGELOG.md`, `tiers.yaml`

## Migrations — binding

- Next free number per dialect at your rebase (3a took PG 028 / MySQL 026 / MSSQL 043, so expect one higher — re-check; on a collision at the merge queue, renumber, do not merge around it).
- Table `admin.capability_admission_overrides`, shape copied from `admin.plugin_dep_overrides`: `override_id`, `occurred_at`, **`for_tenant_id`** (never `tenant_id` — SQL Server's `admin.drop_tenant` deletes every table with a `tenant_id` column, and this record is kept after a drop), `definition_name`, `definition_version`, `via`, `actor`, `missing_capabilities` as JSON text. Append-only by privilege (no DELETE granted). Add it to the declared shared-schema list with its reason.

## Engine code — the derivation, one implementation, two callers

`engine/capability_required.go` (new) carries the ONE implementation of the required-set predicate, because two packages need it and a second implementation is the drift the reviews flagged:

```go
// RequiredCallIDs derives the required call.* ids of an artefact the way
// design §9.3/§9.10 read them. It returns a non-empty unmeasuredReason when
// the required set cannot be judged; ids and reason are never both non-empty.
func RequiredCallIDs(reg *contract.Registry, wasmBytes []byte) (ids []string, unmeasuredReason string, err error)
```

Its rules, in the order `Check` runs them (`contract/validate/validate.go:285-305`):

1. **`validate.DeriveImports(wasmBytes)`** (`contract/validate/validate.go:203`) is called once and always — it yields the form, the import list, and the abi pointer, and the two rules below need them. It is the derivation even when an ABI is present; do not shortcut it.
2. **The ABI rule, checked FIRST — before the form's own unmeasured reason**, the sentence `Check` uses and its comment states: "the artefact's ABI version first, before the form's own unmeasured reason, so a component with a newer ABI reports the newer-ABI sentence" (`contract/validate/validate.go:294-301`): `if abi != nil && *abi > reg.ABIVersion` ⇒ return `(nil, <a reason naming the artefact ABI and the registry ABI>, nil)`. `DeriveImports` does **not** do this comparison — its own doc comment says "it does not compare the abi against a registry — it has none; Check does that" — and `Resolve` takes no abi, so this rule exists **only here**. The order is the reason-text guarantee: for a newer-ABI component, `cleat capability-check` (which is `Check`) and the POST must report the same newer-ABI sentence, not the component sentence, for the same bytes. Both are `unmeasured`, so nothing is admitted or refused differently either way; say so in the PR body rather than silently.
3. **DeriveImports' non-empty `unmeasured` string ⇒ return `(nil, <that reason>, nil)`.** This covers not-a-wasm-binary, a component, and an unparseable import section. Never `wasm.StrictImportList` directly: on a component it returns 0 imports and **no error** (MEASURED 2026-12-12), which would read every component as "requires nothing".
4. **`validate.Resolve(reg, imports)`** (`contract/validate/imports.go`), the requirements filtered to `call.*`. **A `NotInRegistry` finding whose subject is `env.<name>` contributes the id `call.<name>` to the required set** — no worker can ever serve an id the contract does not define, so the pool record will never have a row for it and the POST refuses `tier-lacks-capability`, and 3c's claim path releases such a run: both correct. **A finding for a subject outside `env.*` (e.g. `teavm.*`) is ignored by this helper** — it has no `call.*` equivalent, the validator already reports it, and treating it as unmeasured would exempt every Java guest from the claim check while its `env.cleat_*` imports *are* judgeable. Support (`env.abort`, `teavm`) and WASI imports come back from `Resolve` as notices, not findings, and are skipped. State the not-in-registry decision in the PR body as a decision, not implicitly.
5. Zero ids and no reason ⇒ `(nil, "", nil)`.

**The new import edge, stated precisely.** This gives `engine` two new non-test imports: `contract` (the `*contract.Registry` parameter of `RequiredCallIDs`) and `contract/validate` (`DeriveImports`, `Resolve`). Engine imports neither today, non-test, and there is no cycle — `contract` imports nothing of engine's; `cmd/cleat/capability_check.go:26` already imports `contract/validate` and `cmd/cleat-worker` already imports `contract`, so the direction is precedented. The edge is defensible on the precedent the parent names: `BinaryPluginDeps` lives in `engine` beside `plugin_deps_check.go`, and the parent's Files bullet allows `engine/` "only where the plugin-deps precedent lives". Say the two imports in the PR body; do not claim one. `ARCHITECTURE.md`'s dependency matrix is not an inventory — engine already imports `plugin`, `internal/tenantctx`, `internal/tenantdrop` and `monitoring/prometheus`, none of them listed — so updating it is optional polish, not a requirement of this edge.

`cmd/cleat-worker/capabilities_required.go` (new) is the **pinned thin wrapper** 3c consumes — name and signature exactly:

```go
func requiredCallIDsFor(wasmBytes []byte) (ids []string, unmeasuredReason string, err error)
// = engine.RequiredCallIDs(loadedRegistry(), wasmBytes)
```

`cmd/cleat/main.go`'s print calls **`engine.RequiredCallIDs(contract.Load(), <the wasm bytes it already holds>)`** — the same predicate, not a second implementation. `contract.Load()` is the embedded-registry loader (`contract/contract.go:481`, `func Load() (*Registry, error)` — **read the error**): when `Load` fails, print **nothing** and leave the decision to the POST's own check, which still runs server-side (`cleat deploy` writes `workflow_defs` with raw SQL at ~:1359 and never sees a response body); do not fail the CLI deploy on a registry-load error the POST will judge anyway. The print sits beside the `plugin_deps_unknown` warning (~:1312); when the reason is non-empty, print it to stderr as a warning (~10 lines; no HTTP).

## Engine code — `engine/capability_admission.go` (new)

- `type MissingCapability struct { ID, Code, Detail string }` **with json tags** `id`, `code`, `detail` (E9/#4935: the plugin precedent's `MissingPlugin` has none and leaks Go field names — do not copy that defect).
- `ErrUnmetCapabilities`; `UnmetCapabilitiesError{Missing []MissingCapability}` with `Is(ErrUnmetCapabilities)` and a way to read the ids.
- `ErrCapabilityRecordUnavailable` — the fail-closed analogue of `ErrPluginSourceUnavailable`.
- `ErrCapabilityOverrideNotRecordable`.
- `CheckCapabilities(ctx, src CapabilitySource, required []string) error` — zero required ids ⇒ no read, nil error. Per id: some `served` row ⇒ met; only `disabled` rows ⇒ `disabled-by-deployment` naming the source in `detail`; no row ⇒ `tier-lacks-capability`.
- `EnforceCapabilities(ctx, src, required, opts)` mirroring `EnforcePluginDeps`: runs the check; on refusal with the override asked for, logs WARN and writes the override record **before anything else**, then proceeds; asked-and-unwritable ⇒ `ErrCapabilityOverrideNotRecordable`. `CapabilityRecordAccess` / `CapabilityRecordSplit`, typed-nil safe, as `RegistrySplit` is.
- The override recorder mirrors `engine/plugin_dep_overrides.go`.

## Worker code

- `capability_admission_gate.go` (new): the analogue of `cmd/cleat-worker/plugin_deps_gate.go`. Signature your choice, but it must return the unmeasured payload (nil when the required set was known) for the handler to put in the 201 body, alongside whether it refused — e.g. `capabilityAdmission(w, r, name, version, wasmBytes, allowMissing bool) (unmeasured *UnmeasuredCapabilitySet, refused bool)`. Its outcomes:
  - unmeasured ⇒ admit; WARN log naming the definition name and version; record nothing (no override row, no pool write); surface the `capability_check` payload to the 201 body;
  - ids to check and an unreadable record ⇒ **501** (`ErrCapabilityRecordUnavailable`) — fail closed;
  - missing and no override ⇒ **422**, body `{"error": …, "missing_capabilities":[{"id","code","detail"}]}`;
  - missing and override ⇒ run the check anyway (so the names are known), WARN with tenant/definition/version/via/actor, record the override, proceed; the override record cannot be written ⇒ **501** (`ErrCapabilityOverrideNotRecordable`), nothing else written.
  - The record is read from the same database the plugin gate reads (`s.db` / `s.factory.Dialect()`), including the sharded first-shard note.
- `server.go`: `createDefRequest` gains `AllowMissingCapabilities bool` with tag `json:"allow_missing_capabilities,omitempty"`; the gate is called beside `refusePluginDeps` (~:3781); the 201 body gains `capability_check: {"status":"unmeasured","reason":…}` when unmeasured. Note `decodeBody` does **not** set `DisallowUnknownFields`, so a misspelt override name silently means false — the docs paragraph must spell the exact name.
- `docs/how-to/deploy-workflows.md`: a paragraph beside the plugin-deps section. **Scope the refusal claim to the POST, because that is the only path you gate** — the plugin-deps section beside it presents **four** deploy paths as one gate (`cleatctl deploy workflow`, `deploy-workflow`, `cleat deploy`, `POST /api/definitions`, ~:265-275), and `EnforcePluginDeps` really is called at all four (`cmd/cleatctl/deploy.go:343`, `cmd/deploy-workflow/main.go:249`, `cmd/cleat/main.go:1299`, `cmd/cleat-worker/plugin_deps_gate.go:46`) — so a refusal claim written over "a deploy" would be false for three of the four paths. Write, out loud: **once this lands, a deploy through `POST /api/definitions` into a database whose pool record is empty is refused** — every core-module guest imports at least one `env.cleat_*`, the record is written by workers at registration, and "no row" is `tier-lacks-capability`, so "start a worker before the first deploy" becomes a prerequisite for every workflow, not just plugin-using ones; `allow_missing_capabilities` is the way out. Add one sentence saying the CLI paths (`cleatctl deploy workflow`, `deploy-workflow`, `cleat deploy`) are not yet capability-gated — `cleat deploy` prints the unmeasured warning but admits, and the other two are not gated at all — and that 3c's claim-time backstop is what catches an admitted run nothing can serve. Also state the `--enable-workflow-fetch` behaviour change (worked example 5: now refused at deploy where it previously deployed and failed at runtime) — same POST scoping.

## Blast radius on the EXISTING definition-POST tests — read this before running them

At least four existing tests POST to `/api/definitions` and every one now runs your check: `a_python_client_works_against_a_real_worker_test.go:168` and `a_dag_run_reports_every_task_on_a_real_worker_test.go:239` upload **real built guests** (`cleat build` at the fixture's setup; the fixture guests), so their imports are live and the pool-record check runs for real; `a_plain_text_update_result_fails_the_update_on_every_dialect_test.go:135`, `a_resolved_update_promise_means_its_state_is_stored_on_a_real_worker_test.go:175`, and the plugin-gate tests post **synthetic binaries**, which derive zero required ids (an import-free fixture has nothing for `DeriveImports` to resolve) and are untouched. Whether the real-guest tests pass depends on whether each guest's `env.cleat_*` import ids fall inside the served form the test's worker recorded at registration — **3a's write is live in these e2e tests**, so the seeding mechanism exists; whether it covers every id is UNMEASURED from reading, and that is the point of this paragraph: it must not surface in CI as a mystery 422 you debug as a code defect. The resolution rule, and the forbidden shortcut: verify each guest's ids against the served form; where a fixture's import maps outside it, **seed the row in the test setup** (a registration-shaped write into `admin.registered_capabilities`); do **not** add `allow_missing_capabilities: true` to a test payload to make it pass — that exercises the override path instead of the met path and masks the gate across the e2e surface, a green that measures less. Say in the PR body which tests you checked and which needed seeding.

## Tests — red-before each

HTTP tests drive the definition POST per the repo's existing plugin-gate test pattern; the read paths need all three dialects via `engine/testutil`. Hygiene as in 3a's contract (no dogfood box, no `ws*`/`wt*`/`clew-*` containers, ephemeral ports, fresh database per run, unique ids, `-p 1`, remove everything you start on every exit path).

1. Met (a `served` row seeded by a registration-shaped write) ⇒ 201.
2. Only `disabled` rows ⇒ 422 with `code: disabled-by-deployment` and the source in `detail`.
3. No row ⇒ 422 with `code: tier-lacks-capability`. Include the not-in-registry case here: an artefact importing an `env.<name>` the contract does not define ⇒ 422 `tier-lacks-capability` for `call.<name>` (rule 4 above).
4. Unreadable record with ids to check ⇒ 501; **zero required ids ⇒ no read at all, 201** (assert the read never happens — a spy or a missing-table variant).
5. Override ⇒ 201, exactly one `capability_admission_overrides` row carrying the missing ids, tenant, definition, version, via, actor; WARN logged. Override asked for and unwritable ⇒ 501 and nothing written anywhere.
6. Unmeasured (a component fixture and a truncated `.wasm`) ⇒ 201 with `capability_check.status == "unmeasured"` and a reason, a WARN naming the definition and version, and **no** override row and no pool write.
7. **Assert the refusal body's field names from the bytes a client reads** — decode into an anonymous struct with `id`/`code`/`detail` json tags — not from the Go type. This is the mutation that catches a missing json tag (E9/#4935).
8. `RequiredCallIDs` unit tests (drive the engine function directly): a core module yields its `call.*` imports; a component yields `unmeasured`, never an empty set; a truncated file yields `unmeasured`; **an artefact whose metadata ABI is newer than the registry's yields `unmeasured` with the newer-ABI reason, never ids with an empty reason** (build the fixture by patching the metadata section's abi byte, or take `contract/validate`'s own ABI fixture if it has one — say which); an `env.<name>` import absent from the registry yields `call.<name>` in the ids.

## Skip ledger — binding (not "none expected")

The tests above run over `registeredBackends` (`engine/store_backends_test.go:30`), and each backend's `Setup` calls `testutil.TestDB`, which **skips** an unconfigured dialect — so in `test-go/engine` (PostgreSQL-only DSN) and in each `multi-db/*` job, every per-dialect test adds two skips its job's budget does not cover, and `scripts/check-skip-budget.sh`'s budget is the SUM of its ledger lines. **One fragment per new per-dialect test**, in its own file in `scripts/skip-ledger.d/` (format and naming in that directory's README), one line per job the test skips in, shaped like the precedent `test-the-plugin-check-release-counter-is-stored-fenced-and-cleared.tsv` (three lines: `test-go/engine` 2, `multi-db/mysql` 2, `multi-db/mssql` 2). Derive the job set from the ledger's keys (`scripts/check-skip-budget.sh` + `scripts/skip-ledger.d/README.md`), not by guessing. Prove the counts by NAME with only one dialect's DSN set at a time, and read the skip names.

## Red-before — binding

Red-before per test, with the mutation named per guard (drop a json tag, invert the fail-closed branch, skip the override write, **delete rule 2 of `RequiredCallIDs`**) and why that test and not an unrelated one. **Where a new test cannot compile against the parent commit — any test naming a new symbol (`RequiredCallIDs`, `CheckCapabilities`, `capability_admission_overrides`, the gate) — the named mutation *is* the red-before**: apply the mutation, watch the named test go red for the named reason, restore, verify the restore by content. A compile failure (`[build failed]`) is not a falsification and must not be reported as one (CLAUDE.md *Ground rules*).

## PR rules (binding)

- `Refs #4946`, `Refs #4930` on their own lines.
- One changelog fragment, `changelog.d/4946-capability-admission.md`, carrying: **the empty-pool consequence for the definition POST, scoped exactly as the doc paragraph is scoped** (the POST refuses; the CLI paths are not yet gated — `cleat deploy` warns and admits); the `--enable-workflow-fetch` behaviour change; **and one clause stating that 3b without 3c is the design's "advisory pass" state — the deploy check refuses the clearly-unservable, but a met check is advisory until 3c's claim-time backstop lands and makes it binding.** Between this PR and 3c's, the changelog entry must not read as a complete gate.
- Red-before per test, per the section above.
- Deviations: the `cmd/cleat/main.go` edit and the `docs/how-to/deploy-workflows.md` paragraph (both above; the parent contract's Files list names neither, and both carry operator-visible behaviour TASK item 3 requires — say so). Also note the new `engine → contract` **and** `engine → contract/validate` import edge (the parent contract said `contract/validate/` reuse as-is — nothing there is *edited*, but engine now *depends* on it; that is the price of one derivation with two callers, and the precedent is `BinaryPluginDeps` living in `engine` beside `plugin_deps_check.go`). **Not done, explicitly listing `cleat deploy` among them:** enforcing admission on the four non-POST deploy paths — `cleat deploy` (~:1299) gets only the unmeasured print and admits regardless, `cleatctl deploy workflow` (~:343), `deploy-workflow` (~:240), and library install are not gated at all — `EnforceCapabilities` is provided so adoption is one line each later, and the design mandates the definition POST only.
- **Skip-ledger fragments as the section above requires.** Commits end with the trailers, contiguous and last. Public wording. Time: a child of a 180-minute parent — plan to fit.

## Coupling

- **3a TIGHT** — it consumes this table and these types; serialised by its parent edge.
- **3c TIGHT** — it consumes `requiredCallIDsFor` (the pinned wrapper) and edits `cmd/cleat-worker` beside you; serialised by its parent edge.
