# Cleat WASM ABI Specification

This document defines the exact WebAssembly contract between workflow modules and the cleat host runtime. Any language that compiles to WASM and conforms to this ABI can produce workflow modules that run on the cleat host.

## Version

ABI version: 1 — the value of `CurrentABIVersion` in `wasm/metadata.go`, stamped into every
compiled workflow and used to gate redeploy compatibility in `engine/version_compat.go`.
The ABI is versioned separately from the workflow definition version. A worker implements
`CurrentABIVersion`; a module stamped with a newer ABI is not refused, so a rolling upgrade can deploy first. The worker warns when it runs one (`warnIfModuleWantsANewerABI`), and a module that imports a host function that worker lacks fails when it is instantiated.

> This document previously claimed version 4, and its changelog below claimed 5. Neither
> was ever the shipped value. If you change `CurrentABIVersion`, change it here too.

---

## 1. Export Convention

Every workflow entry point must be exported from the WASM module with the following signature:

```
(func $entry_point_name (param i32 i32 i32 i32) (result i64))
```

Or in C/Rust notation:
```c
int64_t entry_point_name(const uint8_t* args_ptr, uint32_t args_len,
                          uint8_t* out_ptr, uint32_t max_out_len);
```

### Parameters

| WASM Param | Type | Description |
|---|---|---|
| `args_ptr` | `i32` | Pointer to input JSON in linear memory |
| `args_len` | `i32` | Byte length of input JSON |
| `out_ptr` | `i32` | Pointer to output buffer in linear memory |
| `max_out_len` | `i32` | Capacity of output buffer (1048576 bytes) |

### Return value (i64 packed)

| Bits | Meaning |
|---|---|
| 0-31 | Error code. 0 = success, non-zero = error |
| 32-63 | Actual number of bytes written to `out_ptr` |

### Suspension sentinel

If the workflow needs to suspend (e.g., for a timer or signal), the export returns the sentinel value:

```
0x4000000000000000  (1 << 62)
```

The host must check for this value before decoding the normal result. Suspension is not an error — the host will resume the workflow later by calling the export again with the same input and full event history.

