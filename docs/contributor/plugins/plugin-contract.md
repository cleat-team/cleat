# The plugin contract

> **Terminology (2026-12-13, cleat#4940).** "Contract" on this page refers to
> the contributor guards for `plugin/`. The Go API is internal by intent and
> carries no stability promise. Workflows can depend on each plugin's host-call
> surface, as described in the [plugin developer guide](plugin-developer-guide.md#plugins-are-part-of-the-os).

A plugin is the one place where cleat's two guarantees meet: the determinism
sandbox that workflow code runs inside, and the host surface that makes cleat a
backend rather than a scheduler. Every plugin is four surfaces at once —
**determinism**, **tenant isolation**, **egress**, and **liveness** — so each
plugin added multiplies risk unless the boundary is governed.

It is governed by **the total-coverage guards listed below**
(READ: `plugin/contract_test.go:38-178`). Until this
page they were discoverable only by reading test filenames across two packages,
or by writing a plugin and watching CI reject it one rule at a time.

**This page is checked.** `plugin/contract_test.go` fails if a guard named below
does not exist, and fails if a total-coverage guard exists in `plugin/` or
`plugins/` that this page neither lists as a clause nor names as out of scope.
The second direction is the one that matters: it is what stops this page going
stale the next time a rule is added.

> **On the count.** cleat#1828 said five guards; `priorities-2026-09-17.md` said
> eleven. Neither came from a scan. This page therefore states no total:
> `plugin/contract_test.go` derives the set from the tree and fails when the page
> and tree disagree, so the set is checked rather than trusting a census.
> (READ: `plugin/contract_test.go:38-178`.)

---

## Tenant isolation

Plugins hold the raw `*sql.DB`. Nothing in the type system stops a plugin
reading another tenant's rows, so five clauses cover it.

### C1 — a table with a `tenant_id` column is declared `TenantScoped`

**Guard:** `TestEveryPluginTableWithATenantColumnIsDeclaredTenantScoped`
(`plugin/every_plugin_tenant_table_is_declared_tenant_scoped_test.go`)

Declaring the table is what applies row-level security on PostgreSQL and the
filter predicate on SQL Server.

**What the guard cannot see:** it reads your `CREATE TABLE` SQL. A table created
some other way — a migration that builds it dynamically, or a table created
outside the plugin's own migrations — is invisible to it.

### C2 — every `AcrossAllTenants` call site carries a written reason

**Guard:** `TestEveryCrossTenantBypassIsDeclared`
(`plugin/a_cross_tenant_bypass_is_declared_test.go`)

### C3 — that reason is a string literal, not a variable

**Guard:** `TestEveryCrossTenantReasonIsAStringLiteral` (same file)

A reason assembled at runtime cannot be reviewed, which is the whole point of
requiring one.

### C4 — a tenant-scoped statement names its context

**Guard:** `TestEveryTenantScopedStatementNamesItsContext`
(`plugin/a_tenant_scoped_statement_names_its_context_test.go`)

### C5 — no production statement uses a bare `context.Background()`

**Guard:** `TestNoProductionStatementUsesABareContext` (same file)

A bare context carries no tenant, so the statement runs unscoped.

**Note what this layer rests on.** RLS is a *backstop*, not the mechanism —
READ (`migrations/`): PostgreSQL forces it on 25 of 33 tenant-bearing tables,
SQL Server filters 19
and, since cleat#2205, blocks writes on the same 19, and MySQL has none. See
`docs/reference/multi-tenancy.md`. C1–C5 are the layer that actually enforces
the boundary on every dialect.

### C15 — every `AllTenantIDs` per-tenant loop site is declared

**Guard:** `TestEveryPerTenantLoopIsDeclared`
(`plugin/a_per_tenant_loop_is_declared_test.go`)

A per-tenant loop — `plugin.AllTenantIDs` plus `plugin.ForTenant` per id, the
shape cleat#2125/#2141 introduced for SQL Server — must run on a context that
carries no `AcrossAllTenants` marker, or `ForTenant` silently no-ops and every
"per-tenant" statement runs under the bypass instead (see `plugin.IsCrossTenant`'s
doc, `plugin/crosstenant.go`). Numbered after C14 because it was added later,
not because it belongs outside tenant isolation — it is C2's counterpart for the
loop shape rather than the single bypass call: every `plugin.AllTenantIDs` call
site must appear in `perTenantLoopLedger`, checked bidirectionally the same way
C2's ledger is — an undeclared site is a new, unreviewed loop; a stale ledger
entry is a grant covering nothing.

### C16 — every `Secrets.ForTenant` call site is declared

**Guard:** `TestEverySecretsForTenantCallIsDeclared`
(`plugin/a_secrets_for_tenant_is_declared_test.go`)

`plugin.Secrets`/`plugin.Payloads` (cleat#1992) take no `tenantID` parameter
on the request-path methods — the tenant comes from `ctx` instead, so there
is no argument for a plugin bug to pass wrong. `Secrets.ForTenant` is the one
place a plugin still names a tenant directly: a background loop with no
request to derive one from (mirroring `plugin.ForTenant` on the SQL side,
cleat#2125), or an unauthenticated request naming its own tenant as its
subject. Neither is `crossTenantLedger`'s shape — every `ForTenant` call
still names exactly one tenant, never a bypass spanning all of them — nor
`perTenantLoopLedger`'s (C15): a `Secrets.ForTenant` call site need not sit
inside an `AllTenantIDs` loop. It is the same KIND of question a reviewer
asks of the other two ledgers, though — "where does this plugin act on a
tenant it did not get from its own request" — and this is that ledger for
the `Secrets`/`Payloads` surface, checked bidirectionally the same way: an
undeclared site is a new, unreviewed tenant-naming call; a stale entry is a
grant covering nothing.

Numbered C16, after C15 above, for the same reason C15's own text gives for
its number: added later, kept in Tenant isolation because that is where it
belongs, not renumbered into the middle of an existing sequence. Kept as a
separate ledger from `perTenantLoopLedger` rather than folded in — cleat#2141
merged first, and the two check different shapes (a bypass-spanning loop
versus a single named tenant) closely enough that a reviewer reading one
ledger's diff should not have to also read the other's scanner to know it is
complete.

### C17 — a tenant lookup's `ok` is used, not discarded in favor of comparing to `uuid.Nil`

**Guard:** `TestNoTenantOkIsDiscardedWithoutDeclaration`
(`plugin/a_tenant_ok_is_not_discarded_test.go`)

`auth.TenantIDFromContext`/`auth.TenantIDFromRequest` return `(uuid.UUID,
bool)`: a tenant ID and whether one was actually set. Discarding `ok` and
comparing the UUID to `uuid.Nil` instead — the shape 17 plugins' HTTP routes
used — cannot tell "no tenant authenticated" apart from "authenticated as
the seeded default tenant", whose ID literally IS `uuid.Nil`. Every route
built that way rejected the default tenant's own valid API key with a 401,
for as long as the pattern existed (cleat#2183). Every discarding call site
must appear in `tenantOkDiscardLedger`, checked bidirectionally the same way
C2's and C15/C16's ledgers are.

### C20 — every `plugin.ForTenant` call site is declared

**Guard:** `TestEveryPluginForTenantCallIsDeclared`
(`plugin/a_plugin_for_tenant_is_declared_test.go`)

`plugin.ForTenant(ctx, tenantID)` re-marks a context's tenant for a plugin's
own SQL (cleat#2125) — the SQL-side counterpart to C16's `Secrets.ForTenant`,
for the same reason: a plugin calls it when it has no request-scoped `ctx` to
inherit a tenant from, a background loop with no request or an
unauthenticated request naming its own tenant out-of-band. Nothing tracked
where it was called before this (cleat#2164) — a plugin calling it on a
REQUEST context silently makes every tenant-scoped operation on that request
act as another tenant, including #1992's `Environment.Secrets` request-path
methods, whose design depends on the tenant coming from the context.
Measured: tenant B's request context, `plugin.ForTenant(reqB, A)`,
`Secrets.Get` returned tenant A's value. Every call site must appear in
`pluginForTenantLedger`, checked bidirectionally the same way C2's and
C15/C16/C17's ledgers are.

Kept as a separate ledger from `secretsForTenantLedger` (C16) for the same
reason that ledger gives for staying separate from `perTenantLoopLedger`
(C15): the two check different shapes closely enough that folding them
together would make one ledger's diff answer a question about the other's
scanner. Numbered C20, after C19 in HTTP middleware below, for the same
reason C15's own text gives for its number — added later, kept in Tenant
isolation because that is where it belongs, not renumbered into the middle
of an existing sequence.

---

## Storage and dialects

### C6 — no two plugins declare the same table

**Guard:** `TestNoTwoPluginsDeclareTheSameTable`
(`plugin/no_two_plugins_declare_the_same_table_test.go`)

### C7 — every query arm is valid for its own dialect

**Guard:** `TestEveryPluginQueryArmIsValidForItsOwnDialect`
(`plugin/dialect_sql_test.go`)

### C8 — no plugin SQL reaches a dialect that rejects it

**Guard:** `TestNoPluginSQLReachesADialectThatRejectsIt`
(`plugin/plugin_sql_reachability_test.go`)

### C9 — no plugin write casts a value to JSON

**Guard:** `TestNoPluginWriteCastsAValueToJSON`
(`plugin/no_plugin_write_casts_a_value_to_json_test.go`)

### C10 — no plugin scans into `uuid.UUID` directly

**Guard:** `TestNoPluginScansIntoUUIDDirectly`
(`plugin/guid_scan_types_test.go`)

SQL Server returns GUIDs in a byte order that a direct scan gets wrong.

### C11 — every ledger kind is in the closed set

**Guard:** `TestEveryLedgerKindIsInTheClosedSet`
(`plugin/a_cross_tenant_bypass_is_declared_test.go`)

---

## Egress

### C12 — outbound HTTP goes through `env.HTTPTransport`

**Guard:** `TestEveryPluginRoutesItsEgressThroughTheGuard`
(`plugins/every_plugin_routes_its_egress_through_the_guard_test.go`)

The guard checks at `DialContext` on resolved IPs, closing redirect and
DNS-rebinding bypasses, with a non-overridable floor over
loopback/RFC1918/link-local/multicast/metadata.

**What the guard could not see, until recently:** it asserted the substring
`Transport:` was present, so a bare `&http.Transport{}` — fully unguarded —
passed. Fixed in cleat#1771; it now resolves the identifier. Worth knowing
because it is the shape a reader should assume of any clause here until they
check.

### C13 — every outbound call joins the caller's trace

**Guard:** `TestEveryOutboundCallJoinsTheTrace`
(`plugin/every_outbound_call_joins_the_trace_test.go`)

---

## Inter-plugin ordering

### C14 — a plugin reading another plugin's context value declares the ordering dependency

**Guard:** `TestEveryContextOrderDependencyHasProviderOuterOfConsumer`
(`cmd/cleat-worker/plugin_context_order_test.go`)

<!-- external-guard TestEveryContextOrderDependencyHasProviderOuterOfConsumer cmd/cleat-worker/plugin_context_order_test.go -->

Middleware wraps in `plugin.Discover()`'s order, and a plugin later in that
order wraps everything before it — so it runs first, and its context writes
are visible to every plugin nested inside it. Two plugins with no declared
relationship fall through to `topologicalSort`'s alphabetical tie-break
(`plugin/registry.go:186`), which orders them by name rather than by whether
one reads a value the other sets.

cleat#1881: `audit-log` read `oauth-provider`'s session identity out of
context this way, and it worked — because `"audit-log"` sorts before
`"oauth-provider"`. Renaming either plugin, or giving either an unrelated
`Requires` that moved it in the sort, would have silently reverted `user_id`
to always-empty, with no test failing.

**`Requires` is the wrong tool for this**, which is worth stating because it
is the obvious first reach. Declaring one plugin `Requires` another makes
`Discover()` refuse to run at all if the required plugin is not registered
(`plugin/registry.go:193`) — a real functional coupling, not a documentation
nicety, and wrong for two plugins that are each independently optional.
`contextOrderDependencies` in the guard above is a plain list of
(consumer, provider) name pairs, checked against the real registered order:
add a row there when writing a plugin that reads a value another plugin's
middleware sets.

---

## HTTP middleware

### C18 — a `ResponseWriter` wrapper passes `Flush` and `Unwrap` through

**Guard:** `TestEveryResponseWriterWrapperImplementsFlushAndUnwrap`
(`plugin/response_writer_wrappers_test.go`)

Every plugin middleware wraps the **core** mux, not only the plugin's own routes (cleat#1569), so a
`http.ResponseWriter` wrapper a plugin installs sits in front of every core handler. Embedding the interface
promotes only its own methods, and `http.ResponseWriter` has no `Flush`: a wrapper that adds nothing hides the
real writer's `http.Flusher`, and every handler behind it that streams answers 500 "streaming not supported".
audit-log's did exactly that on every default build (cleat#2254). A type that embeds `http.ResponseWriter` must
also declare `Flush()`, delegating to the inner `http.Flusher` when there is one (marking an implicit 200 as
written first, if it tracks the status), and `Unwrap() http.ResponseWriter`, which is how
`http.ResponseController` reaches the real writer.

### C19 — a plugin route reads its request body through `plugin.ReadBody` / `plugin.ReadJSONBody`

**Guard:** `TestEveryPluginReadsItsRequestBodyThroughTheHelper`
(`plugins/every_plugin_reads_its_body_through_the_helper_test.go`)

The host bounds every plugin route's request body before a plugin's handler runs
(`pluginBodyLimitRouter`, `cmd/cleat-worker/plugin_body_limit.go`) —
`--plugin-max-body-size` by default, or a ceiling the route declared with
`plugin.MaxBody` (a tighter cap under the flag: effective limit is
`min(n, --plugin-max-body-size)`) or `plugin.MaxBodyFromConfig` (an
unconditional ceiling the plugin's own config owns, ignoring the flag —
refused on any of `pluginAuthExemptPatterns`, since those routes carry no
cleat credential and the operator's flag must always bound them). That bound
does nothing on its own: `http.MaxBytesReader` only makes the *next* read past
the limit fail, and a handler that calls `io.ReadAll(r.Body)` or
`json.NewDecoder(r.Body)` directly gets a bare `*http.MaxBytesError`, which
reads to a caller as a malformed-body 400 or a hung connection, not as a 413
naming the limit (cleat#1338 first paid for this on the core API; cleat#2232 is
the same defect on plugin routes). `ReadBody` and `ReadJSONBody` (`plugin/body.go`)
are the only two places that translation is written.

**`MaxBody`/`MaxBodyFromConfig` must be the outermost wrapper around a route's
handler.** Both read the concrete `http.Handler` value passed to `mux.Handle`
with a type assertion (`plugin.MaxBodyLimit`); a route that wraps its own
handler in another `http.Handler` first and passes *that* to `MaxBody` hides
the assertion from `pluginBodyLimitRouter`, and the route silently falls back
to the bare default ceiling.

The guard is AST-based: it collects every identifier bound to an `*http.Request`
parameter in a file and flags `io.ReadAll`/`json.NewDecoder` only when the
argument is `<that name>.Body` — several plugins legitimately call `io.ReadAll`
on an *outbound* response body (`resp.Body`, `tokenResp.Body`, ...), which a
plain substring ban on `.Body` cannot tell apart from a route's own request.

---

## Obligations with no clause of their own

Stated because writing this page to match the guards that happen to exist would
make the contract look complete when it is not.

### G1 — liveness: a plugin goroutine must not take the worker down

An unrecovered panic in a plugin goroutine killed the worker process until
cleat#1769. There **is** a guard —
`TestEveryStartedGoroutineIsRecovered` — and it does scan `plugins/`. But it
lives in `cmd/cleat-worker/`, so a plugin author reading `plugin/`'s tests will
not find it, and it is not framed as part of what a plugin must satisfy.

Use `plugin.RecoverGoroutine(name, tracker, fn)` for any goroutine a plugin
starts.

<!-- external-guard TestEveryStartedGoroutineIsRecovered cmd/cleat-worker/every_started_goroutine_is_recovered_test.go -->

### G2 — replay policy: `Idempotent` and `SameValueOnReplay`

A host call is re-invoked on replay only if it declares **both**
(`engine/plugins.go:26`, `engine/events.go:135`; split from a single bool in
cleat#1318). The allowlist test pins the current set — it does not tell an
author writing a *new* host call how to choose.

**The failure is silent.** `featureflags.evaluate_flag` was registered
`Idempotent: true` while reading mutable flag state, so replay produced a
different value than the original run. Nothing failed at registration; it
surfaced as a replay divergence.

The rule: `Idempotent` means calling it twice is safe. `SameValueOnReplay` means
calling it again **returns what it returned before**. Reading mutable state
satisfies the first and violates the second.

### G3 — a storage write is deduplicated by a token from the call context

| Call | `Idempotent` | `SameValueOnReplay` | Source |
|---|---|---|---|
| `kvstore.get` | true | false | READ: `plugins/kvstore/host_functions.go:70-73` |
| `kvstore.list` | true | false | READ: `plugins/kvstore/host_functions.go:75-78` |
| `kvstore.put` | false | false | READ: `plugins/kvstore/host_functions.go:80-83` |
| `kvstore.delete` | false | false | READ: `plugins/kvstore/host_functions.go:85-88` |
| `eventstore.read` | true | false | READ: `plugins/eventstore/host_functions.go:71-74` |
| `eventstore.append` | false | false | READ: `plugins/eventstore/host_functions.go:76-79` |

Reads observe mutable state, so replay uses the recorded answer. Writes have
both flags false: executing `put` twice increments twice, a second `delete`
changes its answer, and a second `append` adds another event. The token makes
crash re-execution safe; the flags do not. (READ:
`plugins/kvstore/host_functions.go:60-66`; `plugins/eventstore/host_functions.go:537-546`;
`engine/plugins.go:554-578`.)

The storage write rule (READ: `plugins/kvstore/host_functions.go:602-618,747-860,976-1052`;
`plugins/eventstore/host_functions.go:524-542,591-594,659-676`;
`plugins/eventstore/routes.go:287-379`):

1. Derive a namespaced token from tenant, **function**, workflow id, run id and
   step in the call context, never a caller-supplied token. Including the
   function prevents different functions at one step from sharing it.
2. Insert the token **before** the write, in the **same transaction**. Inserting
   it after a conditional write's non-writing return can produce a false conflict
   on a duplicate execution.
3. Store the answer on the token before committing that transaction. A duplicate
   token insert returns the stored answer rather than repeating the write.
4. Let a **non-writing outcome** roll back, token included: a conditional miss or
   a missing delete target must not retain a token that prevents later success.
5. An empty `RunID` means no dedup: no token insert, lookup or update.

A new storage function that writes must follow this rule: a write without a
retained token can have a second effect on re-execution. (READ:
`docs/design/workflow-callable-storage.md`, rows 7, 7a, 7c and 8a.)

---

## Deliberately not clauses

These are total-coverage guards in the same packages that are **not** obligations
on a plugin author. They are listed so the check below can account for every
guard rather than silently ignoring some.

| Guard | Why not a clause |
|---|---|
| `TestEveryMultiBackendTestIsSelectedByTheMultiDialectJob` | CI wiring: asserts the multi-dialect job runs the tests that need it. A property of the pipeline, not of a plugin. |
| `TestNoBudgetMeansNoEviction` | Runtime behaviour of the tenant pool budget, which the framework owns; no plugin can violate or satisfy it. |

## Guards enforcing plugin obligations from outside these packages

The check below scans `plugin/` and `plugins/`. A guard that enforces a plugin
obligation from somewhere else is recorded here with its path, and the check
verifies it exists there — otherwise a citation to it could rot unnoticed, which
is the failure this page exists to prevent.

| Guard | Lives in | Clause |
|---|---|---|
| `TestEveryStartedGoroutineIsRecovered` | `cmd/cleat-worker/every_started_goroutine_is_recovered_test.go` | G1 |

**That it lives there is the finding, not an accident of layout.** A plugin
author reading `plugin/`'s tests will not find it.
