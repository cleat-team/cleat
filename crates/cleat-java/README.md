# `cleat-java` -- Java SDK for cleat durable workflows

Java SDK providing the `cleat` package with WASM ABI bindings for writing
durable workflows that compile via [TeaVM](https://teavm.org/) to WebAssembly.

## Installation

**Not published to Maven Central or any other registry** -- `com.cleat` in
`build.gradle.kts` is only this project's internal Gradle group id, there is
no `maven-publish` block, and no artifact exists under that coordinate.
Source-only: clone the repo at a release tag and include `crates/cleat-java`
as a Gradle subproject.

```bash
git clone --branch v0.6.0 --depth 1 https://github.com/cleat-team/cleat cleat-src
```

**`settings.gradle.kts`**:
```kotlin
rootProject.name = "my-workflow"

dependencyResolutionManagement {
    repositories {
        mavenCentral()
    }
}

include(":cleat-java")
project(":cleat-java").projectDir = file("cleat-src/crates/cleat-java")
```

**Your workflow module's `build.gradle.kts`**:
```kotlin
dependencies {
    annotationProcessor(project(":cleat-java"))
    implementation(project(":cleat-java"))
}
```

Clone the latest release tag (`v0.6.0` at the time of writing); the dependency form
does not change between refs. **Do not use a tag before `v0.6.0` if your workflow
handles updates:** on `v0.3.0` through `v0.5.0`, `completeUpdate` passed its arguments
in the wrong order, so no update was ever answered
([#4524](https://github.com/cleat-team/cleat/issues/4524); fixed in `v0.6.0` and on
`develop`).

Verified 2026-09-24 outside a checkout, pinned to a `develop` commit: cloning
and wiring the subproject as above resolved `cleat-java` and ran its
`@CleatEntry` annotation processor against a workflow class in a separate
Gradle module (`gradle :workflow:compileJava` generated
`GreetingWorkflow_hello_Export.java`, `CleatEntryIndex` and `WorkflowEntry`
from the SDK's processor). For complete TeaVM build configuration to take
that module the rest of the way to `.wasm`, see the [Build setup](#build-setup)
section.

## Quick start

Define a workflow by creating a class with a public static method annotated
with `@CleatEntry`. The annotation processor generates WASM export wrappers
automatically.

```java
package com.example;

import cleat.CleatEntry;
import cleat.CleatResult;
import cleat.HostCalls;
import cleat.JsonHelper;

import java.util.HashMap;
import java.util.Map;

public class GreetingWorkflow {

    @CleatEntry
    public static Map<String, Object> hello(HostCalls hc, Map<String, Object> input) {
        String name = String.valueOf(input.get("name"));
        hc.cleatLog("Hello workflow started for " + name);

        Map<String, Object> request = new HashMap<>();
        request.put("name", name);
        CleatResult<String> response = hc.cleatCall(
            "greeter", "Greet", JsonHelper.stringify(request));

        Map<String, Object> result = new HashMap<>();
        if (response.isErr()) {
            result.put("error", response.getError());
            return result;
        }
        hc.cleatLog("Got response: " + response.getValue());
        result.put("greeting", JsonHelper.parse(response.getValue(), Object.class));
        return result;
    }
}
```

### Entry-point parameters and results

An entry point's first parameter is `cleat.HostCalls`. After it come **zero or one**
parameters, and that one receives the **whole payload**; a second parameter is a compile
error ("Combine them into a Map"). Its type must be one of `String`, `Object`, `Map`,
`HashMap`, `List`, `ArrayList`, `int`, `long`, `double`, `float`, `short`, `boolean`, or the
boxed forms of those; any other type, a POJO included, is refused at compile time. So an
entry point that takes structured input takes a `Map<String, Object>` and casts its
fields by hand. A `String` parameter receives a JSON string literal unescaped, and any
other JSON as its raw text.

**Return a `Map` (or a `List`, number or boolean), not a JSON `String`.** The generated
wrapper serialises the return value with `JsonHelper.stringify`, which quotes a `String`,
so a JSON text returned as a `String` reaches the caller double-encoded
(`"{\"status\":\"shipped\"}"` instead of `{"status":"shipped"}`). A POJO return throws
`IllegalArgumentException`, and a `void` entry point returns `{}`.

**Update handlers are the exception:** a handler returns a `JsonResult`, not a `Map`
(`JsonResult.of(map)` encodes a value once; `JsonResult.raw(text)` checks JSON text you
already have). See [Updates](#updates).

The `@CleatEntry` annotation triggers `CleatEntryProcessor`, which generates
WASM export wrappers conforming to the Cleat ABI
`(argsPtr, argsLen, outPtr, maxOutLen) -> i64`. During TeaVM compilation,
the Java bytecode is translated to WebAssembly. On replay, completed calls
return cached results instead of re-executing.

Compile the workflow with Gradle (see [Build setup](#build-setup) for the
`teavm { wasm { ... } }` configuration this requires):

```bash
gradle generateWasm
# Output: build/wasm/workflow.wasm
```

`gradle build` does not invoke `generateWasm` -- run the wasm task
explicitly, or add it as a dependency of `build` in your own `build.gradle`.

## HostCalls overview

The `HostCalls` class wraps all WASM host function imports, grouped by
category. Most methods return a `CleatResult<T>` that encodes success or
failure; some return a plain value or `void`, as each line shows:

A failed host call carries the host's call-error code: `result.getErrorCode()`
is an `Integer` (null on a success and on a failure the SDK made itself; 0 is a
real code), and `result.isRetryable()` is true for the codes the engine marks
retryable (1 timeout, 2 unavailable). `getError()` is still the message.

### Workflow Identity
- `String currentWorkflowId()` -- the current workflow's unique ID
- `String currentRunId()` -- the current run's unique ID

### Time & Random
- `long now()` -- wall-clock time in ms since epoch
- `long random()` -- deterministic random value (same on replay)
- `int version()` -- workflow definition version
- `int minVersion()` -- minimum supported version

### Durable Execution
- `CleatResult<String> cleatCall(String service, String operation, String request)` -- recorded API call
- `CleatResult<String> cleatCallWithRetry(String service, String operation, String requestJSON, RetryPolicy policy)` -- recorded call with a retry policy, the request text sent exactly as given (the five-argument form takes an object and serialises it, so a `String` is sent quoted)
- `boolean cleatSleep(long timeoutSeconds)` -- suspend for a duration (preferred form)
- `boolean cleatSleepMs(long timeoutMs)` -- the same, in milliseconds. On a fresh execution it throws `SuspendSignal` (the generated wrapper handles it); on replay it returns `false`
- `void cleatLog(String message)` -- emit a log message
- `CleatResult<FetchResult> cleatFetch(String method, String url, String headers, String body)` -- durable HTTP fetch
- `CleatResult<Void> cleatSend(String service, String operation, String request)` -- fire-and-forget
- `CleatResult<Void> scheduleInvokeMs(String service, String operation, String request, long delayMs)` -- delayed one-shot invoke
- `void deferPhase(boolean on)` -- tells the host that the code running next is, or is no longer, a defer drain: the low-level bracket `Defer.runDeferred()` already makes around every deferred function, exposed for a program that brackets a drain itself. A supported call, not a test hook, but a low-level one that workflow code should not need. Returns nothing, records no event and takes no step. Pair `deferPhase(true)` with `deferPhase(false)` and call nothing that can suspend between them. Does not touch the SDK's own `Defer.inDeferPhase()` guard. It delegates to `setDeferPhase`, which swallows the call on the JVM with no WASM host, and on a worker that does not export `cleat_defer_phase` ([ABI §2.10a](../../ABI.md#210a-cleat_defer_phase))

The `service` passed to `cleatCall` is a name the worker resolves, from a `--service-endpoints` entry or a declared
service in a `--services-file` ([schema](../../docs/reference/worker-config.md#--services-file),
[grants](../../docs/operations/egress-policy.md#per-tenant-service-grants)); the workflow never supplies an address,
and `cleatCall` is the same either way. A call the declaration refuses, such as one from a tenant not granted a
`"grants": "required"` service, returns a result whose `isErr()` is true before any request is sent.

### Signals & Events
- `CleatResult<AwaitSignalsResult> awaitSignalsMs(String[] signalNames, long timeoutMs)` -- wait for external signals (`awaitSignals` takes seconds)
- `CleatResult<String> waitForEventMs(String pluginName, String functionName, String inputJson, String[] signalNames, long timeoutMs)` -- wait for a plugin event or a signal
- `CleatResult<String> pollSignal(String signalName)` -- non-blocking signal check
- `CleatResult<Boolean> pollCancellation()` -- check for cancellation
- `CleatResult<HostCalls.Cancellation> pollCancellationWithReason()` -- the same, and the reason the host wrote (`getReason()`, `""` when not cancelled)
- `boolean interruptRequested()` -- the soft kill: poll it from a long loop and return when it reads `true`
- `CleatResult<Void> signalWorkflow(String targetRunId, String signalName, String payload)` -- signal another workflow

### Child Workflows
- `CleatResult<String> childWorkflow(String name, String input)` -- start child, returns run ID
- `CleatResult<String> awaitChild(String runId)` -- await a single child
- `CleatResult<String> awaitAllChildren(String[] runIds)` -- await multiple children concurrently

### State & Promises
- `void setQueryState(String key, String value)` -- set externally queryable state. Published state is how an app finds a run: see [Find a run by a value it published](../../docs/how-to/find-a-run.md). On a PostgreSQL deployment that runs with `--encrypt-sensitive-payloads`, the database holds this state sealed, so the worker answers the `state.<key>=<value>` filter itself over the tenant's most recent runs (`--query-state-search-window`, default 5,000): a [window, not a full search](../../docs/how-to/find-a-run.md#a-deployment-that-seals-payloads-is-searched-in-the-worker-over-a-window) ([cleat#3775](https://github.com/cleat-team/cleat/issues/3775)). A window of `0` makes the filter a `422`.
- `CleatResult<String> createPromise(String name)` -- create a durable promise
- `CleatResult<AwaitPromiseResult> awaitPromiseMs(String promiseId, long timeoutMs)` -- await a promise (`awaitPromise` takes seconds)

### Update methods
- `void registerUpdateHandler(String name)` -- register a name with no handler (the request is completed with an error)
- `void registerUpdateHandler(String name, Function<String,JsonResult> handler, Function<String,String> validator)` -- register a handler and its validator; the handler returns a `JsonResult` (`JsonResult.of(value)`, `JsonResult.raw(jsonText)`, or `JsonResult.NONE`), so a handler that returns bare text does not compile
- `void dispatchUpdates()` -- handle every pending update now
- `CleatResult<String> pollUpdate()` -- low level: fetch one pending request
- `CleatResult<Void> completeUpdate(String requestId, String resultJSON, String errMsg)` -- low level: answer one request

See [Updates](#updates).

### Plugin Calls
- `CleatResult<String> pluginCall(String pluginName, String functionName, String input)` -- call a host plugin function

All methods are deterministic and replayed from event history on subsequent
executions. Side effects (calls, sleeps, logs) are recorded in the workflow
event history and replayed consistently.

#### Typed storage calls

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

`valueJson` / `eventJson` contain re-serialized JSON text; absent and JSON null
both decode to empty text. Numeric precision/formatting can differ because Java
uses long/double. Branch on `found` / `tooLarge`. Omitted `next` decodes to `""`
for lists or 0 for reads. (READ:
`src/main/java/cleat/Plugins.java:885-1052`.) See the
[storage how-to](../../docs/how-to/use-plugins.md#durable-storage-from-a-workflow)
for tenant boundaries, caps, quota, replay and oversized-event recovery.

## Updates

An update is a named request that a caller sends to a running workflow; the workflow
validates it, applies it, and answers it. The caller's side (`POST
/api/workflows/:id/update/:name`, reading the answer from the run's promises) is in
[Call an update from your app](../../docs/how-to/call-an-update.md); this section is the
workflow's side.

```java
@CleatEntry(name = "approval")
public static Map<String, Object> approval(HostCalls hc, Map<String, Object> input) {
    Map<String, Object> state = new HashMap<>();   // effectively final, so the lambdas can capture it
    hc.registerUpdateHandler("decide",
        payload -> {                               // runs only if the validator accepted
            Object decision = JsonHelper.parseObject(payload).get("decision");
            state.put("decision", decision);
            Map<String, Object> answer = new HashMap<>();
            answer.put("decision", decision);
            return JsonResult.of(answer);          // a JsonResult: a bare string does not compile
        },
        payload -> {                               // validator: read-only
            Object decision;
            try {
                decision = JsonHelper.parseObject(payload).get("decision");
            } catch (RuntimeException e) {
                return "send an object: {\"decision\": \"approve\"} or {\"decision\": \"reject\"}";
            }
            return "approve".equals(decision) || "reject".equals(decision)
                ? null : "decision must be \"approve\" or \"reject\"";
        });
    while (!state.containsKey("decision")) {
        hc.cleatSleep(5);   // a dispatch point; the loop sees a decision when this slice ends
    }
    Map<String, Object> result = new HashMap<>();
    result.put("decision", state.get("decision"));
    return result;          // an entry point returns a Map
}
```

A caller sends it with `curl -X POST -H 'Content-Type: application/json' --data
'{"decision":"approve"}' -H "Authorization: Bearer $CLEAT_API_KEY" "$CLEAT/api/workflows/$RUN/update/decide"`. A shorter sleep slice
answers the loop sooner and writes more history.

**The handler contract**

- The handler and the validator receive the request body as JSON text. Send an object and
  read it with `JsonHelper.parseObject`, which throws on any other JSON (a `null` or empty body gives an empty map).
- **The handler returns a `JsonResult`** (cleat#4615). `JsonResult.of(value)` encodes a
  value once (`String`, `Map`, `List`, `Boolean`, `Number` or `null`; `of("done")` is the
  JSON string `"done"`), `JsonResult.raw(text)` checks JSON text you already have and does
  not encode it again (`raw("done")` throws `IllegalArgumentException` at that line, because
  `done` is not JSON), and `JsonResult.NONE` (or returning `null`) is no result. The
  caller's promise result is stored as JSON, and the host fails an update whose result is
  not a JSON document, so a handler that returns bare text does not compile. A no-result
  handler resolves the caller's promise with `null`. Moving from earlier releases: a handler
  that returned JSON text wraps it in `JsonResult.raw(...)`, and one that returned
  `JsonHelper.stringify(value)` returns `JsonResult.of(value)`. What each earlier release
  did with a result that was not JSON is in
  [Call an update from your app](../../docs/how-to/call-an-update.md#return-an-answer-the-caller-can-use).
- The validator runs first and must be read-only. Return `null` or `""` to accept; any
  other string refuses the request, and that string becomes the caller's `error_msg`
  verbatim. The handler does not run.
- To reject from the handler, throw a `RuntimeException` **with a message**; the message
  becomes `error_msg`. A name with no registered handler is completed with
  `cleat: no update handler registered for "<name>"`.

**When it runs.** An update is handled at the next dispatch point, not when it arrives. In
Java the dispatch points are `cleatSleep`/`cleatSleepMs`, `awaitSignals`/`awaitSignalsMs`,
`awaitChild`, `awaitPromise`/`awaitPromiseMs`, `waitForEvent`/`waitForEventMs`, and a hand call to
`dispatchUpdates()`; each drains every pending update, in order, before it suspends.
`awaitAllChildren` is **not** a dispatch point. `waitForEventMs` dispatches before it waits.
On a worker of this release, an update that arrives while the run is suspended inside one of
the wait's slices is handled at the wake that follows it, and the wait then goes on to the
deadline it was first given ([cleat#4539](https://github.com/cleat-team/cleat/issues/4539)).
An update that is already pending at the instant a slice expires is handled at that wake
too, on a worker of this release (the engine's check F, cleat#4746: measured there with a Go
and a cgo guest; read, not measured, with a Java guest).
The held-wait exception described for other SDKs does not arise here, because the worker holds
only Go, Python and C# runs in memory, never a Java one. A workflow that calls
`waitForEvent`/`waitForEventMs` and is built with this SDK imports
`cleat_wait_for_event_resumable`, so it needs a worker of this release or later; one built
with an earlier SDK links only `cleat_wait_for_event` and keeps the old behaviour. A run suspended in a
dispatching wait is woken by an update, handles it, and keeps the wait's original
deadline, so a `while (!decided) hc.cleatSleep(N)` loop sees the decision when the current
slice ends, up to `N` seconds later. On a `v0.6.0` worker an update that arrives during a
long wait is not handled until the wait ends
([cleat#4511](https://github.com/cleat-team/cleat/issues/4511)).

**Low level.** `pollUpdate` and `completeUpdate` are what `dispatchUpdates` is built from.
Prefer `dispatchUpdates`, which cannot forget to complete a request.

**What was measured.** On 2026-11-29 the `approval` example above was built with
`cleat build --target java`, deployed to a worker on a fresh PostgreSQL 16 database, and
sent `{"decision":"maybe"}`, then `{"decision":"approve"}`. The first promise was
`rejected` with `error_msg` `decision must be "approve" or "reject"`; the second was
`resolved` with result `{"decision":"approve"}`, and the run finished with
`{"decision":"approve"}`. A variant whose handler returned the bare `"approved"` left its
promise `pending` and logged the settle refusal (`invalid input syntax for type json`),
and a second request with the same name got `409 update_already_pending`. That was a
`v0.6.0` worker and handlers that returned `String`; from `0.6.1` the host fails such an
update with a message instead, and from this change it does not compile in Java. The
example's handler returned `JsonHelper.stringify(answer)` then and returns
`JsonResult.of(answer)` now, which is the same text; that run was not repeated.

## TeaVM constraints

TeaVM's WASM backend translates Java bytecode to WebAssembly, but does not
support the full JVM standard library.  Key constraints:

### No `java.util.regex`

The `java.util.regex` package is not available in TeaVM's WASM target.  This
means `String.replace(CharSequence, CharSequence)` compiles to a
`java.util.regex.Pattern` under the hood and **must be avoided**.

**Safe alternatives for string manipulation:**

```java
// BAD -- compiles to Pattern (runtime error):
String result = input.replace("old", "new");

// GOOD -- manual char-by-char iteration:
StringBuilder sb = new StringBuilder(input.length());
for (int i = 0; i < input.length(); i++) {
    char c = input.charAt(i);
    if (c == 'o' && input.startsWith("old", i)) {
        sb.append("new");
        i += 2; // skip "old"
    } else {
        sb.append(c);
    }
}
```

### Limited reflection support

TeaVM does not support `java.lang.reflect`, dynamic class loading, or
proxies.  JSON serialization libraries that rely on reflection (Jackson, Gson)
will not work.  Use the built-in `JsonHelper` class for JSON I/O, which
operates on raw string values with manual parsing.

### No `java.util.concurrent`

TeaVM's WASM target is single-threaded.  Classes from `java.util.concurrent`
(thread pools, locks, atomics, concurrent collections) are either unavailable
or behave unexpectedly.  Cleat workflows are inherently single-threaded and
deterministic, so synchronization is not needed.

## Build setup

The annotation processor (`CleatEntryProcessor`) must run during compilation.
It generates WASM export wrapper classes for each method annotated with
`@CleatEntry`, plus the `CleatEntryIndex` aggregator and `WorkflowEntry`
analysis root.  The processor is registered via
`META-INF/services/javax.annotation.processing.Processor`.

### Single-project setup

Since `cleat-java` is not published (see [Installation](#installation)), a
genuinely single-`settings.gradle` project cannot declare it as an ordinary
`implementation "com.cleat:cleat-java"` dependency the way the pre-2026-09-24
version of this section implied. Use a Gradle **composite build**
(`includeBuild`) instead: it substitutes `com.cleat:cleat-java` with the
git-cloned project by matching group/name, without pulling `cleat-java` into
this project's own `settings.gradle`/`include(...)` graph the way
[Multi-project setup](#multi-project-setup) does.

```bash
git clone --branch v0.6.0 --depth 1 https://github.com/cleat-team/cleat cleat-src
```

**`settings.gradle`**:
```gradle
rootProject.name = 'my-workflow'
includeBuild('cleat-src/crates/cleat-java')
```

**`build.gradle`**:
```gradle
buildscript {
    repositories { mavenCentral() }
    dependencies {
        classpath 'org.teavm:teavm-gradle-plugin:0.10.2'
    }
}

apply plugin: "java"
apply plugin: "org.teavm"

repositories { mavenCentral() }

dependencies {
    annotationProcessor "com.cleat:cleat-java"
    implementation "com.cleat:cleat-java"
    implementation "org.teavm:teavm-classlib:0.10.2"
    implementation "org.teavm:teavm-jso-apis:0.10.2"
}

teavm {
    wasm {
        mainClass = "cleat.WorkflowEntry"
        targetFileName = "workflow.wasm"
        outputDir = layout.buildDirectory
        optimization = org.teavm.gradle.api.OptimizationLevel.BALANCED
    }
}
```

The `teavm { }` extension in `org.teavm:teavm-gradle-plugin:0.10.2` has no
top-level `mainClass`/`fileName`/`targetType`/`optimizationLevel`/`obfuscated`
properties -- those were a pre-0.10 shape that no longer exists. Per-target
settings (`mainClass`, `targetFileName`, `outputDir`, `optimization`, and
others) live inside a nested `wasm { }` block (`js { }`, `wasi { }` and
`c { }` also exist, for the plugin's other targets); `optimization` takes the
`org.teavm.gradle.api.OptimizationLevel` enum (`NONE`, `BALANCED`,
`AGGRESSIVE`), not a string; there is no `obfuscated` property in this
version. Confirmed by decompiling `teavm-gradle-plugin-0.10.2.jar`'s
`org.teavm.gradle.api.TeaVM*Configuration` interfaces with `javap`.

Run `gradle generateWasm` (not `gradle build`, which does not invoke the wasm
task) -- output lands at `build/wasm/workflow.wasm`, matching the path the
Quick Start section above already documents.

### Multi-project setup

When the SDK is included as a Gradle subproject (recommended for real workflows),
use the `apply false` pattern in the root project to avoid plugin version
conflicts between the SDK's buildscript and the root project:

**Root `settings.gradle.kts`**: same form as [Installation](#installation)
above -- `projectDir` points at `crates/cleat-java` inside a checkout, cloned
at a release tag when building outside the cleat repo itself:

```kotlin
rootProject.name = "my-workflow"
include(":cleat-java")
project(":cleat-java").projectDir = file("cleat-src/crates/cleat-java")
```

**Root `build.gradle.kts`** (applies `org.teavm` plugin without loading it):
```kotlin
plugins {
    id("org.teavm") version "0.10.2" apply false
}
```

**Workflow subproject `build.gradle.kts`**:
```kotlin
plugins {
    java                      // required before org.teavm can configure itself
    id("org.teavm")           // resolved from the root project
}

dependencies {
    // SDK as annotation processor (generates export wrappers):
    annotationProcessor(project(":cleat-java"))

    // SDK as compile dependency (HostCalls, Memory, etc.):
    implementation(project(":cleat-java"))
}

teavm {
    wasm {
        mainClass.set("cleat.WorkflowEntry")
        targetFileName.set("workflow.wasm")
        outputDir.set(layout.buildDirectory)
        optimization.set(org.teavm.gradle.api.OptimizationLevel.BALANCED)
    }
}
```

Without `java` applied first, `org.teavm` fails to configure with
`Configuration with name 'testImplementation' not found` -- TeaVM's plugin
wires into the Java source sets and needs them to already exist. Run `gradle
:workflow:generateWasm` (see [Build setup](#build-setup) above for why not
plain `build`).

The `cleat-java` subproject itself declares the `org.teavm` plugin and TeaVM
dependencies in its own `build.gradle`/`build.gradle.kts`.  The `apply false`
pattern ensures the plugin classpath is resolved only once, at the root level.

### Gradle and JDK versions

`examples/java-workflow` ships a Gradle **7.6.4** wrapper (`gradlew`); `crates/cleat-java`
and `examples/saga-java-port` ship none. `cleat build --target java` runs the project's
`gradlew` if it has one, and otherwise `gradle` from `PATH`. CI builds the example on JDK
17, because Gradle 7.6.4 failed on JDK 26.0.1 (measured in CI; JDK 25 is inferred)
([cleat#3499](https://github.com/cleat-team/cleat/issues/3499)).

Measured 2026-11-29 on OpenJDK 17.0.19, in projects **outside** a cleat checkout that point
at one by **absolute** path (an absolute `includeBuild(...)` in the single-project form, an
absolute `projectDir` in the multi-project form):

| form | Gradle 7.6.4 (wrapper) | Gradle 9.6.0 (Homebrew) |
|---|---|---|
| [single-project](#single-project-setup) (`buildscript` classpath) | `generateWasm` built | `generateWasm` built |
| [multi-project](#multi-project-setup) (`plugins { id("org.teavm") }`) | `generateWasm` built | `generateWasm` built |

So a composite build can point at a checkout by an absolute path from outside it, and both
plugin forms built in the configurations above. The pre-0.10 `teavm { mainClass = ... }`
shape, outside a `wasm { }` block, fails with `Unresolved reference: mainClass`; that is
what `examples/saga-java-port/ISSUES.md` records.

### Build warnings

Every build prints three warnings of the form `File for type
'cleat.generated.CleatDeferRunner' created in the last round will not be subject to
annotation processing` (the others name `cleat.generated.CleatEntryIndex` and
`cleat.WorkflowEntry`). They come from the SDK's own processor generating those files,
and they are harmless. Silencing them needs a change in `CleatEntryProcessor`.

## Tree-shaking

TeaVM's WASM compiler performs dead-code elimination.  Generated `@Export`
classes (produced by `CleatEntryProcessor`) must be preserved -- they are
the WASM entry points.  The SDK's annotation processor generates
`cleat.generated.CleatEntryIndex` which references all generated `@Export`
classes via `Class<?>[]`.  The `cleat.WorkflowEntry` analysis root (also
generated) holds a static reference to `CleatEntryIndex.WRAPPER_CLASSES`,
keeping the entire export chain alive through the tree-shaker's reachability
analysis.

If you need to preserve additional classes manually, use the `preservedClasses`
property inside your `teavm` block's `wasm { }` target (it lives on
`TeaVMCommonConfiguration`, shared by every target, not on `teavm { }`
directly -- see [Build setup](#build-setup)):

```gradle
teavm {
    wasm {
        preservedClasses = [
            "com.example.MyWorkflow_processOrder_Export",
            "com.example.MyWorkflow_cancelOrder_Export",
        ]
    }
}
```

Note: The `preservedClasses` option is a fallback.  The auto-generated
`CleatEntryIndex`/`WorkflowEntry` mechanism handles tree-shaking
automatically for all methods annotated with `@CleatEntry`.

## Detailed constraint notes

### String.replace(CharSequence, CharSequence) compiles to Pattern

TeaVM's WASM backend maps `String.replace(CharSequence, CharSequence)` to
`java.util.regex.Pattern`, which is **not available** on the WASM target.

This means:

```java
// BAD -- will fail at runtime with NoClassDefFoundError for Pattern:
String result = input.replace("old", "new");

// BAD -- replaceAll and replaceFirst also use Pattern:
String result = input.replaceAll("[a-z]", "x");
String result = input.replaceFirst("foo", "bar");
```

**Safe workaround** -- character-by-character iteration with `StringBuilder`:

```java
public static String replaceLiteral(String input, String from, String to) {
    if (from == null || from.isEmpty()) {
        return input;
    }
    StringBuilder sb = new StringBuilder(input.length());
    for (int i = 0; i < input.length(); i++) {
        if (input.startsWith(from, i)) {
            sb.append(to);
            i += from.length() - 1;
        } else {
            sb.append(input.charAt(i));
        }
    }
    return sb.toString();
}
```

This is a **fundamental WASM target limitation**: TeaVM's WASM backend does
not include the `java.util.regex` library classes. Any code that transitively
depends on regex will fail at runtime. Always verify string-manipulation code
compiles under TeaVM with `./gradlew classes`.

### Query state is written by the workflow and read from outside

`setQueryState(key, value)` is write-only from the guest: `HostCalls` has no method that
reads query state back. External clients read it through the REST API, one key at a time
with `GET /api/workflows/:id/query?key=<key>` (`{"key":"...","value":"..."}`), or every
published key by leaving `key` out (`{"state":{...}}`). (`handleGetQueryState` in
`cmd/cleat-worker/server.go`.)

For workflow-internal state, use local variables: they are rebuilt on replay.

```
workflow                         host                          external client
    |                              |                                |
    |--- setQueryState("status") ->|                                |
    |                              |                                |
    |                              |--- GET /api/workflows/{id}/query?key=status
    |                              |<- {"key":"status","value":"active"}
```

## Known limitations

| Feature | Status | Workaround |
|---------|--------|------------|
| `JsonHelper.parse()` custom types | Throws `UnsupportedOperationException` | Handles `String`, Integer, Long, Double, Boolean, Map, List and Object; use `parseObject` / `Map` and cast |
| Reading query state | `setQueryState` is write-only from the guest | See [Query state is written by the workflow and read from outside](#query-state-is-written-by-the-workflow-and-read-from-outside) |
| `String.replace(CharSequence, CharSequence)` | Compiles to `java.util.regex.Pattern` | See [Detailed constraint notes](#detailed-constraint-notes) above |
| `java.util.regex` | Unavailable | Avoid; use manual string matching |
| Dynamic class loading / reflection | Unavailable | Use concrete types; `JsonHelper` does manual field extraction |
| Concurrent collections | Unavailable | Not needed (single-threaded WASM execution) |
