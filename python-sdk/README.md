# Cleat Python SDK

Python SDK for the [Cleat](https://github.com/cleat-team/cleat) durable execution framework. Write workflows in Python, compile to WASM, and run on the Cleat engine.

```python
from cleat_sdk import HostCalls, cleat_entry

@cleat_entry("my_workflow")
def my_workflow(h: HostCalls, name: str) -> str:
    resp = h.call("greeter", "Greet", {"name": name})
    return resp
```

`@cleat_entry("my_workflow")` names the workflow explicitly, and **the parenthesised form is the preferred one** — `cleat_entry`'s own comment in `cleat_sdk/entry.py` calls the bare `@cleat_entry` *legacy*. The bare form is still accepted: with no argument the decorator falls through to the function's own name, which is the same string this spelling passes. Every example below uses the parenthesised form.

## Installation

Install into a virtual environment. A current Debian or Ubuntu refuses a global
`pip install` (PEP 668, `externally-managed-environment`), and `python3 -m venv`
there needs `sudo apt install python3-venv` first.

```bash
python3 -m venv .venv
. .venv/bin/activate
pip install cleat-sdk componentize-py==0.25.1
```

Pin `componentize-py` exactly. Which standard-library modules a component contains is decided by
`componentize-py` when it builds ([the compatibility tables](#python-standard-library-compatibility)
were measured on 0.25.1 and on no other version), and it is the version CI tests.

Or from source:

```bash
cd python-sdk/
pip install -e .
```

The package ships the WIT and the build script, so with the `cleat` CLI this is
everything `cleat build --target python` needs: no checkout of this repository.
(`cleat-sdk` 0.5.0 on PyPI predates that and ships neither.) For a complete
walk-through from an empty directory to a workflow that has run, see the
[Python quick start](../docs/tutorials/python-quick-start.md).

## Quick start

Define a workflow decorated with `@cleat_entry`. The framework injects a `HostCalls` instance as the first argument; additional arguments are deserialised from JSON input automatically.

```python
from dataclasses import dataclass
from cleat_sdk import HostCalls, cleat_entry

@dataclass
class GreetingRequest:
    name: str
    language: str = "en"

@cleat_entry("hello_workflow")
def hello_workflow(h: HostCalls, request: GreetingRequest) -> str:
    h.log(f"Hello workflow started for {request.name}")
    response = h.call(
        "greeter", "Greet",
        {"name": request.name, "language": request.language}
    )
    h.log(f"Got response: {response}")
    return response
```

The input is a JSON object keyed by the parameter names, so `my_workflow(h, name: str)` from the first snippet is started with `{"input": {"name": "Ada"}}`. A bare string (`{"input": "Ada"}`) is refused with `type: want object, got string`. Return a JSON object (a `dict`), not a bare string. The [Python quick start](../docs/tutorials/python-quick-start.md) runs one end to end.

The decorator generates a WASM export wrapper conforming to the Cleat ABI (`(args_ptr, args_len, out_ptr, max_out_len) -> i64`). On replay, completed calls return cached results instead of re-executing.

## HostCalls overview

The `HostCalls` class binds 51 WASM host function imports, grouped by category below.
The number is derived, not counted by hand -- see "Deriving the surface" at the end
of this file, because it was 36 here for long enough to be copied into three more
places.

### Workflow Identity
- `current_workflow_id() -> str` -- the current workflow's unique ID
- `current_run_id() -> str` -- the current run's unique ID

### Time & Random
- `now() -> int` -- wall-clock time in ms since epoch. **This is the replayable clock**: the same value on replay. Python's own monotonic clock is not (see below)
- `random() -> int` -- deterministic random value (same on replay)
- `version() -> int` -- workflow definition version
- `min_version() -> int` -- minimum supported version

### Durable Execution
- `call(service, operation, request, timeout_ms=None) -> str` -- recorded API call
- `call_typed(service, operation, request, result_type) -> T` -- typed variant with automatic JSON deserialisation
- `call_with_retry(service, operation, request, retry) -> str` -- server-side retry, `retry` is a `RetryPolicy`
- `call_with_heartbeat(service, operation, request, heartbeat_interval_ms) -> str` -- long-running call that reports liveness
- `sleep(timeout_seconds) -> bool` -- suspend for a duration **in seconds** (survives restarts); `sleep_ms(timeout_ms)` is the milliseconds form
- `log(message) -> None` -- emit a log message
- `fetch(url, method="GET", headers=None, body="") -> (body, status)` -- durable HTTP fetch via host
- `send(service, operation, request) -> None` -- fire-and-forget (no response)
- `schedule_invoke(service, operation, request, delay_ms) -> None` -- delayed one-shot invocation

### Signals & Events
- `await_signals(signal_names, timeout_seconds) -> SignalResult` -- wait for external signals; `0` or less does not wait (a signal already waiting is returned, otherwise `timed_out` at once), `None` waits without a limit, and `await_signals_ms` is the milliseconds form (`None` or `INFINITE_TIMEOUT_MS` for no limit)
- `poll_signal(name) -> (payload, found)` -- non-blocking signal check
- `poll_cancellation() -> (cancelled, reason)` -- check for cancellation
- `wait_for_event(plugin, function, input_json, signal_names, timeout_seconds) -> str` -- wait for an event a plugin claims (ABI.md 2.60/2.61); an update that arrives during the wait is handled at the wake that follows it, and the wait still ends at its original deadline (cleat#4539). There is **no unlimited form** and no timeout above 100 years: `None` is refused with a `ValueError` because the host packs the wait's absolute deadline to resume it, and a deadline that large wraps negative — so the resumed wait would end at once, and a negative deadline traps at the `u64` boundary. `wait_for_event_ms` is the milliseconds form

### Child Workflows
- `child_workflow(name, input) -> str` -- start child workflow, returns run ID
- `await_child(run_id) -> str` -- await a single child, returns result JSON
- `await_all_children(run_ids) -> list[ChildResult]` -- await multiple children concurrently

### State
- `set_query_state(key, value) -> None` -- set queryable state key-value pair ([find a run by it](../docs/how-to/find-a-run.md))

### Promises
- `create_promise(name, ttl_ms=None) -> str` -- create a durable promise, returns promise ID (raises `SuspendSentinel`/`CleatCallError`; see "A failed call raises")
- `await_promise(promise_id, timeout_seconds) -> PromiseResult` -- await a promise with timeout; `await_promise_ms` is the milliseconds form
- `resolve_promise(promise_id, value) -> None` -- resolve a promise from within the workflow
- `reject_promise(promise_id, error) -> None` -- reject a promise from within the workflow

### Update Handlers
- `register_update_handler(name, handler, validator=None) -> None` -- register update handler (bi-directional RPC). The handler returns a `JsonText` (`json_text(value)` encodes a value once, `raw_json(text)` checks JSON text you already have) or `None` for no result; see *Update handler pattern* below

There is no `register_query_handler`: it was removed 2026-08-09 because
nothing ever routed an external query to a registered handler -- it worked
only inside this SDK's own test harness. The WIT function behind it was removed in cleat#4108. Use `set_query_state` to publish
state that any caller can read via `GET /api/workflows/:id/query?key=X`.

### Lifecycle
- `defer(description) -> str` -- register cleanup to run on exit, returns defer ID
- `continue_as_new(input) -> None` -- start a fresh run with new input
- `run_detached(name, input_json) -> None` -- start a workflow that outlives this one

### Plugin Calls
- `plugin_call(plugin_name, function_name, input) -> str` -- call a host plugin function

### `h.log` vs print/stdout

`log()` writes to the **workflow event history** -- it is deterministic, recorded, and replayed. Messages appear in the workflow's event log and are visible through the Cleat monitoring UI, even when replaying from history.

`print()` / `stdout` writes to the **host console** -- it is non-deterministic and **not** replayed. During replay, `print()` output will only appear if the workflow code actually executes (e.g., cached results skip execution entirely).

```python
@cleat_entry("my_workflow")
def my_workflow(h: HostCalls, name: str) -> str:
    # WRONG: stdout output is not deterministic, not visible in replay
    print(f"Processing {name}")

    # CORRECT: goes to the worker's logger, tagged with the workflow id, and
    # suppressed on replay so a resumed run does not re-emit it.
    # NOT recorded in event history -- see cleat#1308.
    h.log(f"Processing {name}")

    result = h.call("service", "Op", {"name": name})

    # WRONG: stdout is not replayed
    print(f"Result: {result}")

    # CORRECT: log is replayed deterministically
    h.log(f"Result: {result}")
    return result
```

**When to use each:**

| Use Case | Method | Reason |
|----------|--------|--------|
| Workflow-visible logging | `log()` | Survives replay, recorded in history |
| Debugging during development | `print()` | Immediate stdout output, no host call overhead |
| Structured observability | `log_kv()` | Key-value logging, recorded in history |
| External logging pipeline | `plugin_call("logger", "send", ...)` | Forward events to an external system |

Use `log` for messages that should appear in the workflow event history. Use `print` sparingly for development-time debugging only.

## Examples

The `examples/` directory contains ready-to-run workflows:

| File | Description |
|------|-------------|
| `hello_workflow.py` | Simple call-and-return workflow (see Quick start) |
| `child_workflow.py` | Parent workflow that starts and awaits a child |
| `saga_workflow.py` | Saga pattern with compensating transactions |
| `update_handler_workflow.py` | Workflow with an "approve" update handler and validator |

## Synchronous Execution Model

**All Cleat Python workflows are SYNCHRONOUS.** The `async`/`await` pattern is NOT supported. Workflows execute as plain Python functions that may be suspended and resumed by the host runtime through the `SuspendSentinel` exception mechanism.

```python
# CORRECT: synchronous code
@cleat_entry("my_workflow")
def my_workflow(h: HostCalls, name: str) -> str:
    h.log(f"Processing {name}")
    result = h.call("service", "Op", {"name": name})
    return result

# WRONG: async is not supported
# @cleat_entry("my_workflow")
# async def my_workflow(h: HostCalls, name: str) -> str:  ...  # won't work
```

When a workflow calls `sleep()` or `await_signals()` on a fresh execution, the host suspends the workflow. On replay, the same calls return cached results without suspending. The user code never sees the suspend/resume cycle -- it is handled by the `@cleat_entry` wrapper.

### Converting async Python to synchronous WASM code

When porting async Python code to Cleat, every `async def` / `await` pattern must be replaced with synchronous equivalents.

**Before (async -- will not compile to WASM):**
```python
import asyncio
import aiohttp

async def fetch_data(url: str) -> dict:
    async with aiohttp.ClientSession() as session:
        async with session.get(url) as resp:
            return await resp.json()

async def process_order(order_id: str) -> dict:
    data = await fetch_data(f"https://api.example.com/orders/{order_id}")
    await asyncio.sleep(5)
    return {"order_id": order_id, "data": data}
```

**After (Cleat synchronous -- compiles to WASM):**
```python
from cleat_sdk import HostCalls, cleat_entry
import json

def fetch_data(h: HostCalls, url: str) -> dict:
    response, status = h.fetch(url, "GET")
    return json.loads(response)

@cleat_entry("process_order")
def process_order(h: HostCalls, order_id: str) -> dict:
    data = fetch_data(h, f"https://api.example.com/orders/{order_id}")
    h.sleep(5)              # instead of asyncio.sleep(5)
    return {"order_id": order_id, "data": data}
```

**Key conversion rules:**

| Async pattern | Cleat synchronous replacement |
|---------------|-------------------------------|
| `async def fn()` | `def fn()` |
| `await call()` | `call()` (synchronous) |
| `asyncio.sleep(n)` | `h.sleep(n)` |
| `aiohttp.ClientSession()` | `h.fetch()` or `h.call()` |
| `asyncio.gather(*tasks)` | `h.await_all_children(run_ids)` or sequential calls |
| `asyncio.wait_for(coro, timeout)` | `h.await_signals(names, timeout_seconds)` or `h.await_promise(id, timeout_seconds)` |
| `async for` (stream) | `h.plugin_call_streaming()` (iterator-based) |
| `async with` (context manager) | Regular `with` statement |

All Cleat workflows are synchronous. The host handles suspension and resumption transparently through the `SuspendSentinel` mechanism.

## Python Standard Library Compatibility

**The rule: import every standard-library module you use at the top level of the workflow module.**

What decides whether a standard-library module is there is not which module it is but **when it is first imported**. `componentize-py` keeps only the standard-library modules that were imported while your component was being built; a module first imported inside a function, at run time, is not in the component and raises `ModuleNotFoundError` **in production, not at build time**. This is a documented limit of componentize-py ("the application can only import dependencies during build time, which means any imports used at runtime must be resolved at the top level of the application module"), and Cleat's build adds no trimming of its own.

```python
# Fails when the workflow runs: ModuleNotFoundError: No module named 'csv'
def my_workflow(h, request):
    import csv
    ...

# Works: csv was imported when the component was built
import csv

def my_workflow(h, request):
    ...
```

Measured 2026-11-22 (cleat#4266) with componentize-py 0.25.1, whose guest is CPython 3.14.0 for wasi, in a minimal workflow that imports only `json`, `dataclasses` and `cleat_sdk`. Of the 297 names in the guest's `sys.stdlib_module_names`, **130 import at run time without being imported first, 167 do not, 119 of those 167 work once imported at the top level, and 42 are not in the component at all.** (Six names were not tried at build time: `antigravity`, `idlelib`, `this`, `tkinter`, `turtle`, `turtledemo`.) Versions of componentize-py other than 0.25.1 were not measured.

### Present without a top-level import

**Since cleat#4266 the SDK preloads a few modules, so the counts above are one step out of date:** `heapq` and `_strptime` were in the "need a top-level import" group when this was measured and are now present in every component (and so are the five codec modules under `encodings`, see the call table below). The totals were **not re-measured** after that change; by arithmetic they would read 132 present, 165 not, 118 recoverable, 42 unavailable, which is a derivation and not a measurement.


These import at run time even when your workflow never imported them: 130 names, of which the 72 public ones are below (the other 58 are underscore-prefixed implementation modules such as `_io` and `_collections`). A module can be here and still lazily import another module when you call it: see the call table below.

`abc`, `annotationlib`, `array`, `ast`, `atexit`, `base64`, `binascii`, `bisect`, `builtins`, `cmath`, `codecs`, `collections`, `compression`, `contextlib`, `copy`, `copyreg`, `dataclasses`, `datetime`, `dis`, `email`, `encodings`, `enum`, `errno`, `faulthandler`, `fnmatch`, `functools`, `gc`, `genericpath`, `hashlib`, `http`, `importlib`, `inspect`, `io`, `ipaddress`, `itertools`, `json`, `keyword`, `linecache`, `marshal`, `math`, `ntpath`, `opcode`, `operator`, `os`, `posix`, `posixpath`, `pyexpat`, `quopri`, `random`, `re`, `reprlib`, `select`, `shutil`, `site`, `socket`, `stat`, `string`, `struct`, `sys`, `tempfile`, `time`, `token`, `tokenize`, `types`, `typing`, `unicodedata`, `urllib`, `uuid`, `warnings`, `weakref`, `zipimport`, `zlib`.

This is whatever the SDK and the interpreter themselves import, so it can change between SDK versions: re-derive it (below), and import what you use at the top level whether or not it is listed.

### Available once imported at the top level

The other 119 standard-library modules: everything that is in neither the list above nor the "Not in the component at all" list below, leaving out the six names that were not tried (`antigravity`, `idlelib`, `this`, `tkinter`, `turtle`, `turtledemo`). Among the ones people reach for, **`decimal`, `fractions`, `statistics`, `csv`, `difflib`, `textwrap`, `pprint`, `argparse`, `pathlib`, `logging`, `traceback`, `queue`, `glob`, `secrets`, `hmac`, `shlex`, `html`, `calendar`, `tomllib`, `gzip`, `zipfile`, `numbers`, `pickle` and `sqlite3`** all fail with `ModuleNotFoundError` if first imported inside a function, and import if imported at the top level. For `decimal`, `fractions`, `statistics`, `csv`, `difflib`, `textwrap`, `pprint`, `logging`, `traceback`, `queue`, `calendar`, `shlex`, `html`, `secrets`, `tomllib`, `gzip` and `hmac`, a basic call was also run and worked. "Imports" is all that was measured for the rest.

### A call that imports a helper the first time it runs

Some calls import another module the first time they run. For these, **the SDK does it for you** (cleat#4266): `cleat_sdk` imports the modules below when it is imported, and every workflow imports it, so they are in every component and you need no import of your own.

| call | the module the SDK carries |
|---|---|
| `datetime.strptime()`, `time.strptime()` | `_strptime` |
| `Counter.most_common()` | `heapq` |
| `.encode()` / `.decode()` with `"cp1252"` | `encodings.cp1252` |
| `… "shift_jis"` | `encodings.shift_jis` |
| `… "iso-8859-15"` | `encodings.iso8859_15` |
| `… "utf-8-sig"` | `encodings.utf_8_sig` |
| `… "idna"` | `encodings.idna` and `encodings.punycode` |

This is a short list of calls that were measured to fail and to be fixed by exactly that import, not a preload of the standard library. It costs about **0.4 to 0.5 MiB** of component size (2.5 to 3 percent; measured, warm builds). `utf-8`, `ascii`, `latin-1`, `utf-16` and `utf-32` need nothing. **Other codecs and other calls that import a helper on first use were not measured and are probably the same:** for those, import the helper at the top level of your workflow module, which is the rule above. The source of the list is `cleat_sdk/_stdlib_preload.py`.

### Not in the component at all

These fail with `ModuleNotFoundError` even when imported at the top level (42 names; they are native or operating-system-only modules that the interpreter build does not contain):

`_bz2`, `_ctypes`, `_curses`, `_curses_panel`, `_dbm`, `_gdbm`, `_hashlib`, `_interpchannels`, `_interpqueues`, `_interpreters`, `_lzma`, `_multiprocessing`, `_overlapped`, `_posixshmem`, `_posixsubprocess`, `_remote_debugging`, `_scproxy`, `_ssl`, `_tkinter`, `_uuid`, `_winapi`, `_wmi`, `_zstd`, `bz2`, `ctypes`, `curses`, `fcntl`, `grp`, `lzma`, `mmap`, `msvcrt`, `nt`, `pty`, `pwd`, `readline`, `resource`, `ssl`, `syslog`, `termios`, `tty`, `winreg`, `winsound`.

Two more things are missing from modules that otherwise import: **`hashlib.pbkdf2_hmac` and `hashlib.scrypt`** do not exist (`_hashlib`, the OpenSSL binding, is in the list above; `md5`, `sha1`, `sha2`, `sha3` and `blake2` work), and **`zoneinfo` has no time-zone database**: with every standard-library module imported, `ZoneInfo("UTC")` and `ZoneInfo("Europe/Paris")` both raise `ZoneInfoNotFoundError`.

### Limited availability

These modules are partially available with documented restrictions:

| Module | Status | Restrictions |
|--------|--------|--------------|
| `os` | ⚠️ Limited | `os.environ.get()`, `os.name` work. No file I/O (`os.open`, `os.listdir`), no `os.fork`, no `os.pipe` |
| `sys` | ⚠️ Limited | `sys.version`, `sys.platform`, `sys.getsizeof()` work. No `sys.stdin`, `sys.stdout`, `sys.stderr` access |
| `re` | ⚠️ Limited | Basic matching works. Backreferences and lookahead/lookbehind may fail in some builds |
| `pathlib` | ⚠️ Limited | Path manipulation works **once `pathlib` is imported at the top level** (it is not in the component otherwise, see the rule above). No real filesystem I/O (`read_text`, `write_text`, etc.) |
| `random` | ⚠️ Limited | Basic PRNG works. Use `h.random()` for deterministic workflow randomness instead |
| `json` | ✅ Fully available, see above | |
| `time` | ⚠️ Limited | `time.time()` works. `time.sleep()` runs and really sleeps (measured: a 0.5 s sleep took 524 ms), blocks its execution for its whole duration and is **not interrupted by the instance timeout** (cleat#4403); `cleat vet` refuses it, **also through an alias** (`from time import sleep`, `import time as t`; PY004), use `h.sleep()`. **`time.monotonic()`, `monotonic_ns()`, `perf_counter()` and `perf_counter_ns()` read the host's real clock, which replay does not reproduce, and `time.process_time()` and `process_time_ns()` differ between runs too (measured: -2.0412 and -2.0397 s, negative on both)** (measured: two runs of one workflow id read 0.5029 and 0.5021 s for the same `time.sleep(0.5)`); `cleat vet` and `cleat build` refuse them (PY016); use `h.now()` and subtract two readings |

### Imports, but `cleat vet` refuses it in workflow code

These **do import** (measured); it is `cleat vet` that rejects them, because they make a workflow non-deterministic or produce effects that cannot be replayed:

| Module | Refused as | Reason (from `cleat vet`) |
|---|---|---|
| `threading`, `asyncio`, `multiprocessing` | PY008 | Cleat workflows are single-threaded; use child workflows for parallelism |
| `select.select`, a blocking `queue.Queue.get` | PY017 (warning) | A workflow is single-threaded, so these can only wait. `select.select` blocks in the host for its whole timeout, holds a `--concurrency` slot and one OS thread, and **the instance timeout does not interrupt it**; `Queue.get` busy-loops (a CPU core for the whole wait) until the timeout or the instance timeout ends it (measured, cleat#4403). Use `h.sleep()`; `get_nowait()` and `get(block=False)` are fine |
| `socket` | PY009 | raw sockets produce non-replayable network side effects |
| `urllib`, `http.client`, `requests` | PY003 | direct HTTP calls produce non-replayable network effects; use host calls (below) |
| `subprocess`, most of `os` | PY007 | subprocesses and OS operations cannot be replayed |

`select`, `selectors`, `signal`, `xml`, `xmlrpc` and `concurrent.futures` also **import** (at the top level) and `cleat vet` does not refuse them; whether they do anything useful inside a component was not tested. This section used to say they "fail at import time". A submodule needs its own top-level import: with only `import xml` present, `xml.etree.ElementTree` raised `ModuleNotFoundError`, and `import xml.etree.ElementTree` fixed it.

### Re-deriving all of this

The numbers above are one build's. To re-measure, build a workflow that imports each name in `sys.stdlib_module_names` inside its entry function, record the exception for each, then build it again with the same imports at module level (`importlib.import_module` over the list is enough) and compare. The probe used for the figures here is on cleat#4266.

### Making HTTP requests

Replace standard Python HTTP libraries with host-provided durable calls:

```python
# INSTEAD OF: import requests; requests.get(url)
# USE:
response = h.fetch(url, "GET", {}, None)

# INSTEAD OF: import urllib.request; urllib.request.urlopen(url)
# USE:
response = h.call("http", "fetch", {"url": url, "method": "GET"})
```

The host calls are recorded in the workflow history and replayed deterministically, which standard HTTP libraries cannot provide.

### No direct database access from WASM

WASM workflows **cannot make direct database connections**. Modules like `sqlite3`, `psycopg2`, `pymongo`, or any library that opens sockets or file descriptors will fail at import time or runtime in the WASM environment.

A workflow does not query your database itself. Data crosses the workflow boundary in one of these ways.

**1. Call your own backend, through a service the operator registers.** This is how a workflow
reaches the service that owns your data. The workflow names a service and an operation:

```python
import json

# INSTEAD OF: import psycopg2; cur.execute("SELECT ... FROM orders WHERE id = %s", (order_id,))
# USE:
order = json.loads(h.call("orders", "get_order", {"id": order_id}))
```

and the worker maps the service to a base URL:

```
cleat-worker --service-endpoints orders=http://orders.internal:8000
```

The worker POSTs the request as JSON to `http://orders.internal:8000/call/orders/get_order`. The
body of a `200` response is what `h.call` returns. **A success reply whose body is over 1 MiB (or a
`--services-file` entry's `max_response_bytes`) is refused, not cut**, so keep replies small or page them;
an error-status body is still cut at the cap. Any other status makes `h.call` raise a
`CleatCallError` in the workflow. `h.call` makes one attempt. To retry, use
`h.call_with_retry(service, operation, request, RetryPolicy(...))`, which retries 408, 429 and 5xx
and stops at any other 4xx, or at a structured error body that says it is not retryable. The call is recorded in the
event history, so a replay returns the recorded response without calling the service again.
Registering a service needs only the flag: no plugin, no worker rebuild. A malformed entry stops
the worker at startup. Without an entry, the call fails permanently with
`service orders.get_order not configured: no endpoint registered. Register one with --service-endpoints orders=https://your-service, or implement it as a plugin`.

The operator can declare the service in a `--services-file` entry instead, which may also say which
operations are callable and which tenants may call it
([schema](../docs/reference/worker-config.md#--services-file),
[grants](../docs/operations/egress-policy.md#per-tenant-service-grants)). `h.call` is the same either way.
A call the declaration refuses, such as one from a tenant not granted a `"grants": "required"` service
(`tenant is not granted service "orders"`), raises `CleatCallError` before any request is sent, and
`h.call_with_retry` does not retry it.

A `--service-endpoints` entry may be on a private address. The worker lets that one host through on
loopback, RFC1918, carrier-grade NAT and IPv6 unique-local addresses. A `--services-file` entry is narrow
by default: it reaches loopback only with `loopback: true` and private space only with `private: true`,
and the refusal names the missing field. The tenant's egress allowlist
is not consulted, because the operator chose the host, not the workflow. If the worker sets
`--egress-allowlist`, the host must be on it. Link-local addresses, including cloud instance
metadata at `169.254.169.254`, stay refused. See
[A registered service on a private address](../docs/operations/egress-policy.md#a-registered-service-on-a-private-address).

**2. The app passes data in:** the start input, signals and updates.

- **Start input.** Parameters after `h` are read from the start request,
  `POST /api/workflows/<name>/start` with `{"input": {...}}` keyed by parameter name (see *Quick start* above).
- **Signals.** `sig = h.await_signals(["address_changed"], 3600)` waits for one, and
  `sig.timed_out` is set if none came. `h.poll_signal(name)` checks without waiting. The app
  sends one with `POST /api/workflows/<id>/signal`. `payload` is a **string**, so JSON-encode
  structured data into it:

  ```bash
  curl -X POST http://localhost:8080/api/workflows/<id>/signal \
      -H "Content-Type: application/json" \
      -d '{"signal_name": "address_changed", "payload": "{\"line1\": \"1 Main St\"}"}'
  ```

  and the workflow reads it with `json.loads(sig.payload)`. An object in `payload` is refused with `400`.
- **Updates are the request/reply path.** A handler registered with
  `h.register_update_handler("lookup", handler)` runs when the app posts
  `POST /api/workflows/<id>/update/lookup`. The app gets `202` and a `promise_id`. The handler's
  return value settles that promise, which `GET /api/workflows/<id>/promises` lists, with its
  `status` and `result`. See *Update handler pattern* below and
  [the SDK reference](../docs/reference/sdk-api.md).

**3. The workflow publishes data out:** published state and its result.
`h.set_query_state("order_id", str(order_id))` (the value must be a string) lets the app find the run with
`GET /api/workflows?state.order_id=<value>` ([Find a run by a value it published](../docs/how-to/find-a-run.md)).
The value is published when the run's current segment ends (a sleep, a signal wait, a retry,
finishing or failing), not at the call, so a run in the middle of a long segment is found by
what it published before. When the run finishes, its return value is the `result` field of
`GET /api/workflows/<id>`.

On a PostgreSQL deployment that runs with `--encrypt-sensitive-payloads`, the database holds this state sealed, so the worker answers the `state.<key>=<value>` filter itself over the tenant's most recent runs (`--query-state-search-window`, default 5,000): a [window, not a full search](../docs/how-to/find-a-run.md#a-deployment-that-seals-payloads-is-searched-in-the-worker-over-a-window) ([cleat#3775](https://github.com/cleat-team/cleat/issues/3775)). A window of `0` makes the filter a `422`.

**4. Plugins that hold data.** The stock worker's `blobstore` plugin stores bytes under a key. By
default it keeps them in cleat's own database:

```python
from cleat_sdk import Plugins

p = Plugins(h)
p.blobstore_put(f"orders/{order_id}/label.pdf", label_bytes, content_type="application/pdf")
blob = p.blobstore_get(f"orders/{order_id}/label.pdf")   # blob.data is base64
```

For small JSON state across runs, use `kvstore`; for an ordered JSON log, use
`eventstore`. See [Durable storage from a workflow](../docs/how-to/use-plugins.md#durable-storage-from-a-workflow).
(READ: `plugins/kvstore/host_functions.go:67`; `plugins/eventstore/host_functions.go:68`.)

See [How to use plugins from workflows](../docs/how-to/use-plugins.md). The `llm` wrappers
work once a provider is configured for the `llm` plugin. The `pgvector_*` wrappers work against a
PostgreSQL database that has the `vector` extension (`cleat-worker` links the plugin since
cleat#3890; without the extension its calls refuse naming it). `h.plugin_call(name, function, input)`
is the untyped form. There is no SQL plugin.

**5. `h.fetch` for public endpoints only.** `body, status = h.fetch("https://api.example.com/orders/123")`
goes through the built-in `http.fetch` service. The `--enable-workflow-fetch` flag governs the raw
`cleat_fetch` import, not this. The worker refuses loopback, link-local and private addresses for
it whatever any allowlist says, and a tenant reaches nothing until its own allowlist names the host
(`cleatctl egress-allow add <tenant-uuid> api.example.com`). **Your own backend on a private
address is refused through `h.fetch`, by design.** Register it as a service (1) instead. See
[Controlling what workflows and plugins can reach](../docs/operations/egress-policy.md).

`h.call`, the plugin calls and `h.fetch` are recorded in the event history and return their
recorded results on replay, which a direct database connection cannot do. Published state is
not an event: it is the value the run held at its last segment boundary.

## Unit Differences (Cleat vs. Other Frameworks)

The Python SDK's timeouts are in **seconds**, the same as Temporal's and DBOS's Python APIs. Each call that takes a timeout has a `_ms` variant (`sleep_ms`, `await_signals_ms`, `await_promise_ms`, `wait_for_event_ms`) for the millisecond form, and the WASM host ABI underneath uses `i64` milliseconds throughout. The two are easy to mix up, and the cost is not a failure: `h.sleep(5000)` is a legal call that suspends the workflow for about 83 minutes.

| Framework | Sleep Unit | Example |
|-----------|-----------|---------|
| **Cleat (Python)** | seconds; `sleep_ms` takes milliseconds | `h.sleep(5)` or `h.sleep_ms(5000)` |
| **Temporal** | Go: `time.Duration`, Java: `Duration`, Python: `timedelta` / seconds | `sleep(Duration.ofSeconds(5))` |
| **DBOS** | seconds | `DBOS.sleepSeconds(5)` |
| **Restate** | `Duration` / milliseconds (SDK-dependent) | `Duration.ofSeconds(5)` |

`h.call(..., timeout_ms=...)` and the `CleatTestHarness`'s `advance_time(ms)` are milliseconds, because they are named that way: read the parameter name.

**`CleatTestHarness` follows the same units** (cleat#3820). Its `sleep`, `await_signals` and `await_promise` take seconds and have `_ms` forms, as `HostCalls` does, so a test written against it behaves like the same call on a worker. Before cleat#3820 the harness took milliseconds in those three, so `h.sleep(5)` advanced its clock by 5 ms; a test written for that must change its numbers (see the upgrade note in the CHANGELOG).

Conversion examples when porting from other frameworks:

```python
# Temporal (Python): workflow.sleep(timedelta(seconds=5))
# Cleat:
h.sleep(5)

# DBOS: DBOS.sleepSeconds(5)
# Cleat:
h.sleep(5)

# Restate (Java): Duration.ofSeconds(5)
# Cleat:
h.sleep(5)
```

## Virtual Objects (Entity Workflows)

The Virtual Object pattern models long-lived stateful entities that process signals over time. Use `set_scope`/`get_scope`/`clear_scope` on `HostCalls` to scope all state operations to a specific entity instance.

### Complete entity workflow example

```python
from cleat_sdk import HostCalls, cleat_entry

@cleat_entry("counter_entity")
def counter_entity(h: HostCalls, instance_key: str) -> str:
    # Scope all state operations to this entity instance
    h.set_scope("counter", instance_key)

    # State is an ordinary local. Replay re-runs this code against the recorded
    # history, so the value is rebuilt, not stored: there is no state API to call.
    count = 0

    h.log(f"Counter {instance_key} starting at {count}")

    # Process signals in a loop (long-lived entity)
    while True:
        # Wait for the next signal
        result = h.await_signals(["increment", "reset", "get", "stop"], None)  # None: wait without a limit

        if result.timed_out:
            continue

        name = result.name
        payload = result.payload

        if name == "increment":
            count += 1
            h.log(f"Counter {instance_key} incremented to {count}")

        elif name == "reset":
            count = 0
            h.log(f"Counter {instance_key} reset to 0")

        elif name == "get":
            # Return current value via query state
            h.set_query_state("value", str(count))

        elif name == "stop":
            h.log(f"Counter {instance_key} stopping at {count}")
            return f'{{"final_count": {count}}}'

    return f'{{"count": {count}}}'
```

This pattern:
- Uses `set_scope("counter", instance_key)` to isolate state per instance
- Loops on `await_signals` to stay alive across signals
- Cleans up with `clear_scope()` when switching instances or at the end
- Uses `continue_as_new()` periodically to compact history

## Signals vs Update Handlers

Cleat provides two patterns for external interaction with running workflows:

### Signal patterns (fire-and-forget)

Signals are one-way messages delivered to a workflow. The workflow polls or awaits them.

**Fire-and-forget signal** (`signal_workflow`):
```python
# From another workflow:
h.signal_workflow(target_run_id, "increment", '{"delta": 1}')
```

**Request-response with two signals.** `send_signal_and_wait` and `reply_to_signal` were
removed on 2026-09-06 (the WIT world has no interface for them, so they raise), and the
replacement is two ordinary signals, one in each direction:
```python
# Sender workflow:
h.signal_workflow(target_run_id, "approve_request",
                  f'{{"id": "req-42", "reply_to": "{h.current_run_id()}"}}')
reply = h.await_signals(["approve_reply"], 30)   # seconds; reply.timed_out if none came

# Receiver workflow:
request = h.await_signals(["approve_request"], None)  # None waits without a limit; 0 would time out at once
# ... decode request.payload, read its "reply_to" run id, decide ...
h.signal_workflow(reply_to_run_id, "approve_reply", '{"approved": true}')
```

**Non-blocking signal poll** (`poll_signal`):
```python
payload, found = h.poll_signal("update")
if found:
    h.log(f"Received signal: {payload}")
```

### Update handler pattern (bi-directional RPC)

An external client sends an update and gets a promise id back at once; it reads the handler's return value from that promise once the run reaches its next dispatch point (see [Call an update from your app](../docs/how-to/call-an-update.md)):

```python
@cleat_entry("approval_workflow")
def approval_workflow(h: HostCalls, input: str) -> str:
    # Register an "approve" update handler with validation
    def approve_handler(payload: str) -> JsonText:
        # Process the update
        h.set_query_state("approved", payload)
        return json_text({"status": "approved"})

    def approve_validator(payload: str) -> bool:
        data = json.loads(payload)
        return data.get("amount", 0) > 0

    h.register_update_handler("approve", approve_handler, approve_validator)

    # Workflow continues...
    result = h.await_signals(["done"], 60)
    return '{"status": "completed"}'
```

### When to use each

| Pattern | Method | Use Case |
|---------|--------|----------|
| Fire-and-forget signal | `signal_workflow` | Notifications, events without response needed |
| Request-response (two signals) | `signal_workflow` + `await_signals`, once each way | Cross-workflow RPC with a response |
| Non-blocking poll | `poll_signal` | Periodic checks without suspending |
| Update handler | `register_update_handler` | External client RPC with validation |

**Key differences:**
- Signals are recorded in event history and survive replay; update handlers are registered up front and run at the workflow's next dispatch point (`sleep`, `await_signals`, `await_child`, `await_promise`, `wait_for_event`/`wait_for_event_ms`, or `dispatch_updates()`)
- Update handlers support validators that run before the handler
- Signals support non-blocking polling (`poll_signal`); update handlers are always registered upfront
- Use signals for cross-workflow communication; use update handlers for external client interactions

## Per-call timeout limitations

Per-call timeouts are **under development** and not yet enforced on the host side during WASM execution. The `call_with_retry` host import does not accept a timeout parameter.

**Workaround:** Use `sleep` + polling for timeout-aware patterns:

```python
def call_with_timeout(
    h: HostCalls, service: str, op: str, request: Any, timeout_ms: int
) -> str:
    """Call a service with a client-side timeout using polling."""
    deadline = h.now() + timeout_ms
    last_error = None

    while h.now() < deadline:
        try:
            return h.call(service, op, request)
        except RuntimeError as e:
            last_error = e
            h.sleep(1)  # poll interval, in seconds

    raise RuntimeError(f"Call timed out after {timeout_ms}ms: {last_error}")
```

Host-side timeout enforcement is on the roadmap.

## all_handlers_finished absence

Cleat does **not** have an `all_handlers_finished` equivalent (found in Temporal for update/signal handler tracking). There is no built-in mechanism to wait until all in-flight update handlers have completed.

**Alternative patterns:**

1. **Manual handler counting** -- Count in-flight handlers in a local the handlers close over:

```python
@cleat_entry("tracked_workflow")
def tracked_workflow(h: HostCalls, input: str) -> str:
    pending_handlers = 0

    def handler(payload: str) -> JsonText:
        nonlocal pending_handlers
        pending_handlers += 1
        try:
            return raw_json(h.call("service", "Op", payload))
        finally:
            pending_handlers -= 1

    h.register_update_handler("process", handler)
    # ... workflow continues; check `pending_handlers == 0` before returning ...
```

2. **Durable promises** -- External callers signal completion via promises:

```python
@cleat_entry("promise_tracked_workflow")
def promise_tracked_workflow(h: HostCalls, input: str) -> str:
    promise_id = h.create_promise("all_handlers_done")

    def handler(payload: str) -> JsonText:
        result = h.call("service", "Op", payload)
        # Signal done via the promise
        h.resolve_promise(promise_id, "done")
        return raw_json(result)

    h.register_update_handler("process", handler)

    # Wait for the promise instead of all_handlers_finished
    result = h.await_promise(promise_id, 30)
    return result.result
```

For coordinating multiple concurrent operations, use `await_all_children` with child workflows or `await_signals` with a quorum pattern instead.

## Multi-export WASM modules (Python)

A single Python file can export multiple workflow entry points using `@cleat_entry`:

```python
from cleat_sdk import HostCalls, cleat_entry

@cleat_entry("place_order")
def place_order(h: HostCalls, input: str) -> str:
    return h.call("orders", "Place", input)

@cleat_entry("cancel_order")
def cancel_order(h: HostCalls, input: str) -> str:
    return h.call("orders", "Cancel", input)

@cleat_entry("get_order_status")
def get_order_status(h: HostCalls, input: str) -> str:
    return h.call("orders", "Status", input)
```

When compiled to WASM, `componentize-py` generates a named export for each decorated function. The host dispatches invocations by matching the called workflow name to the export name. Each export wrapper handles ABI marshalling, suspend/resume, and error serialization independently.

## WASM Compilation Pipeline

Compile Python workflows to WASM using `componentize-py` from the [Bytecode Alliance](https://github.com/bytecodealliance/componentize-py), which translates Python bytecode into a WASM component conforming to the Cleat WIT world.

### Prerequisites

Python 3.10 or newer, in a virtual environment, with both packages installed
([Installation](#installation)):

```bash
pip install cleat-sdk componentize-py==0.25.1
componentize-py --version   # componentize-py 0.25.1
```

If `componentize-py` is `command not found`, the environment is not active, or
its `bin/` directory is not on `PATH`.

### Compilation Command

Use the Cleat CLI. It resolves paths, runs the determinism check, derives the
entry point's input schema, and stamps `cleat.metadata`, none of which a bare
`componentize-py` invocation does:

```bash
mkdir -p out
cleat build --target python -o out ./workflow.py
```

`cleat build` runs the `python3` on `PATH` and finds the build script and the WIT
inside the installed `cleat-sdk`; inside a checkout of this repository it uses
`python-sdk/` instead. Flags go before the path.

The artifact basename comes from the `@cleat_entry` registry name. Use `-o DIR`
to set the directory or `--output FILE` to set the exact WASM path. The schema
sidecar uses that path with `.schema.json` appended.

For a package entry such as `src/cleat_first/wf/hello.py`, pass the import root
and dotted module: `cleat build --target python --path src cleat_first.wf.hello`.
The Python script and stamp command take `--path src --entry cleat_first.wf.hello:wf`.
For direct `build_wasm.py` calls, the default basename uses the function name
when schema emission fails or is skipped with `--no-schema` or
`CLEAT_BUILD_SKIP_SCHEMA=1`.

A file with more than one `@cleat_entry` takes the entry explicitly:
`cleat build --target python -o out ./workflow.py:place_order`.

You should not need to call `componentize-py` yourself. If you must, the form for
current releases puts the WIT and the world **before** the subcommand, and names a
*module* rather than a file; `--wit-path` was removed:

```bash
componentize-py -d "$(python3 -c 'import cleat_sdk,os;print(os.path.dirname(cleat_sdk.__file__))')/wit" \
    -w cleat-workflow componentize hello -p . -o hello.wasm
```

That produces a bare component with **no** `cleat.metadata` (the name, version and
entry points `cleat build` stamps in). `python-sdk/scripts/build_wasm.py` is the
supported wrapper, and what `cleat build` runs.

### Two build paths, one guarantee

There are two supported ways to finish a build, and they are kept in parity:

| path | what it does |
|---|---|
| `cleat build --target python -o out ./workflow.py` | The Go CLI: determinism check, compile, metadata, source digest, schema sidecar, in one command. |
| `python-sdk/scripts/build_wasm.py --entry ./workflow.py:place_order -o out/place_order.wasm`, then `python -m cleat_sdk.build --wasm out/place_order.wasm --entry workflow.py:place_order` | Python only: the first command compiles and emits metadata and schema, and the second stamps metadata including the source digest and writes the sidecar. **No Go toolchain is needed** for either. |

**What `python -m cleat_sdk.build` does not do.** It does not compile and it
does not run the determinism check (READ: `cmd/cleat/build_python.go` calls
`runVetPython`, which shells `python3 -m cleat_sdk.vet` — `cmd/cleat/main.go:973`).
Run `python -m cleat_sdk.vet workflow.py`
yourself before building.

**One error-path difference.** If stamping itself fails, `python -m
cleat_sdk.build` exits 1 with nothing stamped, while the compile script's own
`--name`/`--version` stamping prints a non-fatal warning and exits 0 with an
unstamped artifact (READ: `build.py`'s `stamp_metadata`;
`python-sdk/scripts/build_wasm.py`'s "metadata stamping failed (non-fatal)").
The Python module exists to stamp one module, so it does not report success over
an unstamped one; use it, not the compile script's stamping flags, when the
stamp is the point.

**The parity guarantee.** Both paths run on one fixture
(`cmd/cleat/testdata/python_parity/workflow.py`) and must produce byte-identical
`cleat.metadata` and an identical `<wasm>.schema.json`. A drift in either turns
`TestAPythonBuildAndThePythonSDKStampTheSameArtifacts` red
(READ: `cmd/cleat/a_python_build_and_the_python_sdk_stamp_the_same_artifacts_test.go`).
The test covers the stamping stage, not the compile itself.

**`--channel` resolves as the `CLEAT_DATABASE_URL` half of the CLI's rule**: an
empty `--channel` means `stable` when `CLEAT_DATABASE_URL` is set and `latest`
otherwise, so a Python-only build stamps the same `child_binding_policy` a
`cleat build` with no `--db` would (READ: `cmd/cleat/main.go`, the post-parse
resolution, which is `dbConnStr != "" || os.Getenv("CLEAT_DATABASE_URL") != ""`
— the module has no `--db` flag, so only the second half applies).
`CLEAT_CHILD_BINDING_POLICY` in your environment is **not** an input — the CLI
overwrites it, and so does `build.py`.

**`SOURCE_DATE_EPOCH` pins `created_at`.** Both paths honour it through the same
`stamp_metadata.py` (READ: `python-sdk/scripts/stamp_metadata.py`), so
setting it makes the metadata reproducible:

```bash
SOURCE_DATE_EPOCH=1700000000 python -m cleat_sdk.build --wasm out/place_order.wasm \
    --entry workflow.py:place_order
```

**One documented difference in the digest.** The `python=` field records the
interpreter the Go build shells through (`python3` on `PATH`) on the Go path,
and the interpreter you ran `python -m cleat_sdk.build` with on the Python path
(READ: `build_python.go`'s `execPythonToolchain` and `build.py`'s `toolchain`).
The documented form, `python3 -m cleat_sdk.build`, makes them agree.

### Handling Imports in WASM Context

When your workflow is compiled to WASM, `componentize-py` bundles a minimal CPython interpreter. Import behavior differs from native Python:

- **Pure-Python imports** -- Pure Python modules on the Python path work normally
- **C extension modules** -- Native code (`.so`/`.pyd`) does **not** work in WASM
- **stdlib modules** -- Only the standard-library modules imported at the top level of your workflow module (or already present in every component, including the few the SDK preloads) are there at run time: import what you use at the top level (see [compatibility section](#python-standard-library-compatibility))
- **Third-party packages** -- Pure-Python packages (e.g., `langchain-core`) can work if they are on the Python path and do not depend on C extensions
- **Relative imports** -- Use absolute imports within your workflow file; relative imports may not resolve correctly in the WASM context

Always test your imports by compiling and running a minimal workflow before adding complex dependencies.

### Step-by-Step Example

The [Python quick start](../docs/tutorials/python-quick-start.md) builds, deploys
and runs a first workflow end to end, and is the page to follow.

### Using the Makefile

A `Makefile` in this directory is for working **on** the SDK, from a checkout. It
compiles every example workflow and stamps their metadata:

```bash
cd python-sdk/
make wasm       # Compile all example workflows to WASM
make test-wasm  # Compile and run WASM-specific tests
make clean      # Remove compiled WASM artifacts
```

See the [Makefile](./Makefile) for details.

### Troubleshooting

| Error | Likely Cause | Solution |
|-------|-------------|----------|
| `componentize-py: command not found` | Not installed in the active environment | `pip install componentize-py==0.25.1` in the environment you build from |
| `componentize-py 0.x.y is installed, but this SDK was tested and measured with componentize-py 0.25.1` / `Refusing to build` | The installed `componentize-py` is not the measured version, and `cleat build` stops before it compiles anything | `pip install componentize-py==0.25.1` in the environment you build from; to build with the version you have anyway, see below |
| `finding repo root: go.mod not found` | `cleat-sdk` 0.5.0, which ships no build script | Upgrade `cleat-sdk`, or build from a checkout |
| `has no build script` | A `cleat-sdk` older than the build tooling is active, or the install carries no build script (an editable install of a tree without `scripts/build_wasm.py` beside `cleat_sdk/`; an editable install of `python-sdk/` itself builds from that file) | `pip install --upgrade cleat-sdk`, or install it without `-e` |
| `Error: unexpected argument '--wit-path' found` | A hand-written `componentize-py` command in the pre-0.13 form | Use `cleat build`, or the `-d … -w … componentize <module>` form above |
| `ModuleNotFoundError: No module named 'cleat_sdk'` | The virtual environment is not active | `. .venv/bin/activate` |
| `Error: Component model world 'cleat-workflow' not found` | WIT path does not contain the correct world | Verify WIT files; check the `world` name in `pyproject.toml` |
| `RuntimeError: async function` | Async code in workflow | Remove `async`/`await`; all Cleat workflows are synchronous |
| `Build FAILED (exit code 1)` without clear error | Try verbose mode | Add `--verbose` to see full `componentize-py` output |
| WASM binary > 25 MB | Expected for CPython-in-WASM | Normal; the runtime caches the binary after first load |
| WASM binary > 50 MB | Large or unnecessary imports | Check that imported modules are genuinely needed at runtime |
| `ImportError: ...` at WASM runtime | Module not bundled | Only pure-Python modules are available; C extensions will not work |

To build with a `componentize-py` that is not the measured version anyway, say so explicitly. A standard-library module that is missing from such a build raises `ModuleNotFoundError` only when the workflow runs, so test it:

```bash
cleat build --target python --allow-unmeasured-componentize-py --entry my_workflow.py:my_entry
```

## Requirements

- **Python 3.10+** -- the SDK uses `typing.get_type_hints` and `inspect.signature` for parameter introspection
- **componentize-py ==0.25.1** -- required for WASM compilation, pinned to the version CI tests and the standard-library tables were measured on (`pip install componentize-py==0.25.1`); other versions are not measured, and may contain different standard-library modules. `cleat build --target python` therefore **refuses** to build when the installed one differs (or its version cannot be read), naming both versions and the `pip install` that fixes it; `--allow-unmeasured-componentize-py` (or `CLEAT_ALLOW_UNMEASURED_COMPONENTIZE_PY=1`) builds anyway, with a warning
- **Cleat CLI** (`cleat build`) -- one supported way to build a workflow; it compiles and stamps in one command. A Python-only alternative (`build_wasm.py` then `python -m cleat_sdk.build`) needs no Go toolchain -- see [Two build paths, one guarantee](#two-build-paths-one-guarantee)
- **WIT files** -- shipped inside the package (`cleat_sdk/wit/`); nothing to copy

Optional dependencies for development:

```bash
pip install "cleat-sdk[dev]"   # pytest, pytest-cov, ruff
```

## API reference

The SDK exposes six main modules via `cleat_sdk/`:

| Module | Contents |
|--------|----------|
| `host_calls` | `HostCalls`, `SuspendSentinel`, `RetryPolicy`, `SignalResult`, `ChildResult`, `PromiseResult` |
| `entry` | `cleat_entry`, `virtual_object` decorators |
| `memory` | WASM linear memory helpers and bit-packing decoders |
| `types` | `ChildWorkflow[T]`, `Saga`, `SagaStep`, `TerminalError`, `DurableDefer` |
| `test_harness` | `CleatTestHarness` — in-memory workflow test harness with mock host calls |
| `client` | `CleatClient` — REST client for programmatic workflow interaction |
| `plugins` | `Plugins`, `BlobPutResult`, `BlobGetResult`, `AwaitEventResult`, `EvaluateFlagResult`, `ProduceResult`, `SendWebhookResult`, `TriggerIncidentResult`, `ResolveIncidentResult`, `SendMessageResult`, `AwaitWebhookResult`, `KvstoreGetResult`, `KvstoreListEntry`, `KvstoreListResult`, `KvstorePutResult`, `KvstoreDeleteResult`, `EventstoreReadEntry`, `EventstoreReadResult`, `EventstoreAppendResult` (READ: `cleat_sdk/plugins.py:350-419`) |

### `cleat_entry(name=None)`

Decorator that marks a function as a Cleat workflow entry point. The decorated function must accept `HostCalls` as its first parameter. Additional parameters are deserialised from the workflow input JSON by name. The decorator handles suspend propagation (`SuspendSentinel` exception) and error serialisation.

### `virtual_object(name=None)`

Decorator similar to `@cleat_entry` but for entity workflows (virtual objects). Like `cleat_entry`, the decorated function must accept `HostCalls` as its first parameter. Sets `_is_virtual_object = True` for introspection by the build tooling.

### `HostCalls`

Core class binding the 51 WASM host function imports (derived -- see "Deriving the
surface"). Each method handles the pointer+length string protocol and bit-packed `i64` result decoding per the Cleat ABI. The host runtime guarantees deterministic replay — all side effects are recorded in the event history.

### Result types

- `SignalResult(name, payload, timed_out)` — returned by `await_signals`
- `ChildResult(run_id, result, error)` — returned by `await_all_children`
- `PromiseResult(result, timed_out, rejected)` — returned by `await_promise` (``rejected`` is ``True`` if the promise was rejected)
- `RetryPolicy(max_attempts, initial_interval_ms, backoff_coefficient, max_interval_ms, non_retryable_errors)` — for `call_with_retry`
- `SuspendSentinel` — exception raised to signal workflow suspension
- `TerminalError` — exception raised from a saga step to trigger immediate compensation (non-retryable)
- `CleatCallError` — raised when a durable call fails, with `CleatCallTimeoutError`,
  `CleatCallTransientError` and `CleatCallPermanentError` selected by the host's error code

#### A failed call raises; it does not come back as a response

`call`, `call_with_retry`, `call_with_heartbeat`, `child_workflow`,
`child_workflow_with_options`, `plugin_call`, `plugin_call_streaming` and
`create_promise` return `result<string, call-failure>` in `wit/cleat.wit`, which
the generated bindings lift into "return the response, or raise". So a failure
reaches you as a `CleatCallError`, and the engine stopping your workflow reaches
you as `SuspendSentinel` — neither can arrive as a string, whatever the service
on the other end returns.

This changed in IMPROVEMENT-PLAN 3.110. Before it, these returned a bare `string`, and both
cases arrived as ordinary successful responses: a failure as the error text, and a stop as
`""`. **If your workflow inspected a response for an error marker, delete that check** — the
`"__CLEAT_ERROR__:"` prefix the SDK looked for had no producer in the host and never appeared.

`create_promise` joined this list in 0.8.0 (cleat#5170). Before that a defer-segment
refusal reached you as an empty promise ID and the workflow ran on, and a replay divergence
arrived as the divergence message used as the ID.

### Saga

- `Saga.add_step(step_or_name, action=None, compensate=None)` — register a step via ``SagaStep`` instance or closure-based callables
- `Saga.add_step_fn(name, action, compensate=None)` — register a step via callables that receive ``HostCalls`` (avoids closure-capture issues across WASM suspend/resume)
- `Saga.execute(terminal_exceptions=None)` — run all steps, compensating on ``TerminalError`` or any type in *terminal_exceptions*

### `CleatClient(base_url, timeout, api_key=None)`

External REST client for a Cleat worker, over the standard library. `api_key` (or the `CLEAT_API_KEY` environment variable) is sent as `Authorization: Bearer <key>`; a worker with authentication on, which is the default, answers 401 without one. An error status raises `CleatAPIError` (a `RuntimeError`) carrying `status`, `error` and, where the worker sends one, a machine-readable `detail` such as `update_already_pending` or `idempotency_key_input_mismatch`.

- `start_workflow(name, input, idempotency_key=None) -> str` — start a workflow, returns the run ID. The key travels in the `Idempotency-Key` header: a repeat with the same input returns the original run, the same key with another input is a 409
- `send_signal(run_id, signal_name, payload=None) -> None` — signal a running workflow. A `str` payload is sent as written; anything else is serialised with `json.dumps`
- `update(run_id, update_name, payload, timeout=30, retry_if_pending=False) -> Any` — send an update and **wait for the handler's result**. Raises `UpdateRejected` (with `error_msg`) when the handler or its validator refuses, and `TimeoutError` when nothing answers in time. It polls: the worker has no blocking wait yet (cleat#4513). A second update of the same name while one is in flight is a 409 `update_already_pending`; `retry_if_pending=True` waits for the slot
- `send_update(run_id, update_name, payload) -> dict` — submit an update and return at once with `{"promise_id": ...}`, not a result
- `resolve_promise(run_id, promise_id, value) -> None` — resolve a durable promise; the run id is the owning workflow's
- `get_query_state(run_id, key) -> Any` and `query(run_id) -> dict` — read one published key (`None` when unset), or everything the run published
- `list(def_name=None, state=None, status=None, limit=None, offset=None) -> (runs, total)` — list runs, optionally by what they published (`state={"order_id": '"ord-42"'}`, the value being the JSON text); `total` is the worker's `X-Total-Count` for the whole filter
- `get_workflow_status(run_id) -> dict` — the run: status, result, error, generation and timestamps

`resolve_promise` took `(promise_id, value)` until cleat#4544, which no worker route could serve; it takes the run id first.

### `CleatTestHarness()`

A `HostCalls` subclass for unit-testing a workflow without WASM, a worker or a database. It records every call, answers from stubs you register first, and keeps a simulated clock. It is not the worker: it does not replay a worker's history, so it checks what a workflow does with the answers it is given, not durability. What it does check is **call-for-call determinism**: record a run, replay it, and count the calls the second run made that the first did not (see `enable_replay()` below).

A function decorated with `@cleat_entry` is the WASM export wrapper, which takes the raw input JSON, not `(h, ...)`. The function you wrote is `.__wrapped__`: call that with the harness.

```python
from cleat_sdk import HostCalls, cleat_entry, CleatTestHarness

@cleat_entry("GreetWorkflow")
def GreetWorkflow(h: HostCalls, name: str) -> str:
    h.log(f"Hello {name}")
    return h.call("greeter", "Greet", {"name": name})

def test_greet_workflow():
    harness = CleatTestHarness()
    harness.stub_call("greeter", "Greet", '{"result": "Hello Alice"}')

    result = GreetWorkflow.__wrapped__(harness, "Alice")

    assert result == '{"result": "Hello Alice"}'
    assert harness.call_count("greeter", "Greet") == 1
    assert harness.assert_called("greeter", "Greet")

def test_greet_workflow_replays_unchanged():
    harness = CleatTestHarness()
    harness.stub_call("greeter", "Greet", '{"result": "Hello Alice"}')
    harness.enable_replay()
    first = GreetWorkflow.__wrapped__(harness, "Alice")      # recorded

    harness.start_replay()
    second = GreetWorkflow.__wrapped__(harness, "Alice")     # replayed: no stub is needed

    assert second == first
    harness.assert_replay_divergence(0)    # a changed argument or a new call would make this 1
```

Key members:
- `stub_call(service, operation, response="", error=None)` -- stub a `call`; stubs for one service and operation are used in the order registered, and `error` makes the call raise
- `stub_signal(signal_name, payload)` -- queue a signal for `await_signals` and `poll_signal` to deliver
- `stub_promise(promise_id, value)` and `stub_reject_promise(promise_id, error)` -- settle a promise
- `stub_child_workflow(name, result, error=None)` and `register_child_stub(name, response)` -- stub a child workflow
- `advance_time(ms)`, `set_time(epoch_ms)` and `now_ms` -- the simulated clock, in **milliseconds**; `sleep` and `await_signals` take seconds, like `HostCalls`, and advance it. `await_signals(names, 0)` with no signal queued raises `SuspendSentinel`, as a wait with no deadline suspends on a worker
- `call_count(service, operation) -> int`, `assert_called(service, operation) -> bool` and `assert_not_called(...) -> bool` -- these **return** a bool, so write `assert harness.assert_called(...)`; `last_call(service, operation)` returns the last `CallRecord` or `None`; `call_history` lists them all
- `enable_replay()`, `start_replay()` and `assert_replay_divergence(expected)` -- Go's `EnableReplay`, `StartReplay` and `AssertReplayDivergence`. After `enable_replay()` every host call is recorded under Go's key (`DurableCall|service|operation|request`, `DurableSleep|ms`, ...); after `start_replay()` a call with a record returns the recorded result without running the harness, and one without increments the divergence count and runs as usual. The key is the **raw argument text**, so a different dict order or `1` against `1.0` is a divergence, and order between calls is not checked. The assert refuses until `start_replay()` has been called (Go's passes a 0 there)
- `reset()` -- clear stubs, history, clock, promises and any replay recording

### `Plugins(host)`

Typed convenience wrappers for cleat plugin host functions. Provides methods for:
- Blobstore: `blobstore_put(key, data, ...)`, `blobstore_get(key)`
- Event Triggers: `await_event(event_type, timeout_ms)`
- Feature Flags: `evaluate_flag(key, context)`
- Kafka: `produce(config_id, value, key, headers)`
- Notifications: `send_webhook(webhook_id, event_type, payload)`
- PagerDuty: `trigger_incident(...)`, `resolve_incident(...)`
- Slack: `send_message(config_id, text, channel, blocks)`
- Webhook Ingestion: `await_webhook(source_id, event_type)`

#### Durable storage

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

Payloads decode natively: absent and JSON null both become `None`; branch on
`found` / `too_large`. Omitted `next` decodes to `""` for lists or 0 for reads.
(READ: `cleat_sdk/plugins.py:350-419`.) For tenant boundaries, size caps, dedup,
quota and oversized-event recovery, see the
[storage how-to](../docs/how-to/use-plugins.md#durable-storage-from-a-workflow).

## Further reading

- [Cleat project README](../README.md) -- architecture, worker deployment, CLI reference, database schema
- [Cleat WASM ABI specification](../ABI.md) -- full ABI contract, bit-packing layouts, memory layout

## Deriving the surface

The host-call numbers in this file are derived. Do not count by hand, and do not copy
a number from another document -- on 2026-09-13 four documents agreed at 36 and the
figure was 48, because it was one number copied rather than four measurements.

```
python3 - <<'EOF'
import ast, pathlib
t = ast.parse(pathlib.Path('python-sdk/cleat_sdk/host_calls.py').read_text())
print(len({a.asname for n in ast.walk(t) if isinstance(n, ast.ImportFrom)
           for a in n.names if a.asname and a.asname.startswith('_import_')}))
EOF
```

Parse, do not grep. A regex over `_import_*` also finds names in comments that state
an import does **not** exist, and a stub for a call that was never imported, so it
always returns more names than the parse. Derive both and diff them:

```
python3 - <<'EOF'
import ast, pathlib, re
src = pathlib.Path('python-sdk/cleat_sdk/host_calls.py').read_text()
t = ast.parse(src)
bound = {a.asname for n in ast.walk(t) if isinstance(n, ast.ImportFrom)
         for a in n.names if a.asname and a.asname.startswith('_import_')}
loose = set(re.findall(r'\b(_import_[a-z0-9_]+)\b', src))
print(len(bound), 'bound;', len(loose), 'matched; not bindings:', sorted(loose - bound))
EOF
```

A text search cannot tell a binding from a sentence denying one. (Measured
2026-12-04 with the waits bound: `51 bound; 55 matched`, four not bindings -- three
comment denials plus `_import_cleat_extend_timeout`, a stub for a call that was
never imported.)

The WIT world in `wit/cleat.wit` declares **51** functions across 18 imported
interfaces. The SDK binds all 51 (`scripts/check-python-sdk-surface.py` prints both numbers);
`durable-register-query-handler`, the one it used to leave unbound, was removed from the WIT in cleat#4108.
