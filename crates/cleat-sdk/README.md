# `cleat-sdk` -- Rust SDK for cleat durable workflows

Rust SDK providing `HostCalls` WASM host bindings, the `#[cleat_entry]`
proc-macro, a mock test harness, and typed plugin wrappers for writing durable
workflows that compile to WebAssembly.

## Installation

`cleat-sdk` and `cleat-macro` are not published to crates.io (`publish = false`
in both `Cargo.toml`s). Outside a cleat checkout, depend on them from git at a
release tag -- Cargo resolves a crate by its `[package].name` anywhere inside
the cloned repo, so no `path` is needed even though both crates live under
`crates/`:

```toml
[dependencies]
cleat-sdk = { git = "https://github.com/cleat-team/cleat", tag = "v0.3.0" }
cleat-macro = { git = "https://github.com/cleat-team/cleat", tag = "v0.3.0" }
serde = { version = "1", features = ["derive"] }
serde_json = "1"
```

Before `v0.3.0` is tagged, pin a commit instead with `rev = "<sha>"` in place
of `tag`.

The build cleat performs and supports is `wasm32-unknown-unknown`, through
`cleat build --target rust` (see [WASM Compilation](#wasm-compilation)).

Verified 2026-09-24 outside a checkout, pinned to a `develop` commit. This only
checks that the crates resolve from git, not how a workflow is built (`cargo
build` and `cargo build --target wasm32-wasip1 --release` both succeeded,
resolving and compiling both crates from git):

```toml
cleat-sdk = { git = "https://github.com/cleat-team/cleat", rev = "a5467370496ee41b5edd068a0ea325e5d4ee0e8c" }
cleat-macro = { git = "https://github.com/cleat-team/cleat", rev = "a5467370496ee41b5edd068a0ea325e5d4ee0e8c" }
```

Inside a cleat checkout (e.g. contributing to the repo itself), use a path
dependency instead:

```toml
[dependencies]
cleat-sdk = { path = "path/to/cleat/crates/cleat-sdk" }
cleat-macro = { path = "path/to/cleat/crates/cleat-macro" }
serde = { version = "1", features = ["derive"] }
serde_json = "1"
```

## Quick Start

```rust
use cleat_sdk::HostCalls;
use cleat_macro::cleat_entry;
use serde::{Deserialize, Serialize};

#[derive(Deserialize)]
struct GreetInput { name: String }

#[cleat_entry]
fn greet_workflow(h: &HostCalls, input: GreetInput) -> Result<serde_json::Value, String> {
    h.cleat_log(&format!("Hello workflow started for {}", input.name));
    let resp = h.cleat_call("greeter", "Greet",
        &serde_json::json!({"name": input.name}).to_string())?;
    if resp.is_empty() {
        return Ok(serde_json::Value::Null);
    }
    serde_json::from_str(&resp).map_err(|e| format!("greeter.Greet returned non-JSON: {e}"))
}
```

**Return a value, not a JSON string.** `#[cleat_entry]` encodes the `Ok` value for you, so a `String` you
serialised yourself (`Ok(resp)` above, before this sample parsed it) is stored as a JSON string, which decodes to
text, not an object. Return a `serde_json::Value` or a struct that derives `Serialize`.

`cleat_call` returns `Result<String, CallError>`. `?` carries the error into a workflow that returns
`Result<_, String>`, with the host's message as its text. To act on the failure, match the `CallError`:
`code()` is the host's wire call-error code (`None` for `Suspended` and for a failure that has none),
`retryable()` is true for code 1 (timeout) and 2 (unavailable), the same rule as the Go and TypeScript SDKs,
and a stop is `Err(CallError::Suspended)`. Code 7 is `CallError::OutputTruncated` and code 6 is
`CallError::RetryPolicyTooLong`. A `code()` outside 0 to 9 means the host refused the call's parameters
before running it.

`"greeter"` is a service name the worker resolves, from a `--service-endpoints` entry or a declared service in a
`--services-file` ([schema](../../docs/reference/worker-config.md#--services-file),
[grants](../../docs/operations/egress-policy.md#per-tenant-service-grants)); the workflow never supplies an address,
and `cleat_call` is the same either way. A call the declaration refuses, such as one from a tenant not granted a
`"grants": "required"` service, returns `Err` (`tenant is not granted service "greeter"`) before any request
is sent. `cleat_call_with_host_retry` does not retry it. `cleat_call_with_retry` does not either, unless the host
refuses its policy as too long and it falls back to its own loop, which retries any error that none of
`non_retryable_errors` appears in.

## The `#[cleat_entry]` Macro

Transforms a function into a `#[no_mangle]` WASM export with the ABI signature
`(args_ptr, args_len, out_ptr, max_out_len) -> i64`.

**Requirements:**
- First parameter must be `&HostCalls`, and the body must refer to it as
  **`h`**. The macro removes the parameter and generates the inner function
  with a literal `h: &cleat_sdk::HostCalls`
  (`crates/cleat-macro/src/entry.rs`), whatever you named yours. A different
  name passes the macro's checks and then fails in rustc, for example with
  `error[E0425]: cannot find value `host` in this scope`.
- Exactly one additional parameter, deserialized from the workflow input JSON.
- Return type must be `Result<T, E>` where `T: Serialize` and `E: Display`.
- Function must **not** be `async` (WASM does not support futures).

**Generated wrapper behavior:**
- Calls the body directly. Suspension is a **return value**, not a panic:
  every host call that can suspend returns `Result<T, CallError>`, and the
  workflow propagates it with `?`.
- After the body returns, checks `cleat_sdk::is_suspended()` and returns the
  host's sentinel value if set — the backstop for a body that discards the
  `Err` instead of propagating it.
- Normalizes output JSON through the host's `encoding/json` for cross-language
  deterministic serialization.

> This wrapper used to intercept a `SuspendSentinel` panic with
> `std::panic::catch_unwind`. That could never work: the WASM targets build with
> `panic=abort` (`rustc --print cfg --target wasm32-unknown-unknown | grep panic`;
> `wasm32-wasip1` prints the same), so
> there is no unwinding and the panic aborted — `unreachable`, a trap. Every
> Rust suspension was a trapped guest, masked because the host records its own
> suspension on those paths and lets it win over the error beside it. See
> IMPROVEMENT-PLAN §3.87.

**Suspension in a workflow body:**

```rust
#[cleat_entry]
fn order(h: &HostCalls, input: Input) -> Result<Output, String> {
    h.cleat_sleep_ms(60_000)?;          // suspends; resumes in a later segment
    let result = h.await_child(&run_id)?;
    Ok(Output { result })
}
```

`CallError` converts into `String`, so `?` works in a workflow returning
`Result<T, String>` without any annotation.

**A defer body must not panic.** Nothing can catch it — the guest aborts.
Return `Err(CallError::Failed(..))` instead; the remaining defers still run.

**Compile-time validation errors:**

| Condition | Error message |
|-----------|---------------|
| `async fn` | `#[cleat_entry] does not support async functions` |
| Non-`Result` return | `function must return Result<T, E>` |
| Missing `&HostCalls` | `first parameter must be &HostCalls` |
| More than 1 extra param | `functions must have exactly one input parameter` |
| Destructuring pattern | `destructuring patterns ... are not supported` |

## HostCalls API (Key Functions)

The `HostCalls` struct wraps all WASM imports from the `"env"` module.

### Durable Execution

| Method | Description |
|--------|-------------|
| `call` / `cleat_call` | Recorded API call, returns `Result<String, CallError>` |
| `cleat_call_typed` | Typed variant: `(service, op, &T) -> Result<R, CallError>`, keeping the host's `code()` |
| `cleat_call_with_retry` / `cleat_call_with_host_retry` | Retry with `RetryPolicy`: SDK-level fallback, or the host's loop. Return `Result<R, CallError>` |
| `cleat_call_with_retry_json` / `cleat_call_with_host_retry_json` | The same, taking the request as JSON text, passed to the host byte for byte |
| `cleat_call_heartbeat` | Long-running call with progress heartbeats, returns `Result<String, CallError>` |
| `interrupt_requested` | Whether the host has asked this run to stop (a time or fuel limit). A read, not recorded: never gate a durable call on it |
| `cleat_sleep` / `cleat_sleep_ms` | Suspend for a duration (survives restarts) |
| `cleat_log` | Emit a log message to the worker's logger, suppressed on replay (NOT recorded in event history -- cleat#1308) |
| `cleat_fetch` | Durable HTTP fetch, returns `Result<FetchResult, String>` |
| `cleat_send` | Fire-and-forget (no response) |
| `schedule_invoke` | Delayed one-shot invocation |
| `side_effect` | Record non-deterministic computation result |

### Signals & Events

| Method | Description |
|--------|-------------|
| `await_signals` / `await_signals_ms` | Wait for external signals, returns `(name, payload, timed_out, error)` |
| `poll_signal` | Non-blocking signal check |
| `poll_cancellation` | Check for cancellation request |
| `signal_workflow` | Fire-and-forget signal to another workflow |
| `send_signal_and_wait` | Signal with response (request-response) |
| `reply_to_signal` | Respond to a signal from within a handler |

### Child Workflows

| Method | Description |
|--------|-------------|
| `child_workflow` | Start child, returns `(run_id, error)` |
| `child_workflow_with_options` | Start with `ChildWorkflowOptions` (version, priority, policy) |
| `child_workflow_typed` | Typed child start via serde |
| `await_child` / `await_child_typed` | Await single child completion |
| `await_all_children` | Await multiple children concurrently |
| `await_any_child` | Await first completing child |
| `poll_child` | Non-blocking child check |

### State, Promises, Handlers, Locks

| Method | Description |
|--------|-------------|
| `set_query_state` | Set externally-queryable state |
| `create_promise` / `await_promise` | Durable promise creation and awaiting |
| `resolve_promise` / `reject_promise` | Promise resolution |
| `register_update_handler_fn` | Register an update handler closure (returning a `Json`) and optional validator ([Update handlers](#update-handlers)) |
| `register_update_handler` | Announces the name to the host only. Attaches **no** handler: an update to it is refused (see [Update handlers](#update-handlers)) |
| `dispatch_updates` | Run pending updates now. Also called automatically at five dispatch points (see [Update handlers](#update-handlers)) |
| `acquire_lock` / `release_lock` | Concurrency lock management |
| `continue_as_new` / `continue_as_new_versioned` | Workflow history compaction |
| `run_detached` | Execute detached from cancellation |
| `cleat_defer` | Register cleanup action on exit |
| `defer_phase(&self, on: bool)` | Tells the host that the code running next is, or is no longer, a defer drain: the low-level bracket `defer`'s drain already makes around every deferred function, exposed for a program that brackets a drain itself. A supported call, not a test hook, but a low-level one that workflow code should not need. Returns nothing, records no event and takes no step. Pair `defer_phase(true)` with `defer_phase(false)` and call nothing that can suspend between them. Does not touch the SDK's own `crate::defer::in_defer_phase` guard; a no-op off WASM ([ABI §2.10a](../../ABI.md#210a-cleat_defer_phase)) |

Published state is how an app finds a run: see [Find a run by a value it published](../../docs/how-to/find-a-run.md). On a PostgreSQL deployment that runs with `--encrypt-sensitive-payloads`, the database holds this state sealed, so the worker answers the `state.<key>=<value>` filter itself over the tenant's most recent runs (`--query-state-search-window`, default 5,000): a [window, not a full search](../../docs/how-to/find-a-run.md#a-deployment-that-seals-payloads-is-searched-in-the-worker-over-a-window) ([cleat#3775](https://github.com/cleat-team/cleat/issues/3775)). A window of `0` makes the filter a `422`.

### Virtual Objects (Entity Workflows)

| Method | Description |
|--------|-------------|
| `set_scope` | Scope state to entity instance, returns previous scope |
| `get_scope` | Get current `(object_type, instance_key)` scope |
| `clear_scope` | Clear scope, returns previous |
| `uuid` | Deterministic UUID from seed |

### Plugin Calls and JSON Helpers

| Method | Description |
|--------|-------------|
| `plugin_call` / `plugin_call_typed` | Call host plugin function, returns `Result<String, CallError>` (typed: `Result<R, CallError>`) |
| `plugin_call_streaming` | Streaming plugin call, returns `Result<String, CallError>` |
| `json_parse` / `json_stringify` | Validate/canonicalize JSON via host (WASM only) |

### RetryPolicy

```rust
use cleat_sdk::RetryPolicy;

let policy = RetryPolicy {
    max_attempts: 3,
    initial_interval_ms: 1000,       // 1 second
    backoff_multiplier: 2.0,         // exponential backoff
    maximum_interval_ms: 30_000,     // cap at 30 seconds
    non_retryable_errors: vec!["INVALID_INPUT".into()],
};
```

## Update handlers

An update is a request/reply call into a running workflow (the caller's side is
in [call an update](../../docs/how-to/call-an-update.md)). In Rust, register a
handler with `register_update_handler_fn`:

```rust
fn register_update_handler_fn<H, V>(&self, name: &str, handler: H, validator: Option<V>)
where
    H: Fn(&str) -> Result<Json, String> + 'static,
    V: Fn(&str) -> Result<(), String> + 'static;
```

```rust
use cleat_macro::cleat_entry;
use cleat_sdk::{HostCalls, Json};

#[cleat_entry]
fn my_workflow(h: &HostCalls, input: String) -> Result<String, String> {
    // With a validator: it runs first, and an Err refuses the update with
    // nothing changed.
    h.register_update_handler_fn(
        "set_priority",
        |payload| Json::value(&serde_json::json!({ "got": payload })),
        Some(|payload: &str| {
            if payload.is_empty() { Err("empty payload".to_string()) } else { Ok(()) }
        }),
    );

    // Without a validator, `None` needs its type spelled out.
    h.register_update_handler_fn(
        "ping",
        |_payload| Json::value("pong"),
        None::<fn(&str) -> Result<(), String>>,
    );

    Ok(input)
}
```

- The handler returns `Result<Json, String>` (cleat#4615). `Json::value(&v)` encodes a value
  once (`Json::value("done")` is the JSON string `"done"`), `Json::raw(text)` checks JSON text
  you already have and does not encode it again (`Json::raw("done")` is an `Err`, because `done`
  is not JSON), and `Json::none()` is no result, which resolves the caller's promise with `null`.
  A handler that returns `Ok("done".to_string())` does not compile (`E0308`), because the host
  fails an update whose result is not a JSON document. Its `Err(msg)` reaches the caller as the
  error message, verbatim.
- Moving from earlier releases: a handler that returned JSON text wraps it,
  `Ok(text)` becomes `Json::raw(text)`; one that returned `serde_json::to_string(&v)` returns
  `Json::value(&v)`; one that returned `Ok(String::new())` returns `Ok(Json::none())`.
- `Json::raw` has no depth limit, where the host refuses nesting past 10,000 levels with its own
  message, which stays the backstop for a document that deep.
- A bare `None` does not compile (`error[E0283]: type annotations needed`),
  because the validator's type cannot be inferred. Use the turbofish above.
- `register_update_handler_fn` keeps the closure in the guest and also calls
  `register_update_handler(name)`, which records the name in the event history.
  Calling `h.register_update_handler(name)` on its own **announces the name and
  attaches no closure**. It compiles, and every update to that name is then
  refused with `cleat: no update handler registered for "<name>"`.
- Updates run only at a *dispatch point*: `cleat_sleep` / `cleat_sleep_ms`,
  `await_child`, `await_signals` / `await_signals_ms`, `wait_for_event` /
  `wait_for_event_ms`, `await_promise` / `await_promise_ms`, or an explicit
  `h.dispatch_updates()`. Dispatch happens on entry to the wait. On a worker of
  this release, `wait_for_event` also dispatches at the wake that follows an
  update arriving while the run is suspended inside one of the wait's slices,
  and the wait still ends at the deadline it was given (cleat#4539). An update
  that is already pending when a slice expires is handled at that wake too, on a
  worker of this release (the engine's check F, cleat#4746: measured there with
  a Go and a cgo guest; read, not measured, with a Rust guest). The worker holds
  only Go, Python and C# runs in memory, never a Rust one, so the held-run
  exception does not arise here (read: `cmd/cleat-worker/config.go`,
  `--resident-max-runs`). A workflow built with
  this SDK needs a worker of this release.
  `await_all_children`, `await_any_child`,
  `Plugins::await_event` and `Plugins::await_webhook` do **not** dispatch: a
  workflow waiting in one of them answers no update until its next dispatch
  point, so call `h.dispatch_updates()` before them if updates must be answered
  while it waits.
- Register in the entry function, before the first dispatch point, so that an
  update that arrives early finds its handler.

For the Go API and the dispatch-point model, see
[the SDK API reference](../../docs/reference/sdk-api.md).

## WASM Compilation

Build with the `cleat` CLI:

```bash
rustup target add wasm32-unknown-unknown
cleat build --target rust -o ./out ./path/to/your_crate/
```

`cleat build --target rust` runs the determinism vet, builds for
`wasm32-unknown-unknown`, checks the entry-point section and the exports,
embeds `cleat.metadata`, and writes `./out/your_crate.wasm`
(`cmd/cleat/build_rust.go`). Keep `crate-type = ["cdylib"]` in your
`Cargo.toml`.

Underneath, this runs `cargo build --target wasm32-unknown-unknown --release`
in the crate directory. Running that yourself skips the vet, the entry-point
check and the metadata, and without metadata the worker has to infer the
module's language and can fall back to `go`. Deploy what `cleat build` writes.

**Why not `wasm32-wasip1`.** A `wasm32-wasip1` build imports
`wasi_snapshot_preview1` functions (`random_get`, `environ_get`,
`environ_sizes_get`, `fd_write`, `proc_exit`), which are outside cleat's `env`
ABI. `random_get` and `environ_get` are nondeterminism sources, so `cleat build`
deliberately produces a module without them. The worker can link WASI imports,
but `wasm32-wasip1` is not the target `cleat build` produces.

The SDK's WASM imports (`extern "C"` from the `"env"` module) are resolved at
runtime by the cleat worker.

## Testing with MockHostCalls

The SDK includes a WASM-free test harness for unit testing with `cargo test`:

```rust
use cleat_sdk::test::{CleatTest, MockHostCalls};

#[test]
fn test_payment_workflow() {
    let mut env = CleatTest::new();

    // Stub external service
    env.register_call_stub("payment", "charge", r#"{"id":"ch_123"}"#);

    // Run the workflow with mock HostCalls
    let result = env.run_workflow(
        |host: &mut MockHostCalls, input: &str| -> String {
            // The same `Result<String, CallError>` the real `HostCalls::cleat_call` returns.
            host.cleat_call("payment", "charge", input).unwrap_or_default()
        },
        r#"{"amount":5000}"#,
    );

    assert_eq!(result, r#"{"id":"ch_123"}"#);
    assert!(env.assert_called("payment", "charge"));
}
```

Key test harness methods:

| Method | Description |
|--------|-------------|
| `register_call_stub(service, op, response)` | Stub a call response |
| `register_call_error(service, op, error)` | Stub a call error (`CallError::Failed`, no code) |
| `register_call_failure(service, op, CallError)` | Stub a failure with its call-error code (`CallError::Host { code, .. }`) |
| `deliver_signal(name, payload)` | Inject a signal |
| `advance_time(ms)` | Advance simulated clock |
| `set_retry_simulation(n)` | Simulate `n` transient failures |
| `run_workflow(fn, input)` | Execute workflow closure |
| `assert_called(service, op)` | Verify call was made |
| `assert_not_called(service, op)` | Verify call was not made |
| `assert_state(key, value)` | Verify workflow state |

The `#[cleat_test]` attribute (from `cleat_macro`) treats a suspension as an
ordinary outcome rather than a test failure:

```rust
use cleat_macro::cleat_test;

#[cleat_test]
fn test_workflow_with_suspend() {
    let mut mock = MockHostCalls::new();
    // Test code that may suspend the workflow
}
```

Note these tests run on the **host** target, where unwinding exists. That is
only safe because nothing in the suspension path relies on unwinding any more —
before §3.87 it did, so the suspend mechanism tested green here and trapped in
the shipped `wasm32-unknown-unknown` build.

## Typed Plugins

The `Plugins` struct provides typed wrappers for built-in host plugins:

```rust
use cleat_sdk::{HostCalls, plugins::Plugins};

fn workflow_with_plugins(h: &HostCalls) -> Result<String, String> {
    let p = Plugins::new(h);

    // Slack
    let (msg, err) = p.send_message("cfg-1", "Hello!", "#general", None);

    // LLM
    let (chat, err) = p.chat("gpt-4", &messages, &tools);

    // Blobstore, PagerDuty, Kafka, Feature Flags, Webhooks
    let (blob, err) = p.blobstore_put("k", "data", "text/plain", None, "1h");
    let (incident, err) = p.trigger_incident("cfg-1", "Error", "critical", "app", None);

    Ok("done".into())
}
```

### Durable storage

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

For example, inside a workflow returning `Result<_, String>` (READ:
`src/plugins.rs:519,554,635-652`):

```rust
let p = Plugins::new(h);
let (put, err) = p.kvstore_put("checkpoint", &serde_json::json!(2), None);
if let Some(err) = err { return Err(err); }
let (get, err) = p.kvstore_get("checkpoint");
if let Some(err) = err { return Err(err); }
```

Absent and JSON-null payloads both decode to `None`; branch on `found` /
`too_large`. Omitted `next` decodes to `""` for lists or 0 for reads. (READ:
`src/plugins.rs:173-228`.) See the
[storage how-to](../../docs/how-to/use-plugins.md#durable-storage-from-a-workflow)
for tenant boundaries, caps, quota, replay and oversized-event recovery.

## Known Limitations

| Feature | Status | Workaround |
|---------|--------|------------|
| `async fn` | Not supported | Use synchronous code with host calls |
| WASM target | `wasm32-unknown-unknown`, via `cleat build --target rust` | See [WASM Compilation](#wasm-compilation) |
| `#[cleat_entry]` host parameter | Always named `h` in the body | The macro rewrites it; another name is rustc E0425 |
| Update handler without a validator | Needs `None::<fn(&str) -> Result<(), String>>` | A bare `None` is E0283 |
| `await_all_children`, `await_any_child`, `Plugins::await_event`, `Plugins::await_webhook` | Not update dispatch points | See [Update handlers](#update-handlers) |
| Threading | Single-threaded | WASM constraint; not needed for workflows |
| `std::time::Instant` | `Instant::now()` is refused by `cleat build` (rule R005) | Use `h.now()` instead |
| `std::time::SystemTime` | `SystemTime::now()` is refused by `cleat build` (rule R005) | Use `h.now()` instead |
| File I/O | Unavailable in WASM | Use `h.cleat_fetch()` or plugin calls |
| Networking | Unavailable in WASM | Use `h.cleat_call()` / `h.cleat_fetch()` |
| `json_parse` / `json_stringify` | Host JSON normalization only available on WASM target | Native stubs return input unchanged |
