# Tier capability sets and the workflow-vs-tier validation contract (cleat#4946)

**Status: design, not implemented.** A maintainer reads it and decides afterwards. Nothing here is built, and this change adds no code, schema, route, workflow or CI job.

Written 2026-12-11. Code read on `develop` at `271737f2`. Refs #4946 and #4930 (plain hash).

**Labels.** Every claim carries one. **READ**: a line read in the tree at that commit, with its file and line (lines are "as of `271737f2`" and drift; re-find the cited text by its quoted words). **DERIVED**: reasoning from the READ or MEASURED line beside it. **MEASURED**: a command was run; the command and date are given. **UNMEASURED**: not checked; what would check it is said. A **recommendation** is labelled as one and is not DERIVED.

**Terminology.** "Tier" in this document means a **deployment tier**: the database-only implementation that exists today, and a Temporal-like one that may exist later. It never means the support tiers 1, 2 and 3 of `tiers.yaml`, which stay the source of truth for what is supported. This document grants no support claim. Where it needs to say that a deployment shape is or is not supported, it quotes `tiers.yaml` rather than deciding.

---

## 1. What this document decides, and what it leaves

The three asks in #4946, and where each is answered:

| ask | answered in |
|---|---|
| 1. A tier advertises a capability set, machine-readable | *What a capability is*, *Two artefacts*, *Deployment shape* |
| 2. Tooling validates a workflow against a tier's set; two distinct findings | *The validation contract*, *When each finding is reachable* |
| 3. The set is a subset of the developer contract, never a superset; what an unknown capability does | *The subset rule and its enforcement* |

The decisions this design takes, each argued where it appears:

| # | decision |
|---|---|
| D1 | A capability is a stable string id naming one developer-contract commitment. The registry has two kinds: **call** and **guarantee**. |
| D2 | Two artefacts: a **registry** (developer-contract data) and a tier **advertisement** (operator-contract data, by audience). |
| D3 | An unknown id fails closed in every read mode. |
| D4 | Every workflow-facing id is mandatory for conformance. `optional` is an owner decision (O1). |
| D5 | Limits are operator data, outside the subset rule (a recommendation; O2). |
| D6 | One loader, three read modes. Completeness (R2) is checked by the tier guard, and a worker is not refused start for failing it. |
| D7 | The registry is closed against `ABI.md`, the export set and the WIT, in both directions. |
| D8 | Every import module has one rule. Since slice 5 (2026-12-13), the CLI derives component requirements and exits 2 when it cannot read them. |
| D9 | Exit codes 0 / 1 / 2, with "could not establish" never sharing a status with a finding. |
| D10 | Deploy admission is pool-wide and claim time releases with a bound, matching the plugin-dependency precedent. |
| D11 | An unknown required set is admitted and reported `unmeasured`. An unreadable target record fails closed. |
| D12 | Guarantees are judged tier-side in v1. The per-workflow findings cover the call surface. |
| D13 | A deployment shape that does not claim an id (a dialect, a sharded worker) is stated, not hidden: a qualifier in the file form and an `unavailable` state in the served form. |

The decisions this document **does not** take are in *Open decisions for the owner* (O1 to O6). Non-goals:

- implementing anything;
- editing the classifications in `docs/design/implementation-boundary.md` (the inventory, #4943), which this document cites and does not change;
- deciding #4940 (the plugin public surface), or the plugin storage question it raises;
- writing an ordering contract (see *What this design does not cover*);
- judging whether `--enable-workflow-fetch` or the change-feed switch is itself a leak in the developer contract. Both are recorded as facts (E17, E25), because a capability set has to represent them either way.

---

## 2. What was read

Everything below was READ on `271737f2` unless it says otherwise. Re-find a line by its quoted words.

| # | claim | where |
|---|---|---|
| E1 | The owner's split, from #4930 comment 3, quoted in #4946 and in the inventory: **developer contract (tier-invisible)** is "ABI, SDK calls, replay/durability/idempotency/ordering semantics, APIs", identical on every tier. **Operator contract (tier-aware)** is "deployment shape, scaling, configuration, limits, failure modes". Its rule: "a tier dependency in the developer surface is a defect; tier-specific material in operator docs is its home." `/api/admin/*` is the operator contract. | `docs/design/implementation-boundary.md` (section 1, "The owner's target" and the sentence after it); #4946 |
| E2 | The capability set is outside the inventory's scope, and there is a gap row for it. | `implementation-boundary.md`, the paragraph beginning "**Out of scope.** Comment 3 proposes a tier capability set", and row 17 of its gap table |
| E3 | The durable-call surface is the `env` export set of the engine's host-function registration. Re-derive it: `grep -oE '\.Export\("[^"]+"\)' engine/imports.go \| sed 's/.*Export("//;s/")//' \| sort -u`. **Exactly three exports are unprefixed** (`plugin_call`, `plugin_call_streaming`, `set_query_state`), so a `cleat_`-prefix filter drops calls (the trap CLAUDE.md records). This document publishes no count, because the count moves and `scripts/check-host-call-counts.py` fails a wrong one. | `engine/imports.go` |
| E4 | The prose spec is `ABI.md`; the ABI version is `wasm.CurrentABIVersion`. | `ABI.md`; `wasm/metadata.go`, `const CurrentABIVersion` |
| E5 | The Component Model form of the surface is package `cleat:host-calls` in `python-sdk/wit/cleat.wit`; world `cleat-workflow` imports every interface except `outcomes`, which declares only the `call-failure` type and no function. **The WIT is a subset of the export set, not the same surface.** MEASURED 2026-12-11: pairing each function of the interfaces the world imports with the export set (kebab to snake case, trying the name as is and with a `durable_` prefix, against the export with and without its `cleat_` prefix), the exports **with no WIT function** are `cleat_complete`, `cleat_interrupt_requested`, `cleat_json_parse`, `cleat_json_stringify`, `cleat_poll_work` and `cleat_start_detached`, and the WIT functions with no export are none. `ABI.md`'s changelog independently records that `cleat_start_detached` is not bound in Python, because its string return cannot take the `-> u64` WIT shape that `durable-run-detached` has. The pairing was a throwaway script over the file's `name: func` lines with comments stripped. A mismatch in naming convention is the likeliest way it errs, so slice 1 re-derives it. | `python-sdk/wit/cleat.wit` (the `world cleat-workflow` block); `ABI.md` |
| E6 | A set-versus-code guard already exists and is the precedent for the subset guard: `scripts/check-doc-consistency.sh` compares `ABI.md`'s call set with `engine/imports.go` and fails on either difference. | `scripts/check-doc-consistency.sh` |
| E7 | **The tree's import helpers read core modules only.** `readImportSection` and `readImportModuleNames` accept only `hasWasmHeader`, on purpose (cleat#2936: section id 2 means "import" in a core module and "core instance" at a component's top level). On a component `NeededEnvImports` returns nil, which its caller reads as "register everything", and `hasComponentModelImports` returns false. So the tree has **no reader that lists a component's imports**. The form is detectable from the header: `hasWasmHeader`, `hasComponentHeader`, `isComponentWasm` (`engine/helpers.go`). `readCustomSection`, by contrast, says in its comment that it is safe on either header ("verified against a real componentize-py artifact"), so `ReadMetadata` reads a component's `cleat.metadata` section (READ from that comment; not run in this task, so UNMEASURED as behaviour). `wasm.Metadata` carries, among others (`wasm/metadata.go` has the full struct, which also holds `workflow_name`, `workflow_version`, `min_compatible_version` and `child_binding_policy`), the fields this design reads: `abi_version`, `plugin_deps`, `plugin_deps_unknown`, `child_versions`, `language` and `entry_points`. | `wasm/metadata.go`; `engine/helpers.go` |
| E8 | An ABI-version gate already exists on redeploy: "ABI version mismatch: old=%d new=%d". | `engine/version_compat.go` |
| E9 | The plugin gate's 422 body uses `engine.MissingPlugin` entries tagged `name`, `constraint` and `declared_by` since #4935. #4935 is the standing lesson: a body a client reads is a **declared wire type**. An unreadable registry (`ErrPluginSourceUnavailable`) answers **501**, not a generic failure. | `cmd/cleat-worker/plugin_deps_gate.go`; `engine/plugin_deps_check.go`; #4935 |
| E10 | The operator-contract HTTP home is `/api/admin/*`, and every route there is registered through `adminAPIOnly`, which answers the 404 of an unregistered path **unless `--enable-admin-api`** is set (off by default). A 404 from a capability route therefore cannot be read as "advertises nothing". | `cmd/cleat-worker/app.go`, `registerRoutes` and `adminAPIOnly` |
| E11 | Limits today are per-deployment worker flags: `--max-body-size`, `--max-priority-magnitude`, `--wasm-memory-max-mb`, `--wasm-instance-timeout`, `--max-queued`. | `cmd/cleat-worker/config.go` |
| E12 | Guarantees with contract text in API terms: idempotency (the `Idempotency-Key` header, "Duplicate calls: one policy, every endpoint") in `docs/reference/workflow-lifecycle.md`; the change-feed cursor and its `410` in `docs/reference/change-feed.md`. **Ordering has none**: the inventory says "No page states run ordering as API behaviour (UNMEASURED beyond the pages in area 2.3)". The qualifier is carried here. | as listed; `implementation-boundary.md` area 2.2 |
| E13 | `cleat vet` is a source-level, per-language check, not a check over a built artefact. | `cmd/cleat/main.go`, `case "vet"` |
| E14 | The issues this design bears on. **#4946** (the asks). **#4930** (the spine). **#4883**: a black-box suite over the HTTP API, "about ten scenarios", run on all three dialects; it "depends on #4877". **#4935**: send declared wire types, not storage structs; it fixes the form of the new route's body. **#4936** and **#4937**: operator and `cleat` commands with no HTTP route; they bear on where a CLI check may run (a command that needs a database cannot be a developer's check). **#4938**: the Go SDK test harness exports engine types; it bears on `cleat/wasmtest`, not on this design. **#4939**: reference pages state schema as semantics; the guarantee `spec:` anchors point at pages it will edit, which is why a spec check exists (R5). **#4940**: the plugin public surface is SQL-typed; it is why `plugin_deps` stays on its own gate here. **#4941**: the exported raw-handle surface of `engine`; adjacent, and not touched. | `gh issue view N --repo cleat-team/cleat`; cited only for what they say |
| E15 | **MEASURED 2026-12-11** with `wasm-tools` 1.261.0: `wasm-tools component wit tests/plugin-harness/testdata/pythonworkflow/call_all_plugins.wasm.component.wasm \| grep -E '^\s*import '`. The top-level imports are `cleat:host-calls/<interface>` and `wasi:<package>/<interface>@0.2.0`, and nothing else. **The fixture is stale against the WIT.** It imports `durable-extended-children` and `durable-stream-state`, which no tracked `*.wit` defines (`git ls-files '*.wit' \| xargs grep -l 'extended-children\|stream-state'` prints nothing), and it imports neither `durable-cron` nor `durable-wait`. It last changed at `5dbf4e72` (2026-06-21). So the interface-to-call mapping cannot be settled from this fixture; it needs a component built from today's WIT. | the fixture; `python-sdk/wit/cleat.wit` |
| E16 | Host modules a guest may import that are **not** in `engine/imports.go`: `env.abort` (`engine/runtime.go`; wasmtime in `engine/wasmtime_wasi.go`), `teavm.*` (`engine/runtime.go`), and `wasi_snapshot_preview1.*` including `reset_adapter_state`, served under a refusal policy (`engine/wasi_policy_wasmtime.go`, `wasiIsFatal` in `engine/wasi_policy.go`). `grep -c 'Export("abort")' engine/imports.go` prints 0. Re-derive the module list with `grep -rn 'NewHostModuleBuilder("\|linker.FuncNew("\|hostFunc(linker, "' --include='*.go' engine \| grep -v _test`. | as listed |
| E17 | **A deployment flag already removes a developer-contract call.** `--enable-workflow-fetch`, default false: "while off every cleat_fetch fails with an error that names this flag." `cleat_fetch` is in the export set (E3). The flag is per process, so a pool can be mixed. | `cmd/cleat-worker/config.go` (`enableWorkflowFetch`) |
| E18 | **The tension over limits, with both sides.** #4946 ask 1 puts "the limits it enforces" in the capability set, and ask 3 says the set is "a subset of the developer contract". #4930 comment 3 lists **limits** under the *operator* contract, beside deployment shape and scaling. | #4946; `implementation-boundary.md` section 1 |
| E19 | **The plugin-dependency precedent is pool-wide, and its claim check releases.** "Met" means "some worker has registered a plugin of that NAME at least once"; "a pass here is advisory at write time, and the claim-time release is what actually decides" (`engine/plugin_deps_check.go`, header comment). The deploy route reads the registry "worker registration writes" (`cmd/cleat-worker/plugin_deps_gate.go`), which is `admin.registered_plugins` (`registered_plugins` on MySQL): "written at registration ... and NOTHING deletes from it", because `admin.workers` rows are deleted on shutdown and by the expiry sweep (`engine/plugin_registry.go`). At claim time an unmet dependency **releases the run for another worker**: "a pool mid-rollout is heterogeneous by definition" (cleat#1710, `cmd/cleat-worker/setup.go`, pre-flight checks). Only after `pluginCheckExhausted` (bound `engine.MaxConsecutivePluginCheckReleases`; this document cites the name and not the value) is the run failed (cleat#4857, `cmd/cleat-worker/plugin_check_bound.go`). "a release for any other reason neither adds to the count nor resets it." `ErrPluginSourceUnavailable` fails closed when there are dependencies to check and nothing to check them against. | as listed |
| E20 | **The precedent for "the gate cannot check this" is `plugin_deps_unknown`.** "A non-empty list means ... the deploy gate cannot check and deploy says so." The deploy proceeds; it is not refused. `cleat deploy` prints it. | `wasm/metadata.go` (`PluginDepsUnknown`); `cmd/cleat/main.go` |
| E21 | **Python is a tier-1 language and builds a component.** `tiers.yaml` listed `languages: [go, python]` for the tier-1 engine entry when this was read (typescript joined on 2026-12-23, cleat#4185, and builds a module rather than a component), and `python-sdk/cleat_sdk/build.py` stamps `cleat.metadata` into the component componentize-py produces. So refusing an artefact whose imports cannot be listed would refuse every tier-1 Python deploy until a component reader exists. | `tiers.yaml`; `python-sdk/cleat_sdk/build.py` |
| E22 | **Two tracked WIT files declare `cleat:host-calls`**: `python-sdk/wit/cleat.wit` and `engine/testdata/csharp_defer_order/wit/cleat.wit` (`git ls-files '*.wit'`). MEASURED 2026-12-11 with a throwaway script over the `name: func` lines of each, comments stripped: **the test copy is a function-level subset of the Python SDK's.** It declares no function the source lacks, and the source declares three the copy lacks: `side-effect-recorded` (interface `durable-extended-lifecycle`), `durable-wait-for-event` and `durable-wait-for-event-resumable` (interface `durable-wait`, which the copy lacks entirely). Signatures were not compared, so "subset" is a claim about function names. | as listed |
| E23 | `ABI.md` call headings carry a section number, so every anchor starts with it: ``#### 2.4 `cleat_sleep` `` slugs to `24-cleat_sleep`. A slugger exists (`scripts/check-app-design-docs.py`, `slugs`: lowercase; keep alphanumerics, space, `-` and `_`; space to `-`; a repeat gets `-N`). `grep -n '^#### ' ABI.md` lists the headings. | as listed |
| E24 | **`/api/admin/*` is about audience and a deployment-wide flag, not about which caller may use it.** "the operator turns the routes on, and while they are on any authenticated key can call them." `auth.OperatorMiddleware` (cleat#2169) "does NOT narrow this gate ... a TENANT key still calls these routes while the flag is on." | `cmd/cleat-worker/app.go`, comment above `adminAPIOnly`. **SUPERSEDED 2026-12-27 (cleat#5297):** drain, sweep and capabilities refuse tenant keys with 403; the flag still only mounts the routes. |
| E25 | **The change feed is a guarantee whose availability is a database setting, off by default on every dialect, and not granted everywhere.** (i) "Served on PostgreSQL, off until a database administrator switches it on" (`docs/reference/change-feed.md`, first paragraph); "The switch is off by default, and while it is off the route answers `409 change_feed_disabled`" (`docs/operations/change-feed.md`). (ii) The switch is **a row in the database**, flipped by `admin.change_feed_enable` and `admin.change_feed_disable`, with no worker restart. It is not a process flag. (iii) `tiers.yaml`, entry `change-feed`: "SUPPORTED on postgres, and off until an administrator switches it on — NOT on mysql, sql server or a sharded worker". The reference page's status table: a sharded worker answers `501` (MEASURED there by `TestAShardedWorkerIsRefusedWith501`), and MySQL and SQL Server answer `409` while their switch is off. (iv) Neither the feed's reference page nor `tiers.yaml` grants it on MySQL or SQL Server. | as listed |
| E26 | **Where a required set can be derived, at each point it is needed.** The deploy handler holds the artefact bytes: `engine.BinaryPluginDeps(wasmBytes)` is called with them in `cmd/cleat-worker/server.go` (`handleCreateDefinition`). The claiming worker holds the module it loaded: its pre-flight checks read `wfMeta`, "the binary THIS worker loaded" (`cmd/cleat-worker/setup.go`). So both points can **re-derive** a required set from the artefact; neither needs it persisted. | as listed |
| E27 | **Three exports were not developer-facing calls, in the spec's own words; two remain (cleat#4108 removed the third on 2026-12-31).** `cleat_poll_work` and `cleat_complete`: "internal plumbing specific to the Go `wasip1` export/dispatch protocol, not calls a workflow author invokes directly"; their headings read "(internal — Go `wasip1` dispatch protocol)"; the host side of `cleat_poll_work` "is a stub that always returns 0". `cleat_register_query_handler` (as it read before it was removed): "kept as a no-op purely so guests already compiled against it still instantiate -- new code should not call it and should not expect anything to happen if it does", and queries go through `set_query_state`. | `ABI.md`, the note above the plumbing list, headings 2.58 and 2.59, and the 2026-12-31 row of its changelog, which records the removal of heading 2.25 |

Anything below that is not in this table is read and cited where it appears, or marked UNMEASURED with what would settle it.

---

## 3. What a capability is

A capability is **a stable string id naming one developer-contract commitment**. The registry has two kinds.

| kind | id form | source of truth | example |
|---|---|---|---|
| call | `call.<abi-export-name>` | the export set (E3); its WIT form where one exists (E5, R8) | `call.cleat_sleep`, `call.plugin_call` |
| guarantee | `guarantee.<area>.<name>` | a reference page with contract text in API terms (E12) | `guarantee.idempotency.start-key`, `guarantee.change-feed.cursor-expiry` |

Rules:

- **One `call.*` id for every export, one to one, with no prefix filter.** The three unprefixed exports are calls (E3).
- **A `guarantee.*` id exists only where contract text exists**, and its `spec:` must resolve (R5). Ordering gets no id. It is recorded as a gap, with E12's qualifier, and is not invented here.
- **Say who relies on each kind.** A workflow artefact relies on calls. An **API client** relies on guarantees: idempotency is a header on a start request, and the change feed is a read by "a consumer" (E25). That decides what a per-workflow validator can check (see *Guarantees in v1*).
- **Limits are not registry entries** (see *Limits*).

### 3.1 Roles: not every export is a call a tier is asked to claim

E27 matters because rule R2 (below) makes registry ids mandatory. A registry that took all exports one to one and made them all mandatory would require a second implementation to claim a Go dispatch stub and a documented no-op as capabilities, and would say nothing about what the claim means. So each `call.*` row carries a **`role`**:

| role | which exports (E27) | R2 requires it of every tier? | what advertising it commits a tier to |
|---|---|---|---|
| `workflow-facing` | every export not named below | **yes** | serving the call as `ABI.md` defines it |
| `plumbing` | `cleat_poll_work`, `cleat_complete` | no | accepting the import, and serving the Go `wasip1` dispatch protocol they exist for: for `cleat_poll_work` the host side is a stub that returns 0. A tier that does not advertise them cannot run a guest built with the Go toolchain, and the validator says so (`tier-lacks-capability`), which is a true and useful report. |
| `legacy-noop` | none live since `registry_version` 2 (cleat#4108); the retired row `cleat_register_query_handler` still carries it | no | accepting the import and doing nothing, so that guests compiled before its wrappers were removed still instantiate; a query is served through `set_query_state`, which is a `workflow-facing` call |

- R1, R6 and R8 treat the two live `plumbing` ids like any other id. A guest that imports one still gets a finding if the target lacks it.
- **Nothing automatic checks a role against `ABI.md`**, with one cheap exception (R9): a heading marked "(internal" must be `plumbing`. The `legacy-noop` role is kept only for the retired row's history (its record is the `ABI.md` changelog row of 2026-12-31, since heading 2.25 was deleted), and no live id uses it. UNMEASURED beyond that.
- This is a departure from "every id is mandatory", and it is the narrow one: it exempts the two exports the spec itself says a workflow author does not call. It is not O1. O1 concerns exports the spec says an author does call.

### 3.2 Which calls have a component form

E5 gives the set difference: the exports it names have no function in the WIT. The consequences are stated so that the registry's `wit:` field has a rule for them:

- **`wit:` is optional.** A row with no `wit:` is a **core-module-only** call. A component guest cannot import it, so it can never enter the required set of a component. That is a statement about the artefact form, not about the tier.
- The closure runs one way in R8: every WIT function must map to a live id (a function with no id is a gap in the registry), and every `wit:` entry must name a function the WIT declares. **No rule closes id to WIT**, because the rows E5 names legitimately have none. The set difference above is the predicate; this document does not carry a count of it.

---

## 4. Limits

**The tension, with both quotes (E18).** #4946 ask 1 lists "the limits it enforces" as part of the capability set. Ask 3 says that set is "a subset of the developer contract". #4930 comment 3 files limits under the operator contract. Both cannot be taken literally: a limit is either part of the developer contract (identical on every tier, so a subset rule applies) or part of the operator contract (tier-aware, so it need not appear in the registry).

- **Recommendation (a), which this design adopts pending the owner** (labelled a recommendation, not DERIVED): limits are operator-contract data. The advertisement carries them under `limits:`, **outside the subset rule**, with no `limit.*` ids in the registry. The limit names are a **closed vocabulary in the advertisement schema** (R7), seeded from today's flags (E11), so a misspelt limit fails closed like a misspelt capability. The validator reports limits as notices only.
- **Alternative (b), owner decision O2:** give some limits a **contract floor**, so that "the engine accepts a request body of at least N bytes on every tier" is a developer-contract statement. That moves those limits into the developer contract and changes comment 3's split. It is the correct reading if a workflow's behaviour can depend on a limit, and nothing here shows that it can.

---

## 5. Mandatory for conformance is not required to start

- **DERIVED** from E1 ("identical on every tier"; "a tier dependency in the developer surface is a defect"): every `workflow-facing` registry id is mandatory for **conformance**.
- **Mandatory for conformance is not required to start.** A tier that advertises less than the registry is telling the truth and is non-conforming. A tier that advertises more is making a claim nobody can check (R1). The design treats the two differently on purpose (see *Read modes*).
- **`optional` is owner decision O1.** It is a departure from comment 3, not a consequence of it. Schema v1 has no `requirement` field; O1 would add one.

---

## 6. Two artefacts

### 6.1 The registry: developer-contract data

The proposed path is `contract/capabilities.yaml`, with `docs/reference/capabilities.yaml` as the alternative (O3). **The trade-off includes embedding:** `go:embed` cannot reach outside the embedding package's directory, so either path needs a Go package beside the YAML. A small `contract` package is natural under `contract/` and odd under `docs/reference/`. A `go generate` copy into a package is the alternative, at the cost of a second copy that R6 and R8 would also have to read. The registry is embedded in tools at build time.

```yaml
schema_version: 1
registry_version: 3          # bumps when an id is added or removed; an id is never reused
abi_version: 1               # the wasm.CurrentABIVersion this registry describes (E4)
capabilities:
  - id: call.cleat_sleep
    kind: call
    role: workflow-facing
    spec: ABI.md#24-cleat_sleep          # must resolve (R5); carries ABI.md's section number (E23)
    since_registry: 1                    # the registry_version that introduced the id
    wit: ["cleat:host-calls/durable-sleep#durable-sleep"]
  - id: call.cleat_poll_work
    kind: call
    role: plumbing
    spec: ABI.md#258-cleat_poll_work-internal--go-wasip1-dispatch-protocol
    since_registry: 1                    # no wit: a core-module-only call
  - id: guarantee.idempotency.start-key
    kind: guarantee
    role: workflow-facing
    spec: docs/reference/workflow-lifecycle.md#duplicate-calls-one-policy-every-endpoint
    since_registry: 1
  # removed_registry: N   # optional; the registry_version at which an id stopped being live
```

The version numbers above are **hypothetical examples**. The three `spec:` anchors resolve against the headings of `ABI.md` and `workflow-lifecycle.md` at `271737f2` (MEASURED 2026-12-11 by running E23's slugger over both files; a misspelt anchor, `24-cleat_slepp`, did not resolve, as the negative control). The `ABI.md` anchors move with the section numbers, so the implementer re-runs the slugger rather than copying them.

- **The anchor cost, stated.** Every `ABI.md` anchor carries its section number (E23), so a renumbering in `ABI.md` moves every `spec:` that points there. R5 catches it in CI. It is a maintenance cost and not a hole.
- **"Live at version v"** means `since_registry <= v` and (`removed_registry` absent or `> v`). R1 and R2 use it, so an advertisement written at an older version is judged against the ids that existed then, and R2 is computable at any version up to the tool's.
- **There is no `since_abi` field.** The registry carries one `abi_version`, and an artefact whose own `abi_version` is above it is refused with exit 2 (see *Deriving the required set*). A per-row ABI field would be a field nothing reads.

### 6.2 The tier advertisement: operator-contract data

One schema, two forms:

- the **file form**, shipped with the implementation (for example `deploy/capabilities/database.yaml`; the path is a slice-1 decision), which states what the implementation **claims it can** serve (and so what `tiers.yaml` grants, no more);
- the **served form**, `GET /api/admin/capabilities`, registered through `adminAPIOnly` like `/api/admin/health` (E10). Its body is a **declared Go wire type with json tags** (E9, #4935), and it states what **this process claims to serve**, now. "Claims" is deliberate: see `unavailable` below, where an id the process may still answer is not claimed.

The file form, in YAML (the file is hand-written):

```yaml
schema_version: 1
deployment_tier: database
implementation: cleat-worker
registry_version: 3
capabilities:                    # file form: ids claimed in at least one shape; the shape is a qualifier
  - call.cleat_sleep
  - call.cleat_fetch
  - id: guarantee.change-feed.cursor-expiry
    only: {dialect: [postgres], sharded: false}     # E25: claimed in this shape and no other
limits:
  wasm-memory-max-mb: 256        # file form: the default; served form: the effective value
```

and the served form of one process (a worker with `--enable-workflow-fetch` unset, on PostgreSQL, whose change-feed switch has not been turned on). It is **JSON on the wire**, the declared Go wire type of E9 and #4935; it is written as YAML below only so that it reads beside the file form, and an implementer must not copy this shape into the route. The example shows the fields that differ and elides the header the two forms share, so the served form also carries `schema_version`, `deployment_tier`, `implementation` and `registry_version` (R3 and worked example 2 read `registry_version` from it):

```yaml
# header as in the file form: schema_version, deployment_tier, implementation, registry_version
capabilities: [call.cleat_sleep, ...]          # what this process claims to serve right now
disabled:                                      # implemented, and turned off here
  - id: call.cleat_fetch
    by: {kind: flag, name: --enable-workflow-fetch}
  - id: guarantee.change-feed.cursor-expiry
    by: {kind: database-setting, name: the change-feed switch (admin.change_feed_enable)}
unavailable: []                                # not granted for this process's shape
limits:
  wasm-memory-max-mb: 256
```

- **Audience, not access control (E24).** "Operator-contract data" says who the data is *for*: the part of the implementation an operator may see (E1, #4946 ask 1). It lives under `/api/admin/` because that is the operator-contract surface. The gate on that surface is the deployment-wide `--enable-admin-api`, and **while it is on, a tenant key still reaches the route and is refused with 403, because the handler requires an operator credential (cleat#5297, 2026-12-27; this said "any authenticated key can call the route" before)**. `auth.OperatorMiddleware` gives operators a key that is correct for it. **Consequence for `--worker-url`:** a workflow developer can use the served form only where the operator has turned the admin API on and given them an admin-scoped operator key. Otherwise they use the file form, or meet the same check at deploy (*When it runs*).
- A client that gets 404 reports *could not establish* (exit 2), never "empty set" (E10).
- **Where the served form reads each state.** `disabled.by.kind` names the source, because the sources differ and a reader needs to know which one to change:
  - `flag`: a worker flag, fixed for the process lifetime, so it can be read once at startup (E17);
  - `database-setting`: a row in the database that an administrator flips without a restart (E25). **The served form reads it per request, from the store.** A value read at startup would be wrong the moment an administrator flipped it. The cost is one read per call of an operator route, UNMEASURED; the route is not on a workflow's hot path.
  - `unavailable.by.kind` is `dialect` or `sharding`: facts about the process's shape, readable at startup. **`unavailable` is a statement about the support grant, not about whether code exists.** It means: the file form's `only` excludes this process's shape, so the tier does not claim the id here, and no setting an operator has changes that claim; only a later grant in the file form does. The change feed on MySQL is the case that decides it (E25): the pieces are merged and a switch exists, so an administrator who turns it on makes the route answer `200`, while the served form keeps listing it `unavailable`. The served form states what the tier **claims**, not what the route will answer, because a claim that followed the route would be a claim `tiers.yaml` does not grant (CLAUDE.md: "Do not claim support in a doc that `tiers.yaml` does not grant"). A shape with no implementation at all (a sharded worker, which answers `501`) is also `unavailable`; the two are told apart by the `name` in `by` and by the reference page, not by a separate state.

### 6.3 Deployment shape: what a tier does about an id it does not claim everywhere

E25 is not the same shape as E17, and the difference decides the design. `--enable-workflow-fetch` is a flag: any shape can serve the call, and an operator chose not to. The change feed is **not granted** on two of the database tier's three dialects (it is implemented and switched off by default there, and the grant is what is missing) and on a sharded worker (`tiers.yaml`, E25 iii). If rule R2 simply required every live id in `capabilities`, the shipped database file would have to **claim** a guarantee on dialects where `tiers.yaml` does not grant it, and CLAUDE.md forbids that claim ("Do not claim support in a doc that `tiers.yaml` does not grant").

So the file form carries a **qualifier** and the served form a **third state**:

- In the file form an entry may be `{id, only: {dialect: [...], sharded: <bool>}}`. A bare string means "claimed in every shape this implementation runs in". `only` keys come from a closed vocabulary (R10).
- In the served form an id is exactly one of `capabilities` (served now), `disabled` (implemented, turned off by a flag or a database setting; an operator can fix it), or `unavailable` (the file form's `only` excludes this process's shape: the tier does not claim it here, whether or not code exists, and no operator setting changes that). R4(i) requires the three to be disjoint; R4(ii) requires their union to equal the file form's ids, with each `only` resolved against the process's actual dialect and shape (R4(i) wherever a served form is read; R4(ii) only in `serve` — see the R4 row).
- **R2 still means what it says**: every live `workflow-facing` id must appear in the file form's `capabilities`, plain or qualified. A qualified entry is a **declared variance, not a failure**. It cannot be a failure on the day this lands, because a failing guard over a fact `tiers.yaml` already states would be red from the first run, and a guard that is always red is not read.
- **The guard still reports it.** Its per-id coverage table prints each qualified id as `partial` with the shapes excluded, and compares the set of qualified ids with a **shrink-only baseline file**: a new qualified id fails, and a baseline entry that is no longer qualified fails as stale. That is the ratchet convention the repo uses for known failures (`tiers.yaml` tier 2, `scripts/deadexports-baseline.txt`).
- **Whether a per-dialect gap inside the database tier is acceptable under comment 3 is not decided here (O6).** Comment 3 calls a tier dependency in the developer surface "a defect". A dialect is a configuration inside the database tier, not a second tier, so the design records the variance in the operator contract and leaves the judgement to the owner, who also owns the inventory's classification of the change-feed reference page (#4939).
- **Admission is unaffected.** Guarantees are not per-workflow (see *Guarantees in v1*), so a guarantee's state never reaches the deploy check. The pool record described under *When it runs* holds `call.*` ids only, and it therefore never has to track a database setting.

---

## 7. The subset rule and its enforcement (ask 3)

| rule | statement | known-positive (asserted on message **text**, not only on status) |
|---|---|---|
| R1 subset | advertised ids, qualified or not, are a subset of the registry ids live at the advertisement's `registry_version` | K1: an advertisement listing `call.not_a_real_call` |
| R2 completeness | every `workflow-facing` registry id live at the advertisement's version is in its `capabilities` (under O1: every `mandatory` one) | K2: an advertisement omitting `call.cleat_sleep` |
| R3 version | the advertisement's `registry_version` is at most the tool's. A newer one gives "update the tool", a message distinct from "unknown id" | K3: `registry_version: 999` |
| R4 served | **(i) disjoint:** the served form's `capabilities`, `disabled` and `unavailable` are pairwise disjoint, and each state names its source. **(ii) complete:** their union equals the file form's ids resolved against this process's shape (each `only` resolved against the process's actual dialect and shape). (ii) needs the process's own file form as well, so it applies only where the reader holds both forms: `serve` is the only consumer this document gives both. The `conformance` CI guard holds no served form, so it applies neither half; what the #4883 link is given is #4883's to decide (section 10) | K4: a served form with `call.cleat_fetch` in both `capabilities` and `disabled` (i); a served form that omits an id its own file form has (ii); with `--enable-workflow-fetch` unset, the served form lists `call.cleat_fetch` under `disabled` naming the flag; a shape the file form's `only` excludes lists the id under `unavailable` naming the shape |
| R5 spec | every registry `spec:` resolves: the file is in `git ls-files` and the anchor matches a heading slug from E23's slugger | K5: `spec: docs/reference/change-feed.md#no-such-heading`, plus a positive control: `ABI.md#24-cleat_sleep` resolves |
| R6 registry equals exports | the registry's live `call.*` set equals the export set (E3), in both directions | K6: a registry missing one export, and one with an extra name |
| R7 limit names | every `limits:` key is in the schema's closed vocabulary | K7: `limits: {wasm-memry-max-mb: 1}` |
| R8 registry equals WIT | (i) every function declared in every interface that world `cleat-workflow` imports in `python-sdk/wit/cleat.wit` maps to exactly one live registry id through its `wit:` entries; (ii) every `wit:` entry names a function that file declares. Not id to WIT (see *Which calls have a component form*) | K8: a WIT copy with one added function and no row (the guard names the function); a row whose `wit:` names a function the WIT lacks |
| R8b other WIT copies | every other tracked `*.wit` declaring package `cleat:host-calls` is a **function-level subset** of the source | K8b: a copy with a function the source lacks |
| R9 role | every row has a `role` in the closed vocabulary, and every `ABI.md` heading marked "(internal" has `role: plumbing` | K9: a row with `role: workflow-facing` for `cleat_poll_work` |
| R10 qualifier | every `only:` key and value is in the closed vocabulary (`dialect`: `postgres`, `mysql`, `mssql`, the values of `engine.Dialect` and of `tiers.yaml`'s `dialects:`; the DSN scheme `sqlserver` is not a dialect name; `sharded`: a boolean) | K10: `only: {dialect: [postgre]}` |

**Which WIT file is the source, and why (E21, E22).** `python-sdk/wit/cleat.wit` is the file the only tier-1 component language builds against. `engine/testdata/csharp_defer_order/wit/cleat.wit` is fixture data pinned to what its fixture was built against, and it is today a function-level subset of the source (E22). A stale copy is legitimate for a fixture; a copy that adds a function the contract lacks is not, so R8b checks **subset**, not equality. If R8b's first run is red, that is a finding to report, not to smooth over.

### 7.1 Read modes

One loader, three modes. This is the answer to "who applies R2".

| mode | used by | rules applied | on failure |
|---|---|---|---|
| `conformance` | the tier guard (CI) and the #4883 link | R1 to R10; R4 and the tree-reading rules depend on what the consumer holds (see the R4 row and the bullets below) | exit 1 (a finding about the tier or the registry) |
| `serve` | the worker at startup, for its own file form | R1, R3, R4, R7, R10 | **refuse to start** |
| `validate` | the validator, on any advertisement it is given | R1 (over the union of a served form's three states), R3, R4(i) when the input is a served form, R7, R10 | exit 2, `invalid-tier-set` |

- **The worker does not refuse to start on R2.** Advertising less than the registry is true. Refusing to start would leave a tier under construction two choices: lie, which R1 forbids, or not run. It logs `non-conforming: missing <ids>` at startup instead. Conformance is the guard's verdict and #4883's, not startup's. The shipped database-tier file must pass `conformance` in CI, so the shipped worker is complete.
- **An unknown id fails closed in every mode (R1).** A silently ignored id is a superset claim nobody can check. DERIVED from #4946 ask 3: "a tier may not advertise a capability the developer contract does not define."
- **Why `validate` does not apply R4(ii).** The validator is handed one form: a file form (`--deployment-tier`) or a served form (`--worker-url`). A served form from a remote worker has no file form beside it, and the only file forms the tool holds are the embedded known ones at the **tool's** `registry_version`. Comparing an older worker's served form with those would report a union mismatch and exit 2 where worked example 2 requires `tier-lacks-capability` and exit 1, which is exactly the rolling-upgrade case of *When each finding is reachable*. R4(ii) is a self-consistency rule for a process that holds its own file form.
- **Who applies R4.** R4(i) needs a served form; R4(ii) needs the process's own file form as well, and `serve` is the only consumer this document gives both. The `conformance` CI guard holds no served form, so it applies neither half. What the #4883 link is given — and so whether it applies either half — is not decided in this document; it is #4883's to decide (section 10). The R4 row is the normative statement; the mode rows point at it.
- R5, R6, R8, R8b and R9 read the tree, so they are guard-only. The loader at run time has no tree.
- The guard is a script with `--self-test`, or a Go test, with three statuses: 0 passed, 1 a finding, 2 could not establish what it measures (a shallow clone, an unreadable file). K1 to K10 and K8b are its self-test fixtures, asserted on text, because a status-only fixture certifies a guard that lost exactly the check it is named for (CLAUDE.md, "A condition that never decides anything").
- Each guard is mutated under CLAUDE.md rule 6 when it is built.

---

## 8. When each finding is reachable

This section is required, because without it a reader would assume both of #4946's headline findings are live today. They are not both. DERIVED from the rules above.

| finding | reachable today, with one shipped tier | becomes reachable when |
|---|---|---|
| `tier-lacks-capability` | **yes**, in two shipped situations. (1) `--worker-url`, or a pool record, from a worker at an **older `registry_version`** during a rolling upgrade: the ids introduced since are not live for it and are absent. (2) The file form of a tier that has not passed `conformance`: a second tier under construction, which is exactly what `serve` mode lets run. Also for the two `plumbing` ids against a tier that does not advertise them. | a second tier exists; O1 is taken |
| `no-tier-implements` | **no, with the embedded known-tier set**, because that set is one tier that passes `conformance`. That is the true answer today and this document says it plainly rather than implying the finding is live. It is reachable with `--known-deployment-tiers` over files that have not passed conformance, which the validator's self-test uses as its known-positive. | a registry id is added before any tier advertises it (R2 then fails that tier's guard, so this is the window between the two merges); O1; a second tier that is the only one missing an id |
| `disabled-by-deployment` | yes (E17, E25) | |
| `not-in-registry` | yes: a typo, a non-cleat host, or a stale fixture (E15's `durable-extended-children`) | |
| `invalid-tier-set` | yes, for any hand-edited advertisement | |

The second row is CLAUDE.md's "a condition that never decides anything", named rather than hidden. Its defence is that the validator's self-test drives it with fixture tiers and asserts on its text, so the code path is proven to fire before the day it first matters.

---

## 9. The validation contract (ask 2)

### 9.1 Inputs

1. **The workflow artefact**: a built `.wasm`, either a core module or a component.
2. **The target**: `--deployment-tier <file>` (file form) or `--worker-url <base URL>` (served form). The credential comes from the environment and is never echoed or written to the report. How `cleat deploy` finds its credential is read by the implementer and reused (UNMEASURED here). See the audience note in *The tier advertisement*.
3. **The registry**, embedded at build time. `--registry <file>` overrides it for tests.
4. **For finding (b): the known tier advertisements**, embedded at build time; `--known-deployment-tiers <dir>` overrides them. All of them are read in `validate` mode.

### 9.2 Which verdict is about what

- **Offline** (`--deployment-tier <file>`): the verdict is about the **file form**. "Pass" means *this tier can serve every call the workflow needs*, not that any deployment is configured to. The report prints `source: file <path>`.
- **`--worker-url`**: the verdict is about **that process's served form**. An id in `disabled` gives `disabled-by-deployment`, naming the source. An id in `unavailable` gives `tier-lacks-capability`, naming the shape.
- **Admission** is about the **pool**, not one process (*When it runs*).
- **Limits**: the served form reports effective values and the file form reports defaults. Both are notices.

### 9.3 Every import module has one rule

| the artefact imports | rule |
|---|---|
| `env.<name>` where `<name>` is in the export set | requires `call.<name>` |
| `env.abort`, `teavm.*` | **support imports** (E16): host-provided, in no registry row. Notice `support-import`, no finding |
| `wasi_snapshot_preview1.*` | notice `wasi-import`, no finding (owner decision O5: a notice in v1) |
| any other `env.<name>` | `not-in-registry` |
| any other module | `not-in-registry`, naming the module |
| component: `cleat:host-calls/<interface>#<function>` | requires the id whose `wit:` names it (R8), so it can never be `not-in-registry` if the source WIT declares it. Only a function the contract does not have (E15's stale names) reaches that finding |
| component: `wasi:<package>/<interface>@<version>` | notice `wasi-import` (owner decision O5: a notice in v1) |
| component: an interface that declares no function | maps nothing |

**Because of R8, a component importing a function that the source WIT declares can never be `not-in-registry`.**

### 9.4 Deriving the required set

- **The artefact's ABI version first.** If `cleat.metadata` is present and its `abi_version` is above the registry's, exit 2: "this tool is older than the artefact (artefact ABI N, registry ABI M); required set not judged". This is the distinction R3 makes for a newer advertisement. If the section is absent or unreadable, emit notice `abi_version: unknown` and continue: the import list is still evidence, and a missing section is not an error for a deploy today (`cmd/cleat/main.go` prints "no cleat.metadata section found" and continues).
- **Form next, from the header** (E7). Neither a core nor a component header gives exit 2.
- **Core:** parse the import section. A parse error gives exit 2. **Never reuse `NeededEnvImports`**: its nil means "register everything", which a validator must not read as "requires nothing". An import section that parses and is empty means "requires nothing", legitimately.
- **Component (slice 5, 2026-12-13):** The CLI reads the top-level import sections and maps each function declared by an imported Cleat interface through the registry's `wit:` entries. An import section the reader cannot decode gives exit 2. The reader includes every declared function of an imported interface. It does not determine which ones the workflow executes.

### 9.5 Guarantees in v1

The guarantee ids that have contract text today are HTTP-API behaviour relied on by an **API client**: a header on a start request, a cursor on a feed read (E25). A workflow artefact neither imports them nor can be shown to rely on them, so a `requires` field in `cleat.metadata` would declare something the artefact does not use. So:

- **Ask 2's two per-workflow findings cover the call surface only, in v1.** This is an explicit limitation, with its reason derived from the pages. The report prints `guarantees: not judged per workflow (v1: client-side commitments; see tier coverage)` and never implies they passed.
- **Guarantee coverage is judged tier-side.** R2 in `conformance` is finding (a) for guarantees: "this tier lacks a capability the developer contract defines". The guard prints a per-id coverage table across the known tiers, and an id that no known tier advertises is finding (b) at registry level. #4883 (see *The conformance link*) is what can demonstrate that a guarantee holds.
- **What would change this:** a guarantee whose contract text binds *guest* behaviour, or a client-side tool that declares its reliance. Either needs its own declaration design. Its minimum shape is a closed vocabulary equal to the live `guarantee.*` ids, validated by the build that writes it and again by the validator. This document names no field and gives it no slice, because no consumer exists.

### 9.6 Findings

Each finding carries a code, a capability id, a kind, the spec reference, and a one-line detail.

| code | meaning | answers |
|---|---|---|
| `tier-lacks-capability` | the workflow requires a call id the target's set does not contain, or that the target marks `unavailable` | #4946 finding (a), per workflow |
| `no-tier-implements` | the workflow requires a call id that **no** known tier advertises | #4946 finding (b) |
| `disabled-by-deployment` | the target has the id, and this process's configuration turns it off (served form; names the source) | E17 |
| `not-in-registry` | the workflow imports a name the developer contract does not define | not a contract feature at all |
| `invalid-tier-set` | an input advertisement fails `validate` mode (R1, R3, R4(i) when the input is a served form, R7, R10) | ask 3 |

**Rules for combining them, one id at a time:**

- **(b) subsumes (a).** When an id is absent from the target and from every known tier, the report carries `no-tier-implements` only, and its detail line says the target is also lacking it. Both findings are true, but the second sends the developer to ask the tier and the first tells them nobody has it; printing both under one id sends them two ways.
- **`disabled-by-deployment` and `tier-lacks-capability` are exclusive** for an id and a target: `disabled` means the tier claims it here and an operator turned it off, and absence or `unavailable` means the tier does not claim it.
- **`not-in-registry` is exclusive of every other code** for a name: an id the registry does not define cannot be lacking from, or implemented by, anything.
- **A finding names its subject.** Where one id is required through several imports (a core `env` import and a component function that maps to the same id), it is reported once, with each import under it.
- **`optional` under O1:** an `optional` id the target lacks is a **notice**, `optional-capability-absent`, unless the workflow imports it, in which case it is `tier-lacks-capability` exactly as for a mandatory id. A workflow that imports an optional call is a workflow that needs it.

**Notices** never change an exit status and are always printed: `support-import`, `wasi-import`, `abi_version: unknown`, `limits` (effective or default), `guarantees: not judged per workflow`, `source:` (file or URL), `optional-capability-absent`.

### 9.7 Exit codes

| exit | meaning |
|---|---|
| 0 | every required call id is in the target's effective set |
| 1 | at least one `tier-lacks-capability`, `no-tier-implements`, `disabled-by-deployment` or `not-in-registry` |
| 2 | **could not establish.** Unreadable wasm; neither header; a core or component import section the reader could not decode; an artefact `abi_version` newer than the registry; a target that is unreadable or answered 404; `invalid-tier-set`; a registry older than the advertisement; a known-tier set that is empty or unreadable while any required id is absent from the target |

- Exit 2 prints `UNMEASURED:` and a second line saying *this is a failure of the check, not a finding about the workflow*. Both 1 and 2 fail CI. The distinction is where to send the person who has to fix it.
- `invalid-tier-set` is 2 for the validator, because its subject is the workflow and it could not establish the verdict; the tier guard reports the same defect at 1, because its subject is the tier.
- A usage error is also 2 and is told apart by its message. No result of a check that did not run is a 0.

### 9.8 What it reports

**Text** (the default), in this order: the preconditions, one line per required id, the findings, the notices, then the verdict. The preconditions are printed **beside every verdict**, so that "checked" and "never looked" cannot read alike:

```
Example output of `cleat capability-check` (built in slice 2): cleat capability-check  workflow.wasm
  artefact        form=core  abi_version=1  imports=<n env, n support, n wasi>
  registry        registry_version=3  abi_version=1  (embedded)
  target          source=file deploy/capabilities/database.yaml  registry_version=3
  known tiers     source=embedded
required (<n>), one per line:
  required  call.cleat_sleep  kind=call  spec=ABI.md#...  role=workflow-facing
FINDING tier-lacks-capability call.cleat_acquire_lock  ABI.md#...  not in target's capabilities
NOTICE  wasi-import  wasi_snapshot_preview1.fd_write: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
NOTICE  guarantees: not judged per workflow (v1: client-side commitments; see tier coverage)
verdict: findings  (exit 1)
```

**`--json`** prints one object and nothing else on stdout, with a **declared schema** that tests pin:

```json
{
  "schema_version": 1,
  "verdict": "pass | findings | unmeasured",
  "exit": 0,
  "preconditions": {
    "artefact": {"form": "core | component", "abi_version": 1, "sha256": "..."},
    "registry": {"registry_version": 3, "abi_version": 1, "source": "embedded | <path>"},
    "target": {"source": "file | worker", "ref": "<path or URL>", "registry_version": 3},
    "known_tiers": {"source": "embedded | <dir>"}
  },
  "required": ["call.cleat_sleep"],
  "findings": [{"code": "tier-lacks-capability", "id": "call.cleat_acquire_lock", "kind": "call", "spec": "ABI.md#...", "detail": "..."}],
  "notices": [{"code": "wasi-import", "detail": "..."}],
  "unmeasured": {"reason": "..."}
}
```

`unmeasured` is present only when `verdict` is `unmeasured`. Every example value above is illustrative. The artefact digest lets two reports be shown to be about the same bytes.

### 9.9 When it runs: matching the plugin-dependency precedent (E19)

1. **CLI**: `cleat capability-check <file.wasm> ...`, offline and with no database. It is a new subcommand over a **built** artefact, because `cleat vet` is source-level (E13). Proposed names are O4.
2. **Deploy admission is pool-wide.** At worker registration each worker writes the `call.*` ids of its served form to a new table, the analogue of `admin.registered_plugins` (E19). **Key and write semantics, stated because the precedent's table is keyed by name only:** a row is `(capability_id, state, disabled_by)` where `state` is `served` or `disabled`; the **whole tuple is the key**; a row is written **insert-if-absent** and **never deleted** (for the precedent's own reason: `admin.workers` rows vanish on shutdown and sweep, and a deploy must not start failing across a rolling restart). A `served` row and a `disabled` row for the same id **coexist**. An upsert keyed on `capability_id` alone is wrong: a restarting flag-off worker would overwrite another worker's `served` row, and the deploy outcome would flip with registration order. The definition `POST` checks each required call id against the record:
   - some worker registered it `served`: met;
   - only `disabled` rows: `disabled-by-deployment`, naming the source;
   - no row: `tier-lacks-capability`.
   A refusal is **422** with a **declared** body `{error, missing_capabilities:[{id, code, detail}]}` (E9). `allow_missing_capabilities: true` overrides, and is logged and recorded as the plugin override is. **If the record cannot be read while there are ids to check, the check fails closed with 501**, the status the precedent gives `ErrPluginSourceUnavailable` (E9), because ask 2 is about what the tool reports and a refusal that reads like a server fault would hide the cause.
   - **"Met" is as weak as the precedent's, and this document says so.** A worker that once served `cleat_fetch` and has since restarted without the flag still makes it "met". That is why the claim check decides.
3. **Claim-time backstop: release, then a bound.** The claiming worker checks the run's required ids against **its own** served set. **Where the required set comes from (E26): the worker re-derives it from the module it loaded**, as the plugin check reads `wfMeta`. Nothing is persisted on the definition row, so slice 3 needs no schema element for it; the one migration is the pool record. Two consequences, stated aloud:
   - **A component run is exempt from the claim check.** The shared admission and claim-time derivation reads only core modules. It is admitted and runs as it does today.
   - The derivation is a parse per module. It should be computed **once per loaded module** and cached with it; the cost is UNMEASURED, and the implementer measures it before choosing whether a cache is needed.
   On a miss the worker **releases the run for another worker**, because a mixed pool is the normal case (cleat#1710) and E17 makes it one. Only after a bounded run of consecutive releases does it fail the run with a named capability error (the `pluginCheckExhausted` shape, cleat#4857). **A slice-3 decision, with its trade-off, and a labelled recommendation:** share the plugin-check counter by generalising it to "pre-flight check releases" (no migration, but it changes the documented meaning of an existing count), or give capability checks their own counter column (a migration on every dialect, and the existing count keeps its meaning). The precedent says "a release for any other reason neither adds to the count nor resets it", so sharing is not free. **Recommendation: a separate counter.**

### 9.10 Admission when the required set is unknown (E20, E21)

When the artefact's required set cannot be established (a component at admission, an unparseable import section, or a newer artefact ABI), admission **admits and says so**. It does not refuse:

- the deploy response's declared body carries `capability_check: {status: "unmeasured", reason}`;
- the worker logs it at WARN with the definition name and version;
- `cleat deploy` prints it, as it does for `plugin_deps_unknown`;
- no database record is written, because no decision was made and no override was used. The claim check is skipped for that run for the same reason: it re-derives the same unknown set (E26).

**Why admit here and fail closed for an unreadable pool record.** The two cases differ in which side is unknown:

- When the **target** is unknown and the required set is known, a pass would be invented. That is `ErrPluginSourceUnavailable`, and it fails closed.
- When the **required set** is unknown, a refusal would be invented. It would refuse every tier-1 Python deploy (E21) for a gap in the tool, not in the workflow. That is `plugin_deps_unknown`, which deploys and says so (E20).
- The CLI still exits 2 for the same artefact, because a person at a terminal can act on "could not establish", and a deploy pipeline must not break on it.

---

## 10. The conformance link (#4883)

#4883 is a black-box suite that drives a running worker only through its HTTP API, with workflows built by the normal SDKs, run per dialect. The capability set is what a second implementation declares it can run, and the suite is what it runs. The link between them:

- **Tag each scenario with the capability ids it exercises.** A scenario is black-box, so a tag is metadata beside it and the scenario asserts nothing about tables (the inventory's row 14).
- **For each id a tier advertises, the link reports one of three states:** `demonstrated` (a passing scenario carries the tag), `failed` (a scenario carrying the tag failed), or `unmeasured` (no scenario carries the tag). The third is the honest value for an id nothing demonstrates, and the suite is "about ten scenarios" to start, so **most ids will be `unmeasured` for a long time**.
- **Exit status:** by default 0 if nothing failed, 1 if any scenario failed, with the `unmeasured` ids printed as a table. A tier that wants to **claim** conformance runs with `--require-demonstrated`, under which any `unmeasured` id exits 2. A default that exited 2 would be red for as long as the suite is thin, and a check that is always red stops being read.
- **Guarantee ids are demonstrated here**, which is the counterpart of D12: the per-workflow validator cannot judge a client-side guarantee, and a scenario that drives the header or the cursor can.
- The link depends on #4883 existing; #4883 depends on #4877 (E14). Nothing here assumes the suite's shape beyond what #4883 says.

### 10.1 Decisions (slice 4)

- **Tags.** The tags are a table, `tests/contractsuite/capabilitytags/tags.yaml`, embedded by a small non-test package beside the suite, because a tool cannot import `_test.go` symbols. No scenario file carries or asserts anything about it. A call is tagged only when the scenario's assertions depend on that call having worked; an import is not a tag, because a guest imports calls transitively that the scenario never asserts on. When in doubt the tag was left out: a missing tag gives an honest `unmeasured`, a wrong one gives a false `demonstrated`. A scenario with no tag says why (`untagged_reason`). Guards in the suite package check that every top-level test has exactly one row, that every id is live, that every `call.*` tag is imported by a guest the row lists (read from the built artifact), that the guests exist, and that the row's shape matches the scenario's `t.Run` nesting.
- **The tool is `cleat conformance-report`**, in the `cleat` binary beside `capability-check`, so the commands shards run its tests.
- **What it is given.** A `go test -json` results file from one run of `tests/contractsuite`, and one form file: `--deployment-tier` (the file form) or `--served-form` (a saved body of `GET /api/admin/capabilities`). It holds no served form of its own and fetches none, so it handles no credential. It applies R1 (at the form's `registry_version`), R3 and, for a served form, R4(i), through `contract.Validate`. It does not apply R4(ii), which needs the worker's own file form, or R2, which is the tier guard's verdict. This supersedes §7.1's listing of the link under `conformance` mode: the link reads a form under `validate`'s rules. A served form is judged on `capabilities`; `disabled` and `unavailable` ids are printed as not judged.
- **Leaves.** A scenario's assertion-bearing leaves are declared by its row, not inferred from the stream: `T/<dialect>` for each dialect, or `T/<dialect>/<case>` when the row lists cases. A `-run` filter can leave a passing parent with no children, so a parent's `pass` is never evidence. Matching is by exact name: for each declared leaf the tool looks up that test name in the results, so a parent's `pass` and a subtest the row does not declare are never evidence (`confOutcomes`, `cmd/cleat/conformance_results.go`). A dialect counts only when every declared leaf for it passed. A scenario with a subtest outside the declared shape, or one executed more than once (`-count=N`), contributes no passes, and the run is refused (exit 2, or 1 when a test failed). An observed `fail` is always kept.
- **States.** `failed` when a carrier failed; `demonstrated` when a carrier passed; otherwise `unmeasured`, with a reason: no scenario carries the tag, a carrier started and did not finish, every carrier skipped, was filtered out, or did not run, or a carrier's results are outside the declared shape or were repeated. When any stream check fails, every `demonstrated` id is reported `unmeasured` with the reason `pass withheld`; an observed `failed` stands.
- **One invocation.** The input is one run of the package, with its start event and a final result; a second start or final, or events after the first final, are refused, and so is a capture with no start event, because an earlier failure may be lost.

| exit | when |
|---|---|
| 2 | a usage error, or the results file cannot be read |
| 1 | any test in the suite package failed, whether or not it is tagged, including when the form file cannot be read; this wins over every check failure below, which are still printed. A `--registry` or `--tags` table that does not load is the exception: it is printed alone beside `FAILED:`, because the tool stops when a table does not load, before any other check runs |
| 2 (`UNMEASURED:`) | the tool could not establish what it measures: no final result, an undecodable event line, no event for the package, a build failure or timeout, a package failure with no test failure, no start event, more than one invocation, a form file that cannot be read, a refused form, a `--registry` or `--tags` table that does not load, or subtests outside the declared shape or repeated |
| 2 (`NOT DEMONSTRATED:`) | `--require-demonstrated` and some judged id is `unmeasured` |
| 0 | otherwise; `unmeasured` ids are printed as a table, with a `NOTE:` on stderr when no tagged scenario passed or failed |

Exit 2 has two meanings, told apart only by the stderr prefix. A complete run in which no tagged scenario passed or failed (no database set, or only untagged scenarios ran) exits 0 with a `NOTE:` on stderr and every id `unmeasured`, as the default above requires; `--require-demonstrated` turns it into exit 2.

**Where this departs from the exit table above.** The table said exit 2 occurs only under `--require-demonstrated`. A stream the tool cannot read as a complete run of the suite also exits 2, with an `UNMEASURED:` prefix, because a check that cannot establish what it measures must not report the reassuring status. `unmeasured` also gained the four reasons listed under States beyond "no scenario carries the tag", the one §10 names. Exit 1 fires for any failing test in the package, tagged or not, where §10 said "any scenario".

**The legacy no-op id.** `call.cleat_register_query_handler` could only have been demonstrated by a purpose-built guest that imported it directly, because no SDK emitted it. It was retired at `registry_version` 2 (cleat#4108), so it is in no section of the report. `--require-demonstrated` still cannot pass on the shipped `database` tier, for the other `unmeasured` ids (`cmd/cleat/conformance_report_test.go` asserts the exit).

---

## 11. Worked examples

All hypothetical and DERIVED from the rules above. No claim is made about what any second tier supports.

1. **A Go workflow calling `cleat_acquire_lock`, against a hypothetical tier file that lacks locks.** The validator reads the file in `validate` mode (no R2) and reports `tier-lacks-capability call.cleat_acquire_lock`, exit 1. The tier guard reads the same file in `conformance` mode and reports R2 `missing call.cleat_acquire_lock`, exit 1. A worker shipping that file starts, and logs `non-conforming`. Three consistent statements about one file.
2. **A newer CLI against an older worker's `--worker-url`** (advertisement `registry_version` 2, tool 3). A workflow using an id with `since_registry: 3` gets `tier-lacks-capability`, exit 1. That is true: that worker cannot serve it. The validator reads that served form in `validate` mode, so it applies R4(i) and R1 and does not compare the form with a file form it does not hold (R4(ii)); the newer id is absent, which is a finding and not an `invalid-tier-set`.
3. **A module importing `env.cleat_not_a_call`** gives `not-in-registry`, exit 1.
4. **A module importing only `env.abort` and `wasi_snapshot_preview1.fd_write`** gives exit 0, with a `support-import` and a `wasi-import` notice.
5. **`cleat_fetch` against a worker started without `--enable-workflow-fetch`** gives `disabled-by-deployment` naming the flag, exit 1. Against the file form it gives exit 0. At admission in a pool where another worker registered it `served`, the deploy is admitted; if the run is claimed by the flag-off worker, it is released.
6. **The change feed on a MySQL process.** The served form lists it under `unavailable`, `by: {kind: dialect, name: mysql}`, and does not advertise it, **whether or not an administrator has switched the feed on**: the grant is what is missing (E25), so the route may answer `200` while the tier claims nothing. Nothing a workflow imports is affected (D12), and the guard's coverage table shows it `partial`.
7. **A truncated `.wasm`** gives exit 2 from the CLI. At admission it is admitted with `capability_check: unmeasured`.
8. **A componentize-py `.wasm`** is judged by the CLI when its import sections can be read. At admission it is admitted with `unmeasured`.
9. **An artefact whose `cleat.metadata` says `abi_version: 2` against a registry at ABI 1** gives exit 2, "tool older than the artefact".
10. **An advertisement listing `call.cleat_teleport`** gives exit 2 (`invalid-tier-set`) from the validator, exit 1 from the tier guard, and a worker refusing to start (`serve` mode).
11. **A Go guest, against a tier that does not advertise `call.cleat_poll_work`.** `tier-lacks-capability call.cleat_poll_work`, whose detail says the id is `plumbing` (the Go `wasip1` dispatch protocol), so the developer learns that the tier cannot run Go-toolchain guests rather than that "a call is missing".

---

## 12. What this design does not cover

- **A second tier's real capability set.** There is no second tier. Everything about one is DERIVED from the rules, and nothing is measured against one.
- **Ordering.** No page states run ordering as API behaviour (E12). The design gives it no id, and adding one waits on contract text, which E12 reports as not found in the pages read (UNMEASURED beyond area 2.3 of the inventory).
- **Plugins.** `plugin_call` is a call and has an id. Which plugins a workflow needs stays on the existing `plugin_deps` gate, and what the plugin surface is (storage, SQL-typed types) is #4940's decision.
- **Anything a workflow does through the HTTP API.** The validator sees what a built artefact imports. A client that uses a route, a header or a feed is relying on a guarantee, which is judged tier-side (D12).
- **A per-workflow guarantee declaration** (see *Guarantees in v1*).
- **Limits as a contract** (O2).
- **Another tier's WASI surface.** `wasi-import` is a notice because nothing says what a second implementation serves (O5).
- **Version-awareness of the pool record.** A row says an id was served, not at which `registry_version`. The effect is UNMEASURED, and the claim check covers it.
- **The response shapes of the HTTP API** (#4935), and whether a flag or a switch is itself a leak (E17, E25; O6).
- **Cost.** Neither the per-request read of a database switch nor the per-module parse at claim time is measured (*The tier advertisement*, *When it runs*).

---

## 13. Decisions for the owner

**O1, O2 and O5 were taken by the owner for slices 1–2**; their rows say so, and §9.3/§9.8
state the ruling where it applies. O3, O4 and O6 remain proposals with a recommendation
each, not decisions. None blocks slice 1.

| # | decision | recommendation | what it costs to reverse |
|---|---|---|---|
| O1 | **Is any workflow-facing call `optional`?** For example `cleat_wait_for_event`, locks and crons, which a Temporal-like tier might serve later. Taking it adds a `requirement` field and makes finding (b) live in more cases. It is a departure from comment 3, not a consequence of it. **Decided: no.** | Every workflow-facing id is mandatory, until a second tier exists to say which. Default every `workflow-facing` id to mandatory. | Adding a field later is cheap and compatible; removing a promised id is not. |
| O2 | **Limits: operator data (a) or a contract floor (b).** **Decided: (a).** | (a), as designed. | Moving a limit into the registry later is an additive change. |
| O3 | **Where the registry lives.** `contract/capabilities.yaml` or `docs/reference/capabilities.yaml`, and how it is embedded (a Go package beside it, or a `go generate` copy). | `contract/`. The package beside it is natural there. | Moving the file changes every `spec:` that is path-relative and the embed. |
| O4 | **Names.** The subcommand (`cleat capability-check`), the route (`GET /api/admin/capabilities`), the flags (`--deployment-tier`, `--worker-url`, `--known-deployment-tiers`), the field `deployment_tier`. Every name here avoids the bare word "tier" where a reader could take it for `tiers.yaml`'s. | As proposed. | Cheap before release, an API change after. |
| O5 | **WASI imports: a notice, a finding, or a capability family** (`wasi.*`). A tier with a different WASI surface (E16) would otherwise accept a workflow it cannot run. **Decided: a notice in v1.** | A notice in v1, because the WASI surface is served under a refusal policy in the engine and there is no single export set to close a registry against (E16), and no second tier to measure. | Raising a notice to a finding is a behaviour change for existing users. |
| O6 | **Is a per-dialect or per-shape gap inside the database tier acceptable under comment 3?** The change feed (E25) is the case. This design records it (qualifier, `unavailable`, a shrink-only baseline) and does not judge it. | Report it, with the baseline, and decide in #4939's context, which owns the change-feed reference page. | The baseline is a file; making the guard fail on it is a one-line change. |

Slice-level decisions that are **not** owner decisions are listed with the slices: the file-form path, the counter choice in slice 3, and the component-decoder library in slice 5.

---

## 14. Implementation slices

Decomposition in issue-body form is in the pull request that added this document, because the agent token that wrote it cannot create issues. The shape, for a reader of this file alone:

| slice | what | size | depends on |
|---|---|---|---|
| 1 | registry, advertisement schema, loader with three read modes, the served route, the tier guard | M | none |
| 2 | validator library and `cleat capability-check` for core modules | M | 1 |
| 3 | pool capability record, deploy admission gate, claim-time release with a bound | M | 2 |
| 4 | #4883 conformance link | S | 1, and #4883 |
| 5 | component import reader and the measured `wit:` mapping | M | 2 |

Critical path: 1, 2, 3. Slices 4 and 5 can run beside 3. Sizes are rough and UNMEASURED; nothing was built to produce them.

---

## 15. Files a reader should check

Every path in E1 to E27, with the commands that re-derive them:

- the export set (E3): `grep -oE '\.Export\("[^"]+"\)' engine/imports.go | sed 's/.*Export("//;s/")//' | sort -u`
- the WIT interfaces and functions (E5): `grep -n '^interface \|^world ' python-sdk/wit/cleat.wit`
- the two WIT files (E22): `git ls-files '*.wit'`
- the `ABI.md` headings and their anchors (E23): `grep -n '^#### ' ABI.md`
- the component fixture (E15): `wasm-tools component wit tests/plugin-harness/testdata/pythonworkflow/call_all_plugins.wasm.component.wasm | grep -E '^\s*import '`
- the non-export host modules (E16): `grep -rn 'NewHostModuleBuilder("\|linker.FuncNew("\|hostFunc(linker, "' --include='*.go' engine | grep -v _test`
- the plugin precedent (E19, E20): `engine/plugin_deps_check.go`, `engine/plugin_registry.go`, `cmd/cleat-worker/plugin_deps_gate.go`, `cmd/cleat-worker/plugin_check_bound.go`, the pre-flight checks in `cmd/cleat-worker/setup.go`
- the admin gate (E10, E24): `cmd/cleat-worker/app.go`
- the change feed (E25): `docs/reference/change-feed.md`, `docs/operations/change-feed.md`, `tiers.yaml` entry `change-feed`