**After a suspension the host refuses fresh work (cleat#4285).** A suspended execution is meant to stop, and a guest is told to. A guest that does not (its SDK returned the suspension as an ordinary value, or the guest caught the exception or discarded the error) goes on making calls, and every such call is recorded after the pending await and runs again when the workflow resumes. So once an execution has suspended, any host call that would start fresh work is **refused**: it runs nothing, records nothing, leaves the first suspension in place, and returns the word that call's own decoder already recognises. The word is the call's own:

| call | answers once the execution has suspended |
|---|---|
| `cleat_await_child`, `cleat_await_all_children`, `cleat_await_any_child` | `0x4000000000000000` (`1 << 62`), the word they return while a child runs |
| `cleat_sleep` | its own suspend status |
| `cleat_list_crons` | an ordinary error result: `the workflow has suspended; this call was not run` |
| `cleat_release_lock`, `cleat_register_update_handler` | the ordinary error code `1` |
| every other call that records or runs something (service calls, plugin calls, child workflows, `cleat_side_effect`, locks, signals, updates, `cleat_continue_as_new`, and the rest) | the stop word `1 << 31`, which those calls' decoders already test first |

Reads that start nothing (`cleat_now`, `cleat_random`, `cleat_uuid`, the polls, the JSON helpers, version and id reads, query state) are not refused. A **defer drain is exempt** when the host runs it, and when the guest runs its own and reports it with `cleat_defer_phase` **only if that drain began before the suspension** (a cleanup in progress whose body awaited a child) **or the suspension is a `cleat_continue_as_new`** (the end of the run, whose defers must run). This exemption is an engine permission, not a licence for the SDK: it does not let an SDK continue a guest drain past a body whose suspension signal ended it ([§2.10c](#210c-a-defer-body-that-suspends), R1). The case it exists for was O1, a cleanup whose body awaited a child and was answered with a value; cleat#5185 closed that (the await answers `err(suspended)` and R1 stops the drain), and the exemption now covers a drain already in progress whose body swallows its suspension and calls again (O2). A drain that begins **after** a wait suspension is not exempt: it is an SDK wrapper running the defers because the guest swallowed the suspension, and its calls are refused like any other. A suspended workflow has not exited, so its cleanup is still pending and runs when the workflow ends. Nothing in this changes what a well-behaved guest sees, because it has already returned.

### Input/Output format

All arguments are JSON-serialized into a single object. The export function deserializes them, calls the workflow logic, and writes the result as JSON into the output buffer.

**The result contract: an entry point returns a string containing a JSON-encoded
object.**

Stated this way on purpose. There is no "object" at this boundary — it carries a
length and a byte range — so "return an object" is a per-language notion the ABI
cannot express, and every SDK that tried to express it invented a different
answer. A string containing a JSON object is the same rule for Go, Rust, Java
and Python.

The consequence for an SDK: the returned string **is** the serialized form, not a
value awaiting serialization. Re-encoding it produces a JSON string containing
JSON (`"{\"ok\":true}"`), which is valid JSON and therefore passes every naive
check, while no consumer can read it without unwrapping first. Three SDKs shipped
that bug independently.

The host reports a result that is valid JSON but not an object
(`engine.coerceResultJSON`). It stores it rather than discarding it — a storable
result should not be destroyed, and workflows predating this contract return
scalars — but the violation is no longer silent.

Two things this contract does not yet reach, recorded rather than implied:

* **Go has no typed-result path.** It has no equivalent of the `Map<String, Object>`
  return that fixed Java (#455) or the serde struct that satisfies it in Rust, so a Go
  workflow hand-builds its result JSON — see `testdata/basic/order.go`'s
  `fmt.Sprintf(`{"tracking_id":%q}`, trackingID)` — and nothing enforces the contract at
  the type level. The language most likely to be assumed correct has the weakest
  enforcement.
* `tiers.yaml`'s `sdk-java` entry carries the full account of how this was diagnosed,
  including the detail that converting the result to a `Map` too eagerly regressed a
  numeric field into a string. Worth reading before changing any SDK's return handling.

**Input example** (for a Go `func PlaceOrder(h HostCalls, userID string, cart []CartItem) (string, error)`):
```json
{"UserID":"user-42","Cart":[{"SKU":"SKU-001","Quantity":2}]}
```

**Output example** (success):
```json
{"tracking_id":"TRACK-123456"}
```

**Output example** (error):
The function returns error code 1 in bits 0-31, and the output buffer contains:
```json
{"error":"payment failed: insufficient funds"}
```

---

## 2. Host Function Imports

All host functions are imported from the `"env"` WASM module. Every function returns `i64` with a bit-packed result. Strings cross the boundary as `(ptr: i32, len: i32)` pairs — input strings use `(ptr, actual_len)`, output buffers use `(out_ptr, max_len)` where the host writes the result and returns the actual length in the packed result.

### Core workflow calls

#### 2.1 `cleat_call`

Make a recorded API call to an external service.

```
(func (import "env" "cleat_call")
  (param i32 i32 i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `service_ptr` | `i32` | Service name pointer |
| `service_len` | `i32` | Service name length |
| `operation_ptr` | `i32` | Operation name pointer |
| `operation_len` | `i32` | Operation name length |
| `request_ptr` | `i32` | Request JSON pointer |
| `request_len` | `i32` | Request JSON length |
| `response_ptr` | `i32` | Output buffer for response |
| `response_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-7 | `errCode` — 0 = success, 1 = error, 7 = output truncated (§ "Output truncation"), 8 = output write failed (§ "Output write failure") |
| 8-39 | `callErrorCode` — 0 when errCode is 0 or 1; otherwise classifies the failure (§§ "Output truncation", "Retry refusal", "Output write failure" below document which values are in use) |
| 40-63 | `responseLen` — bytes written to response buffer |

If `errCode == 0`, the response buffer contains valid JSON. If `errCode == 1`, the response buffer contains an error message string.

##### Stop sentinel — check this before decoding any field

If **bit 31** is set, the word is not a result. It is the host telling the guest to stop and
unwind without doing new work, and the SDK must propagate a suspend exactly as it does for
`cleat_await_child` (§1) rather than decoding the fields.

```
0x0000000080000000  (1 << 31)
```

The host emits it for a call made by the workflow body during a *defer segment* — a replay whose
only purpose is to run an already-terminated workflow's outstanding defers. Calls made by the
defer bodies themselves are **not** stopped, so an SDK must not treat the sentinel as "this
workflow is over"; it means "this call must not happen".

**The same bit, on every host call that can start fresh work.** It is not specific to
`cleat_call`:

**The host calls in this table can return it, in six result layouts.** The last column is the one an SDK
acts on: it names the field bit 31 lands inside, which is the field a decoder misreads if it
fills its fields before testing the sentinel.

| host call | result layout | bit 31 lands in |
|---|---|---|
| `cleat_call`, `cleat_call_retry`, `cleat_call_heartbeat`, `plugin_call`, `plugin_call_streaming`, `cleat_wait_for_event`, `cleat_wait_for_event_resumable` | `responseLen` 40-63, `callErrorCode` 8-39, `errCode` 0-7 | `callErrorCode` |
| `cleat_child_workflow`, `cleat_child_workflow_with_options`, `cleat_side_effect`, `cleat_side_effect_recorded`, `cleat_fetch`, `cleat_schedule_cron`, `cleat_start_detached`, `cleat_create_promise`, `cleat_set_scope` | upper field 32-63, `errCode` 0-31 | `errCode` (top bit) |
| `cleat_await_signals` | `sigNameLen` 48-63, `payloadLen` 32-47, `timedOut` 16-31, `errCode` 0-15 | `timedOut` |
| `cleat_await_promise` | `resultLen` 32-63, `timedOut` 16-31, `errCode` 0-15 | `timedOut` |
| `cleat_send`, `cleat_schedule_invoke`, `cleat_signal_workflow`, `cleat_run_detached`, `cleat_complete_update`, `cleat_delete_cron`, `cleat_continue_as_new`, `cleat_continue_as_new_versioned`, `cleat_resolve_promise`, `cleat_reject_promise` | `errCode` 0-31 | `errCode` (top bit) |
| `cleat_poll_update` | `written` 32-63, `found` bit 8, `errCode` 0-7 | no field |
| `cleat_acquire_lock` | `acquired` bit 8, `errCode` 0-7 | no field |

Most of these layouts put bit 31 inside a live field, so "check the sentinel first" is load
bearing for almost every call in the table, not just for `cleat_await_signals`. `cleat_await_promise`
returns it from a fresh await that has to wait, and before cleat#3383 it returned the timed-out
word instead, which no SDK could tell from a genuine timeout.

The two `no field` rows are not exceptions to the rule. Bit 31 being unoccupied there is a
property of today's layouts, not a guarantee to decode against — and both calls still return the
sentinel, so a guest that skips the check runs on past a stop regardless of which field it read.

`cleat_sleep` is deliberately absent. Its 56-bit duration field covers bit 31, and it needs no
sentinel: a sleeping guest already suspends through its status byte before any fresh call. That
is the seventh layout, and `engine/memory.go` states the window over the other six for exactly
this reason.

**Re-derive the call list rather than trusting this table** — it is a property of the engine, and
this table is a copy of it. The rows above were reconstructed this way on 2026-09-07, when the
table listed seven calls in four layouts and named two of them by a binding name no guest can
import (see the changelog row for this date):

    # every host call that can return the sentinel, by WASM import name
    python3 - <<'EOF'
    import re, glob
    bodies = {}
    for f in glob.glob('engine/*.go'):
        if f.endswith('_test.go'): continue
        t = open(f).read()
        for m in re.finditer(r'^func \(s \*execSession\) ([A-Za-z_]\w*)\(', t, re.M):
            nxt = re.search(r'^func ', t[m.end():], re.M)
            bodies[m.group(1)] = t[m.start(): m.end() + (nxt.start() if nxt else len(t))]
    # Transitive, and that is not a refinement -- it is the difference between
    # 18 and 16. cleat_child_workflow and cleat_child_workflow_with_options
    # return the sentinel only through childWorkflowWithVersion, so a scan that
    # reads one level of body misses both and reports a clean 16.
    sites = {n for n, b in bodies.items() if 'callSuspendSentinel' in b}
    changed = True
    while changed:
        changed = False
        for n, b in bodies.items():
            if n not in sites and set(re.findall(r's\.([A-Za-z_]\w*)\(', b)) & sites:
                sites.add(n); changed = True
    src = open('engine/imports.go').read()
    for b in src.split('NewFunctionBuilder()')[1:]:
        e = re.search(r'\.Export\("([^"]+)"\)', b)
        if e and set(re.findall(r'\.([A-Za-z_]\w*)\(', b[:e.start()])) & sites:
            print(e.group(1))
    EOF

`cleat_sleep` is the negative control and must not appear (UNRELIABLE as of 2026-12-31: the closure now reaches `(*execSession).step`, so the block prints 39 imports including `cleat_sleep`, and this table was extended by hand for cleat#4101); `cleat_call_heartbeat` is the
known-positive, and deleting the sentinel from `DurableCallWithHeartbeat` must remove it from the output.

The transitive closure is what puts `cleat_start_detached` on the list (cleat#1154): its
`StartDetached` reaches `callSuspendSentinel` only through the shared `runDetached` body, exactly
as the two child-workflow calls reach it through `childWorkflowWithVersion`. A one-level scan
misses all three.

**Check the sentinel before reading any field, not after.** This is a hard ordering requirement,
not a style preference. In the `cleat_await_signals` layout bit 31 falls inside the timed-out
field, which SDKs read as `(result >> 16) & 0xFFFF != 0` — so a decoder that fills its fields
first sees an ordinary *timeout*, returns normally, and the guest runs on past a stop it was
told about.

**Test it with a mask (`result & (1 << 31)`), not equality.** The host currently emits exactly
`1 << 31` with every other field zero, so a whole-word comparison also works today, but these
are payload-carrying words and the mask is the form that stays correct.

Note this is a *different* bit from the `1 << 62` used by the workflow-export return and by
`cleat_await_child`, and a different bit from the `1 << 39` earlier revisions of this document
specified. Bit 62 is a 1 GiB length in the 32-bit-length layouts and 4 MiB in `cleat_call`'s,
both reachable, since the host's buffer limits are operator-settable with no upper bound. Bit 39
is free in `cleat_call`'s layout only: in the run-ID layouts it means a 128-byte run ID, an
ordinary value. **Bit 31 is the only region free across all six** — bits 17-31 are, and bit 31 is
the one used.

An SDK that does not implement this reads the sentinel as an ordinary result — an empty
*successful* response from `cleat_call`, a *timeout* from `cleat_await_signals` — and will
silently continue past the stop. The host therefore refuses to run a defer segment for any guest
language not known to decode it.

##### Output truncation — `errCode` 7, on every call that writes a value

**Added 2026-09-12, cleat#1312.**

When the host has more to write than the guest's output buffer can hold, it writes the prefix and
returns an error result classified as truncation:

| field | value |
|---|---|
| `errCode` (0-7) | `7` — `OutputTruncated`; the call **failed** |
| `callErrorCode` (8-15), durable-call layouts only | `7` — `OutputTruncated` |
| the output buffer | holds a **prefix** of the value; do not use it |

**Before this the truncation was invisible.** `writeResult` cut the value to `maxLen` and returned
only how many bytes it had written — never how many there were — so a truncated response and a
genuinely short one were the same observation from the guest. The usual symptom was a JSON
unmarshal error pointing at the response body, which sends the author to debug the service they
called.

**Why `7` in both fields rather than a value in each.** A guest recognising this failure would
otherwise have to know which result layout it was decoding first. Seven is free in both spaces: the
simple-result `errCode` byte uses 0, 1, 3, 4 and 5, and `guestCallErrorCodes` ends at 6 with
`RetryPolicyTooLong`.

**Why a classification and not a sentinel bit** — the same reasoning as retry refusal below, and it
applies more strongly. Truncation can come from *any* call that writes a value, so a bit would need
to be free in every layout, which is the constraint that made the stop sentinel expensive. An SDK
that does not know code 7 reads a generic call error and fails loudly, rather than proceeding on a
prefix.

**`OutputTruncated` must be non-retryable.** Re-issuing the identical call with the identical buffer
fails identically. The remedy is a larger buffer or a smaller payload, and both belong to the
caller.

**The prefix is still written, deliberately.** A host call site that has not been taught to
propagate the code behaves exactly as it did before, so introducing the signal could not itself
change what any guest received.

##### Output write failure — `errCode` 8, on every call that writes a value

**Added 2026-10-08, cleat#3207.**

Truncation above assumes the host could write *something*. When it cannot write anything at
all — the wasmtime raw-buffer path's bounds check rejects a `ptr`/length past the end of the
guest's own linear memory, or the wazero path's `mem.Write` itself reports out-of-bounds — the
host returns an error result classified distinctly from truncation:

| field | value |
|---|---|
| `errCode` (0-7) | `8` — `OutputWriteFailed`; the call **failed** |
| `callErrorCode` (8-15), durable-call layouts only | `8` — `OutputWriteFailed` |
| the output buffer | holds **nothing usable** — unlike truncation, there is no prefix |

**Before this the failure was invisible, and worse than truncation's was.** `writeOut` mapped
every write error that was not a recognised truncation onto `errCode` 0 — success — because the
code only checked for the one error shape it knew. The call itself may have genuinely run on the
host side: for a call like `cleat_child_workflow`, the child's run ID was correctly created and
recorded in `event_history`, and the guest still decoded an empty string with a SUCCESS code.
Found building the Java agent client (cleat#2978), where TeaVM's own linear memory had not yet
grown past the ABI's fixed output region at the moment of the host's first call.

**Why `8` in both fields, for the same reason `7` is.** Free in both the simple-result `errCode`
byte and `cleat.CallErrorCode`'s enum — a guest recognising this failure needs no prior knowledge
of which result layout it is decoding.

**`OutputWriteFailed` must be non-retryable, and for a different reason than `OutputTruncated`
is.** Re-issuing the identical call does not fail identically here — the underlying call may have
already happened and recorded a real effect, so retrying risks a duplicate side effect rather than
a second harmless attempt. The guest's obligation is the same posture as a cancelled or
presumed-lost run: treat the outcome as unknown and fail the step, not as a transient miss to
retry.

**Nothing is written, deliberately, unlike truncation's prefix.** `writeResult` already forces its
returned byte count to 0 on every path that produces this error; `writeOut` forces it again
regardless, because the point of this code is that there is nothing in the output buffer worth a
guest trusting.

##### Retry refusal — `cleat_call_retry` only, and NOT a sentinel bit

**Decided 2026-09-03, IMPROVEMENT-PLAN §3.94 step 1; implemented 2026-09-03 in step 4.**

The host side is `execSession.DurableCallWithRetry` (`engine/durablecalls.go`), which refuses
after the stop-sentinel check and after the replay return — the ordering below is not advice,
it is what that function does. The Go SDK decodes it in `DurableCallWithOptions` and the Rust
SDK as `CallError::RetryPolicyTooLong`; both fall back to their suspending loop.

When the host declines to run a retry policy because the policy's total backoff exceeds the
tenant's host-retry budget, it returns an ordinary error result carrying a **new
`callErrorCode` classification**, not a new sentinel bit:

| field | value |
|---|---|
| `errCode` (0-7) | non-zero — this *is* an error result |
| `callErrorCode` (8-15) | `6` — `RetryPolicyTooLong` |
| `responseLen` (40-63) | the refusal message, as with any call error |

The guest's obligation is to **retry the call itself**, with its own loop, backing off with a
durable sleep between attempts. The host records **no event** for a refusal, so replay sees
nothing and the guest has not consumed an attempt — the same "refuse rather than half-do it"
shape as the event-cap refusal.

**Why a classification and not a bit, given §3.84 just established a sentinel on this exact
layout.** The deciding question is what an SDK that has *not* implemented this does, because
already-deployed guest modules cannot be upgraded in step with the host:

| encoding | an SDK that does not know it |
|---|---|
| new sentinel bit, `errCode = 0` | reads a **successful** empty response and runs on with a bogus result — silently wrong |
| new sentinel bit, `errCode != 0` | a generic call error — but then the bit adds nothing the classification does not |
| **new `callErrorCode`** | a generic call error: the workflow **fails loudly** rather than proceeding on garbage |

So the bit is either unsafe or redundant. The classification is also the documented extension
path — `guestCallErrorCodes` in `engine/callerrors.go` says a member may be added while an
existing value may never change — and it costs no bits in a word where bit 31 is already spent.

The narrowness matters too. §3.84's stop sentinel had to be free in **six** layouts because any
host call can start fresh work. A retry refusal can only ever come from `cleat_call_retry`, so
the six-layout constraint that forced a bit does not apply here.

**`RetryPolicyTooLong` must be non-retryable** (`Retryable()` = false). An SDK that treats it as
retryable would re-issue `cleat_call_retry`, be refused again on the same grounds, and loop.

**The stop sentinel still wins.** Check bit 31 *before* decoding any field, including this
classification — the ordering requirement above is unchanged, and a refusal is a field.

##### At-Least-Once Semantics

`cleat_call` provides at-least-once execution, not exactly-once. There is a crash window between the external call completing and the event being persisted to `event_history`. If the worker crashes during this window, replay will not find a recorded event for this step and will re-execute the call.

A write-ahead intent mechanism (`flushCallIntent` / `completeCallEvent` with the `pendingSentinel` sentinel) is being introduced to narrow this window and signal ambiguous outcomes. On replay, if the replay path finds a step whose error field equals the `pendingSentinel` sentinel, it returns an `ErrAmbiguous` error to inform the caller that the outcome is unknown.

Applications must:
- Design external services to be idempotent (include an idempotency key in every call).
- Handle the `ErrAmbiguous` error by checking the external service's state.
- Never assume a `DurableCall` happens exactly once.

See [docs/durable-calls.md](docs/durable-calls.md) for a detailed explanation of the at-least-once contract, the crash window, ambiguity detection, idempotency patterns, and comparison with other frameworks.

#### 2.2 `cleat_call_retry`

Server-side retry variant of `cleat_call`. Retries happen inside the host; one event is recorded regardless of attempt count.

```
(func (import "env" "cleat_call_retry")
  (param i32 i32 i32 i32 i32 i32 i64 i64 i64 i64 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `service_ptr` | `i32` | Service name pointer |
| `service_len` | `i32` | Service name length |
| `operation_ptr` | `i32` | Operation name pointer |
| `operation_len` | `i32` | Operation name length |
| `request_ptr` | `i32` | Request JSON pointer |
| `request_len` | `i32` | Request JSON length |
| `max_attempts` | `i64` | Maximum number of retry attempts |
| `initial_interval_ms` | `i64` | Initial retry interval in milliseconds |
| `backoff_coefficient_100x` | `i64` | Backoff coefficient scaled by 100x (e.g., 200 = 2.0x) |
| `max_interval_ms` | `i64` | Maximum retry interval in milliseconds |
| `non_retryable_errors_ptr` | `i32` | Pointer to JSON array of non-retryable error codes |
| `non_retryable_errors_len` | `i32` | Length of non-retryable errors JSON |
| `response_ptr` | `i32` | Output buffer for response |
| `response_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-7 | `errCode` — 0 = success, 1 = error, 7 = output truncated (§ "Output truncation"), 8 = output write failed (§ "Output write failure") |
| 8-39 | `callErrorCode` — 0 when errCode is 0 or 1; otherwise classifies the failure (§§ "Output truncation", "Retry refusal", "Output write failure" below document which values are in use) |
| 40-63 | `responseLen` — bytes written to response buffer |

#### 2.3 `cleat_call_heartbeat`

Long-running call. The host heartbeats the claim every `heartbeatIntervalMs` so a call that outlives the ordinary lease is not reaped as a stale instance.

There is no progress channel here and there never has been. The Go and Python SDKs carried an `onProgress`/`progress` callback parameter until cleat#854; it was never passed to this import, and could not have been — the guest is suspended inside this call for its whole duration, so the host has no moment in which to run guest code.

```
(func (import "env" "cleat_call_heartbeat")
  (param i32 i32 i32 i32 i32 i32 i64 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `service_ptr` | `i32` | Service name pointer |
| `service_len` | `i32` | Service name length |
| `operation_ptr` | `i32` | Operation name pointer |
| `operation_len` | `i32` | Operation name length |
| `request_ptr` | `i32` | Request JSON pointer |
| `request_len` | `i32` | Request JSON length |
| `heartbeat_interval_ms` | `i64` | Heartbeat interval in milliseconds |
| `response_ptr` | `i32` | Output buffer for response |
| `response_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-7 | `errCode` — 0 = success, 1 = error, 7 = output truncated (§ "Output truncation"), 8 = output write failed (§ "Output write failure") |
| 8-39 | `callErrorCode` — 0 when errCode is 0 or 1; otherwise classifies the failure (§§ "Output truncation", "Retry refusal", "Output write failure" below document which values are in use) |
| 40-63 | `responseLen` — bytes written to response buffer |

### Timing and randomness

#### 2.4 `cleat_sleep`

Suspend workflow execution for a duration.

```
(func (import "env" "cleat_sleep") (param i64) (result i64))
```

| Param | Type | Description |
|---|---|---|
| `duration_ms` | `i64` | Sleep duration in milliseconds. On the component ABI this is a `u64`: a value above 2^63-1 is read as 2^63-1 (`saturateU64ToMs`) and clamped like any other huge duration, so the sleep suspends; it is not wrapped negative and completed at once (cleat#5182). **A sleep records no event, and a replay is served by the clock, not from a record**: a component run that slept on a `u64` above 2^63-1 under the old read completed at once and went on to record later events, and a replay of that history now meets a deadline about 100 years out at that sleep and suspends with those events unread. Such a run suspends for about 100 years instead of resuming (C#'s `SleepMs(ulong)` and Python's `sleep_ms(int)`, which hands any value through to the `u64` import, can each send one). |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-55 | `duration_ms` — echo of the input duration |
| 56-63 | `status` — 0 = completed (replay), 1 = suspend (fresh) |

On fresh execution, `status == 1` and the workflow should propagate the suspend by returning the suspension sentinel. On replay, `status == 0`.

#### 2.5 `cleat_now`

Get current wall-clock time.

```
(func (import "env" "cleat_now") (result i64))
```

Returns: current time in **milliseconds since Unix epoch** as `i64`.

#### 2.6 `cleat_random`

Get a deterministic random value.

```
(func (import "env" "cleat_random") (result i64))
```

Returns: deterministic `i64` value. The same value is returned on replay.

### Workflow metadata

#### 2.7 `cleat_log`

Log a message to the host.

```
(func (import "env" "cleat_log") (param i32 i32) (result i64))
```

| Param | Type | Description |
|---|---|---|
| `message_ptr` | `i32` | Log message pointer |
| `message_len` | `i32` | Log message length |

Return value is ignored.

#### 2.8 `cleat_version`

Get the workflow definition version.

```
(func (import "env" "cleat_version") (result i64))
```

Returns: workflow definition version as `i64` (cast from `uint32`).

#### 2.9 `cleat_min_version`

Get the minimum supported version for this workflow definition.

```
(func (import "env" "cleat_min_version") (result i64))
```

Returns: minimum version as `i64` (cast from `uint32`).

#### 2.10 `cleat_defer`

Register a cleanup callback to run on workflow exit.

```
(func (import "env" "cleat_defer")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `description_ptr` | `i32` | Defer description pointer |
| `description_len` | `i32` | Defer description length |
| `defer_id_ptr` | `i32` | Output buffer for defer ID |
| `defer_id_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `deferIDLen` — bytes written to defer ID buffer |

#### 2.10a `cleat_defer_phase`

Report that the guest has started or finished draining its defer table.

```
(func (import "env" "cleat_defer_phase")
  (param i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `on` | `i32` | 1 when the drain begins, 0 when it ends |

**Return:** always `0`. There is nothing for the guest to read.

**This host call records no event.** It sets a flag that the host stamps onto
events recorded while it is on (`in_defer_phase` in the event payload), which is
what lets the engine tell a defer body's durable calls from the workflow body's. Go's `HostCalls.DeferPhase` and Python's `HostCalls.defer_phase` expose the call (cleat#5192); outside a drain it changes classification and the cleat#4285 refusal exemption, and, on the component path only, a refusal (an invalid name or an oversize payload) on `durable-poll-signal`, `durable-poll-child`, `durable-defer` or `uuid` that answers an empty string rather than trapping. It does not change the three child awaits (`durable-await-child`, `durable-await-any-child`, `durable-await-all-children`): a pending child is `err(suspended)` and a refused name or payload is `err(failed)` code 4, flag on or off (cleat#5185).

**SDK obligation.** An SDK that runs defer bodies must call this with `1`
immediately before draining its defer table and `0` on every exit from the
drain, including the suspension path. An SDK that never runs defers need not
import it.

The host cannot observe the boundary itself: on the ordinary failure path the
guest's own wrapper runs the registered defers, so the host is not in the loop.
Every SDK already tracks this internally in order to refuse defer registration
from inside a defer body; this reports what it already knows.

**If an SDK does not call it,** events produced by its defer bodies are
indistinguishable from body events, which is the behaviour that existed before
this call and the defect it exists to fix: a workflow that exhausts its retries
and then runs a defer that touches the host is classified `failed` rather than
`dead_lettered`, and so is deleted by retention rather than retained for an
operator. See cleat#1155.

#### 2.10b `cleat_interrupt_requested`

Ask the host whether the guest should stop now, so that it can stop **cleanly** rather than be
killed by a trap.

```
(func (import "env" "cleat_interrupt_requested")
  (result i32))
```

**Return:** `1` when the host is asking the guest to stop, `0` otherwise.

**Why it exists.** A guest that loops for ever is stopped by wasmtime's fuel or epoch trap, at
whatever instruction it happens to be on. That kills the *instance* mid-borrow: a runtime that
holds a borrow across the trap never runs its destructor, and the host's subsequent attempt to run
the workflow's deferred cleanup then traps too, so no defer body runs. A guest that polls this call
from its own loop can stop through its runtime's own unwinding instead, and the host can then run
the defers — which is the difference between "the cleanup happened" and "the cleanup was lost".

**Polling frequency and the stop policy.** The host answers `1` only when the budget is nearly
spent. The two arms have different rules:

- **Epoch arm** (the remaining instance timeout — always armed, and the only arm a default operator
  has): margin = the smaller of **250 ms**, **a tenth of the budget**, and **half the budget**, but
  never below **120 ms** (two 50 ms epoch ticks plus a poll gap) unless half the budget is smaller
  still. The floor exists because the epoch deadline is armed in whole ticks and a reserve under two
  ticks can be overtaken by the hard trap before any poll sees it.
- **Fuel arm** (`--wasm-instruction-limit` set): margin = the smaller of **33,554,432 fuel units**
  (32 × 1024 × 1024, `DefaultWasmtimeInterruptMarginFuel`) and **a tenth of the instruction limit**.
  There is no floor and no half-cap: fuel is spent in counted increments, so the tick rounding that
  forces the epoch floor does not apply. Fuel units are wasmtime's own count, not bytes.

**The kill can therefore arrive EARLY** — the workflow is stopped with part of its budget unspent.
That is up to the epoch margin for a budget above about a second, and **up to HALF the budget** on
a sub-second one, where the floor is what binds. It is the price of stopping while the guest can
still clean up.

**There is a cliff below about 200 ms, and it is measured.** At an instance timeout of 100 ms the
soft kill reached the guest 0 times in 20 runs, at 150 ms 18 of 20, and at 200 ms and 240 ms 20 of
20 (cleat#3922 review, 2026-11-18). Below that range the hard trap wins the race to a poll, so a
workflow's cleanup is not reliable — an operator who needs defers to run should leave the instance
timeout well above 200 ms.
The worker refuses `--wasm-instance-timeout` above 0 and under 250 ms at startup, `cleatctl
set-tenant-setting` refuses a tenant's `wasm_instance_timeout_ms` in the same range, and a start
request whose per-run `wasm_instance_timeout_ms` is in that range is a `400` (cleat#3922). Values
already stored for a tenant are not rewritten. A direct SQL write, the engine option, context
deadlines and the epoch tick are not checked.

**It is best-effort, and the host does not promise it will be asked.** The margin is sized from the
longest gap measured between two consecutive polls, but a single native operation that burns more
budget than the margin by itself can still reach the hard trap first, in every SDK. The TypeScript
guest used to have a second way to lose its defers, a loop whose work never returned to the
bytecode loop; since cleat#4182 its QuickJS counts native work and polls on that count, so the
limit there is the same single operation and nothing else, which includes releasing a graph of
tens of thousands of objects at once (`packages/cleat-ts/DIVERGENCES.md` D1 has the measurements). An SDK that relies on deferred cleanup should poll often enough that its
own loops stay well inside the margin.

**It is answered `0` for the whole of a deferred drain**, so a drain can never be interrupted by
its own stop bit.

**The epoch deadline can expire up to one tick (50ms) early**, because it is armed in whole
`epochTickInterval` ticks of 50ms and a deadline of N ticks expires between 50*(N-1) and 50*N ms
after it is set. The effective epoch margin is therefore the margin minus up to 50ms, and a
workflow with a budget small enough that the margin falls under 100ms is stopped up to a tick
before the reserve.

**The stop gives the guest back a little budget before it unwinds.** A host-call bracket re-arms the
epoch deadline from whatever the guest has left, and at the reserve that is a single 50ms tick whose
expiry is 0-50ms away; an unwind that lost that race would be killed mid-borrow and its cleanup lost
again. So the first `1` is accompanied by 100ms of granted budget, ONCE per execution, and the
projected worst case a runaway workflow can occupy a worker becomes the instance timeout, plus that
100ms, plus the defer budget.

**Replay and determinism.** The answer depends on how much budget is left, which depends on machine
speed, so it is **not deterministic** and an SDK must not make a *durable* decision on it — no event
may be recorded conditionally on this value. It is for stopping, and stopping happens after the
durable history it belongs to has already been written.

**SDK obligation.** Poll it from any loop that can run long. An SDK that does not import it is
unaffected: the host answers nothing, and the hard trap is the only stop, exactly as before.

#### 2.10c A defer body that suspends

A defer body can make a call that the host answers with a suspension: a durable sleep, say. This section says what the SDK's **drain** does next. There is one rule for every SDK, and it depends on WHO runs the drain, because only one of the two drains is ever resumed.

**The trigger.** A defer body **suspends**, for this section, when one of its calls is answered with a suspension **and the SDK's suspension signal ends the body**. The signal propagates out of the body (Go's `SuspendSentinel` panic, Java's `SuspendSignal`, Python's `SuspendSentinel`, C#'s suspension exception, a Rust body returning `Err(CallError::Suspended)`, TypeScript's `SuspendSignal` rejection in a host drain), or the body never resumes (TypeScript's never-settling promise in a guest drain). **The trigger is the signal reaching the drain loop, not the host recording a suspension.** Where the two differ, the case is outside the rule (O2 below; O1, the pending child await, was one until cleat#5185). Since 0.8.0 (cleat#5191), a contended `cleat_set_scope` / `set-scope` INSIDE a defer drain answers the stop word, so R1 and R2 apply to it as to a sleep: until then it armed the suspension behind an ordinary word, no signal reached the drain loop, and later bodies ran past a scope another workflow held. Outside a drain it is unchanged (the ordinary word, then the next call is refused).

- **R1: a drain the GUEST runs stops at the first body that suspends.** An SDK MUST stop. This is the SDK's own entry wrapper, running after the workflow body returned **or threw**, in an ordinary segment. No later body runs in that segment, none of their calls reaches the host, and the segment returns the **suspension**, not the body's error. On the wake the replay re-registers the table and the suspending body continues past its wait. The later bodies then run after it, in LIFO order, once each. If the replayed workflow body throws again and the drain finishes, the segment reports the body's error then.
- **R2: a drain the HOST runs continues past a body that suspends.** An SDK MUST continue. This is `__cleat_run_deferred` on a core module, or WIT `run-deferred` on a component: a defer segment, or the cleanup after a kill. Before each later body the SDK MUST clear any suspended state the earlier body left, so the later body's calls reach the host. The clear is **per body, never per call**, so what a body does after catching its own suspension (O2) is unchanged.

**Why (read from the code at `6bb0c9b5`).**

- **R1, stop.** Continuing records the later bodies' calls behind a wait the suspending body has not finished, and runs an older body's cleanup while a newer one is still mid-wait. That breaks LIFO: a defer releases what the one registered before it acquired. What the wake does with those calls depends on the wait. For an await on a child, which records a pending row, the cleat#4537 test (`engine/a_pending_child_row_with_a_guest_drain_behind_it_on_a_real_run_test.go`, a **Python** component) measured the calls running again on the wake. That is evidence for the **mechanism**, not a measurement of this fixture. **A sleep records no event** (`DurableSleep` is served by the clock on replay), so that test does not predict the sleep case. **The sleep case was MEASURED in Rust before [#5046](https://github.com/cleat-team/cleat/pull/5046).** During G1, `older` reached the host while NEWER was suspended on the sleep. On the wake (G2), the segment returned `{"result":"done"}` with no calls reaching the host. `newer_after` was lost and `older` did not reach the host again. [Unchanged-SDK run at `d082e736`, 2026-12-14](https://github.com/cleat-team/cleat/pull/5046#issuecomment-7745388629).
- **R2, continue.** Stopping consumed cleanup that nothing would run, because the table had already been taken (IMPROVEMENT-PLAN 3.81). The drain runs under the bounded defer budget (`runGuestDefersAfterSuspend` and `AfterKill`, `DefaultWasmtimeDeferBudget`), so continuing spends more of a budget that is already bounded, not an unbounded one.
- Python (`run_deferred(propagate_suspend=…)`) and C# (`DeferTable.Drain(propagateSuspend)`) already had this split.

**Outside the rule.**

- **O1 (closed by cleat#5185): a wait the engine answered with a value inside a drain.** On a component guest, an await on a pending child inside a defer segment, or inside the guest's own drain, was answered with an empty value rather than a stop (`stopAtPendingChildAwait`, cleat#3429), so no signal reached the drain and the later bodies ran. The three awaits (`durable-await-child`, `-all-children`, `-any-child`) are `result<string, call-failure>` now and answer a pending child `err(suspended)` in every context, and the Python and C# SDKs raise their suspension on it (`SuspendSentinel`, `CleatSuspendException`), so R1 stops a guest-run drain and R2 carries on in a host-run one; no cross-SDK exception remains, and C#'s wake is pinned by `TestCSharpAGuestDrainStopsAtAPendingChildAwaitAndFinishesOnTheWake` (cleat#4183).
- **O2: a body that handles its own suspension** (catches the signal, or discards Rust's `Err`). What it does next is its SDK's in-body behaviour, which this section leaves unchanged: an SDK that latches a suspended state refuses the body's later calls, and one that does not lets them through. The rule decides only what the drain does BETWEEN bodies.

**The engine enforces neither R1 nor R2.** In a host drain `inDeferDrain` exempts every body's calls, and in a guest drain that began before the suspension `guestDrainIsExempt` does. Conformance is each SDK's own. One qualification, for the error path: when a guest drain after a THROWN body suspends and the wrapper still returns the body's error, the engine reports the recorded suspension, not the error (`engine/executor.go`, a run is failed only when `callErr != nil && session.suspendErr == nil`). That fixes the segment's outcome. It does not make the drain stop or continue.

**The R2 residue.** For a body the signal unwinds, its post-wait work is not done, in any SDK. Nothing resumes a host drain: `finishDeferPhase` (`cmd/cleat-worker/setup.go`) finalizes the segment whatever it returns.

**The holding tests.** Each SDK's conformance is held by a test whose name contains `DeferSuspensionRule`; `go test -list DeferSuspensionRule ./engine/ ./tests/typescript/ ./tests/csharp/` lists them. The fixture registers OLDER, then NEWER (`newer_before`, a durable sleep of 60000 ms, `newer_after`), calls `work/body`, and returns `{"result":"done"}`. Arm H is a host drain (a defer segment, empty history), arm G1 a guest drain in the first segment, arm G2 the wake. The want-lists are the `deferSuspensionWant*` variables in `engine/defer_suspension_rule_test.go`.

<!-- defer-suspension-conformance:begin -->
**MEASURED, for a suspension by a durable sleep, the only suspension the fixture exercises.** C# is also **MEASURED** with a signal wait in NEWER in place of the sleep (cleat#4183, local run 2026-12-22 on base `c69f914e2` plus this change: `CLEAT_REQUIRE_TOOLCHAINS=csharp go test ./tests/csharp -run TestCSharpDeferSuspensionRuleAwaitSignals -count=1`). G1 stopped after `[body newer_before]` with reason `await_signals(["approve"], 3600000ms)`. With the signal queued, G2 ran `[newer_after older]`, `newer_after` carried `timed_out:false` and the history held a `signal_received` row for `approve`; the same wake with an empty store suspended again (the control, so the delivery was a signal and not a timeout). H continued with `[newer_before newer_after older]`, `newer_after` carrying `timed_out:true`: the host drain answers the wait with the timeout word, so R2's trigger does not occur for a signal wait. A promise wait is **UNMEASURED** for C#; a child await answers `err(suspended)` since cleat#5185 and is covered under O1 below. **Inside a HOST-run drain the engine answers `await_signals` and `await_promise` with the timeout word on purpose** (`suspendingAwaitResult`, `engine/signaller.go`; cleat#933: a stop raised from inside a defer body would abandon the cleanup after it), so R2's trigger does not occur and `D2.continue` is inapplicable to them on every ABI: this is the rule, not a departure, and it is not O1's class (O1 was the child await, whose answer an SDK could not read as a stop until cleat#5185). Inside a guest drain, and outside any drain, they answer the stop sentinel, which the trace records as `stop` as well as `suspends` (`1.1 await_signals stop suspends`; MEASURED on the Go and Python legs, cleat#5184).

The guest column gives the first segment (G1), then the wake (G2). The host column gives the defer segment (H).

| SDK and unchanged-SDK measurement | Guest drain after the workflow body returned (R1) | Host drain (R2) |
|---|---|---|
| Go, 2026-12-14 ([#5037](https://github.com/cleat-team/cleat/pull/5037)) | Stopped with `[body newer_before]` and finished on the wake with `[newer_after older]`. Already conformed. | Stopped after `[newer_before]` and lost `older`. [#5037](https://github.com/cleat-team/cleat/pull/5037) changed it to continue. |
| Java, 2026-12-14 ([baseline for #5045](https://github.com/cleat-team/cleat/pull/5045#issuecomment-7745388169)) | Stopped with `[body newer_before]` and finished on the wake with `[newer_after older]`. Already conformed. | Stopped after `[newer_before]` and lost `older`. [#5045](https://github.com/cleat-team/cleat/pull/5045) changed it to continue. |
| TypeScript, 2026-12-14 ([#5057](https://github.com/cleat-team/cleat/pull/5057)) | Stopped with `[body newer_before]` and finished on the wake with `[newer_after older]`. Already conformed. | Stalled at the wait after `[newer_before]`. [#5057](https://github.com/cleat-team/cleat/pull/5057) changed it to continue for suspensions routed through `settle()`. |
| Rust, 2026-12-14 ([baseline for #5046](https://github.com/cleat-team/cleat/pull/5046#issuecomment-7745388629)) | Continued with `[body newer_before older]`. On the wake it finished with the done result and no calls reaching the host. [#5046](https://github.com/cleat-team/cleat/pull/5046) changed it to stop. | Continued with `[newer_before older]`. Already conformed. |
| Python, 2026-12-14 ([#5048](https://github.com/cleat-team/cleat/pull/5048)) | Stopped with `[body newer_before]` and finished on the wake with `[newer_after older]`. Already conformed. | Continued with `[newer_before older]`. Already conformed. |
| C#, 2026-12-14 ([#5047](https://github.com/cleat-team/cleat/pull/5047)) | Stopped with `[body newer_before]` and finished on the wake with `[newer_after older]`. Already conformed. | Continued with `[newer_before older]`. Already conformed. |

**Guest drain after the workflow body THREW (R1 applies).**

- Java, **MEASURED** on both the terminal-error and exception entries. Before and after [#5045](https://github.com/cleat-team/cleat/pull/5045), the engine reported G1 as suspended with nil error, reason `cleat_sleep(60000ms)` and ops `[body newer_before]`. On the wake, the remaining defers ran with ops `[newer_after older]` and the segment returned the error thrown by the replayed body. The generated wrapper changed from returning the body's error code to returning the suspension marker, as pinned by `CleatEntryProcessorTest`. [Unchanged-SDK baseline at `60b5d513`](https://github.com/cleat-team/cleat/pull/5045#issuecomment-7745388169), [after-change E2E run 49613314039](https://github.com/cleat-team/cleat/actions/runs/49613314039/job/152788299605).
- Python, **MEASURED** in [#5048](https://github.com/cleat-team/cleat/pull/5048). G1 stopped after `[body newer_before]` with nil error and reason `cleat_sleep(60000ms)`. On the wake, G2 ran `[newer_after older]` and returned the replayed body's error. [Unchanged-SDK run 49565999737](https://github.com/cleat-team/cleat/actions/runs/49565999737/job/152619496326), [develop run 49613314039](https://github.com/cleat-team/cleat/actions/runs/49613314039/job/152788299626).
- Go, **READ**. The guest wrapper re-panics the sentinel and the drain stops with a suspension. C#, **MEASURED** (cleat#4183, local run 2026-12-22 on base `c69f914e2` plus this change: `CLEAT_REQUIRE_TOOLCHAINS=csharp go test ./tests/csharp -run TestCSharpDeferSuspensionRuleErrorPath -count=1`; no SDK change was needed). G1 stopped after `[body newer_before]` with nil error and reason `cleat_sleep(60000ms)`. On the wake, G2 ran `[newer_after older]` and returned the replayed body's error. The error handler calls `Drain(propagateSuspend: true)` and returns `Outcome.Suspended()`.
- Rust, **READ**. Both entry paths call the same guest drain. It continued before [#5046](https://github.com/cleat-team/cleat/pull/5046) and stopped at the suspending body after that change.
- TypeScript, **READ**. In the shipped build, the failure path waits on the same guest drain as the success path. The suspending body awaits a never-settling promise and the plugin reports suspension. [#5057](https://github.com/cleat-team/cleat/pull/5057).

**O1 (closed by cleat#5185; it was a departure outside the rule).** In a Python or C# component the engine used to answer an await on a pending child inside a drain with an empty value, so the drain continued and recorded calls behind the pending await, and the calls ran again on the wake (cleat#4537). The three awaits are `result<string, call-failure>` now and answer `err(suspended)` in every context (an ordinary segment, a host-run defer segment and the guest's own drain), so the SDKs raise their suspension there and R1 and R2 apply as they do to a sleep. **MEASURED** for Python and for C# on 2027-01-01 at the commit this PR carries. Python: `engine.TestPythonGuestsOwnDeferDrainStopsAtAPendingChildAwait` (segment 1 ran `[body]` and suspended; the wake ran `[B A]` and returned the body's error) and `TestPythonGuestsDeferBodyAwaitingAPendingChildStopsTheDrain` (the three awaits, each in a defer body: suspended, no call made); with a real store, `TestAGuestDrainStopsAtAPendingChildRowOnARealRunAndTheWakeRunsItsDefersOnce` on PostgreSQL, MySQL and SQL Server, each dialect alone: the pending `await_child` row is the last row (no defer-phase rows behind it) and both segments' histories verify. C#: `CLEAT_REQUIRE_TOOLCHAINS=csharp go test ./tests/csharp -run 'TestCSharpAGuestDrainStopsAtAPendingChildAwaitAndFinishesOnTheWake$' -count=1`: segment 1, with the child running and the body throwing, recorded an empty `await_child` row with no row behind it (ops `[body]`, suspended on `await_child(run-pending)`); the wake answered that row with the child's result (control: an await in the body answers its row and runs `[side_effect]`) and ran `[B A]` once each, then returned the replayed body's error. Scope for C#: in-memory history and a fake child store; the database rows and chain verification are **UNMEASURED** for C#. **O2 in C# (the O2 bullet under *Outside the rule*):** **MEASURED** (`TestCSharpADeferBodyThatCatchesItsSuspensionCallsAgainAndTheCallReachesTheHost`, same run). The SDK keeps no latch: a body that catches `CleatSuspendException` and calls again reaches the host, and the drain then continues past it, in both drains (G1 `[body newer_before after_catch newer_after older]`, H `[newer_before after_catch newer_after older]`, reason `cleat_sleep(60000ms)`).
<!-- defer-suspension-conformance:end -->

#### 2.11 `cleat_poll_cancellation`

Check if workflow cancellation has been requested.

```
(func (import "env" "cleat_poll_cancellation")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `reason_ptr` | `i32` | Output buffer for cancellation reason |
| `reason_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `cancelled` — non-zero if cancelled |
| 32-63 | `reasonLen` — bytes written to reason buffer (if cancelled) |

### Signal operations

#### 2.12 `cleat_poll_signal`

Poll for a specific pending signal.

```
(func (import "env" "cleat_poll_signal")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `name_ptr` | `i32` | Signal name pointer |
| `name_len` | `i32` | Signal name length |
| `payload_ptr` | `i32` | Output buffer for signal payload |
| `payload_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-7 | `errCode` |
| 8-15 | `found` flag — `0x0100` if signal was found |
| 32-63 | `payloadLen` — bytes written to payload buffer |

#### 2.13 `cleat_await_signals`

Wait for one or more external signals, with a timeout.

```
(func (import "env" "cleat_await_signals")
  (param i32 i32 i64 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `names_ptr` | `i32` | JSON array of signal names, e.g. `["payment_received","order_cancelled"]` |
| `names_len` | `i32` | JSON array length |
| `timeout_ms` | `i64` | Timeout in milliseconds. Zero or negative means do not wait: an already-waiting signal is returned and otherwise `timedOut` is reported at once (cleat#1331). That outcome is recorded as one `await_signals` event and a replay returns it from the record (cleat#4153), so a loop of such polls records one event per iteration: prefer a positive timeout to a zero-timeout poll loop. On the component ABI this is a `u64`: a value above 2^63-1 is read as 2^63-1 (`readU64MsArg`, `engine/guest_duration.go` `saturateU64ToMs`) and waits, it is not wrapped negative and read as "do not wait" (cleat#5182). |
| `sig_name_ptr` | `i32` | Output buffer for received signal name |
| `sig_name_max_len` | `i32` | Output buffer capacity (1048576) |
| `payload_ptr` | `i32` | Output buffer for signal payload |
| `payload_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-15 | `errCode` |
| 16-31 | `timedOut` — non-zero if timeout expired |
| 32-47 | `payloadLen` — bytes written to payload buffer |
| 48-63 | `sigNameLen` — bytes written to signal name buffer |

#### 2.14, 2.15 — removed

`cleat_send_signal_and_wait` and `cleat_reply_to_signal` were ABI 2.14 and 2.15 until 2026-09-06.
Both were **inert**: the first never delivered the signal it then waited for, and the second
recorded a local event and wrote nothing anywhere. Request/reply is now composed in every SDK from
`cleat_create_promise` + `cleat_signal_workflow` + `cleat_await_promise` + `cleat_resolve_promise`
— the reply promise's ID is the correlation ID, so the reply address is data rather than protocol.
See IMPROVEMENT-PLAN §3.220.

The numbers are **not reused**: 2.16 below is still `cleat_signal_workflow`. A renumbering would
silently change what an older document's "2.16" refers to.

#### 2.16 `cleat_signal_workflow`

Send a fire-and-forget signal to another workflow.

```
(func (import "env" "cleat_signal_workflow")
  (param i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `target_ptr` | `i32` | Target workflow run ID pointer |
| `target_len` | `i32` | Target workflow run ID length |
| `sig_ptr` | `i32` | Signal name pointer |
| `sig_len` | `i32` | Signal name length |
| `payload_ptr` | `i32` | Signal payload pointer |
| `payload_len` | `i32` | Signal payload length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

**Return values.** Every non-zero value is a failure and every SDK reads it as one; the named values below are the ones the engine
returns. The high 32 bits of a named value are all ones (the same convention as `errBadParam`), so a value is `0xFFFFFFFF_0000000N`.

| `errCode` | Meaning | Retry? |
|---|---|---|
| 0 | The signal was handed to the signal store. | n/a |
| 2 | Signal authorization refused the target (`requireSignalAuth`). | No |
| 3 | The signal store returned an error: nothing was delivered. | Yes. Nothing was delivered, and a later attempt may succeed. |
| 4 | The target does not exist **or belongs to another tenant**. | No. The engine reports one outcome for both, on purpose (cleat#2218, cleat#2227): a guest cannot tell which, so it cannot enumerate other tenants' run ids. |
| 5 | The engine has no signal store: nothing was delivered. Only a development or debugging engine is in that state (`cleatctl replay`, `cleatctl debug`, `cleat run`, a hand-built test engine); a worker always has a store. Only a **fresh** send is refused: a send already in the history replays as it was recorded (cleat#4135). | No. An engine does not gain a store. An engine older than cleat#4135 reads a recorded 5 as 3, and before it an engine with no store answered 0. |

Before cleat#4102 the call returned 0 whatever the store said, so codes 3 and 4 are new to a guest and a workflow that ignored the
result keeps running, but the call now fails where it used to report success. **v0.5.0 behaves the old way.** A guest that must keep
the old behaviour has to catch the failure.

**Delivery is effectively-once on a store that can absorb a duplicate, and at-least-once on one that cannot** (cleat#4136). The engine delivers the signal first and records the outcome after, so a crash between the two replays the call. Every real store implements `SignalIdempotencyStore` (cleat#1121), and the engine sends with a key derived from the send's place in the run, `"wfsend\0" + <sender run id> + "\0" + <guest step> + "\0" + <length of the target run id> + ":" + <target run id> + <signal name>`: the replay finds the key the first delivery claimed in the same transaction as the signal, and is absorbed. The guest steps are the guest's, so an operator's audit rows do not move the key; the target and the name are in it so a replay that sends somewhere else is not absorbed; a header value cannot carry the `\0`, so the HTTP signal endpoint (whose key is the raw `Idempotency-Key`) cannot name one. A duplicate is reported as 0, because the original send succeeded. **The key expires.** It lives for the store's idempotency TTL (720 hours by default) and is deleted with the run it is recorded against, so a replay after the TTL and the sweep that removes expired keys delivers again, and a replay after the target was deleted reports 4. There is one `idempotency_keys` row per send, every loop iteration included, and no new index. A store without the interface, and a session with no run id (a hand-built test engine), deliver at-least-once: the target can receive the same signal twice. A sharded store is the exception: it implements the interface whatever its shards are, so a send through one whose shard cannot absorb a duplicate is refused (reported as 3) and not sent unkeyed; every real store absorbs, so only a hand-built fake shard sees this.
The other order, recording first, loses the signal on a crash with the event saying it was sent, and that is the defect cleat#4102 fixed.

**The outcome is recorded and replayed.** The event is a `signal_received` carrying `Service = "signal"`, `Op = "send"` and the outcome in
`Response` (empty for a delivered signal), which is also what tells a send from the delivery of a signal the workflow awaits. Replay
returns the recorded outcome without delivering again or checking authorization again, so a guest that handled a failure sees the same
failure on replay. The outcome is inside the event checksum and survives compaction. A send recorded before cleat#4102 has no `Op` and
replays as the success it was reported as.

### Workflow continuation and children

#### 2.17 `cleat_continue_as_new`

Start a new workflow run with fresh input (history compaction).

```
(func (import "env" "cleat_continue_as_new")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `input_ptr` | `i32` | New input JSON pointer |
| `input_len` | `i32` | New input JSON length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

The stop sentinel (bit 31) is returned in a defer segment, where the workflow's body must not continue as new (cleat#4159); check it first, as for every other call. Read as an error code it is a failure, and a guest that ignores it goes on into its own defer drain, where the cleanup's call is refused and the defer table consumed.

After this call, the workflow should return the suspension sentinel.

#### 2.18 `cleat_continue_as_new_versioned`

Start a new workflow run with fresh input and a new version (history compaction with version upgrade).

```
(func (import "env" "cleat_continue_as_new_versioned")
  (param i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `input_ptr` | `i32` | New input JSON pointer |
| `input_len` | `i32` | New input JSON length |
| `new_version` | `i32` | New workflow definition version. The Go SDK takes an `int64` and refuses a value outside 0..2147483647 before the call (cleat#5190) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

The stop sentinel (bit 31) is returned in a defer segment, where the workflow's body must not continue as new (cleat#4159); check it first, as for every other call. Read as an error code it is a failure, and a guest that ignores it goes on into its own defer drain, where the cleanup's call is refused and the defer table consumed.

After this call, the workflow should return the suspension sentinel.

#### 2.19 `cleat_child_workflow`

Start a child workflow instance.

```
(func (import "env" "cleat_child_workflow")
  (param i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `name_ptr` | `i32` | Child workflow definition name |
| `name_len` | `i32` | Child workflow name length |
| `input_ptr` | `i32` | Input JSON pointer |
| `input_len` | `i32` | Input JSON length |
| `run_id_ptr` | `i32` | Output buffer for run ID |
| `run_id_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` |
| 32-63 | `runIDLen` — bytes written to run ID buffer |

#### 2.20 `cleat_child_workflow_with_options`

Start a child workflow instance with configurable version and parent close policy.

```
(func (import "env" "cleat_child_workflow_with_options")
  (param i32 i32 i32 i32 i64 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `name_ptr` | `i32` | Child workflow definition name pointer |
| `name_len` | `i32` | Child workflow name length |
| `input_ptr` | `i32` | Input JSON pointer |
| `input_len` | `i32` | Input JSON length |
| `version` | `i64` | Child workflow definition version |
| `policy_ptr` | `i32` | Parent close policy pointer |
| `policy_len` | `i32` | Parent close policy length |
| `run_id_ptr` | `i32` | Output buffer for run ID |
| `run_id_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` |
| 32-63 | `runIDLen` — bytes written to run ID buffer |

#### 2.22 `cleat_await_child`

Wait for a child workflow to complete.

```
(func (import "env" "cleat_await_child")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `run_id_ptr` | `i32` | Child run ID pointer |
| `run_id_len` | `i32` | Child run ID length |
| `result_ptr` | `i32` | Output buffer for child result |
| `result_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` |
| 32-63 | `resultLen` — bytes written to result buffer |

If the child is not complete, the workflow must suspend.

**Suspension word.** While the child has not finished, the call returns exactly `0x4000000000000000` (`1 << 62`), the same word the workflow export returns to suspend (see *Suspension sentinel*), **not** the stop word `1 << 31` that a refused call returns (see the stop-bit note under `cleat_call`). The two are different bits for a reason: bit 62 is a 1 GiB `resultLen` in this layout, so a decoder that reads the fields before testing the word hands the guest a 1 GiB result. Test `result == 1 << 62` (or mask bit 62) **before** decoding anything else. The same word is returned by `cleat_await_all_children` (§2.23) and `cleat_await_any_child` (§2.53), and the host records the await as an empty `await_*` event and sets the run's suspension before it returns it. On the component path these three imports are `result<string, call-failure>` and the word is answered as `err(suspended)` in every context (cleat#5185); the packed word itself is unchanged.

**The guest must stop.** Receiving the word, a guest must unwind and return the suspension from its export. A guest that carries on, because its SDK returned the suspension as an ordinary value or the guest caught the exception or discarded the error, makes calls the host records AFTER the pending await, and before 0.6.0 those calls ran again on the next resume (cleat#4285). That is an exactly-once violation in the guest, not a property of the call. From 0.6.0 the host refuses such a call when it is made, and a history already written that way is refused when it replays: the child await finds a call the body recorded after its pending record and answers a replay divergence that says what to do (terminate or reset the workflow). A defer drain's own records after a pending await are not affected. `scripts/find-histories-with-a-call-after-a-pending-await.sql` lists the in-flight workflows on PostgreSQL that will hit it.

#### 2.23 `cleat_await_all_children`

Batch await for multiple child workflows. Returns a JSON array of child results.

```
(func (import "env" "cleat_await_all_children")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `run_ids_json_ptr` | `i32` | Pointer to JSON array of run IDs |
| `run_ids_json_len` | `i32` | Length of run IDs JSON |
| `results_ptr` | `i32` | Output buffer for results |
| `results_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-7 | `errCode` |
| 32-63 | `resultLen` — bytes written to results buffer |

**Suspension word:** while ANY child in the list is still running, the call returns `1 << 62`, exactly as `cleat_await_child` does (§2.22), and the host records the await empty. The same obligations hold: test the word before decoding, and stop. The request (the JSON list of run IDs) is compared as TEXT on replay: the same IDs in another order are a different request. On the component path the word is answered as `err(suspended)` (cleat#5185).

#### 2.24 `cleat_run_detached`

Run a detached child workflow (fire-and-forget, no result expected).

```
(func (import "env" "cleat_run_detached")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `name_ptr` | `i32` | Child workflow definition name pointer |
| `name_len` | `i32` | Child workflow name length |
| `input_ptr` | `i32` | Input JSON pointer |
| `input_len` | `i32` | Input JSON length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

#### 2.24a `cleat_start_detached`

`cleat_run_detached` that hands back the run id, so a caller has a handle for
the work it started — status, result and cancellation all address a run by id,
and without one a detached run is unaddressable from the guest that began it
(cleat#1154).

**Both calls exist and `cleat_run_detached` is unchanged.** A host call's arity
is part of its import type, and an arity mismatch is a hard link error that
stops a module instantiating at all — not a failure of the one call. Every
workflow binary already deployed imports `cleat_run_detached` with four
parameters, so widening it in place would stop all of them loading. See §3.55 in
`IMPROVEMENT-PLAN.md`, which measured exactly that for `cleat_create_promise`.

```
(func (import "env" "cleat_start_detached")
  (param i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `name_ptr` | `i32` | Child workflow definition name pointer |
| `name_len` | `i32` | Child workflow name length |
| `input_ptr` | `i32` | Input JSON pointer |
| `input_len` | `i32` | Input JSON length |
| `run_id_ptr` | `i32` | Output buffer for the run id |
| `run_id_max_len` | `i32` | Output buffer capacity |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `written` — bytes written to the run id buffer |

**On replay the id comes from the recorded event, not from a fresh start.** Both
calls record the same `run_detached` event and match on it, so a workflow whose
history was written by `cleat_run_detached` replays correctly after being
recompiled to call this one.

### Query and update handlers

#### 2.26 `cleat_register_update_handler`

Register an update handler for workflow updates (bi-directional RPC). Handler registration is one-way; no output buffer is needed.

```
(func (import "env" "cleat_register_update_handler")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `name_ptr` | `i32` | Update handler name pointer |
| `name_len` | `i32` | Update handler name length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

#### 2.26a `cleat_poll_update`

Deliver the next pending update request, or report that there is none.

Registration (2.26) records a handler *name*; this is what delivers work to it.
The handler itself is a closure in guest memory, so the host cannot invoke it —
the guest polls at fixed program positions (the SDK does so before each
suspension) and runs the handler itself.

**Delivery is recorded in the event history**, as an `update_received` event, at
the step the guest polled. That is what makes an update replayable: on replay
the poll reads that event rather than the request table, so the handler sees the
same input at the same point in the program. A request that arrived after the
original run is therefore not delivered at an earlier step.

```
(func (import "env" "cleat_poll_update")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `out_ptr` | `i32` | Output buffer pointer |
| `out_max_len` | `i32` | Output buffer capacity |

The buffer receives a JSON object `{"name","payload","request_id"}`, **plus an
optional `"caller"` key, always the last key, present only when the update has a
recorded caller** (cleat#4514). One buffer rather than three out-params: three
lengths plus a found flag do not fit an `i64` alongside each other.

On the component path the WIT import `durable-poll-update` returns
`result<string, call-failure>` since 0.8.0 (cleat#5145, 2.26c): a poll refused in a defer segment
is `err(suspended)`, not the empty string that means "nothing pending". The packed word above is
unchanged.

`caller` is opaque JSON the host writes, and a guest that does not know it
**must ignore it**. In this release its value is an object `{"sub":"<subject>"}`
— the authenticated subject the edge resolved when the request arrived (`key:<id>`
for an API key, `operator:<id>`, an OAuth session's subject, or `workflow:<id>`
for a run-to-run delivery). It is not a verified end user; see
`docs/reference/sdk-api.md`. Verified-identity (`obo`) fields are reserved and
are **not written in this release**.

The key is **additive and optional**, so `CurrentABIVersion` is unchanged: it
bumps for a new import, a changed arity or a changed layout, and this is none of
those — a JSON key inside an existing call. A guest built against ABI 1 that
ignores the key and one that reads it are both correct.

**Return packing:**

| Bits | Meaning |
|---|---|
| 32-63 | bytes written |
| 8 | `found` — 1 when an update was delivered |
| 0-7 | `errCode` — 0 = success |

`request_id` is opaque to the guest: it is received here and returned unchanged
to `cleat_complete_update`.

#### 2.26b `cleat_complete_update`

Record an update handler's outcome and settle the caller's promise.

Recorded as an `update_completed` event. Without it every replay would settle
the caller's promise again, and a settle matching no promise reports not-found —
so replay would begin erroring on a workflow that had done nothing wrong.

```
(func (import "env" "cleat_complete_update")
  (param i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `request_id_ptr` | `i32` | Request id pointer (as delivered by `cleat_poll_update`) |
| `request_id_len` | `i32` | Request id length |
| `result_ptr` | `i32` | Result JSON pointer |
| `result_len` | `i32` | Result JSON length |
| `err_ptr` | `i32` | Error message pointer |
| `err_len` | `i32` | Error message length |

A non-empty error rejects the caller's promise; an empty error resolves it. An
empty *result* with an empty error resolves — an empty result is an outcome, not
a missing one.

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

#### 2.26c A component guest cannot observe a status code on a string or variant callback; `durable-poll-update` and `set-scope` return `result<string, call-failure>` (cleat#5145)

The refusal half is CLOSED in 0.8.0 and the status-code half is closed on the trace, with one stated
gap. **Refusal.** `durable-poll-update` and `set-scope` were `string` on the component path, and the
dispatchers decoded only the length (`engine/component_callbacks.go`, `dispatchPollUpdate` and
`dispatchSetScope`). A poll or a set-scope refused in a defer segment therefore arrived as the empty
string: for a poll that reads as "nothing pending", for a set-scope it is what a run's first set-scope
returns, and the guest ran on instead of unwinding. A `set-scope` store failure (`errCode` 1, no
message) arrived as `""` and a replay divergence as the divergence message used as the previous scope.
Both imports now return `result<string, call-failure>` and both dispatchers finish through
`setResultCallOutcome`, as `durable-create-promise` does (2.26d). The packed word is unchanged, and
so is the core/Go ABI but for that stop word. A bad `obj-type` or `inst-key` is `err(failed)` with code 4 rather than a trap. A
component built before 0.8.0 is refused at the call, by name, before the host runs. A `set-scope`
contended key outside a defer drain is still `ok(previous)` with an end-of-segment suspend (cleat#3916 stays open for that case). Inside a defer drain it is `err(suspended)` on the component path, and the packed stop word (bit 31) on the core/Go ABI, since cleat#5191; the suspension and its reason are the same. A
store failure still suspends the run: the armed suspension wins over whatever the guest does with the
now-visible `err(failed)`. The host produces no `err(failed)` for `durable-poll-update` today; the
case exists in the type, and is covered by a dispatcher unit test with a stub handler and by no
end-to-end test.

**Status code.** The conformance trace records the packed status word a component's string and
variant callbacks return on success (`engine/hostcalltrace_wasmtime.go`, `recordWordCode`), so it
reports the same `abi_code` the core ABI decodes for exactly three identities:
`cleat_poll_cancellation`'s cancelled bit (`code=1`), `cleat_poll_update`'s update-found bit
(`code=256`) and `cleat_side_effect_recorded`'s "nothing recorded" status (`code=2`). **Two further
identities still report no `abi_code` on the component leg, and this is recorded rather than
measured**: a timed-out `cleat_await_promise` packs its timed-out flag at bit 16 (the core leg's
`layoutSimple` reports `code=65536`), and an acquired `cleat_acquire_lock` packs its acquired flag at
bit 8 (reported as `code=256` — that callback returns `s64`, so it would be a different fix from the
three above, through `setResultS64` rather than `recordWordCode`). Neither has a tuple on this tree,
and the derivation is written out on `recordWordCode`. `cleat_poll_signal` is not a gap in this
sense: it builds its found bit inline with no step spec, so the core leg has no code to be equal to.
The trace half was measured on 2026-12-19 by running the Python leg on the branch carrying the change
(componentize-py 0.25.1 installed from `python-sdk/componentize-py-requirements.txt`, wasm-tools on
PATH, `CLEAT_HOSTCALLS_SDK=python CLEAT_REQUIRE_TOOLCHAINS=python go test -count=1 ./tests/hostcalls/...`):
exit 0, the five affected tuples green; with the three `recordWordCode` calls reverted on the same
tree, those five tuples are red and the leg exits 1. The design's own definition of a component's
`abi_code` (`docs/design/cross-sdk-conformance.md`, the trace table of its section 5.4) was corrected
by cleat#5145 to say "the `code` of a returned `call-failure`, or the success word's code for those
three callbacks".

The conformance ledger carries no departure under #5145: the one tuple it recorded,
`durable-poll-update`'s `poll-update/refused-in-a-defer-segment` d0, passes on the Python leg.

#### 2.26d `durable-create-promise` returns `result<string, call-failure>` (cleat#5170)

CLOSED in 0.8.0. The WIT import `durable-create-promise` was `string`, so on the component path a defer-segment refusal arrived as an empty promise id and the guest ran on, and a replay divergence arrived as the divergence message used as the promise id; the dispatcher decoded only the length (`engine/component_callbacks.go`, `dispatchCreatePromise`). It now returns `result<string, call-failure>` and the dispatcher finishes through `setResultCallOutcome`, as `durable-await-promise` does since cleat#3425. Both conformance tuples the ledger recorded under #5170 are `covered` as of 0.8.0; a component built before it is refused at the call by name.

#### 2.26e `durable-delete-cron` and `durable-list-crons` return `result<…, call-failure>` (cleat#5176, cleat#5177)

CLOSED in 0.8.0. **`durable-delete-cron`** was `func(schedule-id: string)` with no return value, the only void host call in `cleat.wit`. A void import has no result slot, so `dispatchDeleteCron` could not deliver `DeleteCron`'s `errCode` (`packSimpleResult(1)` on a store failure) or the dispatcher's own refusal word to any guest, and refused a bad id by trapping the instance. A delete refused in a defer segment's body therefore returned normally and the guest ran on past it, and the conformance d0 template showed `close 1` where a stopped call has `drain host` (cleat#5176). It now returns `result<_, call-failure>`: `ok` carries no value, `err(suspended)` is the stop, and `err(failed)` is a store failure (code 0, no message) or an invalid id (code 4, replacing the trap). **`durable-list-crons`** was `-> string`, and `dispatchListCrons` read the packed word with `extractStringFromSimplePacked`, which drops the low-byte `errCode`: a store failure (or no store) reached the guest as a successful string holding the refusal message (cleat#5177). It now returns `result<string, call-failure>` and finishes through `setResultCallOutcome`, as `durable-schedule-cron` does. `err(suspended)` is **not produced** for it: `listCronsStep` is `Refuse: neverRefuse` and does not answer the stop sentinel after a suspension either, so the type carries failures only; the stop-correspondence guard records that as a closed exemption (`outcomeWitNotAStopSite`) that goes stale if the spec ever becomes refusable. The packed words and the core/Go ABI are unchanged. A component built before 0.8.0 is refused at either call by name, before the host runs. The Python SDK's `delete_cron` returns `None` and raises `SuspendSentinel` or `CleatCallError` (`CleatCallPermanentError` for a bad id), `list_crons` raises the same instead of parsing the message as JSON, and the C# `DeleteCron` and `ListCrons` throw `CleatSuspendException` and `CleatCallException`. `durable-delete-cron` is **not** a stop point for a segment over a killed run (it stays in `stopSiteNotStoppable`, as `set-scope` does); making it one needs the cleat#5170 recipe and its cleat#4285 operator query. Both conformance identity rows are `covered` as of 0.8.0 and `durable-list-crons` asserts `N.no-store` on both ABIs.

#### 2.27 `set_query_state`

Set a key-value pair in the workflow's query state.

```
(func (import "env" "set_query_state")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `key_ptr` | `i32` | Key pointer |
| `key_len` | `i32` | Key length |
| `value_ptr` | `i32` | Value pointer |
| `value_len` | `i32` | Value length |

Return value is ignored.

### Durable key-value state operations

#### 2.34 `cleat_create_promise`

Create a named durable promise. Returns a promise ID that external callers use to resolve or reject the promise.

```
(func (import "env" "cleat_create_promise")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `name_ptr` | `i32` | Promise name pointer |
| `name_len` | `i32` | Promise name length |
| `promise_id_out_ptr` | `i32` | Output buffer for promise ID |
| `promise_id_out_max` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `promiseIDLen` — bytes written to promise ID buffer |

#### 2.35 `cleat_await_promise`

Wait for a promise to be resolved by an external caller. Blocks until resolved or timeout expires.

```
(func (import "env" "cleat_await_promise")
  (param i32 i32 i64 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `promise_id_ptr` | `i32` | Promise ID pointer |
| `promise_id_len` | `i32` | Promise ID length |
| `timeout_ms` | `i64` | Timeout in milliseconds. **Zero or negative means do not wait** (cleat#4144): a promise that is already settled is reported, and a pending one returns `timedOut` at once. It never suspends the run. The outcome is RECORDED as one `await_promise` event carrying the timeout, and a replay returns the timeout from that record without asking the store (cleat#4153), as `cleat_await_signals` now does. A loop of these records one event per iteration, so prefer a positive timeout to a zero-timeout poll loop. On the component ABI this is a `u64`: a value above 2^63-1 is read as 2^63-1 (`readU64MsArg`, `engine/guest_duration.go` `saturateU64ToMs`) and waits, it is not wrapped negative and read as "do not wait" (cleat#5182). |
| `result_out_ptr` | `i32` | Output buffer for result |
| `result_out_max` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-15 | `errCode` — 0 = success, non-zero = error |
| 16-31 | `timedOut` — non-zero if timeout expired |
| 32-63 | `resultLen` — bytes written to result buffer |

#### 2.36 `cleat_resolve_promise`

Resolve a durable promise with a value. External callers waiting on this promise will receive the value.

```
(func (import "env" "cleat_resolve_promise")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `promise_id_ptr` | `i32` | Promise ID pointer |
| `promise_id_len` | `i32` | Promise ID length |
| `value_ptr` | `i32` | Value pointer |
| `value_len` | `i32` | Value length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

#### 2.37 `cleat_reject_promise`

Reject a durable promise with an error message. External callers waiting on this promise will receive the error.

```
(func (import "env" "cleat_reject_promise")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `promise_id_ptr` | `i32` | Promise ID pointer |
| `promise_id_len` | `i32` | Promise ID length |
| `err_ptr` | `i32` | Error message pointer |
| `err_len` | `i32` | Error message length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

### Scoped state / virtual objects

#### 2.38 `cleat_set_scope`

Set the virtual object scope for the current workflow execution.

```
(func (import "env" "cleat_set_scope")
  (param i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `obj_type_ptr` | `i32` | Object type pointer |
| `obj_type_len` | `i32` | Object type length |
| `inst_key_ptr` | `i32` | Instance key pointer |
| `inst_key_len` | `i32` | Instance key length |
| `prev_scope_ptr` | `i32` | Output buffer for previous scope |
| `prev_scope_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `prevScopeLen` — bytes written to previous scope buffer |

On the component path the WIT import `set-scope` returns `result<string, call-failure>` since
0.8.0 (cleat#5145, 2.26c): a set-scope refused in a defer segment, or contended inside a defer drain (cleat#5191, bit 31 on core), is `err(suspended)`, and a store
failure, replay divergence or invalid name is `err(failed)`. The packed word above is unchanged. MEASURED 2026-12-22 on the Go and Python hostcalls legs (`scope/busy-in-a-defer-drain`, identical on both): the guest drain reads `1.1 set_scope stop suspends, end suspended virtual object scope vo:order:o-1 held by another workflow` with `1.2` and `0.0` never opened, the host drain moves on to `0.0`, and the wake finds the key freed and finishes. Rust and Java were READ and not run (`stop_requested` in `crates/cleat-sdk/src/host_calls.rs`, `Memory.throwIfStopped` in `HostCalls.setScope`): both test bit 31 before any field. C# and TypeScript were neither run nor read for this change.

#### 2.39 `cleat_get_scope`

Get the current virtual object scope.

```
(func (import "env" "cleat_get_scope")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `obj_type_ptr` | `i32` | Output buffer for object type |
| `obj_type_max_len` | `i32` | Output buffer capacity (1048576) |
| `inst_key_ptr` | `i32` | Output buffer for instance key |
| `inst_key_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-47 | `objTypeLen` — bytes written to object type buffer |
| 48-63 | `instKeyLen` — bytes written to instance key buffer |

#### 2.40 `cleat_uuid`

Generate a deterministic UUID from a seed value.

```
(func (import "env" "cleat_uuid")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `seed_ptr` | `i32` | Seed string pointer |
| `seed_len` | `i32` | Seed string length |
| `uuid_ptr` | `i32` | Output buffer for UUID |
| `uuid_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `uuidLen` — bytes written to UUID buffer |

### Locking

#### 2.41 `cleat_acquire_lock`

Acquire a distributed lock with a TTL.

```
(func (import "env" "cleat_acquire_lock")
  (param i32 i32 i64)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `key_ptr` | `i32` | Lock key pointer |
| `key_len` | `i32` | Lock key length |
| `ttl_ms` | `i64` | Time-to-live in milliseconds |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = acquired, non-zero = not acquired |

#### 2.42 `cleat_release_lock`

Release a previously acquired distributed lock.

```
(func (import "env" "cleat_release_lock")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `key_ptr` | `i32` | Lock key pointer |
| `key_len` | `i32` | Lock key length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

### Side effects

#### 2.43 `cleat_side_effect`

Record a non-deterministic computation result. On first execution, the result is stored in event history; on replay, **the recorded result is returned, whatever the guest passed** (cleat#4113: a side effect freezes a value). Before cleat#4113 a replay compared the two and failed the run when they differed, which made every value that is not reproducible (a uuid, a clock read, an API answer) fail its first replay.

A guest that wants its function not to run at all on replay asks [`cleat_side_effect_recorded`](#243a-cleat_side_effect_recorded) first.

```
(func (import "env" "cleat_side_effect")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `result_ptr` | `i32` | Computed result pointer |
| `result_len` | `i32` | Computed result length |
| `out_ptr` | `i32` | Output buffer for cached result |
| `out_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `outputLen` — bytes written to output buffer |

#### 2.43a `cleat_side_effect_recorded`

Ask whether the history already holds the value of the side effect at this step (cleat#4113). **Additive**: no existing import changes, so a component built before it keeps running, and it now gets the recorded value on replay from `cleat_side_effect` instead of a failure.

```
(func (import "env" "cleat_side_effect_recorded")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `out_ptr` | `i32` | Output buffer for the recorded value |
| `out_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing** (simple layout): the low byte is the status, bits 32-63 the number of bytes written.

| Status (bits 0-7) | Meaning |
|---|---|
| `0` | A value is recorded: it is in the output buffer, the step is consumed, and the guest must **not** run its function or call `cleat_side_effect`. |
| `1` | An error with its message in the buffer: the next record is not a `side_effect` (a replay divergence). The step is **not** consumed. |
| `2` | Nothing is recorded (a fresh run, or a replay past the end of the history). Nothing changes: the guest computes the value and calls `cleat_side_effect`, which records it. |

The stop sentinel (bit 31) is returned by a lookup that would be **new work** in a workflow the host has stopped: a fresh lookup, and the lookup at the replay frontier of a defer segment (a segment over a run with history starts in replay, so its body's first new side effect arrives there; cleat#4143). A lookup that finds a recorded value is answered, because reading history is not new work. The guest's function never runs for a value that could not be recorded; check it first, as for every other call. The function the guest runs between the two calls must make no host call: a host call consumes a step, and the `cleat_side_effect` that follows would then record at the wrong one.

An SDK implements a side effect as `recorded = lookup(); if recorded: return it; v = fn(); return side_effect(v)`. Measured on a real worker, an SDK that does this runs `fn` exactly once across a first run and its replays.

### Workflow identity

#### 2.44 `cleat_workflow_id`

Get the current workflow's unique identifier.

```
(func (import "env" "cleat_workflow_id")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `id_ptr` | `i32` | Output buffer for workflow ID |
| `id_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `idLen` — bytes written to ID buffer |

#### 2.45 `cleat_run_id`

Get the current workflow run's unique identifier.

```
(func (import "env" "cleat_run_id")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `id_ptr` | `i32` | Output buffer for run ID |
| `id_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `idLen` — bytes written to ID buffer |

### Messaging / scheduling

#### 2.46 `cleat_send`

Send a fire-and-forget request to an external service.

```
(func (import "env" "cleat_send")
  (param i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `svc_ptr` | `i32` | Service name pointer |
| `svc_len` | `i32` | Service name length |
| `op_ptr` | `i32` | Operation name pointer |
| `op_len` | `i32` | Operation name length |
| `req_ptr` | `i32` | Request JSON pointer |
| `req_len` | `i32` | Request JSON length |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

#### 2.47 `cleat_schedule_invoke`

Schedule a delayed one-shot invocation of an external service operation.

```
(func (import "env" "cleat_schedule_invoke")
  (param i32 i32 i32 i32 i32 i32 i64)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `svc_ptr` | `i32` | Service name pointer |
| `svc_len` | `i32` | Service name length |
| `op_ptr` | `i32` | Operation name pointer |
| `op_len` | `i32` | Operation name length |
| `req_ptr` | `i32` | Request JSON pointer |
| `req_len` | `i32` | Request JSON length |
| `delay_ms` | `i64` | Delay in milliseconds before invocation |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |

### HTTP fetch

#### 2.48 `cleat_fetch`

> **Off by default on a `cleat-worker`; enabled by `--enable-workflow-fetch`.**
> A worker installs a `Fetcher` only when started with that flag. Without it
> every `cleat_fetch` fails with an error that names the flag. An engine
> embedded as a library supplies its own with `engine.WithFetcher(...)`.
>
> The flag grants the ability to *attempt* a request, not a destination. The
> worker's `Fetcher` goes through the same egress guard as
> `DurableCall("http", "fetch")`: the floor (loopback, link-local, RFC1918) is
> always refused, `--egress-allowlist` narrows what the deployment may reach, and
> the requesting tenant's own list must permit the host, where an empty list
> permits nothing. A response body larger than
> `--workflow-fetch-max-response-bytes` (default 1 MiB) fails the call with an
> error naming the cap. Unlike `DurableCall("http", "fetch")` it sends no
> `Idempotency-Key` header and does not resolve `${secret:name}` references.
> See `docs/operations/egress-policy.md`. cleat#3377.
>
> Re-derive where the worker installs it:
>
>     git ls-files '*.go' | xargs grep -n 'WithFetcher(' | grep -v _test.go
>
> Until cleat#3377 this entry said a stock worker "cannot serve this call and
> never could", because nothing installed a `Fetcher` (IMPROVEMENT-PLAN.d 3.317).

Perform an HTTP fetch request. The method, URL, headers (JSON), and body are all configurable.

```
(func (import "env" "cleat_fetch")
  (param i32 i32 i32 i32 i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `method_ptr` | `i32` | HTTP method pointer (e.g. "GET", "POST") |
| `method_len` | `i32` | HTTP method length |
| `url_ptr` | `i32` | URL pointer |
| `url_len` | `i32` | URL length |
| `headers_ptr` | `i32` | JSON object of headers |
| `headers_len` | `i32` | Headers JSON length |
| `body_ptr` | `i32` | Request body pointer |
| `body_len` | `i32` | Request body length |
| `response_ptr` | `i32` | Output buffer for response |
| `response_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success |
| 32-63 | `responseLen` — bytes written to response buffer |

### JSON validation helpers

#### 2.51 `cleat_json_parse`

Parse and validate a JSON string. Returns the canonical (re-serialized) form of the input JSON.

```
(func (import "env" "cleat_json_parse")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `json_ptr` | `i32` | JSON string pointer |
| `json_len` | `i32` | JSON string length |
| `out_ptr` | `i32` | Output buffer for normalized JSON |
| `out_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success, non-zero = invalid JSON |
| 32-63 | `bytesWritten` — bytes written to output buffer |

If `errCode != 0`, the input was not valid JSON and `bytesWritten` is 0.

#### 2.52 `cleat_json_stringify`

Validate and re-serialize a JSON value. Identical behavior to `cleat_json_parse` — both parse then re-serialize via the host's `encoding/json`. Provided as a semantic alias for SDK ergonomics.

```
(func (import "env" "cleat_json_stringify")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `value_ptr` | `i32` | JSON value pointer |
| `value_len` | `i32` | JSON value length |
| `out_ptr` | `i32` | Output buffer for serialized JSON |
| `out_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-31 | `errCode` — 0 = success, non-zero = invalid JSON |
| 32-63 | `bytesWritten` — bytes written to output buffer |

### Plugin extensions

#### 2.49 `plugin_call`

Host-only extension for plugin function calls. Not included in the Go SDK generator; available for non-Go WASM modules.

```
(func (import "env" "plugin_call")
  (param i32 i32 i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `plugin_name_ptr` | `i32` | Plugin name pointer |
| `plugin_name_len` | `i32` | Plugin name length |
| `function_name_ptr` | `i32` | Function name pointer |
| `function_name_len` | `i32` | Function name length |
| `input_ptr` | `i32` | Input JSON pointer |
| `input_len` | `i32` | Input JSON length |
| `response_ptr` | `i32` | Output buffer for response |
| `response_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-7 | `errCode` |
| 8-39 | `callErrorCode` — 0 when errCode is 0 or 1; otherwise classifies the failure (§§ "Output truncation", "Retry refusal", "Output write failure" below document which values are in use) |
| 40-63 | `responseLen` — bytes written to response buffer |

#### 2.50 `plugin_call_streaming`

Host-only extension for streaming plugin function calls. Same signature as `plugin_call`; the host handles streaming at the transport layer.

```
(func (import "env" "plugin_call_streaming")
  (param i32 i32 i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `plugin_name_ptr` | `i32` | Plugin name pointer |
| `plugin_name_len` | `i32` | Plugin name length |
| `function_name_ptr` | `i32` | Function name pointer |
| `function_name_len` | `i32` | Function name length |
| `input_ptr` | `i32` | Input JSON pointer |
| `input_len` | `i32` | Input JSON length |
| `response_ptr` | `i32` | Output buffer for response |
| `response_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:**

| Bits | Meaning |
|---|---|
| 0-7 | `errCode` |
| 8-39 | `callErrorCode` — 0 when errCode is 0 or 1; otherwise classifies the failure (§§ "Output truncation", "Retry refusal", "Output write failure" below document which values are in use) |
| 40-63 | `responseLen` — bytes written to response buffer |

### Previously undocumented functions

> Added 2026-08-09, re-derived 2026-09-06 and again 2026-09-13. **Exactly three
> exports carry no `cleat_` prefix** — `plugin_call`, `plugin_call_streaming`,
> `set_query_state` — which is the part that does not drift, and the reason a
> prefix-anchored scan under-counts by three while still returning a plausible
> total. The total itself is a query, not a number; run the commands below.
>
> ```
> python3 -c "import re;print(len(set(re.findall(r'\.Export\("([^"]+)"\)',
>   open('engine/imports.go').read()))))"
> grep -oE '"cleat_[a-zA-Z_]+"|"set_query_state"|"plugin_call[a-zA-Z_]*"' \
>   engine/wasmtime_hostfuncs*.go engine/backend_wasmtime*.go | cut -d: -f2 | sort -u | wc -l
> ```
>
> The two must agree. They are the registration table and the wasmtime binding
> site, and #452 is what happens when they do not: expected values are omitted
> here on purpose, because a stale annotation beside a live command is read as
> the answer and the command is not run.
>
> **The registered count has moved twice since this note was added**: 59 → 58
> when #582 removed `cleat_child_workflow_in_schema` (2026-09-02) → 52 when
> #767 removed the six-call durable-state family (2026-09-05).
>
> That lands on the same number this document *claimed* before the note was
> written, and the two 52s are different sets — the old one was the 59
> registered minus the seven listed below, which were registered but
> undocumented; today's is the 59 minus `cleat_child_workflow_in_schema` and
> the six state calls, with all seven below now documented. Naming the
> coincidence because it is the kind that reads as corroboration: a number
> that matches a remembered one is the number least likely to be re-derived.
>
> **That is no longer true, and the sentence it replaces is a worked example of
> its own subject.** It read "Seven entries in this document describe host calls
> that no longer exist — the six `cleat_*_state` calls and
> `cleat_child_workflow_in_schema`", and it was correct when written. The
> entries went with #767 and #582; the sentence announcing them did not, so it
> outlived its referent by two days and was repeated to a user as an open
> defect on 2026-09-07.
>
> **Its evidence could not have caught that**, which is the part worth keeping.
> The citation was `grep -c cleat_set_state ABI.md engine/imports.go` → 2 and 0,
> and `grep -c` counts lines containing a name. Every remaining occurrence in
> this file is a *retraction* — a changelog row recording the removal, and the
> sentence above — so the count it returns rises as the entries are more
> thoroughly documented as gone. It reads 3 today, with zero entries left. That
> is the "a text search cannot tell a thing from a sentence about the thing"
> trap in CLAUDE.md §Build, and the fix there applies unchanged: **anchor to
> where the artifact lives.** An entry is a heading; a retraction is prose in a
> body and can never start one.
>
>     # documented entries vs engine exports -- both differences must be empty
>     comm -3 <(grep -oE '^#### 2\.[0-9]+[a-z]? `[a-z_]+`' ABI.md \
>                 | sed 's/.*`\(.*\)`/\1/' | sort -u) \
>             <(grep -oE '\.Export\("[^"]+"\)' engine/imports.go \
>                 | sed 's/.*Export("//;s/")//' | sort -u)
>
> Measured 2026-09-07: 52 documented, 52 exported, both differences empty. Run
> it before quoting either number — this note has now been wrong in both
> directions.
>
> The two commands at the top of this note — not the `comm` above, which
> compares this document against the engine — read two different
> registrations, and they must agree. `engine/imports.go` is the wazero
> `engine.Runtime` used by CLI and test tooling; the other is the wasmtime
> backend a worker runs. `engine/hostabi_runtime_parity_test.go` enforces it. Until 2026-09-06 this
> note called them "both backends". There is only one backend: the wazero one
> was deleted in #459 (2026-08-10). What is importable does not differ between
> them; how it is fenced does (see `docs/explanation/security-model.md`). The seven functions below existed in
> `engine/imports.go` and the wasmtime registration files with no ABI entry
> at all. The first five are ordinary host calls; the last two
> (`cleat_poll_work`, `cleat_complete`) are internal plumbing specific to the
> Go `wasip1` export/dispatch protocol, not calls a workflow author invokes
> directly — documented here for completeness, not as an integration target
> for a new language SDK.

#### 2.53 `cleat_await_any_child`

Wait for the first of several child workflows to complete (race semantics).
Companion to `cleat_await_all_children` (§2.23), which waits for all of them.

```
(func (import "env" "cleat_await_any_child")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `run_ids_json_ptr` | `i32` | Pointer to JSON array of candidate run IDs |
| `run_ids_json_len` | `i32` | Length of the run IDs JSON |
| `result_ptr` | `i32` | Output buffer for the winning child's result |
| `result_max_len` | `i32` | Output buffer capacity |

**Return packing:** same shape as `cleat_await_child` (§2.22) — `errCode` /
`resultLen`. Implemented in `engine/children.go`
(`(*execSession).AwaitAnyChild`).

**Suspension word:** while NO listed child has finished, the call returns `1 << 62`, exactly as `cleat_await_child` does (§2.22), and the host records the await empty. The same obligations hold: test the word before decoding, and stop. On the component path the word is answered as `err(suspended)` (cleat#5185).

#### 2.54 `cleat_poll_child`

Non-blocking check for whether a single child workflow has completed, without
suspending. Companion to `cleat_await_child` (§2.22), which blocks.

```
(func (import "env" "cleat_poll_child")
  (param i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `run_id_ptr` | `i32` | Child run ID pointer |
| `run_id_len` | `i32` | Child run ID length |
| `result_ptr` | `i32` | Output buffer for the child's result, if complete |
| `result_max_len` | `i32` | Output buffer capacity |

**Return packing:** `errCode` / `resultLen`, as `cleat_await_child`, except
this call never suspends — an incomplete child is reported as such rather
than blocking. Implemented in `engine/children.go`
(`(*execSession).PollChild`).

#### 2.55 `cleat_schedule_cron`

Register a recurring cron trigger for a workflow. Corresponds to
`HostCalls.ScheduleCron` and the `cron` package surfaced to Go SDK authors.

```
(func (import "env" "cleat_schedule_cron")
  (param i32 i32 i32 i32 i32 i32 i32 i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `workflow_name_ptr` / `_len` | `i32` | Target workflow definition name |
| `cron_expr_ptr` / `_len` | `i32` | Cron expression |
| `timezone_ptr` / `_len` | `i32` | IANA timezone; empty means the default timezone |
| `input_ptr` / `_len` | `i32` | Input JSON for each triggered run |
| `id_ptr` | `i32` | Output buffer for the new schedule ID |
| `id_max_len` | `i32` | Output buffer capacity |

**Return packing:** `errCode` / schedule-ID length, in the same 32/32 split
used by `cleat_child_workflow_with_options` (§2.20). Implemented in
`engine/schedules.go` (`(*execSession).ScheduleCron`).

#### 2.56 `cleat_delete_cron`

Remove a previously registered cron schedule by ID.

```
(func (import "env" "cleat_delete_cron")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `schedule_id_ptr` | `i32` | Schedule ID pointer |
| `schedule_id_len` | `i32` | Schedule ID length |

**Return packing:** `errCode` only (0 = success). Implemented in
`engine/schedules.go` (`(*execSession).DeleteCron`).

On the component path the WIT import `durable-delete-cron` returns `result<_, call-failure>` since 0.8.0
(cleat#5176, 2.26e): a delete refused in a defer segment is `err(suspended)` and a store failure is
`err(failed)`, where the import had no return value and both were invisible. The packed word above is unchanged.

#### 2.57 `cleat_list_crons`

List the calling tenant's registered cron schedules as a JSON array.

```
(func (import "env" "cleat_list_crons")
  (param i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `out_ptr` | `i32` | Output buffer for the JSON array |
| `out_max_len` | `i32` | Output buffer capacity |

**Return packing:** the simple layout: `errCode` 0-31 and `resultLen` 32-63 (bytes
written).

This said "in the same shape as `cleat_call`" until cleat#4297, which was wrong: that is the
other layout. The engine packs it with `packSimpleResult`, and the Rust and Java guests
decode it with `decode_simple_result` and `decodeSimpleErrCode` / `decodeSimpleExtra`.
Implemented in `engine/schedules.go` (`(*execSession).ListCrons`).

On the component path the WIT import `durable-list-crons` returns `result<string, call-failure>` since 0.8.0
(cleat#5177, 2.26e): a store failure is `err(failed)`, where it arrived as a successful string holding the message.
The packed word above is unchanged.

#### 2.58 `cleat_poll_work` (internal — Go `wasip1` dispatch protocol)

Not a workflow-author-facing call. Generated Go WASM `main()` stubs call this
to receive the entry point name and input before dispatching; the host-side
implementation is a stub that always returns 0 (`engine/imports.go`). A new
language SDK does not need to replicate this — it exists because of how the
Go `wasip1` export wrapper is structured, not because of anything the ABI
requires generally.

```
(func (import "env" "cleat_poll_work")
  (param i32 i32 i32 i32)
  (result i64))
```

#### 2.59 `cleat_complete` (internal — Go `wasip1` dispatch protocol)

Not a workflow-author-facing call. The generated export wrapper calls this
immediately before returning, so the worker can capture the result even if
the Go WASI runtime subsequently calls `proc_exit` (which would otherwise
overwrite the normal return value). `status=0` means the result is a JSON
success payload; `status=1` means it is an error message.

```
(func (import "env" "cleat_complete")
  (param i32 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `status` | `i32` | 0 = success, 1 = error |
| `result_ptr` | `i32` | Result or error message pointer |
| `result_len` | `i32` | Result or error message length |

---

## 3. Memory Layout

### Scratch Region

The host writes input JSON and reads output from a scratch region in the WASM module's
linear memory. The region's base is **not a fixed address**: the host places it one guard
page past the end of the module's current memory, with a floor of 10 MiB
(`engine/runtime.go`):

```
scratchBase  = max(currentMemorySize + 65536, 0xA00000)
inputOffset  = scratchBase
outputOffset = scratchBase + OutBufSize
```

The 10 MiB floor exists because the Java/TeaVM SDK hardcodes that
convention and breaks if the region moves below it. A module whose heap already exceeds
10 MiB gets a correspondingly higher base.

| Offset | Size | Use |
|---|---|---|
| `scratchBase` (≥ `0xA00000`, 10 MiB) | Variable, up to `OutBufSize` | Input JSON written by host |
| `scratchBase + OutBufSize` | `OutBufSize` bytes (1048576) | Output buffer read by host |

The host grows linear memory to at least `scratchBase + 2 × OutBufSize` before calling an
export. With the region at its 10 MiB floor that is `0xC00000` (12 MiB).

`OutBufSize` is `engine/memory.go`'s `DefaultOutBufSize` (1 MiB) and is the value passed as
every `*_max_len` parameter in this document.

> This section previously described a fixed `0xA00000`/`0xA10000` layout with a 65536-byte
> output buffer and a 10 MiB + 128 KiB growth target. All three were wrong: the buffer is
> 16× larger than stated, the output offset is 1 MiB past the base rather than 64 KiB, and
> the base is dynamic. An SDK sized from the old text would under-allocate.

### WASM Page Size

1 page = 65536 bytes (64 KiB). The host uses this for memory growth calculations.

---

## 4. Language Implementations

### Reference Implementations

| Language | Status | File |
|---|---|---|
| **Go** | Production | SDK: `cleat/runtime.go`, WASM gen: `internal/wasm/` |
| **Rust** | Proof of concept | `examples/rust-workflow/src/` |

### Implementing a new language

To add support for a new language, you need:

1. **Host function declarations** — Declare every `env` import with correct WASM types. The count
   moves — 59 → 58 → 52 → 54 over three months, each value correct when written — so re-derive it
   rather than quoting one: `grep -oE '\.Export\("[^"]+"\)' engine/imports.go | sort -u | grep -c .`
   Do not put `cleat_` in that pattern: three exports are unprefixed.
2. **String helpers** — Read/write strings from linear memory at `(ptr, len)` pairs.
3. **Bit-packing decode** — Extract result values from packed `i64` returns per the tables above.
4. **Export wrapper** — A function with signature `(args_ptr, args_len, out_ptr, max_out_len) -> i64` that deserializes JSON args, calls the workflow, serializes the result, and encodes the packed return.
5. **Build configuration** — Target `wasm32-wasip1` (or `wasm32-unknown-unknown` if no WASI needed) and produce a shared library (`.wasm`).

The Rust implementation at `examples/rust-workflow/src/` serves as a reference for non-Go languages.

---

## 5. Changelog

| Version | Date | Changes |
|---|---|---|
| — | 2026-12-31 | **Removed `cleat_register_query_handler`** (was §2.25) and the `durable-register-query-handler` function of the `cleat:host-calls/durable-handlers` component interface that wrapped it (cleat#4108, owner decision: a breaking change is acceptable now). It recorded a handler name and nothing read it back: no worker code routed an external query to it, and every SDK had dropped its wrapper on 2026-08-09 (`docs/determinism.md`, "Why there is no RegisterQueryHandler"). Use `set_query_state` (§2.27), which is durable and readable at `GET /api/workflows/:id/query?key=X`. **There is no compatibility shim.** A guest that still imports it fails at link, naming the import, instead of instantiating and calling a no-op. Every Python workflow built before this change imports it, because a componentize-py component imports the whole world, so **every such workflow must be rebuilt and redeployed**, and a run of an old build that is still in flight is expected to fail when it next resumes, because resuming re-instantiates the component its definition version pins (derived from the replay model, not exercised; operators let those drain before upgrading the worker). Go, Rust, Java and TypeScript core modules emit no such import and are unaffected. **No `CurrentABIVersion` or `MinCompatibleVersion` bump:** §2.26a states that `CurrentABIVersion` bumps for a new import, a changed arity or a changed layout, and a removal is none of those; `MinCompatibleVersion` is a per-module field a build stamps (`wasm/metadata.go`), not a worker-wide floor, and the §5 rows for the 2026-09-02 and 2026-09-05 removals also carry no bump. The refusal is carried by the link failure and by the capability registry: `contract/capabilities.yaml` goes to `registry_version: 2` and the row `call.cleat_register_query_handler` is retired with `removed_registry: 2` (an id is never reused). **§2.25 is left vacant rather than renumbering**, per the §2.21 precedent. Count exports with `grep -oE '\.Export\("[^"]+"\)' engine/imports.go | sort -u | grep -c .`. |
| — | 2026-12-31 | **`cleat_resolve_promise` and `cleat_reject_promise` added to the stop-sentinel table in §2** (cleat#4101). Both have refused in a defer segment's body since cleat#4079 part 3, by the dispatcher default (neither step declares a `Refuse`), and the table, last re-derived on 2026-09-07, was not re-run after that change and omitted both. Measured against a real store on PostgreSQL, MySQL and SQL Server: a segment body's call returns `0x80000000`, the promise row still reads pending and no `promise_resolved` or `promise_rejected` event is recorded, while the ordinary-session control settles the row. They return `packSimpleResult(1, 0)`, so bit 31 is the top bit of `errCode` (bits 0-31, no upper field; see 2.36 and 2.37). No behaviour changed. |
| — | 2026-12-31 | **`cleat_signal_workflow` code 5, and an in-workflow send is effectively-once** (cleat#4135, cleat#4136). An engine with no signal store used to record a send and report 0 while delivering nothing; a fresh send now returns `0xFFFFFFFF_00000005` (terminal), and a send already in the history still replays as recorded. A send from a run now carries a key from its run, guest step, target and name, so a replay after a crash between the delivery and its event is absorbed and reads 0; a replay after the key's TTL (720 hours by default) delivers again. |
| — | 2026-12-05 | **`cleat_poll_update`'s envelope carries the caller.** The buffer is `{"name","payload","request_id"}` plus an optional `"caller"` key, always last, present only when the update has a recorded caller (cleat#4514). Additive and optional: a guest that ignores it is unaffected, and `CurrentABIVersion` is unchanged. The Go and Python SDKs gain `UpdateCaller()` / `update_caller()`; the other SDKs' accessors are not in this release. |
| — | 2026-11-19 | **`cleat_signal_workflow` now reports a refused delivery** (cleat#4102). The signal store's error used to be logged and dropped and the call returned 0. It now returns `errCode` 3 (delivery failed, retryable) or 4 (target not found, terminal, identical for a foreign and a nonexistent target) in the existing result word, delivers BEFORE recording, and records the outcome so replay returns it; the authorization refusal (`errCode` 2) is recorded the same way. Delivery is at-least-once. No signature changes. |
| — | 2026-11-19 | **`cleat_await_promise`: a `timeout_ms` of zero or less now means do not wait** (cleat#4144). It used to suspend the run with a deadline of now, so every wake suspended again (the cleat#1331 loop). An already-settled promise is still returned; a pending one reports `timedOut` at once. The outcome is recorded as one event and a replay returns it from the record, never from a fresh look at the store; the same now holds for a `cleat_await_signals` of zero or less, which used to record nothing and, on replay, ran every durable call recorded after the poll a second time (cleat#4153; both defects are in v0.5.0). No signature change. |
| — | 2026-11-18 | **`cleat_delete_cron` now returns the stop sentinel** (cleat#4083). A defer segment's workflow body, past recorded history, deleted a schedule from a real store; `DeleteCron` now consults `stopBeforeNewWork` like `ScheduleCron`. Its layout is `errCode` only, so bit 31 is the top bit of `errCode` and a guest that decodes first reads a refused delete as an error code, or, in a one-byte decoder, as success. §2.56 is unchanged. Added to the table above; re-derived with the query below, which differed from the table by exactly this one call. |
| — | 2026-11-18 | **`cleat_create_promise` and `cleat_set_scope` now return the stop sentinel** (cleat#4091). A defer segment's workflow body, past recorded history, wrote a promise row and took a 24-hour scope key on a real store; both now consult `stopBeforeNewWork`. Both pack `packSimpleResult` (upper field 32-63, `errCode` 0-31), so they join the second row of the table above and no layout is added. §2.34 and §2.38 are unchanged. Re-derived with the query below, which differed from the table by exactly these two calls. |
| — | 2026-10-26 | **`cleat_await_promise` joins the stop-sentinel table in §2 (cleat#3383).** A fresh await that has to wait now returns the sentinel instead of `timedOut = 1` with `errCode = 0`, which is byte-identical to a genuine timeout and which no SDK's `await_promise` binding distinguished from one: the guest took its timeout branch and made a durable call before the run suspended. The word is unchanged for every other case, including a deadline that has really passed, so an SDK that has not added the stop check reads a suspend as it always did. The three suspend sites are the first await, a wake on an await recorded with no timeout, and an early wake; the deadline-passed return is the one genuine timeout and stays. Same shape as the `cleat_await_signals` change in cleat#3378. |
| — | 2026-09-11 | **Added `cleat_start_detached`** (§2.24a), which is `cleat_run_detached` with the run id written back — `engine/children.go` already computed it and discarded it, leaving a detached run unaddressable from the guest that started it (cleat#1154). **`cleat_run_detached` is unchanged and both stay registered**, because a host call's arity is part of its import type: widening the existing one is a hard link error that stops every already-deployed binary instantiating, measured for `cleat_create_promise` in IMPROVEMENT-PLAN §3.55. Same shape as `cleat_poll_update`/`cleat_complete_update` in #868. Documented count 52 → **54 exports total**. Both calls share one host body, so a history written by either replays against the other, and on replay the id comes from the recorded `run_detached` event rather than a fresh start. The stop-sentinel table in §2 goes 18 → **19**: `StartDetached` reaches `callSuspendSentinel` only through the shared body, so the transitive closure in that section's query is what finds it — a one-level scan would miss it exactly as it missed both child-workflow calls. Bound in Go, Rust (`start_detached`), Java (`startDetached`) and AssemblyScript (`startDetached`); **not Python**, because a string return cannot use the `-> u64` WIT shape `durable-run-detached` has and an out-pointer does not survive component dispatch, which writes into a host buffer — recorded in `sdkUnreachedBaseline`. |
| — | 2026-09-07 | **Corrected the stop-sentinel table in §2, which was wrong in both directions.** It named `cleat_plugin_call` and `cleat_plugin_call_streaming` — neither is a WASM import name. The imports are `plugin_call` and `plugin_call_streaming`, unprefixed, as §2.49 and §2.50 have always said; the `cleat_`-prefixed forms are the *Rust* function names in `crates/cleat-sdk/src/host_calls.rs`, which carry `#[link_name = "plugin_call"]`. A binding written from that table alone fails to instantiate. This is the prefix assumption CLAUDE.md §Build warns about, reaching a document whose own headings had it right. And the table was incomplete: **18** host calls return the sentinel across **six** result layouts, not the 7 across 4 that were listed. The eleven missing were `cleat_call_heartbeat`, `cleat_send`, `cleat_schedule_invoke`, `cleat_run_detached`, `cleat_poll_update`, `cleat_complete_update`, `cleat_side_effect`, `cleat_fetch`, `cleat_acquire_lock`, `cleat_schedule_cron` and `cleat_signal_workflow` — and bit 31 falls inside a live field for all but two of the eighteen, so the "check the sentinel first" ordering requirement applied to sixteen calls while being stated for one. Six layouts independently matches `engine/memory.go`, which states the free window over "all six layouts that can start fresh work" with `packSleepResult` as the seventh. §2 now carries the query that regenerates the list, with a negative control (`cleat_sleep`) and a known-positive (deleting the sentinel from `DurableCallWithHeartbeat` must drop 18 to 17); the first draft of that query read one level of function body and returned **16**, silently missing both child-workflow calls, whose sentinel is reached only through `childWorkflowWithVersion`. Also retired the note claiming seven entries describe removed host calls — true when written, false since #767 and #582, and cited by a `grep -c` that counts retractions. |
| — | 2026-09-05 | **Removed the durable-state family** — `cleat_set_state`, `cleat_get_state`, `cleat_delete_state`, `cleat_incr_state`, `cleat_has_state`, `cleat_list_state` (was §2.28-§2.33) — together with the `cleat:host-calls/durable-stream-state` component interface. Neither Temporal nor DBOS has state scoped beyond a single workflow; only Restate does, and cleat's was run-scoped, so it looked like Restate's and behaved like a local variable. Within a run the API was exactly equivalent to one, because replay re-executes the workflow and rebuilds either. Documented count 58 → **52 exports total**, of which **49 are `cleat_`-prefixed**. Both numbers are true and they will be quoted interchangeably unless a doc says which it means: `plugin_call`, `plugin_call_streaming` and `set_query_state` carry no prefix, so a `grep 'cleat_'` over this surface undercounts by three and any table driven off that prefix silently omits them. Count with `grep -oE '\.Export\("[^"]+"\)' engine/imports.go | sort -u | grep -c .` **§2.28-§2.33 are left vacant rather than renumbering**, per the §2.21 precedent. `set_query_state` is unaffected and remains the queryable-state mechanism (the DBOS `setEvent` equivalent), as does the `set_scope`/`get_scope` family, which acquires a concurrency key and is not a state feature. `EventCodeStateMutation = 16` is RETIRED, not reused: the compaction decoder has no default case, so reusing the number would make pre-existing histories decode silently into empty records. See IMPROVEMENT-PLAN §3.216. |
| — | 2026-09-02 | **Removed `cleat_child_workflow_in_schema`** (was §2.21) and the `cleat:host-calls/durable-extended-children` component interface that wrapped it. It wrote a child workflow row directly into another PostgreSQL schema, which made the other deployment's schema part of this one's API and had no settled answer for whose tenant the child belonged to. Cross-pool work goes through the other pool's API instead. Documented count 59 → 58 on both backends. No `CurrentABIVersion` bump: nothing that remains changed shape, and there are no deployed guests importing it. **§2.21 is left vacant rather than renumbering §2.22-§2.59**, because the numbers are referenced from commit messages and IMPROVEMENT-PLAN entries; a gap is cheaper to read than a shift. See IMPROVEMENT-PLAN §3.78. |
| — | 2026-08-09 | Documentation-only: added §2.53-2.59 for seven host functions (`cleat_await_any_child`, `cleat_poll_child`, `cleat_schedule_cron`, `cleat_delete_cron`, `cleat_list_crons`, `cleat_poll_work`, `cleat_complete`) that were registered in `engine/imports.go` and the wasmtime backend with no ABI entry at all. Updated documentation count from 52 to 59. As with the version-number note at the top of this file: no `CurrentABIVersion` bump, because nothing about the wire contract changed -- only what this document said about it. |
| 5 | 2026-05-15 | Added Section 6: Cross-Language Determinism specification covering IEEE 754 floats, map iteration order, JSON canonicalization, GC timing, and RNG. Added cross-language replay guarantee. |
| 4 | 2026-05-13 | Added `cleat_json_parse` (2.51) and `cleat_json_stringify` (2.52) host functions for JSON validation and normalization via the host runtime. Bumped ABI_VERSION to 4. |
| — | 2026-11-19 | **Added `cleat_side_effect_recorded`** (§2.43a) and changed `cleat_side_effect` on replay to return the recorded value instead of failing when the guest computed a different one (cleat#4113, owner decision: a side effect freezes a value). Additive: no existing import changes. |
| 3 | 2026-05-09 | Expanded from 22 to 50 documented host functions. Added all missing imports: `cleat_continue_as_new_versioned`, `cleat_child_workflow_with_options`, `cleat_child_workflow_in_schema`, `cleat_send_signal_and_wait`, `cleat_reply_to_signal`, `cleat_signal_workflow`, `cleat_set_scope`, `cleat_get_scope`, `cleat_uuid`, `cleat_acquire_lock`, `cleat_release_lock`, `cleat_side_effect`, `cleat_workflow_id`, `cleat_run_id`, `cleat_resolve_promise`, `cleat_reject_promise`, `cleat_send`, `cleat_schedule_invoke`, `cleat_register_query_handler`, `cleat_run_detached`, `cleat_set_state`, `cleat_get_state`, `cleat_delete_state`, `cleat_incr_state`, `cleat_has_state`, `cleat_list_state`, `cleat_fetch`, `plugin_call_streaming`. Reorganized into logical groups. Updated documentation count from 18 to 50. |
| 2 | 2026-05-06 | Added `cleat_call_retry`, `cleat_call_heartbeat`, `cleat_await_all_children`, and `plugin_call` host functions. Updated documentation count. |
| 1 | 2026-05-05 | Initial ABI specification. 15 host function imports, export convention, memory layout. |

---

## 6. Cross-Language Determinism

Cleat workflows must produce identical event histories and results when replayed, regardless of which language compiled the WASM module. This section defines the determinism contract that all language SDKs must satisfy.

### 6.1 IEEE 754 Float Arithmetic

All numeric operations MUST conform to IEEE 754-2019. The cleat host runtime does not canonicalize float values in linear memory — each SDK is responsible for ensuring deterministic float behavior.

**NaN canonicalization**: All NaN values MUST be normalized to a single canonical representation when serialized to JSON or compared for equality. The canonical NaN for f64 is quiet NaN with positive sign (`0x7FF8000000000000`). SDKs SHOULD route floats through `cleat_json_stringify` (ABI 2.52) rather than language-native float-to-string conversions, as the host's `encoding/json` produces consistent float representations.

**Minimum requirements**:

| Requirement | Details |
|---|---|
| IEEE 754 conformance | Required. Implementations must follow IEEE 754 for all float operations. |
| NaN type | Use quiet NaN (not signaling). The host interprets signaling NaN as quiet NaN when read from WASM linear memory. |
| NaN canonical form | Canonicalize to `+qNaN` before any comparison or JSON output. |
| Float→string | Route through host `cleat_json_stringify` for cross-language consistency. |

### 6.2 Map Iteration Order

When workflow behavior depends on map iteration order (e.g., iterating over a `HashMap` to produce a JSON request, or selecting the "first" entry), the iteration order MUST be deterministic.

**Rule**: Map keys MUST be iterated in sorted order (lexicographic string comparison by Unicode codepoint, consistent across all languages).

**Per-language guidance**:

| Language | Deterministic map type | Non-deterministic (avoid) |
|---|---|---|
| Go | `map[key]value` + `sort.Strings(keys)` before iteration | Raw `for k, v := range m` iteration |
| Rust | `BTreeMap<K, V>` (default for `serde_json::Map`) | `HashMap<K, V>` when used with non-default hasher or when order-dependent logic is applied |
| Python | `dict` + `sorted(d.keys())` or `sort_keys=True` | Raw `for k in d` (insertion-order in 3.7+ but not guaranteed across implementations) |

**When this matters**: Map iteration order only matters when the workflow logic depends on it. If a map is only used for lookups (get by key), iteration order is irrelevant. If iteration order affects which host call is made next or what JSON is produced, use sorted iteration.

### 6.3 JSON Serialization

All JSON output from workflows MUST be canonical to enable bit-identical cross-language comparison.

**Canonical JSON requirements**:

| Requirement | Spec |
|---|---|
| Key ordering | Sorted lexicographically by Unicode codepoint (Go `encoding/json` default) |
| Whitespace | Compact: no trailing whitespace, no spaces after `:` or `,` |
| Null handling | Explicit `null` for optional fields, not omitted |
| Numeric precision | IEEE 754 double precision (f64). Minimal representation: `1.0` not `1.00`, `1e10` not `10000000000`. No leading zeros. |
| String escaping | Minimal required: `"`, `\`, control chars (U+0000–U+001F) escaped as `\n`, `\t`, `\\`, `\"`, or `\u00XX`. Unicode safe characters left unescaped. |
| Boolean | `true` / `false` (lowercase) |
| Array | `[...]` with no trailing comma |

**Implementation**: SDKs SHOULD route workflow result JSON through the host's `cleat_json_stringify` (ABI 2.52). The host normalizes JSON through Go's `encoding/json` (parse into `interface{}`, then `json.Marshal`), which produces sorted keys and canonical formatting.

For intermediate JSON (e.g., request payloads for `cleat_call`), canonical JSON is not strictly required since the engine matches replay events by step index and service/operation, not by request content. However, canonical intermediate JSON improves debuggability and reduces the risk of non-deterministic workflow behavior.

### 6.4 GC Timing

Garbage collection timing is NOT deterministic across languages, WASM runtimes, or even across runs of the same language. Workflows MUST NOT rely on GC timing for correctness.

**Rules**:

- **No finalizer-based cleanup**: Do not use destructors, `Drop` impls, `__del__`, `finalize()`, or any finalization mechanism for workflow-semantic operations (e.g., releasing resources, sending notifications).
- **Use `cleat_defer`**: The `cleat_defer` host function (ABI 2.10) records cleanup callbacks in event history. On replay, deferred callbacks are replayed deterministically.
- **Memory pressure is non-deterministic**: The point at which GC runs depends on memory pressure, which varies across languages and runs. A workflow that behaves differently when GC runs at different points is non-deterministic.

**Example — INCORRECT** (uses Drop for cleanup):
```rust
struct Reservation { id: String }
impl Drop for Reservation {
    fn drop(&mut self) {
        // WRONG: GC-timed — not replayable
        release_reservation(&self.id);
    }
}
```

**Example — CORRECT** (uses cleat_defer):
```rust
fn place_order(h: &HostCalls, input: PlaceOrderInput) -> Result<String, String> {
    h.cleat_defer("release_inventory", &serde_json::json!({"reservation_id": reservation_id}).to_string());
    // ... payment, shipping ...
    Ok(tracking_id)
}
```

### 6.5 Random Number Generation

All random values used in workflows MUST come from `cleat_random` (ABI 2.6). The host records the returned value in event history and replays the same value on subsequent replays.

**DO NOT USE**:
- Go: `math/rand`, `crypto/rand`
- Rust: `rand::random()`, `rand::thread_rng()`
- Python: `random.random()`, `secrets.*`

These are non-deterministic and will cause replay divergence errors.

**Example — INCORRECT**:
```go
import "math/rand"
id := rand.Int63()  // WRONG: non-deterministic — replay will diverge
```

**Example — CORRECT**:
```go
id, _ := h.DurableRandom()  // Uses cleat_random — deterministic on replay
```

Use `cleat_uuid` (ABI 2.40) for deterministic UUID generation from a seed.

### 6.6 SDK Compliance Matrix

| Requirement | Go SDK | Rust SDK | Python SDK |
|---|---|---|---|
| IEEE 754 floats | ✅ Go float64 | ✅ f64 | ✅ float |
| NaN canonicalization | ⚠️ via host json_stringify | ⚠️ via host json_stringify (added in cleat-207) | ⚠️ verify |
| Map iteration order | ⚠️ manual sort required | ✅ BTreeMap default for serde_json::Map | ⚠️ sort_keys=True required |
| JSON canonical output | ✅ encoding/json | ⚠️ via host json_stringify (added in cleat-207) | ⚠️ verify componentize-py |
| GC-timing independence | ✅ manual defer | ✅ manual defer | ✅ manual defer |
| RNG via cleat_random | ✅ | ✅ | ✅ |
| cleat_json_parse (2.51) | ✅ host import | ✅ added in cleat-207 | ✅ via WIT bindings |
| cleat_json_stringify (2.52) | ✅ host import | ✅ added in cleat-207 | ✅ via WIT bindings |

✅ = compliant by default or already implemented  
⚠️ = requires explicit use of the recommended pattern (manual or verified)

### 6.7 Cross-Language Replay Guarantee

When a workflow is compiled from two different languages (e.g., Go and Rust) using SDKs that comply with this section, and both implementations make the same sequence of host calls with the same service/operation pairs and the same requests (as JSON values; see below):

1. **Execution**: Both produce the same event history (same events in same order)
2. **Replay**: History from language A can be replayed against WASM from language B
3. **Output**: Both produce bit-identical result JSON

The cleat engine matches replay events by step index, checking `EventType`, `Service`, and `Op` for equality, and then the request (cleat#4424): a call's request, a plugin call's input, a send's request and a fetch's body. A request is compared as the same bytes or **the same JSON value**: key order, insignificant whitespace and the way a number is written (`1`, `1.0`, `1e0`) are not significant, because two SDKs do not serialise one request alike (the Go SDK's struct fields come out in declaration order, the Rust SDK's `serde_json` sorts every level), and a request that differs in any value diverges. Numbers are compared by exact value, so two integers beyond 2^53 are not confused. A request that is not JSON, has anything after its JSON value, or repeats a key in one object (which parser wins is not defined) is compared as bytes. Request bodies are never printed: a divergence names each by its size and a short hash.

**Guarantee scope**: This guarantee applies to workflows that (a) use only the host functions listed in this ABI, (b) avoid language-specific non-deterministic features (raw map iteration, GC-based cleanup, language-native RNG), and (c) produce results serializable through the host's JSON normalization.

#### 2.60 `cleat_wait_for_event`

Block until the workflow's claim on an external event succeeds, or until the total timeout
expires. This owns the claim/register/re-claim loop applications previously hand-wrote --
attempt the claim, suspend on the signal the registration wakes, then attempt it again -- because
a wake is not proof of a claimable event: a publish's INSERT and its `signalAwaiters` call are two
separate steps, so a wake can be spurious. That invariant is a property of this mechanism, and
expressing it in application code exports the internals into every app.

```
(func (import "env" "cleat_wait_for_event")
  (param i32 i32 i32 i32 i32 i32 i32 i32 i64 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `plugin_ptr` | `i32` | Plugin name |
| `plugin_len` | `i32` | Plugin name length |
| `func_ptr` | `i32` | Function name |
| `func_len` | `i32` | Function name length |
| `input_ptr` | `i32` | Input JSON (may be empty) |
| `input_len` | `i32` | Input JSON length |
| `names_ptr` | `i32` | JSON array of signal names to suspend on |
| `names_len` | `i32` | Signal-name array length |
| `timeout_ms` | `i64` | Total budget for the whole wait, in milliseconds. The deadline `now + timeout_ms` saturates at 2^63-1 instead of wrapping negative (cleat#5182). The timeout outcome is NOT recorded as an event, so a history written under the old wrapped read (a timeout of 2^63 or more, which no SDK in the tree can send) would replay against the saturated deadline and diverge. |
| `out_ptr` | `i32` | Output buffer -- receives the claimed event |
| `out_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:** the `cleat_call` layout -- `responseLen` 40-63, `callErrorCode` 8-39,
`errCode` 0-7. A successful claim writes the event and reports its length; **exhausting the
timeout is reported as a failed call**, whose message names the function and the budget, matching
the application loop it replaces rather than adding a distinct packed field.

**The awaited function must be claim-shaped:** its JSON output carries a boolean `found`. `true`
returns the output to the caller; `false` means register and wait. An output with no `found` field
is an **error**, not a not-found -- treating a malformed output as "nothing yet" would spend the
whole budget and then report a timeout for what is a plugin defect.

**Replay** writes the same record sequence the application loop wrote -- `plugin_call`,
`await_signals`, `signal_received`, `plugin_call` -- because every attempt routes through the
fresh/replay dispatcher and every wait through `cleat_await_signals`' own replay arm. No new event
type is introduced.

#### 2.61 `cleat_wait_for_event_resumable`

`cleat_wait_for_event` (section 2.60) with two more parameters and one more outcome. Where `cleat_wait_for_event` waits through an update that arrives inside the wait and handles the update only when the wait returns, this call returns **call-error code 9 with error code 0** ("an update is pending", **not a failure**) at the wake that follows the update inside a slice of the wait, or, for an update already pending when a slice expires (or when the wait starts), at that wake, which may be well after the update arrived. The guest runs its ordinary update dispatch and calls again with the deadline and attempt it was handed, so the wait still ends at the deadline the guest first asked for.

```
(func (import "env" "cleat_wait_for_event_resumable")
  (param i32 i32 i32 i32 i32 i32 i32 i32 i64 i64 i64 i32 i32)
  (result i64))
```

| Param | Type | Description |
|---|---|---|
| `plugin_ptr` .. `names_len` | `i32` x8 | as `cleat_wait_for_event` |
| `timeout_ms` | `i64` | total budget for the whole wait; used only when `deadline_ms` is 0. A deadline whose sum `now + timeout` would pass 2^63-1 saturates there; every deadline that did not overflow is unchanged (cleat#5182). |
| `deadline_ms` | `i64` | 0 on a first call; on a resumed call, the absolute durable deadline the previous outcome returned, used unchanged |
| `start_attempt` | `i64` | the recheck schedule's index to continue from; 0 on a first call, and on a resumed call the `K` the previous outcome returned |
| `out_ptr` | `i32` | Output buffer -- receives the claimed event, or `D,K` on code 9 |
| `out_max_len` | `i32` | Output buffer capacity (1048576) |

**Return packing:** the `cleat_call` layout -- `responseLen` 40-63, `callErrorCode` 8-39, `errCode` 0-7. A claim, a timeout and every failure are reported exactly as `cleat_wait_for_event` reports them.

**The interrupted outcome.** `callErrorCode` 9 with `errCode` 0. The buffer holds `D,K` in decimal text, so the generated adapter parses it without a JSON decoder: `D` is the absolute durable deadline of the wait, which is unchanged however many times it is interrupted, and `K` is the attempt the next call continues from. What the guest's update poll then meets depends on which check answered:

- **After check I (an update inside a slice):** the interrupted slice's await row is left unconsumed, so the poll lands on it and delivers the update, marked as one that interrupted a wait. The resumed call's first await takes the interrupted slice's deadline (the wait carry), so it finishes that slice, and the slice after it is `K+1`.
- **After check F (an update pending before a slice's await is recorded):** no await row was recorded for the slice. The poll is a plain poll at the end of the history and delivers the update from the host's own read, not marked. Nothing is carried. The resumed call claims again at `K`, the attempt whose claim found nothing, and that attempt's slice follows.

**When it is returned** (a call that linked this import only). In both cases an update request is pending, no update is open in this execution, the worker is not stopping and the run is not in a defer segment.

- **Inside a slice (check I):** the claim found nothing, and the await row for the slice is the last visible row of the history, unanswered and unexpired.
- **Before a slice's await is recorded (check F):** the claim found nothing, time is left, and no await row has been recorded for the slice (the call is at the end of the history). This includes the wait's very first claim, when no slice has expired yet, so an update already pending when the wait starts takes it, and so does a slice that has already expired (check I declines an expired await row, so only F can take it).
- A deferred function the host itself runs at the end of a run is not refused by the defer-segment condition, so either check may apply inside it. A wait made inside an update handler is that handler's own and is not interrupted by its own request. A host with no update store never interrupts a wait fresh.

**Replay** of check F decides from the history and never reads the store; check I is replayed when the slice's `await_signals` row is followed by an `update_received` row marked as interrupting a wait; check F when the claim's `plugin_call` row is followed directly by an unmarked `update_received` row. A store that was emptied, or that holds a different request, changes neither. Check F's replay does not need an update store at all, so a host with none (`cleatctl replay`) replays it. **Check I is not replayed on a host with no update store**: `checkIAt` declines, the await row replays alone as a timeout, and the call ends in `replay divergence at step 2: expected plugin_call, got update_received` (MEASURED 2026-12-03, `TestAnInterruptedWaitForEventIsReplayedOnAHostWithNoUpdateStore/I`). That is the behaviour of part 1's check and is not changed here. An operator's audit row does not count as a row. No new event type is introduced.

**A guest that links only `cleat_wait_for_event` is never handed code 9**: the old export runs the same loop without the check. A guest built with an SDK that imports this call needs a worker that registers it (a module that imports what the worker lacks fails to instantiate).
