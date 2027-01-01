# cleat C# SDK (tier 2, prerelease toolchain)

C# is a **tier-2 guest language** (owner decision, recorded on
[cleat#4080](https://github.com/cleat-team/cleat/issues/4080)). This package is the SDK half of that work; `tiers.yaml`
(entry `sdk-csharp`) is the authority on what is claimed and on the open items, which include a prerelease toolchain, no NuGet
package, and no run on a real worker against a database. Nothing here is a claim that a C# workflow runs in production.

A C# workflow is compiled to a WebAssembly **component** by `componentize-dotnet` against the one WIT world the
engine reads, `python-sdk/wit/cleat.wit` (world `cleat-workflow`). This package supplies the layer between the
bindings that toolchain generates and the code a workflow author writes.

## Layout

| Path | What it is |
|---|---|
| `src/Runtime/` | The SDK's binding-free half: the entry boundary, defer table, update dispatch table, retry policy, exceptions, JSON helpers. Runs under a plain `dotnet test`. |
| `src/Bindings/` | `HostCalls`, the workflow's handle on the durable host calls, a `partial class` split over `HostCalls.cs` and one file per binding group (see "What `HostCalls` binds"). It sits on the generated bindings, so it only compiles inside a wasm build. |
| `generator/` | A Roslyn source generator. It emits `CleatWorkflowWorldExportsImpl` (the class the bindings require) with the dispatch table and the `run` / `run-deferred` exports, and it writes `obj/cleat-entry-points.txt`. |
| `build/Cleat.Sdk.props`, `build/Cleat.Sdk.targets` | What a workflow project imports: adds the SDK sources, points the toolchain at the WIT file, tells the generator where to write the entry-point list. |
| `fixture/`, `fixture-typed/` | Workflows written against the SDK and built to real components. Not examples to copy: each entry covers one path the engine must handle. As of 2026-11-29 their `.csproj` files name `runtime.linux-x64.microsoft.dotnet.ilcompiler.llvm`, so a copy built by `cleat build --target csharp` on an arm64 host fails; their own scripts build under `linux/amd64`. A project to copy from is `examples/csharp-workflow/Cleat.Example.csproj`, which uses `runtime.$(NETCoreSdkPortableRuntimeIdentifier).microsoft.dotnet.ilcompiler.llvm`. |
| `conformance/` | One component that every binding group adds entry points to, driven through the real engine and wasmtime backend by `tests/csharp/`. |
| `probe/` | One entry point per API the determinism vet has a rule about, run to see what happens (`probe/Probe.cs`). |
| `build.sh` | What `cleat build --target csharp` runs. |
| `tests/` | The managed unit tests and `test.sh`. |
| `toolchain.env`, `build-fixture.sh` | The digest-pinned container and the script that builds a fixture in it. |

The SDK is a **source** package. The bindings it sits on are generated *inside* the consuming project, so the SDK's
types cannot be precompiled: they are compiled into the workflow's own assembly.

## Writing a workflow

```csharp
using System.Text.Json;
using System.Text.Json.Nodes;
using Cleat;

public static class Orders
{
    [CleatEntry("PlaceOrder")]
    public static async Task<JsonNode> PlaceOrder(HostCalls h, JsonElement input)
    {
        var charge = h.Call("payments", "Charge", input.GetRawText());   // durable: recorded, replayed from history
        h.Sleep(TimeSpan.FromSeconds(5));                                 // durable: suspends, then resumes
        h.Defer("refund", () => h.Call("payments", "Refund", charge));    // cleanup, last registered runs first
        return JsonNode.Parse(charge)!;
    }
}
```

- `[CleatEntry("Name")]` goes on a `public static` method. The first parameter is `HostCalls`; an optional second
  parameter is the input. The generator refuses a method that does not fit, naming it (`CLEAT001` to `CLEAT011`; `CLEAT010` is a warning: the start-input schemas could not be written, so the entries start untyped).
- **Input and result forms that need nothing more:** `JsonElement`, `JsonNode`, `string` (the raw input JSON as input;
  a JSON string as result), and `bool`, `int`, `long`, `double` for results. A method may return `T`, `Task<T>`,
  `ValueTask<T>` or nothing (the result is `null`).
- **Several entry points** in one component are dispatched on the `__cleat_entry__` field the engine adds to the input.
  A component with one entry point needs no such field.
- A number in the input keeps its exact digits (a 20-digit integer, `1.50`). A string is re-encoded, so an escape may be
  spelled differently; the decoded value is the same.

## What a workflow author must know

**Host calls are synchronous, and `async` works over them.** There are no threads and no scheduler. A workflow can use
`async`/`await`, `ValueTask`, `await foreach` and `Task.WhenAll` over `HostCalls`, because every task it awaits is
already complete (measured on the real engine, cleat#4077). `Task.Delay`, `Task.Run` and a blocking wait on
an incomplete task throw `PlatformNotSupportedException` (`Task.Yield` returns; measured, cleat#4080). **To wait, call `HostCalls.Sleep`**, which is durable. The generated
entry blocks on the entry method with `GetAwaiter().GetResult()`, never `.Result`, which would wrap the exception in an
`AggregateException`.

**A suspension is an exception, and it can be caught. Do not.** `HostCalls.Sleep`, and a host call the engine has stopped, throw
`CleatSuspendException`; the generated entry turns it into `run-outcome::suspended`. Measured on the real engine:

- the engine records the suspension on the host side, so a `catch (Exception)` that swallows it **does not change the
  outcome**, which stays "suspended";
- but the workflow **keeps running** after the swallowed exception. Since cleat#4285 the host **refuses** the host calls it then makes (none reaches
  the service or is recorded in history); the code between them still runs. The same happens when the exception is captured in a `Task` that has not been awaited yet:
  code between the capture and the `await` still runs.

Replay reproduces the same sequence, so this is deterministic, but it is not what a Go or Rust workflow does (there the
suspend aborts at once). Never `catch (Exception)` without rethrowing `CleatSuspendException`. The determinism vet warns
about a catch that can swallow it (`CV101`); it is a warning because the same catch around code that cannot suspend is
harmless and a source check cannot tell the two apart.

**Recording a failure without failing the run.** The natural way to do this is the one that swallows a suspension:

```csharp
string? reply = null;
try
{
    reply = h.PluginCall("notify", "send", payload);
}
catch (Exception e) when (e is not CleatSuspendException)   // a suspension passes through
{
    h.SetQueryState("notify_error", e.Message);
}
```

A bare `catch (Exception e)` there also catches `CleatSuspendException`, which derives from `Exception`, not from
`CleatCallException`. The filter above is the vet's own suggestion. Catching `CleatCallException` is the other safe form: a failed host
call, `PluginCall` included, throws it; it does not catch the `InvalidOperationException` the typed `PluginCall` overload throws for a
type its context does not declare. `CV101` is only a warning, so `cleat build` does not refuse the bare form: read the build output
for `Warning [CV101]`.

**The clock and entropy.** Measured on the real engine (cleat#4080), a workflow that reads `DateTime.UtcNow`, `DateTime.Now`,
`DateTimeOffset.UtcNow`, `new Random()`, `Random.Shared` or `Guid.NewGuid()` gets the same values on replay: the engine
pins the wall clock to the workflow's start time and seeds entropy from the workflow's identity, and a run under a
different identity gets different values. `h.Now()` and `h.Random()` are the explicit forms and remain the clearer choice.
This section said the opposite until cleat#4080, and it was wrong for the same reason cleat#4078 fixed: the shadows reach
every WASI minor a C# toolchain emits. **Monotonic clocks are not pinned, in any language** (see `docs/determinism.md`, "The monotonic clock is real elapsed time"): `Stopwatch` returns a different value on every run, and `Environment.TickCount64`
(a few milliseconds since the instance started) differs from its replay in most runs and coincides in some, so the vet
refuses both. `Thread.Sleep` really sleeps (it holds the worker and is not
durable), `Task.Run`, `Task.Factory.StartNew`, `Task.Delay`, `.Wait()` and `new Thread` throw `PlatformNotSupportedException`, and `Task.Yield`
is fine. `RandomNumberGenerator` throws. `File` and `Directory` have no filesystem behind them (`File.Exists` answers
`false` without error). **`HttpClient` makes the whole component fail to instantiate**, every entry point and not only the
one that uses it, because it imports `wasi:http`, which the engine does not provide.

**The determinism vet** runs inside `cleat build --target csharp`, before the toolchain is looked for, and as
`cleat vet --lang csharp <dir>`. It reads the `.cs` files only, resolves names rather than matching text, and refuses
exactly the list above. Exit status 0 is clean, 1 is a finding, 2 means the vet could not read the project (UNMEASURED:
a failure of the check, not a finding). What it cannot see: there is no type information, so a refused API reached through
an alias it cannot resolve, a delegate, reflection or an extension method that wraps one is invisible; `.Result` and
`GetResult()` are not judged, since on a completed task they are ordinary; the effect of the thread pool was not
measured. A `Compile` item in the project file is not interpreted.

**Failures.** A failed host call throws `CleatCallException`, in the same classes as the Python SDK
(`CleatCallTransientException`, `CleatCallTimeoutException`, `CleatCallPermanentException`, chosen by the host's error
code). An exception that leaves the entry method becomes `run-outcome::failed` with `"<Type>: <message>"`, after the
workflow's defers run. **Do not set `UseSystemResourceKeys` in the project**: under it an exception's `Message` is a
resource key such as `Arg_PlatformNotSupported`, and `Message` is what the failure carries.
The first argument to `Call` (`"payments"` in the example above) is a service name the worker resolves, from a
`--service-endpoints` entry or a declared service in a `--services-file`
([schema](../../docs/reference/worker-config.md#--services-file),
[grants](../../docs/operations/egress-policy.md#per-tenant-service-grants)); the workflow never supplies an address.
A call the declaration refuses, such as one from a tenant not granted a `"grants": "required"` service, throws a
`CleatCallException` (`tenant is not granted service "payments"`) before any request is sent.

**Defers** run last-registered-first. `Defer` returns the id the host minted (`defer-<step>`, a label nothing looks a body up by). The guest drains them when the workflow finishes or fails; when the workflow is
terminated the host drains them on the same instance (`run-deferred`). A body that throws does not stop the others. A
suspended run does **not** drain: the workflow has not exited. If a call in a defer body suspends (a durable sleep, say) and the suspension exception unwinds the body, the guest's own drain stops at that body and the wake finishes it before the older defers run, while the host's drain (`run-deferred`) moves on to the next body. An await on a pending child inside a drain answers `err(suspended)` like any other suspension (cleat#5185), so it throws `CleatSuspendException` and is inside the rule ([ABI.md §2.10c](../../ABI.md#210c-a-defer-body-that-suspends)).

## JSON, and what typed entries cost

Reflection-based `System.Text.Json` is unusable under NativeAOT (`JsonSerializerIsReflectionDisabled`). The built-in
forms above use `JsonElement` / `JsonNode` / `JsonValue`. A **typed** entry (a `record` for the input or the result) goes
through a source-generated `JsonSerializerContext` that the author declares and names in the attribute:

```csharp
public record Order(string Id, int Qty);
[JsonSerializable(typeof(Order))] public partial class Json : JsonSerializerContext { }

[CleatEntry("Typed", JsonContext = typeof(Json))]
public static Order Typed(HostCalls h, Order order) => order with { Qty = order.Qty * 2 };
```

(The context has to be written by the author because a Roslyn generator cannot read another generator's output, so this
SDK's generator cannot emit it.) Typed output uses the context's own options, not the relaxed encoder the built-in forms
use, so a non-ASCII character in a typed result is written as `\uXXXX`.

**Measured 2026-11-18** with `fixture-typed/`, on the wasmtime backend with a 256 MiB store, first execution on a fresh
engine (it includes wasmtime compiling the component), five runs each, replay as the median of 50 on a warm engine. The
compiler ran under amd64 emulation. All variants build the same SDK with the spike's size options.

| Variant | Artifact | vs no typed JSON | First execution | Replay (p50) |
|---|---:|---:|---:|---:|
| no typed JSON (`JsonElement` in and out) | 1,349,382 B | | 153 to 184 ms | 4.0 ms |
| typed, 1 root record (`Order`, nesting `Address`) | 2,926,176 B | +1.58 MB | 290 to 311 ms | 4.9 ms |
| typed, 8 root records (11 record types, an enum, `Dictionary`, `Guid`, a recursive type) | 3,465,191 B | +2.12 MB | 355 to 373 ms | 5.4 ms |

**The cost is mostly fixed.** The first typed record costs about 1.6 MB and about 140 ms of first execution, because it
links the serialiser itself. Seven more roots (nine more record types) add about 0.54 MB, roughly 60 KB per type, and
about 65 ms. So typed-by-default would charge a workflow with one record almost as much as one with ten, which is the
reason typed entries are opt-in. Re-derive with `./build-fixture.sh fixture-typed` under `CLEAT_CS_BUILD_ARGS`
`-p:DefineConstants=NONE` (no typed JSON), unset (one root) and `-p:DefineConstants=MANY` (eight roots).

## Building and testing

A workflow project is built with `cleat build --target csharp <dir-or-.csproj>` (see
[the quick start](../../docs/tutorials/csharp-quick-start.md)). Everything runs in the digest-pinned .NET SDK container named in
`toolchain.env`: `build.sh` uses the multi-arch image for the host's platform (linux/arm64 natively on an arm64 host, linux/amd64
elsewhere; `CLEAT_CS_PLATFORM` overrides it), and no host's own `dotnet` builds a workflow. `tests/test.sh` and `build-fixture.sh`
always run `--platform linux/amd64`. Do not run these on a natively installed `dotnet`: the scripts use one toolchain pin.

    packages/cleat-csharp/tests/test.sh                 # the managed unit tests
    packages/cleat-csharp/build-fixture.sh fixture      # builds out/fixture.wasm

`HostCalls` and the generated exports need the real bindings, so the unit tests cover everything else and the engine runs cover the
rest: `tests/csharp/` compiles the conformance component, the determinism probe and the `tests/csharp/testdata/` projects (the fixtures are built only by hand, with `build-fixture.sh`, and no test or workflow runs it), stamps them with `cleat.metadata` language `csharp`, and
runs each entry point on the wasmtime backend with the engine's default memory limit (256 MiB: `DefaultWasmtimeMemoryLimitBytes` in
`engine/wasmtime_options.go`; a .NET guest needs at least 52 MiB to start). Those tests run in the Tier 2 Gate and in
`.github/workflows/csharp-tier2.yml`.

`dotnet msbuild -getProperty:CleatEntryPointsFile` prints the path of the entry-point list
(`obj/cleat-entry-points.txt`: UTF-8, LF, one name per line, no blank lines) that the build chain reads into
`cleat.metadata.entry_points`. The same generator pass writes `$(CleatEntrySchemasFile)` (a JSON file beside that list), the params schema of every
entry; `cleat build --target csharp` turns it into `<wasm>.schema.json`, so the worker refuses a bad start input before a run exists. A schema says only
what the build can prove from the entry's input type and the context's System.Text.Json options (`type`, `properties`, `required`, `items`, the keywords the
worker's validator enforces) and is `{}` for the rest, so it is never stricter than the decoder. A `string` input is `{}` (it is read as the raw text of any
JSON value), as are `JsonElement` and `JsonNode`. Without the file, or if the CLI refuses it, the entries start untyped.

## What `HostCalls` binds

Every function in `python-sdk/wit/cleat.wit` is either bound or listed in `tests/csharp/unbound.d/`: nothing is listed
(the one permanent entry, `durable-register-query-handler`, left the WIT in cleat#4108). `durable-wait-for-event` and `durable-wait-for-event-resumable` are bound as
`WaitForEvent` / `WaitForEventMs` (cleat#5202; `wait.txt` was deleted when they were). The authority is `tiers.yaml`
(entry `sdk-csharp`); `tests/csharp/unbound_drift_test.go` fails if a function is neither bound nor listed in
`tests/csharp/unbound.d/`. `HostCalls` is a `partial class` with one file per group in `src/Bindings/`:

| What | Methods | File |
|---|---|---|
| Service calls, time, entropy, logging, identity, version, defers, cancellation | `Call`, `Sleep`/`SleepMs`, `Now`, `Random`, `Log`, `WorkflowId`, `RunId`, `Version`, `Defer`, `PollCancellation` | `HostCalls.cs` |
| Retries, heartbeats, versioning, continue-as-new | `CallWithRetry` (takes a `RetryPolicy`), `CallWithHeartbeat`, `MinVersion`, `ContinueAsNew` (returns once the host accepts; the run ends at the next host call that starts new work, or the return, so return right after it) | `HostCalls.A.cs` |
| Child workflows | `ChildWorkflow`, `ChildWorkflowWithOptions`, `AwaitChild`, `AwaitAllChildren`, `AwaitAnyChild`, `PollChild` | `HostCalls.Children.cs` |
| Locks, scopes, deterministic ids | `AcquireLock`, `ReleaseLock`, `SetScope`, `GetScope`, `Uuid` | `HostCalls.D.cs` |
| Messaging and cron | `Send`, `ScheduleInvoke`, `ScheduleCron`, `DeleteCron`, `ListCrons` | `HostCalls.F.cs` |
| HTTP fetch, side effects, detached runs | `Fetch`, `SideEffect`, `RunDetached` | `HostCalls.G.cs` |
| Waiting for an event a plugin claims | `WaitForEvent` (a `TimeSpan`), `WaitForEventMs`: a dispatch point, resumed with the host's own deadline when an update interrupts it | `HostCalls.Wait.cs` |
| Plugin calls | `PluginCall` (JSON strings), `PluginCall<TRequest, TResponse>` (typed, through your `JsonSerializerContext`), `PluginCallStreaming` | `HostCalls.H.cs` |
| Promises | `CreatePromise`, `AwaitPromise`/`AwaitPromiseMs`, `ResolvePromise`, `RejectPromise` | `HostCalls.Promises.cs` |
| Signals | `AwaitSignals`/`AwaitSignalsMs`, `PollSignal`, `SignalWorkflow` | `HostCalls.Signals.cs` |
| Updates and query state | `SetQueryState`, `RegisterUpdateHandler` (the result is a `JsonResult`), `DispatchUpdates`, `PollUpdate`, `CompleteUpdate` | `HostCalls.Updates.cs`, `JsonResult.cs` |

The table lists methods only; the types they take or return (`RetryPolicy`, `ChildWorkflowOptions`, `ChildResult`, `FetchResponse`,
`CronSchedule`, `SignalResult`, `PromiseResult`, `StreamChunk`, the `ParentClosePolicy` enum and the `WaitForeverMs` and `MaxWaitForEventTimeoutMs` constants) are public too. Re-derive the method set with
`grep -nE '^\s+public [^=()]*\(' packages/cleat-csharp/src/Bindings/*.cs`.

**There is no query-handler registration.** Publish queryable state with `SetQueryState` instead; see
`docs/determinism.md`, "Why there is no `RegisterQueryHandler`". The WIT function `durable-register-query-handler` was removed in cleat#4108.
Published state is how an app finds a run: see
[Find a run by a value it published](../../docs/how-to/find-a-run.md). On a PostgreSQL deployment that runs with
`--encrypt-sensitive-payloads`, the database holds this state sealed, so the worker answers the
`state.<key>=<value>` filter itself over the tenant's most recent runs (`--query-state-search-window`, default
5,000): a [window, not a full search](../../docs/how-to/find-a-run.md#a-deployment-that-seals-payloads-is-searched-in-the-worker-over-a-window)
([cleat#3775](https://github.com/cleat-team/cleat/issues/3775)). A window of `0` makes the filter a `422`.

**Update handlers.** `RegisterUpdateHandler(string name, Func<string, JsonResult?> handler, Func<string, bool>? validator = null)`:
the handler gets the caller's payload as a string and returns the result as a `JsonResult`, or `null` for no result; an exception it throws
rejects the update with its message, and a validator that returns false refuses the payload. There is no typed (`JsonSerializerContext`)
overload for the *payload*, unlike entry points and `PluginCall<TRequest, TResponse>`, so a handler parses the payload itself.

**The result is a `JsonResult`, and bare text does not compile** (cleat#4615): the host fails an update whose result is not a JSON document
(cleat#4611). `JsonResult.Of("done")` is the document `"done"`; `JsonResult.Of(node)` encodes a `JsonNode` (so `Of(true)` and `Of(42)` work);
`JsonResult.Of(value, context)` encodes a typed value through your `JsonSerializerContext` (there is no `Of(object)`: NativeAOT has no
reflection-based JSON); `JsonResult.Raw(text)` checks JSON text you already have and does not encode it again (`Raw("done")` throws an
`ArgumentException` naming the rule); `JsonResult.None` or `null` is no result. `JsonResult` is not a `JsonNode`, on purpose: `JsonNode` has an
implicit conversion from `string`, so `p => "done"` would compile against it and answer the JSON string `"done"`, a different document from the one
written (measured). `Raw` refuses what the host refuses, with the host's nesting limit (10,000 levels; `System.Text.Json`'s default is 64), and
also refuses a string holding a lone surrogate, which the string lowering would otherwise turn into U+FFFD without a word. `Of` writes a lone
surrogate as the six-character escape `\uFFFD` (measured): the host receives a valid document, but not the string the author passed, and `Of` does not refuse it. **Migrating from the `Func<string, string>` overload, which is removed:** a handler that
returned JSON text returns `JsonResult.Raw(text)`; one that built it with `JsonValue.Create(x)!.ToJsonString()` returns `JsonResult.Of(x)`; one that
returned `""` returns `JsonResult.None`. Updates are served at a dispatch point,
not the instant they arrive. `DispatchUpdates()` is called by `SleepMs`, `AwaitChild`, `AwaitSignalsMs`, `AwaitPromiseMs` and `WaitForEventMs` before they
wait, and a workflow can call it itself to serve updates at more points. An illustrative handler (no test builds README snippets):

```csharp
using System.Text.Json.Nodes;

h.RegisterUpdateHandler("set_qty", payload =>
{
    var node = JsonNode.Parse(payload)!;
    node["qty"] = node["qty"]!.GetValue<int>() * 2;
    return JsonResult.Of(node);
});
```

## What is still missing

These are open items on `tiers.yaml` entry `sdk-csharp`, which is the authority, except the last, which is read from the code and is not listed there:

- no NuGet package: the SDK is a source package (see "Where a project can be built");
- a prerelease toolchain, pinned in `toolchain.env` and `toolchain.packages.tsv`;
- no run on a real `cleat-worker` against a database, and MySQL and SQL Server not measured for C#;
- no typed plugin clients (`cleat-gen-plugin` has no C# target);
- no typed update-handler payloads (see above).

## Where a project can be built

As of 2026-11-29 (read from `cmd/cleat/build_csharp.go`, `build.sh` and `build/Cleat.Sdk.props`; not reproduced here):

1. `cleat build --target csharp <project>` finds `packages/cleat-csharp/build.sh` in the nearest ancestor of the working directory,
   then of the `cleat` executable (`findCSharpToolchain`). `CLEAT_CSHARP_DIR=<path to packages/cleat-csharp>` replaces that search.
2. The container mounts one directory at `/mnt`: the nearest ancestor of the project that has a `.git` entry (a worktree's `.git`
   file counts), or the project directory itself if there is none (`csharpMountRoot`). The project imports
   `build/Cleat.Sdk.props` and `Cleat.Sdk.targets` by relative path, and they reach the SDK sources and the WIT file by relative
   path too (`CleatSdkDir`, `CleatWitFile`). Everything the project reaches by relative path must be inside that mounted directory.
3. So the project must sit inside the nearest enclosing git checkout (a nested repository or submodule inside a cleat checkout mounts only the inner one and fails), and that checkout must contain `packages/cleat-csharp/` and `python-sdk/wit/cleat.wit` (a checkout
   of cleat, or your own repository that vendors them), and import the props by a relative path inside it, as
   `examples/csharp-workflow/Cleat.Example.csproj` does. **`CLEAT_CSHARP_DIR` does not lift this**: it only says where `build.sh` is.
   A project outside such a checkout is reported (cleat#4528, observed on 0.6.0) to fail in the container with `MSB4019`, the
   imported project was not found.
4. The container runs as root with the whole mount root writable, so a project's build can modify any file in the enclosing
   checkout. Build only a project you would run.

Mounting the SDK separately from the project, so that a project outside a checkout builds, is a follow-up (cleat#4528).
