# The implementation boundary: what the product exposes of its engine

Date: 2026-12-11. Base: `develop` at `0617b4db`. Refs #4930 (plain hash).

This is a measurement document. It changes nothing and proposes no code. It inventories the places a
user, embedder, in-tree plugin contributor or operator can depend on something that is implementation rather than
contract, judged against the owner's target for 0.8.0, and sizes the existing 0.8.0 issues
(#4877 to #4883) against what it found.

**Labels.** READ: a line read in the tree at that SHA. MEASURED: a command was run; the command and
date are given. UNMEASURED: not checked; what would check it is said. DERIVED: reasoning from the
READ or MEASURED line beside it. The task contract names three labels; DERIVED is a fourth, used only
for consequence lines ("what a second implementation must replicate") and always beside the labelled
observation it reasons from. Nothing here prints a credential or DSN value.

**Terminology.** "Tier" here means a deployment tier: the database-only implementation, and a
Temporal-like one. It does not mean the support tiers 1/2/3 of `tiers.yaml`, which stay the source of
truth for what is supported. This document grants no support claim.

Nothing was built, run against a database, or deployed to produce it. Every `go doc` and `grep`
figure below is a reading of source.

## 1. What the contract is

**The rule.** The developer contract is the HTTP API's developer routes, the SDKs and the WASM ABI,
including each plugin's workflow-facing host calls. The [plugin decision below](#plugin-contract-resolution)
classifies the Go driver API and manifest as implementation. The operator contract (`/api/admin/*`, `cleatctl`,
the worker's flags and the operator pages, less the items in 1a.5) is contract too, and it is
tier-aware. Everything else is implementation. Section 1a states this in a reader's
terms: who may depend on what, and where a tier-specific claim belongs.

**The owner's target, quoted from the #4930 comments (2026-12-11).**

- Comment 1: the concept for the second implementation is *"higher perf and more scaling by moving
  away from db-only infrastructure, looking more like Temporal."* Its consequence (1): the contract
  must not encode SQL/DB semantics, with *"listing, change feed, compaction, idempotency and ordering
  guarantees stated as API behaviour, not schema behaviour."*
- Comment 2: *"no API or doc may present SQL semantics as the semantics."*
- Comment 3 splits the contract in two. (1) **Developer contract (tier-invisible):** "ABI, SDK calls,
  replay/durability/idempotency/ordering semantics, APIs", identical on every tier. (2) **Operator
  contract (tier-aware):** "deployment shape, scaling, configuration, limits, failure modes". Its
  rule: *"a tier dependency in the developer surface is a defect; tier-specific material in operator
  docs is its home."*

This document uses that split for the audience of every row. In the HTTP API the run, query, list,
start and signal routes are the developer contract; `/api/admin/*` is the operator contract.

**Which packages "the SDKs" are.** The rule is checkable only if the set is named. READ from
`tiers.yaml` (`sdk-rust :667`, `sdk-java :686`, `sdk-typescript :748`, `sdk-csharp :844`) and
`LANGUAGE_SUPPORT.md:262-272` (Go and Python tier 1; Rust, Java/Kotlin, TypeScript and C# tier 2):

| SDK | package | notes |
|---|---|---|
| Go | `cleat/` (own module `github.com/cleat-team/cleat/cleat`), `cleat/backendkit` (a separate module, the HTTP client kit) | |
| Python | `python-sdk/cleat_sdk` | the WIT form of the ABI is `python-sdk/wit/cleat.wit` (`package cleat:host-calls;`) |
| Rust | `crates/cleat-sdk`, with `crates/cleat-macro` and `crates/cleat-test` | |
| Java | `crates/cleat-java` | |
| TypeScript | `packages/cleat-ts` | |
| C# | `packages/cleat-csharp` | tier 2, prerelease toolchain |

`docs/reference/sdk-api.md:5` says "Four language SDKs are covered here" and its table at `:11-16`
lists Go, Python, Rust and Java; the same page covers TypeScript at `:871-908` and `:1454`. The
opening paragraph is therefore out of step with the page (READ; not filed, see the gap list).

**The ABI is contract by the owner's own words.** Comment 3 lists "ABI" in the developer contract and
#4882 names "the HTTP API, the WASM ABI (`ABI.md`) and the SDKs" as the supported interfaces (READ,
both). It takes two forms in the tree: the core-module export set in `engine/imports.go`, and the
Component Model form `python-sdk/wit/cleat.wit` that the Python and C# SDKs compile against. The
export set, re-derived rather than counted:
`grep -oE '\.Export\("[^"]+"\)' engine/imports.go | sed 's/.*Export("//;s/")//' | sort -u`.

### Plugin contract resolution

**Resolved 2026-12-13 (cleat#4940).** Plugins are in-tree drivers, like device
drivers in a kernel. Their Go API is internal by intent and carries no stability
promise. Workflows depend on each plugin's host-call surface through
[`plugin_call` in the ABI](../../ABI.md#249-plugin_call) and its WIT form, as described in the
workflow-author row of section 1a.1.
The driver manifest and SQL migrations belong to the implementation.

**The engine package states no stability.** `engine/doc.go` presents the package as a library ("Key
types: App, Runtime, WasmBackend, StoreFactory / WorkflowStore") and carries no stability statement
(READ). That is #4882's subject.

**Out of scope.** Comment 3 proposes a tier capability set. That is a design candidate, not an
inventory gap, and it is not filed here.

**Closest existing design docs.** READ and searched across all nine files in `docs/design/`
(`attested-actor`, `change-feed`, `declared-services`, `per-workflow-type-memory-limit`,
`replay-step-dispatcher`, `resident-suspended-runs`, `tenant-policy-audit-and-retention`,
`wait-for-event-update-delivery-spike`, `workflow-callable-storage`): none states a boundary or a
tier. `change-feed.md` is "Status: Proposal" (`:3`) with its own READ/INFERRED/MEASURED rule (`:7`)
and chooses a database-trigger mechanism deliberately (`:144`). Where a row below touches it, the
design is not the defect; the defect is a reference page presenting that choice as contract.

## 1a. The contract statement

This section states the contract as the owner set it on #4930 (comment 3, quoted in section 1). It is
what the gap list (section 3) is measured against. It decides nothing about any gap and promotes
nothing: every surface named here is one section 1 or section 2 already classifies.

**Contract is not a stability guarantee.** "Contract" here means what a reader may depend on and what
a second implementation must serve. The table in 1a.1 is the complete list of developer surfaces, and
section 1's rule line names the same set. This section declares no versioning or deprecation policy of
its own. The project's release process is `docs/project/release-process.md`: it follows Semantic
Versioning, gives deprecated features a two-minor notice period, and says "Before 1.0 the table is the
intent, not a guarantee" (READ, `:248,:256,:327`, at `271737f2`). `ABI.md:7` states an ABI version of 1
that gates redeploy compatibility (READ). No surface in 1a.1 is promised more than the release
process gives. #4882 is the `engine` package's own no-stability statement (section 3, gap row 13); it
decides nothing about the versioning or deprecation of the developer surfaces.

**Base.** Section 1a was written at `271737f2`, and its MEASURED lines were taken there. Sections 1
to 4 were read at `0617b4db`. None of the paths in the first command below changed in between, and the only commit
to this document in that range is the one that added it (MEASURED 2026-12-11):
`git diff --stat 0617b4db 271737f2 -- docs/reference docs/operations ABI.md engine/imports.go python-sdk/wit`
prints nothing, and `git log --oneline 0617b4db..271737f2 -- docs/design/implementation-boundary.md`
prints only `4bed9937`.

### 1a.1 Developer contract: tier-invisible

*The developer contract is identical on every deployment tier.* Comment 3 is the source, and it is
looser than "invisible" alone: a workflow artifact "must run unmodified (ideally) or port with a
*declared, enumerable* difference. Nothing in this surface may silently vary by tier." The mechanism
that declares such a difference is the tier capability set, which is out of scope here (section 1).
So a difference that is declared and enumerable is not a hidden dependency. A silent one is a defect
(1a.3). Each row says what the audience may depend on and where the doc names it:

| audience | may depend on | named at |
|---|---|---|
| workflow author, API client | the HTTP API's developer routes, **as behaviour**: request, response status, error codes. Section 1 names the run, query, list, start and signal routes; area 2.1 calls the other routes in its wire table (history, promises, schedules, dead-letters and the rest) developer-plane too, and this section does not classify those beyond that. The response *field set* is not yet declared (#4935). | section 1; area 2.1 |
| SDK user, all languages | the SDK packages in section 1's table, less the items in 1a.5 | section 1, SDK table |
| guest code, SDK author | the WASM ABI: the **export set** (names and signatures) that `engine/imports.go` registers, documented in `ABI.md`, and its WIT form `python-sdk/wit/cleat.wit`. The export set is contract; the Go package that registers it is not (embedder row). `scripts/check-doc-consistency.sh` compares `ABI.md` against that export set. | section 1, "The ABI is contract by the owner's own words" |
| embedder | the Go SDK module `cleat/`, less the items in 1a.5 (notably `cleat/wasmtest`, #4938: engine types and store interfaces), with `cleat/backendkit` as the HTTP client. **Not** the `engine` package: owner direction on #4930 (comment 1, consequence (4)) is that the engine package is not part of the contract. Saying so in the package is #4882. Classifying its raw-handle surface is #4941. | section 1, "The engine package states no stability"; areas 2.4 and 2.7 |
| workflow author calling a plugin | Each plugin's host-call names, arguments, results, and durability, idempotency and error semantics are contract across implementations. | [`plugin_call` in the ABI](../../ABI.md#249-plugin_call); `python-sdk/wit/cleat.wit`; the SDK plugin wrappers |
| in-tree plugin contributor | The Go interface in `plugin/` is internal by intent and carries no stability promise. The manifest is also in-tree implementation under the resolution in section 1. The contributor guard set uses "contract" for the invariants it checks. | area 2.6, "Contract classification"; the [plugin developer guide](../contributor/plugins/plugin-developer-guide.md#plugins-are-part-of-the-os); `docs/contributor/plugins/plugin-contract.md` |

The operator's own API surface (`/api/admin/*`, `cleatctl`) is operator contract, not developer
contract, and it may differ by tier. See 1a.2.

**Semantics.** Comment 3 puts "replay/durability/idempotency/ordering semantics" in the developer
contract, and consequence (1) names five that must be stated "as API behaviour, not schema behaviour".
Where each is stated today (area 2.2 is the source; nothing is added here):

- **Replay** and **durability**: the inventory does not say where either is stated in API terms.
  UNMEASURED. Reading `ABI.md` and `docs/reference/workflow-lifecycle.md` for such a statement would
  settle it.
- **Idempotency**: stated in API terms (`Idempotency-Key`, `idempotent_replay`,
  `409 idempotency_key_input_mismatch`; `workflow-lifecycle.md:263-330`), except one line (`:375`)
  that names the table. READ.
- **Change feed**: the developer half is the opaque cursor and `410 change_feed_cursor_expired`. READ.
  The epoch reset is the operator half.
- **Listing**: an opaque cursor. Filters and order were not read. UNMEASURED.
- **Compaction and retention**: the behaviour is developer contract by consequence (1). Its settings
  (`--compaction-threshold`, `--retention-days`) are operator material. Area 2.2 finds it stated "in
  table terms" at `workflow-lifecycle.md:516-518`, `worker-config.md:898` and `:1666-1700`. The
  inventory names no statement of it in API terms.
- **Ordering**: in the contract by the owner's direction. "No page states run ordering as API
  behaviour" (area 2.2; UNMEASURED beyond the pages area 2.3 lists).

So for replay, durability, compaction and ordering the API-terms wording is missing or unlocated, and
this section does not supply one.

### 1a.2 Operator contract: tier-aware

*The operator contract is what an operator deploys, configures and observes, and it may differ by
tier.* Comment 3 names five categories: deployment shape, scaling, configuration, limits and failure
modes. Tier-specific material belongs here and never in the developer surface. Where operator material
lives today, as a set and not per category (READ, areas 2.2, 2.3, 2.5 and 2.8):

- the worker's flags (area 2.8);
- `docs/reference/worker-config.md` and `docs/reference/database-backends.md`, which area 2.3 classes
  as operator pages;
- `docs/operations/`, among others `zero-downtime-deploy.md`, `workflow-retention.md`,
  `postgresql-sizing.md` and `disaster-recovery.md` (the pages area 2.3's #4880 census names);
- the operator API: `/api/admin/*` (section 1) and `cleatctl` (area 2.5), some of whose commands have
  no route (#4936);
- the operator half of what area 2.2 covers: the change feed's epoch reset, and the compaction and
  retention settings, which area 2.2 finds on `worker-config.md` (`:898`, `:1666-1700`).

UNMEASURED: which of these pages carries scaling, limits or failure-mode material. Area 2.3 read the
two reference pages by headings and greps (section 4). Reading them for those three categories would
settle it.

**Placement rule, per claim.** A claim that is true on one tier only belongs in operator material,
labelled with the tier it is true on. It must not reach a developer reader as the semantics. How pages
are classified follows area 2.3 and "Tier" has the meaning given in the Terminology paragraph:

- **Developer pages**: `sdk-api.md` and `error-codes.md` (area 2.3 gives each the audience
  "developer", READ), and `ABI.md` (DERIVED: area 2.3 sweeps only `docs/reference/`; section 1 says the
  ABI is contract and `ABI.md` is where it is documented). This is a rule, not a finding: a tier claim
  on any of them is a defect under 1a.3.
- **Mixed pages**: `workflow-lifecycle.md`, `change-feed.md` and `multi-tenancy.md` (area 2.3 gives
  each both a developer or consumer audience and an operator one), and `cli.md`. Area 2.3 gives
  `cli.md` the audience "developer", but area 2.8 gives `cleat rollback`, `cleat schedule` and
  `cleat plugin *` the audience "operator", and `cli.md` documents all three (`## rollback :287`,
  `## schedule :301`, `## plugin :359`, READ at `271737f2`). Its `--db` line, "PostgreSQL connection
  string" (`:12`), is the one area 2.3 calls honest. Whether it is fixed by an API path or by a
  tier-labelled declaration is #4878's, #4936's and #4937's call (gap rows 5 to 7), and this section
  does not pre-empt it. Tier material on a mixed page must be kept apart from the contract and
  labelled.

UNMEASURED: whether `sdk-api.md`, `error-codes.md` or `ABI.md` carries a tier claim today. Area 2.3 read
`sdk-api.md` by headings and greps (section 4) and did not read `ABI.md`. A line-by-line reading would
settle it. For `sdk-api.md` and `error-codes.md` any claim found is #4939's subject; `ABI.md` is not
a `docs/reference` page, so no issue in section 3 owns it. Which pages do not meet the rule today, and
whether the fix is to label, split or move, is for #4939 (semantics) and #4880 (SQL writes). This
section does not choose.

### 1a.3 The rule

**"A tier dependency in the developer surface is a defect; tier-specific material in operator docs is
its home."** (#4930, comment 3, as quoted in section 1.)

DERIVED, how to apply it: new developer-surface material that is true on one tier only and is
not both declared and enumerable is a defect, and the claim goes to operator material, labelled. (A
difference is comment 3's "declared, enumerable difference", and not a silent one, only when it is
**both declared and enumerable**; how it is declared is the out-of-scope capability set.) Existing
cases are the gap list (section 3). A new one found later is filed as an issue citing this rule. A
developer page does not document a tier difference as if it were the semantics. This section does not
say whether an existing page is fixed by moving or labelling; that is each issue's call.

### 1a.4 The executable form

- The black-box suite over the HTTP API, **#4883**, is the contract in executable form. #4930's body
  asks to "make the contract executable, and frame it so another implementation can run it as its
  conformance kit" (READ, #4930 body, 2026-12-11). Comment 3 splits the suite in two (READ): a
  **conformance** part (developer-visible semantics, which must pass identically on every tier) is the
  developer contract's executable form and the kit a second implementation runs; a **tier-capability**
  part (what each tier promises, measured) measures operator-contract promises per tier, and a second
  implementation is not required to pass another tier's.
- To fill that role the suite asserts only through the HTTP API and the SDKs, never through a table,
  a SQL error class or the engine's transaction model (gap row 14; comment 1, consequence (2)).
- Status, as measured 2026-12-11: #4883 is OPEN (`gh issue view 4883 --json state`). No tracked file
  outside this document names it: `git grep -n 4883 271737f2 -- ':!docs/design/implementation-boundary.md'`
  prints nothing, and as a known-positive `git grep -c 4883 271737f2 -- docs/design/implementation-boundary.md`
  prints 3. UNMEASURED: whether a suite of that shape exists under another name; a survey of `tests/`
  for one that drives a running worker only through the HTTP API and the SDKs would settle it.

Until #4883's suite is written, the statement in this section is prose. The tier capability set of
comment 3 is a separate bullet from the suite's tier-capability part, and is out of scope (section 1).

### 1a.5 Not yet contract

Taken from gap rows 1 to 14 without re-deciding any. All fourteen issues were OPEN on 2026-12-11
(MEASURED, `gh issue view <n> --json state`).

**Implementation that developer-facing surfaces expose today.** Not contract: a second implementation
need not serve these, so a program that depends on them depends on this implementation.

- #4935: HTTP responses send storage structs whole. Fields such as `assigned_to`, `generation` and
  `next_wake_at`, and the history route's offset and exact count, are implementation until a declared
  wire type exists.
- #4938: `cleat/wasmtest` exports engine types and store interfaces.
- #4941: the `engine` package's pool and `*sql.DB` surface is unclassified.
- #4879: at the `0617b4db` baseline, plugin `CallContext.DB` exposed the engine's pool.
  #4989 removed the field.
- #4940: the plugin public surface (`PluginDB`, `Migration`, `DatabaseAccess`) is SQL-typed. The
  2026-12-13 decision classifies the Go surface as internal by intent (section 1).
- #4939: reference pages state schema as the semantics, including the change-feed mechanism.

**Commands and operator material still implementation-only today.** Each is reachable only through
the database, or stated in its terms. Whether each gains an API path or becomes labelled tier-specific
operator material is the issue's call (gap rows 5, 6, 7 and 10), so this list says nothing about
whether to use them now.

- #4878: `cleat deploy` reaches the database directly.
- #4937: the other `cleat` commands that reach the database (`schedule`, `build`, `versions`,
  `rollback`, `lock`, `plugin *`).
- #4936: `cleatctl` operator commands with no HTTP route.
- #4880: operator docs carry SQL writes.

**Missing pieces of the contract itself.**

- #4877: the OpenAPI document covers only the typed start routes. Superseded 2026-12-13. The [OpenAPI document](../reference/openapi.md) now covers the externally documented HTTP surface. #4930 tracks the remaining parent work.
- #4882: the `engine` package does not yet carry the statement that it is not contract.
- #4881: no guard yet stops a new SQL write in docs or a raw handle in `plugin/`.
- #4883: the suite of 1a.4.

Undecided, not contract either way: the `undecided` rows of area 2.1 (among them `min_version` and the
history route's event-record field families). The manifest is in-tree implementation under the
driver model resolved in section 1.

## 2. Leaks by area

### 2.1 HTTP API responses (developer contract, highest weight)

**Method (MEASURED 2026-12-11).** Every `writeJSON(` call in non-test files of `cmd/cleat-worker/`:
`grep -nE 'writeJSON\(' cmd/cleat-worker/*.go | grep -v _test.go | grep -v 'func (s \*apiServer) writeJSON'`
printed 103 sites, all read; map literals were read to the closing brace and the type of every value
resolved. Also read: the four `json.NewEncoder(w)` sites, the ten `json.Marshal` sites (three reach a
client: the two cursors and `stream_sse.go:186`), and the helpers `write*` taking an engine type.
Known positives, all found: bare `[]engine.EventRecord` at `server.go:2631`; `engine.WorkflowInstance`
through the wrapper `writeWorkflow` (`server.go:389-394`); `[]engine.InstalledLibrary` nested in a map
literal at `library_reads.go:52`. A route table was read from `cmd/cleat-worker/app.go:31-137`.

**Types sent whole.** "Whole" means the Go type is encoded as-is, so every JSON-tagged field,
including a future one, is on the wire. All are developer-plane routes; none is under `/api/admin`.

| # | file:line | route | Go type | note |
|---|---|---|---|---|
| 1 | `server.go:394` via `writeWorkflow :389`; callers `:1081,:1120`, `api_instances.go:100` | `GET /api/workflows/{id}`, `/terminal`, `/api/instances/{id}[/state]` | `*engine.WorkflowInstance` | redacted copy only with `?redact=true` (`:390-393`) |
| 2 | `server.go:414` via `writeWorkflows :398`; callers `:911`, `query_state_search.go:86`, `app.go:302` | `GET /api/workflows`, the state search, `GET /api/dead-letters` | `[]engine.WorkflowInstance` | dead-letters is not admin-gated though its comment (`app.go:63-70`) calls it an operator surface |
| 3 | `server.go:2631` | `GET /api/workflows/{id}/history` | `[]engine.EventRecord` | offset/limit, cap 1000, `X-Total-Count` (`:2600-2631`) |
| 4 | `api_instances.go:76` | `GET /api/instances/{id}/events` | `[]engine.EventRecord` | same logic |
| 5 | `server.go:2953`, `promise_wait.go:106` | promises list and one promise | `engine.PromiseInfo` | |
| 6 | `server.go:3281` | `GET /api/schedules` | `[]engine.Schedule` | |
| 7 | `server.go:3560` | `GET /api/definitions` | local `defResponse` plus `*engine.WorkflowMemoryStats` | copy-out except one field |
| 8 | `library_reads.go:52`, `:92`; `library_install.go:130` | library installs, bundles, install | `[]engine.InstalledLibrary`, `[]engine.LibraryBundleSummary`, `engine.InstallLibraryResult` | nested in map literals |
| 9 | `library_install.go:104-107`, `plugin_deps_gate.go:58-61` | install and deploy 422 | `[]engine.MissingPlugin` | **the struct has no json tags** (`engine/plugin_deps_check.go:48-54`), so the keys are `Name`, `Constraint`, `DeclaredBy` |
| 10 | `main.go:2873` | `GET /api/plugins` | `pluginStatus` embedding `plugin.PluginInfo` | `PluginInfo` at `plugin/plugin.go:116-123`; the `DatabaseAccess` field type was not expanded (UNMEASURED) |
| 11 | `engine/version_handler.go:144,164,184,242`, registered `app.go:112` | `/api/versions`, `/{name}`, `/stale`, `POST /gc` | `*engine.VersionMetricsSummary` (`:144`, `engine/version_metrics.go:44`; its fields UNMEASURED), `[]engine.WorkflowDef` (`:164`, includes `gc_eligible`), `[]engine.StaleVersionAlert`, `*engine.GCResult` | `/api/definitions` deliberately omits `gc_eligible` (`server.go:3547-3548`); the other three field lists are UNMEASURED |

DERIVED, for every row: a second implementation has to reproduce each of these Go structs'
JSON shapes, including fields that exist only because of the database tier, or break the route.

**The strongest evidence the property is real.** `cmd/cleat-worker/a_cancelled_run_says_so_over_http_test.go:21-25`
says `handleGetWorkflow` "ends in `s.writeJSON(w, 200, wf)` -- it serialises engine.WorkflowInstance
whole -- so a field added to that struct appears in the response with no handler change." The call has
since moved: the handler now ends in `s.writeWorkflow(w, r, wf)` (`server.go:1081`), which passes the
value whole to `writeJSON` (`:394`). The property holds; the comment's call text is stale. No custom
marshaller exists (`grep -rn 'MarshalJSON' engine/ | grep -E 'WorkflowInstance|EventRecord'` printed
nothing; the engine is where both types are declared). A declared response type would touch that test.

**`writeJSON` redacts `EventRecord` by type switch but deliberately not `WorkflowInstance`**
(`server.go:355-371`, cleat#3581): the choke point is a Go type switch, i.e. the wire contract is
enforced by Go types.

**Not leaks, listed so they are not re-raised.** Copy-out (hand-built maps or DTOs): start, settle
and signal replies (`server.go:1527-1545,2075-2086,2180-2187`), the change feed (`changeFeedWireRow`,
`changes_route.go:81-91`), SSE payloads (`stream_sse.go`), the policy and API-key responses, and
`/api/admin/*` (auth, internal-package or scalar types; `tenantdrop.Plan` is an internal type). Cursors
are opaque strings (`changes_route.go:50`, `workflow_list_cursor.go:112`), though the change-feed
cursor encodes the transaction id, sequence and epoch (its tag list is UNMEASURED).

**Already held (READ).** A driver or unknown error is answered with a fixed body carrying no error
text (`cmd/cleat-worker/store_errors.go:40-57`), and `scripts/check-no-error-text-in-500.py` fails
the build if the `writeError(w, 500, err.Error())` shape returns. "Driver errors leak over HTTP" is
not a gap.

**`WorkflowInstance` wire fields** (`engine/store_types.go:406-634`; MEASURED 2026-12-11 with
`awk 'NR>=406 && NR<=634 && /^\t[A-Z][A-Za-z0-9]* .*json:"/' engine/store_types.go | wc -l`: 31 fields, 29 on the wire (two match `json:"-"`, same command with that tag): `WriteFailureSuspends :628`,
`PluginCheckReleases :633`). One row per wire field. Classes: `contract` (run-level meaning a
developer needs on any implementation), `storage/topology` (exists because of how the database tier
stores, claims, schedules or fences a run), `undecided`. Basis: (1) the field's own comment, (2) the
block comment above its group, (3) the writer. DERIVED applies to every class.

| field | json | line | class | basis |
|---|---|---|---|---|
| ID, DefName, DefVersion | `id`, `def_name`, `def_version` | 407-409 | contract | identity of the run and its definition; no comment, basis 3 (scanned into the struct by every store, e.g. `db.go:691`) |
| MinVersion | `min_version` | 410 | undecided | no comment; written from definition metadata (`setup.go:4896` reads `MinCompatibleVersion`); whether it is run-level or storage-level was not settled |
| Status | `status` | 411 | contract | the run's state; `workflow-lifecycle.md:367` says it is "`workflow_instances.status` copied", which is the leak, not the field |
| Input, Result, Error, ErrorCode, ErrorOp | `input`, `result`, `error`, `error_code`, `error_op` | 412-416 | contract | the run's inputs and outcome |
| AssignedTo | `assigned_to` | 417 | storage/topology | no comment; the comment on `CompletedBy` (`:431-433`) calls it "a LEASE" that terminal writes clear |
| CompletedBy | `completed_by` | 448 | storage/topology | comment: "the worker that took this run to a terminal status" |
| State, StateUnreadable, StateVersion | `state`, `state_unreadable`, `state_version` | 454,458,462 | contract | comments: published query state (cleat#4541, #4552) |
| NextWakeAt | `next_wake_at` | 463 | storage/topology | no comment at all; basis 3: assigned from the scheduler column in every dialect (`db.go:709,885`, `mssql_lifecycle.go:453`) |
| TenantID | `tenant_id` | 464 | contract | no comment; the tenant of the run |
| CreatedAt, CompletedAt, StartedAt | `created_at`, `completed_at`, `started_at` | 465,480,512 | contract | comments define each as run timestamps |
| CancellationRequested, CancellationReason | `cancellation_requested`, `cancellation_reason` | 498-499 | contract | comment: cooperative cancellation must be readable |
| ParentWorkflowID, ContinuedFrom | `parent_workflow_id`, `continued_from` | 528,576 | contract | comments: run relations |
| Generation | `generation` | 529 | storage/topology | no comment; fence counter (`setup.go:4255`, `internal_holds.go:59`); the Python client docstring still names it (`python-sdk/cleat_sdk/client.py:485`) |
| Priority | `priority` | 530 | contract | no comment; caller-supplied and bounded by `--max-priority-magnitude` (`worker-config.md:1951`); how it orders is an ordering semantic a second implementation must state |
| TraceID | `trace_id` | 531 | contract | no comment; carried to plugins (`plugin/host_helpers.go:52-57`) |
| PendingTerminalStatus | `pending_terminal_status` | 542 | storage/topology | comment: the outcome a two-phase terminal transition has decided and not applied |
| ReclaimCount | `reclaim_count` | 621 | storage/topology | comment: how many times the reaper took the run back from a worker |

Known positives, present: `next_wake_at`, `priority`, `min_version`, `assigned_to`. A second reading
of the script (every depth-one line it did not parse) printed nothing for either struct (the instrument is the `awk` line above with the tag test removed; UNMEASURED beyond that run). Of the 29, **18 had no comment on or directly
above the field** (a count by a one-off script that is not reproduced here: UNMEASURED beyond that run); a field inside a group under one block comment reads as undocumented to the script,
so the table above states the basis for each.

**`EventRecord` wire fields** (`engine/types.go:95-470`; MEASURED 2026-12-11 with
`awk 'NR>=95 && NR<=470 && /^\t[A-Z][A-Za-z0-9]* .*json:"/' engine/types.go | wc -l`: 88 fields, 87 on the
wire, `Pending :220` is `json:"-"` and is "a derived read" never written). Grouped by the block
comment that heads each family:

| family | fields (json) | line | class | basis |
|---|---|---|---|---|
| journal identity | `step`, `type`, `timestamp_ms` | 96-107 | contract | `TimestampMs` comment: the virtual time replay returns |
| storage timestamp | `created_at` | 113 | storage/topology | its comment: "the wall-clock time ... recorded in the database" |
| call | `service`, `op`, `request`, `response`, `err`, `err_non_retryable`, `err_code`, `retries_exhausted`, `resolved_by` | 116-208 | undecided | the engine's journal format; whether the history route is contract or a tier-specific view is the owner's call |
| sleep, signals, defer, promise, child, continue-as-new, plugin, stream, update, state, fetch, cron, detached, lock, side-effect, log | `duration_ms`, `signal_*`, `defer_*`, `promise_*`, `child_*`, `plugin_*`, `stream_*`, `update_*`, `state_*`, `fetch_*`, `cron_*`, `detached_*`, `lock_*`, `side_effect_result`, `message`, `log_*` and the rest | 223-469 | undecided | one family per block comment ("Sleep fields", "Promise fields", ...); each is replay-significant payload for one event type |
| defer-phase markers | `in_defer_phase`, `in_defer_segment` | 263,280 | storage/topology | comments describe a two-phase finalize mechanism |
| replaced-outcome | `replaced_status`, `replaced_error_*`, `replaced_completed_at` | 454-458 | undecided | an admin action's audit payload |

DERIVED: a second implementation either emits the same event types and payload fields or declares the
history route a database-tier view. Whether history is part of the developer contract is not settled
by the code.

**SDK model against the wire (MEASURED, set difference of json tags by `comm`, 2026-12-11).**
`backendkit.WorkflowDetail` (`cleat/backendkit/client.go:50`) declares `updated_at`, which
`engine.WorkflowInstance` does not carry; the other nine names are in both. 20 wire names are absent
from `WorkflowDetail` (`assigned_to`, `generation`, `next_wake_at`, `reclaim_count`, ...).
`WorkflowSummary` (`:42`) is a subset, and `HistoryEvent` (`:67`) declares eight of the 87
`EventRecord` names, all present in both. So the SDK's declared model and the worker's whole-type
response already disagree by a name: two hand-written models of one wire. Separately, the dashboard's
type declares `updated_at` and `namespace` that no Go field has (`web/src/lib/types.ts:1-15`, READ), and
calls `/api/workflows/batch-history`, for which no Go route turned up in `cmd/` or `engine/`
(MEASURED `grep -rn batch-history --include=*.go cmd engine`; UNMEASURED beyond those directories).

**An in-tree client depends on the storage-shaped fields.** `web/src/lib/types.ts:11-12` declares
`assigned_to` and `next_wake_at`; `WorkflowList.svelte:146` and `WorkflowDetail.svelte:84,87-88` render
them (MEASURED by grep; `state_version` has zero hits in `web/src`). `tiers.yaml:983` names
`admin-dashboard` a tier-2 component. So removing a field is a deprecation, and a declared wire type
with the same fields is the smallest change.

**The place a declared type would be produced.** `engine.RedactWorkflowInstanceForEgress`
(`engine/egress_redaction.go:80`) is the one place a `WorkflowInstance` is copied on its way out
(callers `server.go:391,410`, MEASURED). It returns the storage type, so it does not decouple, but it
is the copy point. `cleat/backendkit` is the precedent for declared wire types.

**Listing semantics in storage form.** The history route has row-offset pagination with an exact
`X-Total-Count` from `CountEventHistory` (`server.go:2600-2631`, `api_instances.go:52-77`). DERIVED: a
log-structured or sharded implementation must keep an exact count and random offset access, or break
the route. The list route uses an opaque cursor (`workflow_list_cursor.go:112`), which is the
contract-shaped alternative.

OpenAPI coverage of these routes is #4877's subject: "Not in scope: changing any route or response."
(READ, exact.)

### 2.2 The five semantics of the owner's consequence (1)

- **Change feed.** `docs/reference/change-feed.md`. Contract in API terms: request and response
  (`:7-32`), "A cursor is opaque. Pass it back unchanged." (`:68`), the `410 change_feed_cursor_expired`
  cases (`:129`). Mechanism stated as behaviour: `:69-75` (`next` is the lowest open transaction id on
  the server on PostgreSQL, `change_feed_counter.pos` on MySQL), `:132-143` (the SQL Server rules,
  `rowversion`, `MIN_ACTIVE_ROWVERSION()`; `:142` "since migration 032"), `:158-175` (per-dialect
  epoch sources). The operator instruction at `:175` offers `SELECT admin.change_feed_reset_epoch('<schema>')`
  as an equal alternative to `cleatctl change-feed reset-epoch`. DERIVED: a non-SQL implementation
  must reproduce "restore implies 410" and "ahead of the high-water mark implies 410" as API behaviour,
  and the page does not say they are per-implementation. Developer half: cursor and 410. Operator half:
  epoch reset. The design is `docs/design/change-feed.md` (deliberate; not the defect).
- **Listing.** The history route (above) and `GET /api/workflows` with an opaque cursor. The list
  filters and order in `engine/workflow_list_query.go` were not read: UNMEASURED.
- **Idempotency.** In API terms in `docs/reference/workflow-lifecycle.md:263-330` (`Idempotency-Key`,
  `idempotent_replay`, 201/409 `idempotency_key_input_mismatch`); `:375` names the `idempotency_keys`
  row and foreign key. READ. Tier-invisible except that one line.
- **Compaction and retention.** In table terms: `workflow-lifecycle.md:516-518` (`event_history`
  rows, `finalize_workflow_status` deleting at finalize); `worker-config.md:898` (`--compaction-threshold`),
  `:1666-1700` (`--retention-days` "Deletes `event_history` rows"). Operator pages, so acceptable if
  labelled; they are labelled only by silence.
- **Ordering.** Fence on `(assigned_to, generation)` at `workflow-lifecycle.md:767`; `priority` is a
  wire field (area 2.1). No page states run ordering as API behaviour (UNMEASURED beyond the pages in
  area 2.3).

### 2.3 Reference, operator and explanation documents

Read for meaning (headings and greps for the four large pages, so UNMEASURED line by line for
`worker-config`, `database-backends`, `audit-log` and `sdk-api`): all ten `docs/reference/*.md`.

| page | audience | finding |
|---|---|---|
| `entity-lifecycle.md` | operator and contributor | `## The contract` (`:17-24`) is a table of SQL-typed columns; "`NULL` means live". It is guard-backed (`:9-11`, `scripts/check-entity-contract.py`), so deliberate, but it is a column contract |
| `workflow-lifecycle.md` | developer, operator, client integrator | `:23` ``workflow_instances.status` is a `TEXT` column``; `:367` "`status` is `workflow_instances.status` copied, not a separate API vocabulary"; `:163-165` tells the reader to grep `UPDATE workflow_instances`; idempotency is in API terms |
| `change-feed.md` | consumer and operator | mixed, see area 2.2 |
| `audit-log.md` | operator, verifier author | `:325-326` describes the events response as "the row's columns"; `:298,:302,:805` schema and locking; `:306-320` the hash encoding is deliberately implementation-neutral |
| `multi-tenancy.md` | operator, developer | `:18` stores the tenant in `workflow_instances.tenant_id`; the dialect grant at `:22-37` is correctly tier-aware |
| `sdk-api.md` | developer | API terms; the "Four language SDKs" paragraph (`:5`) contradicts the page |
| `cli.md` | developer | `--db` is "PostgreSQL connection string" (`:12`) for `versions`, `rollback`, `schedule`, `lock`, `deploy`; honest, and #4878's subject |
| `database-backends.md` | operator | the home of per-dialect schema, labelled per dialect |
| `error-codes.md` | developer | determinism errors; tier-invisible |
| `worker-config.md` | operator | flags; `--retention-days` in table terms |

DERIVED: a reader who learns the run lifecycle, tenancy or audit rows from these pages learns column
names; a second implementation either keeps those names as a compatibility fiction or breaks the pages' claims.

Explanation pages (cited, not swept): `docs/explanation/postgresql-schema.md:3-4` ("PostgreSQL as its
sole infrastructure dependency, serving four roles: blob store, state store, work queue, and timer
service"; scoped to PostgreSQL by its title only), `docs/worker-architecture.md:59,128` and
`docs/explanation/execution-engine.md:147,171` (the claim and finalize statements; MEASURED: neither
file contains a tier or dialect word). None says "default implementation".

**Censuses (MEASURED 2026-12-11, `bash -c`, run from the repo root; each excludes this document).**

    grep -rlE '\b(workflow_instances|event_history|workflow_defs|workflow_signals|workflow_schedules)\b' --exclude=implementation-boundary.md docs README.md ARCHITECTURE.md | grep -v '^docs/contributor' | wc -l
    # 58
    grep -rlE '^[[:space:]]*(UPDATE|DELETE FROM|INSERT INTO)[[:space:]]+(workflow_[a-z_]+|event_history)' --exclude=implementation-boundary.md docs README.md ARCHITECTURE.md | grep -v '^docs/contributor' | wc -l
    # 9

The nine are `docs/explanation/workflow-versioning.md`, `docs/explanation/execution-engine.md`,
`docs/worker-architecture.md`, `docs/operations/zero-downtime-deploy.md`,
`docs/operations/workflow-retention.md`, `docs/operations/postgresql-sizing.md`,
`docs/operations/disaster-recovery.md`, `docs/benchmarks/change-feed-sweeper-scan.md` and
`docs/phase-4b-5b-design.md`; none is a `docs/reference` page. #4880 says "12 documents", counted
another way at an earlier commit. These are censuses of a growing population: re-run before quoting.

### 2.4 The `engine` package's exported surface (embedder)

The raw-handle surface has three parts; **no one of them is the whole**.

**Part A: exported types with an exported `database/sql` field** (MEASURED 2026-12-11):
`grep -nE '^[[:space:]]+[A-Z][A-Za-z0-9]*[[:space:]]+\*sql\.(DB|Tx|Conn)\b' engine/*.go | grep -v _test.go`
printed seven lines:

| type | field | file:line |
|---|---|---|
| `LibraryShard` | `DB` | `engine/library_publish_shards.go:46` |
| `PluginNameRegistry` | `DB` | `engine/plugin_registry.go:39` |
| `SQLDBAdapter` | `DB` | `engine/plugindb_adapter.go:42` |
| `ReadOnlyDB` | `Inner` | `engine/readonlydb.go:44` |
| `ServiceGrantStore` | `DB` | `engine/service_grants_store.go:31` |
| `TenantEgressStore` | `DB` | `engine/tenant_egress_store.go:24` |
| `WorkerRegistry` | `DB` | `engine/worker_registry.go:32` |

`SQLDBAdapter` and `ReadOnlyDB` are the two `plugin.PluginDB` implementations
(`plugindb_adapter.go:46`, `readonlydb.go:48`). DERIVED: a type that is a pool with a dialect cannot be
re-implemented behind an interface. The same pattern widened to a composite type over `engine/`,
`plugin/` and `pluginapi/` adds only `CallContext.DB` (`plugin/host_helpers.go:59`) and
`TenantPools.OwnerDB` (`plugin/tenant_db.go:19`).

**Part B: exported functions taking `*sql.Tx`, `*sql.Conn` or `*sql.Rows`**
(`go doc -all ./engine | grep -E '^func .*\*sql\.(Tx|Conn|Rows)'`): one,
`CheckWorkflowDefReplacementPostgres(ctx, tx *sql.Tx, ...)` (`engine/workflow_def_replacement.go:227`).

**Part C: exported functions and methods taking or returning `*sql.DB`**
(`go doc -all ./engine | grep -E '^func ' | grep '\*sql\.DB'`, the printed set): `CheckLibraryPrefixClashes`,
`CountTenants`, `CurrentRole`, `ResolvePlugins`, `NewAdaptiveFlusher`, `NewDeploymentSecretStore`,
`NewDeploymentSecretStoreWithReloadableRing`, `(*Engine).DB` (`engine/engine.go:1221`), `WithDB`,
`NewFaultInjector`, `ListLibraryBundles`, `NewMSSQLStore`, `NewMySQLStore`, `NewMySQLStoreFactory`,
`(*MySQLStoreFactory).CreateTenantDatabase`, `(*MySQLStoreFactory).TenantDB`, `NewPluginLoader`,
`NewPostgresStore`, `NewPostgresStoreFactory`, `PublishLibraryBundle`, `NewQueueStore`,
`CheckRLSEnforced`, `NewSecretStore`, `NewSecretStoreWithReloadableRing`, `NewSecretStoreWithRing`,
`NewTenantFlusherRegistry` (26).

The total exported surface is a census: `go doc -short ./engine | grep -c .` printed 626 here; a
reviewer measured 625 on the same SHA, so the figure is environment-sensitive (it is a `go doc`
rendering, not the source). Do not quote it without re-running it.

In-tree embedders, READ: `cmd/cleat-worker`, `cmd/cleatctl`, `cleat/embedded/runner.go`. #4882 says
(READ, exact) "Narrowing the exported surface is a large job and is not proposed here." The gap is the
classification #4882 does not propose.

### 2.5 `cleatctl` (operator contract)

READ: `cleatctl` opens one connection, a DSN for "a role that is a superuser or has BYPASSRLS"
(`cmd/cleatctl/main.go:65`), and has no HTTP client. The dispatch (`main.go:129-224`) has 33 subcommand
cases (MEASURED: `awk 'NR>=129 && NR<=224' cmd/cleatctl/main.go | grep -c '^\tcase "'`). Files that issue
SQL directly: 21 (MEASURED: `cd cmd/cleatctl; for f in $(ls *.go | grep -v _test); do grep -qE '\.(Exec|Query|QueryRow)(Context)?\(' $f && echo $f; done | wc -l`;
an earlier figure of 22 had no recorded command and is not reproduced). The file-name reading
disagrees with the dispatch in three ways: `suspendtenant.go` serves two commands, three commands span
two files, and eleven files are helpers.

| subcommand | storage touched (READ) | worker route that does the same |
|---|---|---|
| `suspend-tenant`, `resume-tenant` | `admin.tenants` (`suspendtenant.go:88`) | **`POST /api/admin/tenants/{t}/suspend`, `/resume`** (`api_admin.go:58-64`). Known positive, found |
| `drop-tenant` | `admin.drop_tenant` (`droptenant.go:299`) | `DELETE /api/admin/tenants/{t}`, `.../drop-plan`, `.../tombstone` |
| `versions` | workflow definitions via the store (`versions.go:62,131,168,281`) | `/api/versions` (`engine/version_handler.go:62-63`) |
| `deploy` | `DeployWorkflowDef` (`deploy.go:356`) | `POST /api/definitions` (whether it carries everything `deploy` writes: UNMEASURED) |
| `revoke-api-key` | `admin.tenant_api_keys` (`revokeapikey.go:278`) | partial: `DELETE /api/keys/{id}` revokes the caller's own tenant's key only |
| `quota` | `tenant_quota` (`quota.go:47-87`) | **none**. MEASURED: `grep -rniE quota cmd/cleat-worker/*.go` hits only unrelated limit flags; outside `cleatctl`, `tenant_quota` is touched only by `plugins/tenantquota`, which meters starts and registers no admin route |
| `change-feed` | `change_feed_meta` / `change_feed_switch` / `sys.tables` probes (`changefeed.go:139,270,347`) | none |
| `library publish` | `engine.PublishLibraryBundle` (`library.go:111`) | none (install and list are HTTP) |
| `set-tenant-trial`, `set-policy-bounds`, `set-tenant-setting`, `egress-allow`, `service-grant`, `oauth-allow`, `allow-/revoke-public-exposure`, `operator-key`, `set-secret`, `retire-secret`, the deployment-secret and `reseal-*` commands, `queue`, `slack`, `backup` | their own tables | none found |
| `check-db`, `replay`, `debug` | reads | health routes cover part of `check-db`; `replay` runs the guest locally |
| `audit`, `cost` | not located (UNMEASURED); `cost` has no storage | |

DERIVED: a store with no SQL cannot satisfy any of the 21 files. Each command either needs an HTTP
route or stays an operator tool for the storage tier. Specific consequences: `reseal-payloads` scans
and updates `event_history` in place (`resealpayloads.go:109,183`), so an append-only store needs a
re-key pass; `quota` writes with an optimistic `updated_at` check (`quota.go:74-77`), so it needs
compare-and-swap.

`cleatctl library publish --json` (`library.go:176,182`) prints a `shards` array of positional
`shard-N` entries only for a sharded publish; the single-shard output has no such key, so the JSON
shape depends on a topology flag (`engine/library_publish_shards.go:49-60`).

Prior art, all CLOSED and so not mappings: #2169 (operator credential and cross-tenant admin routes,
closed COMPLETED 2026-10-03), #2679 (2026-09-29), #3555 (2026-10-29), #2046 (2026-09-24; shipped
`cleatctl quota` and deferred the quota HTTP route to #2169; that route was not shipped).

### 2.6 Plugin API (in-tree drivers)

All READ at `0617b4db`.

- `pluginapi/pluginapi.go:1-4` calls itself "a compatibility shim ... so that plugins written against
  the old pluginapi import path continue to compile", and re-exports `PluginInfo`, `Plugin`,
  `Environment`, `Migration`, `PluginDB`, `DatabaseAccess` (`:11-16`), the three `DatabaseAccess*`
  constants (`:21-23`) and `Register` (`:27`). **`plugin/` is the public package** (promoted out of
  `internal/` in `3eeb74e`); `pluginapi` inherits whatever `plugin/` decides.
- `plugin.PluginDB` (`plugin/plugin.go:141`): "intentionally does not mirror *sql.DB" (`:139`), yet
  `Exec`, `Query` and `QueryRow` take SQL text. So the interface is SQL-shaped, not a store interface.
- `plugin.Migration` (`:588`) carries `Up`, `UpMySQL`, `UpMSSQL` and per-dialect `Down` SQL: a plugin's
  storage half is SQL migrations.
- `CallContext.DB *sql.DB` (`plugin/host_helpers.go:59`) is set to the engine's own pool
  (`engine/plugin_call_context.go:76`, `cc.DB = s.engine.db`); #4879's subject.
- Raw-handle functions: `VerifyMigrations` (`plugin/migration.go:289`), `RunMigrations` (`:482`),
  `RegisterPluginTables` (`:751`), `NewTenantPools` (`plugin/tenant_db.go:111`), `TenantPools.For`
  (`:131`, returns `*sql.DB`), `RunDownMigrations` (`plugin/migration_down.go:95`), `ReconcileTenantRolePasswords`
  (`plugin/tenant_role_password.go:130`), and the pool field `TenantPools.OwnerDB` (`:19`). Exported `plugin/` functions taking `*sql.DB` are six (MEASURED 2026-12-11, under `bash -c`: `grep -nE '^func [A-Z][A-Za-z]*\(.*\*sql\.DB' plugin/*.go | grep -v _test`), and `For`, which returns one, is the seventh.
- Built-in plugins reading engine tables (in-tree, so rewritten by a second implementation, not a
  third-party contract): `plugins/jobqueue/background.go:96,100` (the MySQL and SQL Server arms read `workflow_instances`; the PostgreSQL arm, `:92`, reads
  `admin.in_flight_workflow_ids()`), `plugins/datadogexport/background.go:55-56` (MySQL and SQL Server
  read `workflow_instances`; PostgreSQL reads `workflow_leases`), `plugins/blobstore/background.go:508`
  (which arm it is was not read: UNMEASURED).

Contract classification (2026-12-13, #4940, section 1). The Go names above,
including `Plugin`, `PluginInfo`, `Register`, `PluginDB`, `Migration` and
`DatabaseAccess`, belong to the internal in-tree driver API. Each plugin's
workflow-visible host-call surface is contract, including names, arguments,
results, durability, idempotency and error semantics ([`plugin_call` in the ABI](../../ABI.md#249-plugin_call), its WIT
form, and the workflow-author row in section 1a.1). #4989 removed the raw
`CallContext.DB` field on 2026-12-13. Drivers receive their database handle
through `Environment.DB` according to their declared `DatabaseAccess`.

### 2.7 SDKs and host internals

| package | engine import (MEASURED) | classification |
|---|---|---|
| `cleat` root, `agentworkflow`, `dagrun`, `localdev`, `pluginclients/*`, `internal/redacted` | none (direct imports only; `dagrun` reaches `plugin` through `plugins/dag`, not `engine`) | contract, no leak |
| `cleat/backendkit` (own module) | none; declares its own wire models | contract: the client a second implementation is driven through. Its drift from the worker is area 2.1 |
| `cleat/cleattest` | `cleattest.go:21`, used internally (`:2174,2177,2193`) | no exported engine type found by the source grep |
| `cleat/embedded` | `runner.go:99`, used internally (`:139,154,464,472`) | no exported engine type found; `egressAllowlist` is an unexported field |
| `cleat/wasmtest` | `wasmtest.go:45`, `wasmtest_backends.go:8` | **leaks**, below |

Measured by `git ls-files 'cleat/*.go' | grep -v _test.go | xargs grep -l '"github.com/cleat-team/cleat/engine"' | xargs -n1 dirname | sort | uniq -c`
(1 `cleattest`, 1 `embedded`, 3 `wasmtest`, 2026-12-11). `go doc` on the `cleat/` module prints a
missing-`.wasmtime` error on stderr and still prints partial output, so no `go doc` count on that
module is used here; the source grep is the instrument.

**`cleat/wasmtest`** (`wasmtest.go`, READ). Exported engine-typed signatures: `WithPluginRegistry(*engine.PluginRegistry)`
`:607`; `(*WasmTestEnv).H() *engine.Engine` `:665`; `Runtime() *engine.Runtime` `:670` (the wazero
runtime); `Execute(...) (string, []engine.EventRecord, error)` `:749`; `Replay(..., history []engine.EventRecord)` `:767`.
Also three signatures on exported store types: `PollSignal ... engine.SignalDelivery` `:97`,
`StartChildWorkflowAtomic(..., event engine.EventRecord, ...)` `:317`, `GetChildResult ... engine.ChildOutcome`
`:330`. And a leak class a signature grep cannot see: four exported types documented as implementing
engine storage interfaces (`InMemorySignalStore :54`, `InMemoryPromiseStore :148`,
`InMemoryChildWorkflowStore :208`, `InMemoryConcurrencyKeyStore :374`), published as `WasmTestEnv`
fields (`:546-549`). The source instrument `grep -nE '^(func|type) .*engine\.|^\t[A-Z]\w* +.*engine\.|implements engine\.' cleat/wasmtest/*.go | grep -v _test.go`
(under `bash -c`) printed 20 lines for the package: eleven from the first two alternatives (including two unexported `wasmtimeBackendOptions`
lines and `mockCaller.Calls`, an unexported type) and nine `implements engine.` comments, of which four name the exported types above; `InMemoryPromiseStore`
and `InMemoryConcurrencyKeyStore` have no engine type in any method signature and appear only through
the comment. DERIVED: a test reading `env.SignalStore` depends on the engine's storage interfaces,
not only its types; a second implementation cannot serve `H()` or `Runtime()`, and
`[]engine.EventRecord` freezes the history type's Go shape for SDK users as well as its JSON shape.

**Python, TypeScript, Rust, Java, C#.** A loose grep for table names, SQL words and storage field
names over each SDK's sources (excluding tests) hit only `python-sdk/cleat_sdk/{local_host,client,host_calls,vet,entry}.py`,
`crates/cleat-sdk/src/agent.rs` and `crates/cleat-java/.../{Agent,CleatEntryProcessor}.java`
(MEASURED, `grep -il` over the five trees; the TypeScript and C# trees returned no hits). Read for
meaning: `client.py`, `local_host.py`, `host_calls.py`, `entry.py` and `CleatEntryProcessor.java`. One
is real: the Python client's docstring names `generation` among the fields the worker reports
(`python-sdk/cleat_sdk/client.py:485`), a storage/topology field in area 2.1; the others are "generation"
meaning code or ID generation, or the word "select". `vet.py`, `agent.py`, `Agent.java` and `agent.rs`
were not read: UNMEASURED whether they are leaks.

### 2.8 CLI (`cmd/cleat`) and worker flags

READ and MEASURED (`grep -n 'openPostgresDB(' cmd/cleat/*.go | grep -v _test`): ten call sites, and
`openPostgresDB` refuses a MySQL or SQL Server connection string (`cmd/cleat/db.go`).

| call site | function | subcommand | audience (DERIVED) |
|---|---|---|---|
| `main.go:1205` | `runDeploy` | `cleat deploy` | developer, CI |
| `main.go:2222` | `runVersions` | `cleat versions` | developer |
| `main.go:2444` | `openRollbackDB` | `cleat rollback` | operator |
| `main.go:2473` | `runSchedule` | `cleat schedule` | operator |
| `main.go:2682` | `resolveBuildChildVersions` (called `:585`) | `cleat build` | developer |
| `main.go:2881` | `runLock` | `cleat lock` | developer |
| `plugin_cmd.go:219,301,375,480` | install, list, update, uninstall | `cleat plugin *` | operator |
| `cmd/deploy-workflow/main.go:30-31` | `main` (flags `-db`, `-driver postgres, mysql, mssql`) | `deploy-workflow` binary | developer, CI; the one multi-dialect deploy path (`cmd/cleat/db.go:35-39`), named by #4878 |

Other `cmd/` binaries swept: `cleat-mcp` talks HTTP only (`-api`, `main.go:95`) and is not a leak; `cleat-bench` uses `engine.NewRuntime`. `cleat-gen`, `cleat-gen-plugin`, `cleat-plugin-verify` and `wit-rewrite` were not read: UNMEASURED.

`--db` help says "PostgreSQL connection string" (`main.go:51,83,1121,2817`; `cli.md:12`).

**#4878 (open) covers `deploy` only.** Exact: its problem paragraph names `deploy`, `versions`,
`rollback`, `schedule`, `lock` and `plugin install/list/update/uninstall`; its item 3 is "Leave
`versions`, `rollback`, `lock` and `plugin` database-direct for now ... they need API routes that do
not exist. File those separately if wanted." So `schedule` is in neither the proposal nor the
exclusion, and `cleat build` is named nowhere; yet `resolveBuildChildVersions` opens the database only
when a DSN is set and the workflow starts children (`main.go:2681`). The exclusion's reason is
wrong for two commands: `/api/versions` (`app.go:112`) and `/api/schedules` (`app.go:53-54`) exist. (Whether
`/api/schedules` covers add/list/delete/enable/disable: UNMEASURED.) DERIVED: a developer building
against a second implementation with no SQL DSN has no non-SQL way to pin child versions except an
existing `cleat.lock`.

**Worker flags (operator contract, not a defect, listed so the inventory does not overcount).**
`-db :44`, `-migrate-db :57`, `-driver :75`, `-schema :389`, `-shards-file :170`,
`-tenant-pool-max-conns :702` in `cmd/cleat-worker/config.go`. They are tier-specific and correctly
placed; they should be documented as such. `worker-config.md` has headings for `--db`, `--driver`,
`--schema`, `--shards-file`; `-migrate-db` appears only in prose (`:164,:2321`) and
`-tenant-pool-max-conns` only in a table (`:2593`).

### 2.9 Other hits

- `docs/reference/sdk-api.md:5`: "Four language SDKs" over a page that covers six (area 1).
- `web/src/lib/types.ts` declares fields the worker does not send (area 2.1).
- `engine.MissingPlugin` untagged keys (row 9 of the wire table); this is the only wire type read whose
  JSON keys are Go identifiers.

## 3. Prioritised gap list

Severity: **blocks** (a developer-contract dependency a second implementation cannot serve),
**misleads** (a doc teaching an internals dependency), **inconveniences** (correct but unlabelled).
A CLOSED issue is prior art, never the mapping. New issues were filed on 2026-12-11 with no labels or
milestone; their numbers are in the last column.

| # | gap | audience | severity | smallest closing change | issue |
|---|---|---|---|---|---|
| 1 | HTTP responses serialise storage types whole (area 2.1), including the history route's offset and exact count | developer | blocks | a declared wire type per route with the same fields, shared with or matching `cleat/backendkit`; mark storage/topology fields non-contract; land before #4877 documents them | #4935 (new): declare the HTTP response types |
| 2 | OpenAPI covers only typed start routes. Superseded 2026-12-13. The [OpenAPI document](../reference/openapi.md) now covers the externally documented HTTP surface. #4930 tracks the remaining parent work. | developer | misleads | extend to the whole API ("Not in scope: changing any route or response") | #4877 |
| 3 | `wasmtest` exports engine types and store interfaces | developer (SDK) | blocks | SDK-owned event type; declare `H()`, `Runtime()` and store fields non-contract | #4938 (new): `wasmtest` engine types |
| 4 | engine exported types that are a pool, and `*sql.DB` functions | embedder | blocks | publish a classification next to #4882's statement; no narrowing | #4941 (new): classify the engine's raw-handle surface; statement is #4882 |
| 5 | `cleat deploy` DSN-only | developer | inconveniences | HTTP target for `deploy` | #4878 (deploy only) |
| 6 | `cleat schedule`, `build`, `versions`, `rollback`, `lock`, `plugin *` outside #4878 | developer, operator | inconveniences (blocks on a SQL-less implementation) | per command, HTTP target or documented storage-tier-only | #4937 (new): CLI commands outside #4878 |
| 7 | `cleatctl` operator commands with no HTTP route (area 2.5) | operator | misleads | one admin route per command, or declared storage-tier-only in `cli.md` | #4936 (new): cleatctl commands with no HTTP route; prior art #2169, #2679, #3555, #2046 |
| 8 | plugin `CallContext.DB` exposed the engine's pool at the baseline | in-tree driver | raw field removed by #4989 | an operator-supplied plugin handle | #4879 |
| 9 | the plugin public surface (`PluginDB`, `Migration`, `DatabaseAccess`) is SQL-typed; `pluginapi` is an alias | in-tree driver | resolved (decision) | The Go surface is internal by intent | #4940 (owner decision of 2026-12-13); #4879 does not name these types |
| 10 | operator-doc SQL writes | operator | misleads | classify and label | #4880 |
| 11 | no guard against a new SQL write in docs or a raw handle in `plugin/` | all | inconveniences | guard tests | #4881 |
| 12 | reference pages state schema as the semantics; change-feed mechanism on the reference page | developer docs | misleads | label tier material; split change-feed into contract and tier parts | #4939 (new): reference pages state schema as semantics; #4880 covers writes only |
| 13 | engine package carries no stability statement | embedder | inconveniences | the statement | #4882 |
| 14 | black-box suite must not assume tables | developer | blocks conformance | #4883's suite asserts only through HTTP and the SDKs, never through a table | #4883 |
| 15 | harness measurements must be API-visible | all | inconveniences | none: no leak was located, so this is an unmeasured question (section 4) | #4885, #4187 (not read in detail) |
| 16 | `sdk-api.md:5` "Four language SDKs"; Python docstring names `generation`; dashboard type declares absent fields | developer | inconveniences | prose edits | none filed: below the cap of what was worth an issue |
| 17 | tier capability set (owner comment 3) | | | design candidate | none: out of scope | not filed |

**Tracker searches** (`gh issue list -R cleat-team/cleat --state all --search '<terms> in:title,body' --limit 30`,
2026-12-11), "none found" meaning zero relevant hits: `WorkflowInstance json response`, `assigned_to API`
(closed #1118, #1123, #1183, none about hiding the field), `EventRecord history offset` (none),
`declared response type` (none), `backendkit WorkflowDetail` (none); `cleatctl HTTP admin route`
(#3555, #2169, #2679, #2183 closed), `operator surfaces cleatctl-only`, `quota admin API` (#2046,
#2169), `cleatctl --db`; `cleat versions rollback lock API` (#4878), `openPostgresDB`, `cleat build
child versions database` (none about a no-database build); `change-feed reference dialect`,
`change_feed_reset_epoch` (none), `change feed reference` (closed #4720, #4717, both about wording);
`docs schema semantics`, `entity-lifecycle contract` (closed #1702); `wasmtest engine` (open #4135,
unrelated), `WasmTestEnv Runtime` (none), `cleattest engine import`; `SQLDBAdapter`, `ReadOnlyDB
plugin`, `pluginapi PluginDB` (none). #4877 to #4883 are all open.

## 4. Not measured

- Every cited line was read at `0617b4db`; a line that has moved since is not tracked.
- `worker-config.md`, `database-backends.md`, `audit-log.md` and `sdk-api.md` were read by headings and
  greps, not line by line.
- `engine/workflow_list_query.go` and the list handler's filters and order; plugin-registered HTTP
  routes; the `/api/versions` summary, `GCResult` and `StaleVersionAlert` field lists; the
  `DatabaseAccess` type; `openapi.go`'s document types.
- `cleatctl audit`'s storage path; the SQL behind `versions`, `deploy` and `queue`; whether
  `POST /api/definitions` carries everything `cleat deploy` writes; whether `/api/schedules` covers all
  schedule operations; `cleat dev` and `cleat run` (no `openPostgresDB` call was found in them).
- Whether third-party plugins used `CallContext.DB` at the `0617b4db` baseline.
- Whether harness measurements (#4885, #4187) depend on tables or engine internals: no leak was located, so no gap row is claimed.
- `cmd/cleat/docs_do_not_teach_methods_that_do_not_exist_test.go` needs a build and runs only in CI.
- Nothing was built, run against a database, or deployed.
