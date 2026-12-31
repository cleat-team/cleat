# cleat SDK API Reference

## Installing an SDK

Four language SDKs are covered here; **only Python is published to a package registry**
for 0.3.0 (PyPI, `cleat-sdk`). Go is fetched with `go get`. The other two --
Rust and Java -- are not published anywhere and are installed
from git at the release tag. Full instructions, with commands verified
outside a cleat checkout, live in each SDK's own README:

| Language | Install | Details |
|---|---|---|
| Go | `go install github.com/cleat-team/cleat/cmd/cleat@latest` | this page, below |
| Python | `pip install cleat-sdk` | [`python-sdk/README.md`](../../python-sdk/README.md#installation) |
| Rust | `git`+`tag` in `Cargo.toml` | [`crates/cleat-sdk/README.md`](../../crates/cleat-sdk/README.md#installation) |
| Java | git-cloned Gradle subproject (source-only) | [`crates/cleat-java/README.md`](../../crates/cleat-java/README.md#installation) |

The rest of this page documents the Go SDK's `HostCalls` interface and its
generated plugin clients (`cleat/pluginclients`, below), plus the Python, Rust and
Java storage wrappers under Plugin Clients. (READ: `python-sdk/cleat_sdk/plugins.py:1202-1310`;
`crates/cleat-sdk/src/plugins.rs:519-616`;
`crates/cleat-java/src/main/java/cleat/Plugins.java:1511-1687`.)

### Building against a checkout or a release branch

`cleat init` runs `go mod tidy`, which resolves the **latest released**
`github.com/cleat-team/cleat/cleat` from the module proxy, not the tree the CLI was built from
(`tidyScaffold` in `cmd/cleat/init.go`). To build a project against a checkout instead, for
example a release candidate:

- **A project outside the checkout.** Add two `replace` lines to the project's `go.mod`, with
  the path of your checkout, and build as usual:

  ```
  replace github.com/cleat-team/cleat/cleat => /path/to/cleat/cleat
  replace github.com/cleat-team/cleat => /path/to/cleat
  ```

  The second line is there because `cleat/go.mod` requires the engine module
  (`github.com/cleat-team/cleat`) at a release version and resolves it with its own
  `replace ../`; Go ignores a `replace` inside a dependency, so the project has to say it too.
  On a branch whose `cleat/go.mod` names an engine version that is not tagged yet, the build
  fails with `unknown revision` without it (`wasm/build.go`, the comment above
  `modContent`). `cleat build` copies the project's `replace` lines into its build directory
  (`propagateReplaces`). Measured 2026-11-29 on `develop` with the released `v0.6.0` already
  in the `require` line `cleat init` wrote: `go mod tidy` left that line alone, `cleat build`
  succeeded, and `go list -m github.com/cleat-team/cleat/cleat` printed `v0.6.0 => /path/to/cleat/cleat`.
  Keep the `go list -m` check: it shows whether the checkout is the one in use.
- **A project inside the checkout.** `cleat build` finds the checkout's `cleat/` itself
  (`sdkReplaceDir` in `wasm/build.go`), so the project needs no `replace`. The checkout's
  `go.work` does not list your project directory, so run with `GOWORK=off`; measured
  2026-11-29, without it `cleat build` fails with `main module (github.com/cleat-team/cleat)
  does not contain package`, and with it the build succeeds.

The cost of the SDK module: `cleat/go.mod` requires the engine module, so a project's
`go.sum` lists the engine's dependencies as well (read from `cleat/go.mod`).

---

Package `cleat` defines the durable SDK -- the only import a workflow author
needs. All external interactions go through the `HostCalls` interface, which
enables deterministic replay.

    import "github.com/cleat-team/cleat/cleat"

Workflow entry points receive `h cleat.HostCalls` as their first parameter.
Helper functions in the durable closure receive it through the transformer's
auto-threading pass.

```go
func PlaceOrder(h cleat.HostCalls, userID string, cart []CartItem) (string, error) {
    result, err := h.DurableCall("inventory", "CheckAvailability", userID)
    // ...
}
```

---

## HostCalls Interface

`HostCalls` is composed from capability-grouped sub-interfaces:

- `Caller` -- durable service calls, plugins, HTTP, side effects
- `Timer` -- deterministic time and sleep
- `Signaler` -- signal communication between workflows
- `Lifecycle` -- versioning, child workflows, cancellation, logging, defer
- `Promises` -- durable promise operations
- `StateManager` -- `SetQueryState`, for state a caller can read via the REST API
- `UpdateHandlers` -- workflow update-handler registration
- `CronScheduler` -- durable cron schedule operations
- `Scoper` -- virtual object instance scoping
- `UUIDGenerator` -- deterministic UUID generation
- `Locker` -- distributed concurrency lock operations
- `RandomSource` -- deterministic random number generation

---

## Caller -- Durable RPC

```go
DurableCall(service, operation, requestJSON string) (responseJSON string, err error)
```

Makes or replays a durable API call. On first execution, invokes the external
service and records the result. On replay, returns the cached result without
re-executing.

```go
items, _ := h.DurableCall("inventory", "CheckAvailability", `{"sku":"abc"}`)
```

---

```go
DurableCallTyped(service, operation string, request, result interface{}) error
```

Marshals `request` to JSON, makes a durable API call, and unmarshals the
response into `result`. Eliminates manual JSON handling.

```go
var items []Item
h.DurableCallTyped("inventory", "CheckAvailability", req, &items)
```

---

```go
DurableCallWithOptions(opts CallOptions, service, operation, requestJSON string) (string, error)
```

Makes a durable API call with call-level options such as retry policy.

```go
opts := cleat.CallOptions{Retry: &cleat.RetryPolicy{MaxAttempts: 5}}
result, err := h.DurableCallWithOptions(opts, "payments", "Charge", body)
```

---

```go
DurableCallWithHeartbeat(service, operation, requestJSON string,
    heartbeatInterval time.Duration) (string, error)
```

Long-running durable call. The host heartbeats the claim every
`heartbeatInterval` so a call that outlives the ordinary lease is not reaped as
a stale instance.

Took an `onProgress func(progressJSON string)` until cleat#854. It was removed
rather than fixed: the guest is suspended inside the `cleat_call_heartbeat`
import for the whole call, so there is no moment at which the host could run
guest code. The ABI has never carried a progress channel — see `cleat.wit`,
where `durable-call-heartbeat` takes only the four values above.

---

```go
DurableCallJSON(service, operation, requestJSON string, result interface{}) error
DurableCallJSONWithOptions(opts CallOptions, service, operation, requestJSON string, result interface{}) error
DurableCallTypedWithOptions(opts CallOptions, service, operation string, request, result interface{}) error
DurableCallTypedWithHeartbeat(service, operation string, request, result interface{},
    heartbeatInterval time.Duration) error
```

Variants combining typed, JSON, options, and heartbeat features.

---

**Calling a declared service.** A service the operator declares on the worker is called through this same API --
`DurableCall` and its variants -- with the declared name as `service`; there is no separate call for it. The name
resolves through the worker's declaration: an entry in the [`--services-file`](worker-config.md#--services-file) or in
the legacy `--service-endpoints` flag. The workflow names the service and the operation and never supplies an
address. The worker POSTs the request to `{url}/call/{service}/{operation}`, or, when the entry declares a
`path_template`, to `{url}` followed by that template with `{operation}` filled in. The result and the error come back
as described above, whichever way the service was declared.

- **What the file declares.** The address and a `grants` mode. Optionally: a path template with an `operations`
  allowlist, whether the host may be on a loopback or private address, a CA bundle, a timeout, a response-size cap, an
  operator credential header and a `secrets` allowlist. The schema is in
  [`worker-config.md`](worker-config.md#--services-file).
- **Who may call it.** `"grants": "required"` is default-deny: only a tenant the operator has granted the service
  (`cleatctl service-grant add`) may call it. `"grants": "open"`, and every `--service-endpoints` entry, may be called
  by any tenant on the worker. A revoke reaches every worker within one grant-cache TTL, 30 s by default. See
  [per-tenant service grants](../operations/egress-policy.md#per-tenant-service-grants).
- **What an operator sees.** At boot the worker logs one `service declarations` line. It carries each service's name
  with its `grants` mode, and a `hash` of the whole declaration set. Every worker serving a tenant must carry identical
  declarations, so compare the hash. The exception is a rolling restart across releases: old and new workers then report
  different hashes for the same configuration (see "The hash changes on upgrade" in
  [`worker-config.md`](worker-config.md#--services-file)).
- **What a refusal looks like.** For a `"grants": "required"` service, a call from a tenant that is not granted it
  fails with `tenant is not granted service "<name>"`, and a call with no tenant is refused with its own message. A
  call to an operation outside the entry's `operations` list, or a request that references a `${secret:NAME}` its
  `secrets` list does not name, is refused too, each with its own message naming the service. Every one of these is
  raised before any request is sent, and the worker classifies it as permanent: the host retry loop stops on it. A
  failure to read the grant table is transient instead. The failure is recorded in the run's history as the call's
  outcome, and a replay returns it without calling again. The grant refusals are in the permanent list under E005 in
  [`error-codes.md`](error-codes.md); the `operations` and `secrets` refusals are described under those fields in
  [`worker-config.md`](worker-config.md#--services-file). A plain `DurableCall` currently reports the refusal to the
  workflow as `CallErrorUnavailable`, so `Retryable()` is true; match on the message, not the code, to detect it.
- **Retrying a refusal.** `DurableCallWithRetry` does not retry a permanent refusal, and neither does
  `DurableCallWithOptions` while its retry policy runs on the host. When the policy does not run on the host (the host
  refuses it as too long for the tenant's budget), `DurableCallWithOptions` runs it in the workflow instead, one
  `DurableCall` per attempt, up to `MaxAttempts` attempts in total, unless an entry of `NonRetryableErrors` matches the
  failure. That loop does retry a refusal.
- `DurableSend` and `ScheduleInvoke` name a service the same way. They are fire-and-forget: the send is recorded when
  it is issued, and its outcome, a refusal included, is neither returned to the workflow nor recorded.

---

```go
PluginCall(pluginName, functionName, inputJSON string) (string, error)
```

Invokes a named function on a registered plugin.

```go
result, _ := h.PluginCall("llm", "Generate", `{"prompt":"..."}`)
```

---

```go
PluginCallStreaming(pluginName, functionName, inputJSON string) (<-chan StreamEvent, error)
```

Calls a plugin function that returns a stream of events. Returns a channel
that receives `StreamEvent` chunks.

---

```go
DurableFetch(url, method string, headers map[string]string, body string) (responseJSON string, statusCode int, err error)
```

Makes an HTTP request as a durable operation. Delegates to
`DurableCall("http", "fetch", ...)`.

```go
resp, status, _ := h.DurableFetch("https://api.example.com/orders", "POST", nil, body)
```

---

```go
DurableFetchJSON(url, method string, headers map[string]string, body string, result interface{}) error
FetchGet(url string) (responseJSON string, statusCode int, err error)
FetchGetJSON(url string, result interface{}) error
```

Shorthand variants for HTTP fetch operations.

---

```go
DurableSend(service, operation, requestJSON string) error
```

Fire-and-forget one-way message to a service (not recorded as a blocking
operation).

---

```go
ScheduleInvoke(service, operation, requestJSON string, delayMs int64) error
```

Schedules a one-way message to be delivered after a delay.

---

```go
SideEffect(fn func() (string, error)) (string, error)
```

Executes a non-deterministic function on first execution, records its result
in event history, and returns the cached result on replay. On replay, `fn` is
NOT called.

```go
orderID, _ := h.SideEffect(func() (string, error) {
    return uuid.NewRandom().String(), nil
})
```

---

```go
SideEffectWrite(value string) (string, error)
```

Dispatches the side-effect write and nothing else: no lookup and no closure
(cleat#5169). The caller owns the lookup/replay pairing: Go has no public
lookup, so the choice is between this method and `SideEffect`. On replay the
host returns the **recorded** value whatever is passed, so use the return
value, never `value`. The argument is still evaluated on every replay; a
computation that must not run again belongs in `SideEffect`.

```go
held, _ := h.SideEffectWrite(orderRef) // orderRef is already deterministic
```

---

## Timer -- Durable Time

```go
DurableSleep(d time.Duration)
```

Suspends the workflow for the given duration. On replay, the sleep is
skipped and `Now()` reflects the time after the sleep completed.

```go
h.DurableSleep(5 * time.Second)
```

---

```go
Now() time.Time
```

Returns the deterministic current time. On first execution, returns wall-clock
timestamps. On replay, returns the recorded timestamps from the event history,
so the workflow sees the same time values every replay.

```go
deadline := h.Now().Add(30 * time.Second)
```

---

```go
DurableSleepMs(ms int64)
NowMs() int64
```

Millisecond variants. Prefer `DurableSleep(time.Duration)` and `Now()` for
readability.

---

## Signaler -- Signals

```go
AwaitSignals(signalNames []string, timeout time.Duration) SignalResult
```

Blocks until one of the named signals arrives or the timeout expires.

```go
result := h.AwaitSignals([]string{"payment_received", "cancelled"}, 1*time.Hour)
if result.TimedOut {
    // handle timeout
}
```

---

```go
DurableAwaitSignals(signalNames []string, timeoutMs int64) (signalName, payload string, timedOut bool, err error)
```

Low-level signal wait. Prefer `AwaitSignals`.

---

```go
SendSignalAndWait(targetRunID, signalName, payload string, timeout time.Duration) (response string, err error)
```

Sends a signal to another workflow and suspends until that workflow replies or
the timeout elapses.

The reply channel is a durable promise: `SendSignalAndWait` creates one, sends
its ID to the target under the reserved envelope key `cleat_reply_to`, and
awaits it. The receiver does not parse that envelope — `AwaitSignals` and
`PollSignals` strip it, so `SignalResult.Payload` is the payload as delivered
(see [What text a payload arrives as](../how-to/common-patterns.md#what-text-a-payload-arrives-as)), with the envelope removed, and `SignalResult.ReplyTo` carries the address to answer at.

Because the address is a promise ID, replying is resolving that promise, and a
reply to an address that matches nothing is an error rather than a silent
no-op. There is no host call behind this: it composes `CreatePromise`,
`SignalWorkflow` and `AwaitPromise`, each separately durable, so a crash
between the steps replays correctly.

Returns an error if nobody replies within `timeout`.

---

```go
ReplyToSignal(correlationID, response string) error
```

Answers a signal sent with `SendSignalAndWait`, waking the sender with
`response`. Pass `SignalResult.ReplyTo` as `correlationID` — it is the reply
promise's ID, so this resolves that promise.

`ReplyTo` is empty for a signal sent with `SignalWorkflow`, which is how a
receiver distinguishes a request that wants an answer from a one-way
notification; replying to an empty or unknown address returns an error rather
than reporting success.

```go
sig := h.AwaitSignals([]string{"approve"}, time.Hour)
if sig.ReplyTo != "" {
    h.ReplyToSignal(sig.ReplyTo, `{"approved":true}`)
}
```

---

```go
AwaitSignalsWithQuorum(signalNames []string, minCount int, maxRejections int, timeout time.Duration) ([]SignalResult, error)
```

Waits for at least `minCount` signals from the named set. When
`maxRejections >= 0`, signals with `"rejected":true` in their JSON payload
count toward the rejection limit.

---

```go
SignalWorkflow(targetRunID, signalName, payload string) error
```

Fire-and-forget signal to another workflow from within a workflow.

```go
h.SignalWorkflow("run-abc-123", "notify", `{"msg":"done"}`)
```

---

```go
PollSignal(signalName string) (payload string, found bool, err error)
```

Non-blocking signal check.

---

## Lifecycle -- Workflow Management

```go
ContinueAsNew(newInputJSON string) error
```

Restarts the workflow with fresh event history, passing the current state
as input.

```go
h.ContinueAsNew(`{"page":2}`)
```

---

```go
ChildWorkflow(name, inputJSON string) (runID string, err error)
```

Starts a child workflow that runs with its own event history.

```go
runID, _ := h.ChildWorkflow("send_notification", `{"to":"user@example.com"}`)
```

---

```go
ChildWorkflowWithOptions(name, inputJSON string, opts ChildWorkflowOptions) (runID string, err error)
```

Starts a child workflow with a pinned version or other options.

---

```go
AwaitChild(runID string) (resultJSON string, err error)
```

Waits for a child workflow to complete.

```go
result, _ := h.AwaitChild(runID)
```

---

```go
AwaitAllChildren(runIDs []string) ([]ChildResult, error)
```

Waits for all child workflows concurrently. Results match the input order.

---

```go
PollChild(runID string) (status string, result string, err error)
```

Checks a run's status without blocking. `status` is `running`, `completed` or
`failed`; `result` carries the run's result on `completed`.

**This is a separate, smaller vocabulary than `workflow_instances.status`**, not a partial
spelling of it — it is the polling contract, and the two do not map one-to-one. Everything settled
that is not a success reports `failed` here, with the *kind* of stop carried in the error text:

| the run's outcome | `PollChild` reports | note |
|---|---|---|
| still going | `running` | covers `ready` and `terminating` too |
| `done` | `completed` | `result` is set |
| `failed` | `failed` | `error` is the run's `error_msg` |
| `dead_lettered` | `failed` | same, plus dead-letter membership |
| `terminated` | `failed` | `error` is prefixed `[TERMINATED] ` |
| `cancelled` | `failed` | `error` is prefixed `[CANCELLED] ` |

The prefixes are how a polling parent distinguishes a stop a person imposed from a real failure
(`childOutcomeForSettledStatus`, `engine/status_vocabulary.go`). The call is replay-safe by
construction: it answers from the child's `completed_at` against the parent's durable clock, so it
returns the same value on every execution — see the note on `PollChild` in `engine/children.go`,
including the residual clock-skew window it documents rather than hides.

```go
status, result, _ := h.PollChild(runID)
```

**It is not restricted to your children, despite the name.** `PollChild` takes
**any run id in the calling workflow's tenant** and answers for it. Nothing
filters by parentage — not the guest call, not the ABI binding, and not the
store query, which is `WHERE id = ?` on all three dialects. A probe on
postgres, MySQL and SQL Server returned an unrelated workflow's full result
body (cleat#1120).

So the `child` in the name describes the common case, not a boundary. **The
boundary is the tenant**, which is where cleat draws every other isolation line;
run ids are UUIDs, so this is not an enumeration surface. If you want to observe
a run you did not spawn — the thing `retrieve_workflow(id)` does in DBOS — this
is the call, and you do not need to be its parent.

`AwaitChild` reads through the same store path and is unrestricted in the same
way, but it *blocks* until the run is terminal, so awaiting an unrelated
long-running workflow parks the caller.

**An unknown run id reports `running`, not an error.** A row that does not exist
and a row that has not finished are indistinguishable here: the lookup returns
an empty outcome with no error, and anything not complete is reported `running`.
Do not treat `running` as proof a run exists, and do not poll a mistyped id
expecting a failure -- it will report `running` forever.

---

```go
ChildWorkflowTyped(name string, request interface{}) (runID string, err error)
AwaitChildTyped(runID string, result interface{}) error
```

Typed variants that marshal/unmarshal request and result automatically.

---

```go
RunDetached(name, inputJSON string) error
```

Starts `name` fire-and-forget: it does not become a child of this workflow and
this workflow does not wait for it. Matches `cleat_run_detached` and the same
call in the Rust, Java and Python SDKs.

Took a closure until it was changed: `RunDetached(fn func(h HostCalls) error)`.
A closure cannot cross the WASM ABI, so that form worked only under `localdev`
and `cleattest`, which populate the field in-process, and silently did nothing
in every compiled workflow.

---

```go
StartDetached(name, inputJSON string) (runID string, err error)
```

The same work as `RunDetached`, returning the run id of the workflow it started
so the caller has a handle to it — to poll it, signal it, or record it
somewhere durable. `RunDetached` computes the same id and discards it.

Bound in Go, Rust (`start_detached`) and Java (`startDetached`).
**Not in Python**: the component path needs a
WIT function returning `result<string, call-failure>` and a dispatcher to match,
because an out-pointer addresses the guest's linear memory and component
dispatch writes into a host buffer. Tracked in
`sdkUnreachedBaseline` in `tests/plugin-harness/sdk_import_names_test.go`.

`cleat_run_detached` is unchanged and both calls stay registered. A host call's
arity is part of its import type, so widening the existing one would stop every
already-deployed binary instantiating — see ABI.md §2.24a.

---

```go
WorkflowID() string
RunID() string
```

Returns the current workflow and run identifiers.

---

```go
Version() int
MinVersion() int
```

Returns the current and minimum compatible workflow versions for schema
evolution detection.

---

```go
DurableDefer(description string) (deferID string, err error)
```

Registers a deferred cleanup action (LIFO order). The deferred action runs
when the workflow exits, even on error.

A workflow killed by the execution fence still runs its defers (Python and C#,
cleat#4079): the engine replays the run on a fresh instance and stops it at the
last host call it can refuse. **The cleanup must not assume that last call
failed.** It is stopped at a call whose effect happened, and the call's result is
withheld, so make a cleanup idempotent or have it check the world.

The component `durable-defer` returns `result<string, call-failure>`, and a
component built before cleat#4079 is refused on its first call with a message to
rebuild (BREAKING, see the CHANGELOG).

```go
h.DurableDefer("release inventory reservation")
```

---

```go
DurableDeferFunc(fn func()) (deferID string, err error)
```

Like `DurableDefer` but accepts a function closure instead of a description.

```go
h.DurableDeferFunc(func() {
    h.DurableCall("inventory", "ReleaseReservation", "order-123")
})
```

---

```go
PollCancellation() (cancelled bool, reason string)
```

Checks whether a cancellation has been requested. Workflows should poll this
at their own cancellation points. A `true` answer is recorded in the run's
history, so a replay through the same poll gives the same answer, and later
polls in the same execution answer `true` without asking again (cleat#4691).

```go
if cancelled, reason := h.PollCancellation(); cancelled {
    return fmt.Errorf("cancelled: %s", reason)
}
```

---

```go
RegisterUpdateHandler(name string,
    handler func(payloadJSON string) (cleat.JSONResult, error),
    validator func(payloadJSON string) error)
```

Registers a handler for the named workflow update. Called during workflow
init, before durable operations. The validator runs first (read-only), so a
request it refuses changes nothing and does no durable work.

**Go:** the handler's result is a `cleat.JSONResult`, which is a JSON document by
construction, so a handler that returns bare text does not compile (the host fails an
update whose result is not a JSON document, cleat#4611). Build it with
`cleat.JSON(v)`, which encodes a value once (`cleat.JSON("done")` is the document
`"done"`), or `cleat.RawJSON(text)`, which checks JSON text you already have and does not
encode it again. The zero `cleat.JSONResult{}` is no result, and resolves the caller's
promise with `null`. `cleat.RegisterTypedUpdateHandler` already encodes a typed response
and is unchanged.

**Java:** `h.registerUpdateHandler(name, handler, validator)`, where
`handler: Function<String, JsonResult>` and `validator: Function<String, String>` (returns
`null` to accept, or a refusal). `JsonResult` is a JSON document by construction, so a
handler that returns bare text does not compile (the host fails an update whose result is
not a JSON document, cleat#4611). `JsonResult.of(value)` encodes a value once
(`JsonResult.of("done")` is the document `"done"`), `JsonResult.raw(text)` checks JSON
text you already have and does not encode it again, and `JsonResult.NONE` (or returning
`null`) is no result, which resolves the caller's promise with `null`.

**Rust:** `h.register_update_handler_fn(name, handler, validator)`, where
`handler: Fn(&str) -> Result<cleat_sdk::Json, String>` and
`validator: Option<impl Fn(&str) -> Result<(), String>>`. `Json` is a JSON document by
construction, so a handler that returns bare text does not compile (the host fails an update
whose result is not a JSON document, cleat#4611): `Json::value(&v)` encodes a value once,
`Json::raw(text)` checks JSON text you already have and does not encode it again, and
`Json::none()` is no result, which resolves the caller's promise with `null`. With no validator,
pass `None::<fn(&str) -> Result<(), String>>`: a bare `None` does not compile.
`h.register_update_handler(name)` only announces the name to the host and
attaches no handler, so every update to it is refused with
`cleat: no update handler registered for "<name>"`. See
[Update handlers](../../crates/cleat-sdk/README.md#update-handlers).

**Python:** `h.register_update_handler(name, handler, validator=None)`, where
`handler: Callable[[str], JsonText | None]`. `JsonText` is a `typing.NewType` over `str`:
`json_text(value)` encodes a value once (`json_text("done")` is the document `"done"`),
`raw_json(text)` checks JSON text you already have and does not encode it again
(`raw_json("done")` raises), and `None` is no result, which resolves the caller's promise with
`null`. **This is a static check only.** `NewType` is erased at run time, so a handler declared to
return `str` is a type error under mypy or pyright and still runs; the host refuses a result
that is not a JSON document (cleat#4611). CI's Lint job runs mypy over `python-sdk/cleat_sdk` and over a fixture holding the bare and the
correct forms (`python-sdk/tests/typecheck/update_handler_types.py`, cleat#4671), so a change that lets
bare text through fails there; a user's own workflow is checked only where its author runs mypy.

**C#:** `h.RegisterUpdateHandler(name, handler, validator = null)`, where
`handler: Func<string, JsonResult?>`. `JsonResult` is a JSON document by construction and has no
implicit conversion from `string`, so a handler that returns bare text does not compile (CS0029; the
host fails an update whose result is not a JSON document, cleat#4611). `JsonResult.Of("done")` encodes a
value once (it is the document `"done"`), `Of(JsonNode)` and `Of<T>(value, JsonSerializerContext)` encode a node or
a typed value (there is no `Of(object)`: NativeAOT has no reflection-based JSON), `JsonResult.Raw(text)` checks
JSON text you already have by the host's rules (nesting to 10,000 levels) and does not encode it again
(`Raw("done")` throws `ArgumentException`), and `JsonResult.None` or `null` is no result, which resolves the
caller's promise with `null`. `Raw` also refuses a string holding a lone surrogate, which the string lowering
would otherwise hand the host as U+FFFD. `Of` does not refuse one: it writes the six-character escape `\uFFFD`, so
the host receives a valid document but not the string the author passed. The `Func<string, string>`
overload is removed.

An update is a request/reply call into a *running* workflow. It is the only one
of the three external interactions that both changes workflow state and returns
a value to the caller:

| | direction | changes state | returns a value |
|---|---|---|---|
| signal | in | yes | no |
| `SetQueryState` | out | no | yes |
| **update** | both | yes | yes |

A caller posts `POST /api/workflows/:id/update/:name`, gets `202` with a
`promise_id`, and waits on that promise for the handler's return value. How to do that from an app is in
[Call an update from your app](../how-to/call-an-update.md).

**When the promise resolves, the state its handler published is stored (cleat#4546).** A handler that calls
`SetQueryState` and returns is answered in two writes, and the worker makes them in this order: the run's query state,
then the caller's promise. So a caller that waits for the promise and then reads
`GET /api/workflows/:id/query` gets what the handler set, even when several updates are handled in one wake. A handler
that refuses (returns an error) is held to the same order: what it set before refusing is stored before the promise
is rejected. An update whose handler changed no state writes nothing extra. Before this, the state was stored only when
the segment ended, so a read made the moment the promise settled could return the previous state (measured on
PostgreSQL: 10 of 10 such reads with two updates in one wake, and 6 of 10 with one).

- **If the state cannot be stored, the update fails** instead of resolving: its promise is rejected with a reason that
  says the outcome could not be stored and that the run's published state is still the previous one. **The handler
  RAN** (its side effects happened) **and is not run again**, and what it set is stored when the segment ends, as
  before. So a client that sees this rejection must not retry the update blindly: a retry runs the handler a second
  time. Treat it as "done, outcome unknown", and read the run's state (or ask for a `state_version` as below) before
  deciding. The rejection text starts `the update ran but its outcome could not be stored`; branch on that, not on
  the rest of the sentence, which carries the store's own error.
- **An engine constructed directly** with `engine.NewEngine` and no `engine.WithQueryStatePublisher` keeps the old
  behaviour: the state is stored when the segment ends and a promise may settle first. This includes `cleatctl replay`,
  `cleat run` and the `cleat/wasmtest` harness. `cleat-worker` always installs a publisher.

  The `engine` package implements the worker and the CLI and carries no stability
  guarantee for embedders. Its exported identifiers may change or disappear
  between releases. The supported interfaces are the HTTP API, the WASM ABI
  ([ABI.md](../../ABI.md)) and the SDKs. See [engine/doc.go](../../engine/doc.go).
- **A settled promise says the handler returned and its outcome was stored; it does not say the run survives.** If the
  store permanently refuses a write the run needs (for example its event writes), the run fails at the end of its
  segment, after the caller was told the update resolved. A store that is only briefly unavailable loses nothing: the
  event is written when it is back, the promise stays resolved with its first answer, and the handler's request is not
  delivered twice (cleat#4662).
- **A reader that is not the caller of the update can ask for "at least this new" (cleat#4552).** Every run carries a
  `state_version`, and `min_state_version=<n>` on a read waits until the run's published state is at least that
  version. See [Read a run's state at least as new as one you have seen](../how-to/find-a-run.md#read-state-at-least-as-new-as-one-you-have-seen).

> **What a workflow result may contain** is a cross-backend contract, not a
> cleat rule: the intersection of what PostgreSQL, MySQL and SQL Server accept.
> No `\u0000` escape, no unpaired surrogate, nesting at most 100 deep, integers
> exact only within ±(2^64−1) — and never depend on key order or duplicate keys,
> because two of the three backends normalise them away. The measurements and
> the reasons are in
> [database-backends.md §7.4](./database-backends.md#74-what-a-workflow-result-may-contain).

**An update name is reusable.** The same name can be requested as many times as
the caller likes over the life of a run — an update is a request, and a request
can be made twice. Each request is a row of its own, carries its own
`promise_id`, and is answered independently.

One rule remains, and it is concurrency rather than identity: a second request
under a name whose first is **still in flight** is normally refused with `409`:

| `detail` | means | clears |
|---|---|---|
| `update_already_pending` | a request under this name has not been handled yet | when it is |

An update to a run that has finished is refused with a different code: see [An update to a run that has finished](#an-update-to-a-run-that-has-finished).

That refusal is a **check, not a constraint** — the server reads the pending set
and then inserts, and the two are not atomic. Two requests racing under one name
may therefore both be accepted, and each gets its own `promise_id` and its own
answer. Do not build on the 409 firing; build on each request being answered,
which is guaranteed once the handler returns JSON text; see
[Call an update from your app](../how-to/call-an-update.md#return-an-answer-the-caller-can-use)
for the cases where it is not.

`update_name_used` is gone. It was the other half of this table until
[cleat#1416](https://github.com/cleat-team/cleat/issues/1416), when the primary
key stopped being `(workflow_id, update_name)`; there is no longer a state a
name can be in that permanently refuses the next request. A client that branches
on `detail` keeps working — the value simply never occurs.

Note what that means for retries: a caller that retries after its first request
was answered gets a **new** update, not a replay of the old one. Updates are not
idempotent, and the `promise_id` from the first request stays valid and settled
with the first result. If you need at-most-once semantics, carry your own key in
the payload.

```go
DispatchUpdates()
```

Delivers and runs every update currently pending for this workflow.

**The SDK already calls this before each suspension** -- `DurableSleep`,
`AwaitSignals`, `AwaitPromise`, `AwaitChild`, `AwaitAllChildren`,
`AwaitAnyChild`, and `WaitForEvent` (so `PluginFunc.WaitFor` and the
webhook-ingest client's `AwaitWebhookWaiter`), which dispatches **only updates
already pending when it is called**; see below -- so an ordinary workflow needs
no update-specific code. It is exported for workflows that want to service
updates at additional points. `DurableAwaitSignals`, the low-level signal wait,
does not dispatch. `WaitForEvent` is the Go SDK's only event or webhook wait; a
plain `AwaitWebhook.Call` is a single plugin call, not a wait.

Those call sites are *dispatch points*, and the position matters more than the
timing. An update handler is a closure in guest memory, so only guest code can
invoke it -- an arriving update cannot interrupt the workflow. Replay
re-executes the workflow and matches host calls against the recorded history in
order, so delivery has to happen at the same **program position** every run.
That is what makes the handler's effect on workflow state reproducible.

The consequence to know: **an update is handled at the next dispatch point, not
the instant it arrives.** A workflow in a tight loop of durable calls with no
suspension will not service updates until it suspends.

**Rust:** `h.dispatch_updates()`. The Rust SDK dispatches at `cleat_sleep[_ms]`,
`await_child`, `await_signals[_ms]`, `wait_for_event[_ms]` and
`await_promise[_ms]` only. Unlike Go, `await_all_children` and
`await_any_child` are not dispatch points. The plugin calls
`Plugins::await_event` and `Plugins::await_webhook` do not dispatch either. See
[Update handlers](../../crates/cleat-sdk/README.md#update-handlers).

A run that is already suspended in a wait (`AwaitSignals`, `AwaitPromise` or one
of the child awaits) is woken by an update and handles it at that wait: the
handler runs, the caller's promise resolves, and the run goes back to the same
wait. **The wait keeps its original deadline**, so an update does not extend a
timeout the workflow asked for once. (Until cleat#4511, an update that arrived
while a run was in such a wait was not handled until the wait ended: a workflow
that went on to another wait handled it there, and one that returned right after
the wait had the update rejected as the run completed, with "reached terminal
status ... with this update still pending, so it can never be handled". Waiting
in short slices was the workaround.) **There are two exceptions, where an update
is still handled only when the wait ends.** A wait the worker holds in memory (one
due within the residency window, which is on by default) is not woken by the
update, so the update is handled when the wait ends. The worker holds a wait only
if it is due within the residency window (`--resident-window-floor`, 10 seconds
by default, up to `--resident-window-cap`, 5 minutes), so the delay is at most
that window; measured on a real worker with default flags, an update sent 2.0
seconds into an 8-second held wait was handled at 8.2 seconds, while a 20-second
wait and a one-hour wait, which are not held, handled one within 0.3 seconds.

The first exception differs for `WaitForEvent`. A Go
`WaitForEvent` is held one slice at a time, never as a whole call, and a held slice is woken by a
pending update as any other held signal wait is ([cleat#4750](https://github.com/cleat-team/cleat/issues/4750)).
An update that arrives during a held slice is therefore handled at its arrival, within one recheck of
it (within one `--poll`, or within `NudgeMinInterval` of it on PostgreSQL, where the update's NOTIFY
nudges the hold); the wait still ends at its original deadline and the update is applied once. One
that arrives after the hold's last recheck and before the slice's deadline is handled at that
slice's expiry. Both are **measured** for a held first slice (Go guest, real resident set, fake
stores) by `TestAnUpdateDuringAHeldWaitForEventSliceIsHandledAtArrival` and
`TestAnUpdatePlacedAfterTheLastRecheckOfAHeldWaitIsHandledAtTheSliceExpiry`; a real worker and
store, a held later slice, and the nudge latency are **unmeasured**. The arrival handling needs a
guest built with the resumable import: an older Go guest calls `cleat_wait_for_event`, is never handed
the interruption, and its updates still wait for the slice's end. The worker holds only Go, Python
and C# runs (**read**: `--resident-max-runs` in `cmd/cleat-worker/config.go`), so this exception does
not arise for Rust, Java or TypeScript (**read**).

The second exception is `Plugins.await_event` **in Python** (`Plugins.await_event` is a typed
wrapper over one plugin call; in Rust, `Plugins::await_event` and `Plugins::await_webhook` do not
dispatch either, **read**: the Rust SDK's README). An update that arrives during it is not handled
until it returns, and then at the run's next dispatch point. This is **read**: the method is one
plugin call that does not dispatch, in `python-sdk/cleat_sdk/plugins.py`. It is **not** the Python
event wait below: `HostCalls.wait_for_event`/`wait_for_event_ms` do dispatch at the wake.

Outside those two, in **Go, Rust, Java, TypeScript and Python**, on a worker of this release, an
update that arrives while the run is inside a slice of `WaitForEvent` is handled at the wake that
follows it: the host hands the SDK an "an update is pending" outcome, the SDK dispatches, and the
wait goes on to its original deadline (cleat#4539 part 1). For Go this is **engine-measured**
(`TestAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake`,
`TestAnInterruptedWaitForEventStillEndsAtItsOriginalDeadline`). For Rust, Java and TypeScript it is
**measured for this SDK**, by `TestRustAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake`,
`TestJavaWaitForEventHandlesAnUpdateAtItsOwnWake` and
`TestTypeScriptAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake`. For Python it is
**measured for this SDK**, by `TestPythonAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake`
and `TestPythonAWaitForEventInterruptedTwiceStillEndsAtItsOriginalDeadline`, which run a real
component built from `python-sdk/examples/update_during_wait_for_event_workflow.py`; the SDK's own
loop is pinned by its unit tests with a faked binding (`python-sdk/tests/test_wait_for_event.py`).

**A `WaitForEvent` across the event cap (cleat#5050).** When a run reaches `--max-quota-events` while a `WaitForEvent` is in flight, the run
continues as new and its successor restarts the guest from the original input. The engine carries the wait's deadline across that
continuation: the predecessor records it on its continuation, the store writes it as an engine row at step 0 of the successor's own history
(never into the guest's input), and the successor's wait takes it, so the wait still times out at its original deadline (never later than
its own timeout). **Limit: the wait is matched by its identity (plugin, function, signal names, claim input) and by the recorded path that
reached it.** A guest whose path to the wait depends on data that differs between runs, such as a generated id or timestamp, or an earlier
wait answered on a different slice, is not matched, and its wait keeps a restarting window as before. A wait that is shorter than the time to
the cap is unchanged. A held wait counts toward the cap too (cleat#5108): its claims, re-check slices and deliveries each count, so at `--max-quota-events` the run continues as new with the wait's original deadline, and a held wait's rows are bounded by the cap as well. A plain `plugin_call` and a timed `await_signals` outside a `WaitForEvent` are still not counted.

An update already pending when the workflow calls `WaitForEvent` is handled before the wait. For Go
this is **measured for this SDK**
(`TestWaitForEventPollsForUpdatesBeforeItCallsTheEngineHook`, `cleat`; also `TestAnUpdatePendingBeforeWaitForEventIsHandledBeforeTheClaim`, `cleat/cleattest`, which runs the fallback loop). For TypeScript it is
**measured for this SDK** (`TestTypeScriptAWaitForEventStartedInADrainGapKeepsThePollNext`). For
Python it is **read** from the SDK — `wait_for_event_ms` calls `dispatch_updates()` before its first
claim — and pinned by its unit test's call log, which records the dispatch before the first binding
call (`test_an_interrupted_wait_dispatches_and_resumes_with_the_carried_deadline`). For Rust and
Java it is **read**: each SDK's README says it dispatches on entry.

One pending at the instant a slice expires is handled at that wake too. This is the engine's check
F, cleat#4746. It is **engine-measured** with a Go guest and a real cgo guest, by
`TestAnUpdatePendingWhenASliceExpiresIsHandledAtThatWake`, and **read, not measured,** for Rust,
Java and TypeScript.

The TypeScript SDK's `waitForEvent` has four limits (limits, not promises):
- A handler that itself suspends can delay the resumed wait past its deadline; the timeout is still
  reported (**unmeasured**).
- Two waits at once take turns, so one with an earlier deadline can end late (the turn-taking is
  **measured for this SDK**; the late end is **unmeasured**).
- A wait inside a handler, or one started outside a handler while that handler's update is open, is
  not interrupted (**read**: `waitInterruptMayApply`, `engine/wait_for_event_interrupt.go`).
- A handler awaiting a wait started outside it, in the gap between two handlers, never finishes; this
  is neither detected nor bounded (**unmeasured**).

See `docs/how-to/call-an-update.md`, "Known issues".

There is no `RegisterQueryHandler` -- it was removed 2026-08-09 (see
`docs/determinism.md`, "Why there is no RegisterQueryHandler"). It recorded a
handler name but nothing ever routed an external query to it, so it was
usable only inside an in-process test harness, never from a real client. The
host call behind it was removed too (cleat#4108). Use
`SetQueryState`, below, to publish state any caller can read.

---

```go
DurableLog(message string)
LogKV(message string, kvs ...interface{})
```

Emits structured log messages to the worker's logger, tagged with the workflow
id and step, and **suppressed on replay** so a resumed run does not re-emit
lines the original execution already wrote.

**Not recorded in event history**, despite the `Durable` in the name. This
paragraph claimed it was until cleat#1308, when the host call was in fact
discarding the message. Everything the event needs exists -- the event type,
its compaction code, both codec directions and the payload carrier -- and the
recording path does not, because introducing one changes replay matching for
runs already in flight. That is open on cleat#1308.

```go
h.LogKV("payment processed", "amount", 5000, "currency", "USD")
```

### An update to a run that has finished

An update is refused in two places when its run has finished, and both carry a code a client branches on.
**The prose may change; the code will not.** The `error` text, and the prose after the `update_stranded` prefix, may be
reworded. The `detail` value, the prefix and the `status` field will not.

**At admission: `409`, `detail: workflow_terminal`.** The body is

```json
{"error":"workflow is <status> and cannot accept updates; it has no future segment to deliver one in","detail":"workflow_terminal","status":"<status>"}
```

`status` is the run's state: `done`, `failed`, `terminated`, `dead_lettered`, `cancelled` or `terminating`.
`terminating` is a run in its defer phase, which admits no new work and ends as one of the others, so a code named
`workflow_terminal` can carry it. The refusal comes before the body is read and before any handler runs.

This is not `workflow_not_open`, the code a signal gets. A signal to a `failed`, `terminated` or `dead_lettered` run is
stored, because an operator can reopen those runs ([workflow-lifecycle.md](workflow-lifecycle.md)); an update to one is
refused. An update is also not forwarded along a continue-as-new chain the way a signal is: an update addressed to a run
that continued is refused with `workflow_terminal` and `status: "done"`, and the 409 does not name the current run.
Address the current run by its own id.

**After the 202: the promise is rejected, and `error_msg` starts `update_stranded status=<status>: `**, then the prose
`workflow <id> reached terminal status "<status>" with this update still pending, so it can never be handled`. Here
`status` is one of `done`, `failed`, `dead_lettered`, `terminated` or `cancelled`, never `terminating`. Parse it with
`^update_stranded status=([a-z_]+): `. The prefix is reserved: an update handler should not start its own rejection with
`update_stranded`. A promise has one string for a reason and no field for a code, so a prefix is what there is, as with
`the update ran but its outcome could not be stored` above.

An update accepted (`202`) before its run finished, and still not handled when it finishes, is rejected with
`update_stranded` once the run finishes, when the run's end goes through the worker's terminal path. An update accepted in the instant the
run finishes may instead stay `pending`. Some endings do not go through that path, so a promise accepted while the run
was open can stay `pending` there as well: a terminate or cancel of a run with no defer phase to run, a defer phase that
runs out of time, an operator's force-complete or force-fail of a run with no defer phase to run, and a parent's close
policy failing children that owe no cleanup. A run that does owe a defer phase reaches the terminal path after it, and its
promise is rejected.

A client branching on both (Python, `client.update` posts the update and polls its promise):

```python
try:
    result = client.update(workflow_id, "bump", {"by": 1})
except CleatAPIError as e:
    if e.detail == "workflow_terminal":
        ...  # the run is over: stop. e.status is the HTTP status (409), not the run's state
    else:
        raise
except UpdateRejected as e:
    if e.error_msg.startswith("update_stranded "):
        ...  # the run ended with this update pending
    else:
        raise
```

`CleatAPIError` exposes `detail`, the `error` text and the HTTP `status`; the body's `status` field (the run's state)
is not exposed; the body is inside the exception's message. The Go `backendkit` client has no sentinel for `workflow_terminal`; the body
is on `UpstreamStatusError.Body`.

---

```go
UpdateCaller() (subject, document string, ok bool)
```

Who sent the update the running handler is serving (cleat#4514).

`subject` is the authenticated subject the edge resolved when the request
arrived: `key:<id>` for an API key, `operator:<id>`, an OAuth session's subject,
or `workflow:<id>` for a run-to-run delivery. `document` is the caller's JSON
text (`{"sub":"<subject>"}` today), for a later field read from the same
document. `ok` is false when there is no caller.

**What the value is and is not, in plain words:** it identifies the key or
login that sent the update, **not a verified end user**. An app that forwards
all of its own users through one API key sees the same `key:<id>` for every one
of them. A check on this field proves which key or login made the request and
nothing about the person behind it. (Verified on-behalf-of identity does not
exist in this release; fields for it are reserved in the document and not
written.)

**When it is set.** Inside an update handler and inside its validator — the
whole delivery is "the update this run is serving". It is set only when the
delivery carried a caller, and it is cleared when the delivery ends: on success,
on a refusal, on a handler error and on a panic. So it is `ok == false` outside
a handler, and for an update that carried no caller — including the update
immediately after one that did, because the previous delivery's clear has
already run (read: `runUpdate` in `cleat/runtime_updates.go`; measured by
`TestTheSecondOfTwoUpdatesWithoutACallerSeesNone`, `TestUpdateCallerOutsideAHandlerIsNone`,
`TestAHandlerThatPanicsStillClearsTheCaller` and `TestAFailedHandlerStillClearsTheCaller`).

**The replay guarantee.** The value comes from the history event recorded when
the update was delivered, never from the request row: an edited or settled row
cannot change what a replay's handler sees (read: the two fill sites in
`engine/updater.go`; measured by `TestAReplayTakesTheCallerFromTheEventAndNeverFromTheRow`).

**The low-level path does not set it.** `PollUpdate()` / `poll_update()` return
the envelope and nothing else; only `DispatchUpdates()` / `dispatch_updates()`
know which update a handler is serving. A workflow using the low-level pair gets
no caller.

Only a JSON **object** is a caller: `null`, an array, a string and a number are
"no caller" in every SDK (measured: `TestANonObjectCallerDocumentIsNoCaller`,
`test_a_non_object_caller_document_is_no_caller`, and one test per other SDK).

**Python:** `h.update_caller()` returns `(subject, document)` or `None`, with the
same semantics (measured: `python-sdk/tests/test_update_caller.py`). Python
re-encodes the document it decoded; the four SDKs below hand over the caller's
text as delivered.

**Rust:** `h.update_caller() -> Option<(String, String)>`, `(subject, document)`
or `None` (`crates/cleat-sdk/src/updates.rs`; measured by the `update_caller_*`
tests in that file).

**Java:** `h.updateCaller()` returns a `HostCalls.UpdateCaller` with public
`subject` and `document` fields, or `null` (`HostCalls.java`; measured by
`UpdateCallerTest`).

**TypeScript:** `ctx.updateCaller()` returns `{ subject, document } | null`
(`packages/cleat-ts/groups/updates.ts`; measured by
`tests/typescript/typescript_update_caller_test.go`). `document` is a string and
is never re-encoded. Read it only inside the validator or handler: handlers run
one at a time, so workflow code running concurrently with an awaiting handler
(another `Promise.all` branch) sees that handler's caller (read from
`drain`/`runOne`; not measured).

**C#:** `h.UpdateCaller()` returns `(string Subject, string Document)?`, null
when there is no caller (`packages/cleat-csharp/src/Bindings/HostCalls.Updates.cs`;
measured by `UpdateDispatchTests` and `tests/csharp/update_caller_test.go`).

**Not in this release:** a signal has no caller accessor (a signal's guest is
handed a name and a payload only).

---

## StateManager -- Queryable State

```go
SetQueryState(key, value string)
```

Sets workflow state that is visible via the REST API (`GET /api/workflows/:id/query?key=X`). Each change to a run's
published state moves its `state_version`, which a reader can wait on (`min_state_version`): see
[Find a run](../how-to/find-a-run.md#read-state-at-least-as-new-as-one-you-have-seen).

Published state is how an app finds a run: see [Find a run by a value it published](../how-to/find-a-run.md). On a PostgreSQL deployment that runs with `--encrypt-sensitive-payloads`, the database holds this state sealed, so the worker answers the `state.<key>=<value>` filter itself over the tenant's most recent runs (`--query-state-search-window`, default 5,000): a [window, not a full search](../how-to/find-a-run.md#a-deployment-that-seals-payloads-is-searched-in-the-worker-over-a-window) ([cleat#3775](https://github.com/cleat-team/cleat/issues/3775)). A window of `0` makes the filter a `422`. The listing also takes `state_ne.<key>`, `state_in.<key>`, `state_not_in.<key>` and `include=state` / `state_keys` (the same page then carries each run's state, one request instead of one per run): see the same how-to. It also orders oldest first (`direction=asc`) and pages by cursor (`cursor=`, from `X-Next-Cursor`); the Python client's `list_page` returns the cursor with the page.

```go
h.SetQueryState("order_status", "shipped")
```

---

## Promises -- External Interaction

```go
CreatePromise(name string) (promiseID string, err error)
AwaitPromise(promiseID string, timeout time.Duration) (result string, timedOut bool, err error)
```

Creates a durable promise that can be resolved or rejected by an external
caller via the REST API (`POST /api/workflows/:id/promises/:promiseId/resolve`).

```go
promiseID, _ := h.CreatePromise("manager_approval")
// external system resolves via API
result, timedOut, _ := h.AwaitPromise(promiseID, 30*time.Minute)
```

Typed convenience:

```go
promise, _ := cleat.NewPromiseTyped[ApprovalResult](h, "manager_approval")
result, timedOut, err := promise.Await(30 * time.Minute)
```

A promise's result is JSON text: resolve with the JSON of the value (`"yes"` for a string, `{"by":"alice"}` for a
struct), and `Await` unmarshals it into `T`. Every backend accepts any JSON value, a string, number, boolean or `null` included. (SQL Server refused a scalar result before `019_a_json_scalar_result_is_stored.sql`, cleat#3816.)

---

## CronScheduler -- Recurring Triggers

```go
ScheduleCron(workflowName, cronExpr, timezone, inputJSON string) (scheduleID string, err error)
DeleteCron(scheduleID string) error
ListCrons() (string, error)
```

Creates, deletes, and lists recurring workflow triggers from cron
expressions.

```go
sid, _ := h.ScheduleCron("daily_report", "0 6 * * *", "America/New_York", `{}`)
```

`cronExpr` is a standard 5-field expression. Day-of-month and day-of-week are
**OR**ed when both are restricted, as POSIX cron specifies: `0 0 13 * 5` fires
on the 13th *and* on every Friday, not only on Friday the 13th. `timezone` is an
IANA name; `""` means UTC. Both are validated when the schedule is created —
a schedule the scheduler could not act on is refused at the call, because a
background loop has nobody to report one to later.

`ListCrons` returns a JSON array, ordered by schedule ID:

```json
[{"schedule_id":"cron-…","workflow_name":"daily_report","cron_expr":"0 6 * * *",
  "timezone":"America/New_York","input":"{}","enabled":true}]
```

**Delivery is at-least-once.** A firing may be delivered more than once; it will
not be silently skipped. If duplicates matter to your workflow, make it
idempotent — that is the caller's job, and it is the only guarantee worth
offering: at-most-once is close to useless for scheduled work, and exactly-once
is not attainable across a process boundary.

`ScheduleCron` itself is safe to retry. Schedule IDs are derived from the
calling workflow and step rather than generated randomly, so a workflow that
creates a schedule and crashes before its event is journaled will address the
same schedule when it replays, instead of leaving an unreferenced one firing
forever. `DeleteCron` on an already-deleted schedule is likewise a success, not
an error.

**Availability.** Go. **Not available to Python workflows** —
`python-sdk/wit/cleat.wit` declares no interface for these calls, so
componentize-py generates no binding and they raise. The Rust and Java SDKs
declare no cron surface at all. See `tiers.yaml`, `workflow-callable-cron`.

The embedded and localdev runners refuse these calls: neither has a schedule
store, so nothing there could ever fire a schedule.

---

## Scoper -- Virtual Object Scoping

```go
SetScope(objectType, instanceKey string) (previousScope string)
GetScope() (objectType, instanceKey string)
ClearScope() (previousScope string)
```

Manages virtual object instance scoping. In the **engine**, entering a scope
takes a concurrency key named `vo:<objectType>:<instanceKey>` and holds it until
the scope is cleared or replaced, so two workflows cannot be inside the same
instance at once.

> **Gap — the Go SDK does not reach that.** `SetScope`, `GetScope` and
> `ClearScope` set local fields and never call `cleat_set_scope`: there is no
> `HostCallsOptions` field, no row in `wasm/usage.go`, and no adapter
> definition, so nothing generates the host call. **A Go workflow calling
> `SetScope` takes no lock.** Rust and Java both bind and call
> the import. See IMPROVEMENT-PLAN §3.223.
>
> `cleat/embedded` is inert for a separate reason: its scope does not touch the
> in-memory lock map that its own `AcquireLock` uses.

The returned string is an **opaque token** for stack-style save/restore — pass
it back, do not parse it. It has the shape `vo:<objectType>:<instanceKey>:`
because it once prefixed `SetState`/`GetState` keys; those calls were removed on
2026-09-05 and the shape is vestigial.

---

## UUIDGenerator -- Deterministic UUIDs

```go
UUID(seed string) string
NewUUID() string
NewUUIDv7() string
```

Generates deterministic UUIDs. `UUID(seed)` produces the same value on every
replay for the same seed. `NewUUID` and `NewUUIDv7` produce time-ordered
UUIDs.

---

## Locker -- Distributed Locks

```go
AcquireLock(key string, ttl time.Duration) (acquired bool, err error)
ReleaseLock(key string) error
AcquireLockMs(key string, ttlMs int64) (acquired bool, err error)
```

Distributed concurrency lock operations backed by the database.

```go
ok, _ := h.AcquireLock("order-123", 30*time.Second)
if ok {
    defer h.ReleaseLock("order-123")
}
```

---

```go
AwaitCondition(predicate func() bool, pollInterval, timeout time.Duration) (met bool)
```

Polls a predicate function until it returns true or the timeout expires.

---

## RandomSource -- Deterministic Randomness

```go
Random() int64
```

Returns a deterministic random value. The same sequence is produced on every
replay.

---

## Plugin Clients -- `cleat/pluginclients`

```go
import "github.com/cleat-team/cleat/cleat/pluginclients/email"

out, err := email.Send.Call(h, email.SendInput{
    To:       "customer@example.com",
    Subject:  "Your order shipped",
    BodyHTML: "<p>...</p>",
})
```

`cleat/pluginclients/<plugin>` holds generated, typed callers for a bundled
plugin's operations -- one `Req`/`Resp` struct pair and a `cleat.NewPluginFunc`
value per operation, generated by `cmd/cleat-gen plugin-client` straight from
that plugin's own `plugin.RegisterTyped` call sites (never a hand-maintained
manifest -- see cleat#2656 for what that drifts into). They replace
hand-written JSON built against `h.PluginCall`, the way `plugins/email`'s
`"body"` field bug (fixed by cleat#2657) demonstrated: a field name that used
to be a runtime typo is now a compile error.

**Compatibility.** `cleat/pluginclients` ships inside the `cleat` SDK module,
so every type here is public SDK surface, covered by the SDK's compatibility
promise the same as `HostCalls` -- **owner decision, 2026-09-29** (cleat#2597).
That promise needs a rule for what a plugin's own contract change is allowed
to do to an already-published `Req`/`Resp` struct, because unlike an ordinary
internal edit, a rename here breaks a type a customer's code already imports.

1. **Adding a field to a `Req` or `Resp` struct is additive-safe, subject to
   rollout order.** The owner chose this over two other options for
   resolving the conflict this section otherwise has with point 3 --
   [cleat#2597, 2026-09-29](https://github.com/cleat-team/cleat/issues/2597#issuecomment-5894188198)
   records the choice. **The choice is the owner's; the two constraints
   below are the coordinator's formulation of what that choice entails, not
   a verbatim statement from the owner** -- stated this way because the
   distinction matters more than usual on a page whose whole job is telling
   a reader which rule governs which case. It is also the conventional
   additive direction every consumer of a JSON-shaped API already has to
   tolerate,
   with a new input field marked `omitempty` so an older caller who never
   sets it still round-trips, and its Go zero value treated as "not sent" in
   the plugin. **Two constraints, both load-bearing once point 3's fix
   exists, and both belong on this page rather than left implicit:**
   - **A `Req` addition needs plugin-first rollout.** `plugin.RegisterTyped`
     rejects an unrecognised `Req` field (point 3, landed cleat#2660) rather
     than silently dropping it, so a newer client's new field sent to a
     not-yet-upgraded plugin now fails the call outright instead of being
     dropped — the plugin must be upgraded before clients start setting
     the new field.
   - **`Resp` additions stay safe only if client-side decoding stays
     lenient, and the fix in point 3 must never be applied there.** Client
     decoding (`PluginCallTyped`, `cleat/plugin.go`) is a plain
     `json.Unmarshal` today; that leniency is what makes a `Resp` addition
     safe in either rollout order. Point 3's rejection is request-side only
     **by design, not by omission** — applying it to the client's own
     decode would turn every `Resp` addition into the same rollout hazard
     as a `Req` addition, for no compatibility benefit.

2. **Renaming or removing a field is a breaking change to published SDK
   surface, and needs an explicit version boundary -- this is the part of
   the rule that is a policy call, not a convention, and it has not been
   confirmed with the owner.** The proposed default, stated so it can be
   confirmed or overridden rather than left implicit: while the SDK is
   pre-1.0, a rename/removal lands in the next MINOR release (0.x), called
   out under `UPGRADE NOTES — breaking` in `CHANGELOG.md`, consistent with
   how this project has already treated other 0.4.0 interface changes
   (cleat#2597, "breaking changes are acceptable here"); once the SDK reaches
   1.0, the same change would require a MAJOR release under ordinary semver.
   **Treat this paragraph as a proposal awaiting owner confirmation, not a
   settled rule**, until cleat#2597 (or its successor) records a decision.

3. **A client and the plugin it calls can be pinned to different releases**
   (cleat#2660, found reviewing cleat#2657): a customer's workflow is
   compiled against whatever SDK version they pinned, but runs against
   whichever plugin version the operator's worker deployed. That skew has
   **three distinct cases, not one**, and they are not symmetric:

   - **(a) newer client, older plugin, an extra `Req` field.** The client
     sends a field the deployed plugin's `Req` struct does not declare.
     `plugin.RegisterTyped` (`plugin/typed.go`) decodes with
     `json.NewDecoder(...).DisallowUnknownFields()`, so the call now fails
     loudly instead of silently dropping the field and returning success.
     **Fixed, cleat#2660.**
   - **(b) older client, newer plugin, a missing `Req` field.** The plugin's
     `Req` struct has a field the older client never sends. The plugin sees
     Go's zero value for it -- the same as any other JSON message omitting
     an optional field. Already covered by point 1's zero-value convention;
     not a new hazard and not something (a)'s fix changes.
   - **(c) newer plugin, older client, a renamed or removed `Resp` field.**
     The plugin's response shape changed, but the client's copy of `Resp`
     still declares the old field. The client's decode
     (`PluginCallTyped`, `cleat/plugin.go`) is *also* a plain, lenient
     `json.Unmarshal`, so the client silently gets the zero value for that
     field. **(a)'s fix does not touch this at all — it is
     request-side only, by design** (see point 1's qualification).

   **Case (a) is fixed (cleat#2660); the other two are not both benign
   either.** **(b) is genuinely tolerated**, by point 1's own additive
   convention — a missing optional field is the normal, intended shape of
   the contract. **(c) remains not tolerated and undetected**: a renamed or
   removed `Resp` field is silent data loss the client cannot distinguish
   from a field that was always empty, and it is governed by point 2's
   breaking-change rule, not by point 1's zero-value convention — point 2
   is what has to gate that change, precisely because nothing else will
   catch it. Closing (c) is not attempted here: it would need either a
   version handshake or a stricter client-side decode, and the latter is
   exactly what point 1's second constraint says must never happen, since
   it would turn every additive `Resp` field into the same rollout hazard
   as a `Req` addition, for no compatibility benefit. It remains a real,
   open design question, not something a request-side fix can also close.

**What enforces this today, stated precisely rather than implied:**
`scripts/check-generated-plugin-clients.sh` keeps a committed client in
`cleat/pluginclients/` byte-identical to what `cmd/cleat-gen plugin-client`
would produce from its plugin's *current* registration -- so it catches a
plugin author who changed a contract and forgot to regenerate the client in
the *same* tree. **It cannot see, and is not designed to see, the cross-release
case this section is about**: a customer's already-published, pinned SDK
version against an operator's independently-deployed worker version never
meet in this repository's CI, so no automated check here can observe that
pairing at all. Point 3(a)'s `DisallowUnknownFields` change (cleat#2660) is
directly unit-testable at the plugin boundary, and is tested:
`plugin.TestRegisterTypedRejectsUnknownFields` (`plugin/typed_test.go`)
encodes a payload carrying an extra field and asserts the call now errors
instead of silently succeeding. Point 2 remains documentation of a rule, not
a rule a test enforces — there is no version boundary decided yet for a
test to check against. Point 3(c) remains a documented hazard with no
enforcement and, per the paragraph above, no fix proposed either.

### Storage wrappers in the Python, Rust and Java SDKs

These wrappers call the tenant-scoped storage host functions. Responses are
bounded by 32 KiB; `put` and `append` also cap the re-marshalled request at
32 KiB. Replay returns the recorded answer; crash re-execution of a write uses
a token when `RunID` is present. See [Durable storage from a workflow](../how-to/use-plugins.md#durable-storage-from-a-workflow)
for outcomes, pagination, quota and retention. (READ:
`plugins/kvstore/host_functions.go:37,70-110,789-809`;
`plugins/eventstore/host_functions.go:39,71-79,175-185,580-594`;
`engine/plugins.go:554-578`.)

**Python** — methods on `Plugins(host)`; `Any` is a native JSON-compatible value.
(READ: `python-sdk/cleat_sdk/plugins.py:350-419,1202-1310`.)

| Signature | Semantics |
|---|---|
| `kvstore_get(key: str) -> KvstoreGetResult` | Read `found`, `value`, `version`, `size`, `too_large`. |
| `kvstore_list(prefix: str = "", limit: int \| None = None, after: str = "") -> KvstoreListResult` | List metadata entries and an opaque `next` cursor. |
| `kvstore_put(key: str, value: Any, expected_version: int \| None = None) -> KvstorePutResult` | Write; inspect `written`, `found`, `conflict`, `current_version`. |
| `kvstore_delete(key: str) -> KvstoreDeleteResult` | Remove a key; returns `deleted` only. |
| `eventstore_read(stream_id: str, from_sequence: int = 0, limit: int \| None = None, max_bytes: int \| None = None) -> EventstoreReadResult` | Read events strictly after the sequence; integer `next`. |
| `eventstore_append(stream_id: str, event: Any) -> EventstoreAppendResult` | Append JSON; returns `sequence`. |

**Rust** — methods on `Plugins::new(h)`; every return is
`(T, Option<String>)`, where the second element is the error. Inspect it before
using the result, which defaults on failure. Below, `Value` means
`serde_json::Value`. (READ: `crates/cleat-sdk/src/plugins.rs:173-233,519-616`;
`default_on_error` in that file.)

| Signature | Semantics |
|---|---|
| `kvstore_get(&self, key: &str) -> (KvstoreGetResult, Option<String>)` | Read value metadata and `found` / `too_large`. |
| `kvstore_list(&self, prefix: &str, limit: i64, after: &str) -> (KvstoreListResult, Option<String>)` | List key metadata; pass `next` unchanged as `after`. |
| `kvstore_put(&self, key: &str, value: &Value, expected_version: Option<i64>) -> (KvstorePutResult, Option<String>)` | Upsert, or condition on the supplied version. |
| `kvstore_delete(&self, key: &str) -> (KvstoreDeleteResult, Option<String>)` | Remove a key; returns `deleted`. |
| `eventstore_read(&self, stream_id: &str, from_sequence: i64, limit: i64, max_bytes: i64) -> (EventstoreReadResult, Option<String>)` | Read events after the exclusive sequence. |
| `eventstore_append(&self, stream_id: &str, event: &Value) -> (EventstoreAppendResult, Option<String>)` | Append JSON; returns `sequence`. |

**Java** — methods on `Plugins`; result classes are nested under `Plugins`.
Payload arguments are JSON text, including quotes for strings: pass `"null"`
for JSON null. A null/empty payload argument throws `IllegalArgumentException`;
a failed plugin call throws `RuntimeException`. (READ:
`crates/cleat-java/src/main/java/cleat/Plugins.java:885-1058,1511-1687`.)

| Signature | Semantics |
|---|---|
| `KvstoreGetResult kvstoreGet(String key)` | Read `found`, `valueJson`, `version`, `size`, `tooLarge`. |
| `KvstoreListResult kvstoreList(String prefix, long limit, String after)` | List metadata entries and an opaque `next`. |
| `KvstorePutResult kvstorePut(String key, String valueJson, Long expectedVersion)` | Write or condition on version; inspect `written`, `found`, `conflict`, `currentVersion`. |
| `KvstoreDeleteResult kvstoreDelete(String key)` | Remove a key; returns `deleted`. |
| `EventstoreReadResult eventstoreRead(String streamId, long fromSequence, long limit, long maxBytes)` | Read events after the exclusive sequence; integer `next`. |
| `EventstoreAppendResult eventstoreAppend(String streamId, String eventJson)` | Append JSON; returns `sequence`. |

Python and Rust decode payloads natively; absent and JSON null both become
`None`. Java's `valueJson` / `eventJson` are re-serialized JSON text (not the
original bytes), empty for absent or JSON null; Java parses numbers as long or
double, so precision and formatting can differ. Branch on `found` / `too_large`
(Java `tooLarge`) rather than an empty payload. Omitted `next` decodes as `""`
for lists and 0 for reads; stop there, because sending 0 as `from_sequence`
starts a new read. (READ: `python-sdk/cleat_sdk/plugins.py:350-414`;
`crates/cleat-sdk/src/plugins.rs:173-228`;
`crates/cleat-java/src/main/java/cleat/Plugins.java:885-1052`.)

TypeScript and C# have no typed storage wrappers. Use TypeScript's
`pluginCall<T>(plugin, func, input?)` or C#'s
`PluginCall(string, string, string)` / `PluginCall<TRequest, TResponse>(...)`.
(READ: `packages/cleat-ts/groups/plugins.ts:61`;
`packages/cleat-csharp/src/Bindings/HostCalls.H.cs:33,67`.)

## Agent Workflows -- `run_agent`

An agent is a **workflow**, not a library. `cleat/agentworkflow` (Go) implements
the ReAct loop, and every SDK reaches it the same way: start it as a child
workflow and await it. Before cleat#1983 each language reimplemented the loop,
and two of those copies -- one per template -- were never tested.

| SDK | `run_agent` | how |
|---|---|---|
| Go | ✅ `agentworkflow.RunAsChild(h, cfg, msg)` | [`cleat/agentworkflow`](../../cleat/agentworkflow) |
| Python | ✅ `cleat_sdk.agent.run_agent(h, cfg, msg)` | [`python-sdk/cleat_sdk/agent.py`](../../python-sdk/cleat_sdk/agent.py) |
| Rust | ✅ `cleat_sdk::agent::run_agent(h, cfg, msg)` | [`crates/cleat-sdk/src/agent.rs`](../../crates/cleat-sdk/src/agent.rs) |
| Java | ✅ `cleat.Agent.runAgent(host, cfg, msg)` | [`crates/cleat-java/src/main/java/cleat/Agent.java`](../../crates/cleat-java/src/main/java/cleat/Agent.java) |

**Each of the four converges on the same shape for a different reason.** Go and
Python bind a config argument by name or position; Rust's `#[cleat_entry]` and
Java's `@CleatEntry` both require exactly one user parameter and so would
*permit* a typed struct there in principle, but Rust takes the whole input as
one deserialized value and Java's `JsonHelper` cannot deserialize an arbitrary
POJO (see [`Agent.java`](../../crates/cleat-java/src/main/java/cleat/Agent.java)'s
class doc comment, and cleat#3204) -- so both parse the payload by hand, same
as Go. All four end up handed one JSON payload and parsing it
themselves, for two different reasons.

Rust's `AgentResult`/`ToolCallRecord` need `Serialize` as well as
`Deserialize`: a workflow that forwards the agent's result as its *own*
output has to re-encode it (`testdata/agentclientrust` does exactly this),
where Go, Python and Java only ever decode one.

**Why a workflow.** Each LLM turn and each tool call is a durable step inside
the agent, so a run that dies mid-conversation resumes from its recorded history
without asking the model again for turns it already completed -- and that comes
to every language for free, because the durability is the engine's, not the
SDK's. A library running inside the guest would have to be rewritten per
language to get the same thing.

**Installation contract.** A child is resolved *by name* against a deployed
workflow definition, so the agent must be deployed under the name `run_agent`
looks for -- `agent` (`agentworkflow.ChildName`, `AGENT_WORKFLOW_NAME` in
Python). A deployment under any other name means calling `ChildWorkflow`
directly with the marshalled config, which is two lines.

**Tools.** A tool entry tells the agent how to reach the outside world:
`service` (`DurableCall`), `plugin` (`PluginCall`) or `workflow` (a child,
awaited). The model sees only the name, description and JSON schema; the
dispatch is opaque to it. A `service` tool needs its service declared on the
worker (a `--service-endpoints` entry or a `--services-file` declaration), or
the call fails permanently -- the failure names the `--service-endpoints` flag.

**Not in this first cut, stated rather than implied:** `chat_stream`
(`plugins/llm/host_functions.go`) is **not** used. Streaming would make the
agent's per-turn step a stream rather than a single recorded event, which is a
different durability question, and it is deliberately left out rather than
half-implemented.

## DAGs -- `cleat/dagrun`

`cleat/dagrun` runs a graph of child workflows with an event-driven scheduler: a task starts as soon as its own parents are done, not when its whole level is. It is library code
compiled into the guest, built on `ChildWorkflowWithOptions` and `AwaitAnyChild`, and needs no host call of its own.

`DAG.Execute` and `DAG.ExecuteWithOptions` start every task as a child named `WorkflowName` (or the task name), treat every returned result as success, and abort the whole DAG on
the first error. `DAG.Run` is the same scheduler with hooks, and returns a `Report`; with no hook set it makes the same host calls in the same order, and `ExecuteWithOptions` is a
call to it.

| `ExecuteOptions` field | what it does |
|---|---|
| `MaxParallelism` | at most this many children running at once; 0 is unlimited |
| `Done` | tasks an earlier run finished: not started, reported `done`, and they satisfy their dependents. They have **no output** |
| `Cancelled` | polled before each start (and only then); true stops the run |
| `OnStart` | builds a task's `Start{Workflow, Input, Options}`, so the caller sets the input and the child's options (a `ParentClosePolicy`, a priority) |
| `OnComplete` | classifies a task's end, including a normal result that means "failed", as a `Disposition` |

| `Disposition` | the task is | and then |
|---|---|---|
| `Satisfied` | `done` | its dependents may run |
| `Blocked` | `failed` | its dependents, transitively, are `blocked`; the rest keeps running |
| `Stop` | `failed` | start nothing more and return now; running children follow their `ParentClosePolicy` |
| `Drain` | `failed` | start nothing more, await every running child (calling `OnComplete` for each), then return |
| `Abort` | `failed` | return an error now |

`Report.Status` has one entry per task (`done`, `failed`, `blocked`, `running`, `not_started`), including when `Run` returns an error; `Report.Stopped` is true after a true
`Cancelled`, `Stop` or `Drain`.

```go
// A decomposition: each leaf is a child workflow, a "failed" phase blocks only its own dependents.
d := dagrun.NewDAG()
d.AddTask("design", nil, nil)
d.AddTask("build", []string{"design"}, nil)
d.AddTask("docs", []string{"design"}, nil)
d.AddTask("ship", []string{"build", "docs"}, nil)

rep, err := d.Run(h, nil, dagrun.ExecuteOptions{
	Done: map[string]bool{"design": true}, // an earlier run finished it
	Cancelled: func() bool {
		// Call the host method INSIDE the closure: the build finds the host call by reading the
		// call expression, and a bare method value would not be found.
		_, found, _ := h.PollSignal("cancel") // see "Cancelling" below for why a signal
		return found
	},
	OnStart: func(t *dagrun.Task) (dagrun.Start, error) {
		in, err := json.Marshal(map[string]string{"__entry_point": "leaf", "name": t.Name})
		return dagrun.Start{
			Workflow: "my-leaf",
			Input:    string(in),
			Options:  cleat.ChildWorkflowOptions{ParentClosePolicy: cleat.ParentClosePolicyTerminate},
		}, err
	},
	OnComplete: func(t *dagrun.Task, runID, result string, err error) dagrun.Disposition {
		if err != nil {
			return dagrun.Blocked // a child that errored blocks its dependents; the DAG goes on
		}
		var r struct{ FinalPhase string `json:"final_phase"` }
		_ = json.Unmarshal([]byte(result), &r)
		if r.FinalPhase == "failed" {
			return dagrun.Blocked
		}
		return dagrun.Satisfied // return a disposition on every path
	},
})
```

**Things a caller meets, stated here because each one surprised a reader of the code.**

1. `Stop`, `Drain` and `Abort` record the **triggering task as `failed`**, even when its own result was a success. A caller that reports an end for every task from the
   `Report` keeps its own record of that child's result.
2. The zero `Disposition` is `Satisfied`: an `OnComplete` path that returns a variable it never set releases the task's dependents.
3. A `Done` task has no output. With no `OnStart`, `Run` refuses (before any host call) a `Done` set that would hand a dependent without a `WorkflowName` a `parent_outputs`
   missing a `Done` parent; set `OnStart` and build that input yourself.
4. `h.NowMs()` inside a hook is the time of the last recorded event, not the instant a child started.
5. Hooks run in the workflow between host calls, so they must be deterministic.
6. `Run` passes the running children's IDs to `AwaitAnyChild` **sorted**. The engine compares them as a set, so the order does not affect replay.
7. `Task.Fn` and `TaskContext` are for callers that run a task body themselves (a test double; generated code only passes a function to `AddTask`). The executor never calls `Fn`; it starts a child workflow.

**Drain.** `OnComplete` is called for each child that ends during the drain, in the order `AwaitAnyChild` answers them. During a drain `Satisfied` marks the task `done` and
`Blocked` marks it `failed` with its dependents `blocked`, but nothing starts, so a dependent a `Satisfied` released stays `not_started`. `Cancelled` is not polled during a
drain, and a drain makes no kind of host call the main loop does not make.

**Stop.** Children still running when `Run` returns are left to their `ParentClosePolicy`. With `ParentClosePolicyTerminate`, measured 2026-12-01 on a real worker over
PostgreSQL (`go test ./cmd/cleat-worker/ -run TestADagRunReportsEveryTaskOnARealWorker`), both running children read `terminated` after the parent finished.

**Cancelling.** Measured 2026-12-01, before cleat#4691, with the same test: a `Cancelled` written with `h.PollCancellation()` stopped the next start while the worker held the run, and **did not**
when the run replayed at a resume (the worker started with `--resident-max-runs=0`, as after a restart or reclaim of the parent): the whole chain ran, with no divergence logged.
The poll that missed it was a fresh one at the end of recorded history: the engine is still in replay mode there until a recording call runs, so `PollCancellation` answered false. Since cleat#4691 the poll reads the store at the end of history and records a `true` answer, and the `poll` row of that test expects the cancel to be seen. Written with `h.PollSignal("<name>")` and a signal sent to cancel, it stopped in both
cases (`PollSignal` records no event; its answer comes from recorded state). The signal recipe is still the one to prefer where the parent may be replayed: it does not depend on the cancel flag being read at the right moment.
