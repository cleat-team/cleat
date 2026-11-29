# Plugin System

Cleat's plugin system extends the worker daemon with custom functionality.
Plugins are Go packages compiled into the worker binary, registered via
`init()`, and discovered at startup.

## Design Principle

Plugins receive raw access to infrastructure, not abstractions over it. The
`Environment` struct uses standard library types where it can (`*slog.Logger`)
and purpose-built interfaces where raw access would be unsafe (`PluginDB`
instead of `*sql.DB`; `Dispatcher`, not `*http.ServeMux`, for `Mux` -- see
below) so plugin authors don't need to learn a new API for the parts that are
safe to hand over directly.

## Plugin Interface

### Required Interface

Every plugin must implement `plugin.Plugin`:

```go
type Plugin interface {
    Info() PluginInfo
    Init(ctx context.Context, env *Environment) error
}
```

### PluginInfo

```go
type PluginInfo struct {
    Name        string   `json:"name"`
    Version     string   `json:"version"`
    Description string   `json:"description"`
    Author      string   `json:"author,omitempty"`
    Requires    []string `json:"requires,omitempty"`
}
```

The `Requires` field declares dependencies on other plugins. The loader sorts
plugins topologically using Kahn's algorithm before initialization.

### Environment

This section is illustrative, not the current struct -- see
[`plugin.Environment`](../../plugin/plugin.go) for the real, current field
list (`DB` is `PluginDB`, not `*sql.DB`; `TenantID` is `string`; there is no
`StartWorkflow`/`SignalWorkflow` closure pair on it today), and
[plugin-developer-guide.md](../contributor/plugins/plugin-developer-guide.md)
for a maintained, guarded example. `Mux` in particular is `Dispatcher`
(`ServeHTTP` only), not `*http.ServeMux` -- a plugin registers routes through
`HasRoutes.RegisterRoutes(Router)`, never by calling `Handle`/`HandleFunc` on
`env.Mux` directly, which would bypass the host's request-body-size limit
(cleat#2279 item 3).

- `StartWorkflow` -- starts a new workflow instance using the latest deployed
  version.
- `SignalWorkflow` -- delivers a signal to a running workflow instance.
- `Config` -- plugin-specific JSON configuration, loaded from
  `--plugin-config` flag.

## Optional Interfaces

Plugins can implement additional interfaces for extended functionality:

| Interface | Method(s) | Purpose |
|-----------|-----------|---------|
| `Stoppable` | `Stop(ctx)` | Cleanup on worker shutdown |
| `HasMigrations` | `Migrations()` | Plugin-specific database tables |
| `HasRoutes` | `RegisterRoutes(mux)` | HTTP endpoints on the worker's root mux (one namespace shared with the core API) |
| `HasMiddleware` | `Middleware(next)` | Wrap the HTTP handler chain |
| `HasBackground` | `Run(ctx)` | Long-running background goroutine |
| `HasHostFunctions` | `RegisterHostFunctions(registry)` | Functions callable from workflows |
| `HasHealth` | `Health()` | Health check endpoint |

### Plugin Lifecycle

```
Worker Startup
     |
     v
1. Register (via init() -- compile time)
     |
     v
2. Discover -- instantiate all registered plugins, sort by dependency
     |
     v
3. RunMigrations -- apply each plugin's database migrations in order
     |
     v
4. InitAll -- call Init() on each plugin, marking unhealthy on failure
     |
     v
5. RegisterRoutes -- call RegisterRoutes() for HasRoutes plugins
     |
     v
6. RegisterHostFunctions -- call RegisterHostFunctions() for HasHostFunctions plugins
     |
     v
7. Run() -- start background goroutines for HasBackground plugins
     |
     v
Worker Running
     |
     v
8. Stop() -- after in-flight runs drain, call Stop() for Stoppable plugins, bounded
```

## Registration and Discovery

### Registration

Plugins register themselves at compile time via `init()`:

```go
func init() {
    plugin.Register(plugin.PluginInfo{
        Name:        "llm",
        Version:     "0.1.0",
        Description: "LLM inference plugin for cleat workflows",
        Author:      "Cleat Authors",
    }, func() plugin.Plugin {
        return &LLMPlugin{}
    })
}
```

The worker imports the plugins in `main.go`:

```go
import (
    _ "github.com/cleat-team/cleat/plugins/llm"
    _ "github.com/cleat-team/cleat/plugins/pgvector"
)
```

### Discovery

`plugin.Discover()` instantiates all registered plugin constructors in
dependency order (topological sort via Kahn's algorithm). Circular dependencies
are detected and reported as errors.

`plugin.LoadAll()` is a convenience that calls `Discover()` followed by
`RunMigrations()` and `InitAll()`.

### Dependency Ordering

Plugins declare dependencies via `PluginInfo.Requires`:

```go
plugin.PluginInfo{
    Name:     "pgvector",
    Requires: []string{"llm"},  // pgvector depends on llm
}
```

The loader ensures:
1. All dependencies exist (error if missing).
2. No circular dependencies exist (error if detected).
3. Plugins are initialized after their dependencies.

## Host Functions

### HasHostFunctions Interface

Plugins implementing `HasHostFunctions` can register functions callable from
workflow code. These functions are automatically recorded in the event history
and replayed deterministically -- plugin authors do not need to handle replay.

```go
type HasHostFunctions interface {
    Plugin
    RegisterHostFunctions(scope FuncRegistry) error
}
```

### Registration

```go
func (p *LLMPlugin) RegisterHostFunctions(scope plugin.FuncRegistry) error {
    return scope.Register(plugin.FuncOptions{
        Name:       "complete",
        Idempotent: false, // LLM calls are not idempotent
    }, p.handleComplete)
}

func (p *LLMPlugin) handleComplete(ctx context.Context, inputJSON string) (string, error) {
    var req CompleteRequest
    json.Unmarshal([]byte(inputJSON), &req)
    // ... make LLM API call ...
    return json.Marshal(resp), nil
}
```

### Streaming Host Functions

Plugins can also register streaming functions:

```go
type PluginStreamFunc func(ctx context.Context, inputJSON string) (<-chan StreamEvent, error)

type StreamEvent struct {
    Index   int    `json:"i"`
    Content string `json:"c"`
    Finish  bool   `json:"f"`
}
```

Streaming functions return chunks progressively. Each chunk is recorded in the
event history, enabling deterministic replay of streaming data.

### How Host Functions Relate to DurableCall

When a workflow calls `h.PluginCall("llm", "complete", inputJSON)`, the engine:

1. Looks up the function in the plugin registry (scoped by plugin name).
2. Records the call in event history (request).
3. Executes the plugin function.
4. Records the result in event history (response, or error).
5. On replay, returns the cached response from event history without
   re-executing the plugin function.

This is the same checkpoint/replay model used for `DurableCall`. The difference
is that plugin functions are compiled into the worker binary rather than being
external HTTP/gRPC services.

### Replay: when a function is called again

By default, replay returns the output recorded on the original call. The engine
re-invokes a function live **only** when its registration sets *both*
properties:

```go
plugin.FuncOptions{
    Name:              "get",
    Idempotent:        true, // calling again has no additional effect
    SameValueOnReplay: true, // calling again returns what the first call returned
}
```

**Both, because they answer different questions** (cleat#1318). `Idempotent`
asks *"is re-running safe?"*; replay asks *"should this run at all?"*. A single
flag carried both until seven functions were registered against the weaker
reading — including reads of state an operator can change between the original
run and the replay, which is exactly the divergence replay exists to prevent.

`SameValueOnReplay` is a claim about the **world**, not about the function. A
perfectly deterministic function fails it if its inputs can change in between: a
feature flag exists in order to be toggled, a vector index can be inserted into,
a provider's model list moves. It is not purity and not determinism — the
question is agreement with history.

**Re-invoking saves nothing.** Every plugin call's output is recorded on the
original run, so the recorded value is always available; re-invocation only
risks returning something else. Set both properties when a function genuinely
qualifies, not to avoid storage.

Neither property is persisted in `event_history`, so replay consults the
**current** registry. Changing a registration changes the replay semantics of
runs recorded before the change.

## Plugin HTTP Routes

Plugins implementing `HasRoutes` can add HTTP endpoints to the worker's
HTTP server:

```go
func (p *WebhookPlugin) RegisterRoutes(mux plugin.Router) error {
    mux.HandleFunc("POST /myplugin/receive", p.handleWebhook)
    return nil
}
```

Routes are mounted on the worker's root mux, the same namespace as the core API
and every other plugin; see [Plugin HTTP
routes](../how-to/use-plugins.md#plugin-http-routes). A pattern that conflicts
with another plugin's or a core route makes `http.ServeMux` panic at
registration, and the worker does not start. `plugin.MaxBody(n, h)` only
tightens a route's request-body limit, to `min(n, --plugin-max-body-size)`;
`plugin.MaxBodyFromConfig(n, knob, h)` sets a ceiling from the plugin's own
config, and is refused on an auth-exempt route.

Plugin routes are registered before the built-in API routes. The middleware
chain (from `HasMiddleware` plugins) wraps all handlers.

## Plugin Database Migrations

Plugins implementing `HasMigrations` can create their own database tables:

```go
func (p *EventSubPlugin) Migrations() []plugin.Migration {
    return []plugin.Migration{
        {
            Version: 1,
            Up: `CREATE TABLE IF NOT EXISTS event_subscriptions (
                id TEXT PRIMARY KEY,
                workflow_name TEXT NOT NULL,
                event_type TEXT NOT NULL,
                callback_url TEXT NOT NULL
            )`,
            Down: `DROP TABLE IF EXISTS event_subscriptions`,
        },
    }
}
```

Migrations are applied during `plugin.RunMigrations()`, in dependency order.

## Built-in Plugins

The project includes these built-in plugins:

| Plugin | Package | Description |
|--------|---------|-------------|
| LLM | `plugins/llm` | LLM inference host functions for AI agent workflows |
| pgvector | `plugins/pgvector` | Vector store operations via pgvector PostgreSQL extension |

## Calling Plugins from Workflows

From the Go SDK, plugins are called via `HostCalls`:

```go
// Synchronous call
response, err := h.PluginCall("llm", "complete", requestJSON)

// Streaming call
chunk, err := h.PluginCallStreaming("llm", "complete_stream", requestJSON)
```

The plugin name and function name are scoped -- `PluginCall("llm", "complete", ...)`
calls the `complete` function registered by the `llm` plugin.
