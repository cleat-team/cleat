# Plugin Developer's Guide

A cleat plugin is an in-tree Go driver that can add
tables, HTTP endpoints, workflow functions, and background workers — all
sharing cleat's PostgreSQL, auth, tenant isolation, and observability.

This guide captures everything learned from building the reference blobstore
plugin.

## Plugins are part of the OS

*Owner decision, 2026-12-13 (cleat#4940).*

Plugins are part of cleat itself, the way device drivers are part of an
operating-system kernel. They live in this repository (`plugins/`) and ship
compiled into the worker binary. The `pgvector` driver was excluded from that
build until cleat#3890 made its migrations extension-free and linked it
(IMPROVEMENT-PLAN §3.315 records the exclusion). This guide is for contributors
adding or changing an in-tree driver.

The Go surface this guide describes — `plugin.Plugin`, `PluginDB`, `Migration`,
`DatabaseAccess`, `Environment` and the host helpers — is **internal by intent**
and **not a contract**. It exists so in-tree drivers can be written without
exposing the engine's raw handles. It carries no stability promise, is not an
extension point for plugins outside this repository, and may change between
releases; `pluginapi/` is a compatibility shim for the old import path, not a
guarantee. Do not build against it from outside this repository.

**What is contract is what a workflow sees.** Each plugin's host-call surface —
the plugin and function names a workflow calls, their arguments and results, and
their durability, idempotency and error semantics — is the same across cleat
implementations. A workflow calling `llm.chat` or `blobstore.put` sees the same
behavior regardless of the driver. The SDKs expose this surface through the
ABI's [`plugin_call`](../../../ABI.md#249-plugin_call) and its WIT
form ([`cleat.wit`](../../../python-sdk/wit/cleat.wit)).

Porting drivers to another cleat implementation is an engineering task for
that implementation. Driver code is expected to be small relative to workflow
code, so there is no store-neutral redesign planned.

Update this guide and the driver code together. Treat any change a workflow can
observe as a deliberate contract change.

## Quick Start: A Minimal Plugin

```go
package helloworld

import (
    "context"

    "github.com/cleat-team/cleat/plugin"
)

func init() {
    plugin.Register(plugin.PluginInfo{
        Name:        "hello-world",
        Version:     "0.1.0",
        Description: "A minimal example plugin",
    }, func() plugin.Plugin {
        return &Plugin{}
    })
}

type Plugin struct {
    db plugin.PluginDB
}

func (p *Plugin) Info() plugin.PluginInfo {
    return plugin.PluginInfo{
        Name: "hello-world", Version: "0.1.0",
        Description: "A minimal example plugin",
    }
}

func (p *Plugin) Init(ctx context.Context, env *plugin.Environment) error {
    p.db = env.DB
    return nil
}
```

That's it. Two required methods: `Info()` and `Init()`. Everything else is
optional — the loader discovers capabilities via type assertion.

## The Plugin Lifecycle

```
1. init()            register(PluginInfo, constructor)
2. Discover()        constructor called, instance created
3. RunMigrations()   HasMigrations.Migrations() run in version order
4. InitAll()         Init(env) called on each plugin
5. RegisterRoutes()  HasRoutes.RegisterRoutes(mux) called
6. Middleware chain   HasMiddleware.Middleware(next) composed
7. Background start  HasBackground.Run(ctx) in goroutine
8. Host funcs reg    HasHostFunctions.RegisterHostFunctions(scope)
9. Worker starts     dispatch loop begins
10. Shutdown         drain ends → Stop() called if Stoppable, with a bounded context
```

Key: migrations run BEFORE Init. Your `Init()` can query tables your
migrations created.

## Registration

`plugin.Register()` takes two arguments:

```go
plugin.Register(
    plugin.PluginInfo{
        Name:        "my-plugin",     // unique, no "/" or null bytes
        Version:     "0.1.0",         // semver
        Description: "What it does",  // shown in /api/plugins
        Author:      "optional",
        Requires:    []string{"other-plugin"},  // topological sort
    },
    func() plugin.Plugin {
        return &MyPlugin{}  // constructor — allocate nothing
    },
)
```

The constructor should allocate nothing heavy. `Init()` does the real setup.

## Environment

`Environment` gives you access to cleat infrastructure. This is a curated
subset of the fields you'll reach for first — see
[`plugin.Environment`](../../../plugin/plugin.go) for the full, current
struct (including advanced grants like
`Audit`, `Secrets` and the OAuth-key management closures, each documented at
its own field):

```go
type Environment struct {
    DB            PluginDB               // scoped query interface -- not *sql.DB
    Mux           Dispatcher             // ServeHTTP only -- register routes via HasRoutes.RegisterRoutes(Router) instead
    Config        []byte                 // your plugin's config section (JSON/YAML/whatever)
    Logger        *slog.Logger           // structured logger
    TenantID      string                 // the tenant this call is scoped to
    Done          <-chan struct{}        // closes on shutdown
    Dialect       Dialect                // which database this deployment runs, for dialect-specific SQL
    EventsLost    func(pluginName, reason string, n int64) // report events your plugin gave up on; nil means nobody is counting
    CountOperation func(pluginName, tenantID, operation string, n int64) // report an operation an operator wants counted; nil means nobody is counting
    HTTPTransport EgressTransport        // the egress-guarded RoundTripper -- every outbound HTTP request must go through this
    GuardedWriteLockColocated bool       // the plugin's DB is the database holding admin.tenants (proved by database identity); false, the zero value, means a guarded write answers 501
    AcquireScheduleCoverage func(ctx context.Context) ScheduleCoverage // the host's schedule-coverage gate for one request; nil, the zero value, never marks a listing
}
```

**Marking a schedule listing.** `AcquireScheduleCoverage` is for the scheduler's `GET /schedules` and for a plugin
that serves a schedule listing of its own. The host sets it only from its fleet-wide coverage gate, so a nil field,
which is what an embedding, cleattest and a unit test see, never sends `plugin.SchedulesGuardedHeader`
(`X-Cleat-Schedules-Guarded`). Do not derive the header from the dialect or a flag. The three pieces are exported
in-package API for in-tree plugins (this package carries no stability promise to third parties, see `plugin.go`):

- `plugin.ScheduleCoverage`: `Eligible() bool`, `Recheck(ctx) bool`, `Release(ctx)`.
- `plugin.AcquireScheduleListingCoverage(ctx, wired, env.AcquireScheduleCoverage)` returns what a listing holds. It
  calls the field only when `wired` (the route's own co-location verdict, `GuardedWriteLockColocated`) is true.
- `cov.MarkIfCovered(ctx, w.Header())` sets the header only when the coverage was eligible at the acquire and still
  holds at the recheck; `cov.Release(ctx)` ends it. The order is acquire, read, mark, write the status, release; mark
  only a complete `200`.

> Corrected 2026-09-30: this previously showed `DB *sql.DB` and
> `Mux *http.ServeMux`, and said "Use `env.DB` for `database/sql` queries" --
> `PluginDB` is not `*sql.DB`, so that sentence told a plugin author to treat
> one as the other. It also omitted `TenantID`, `Dialect`, `EventsLost` and
> `HTTPTransport` entirely; the first two are how a multi-tenant plugin knows
> who it is serving and what SQL it may write, and `HTTPTransport` is not
> optional -- a plugin that reaches the network by any other means bypasses
> the egress guard. See cleat#2711.
>
> Corrected again 2026-10-09: `Mux` was `ServeMux` (a `*http.ServeMux` alias),
> which let a plugin call `env.Mux.Handle(...)` to register a route directly
> on the host's real mux from `Init`, bypassing the body-size limit every
> route registered through `RegisterRoutes(Router)` gets. `Mux` is now
> `Dispatcher` -- `ServeHTTP` only, for a plugin's own tests to dispatch an
> already-registered request -- and registering routes is `RegisterRoutes`'s
> job, same as before. Breaking change, pre-authorized; see cleat#2279 item 3.

**Counting something an operator should see.** A counter kept in a field of your plugin has no
reader: nothing scrapes it. Report it through `env.CountOperation(pluginName, tenantID, operation, n)`
instead, once per occurrence, and the worker exposes it as
`cleat_plugin_operations_total{plugin,tenant_id,operation}`. `operation` is a short fixed word, never
error text or anything unbounded, because the series count is tenants times your operations;
`tenantID` is the tenant the operation was for (`""` if it has none), so tenants never share a series.
`CountOperation` is nil under cleattest, the embedded runner and your own unit tests: check it, as
`EventsLost` asks. event-triggers reports `event_retry_dispatched`, `event_dead_lettered` and
`awaiter_reconciled` this way (cleat#3874).

No wrappers, no abstractions for `DB`: it is a narrower interface
(`Begin`/`Exec`/`Query`/`QueryRow`/`Ping`) scoped to your plugin's declared
`DatabaseAccess` level, not a `database/sql` handle.
Use `env.Mux` to register `http.HandlerFunc`s.

## Optional Interfaces

### HasMigrations — database tables

```go
func (p *Plugin) Migrations() []plugin.Migration {
    return []plugin.Migration{{
        Version: 1,
        Up: `CREATE TABLE IF NOT EXISTS my_table (
            tenant_id UUID NOT NULL,  -- ALWAYS include tenant_id
            -- your columns
            PRIMARY KEY (tenant_id, ...)
        );`,
        Down: `DROP TABLE IF EXISTS my_table;`,
    }}
}
```

Rules:
- Every table MUST have `tenant_id UUID NOT NULL` as the first column
- Use `IF NOT EXISTS` / `IF EXISTS` for idempotency
- Migrations run in a transaction per version
- Tracked in `plugin_migrations` table — never runs twice

### HasRoutes — HTTP endpoints

```go
func (p *Plugin) RegisterRoutes(mux plugin.Router) error {
    mux.HandleFunc("GET /my-plugin/things", p.handleList)
    mux.HandleFunc("PUT /my-plugin/things/{id}", p.handlePut)
    return nil
}

func (p *Plugin) handleList(w http.ResponseWriter, r *http.Request) {
    // Extract tenant from auth middleware
    tid, ok := auth.TenantIDFromContext(r.Context())
    if !ok {
        http.Error(w, `{"error":"authentication required"}`, http.StatusUnauthorized)
        return
    }
    // Query with tenant_id
    rows, _ := p.db.QueryContext(r.Context(), 
        `SELECT ... FROM my_table WHERE tenant_id = $1`, tid)
    // ...
}
```

Rules:
- Prefix routes with your plugin name: `/my-plugin/...`
- Extract tenant from `auth.TenantIDFromContext(r.Context())` — NOT from URL params
- Always filter queries by `tenant_id`

### HasHostFunctions — workflow-callable functions

```go
func (p *Plugin) RegisterHostFunctions(scope plugin.FuncRegistry) error {
    scope.Register(plugin.FuncOptions{Name: "do_thing"}, p.doThing)
    scope.Register(plugin.FuncOptions{
        Name:              "read_thing",
        Idempotent:        true, // calling again has no additional effect
        SameValueOnReplay: true, // ...and returns what the first call returned
    }, p.readThing)
    return nil
}

// PluginFunc signature: (ctx, inputJSON) -> (outputJSON, error)
func (p *Plugin) doThing(ctx context.Context, inputJSON string) (string, error) {
    // Access tenant + workflow from context
    cc := plugin.CallContextFromContext(ctx)
    if cc == nil {
        return "", fmt.Errorf("no call context")
    }
    
    // Parse input
    var input MyInput
    json.Unmarshal([]byte(inputJSON), &input)
    
    // Do work — write to DB, call external APIs, etc.
    _, err := p.db.ExecContext(ctx, 
        `INSERT INTO my_table (tenant_id, ...) VALUES ($1, ...)`, cc.TenantID)
    
    // Return JSON output
    output, _ := json.Marshal(MyOutput{...})
    return string(output), err
}
```

Rules:
- `CallContext` gives you `TenantID` and `WorkflowID` — the engine injects it
- **By default, replay returns the recorded output. Leave it that way unless you
  can defend both properties** (cleat#1318):
  - `Idempotent` — calling again has no additional effect.
  - `SameValueOnReplay` — calling again returns what the first call returned.

  The engine re-invokes during replay only when **both** are set. "Read-only" is
  the answer to the first question and not the second: a read of anything
  mutable — a feature flag, an index, a provider's catalogue — can hand the
  workflow a value it never branched on. Being side-effect-free is not enough.
- Output MUST be valid JSON — the WASM boundary expects it
- Keep output small for non-idempotent functions (it's stored in event_history)
- Return errors as `(string, error)` — the engine records the error in history
- **If a field only makes sense as a credential, declare it with
  `SecretOnlyFields`** (cleat#2043):

  ```go
  scope.Register(plugin.FuncOptions{
      Name:             "chat",
      SecretOnlyFields: []string{"api_key"},
  }, p.chat)
  ```

  `${secret:NAME}` substitution only ever *resolves* a reference — nothing
  stops a caller writing the literal credential directly, and without this a
  literal reaches your function (and `event_history`) in plain text exactly
  as typed. `SecretOnlyFields` names top-level JSON field names (the wire
  tag, e.g. `"api_key"`, not the Go struct field `APIKey`) whose raw value
  the engine requires to be **exactly** one `${secret:NAME}` reference before
  your function is ever called. A literal, a duplicate of the field — exact
  (`api_key` twice) or case-variant (`api_key` and `API_KEY` together) —
  refused as an ambiguity rather than resolved one way or the other, or
  input that isn't a JSON object at all (malformed JSON, or valid JSON that
  is an array, a string, or a top-level `null`) is refused before dispatch,
  and the recorded `event_history` row has the field redacted rather than
  holding the offending value.

  **Top-level fields only — there is no dot-path support**, so a credential
  nested inside a sub-object is not covered; keep secret fields at the top
  level of your input schema.

  **Do not combine this with `Idempotent: true, SameValueOnReplay: true`
  together** — registration refuses the combination outright. A call this
  check refuses stays refused in history forever; re-invoking it live on
  replay (which is what that policy pair licenses) would either repeat the
  refusal for no reason or, for history recorded before your function
  declared this field, risk sending a credential your workflow already
  proved is a literal to a live call a second time.

### HasMiddleware — request wrapping

```go
func (p *Plugin) Middleware(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        // Before: check rate limit, audit, etc.
        next.ServeHTTP(w, r)
        // After: record metrics
    })
}
```

Middleware is composed in registration order. Use for rate limiting, audit
logging, auth checking — anything that wraps every request.

### HasBackground — background work

```go
func (p *Plugin) Run(ctx context.Context) error {
    ticker := time.NewTicker(1 * time.Hour)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return nil  // clean shutdown
        case <-ticker.C:
            p.doPeriodicWork(ctx)
        }
    }
}
```

Rules:
- Respect `ctx.Done()` — return nil for clean shutdown
- Log errors, don't return them (they kill the goroutine)
- Don't panic — the worker recovers but disables your plugin

### HasHealth — health reporting

```go
func (p *Plugin) Health() error {
    if err := p.db.Ping(); err != nil {
        return fmt.Errorf("database unreachable: %w", err)
    }
    return nil
}
```

Return nil if healthy, error if not. The worker calls it every 10 seconds, off the request path, and never for a plugin whose `Init` failed, so it may run a query but must return within a few seconds (a call that does not answer in 5s keeps the last answer). An error shows as the reason code `plugin_unhealthy` (200, `degraded`) on `/livez`, `/readyz` and `/healthz`, and with its message on the authenticated `GET /api/admin/health`. It never makes the worker not ready: a degraded plugin is reported, not fatal.

### Stoppable — cleanup

```go
func (p *Plugin) Stop(ctx context.Context) error {
    return p.client.Close()  // drain connections
}
```

Called during graceful shutdown, **after** the worker has finished draining in-flight runs — so
your `Stop` can assume nothing is still executing against your plugin.

The `ctx` you receive is **not** the worker's cancelled shutdown context. It is a live context with
a deadline: one budget is shared across every plugin being stopped (5 seconds as of cleat#2147,
which wired this call up), and the first plugin to overrun it leaves the rest with an already-expired
context. Do not treat a cancelled `ctx` as "the worker is gone and I should bail" — check it, do the
cleanup you can within it, and return. A `Stop` that ignores `ctx` entirely cannot be bounded by the
worker, and will be counted as failed with `deadline_exceeded=true` in the worker log.

A panic or an error from `Stop` does not stop the other plugins from being stopped, and does not
prevent the worker from exiting: this runs on a path that is already shutting down, and refusing to
exit is worse than a failed cleanup.

Not called if the process is killed (`SIGKILL`, OOM), and **not called for a plugin whose `Init`
failed** — the same rule `HasHealth` follows. If your `Init` returns an error it owns the cleanup of
whatever it opened, because the worker cannot see what state it left you in.

## Patterns Learned from the Blobstore Plugin

### 1. Logical deletion for shared data

When data might be accessed by in-flight workflows, delete logically:

```sql
UPDATE blob_index SET deleted_at = now() WHERE key = $1;
```

Physical cleanup happens in background after all workflows release their refs:

```sql
DELETE FROM blob_content WHERE sha256 IN (
    SELECT c.sha256 FROM blob_content c
    WHERE c.ref_count <= 0
    AND NOT EXISTS (SELECT 1 FROM workflow_blob_refs r WHERE r.sha256 = c.sha256)
    AND NOT EXISTS (SELECT 1 FROM blob_index i WHERE i.sha256 = c.sha256 AND i.deleted_at IS NULL)
);
```

### 2. Content-addressing for deduplication

Use SHA-256 to identify content. Multiple keys can share the same bytes.
Track references:

```sql
INSERT INTO blob_content (sha256, size, ref_count) VALUES ($1, $2, 1)
ON CONFLICT (sha256) DO UPDATE SET ref_count = blob_content.ref_count + 1;
```

### 3. Pluggable backends via Go interfaces

Define a `Backend` interface for pluggable implementations:

```go
type Backend interface {
    Put(ctx context.Context, sha256 string, data []byte, contentType string) error
    Get(ctx context.Context, sha256 string) ([]byte, error)
    Delete(ctx context.Context, sha256 string) error
}
```

Select backend in `Init()` based on config. Memory for dev, S3 for production.

### 4. Config in env.Config, not env vars

Parse your config from `env.Config`:

```go
type Config struct {
    Backend string `json:"backend"`
    Bucket  string `json:"bucket"`
}

func (p *Plugin) Init(ctx context.Context, env *plugin.Environment) error {
    if len(env.Config) > 0 {
        json.Unmarshal(env.Config, &p.config)
    }
    // Apply defaults
    if p.config.Backend == "" {
        p.config.Backend = "memory"
    }
    return nil
}
```

### 5. Clean up stale references

If you track workflow references, clean up stale ones periodically:

```go
func (p *Plugin) cleanupStaleRefs(ctx context.Context) error {
    _, err := p.db.ExecContext(ctx, `
        DELETE FROM workflow_blob_refs 
        WHERE workflow_id NOT IN (
            SELECT id FROM workflow_instances WHERE status IN ('ready', 'running')
        )
    `)
    return err
}
```

## What NOT to Do

- **Don't import `internal/host` from a plugin** — causes import cycles. All
  host interaction is through `plugin.Environment` and `plugin.FuncRegistry`.
- **Don't register routes without a plugin prefix** — `/my-plugin/...` not `/...`.
- **Don't hardcode tenant IDs** — read them from context.
- **Don't use `plugin.TenantFromContext` in HTTP handlers** — use
  `auth.TenantIDFromContext` (auth middleware sets a different context key).
- **Don't allocate resources in the constructor** — the constructor is called
  during `Discover()` before `RunMigrations()`. Allocate in `Init()`.
- **Don't store large outputs from host functions** — they're stored in
  event_history. Note that the flags do **not** help here: every plugin call's
  output is recorded on the original run whatever its replay policy, so setting
  `Idempotent` / `SameValueOnReplay` to avoid storage does not work and trades a
  correctness property for nothing. Return a reference and fetch the data.
- **Don't return errors from background `Run()`** — the goroutine exits and
  your plugin is disabled. Log and continue.

## Testing Your Plugin

```go
// plugins/my-plugin/my_plugin_test.go
package myplugin

import (
    "context"
    "testing"
    "github.com/cleat-team/cleat/plugin"
)

func TestInfo(t *testing.T) {
    p := &Plugin{}
    info := p.Info()
    if info.Name != "my-plugin" {
        t.Errorf("expected name 'my-plugin', got %q", info.Name)
    }
}

func TestInit(t *testing.T) {
    p := &Plugin{}
    env := &plugin.Environment{Logger: nil}
    if err := p.Init(context.Background(), env); err != nil {
        t.Fatalf("Init failed: %v", err)
    }
}
```

For integration tests that need a database, use a test helper that creates
tables, runs the plugin's migrations, and verifies endpoint behavior.

## Importing Your Plugin

To activate a plugin, import it in the worker binary:

```go
// cmd/cleat-worker/main.go
import (
    _ "github.com/cleat-team/cleat/plugins/blobstore"
    _ "github.com/cleat-team/cleat/plugins/my-plugin"
)
```

Or build a custom worker with only the plugins you need. To remove a plugin,
remove the import and rebuild. The plugin's tables remain in the database
(safe — they won't be queried without the plugin importing them).
