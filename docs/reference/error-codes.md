# Cleat Error Code Catalog

This document catalogs all error codes produced by the Cleat project's
static analysis tool (`cleat vet`). Each error is emitted when the analyzer
detects a pattern that would break workflow determinism during replay.

## Where these rules do not apply: the function passed to `SideEffect`

`cleat vet` and `cleat build` do **not** apply the **value**-nondeterminism rules to the body of a **function literal written at a
`h.SideEffect(...)` or `cleat.SideEffectTyped(h, ...)` call** (cleat#4123): E003 (`time.Now`), E007 (`math/rand`), E018 (`math/rand/v2`),
E017 (`crypto/rand`) and E021 (ranging over a map). That function runs **once**, on first execution, and its **value** is what is recorded
and replayed, so it is exactly where a clock read or entropy is meant to go. **Nothing else is relaxed inside it:** a goroutine (E001), a
channel (E002), a call through an interface (E008) or an unresolved function value (E009), `close` (E012), atomics (E013), sleeping and timers, `net/http`,
`database/sql`, printing and `os` are still refused, because their effects are not the recorded value (a goroutine started in the literal can
outlive it and make host calls on the first run only, so replay diverges). The same construct anywhere else in the workflow is still refused,
including after the literal in the same function, and a `SideEffect` method on a type that is not `cleat.HostCalls` earns no exemption.

```go
id, err := h.SideEffect(func() (string, error) {
    return uuid.NewString() + time.Now().String(), nil // allowed here, and only here
})
```

A **named** function passed to `SideEffect` is reachable through the reference and follows the ordinary validation rules, even if it
makes no host calls. The callback must make no host calls because each host call consumes a step of the history.

## Error Code Overview

| Code | Description | Severity |
|------|-------------|----------|
| [E001](#e001----goroutines) | Goroutines | Error |
| [E002](#e002----channel-operations) | Channel send/receive | Error |
| [E003](#e003----timenow) | `time.Now()` | Error |
| [E004](#e004----timesleep) | `time.Sleep()` | Error |
| [E005](#e005----nethttp-calls) | `net/http` calls | Error |
| [E006](#e006----databasesql) | `database/sql` | Error |
| [E007](#e007----mathrand) | `math/rand` | Error |
| [E008](#e008----interface-dispatch) | Interface dispatch | Warning |
| [E009](#e009----function-value-calls) | Function-value calls | Error |
| [E010](#e010----os-package) | `os` package usage | Error |
| [E011](#e011----reflect-package) | `reflect` package | Error |
| [E012](#e012----close-on-channels) | `close()` on channels | Error |
| [E013](#e013----sync-operations) | `sync` package | Error |
| [E014](#e014----timeafter-and-timers) | `time.After` / timers | Error |
| [E015](#e015----fmtlog-output) | `fmt`/`log` output | Warning |
| [E016](#e016----osgetenv-and-osexit) | `os.Getenv` / `os.Exit` | Error |
| [E017](#e017----cryptorand) | `crypto/rand` | Error |
| [E018](#e018----mathrandv2) | `math/rand/v2` | Error |
| [E020](#e020----durable-calls-in-init) | Durable calls in `init()` | Error |
| [E021](#e021----non-deterministic-map-iteration) | Map iteration | Error |

> **Note:** E019 is not currently assigned. E014 covers `time.After`,
> `time.NewTicker`, and `time.NewTimer`.

---

## E001 -- Goroutines

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses the `go` keyword to spawn a goroutine.
Goroutines introduce non-deterministic scheduling across replays -- the order
and timing of goroutine execution is not guaranteed to be the same on replay
as it was on the original execution.

**Fix:** Replace goroutines with child workflows (`h.ChildWorkflow`) for
parallelism. Cleat's child workflow mechanism is deterministic and replayed
correctly.

**Example:**
```go
// BAD -- non-deterministic goroutine:
go func() {
    result := h.DurableCall("service", "Op", input)
    // ...
}()

// GOOD -- use child workflow for parallelism:
runID, err := h.ChildWorkflow("my_worker", input)
// ...
result, err := h.AwaitChild(runID)
```

---

## E002 -- Channel Operations

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses channel send (`ch <-`) or receive
(`<-ch`) operations. Channel operations are non-deterministic because
goroutine state is not replayed. The order in which channel operations
complete depends on goroutine scheduling, which varies between runs.

**Fix:** Replace channels with Cleat signals (`h.AwaitSignals`,
`h.PollSignal`, `h.SignalWorkflow`). Signals are replayed deterministically.

**Example:**
```go
// BAD -- channel receive is non-deterministic:
result := <-resultCh

// GOOD -- use signals:
result := h.AwaitSignals([]string{"order_ready"}, timeoutMs)
```

---

## E003 -- `time.Now()`

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function calls `time.Now()`, which returns the
wall-clock time at the moment of the call. On replay, the wall-clock time
will be different, producing a different value than the original execution.

**Fix:** Use `h.Now()` for deterministic time. The host returns the
recorded time from the original execution during replay.

**Example:**
```go
// BAD -- non-deterministic wall-clock time:
now := time.Now()

// GOOD -- deterministic workflow time:
now := h.Now()
```

---

## E004 -- `time.Sleep()`

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function calls `time.Sleep()`, which pauses
execution using real wall-clock time. On replay, `time.Sleep()` would
re-execute and wait for the full duration again, breaking both
determinism and performance.

**Fix:** Use `h.DurableSleep()`. The host records
the sleep and returns immediately during replay.

**Example:**
```go
// BAD -- real wall-clock sleep:
time.Sleep(5 * time.Second)

// GOOD -- replay-safe durable sleep:
h.DurableSleep(5000) // 5 seconds in milliseconds
```

---

## E005 -- `net/http` Calls

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function makes direct HTTP calls via `net/http`.
Network calls are non-deterministic -- network failures, DNS resolution,
and response timing differ across replays.

**Fix:** Use `h.DurableCall()` with a registered service name, or
`h.DurableFetch()` for durable HTTP requests. These are recorded in the
event history and return cached results during replay.

**What "a registered service name" means, because it is not a database row.**
`h.DurableFetch()` and the built-in `http.fetch` service need no service
registration, but they do go through the egress policy: an empty tenant list
permits nothing, and private addresses are refused. A *named* service is
resolved in `dbServiceCaller.call`, which handles `http.fetch`, then the
worker's `--service-endpoints` entry for that name, then `--bench-svc-url` (a
benchmarking flag that forwards every unregistered name to one URL). E005's
"not configured" error is raised only when none of those applies:

```
service orders.GetOrder not configured: no endpoint registered. Register one with --service-endpoints orders=https://your-service, or implement it as a plugin
```

The guest sees this text prefixed with `call: `. The fix is a
`--service-endpoints orders=https://...` entry on the worker (a restart with
the flag, no rebuild), or a plugin. The worker POSTs the request JSON to
`{base}/call/{service}/{operation}`. A `200`, `201`, `203` or `204` reply is a
result and its body is returned; an empty `204` returns `null`
(`TestARegisteredServiceCallReadsOnlyAFinalResultAsSuccess`). These raise a
**permanent** error, which `h.DurableCallWithRetry()` does not retry:

- a service or operation named exactly `.` or `..`, refused before dialling
  (`TestARegisteredServiceCallRefusesADotSegmentName`);
- a `202` or another `2xx` that is not a result: `205`, `206` and the rest
  (`TestARegisteredServiceCallReadsOnlyAFinalResultAsSuccess`);
- a success reply whose body is over 1048576 bytes
  (`TestARegisteredServiceCallRefusesABodyOverTheCap`);
- any `3xx`, which is not followed, and whose `Location` is not copied into the
  error (`TestARegisteredServiceCallDoesNotFollowARedirect`);
- a call to a service declared `grants: required` in the `--services-file` by a
  tenant the operator has not granted it to (`cleatctl service-grant add`), and
  any such call with no tenant in context — these carry no operation, so
  `CleatError.Error` passes the message through **without** a `call: ` prefix
  (`TestAServiceFileEntryRequiresAGrantAndALegacyEntryDoesNot`,
  `TestATenantlessCallToARequiredServiceIsRefused`; READ, `engine/errors.go`);
- a `grants: required` call on a worker built with no service-grant store, and a
  `grants` mode that is neither `open` nor `required` — neither is reachable from
  a configuration the worker accepts, so these say the worker was built wrong
  rather than that the tenant is ungranted.

A read failure of the grant table is **transient** and names the read: an outage
is not a grant decision, and the retry after it succeeds
(`TestAGrantReadFailureIsTransientAndNamesTheRead`).

Any other status makes the call raise in the workflow, as `serviceStatusError`
decides it (READ): a service's structured error body states its own
`retryable`, a 408, a 429 and a 5xx are retryable, and any other 4xx is
permanent. A plain `h.DurableCall()` makes one attempt. `h.DurableCallWithRetry()`
retries what is retryable. How many times the engine retries is UNMEASURED
here: it needs a cross-package harness this change did not build. The registered host may
be on a private address, see
[A registered service on a private address](../operations/egress-policy.md#a-registered-service-on-a-private-address).

**Example:**
```go
// BAD -- direct network call:
resp, err := http.Get("https://api.example.com/orders/123")

// GOOD -- durable call through host
// (with --service-endpoints orders=https://... on the worker):
result, err := h.DurableCall("orders", "GetOrder", `{"id":"123"}`)

// ALSO GOOD -- durable HTTP fetch:
body, status, err := h.DurableFetch("https://api.example.com/orders/123", "GET", nil, "")

// Or, for a plain GET:
body, status, err := h.FetchGet("https://api.example.com/orders/123")
```

---

## E006 -- `database/sql`

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `database/sql` directly. Database
queries produce non-replayable side effects because the database state
may have changed between the original execution and replay.

**Fix:** Move the query into a service that owns the database, register it on
the worker with `--service-endpoints`, and call it with `h.DurableCall()`. Or
pass the data in (start input, a signal, an update), or have the workflow
publish it out with `h.SetQueryState()`.

**Example:**
```go
// BAD -- direct database access:
row := db.QueryRow("SELECT status FROM orders WHERE id = $1", orderID)

// GOOD -- durable call to a service that owns the database:
// worker: --service-endpoints orders=https://orders.internal
result, err := h.DurableCall("orders", "GetOrderStatus", `{"id":"123"}`)
```

---

## E007 -- `math/rand`

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `math/rand`. The default seed depends
on wall-clock time, producing different random sequences on replay.

**Fix:** Use `h.Random()` for deterministic randomness. The host records
the random value during the original execution and returns the same value
during replay.

**Example:**
```go
// BAD -- non-deterministic random:
val := rand.Intn(100)

// GOOD -- deterministic workflow random:
val := h.Random()
```

---

## E008 -- Interface Dispatch

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function calls a method through an interface type.
The analyzer cannot statically resolve which concrete implementation will
execute, so it cannot verify the callee is safe for workflow use.

**Fix:** Use concrete types instead of interfaces, or refactor to avoid
interface dispatch in cleat workflow functions.

**Example:**
```go
// BAD -- call through interface (unverifiable):
var svc Service = &impl{}
result := svc.DoWork(input)

// GOOD -- call concrete type directly:
var svc ConcreteService
result := svc.DoWork(input)
```

---

## E009 -- Function-Value Calls

**Source:** `internal/closure` (static analyzer)

E009 fails `cleat build` with exit status 1 when the analyzer cannot verify
every origin of an indirect call. Local function literals and named functions
or concrete methods with validated bodies can be called through local variables.
The analyzer checks referenced bodies for the usual workflow errors, even when
the reference is passed as an argument or never called.

An external callback or an opaque origin still raises E009. This includes calls
through function fields (`s.callback()`), indexed values (`fns[i]()`), pointers
(`(*fp)()`), and function results (`getFn()()`). These forms could previously
bypass E009. A target that would gain a HostCalls parameter during automatic
threading also raises E009 because its function value would change signature.

Use a direct call to an allowed function or inline the logic when the analyzer
cannot trace the origin. For an auto-threaded callback, declare and pass its
HostCalls parameter explicitly.

```go
double := func(n int) int { return n * 2 }
result := double(input) // allowed

clock := time.Now
stamp := clock() // E009: the referenced body is outside the analyzed packages
```

---

## E010 -- `os` Package

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function references the `os` package. Filesystem
operations, environment variable access, and process management differ
across replays and are not allowed in workflow code.

**Fix:** Pass configuration via workflow input instead of reading from
the environment. Use `h.DurableCall()` for filesystem operations.

**Example:**
```go
// BAD -- os operations:
dbURL := os.Getenv("CLEAT_DATABASE_URL")
data, err := os.ReadFile("/path/to/config.json")

// GOOD -- configuration via workflow input:
// Pass CLEAT_DATABASE_URL as part of the workflow input payload
```

---

## E011 -- `reflect` Package

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function references the `reflect` package.
Reflection results can differ across Go versions or build targets,
breaking determinism.

**Fix:** Avoid runtime type introspection. Use compile-time generics
where possible, or use concrete types.

**Example:**
```go
// BAD -- reflection breaks determinism:
t := reflect.TypeOf(val)

// GOOD -- use concrete types or generics:
func process[T any](val T) string {
    // type-safe at compile time
}
```

---

## E012 -- `close()` on Channels

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function calls the `close()` built-in on a
channel. Closing a channel signals goroutine state that does not exist
during replay. Channel operations are inherently non-deterministic.

**Fix:** Replace channel patterns with signals (`h.AwaitSignals`,
`h.PollSignal`).

**Example:**
```go
// BAD -- channel close:
close(doneCh)

// GOOD -- use signals instead:
h.SignalWorkflow(workflowID, "done", `{}`)
```

---

## E013 -- `sync` Operations

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `sync` package types
(`sync.Mutex`, `sync.RWMutex`, `sync.WaitGroup`, `sync.Once`,
`sync.Cond`, `sync.Pool`, `sync.Map`) or `sync/atomic` operations.
These synchronization primitives assume multi-threaded execution and
are non-deterministic across replays.

**Fix:** Workflow code is single-threaded by design. Remove the
synchronization primitive -- it is not needed. Use local variables
instead of atomic operations.

**Example:**
```go
// BAD -- mutex in workflow code (not needed):
var mu sync.Mutex
mu.Lock()
counter++
mu.Unlock()

// GOOD -- no synchronization needed (single-threaded):
counter++
```

---

## E014 -- `time.After` and Timers

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `time.After`, `time.NewTicker`, or
`time.NewTimer`. These create goroutines internally, which are
non-deterministic across replays. The channel receives from these
timers depend on goroutine scheduling.

**Fix:** Use `h.DurableSleep()` for deterministic delays.

**Example:**
```go
// BAD -- creates goroutine:
<-time.After(5 * time.Second)

// GOOD -- deterministic sleep:
h.DurableSleep(5000)
```

---

## E015 -- `fmt`/`log` Output

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `fmt.Print`, `fmt.Printf`,
`fmt.Println`, `fmt.Fprint`, `fmt.Fprintf`, `fmt.Fprintln` or `log.Print`,
`log.Printf`, `log.Println`, `log.Fatal`, `log.Fatalf`, `log.Fatalln`,
`log.Panic`, `log.Panicf`, `log.Panicln`. Output to stdout/stderr is
not captured reliably during replay.

**Fix:** Use `h.DurableLog()` for deterministic logging that survives
replay.

**Example:**
```go
// BAD -- stdout output not captured during replay:
fmt.Println("Processing order", orderID)

// GOOD -- recorded in event history:
h.DurableLog("Processing order " + orderID)
```

---

## E016 -- `os.Getenv` and `os.Exit`

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `os.Getenv`, `os.Environ`, or
`os.Exit`. Environment variable values may differ across replays.
`os.Exit` terminates the WASM runtime, preventing proper cleanup.

**Fix:** Pass configuration via workflow input instead of environment
variables. Return an error instead of calling `os.Exit`.

**Example:**
```go
// BAD -- environment-dependent:
dbURL := os.Getenv("CLEAT_DATABASE_URL")
os.Exit(1)

// GOOD -- input-driven configuration:
// Pass CLEAT_DATABASE_URL as a workflow input field
// Return error instead of exiting:
return "", fmt.Errorf("processing failed")
```

---

## E017 -- `crypto/rand`

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `crypto/rand`. It reads from OS
entropy sources, producing different values across replays.

**Fix:** Use `h.Random()` for deterministic randomness needed for
workflow logic.

**Example:**
```go
// BAD -- OS entropy, non-deterministic:
key := make([]byte, 32)
rand.Read(key)

// GOOD -- deterministic workflow random:
val := h.Random()
```

---

## E018 -- `math/rand/v2`

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function uses `math/rand/v2`. Like `math/rand`,
the default seeding is time-based, producing different sequences on
replay.

**Fix:** Use `h.Random()` for deterministic randomness.

**Example:**
```go
// BAD -- time-seeded randomness:
val := rand.IntN(100)

// GOOD -- deterministic workflow random:
val := h.Random()
```

---

## E020 -- Durable Calls in `init()`

**Source:** `internal/closure` (static analyzer)

**Cause:** An `init()` function calls a durable function
(`h.DurableCall`, `h.DurableSleep`, `h.DurableLog`, etc.). Durable calls
must happen inside workflow entry points, not during package
initialization. The execution order and replay behavior of `init()`
functions is undefined for durable calls.

**Fix:** Move durable calls from `init()` into the workflow entry
point function.

**Example:**
```go
// BAD -- durable call in init():
func init() {
    h.DurableCall("service", "Op", `{}`)
}

// GOOD -- durable call in the workflow function:
func MyWorkflow(h cleat.HostCalls, input Input) (Output, error) {
    result, err := h.DurableCall("service", "Op", `{}`)
    // ...
}
```

---

## E021 -- Non-Deterministic Map Iteration

**Source:** `internal/closure` (static analyzer)

**Cause:** The workflow function iterates over a Go map using `range`.
Go map iteration order is intentionally randomized and differs across
runs, breaking workflow determinism.

**Fix:** Collect keys into a sorted slice using
`slices.Sorted(maps.Keys(m))`, then iterate over the sorted keys.

**Example:**
```go
// BAD -- non-deterministic iteration order:
for k, v := range myMap {
    process(k, v)
}

// GOOD -- deterministic sorted iteration:
for _, k := range slices.Sorted(maps.Keys(myMap)) {
    v := myMap[k]
    process(k, v)
}
```

---

## Suppressing Errors

In exceptional cases where the SDK itself or a test helper legitimately
uses a forbidden pattern, the error can be suppressed with a comment
directive:

```go
// cleat:allow E002 -- SDK test helper, not user workflow
case response := <-replyCh:
```

This is reserved for the Cleat SDK itself. User workflows should never
suppress analyzer errors -- doing so will produce non-deterministic
workflows that behave incorrectly during replay.
