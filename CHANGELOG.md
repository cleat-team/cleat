# Changelog

> **UPGRADE NOTES** — Breaking changes are called out at the top of each
> release section. Read them before upgrading between versions.

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.6.1] - 2026-12-01

### UPGRADE NOTES
- **Stop every 0.6.0 worker before starting 0.6.1, and do not roll back to 0.6.0 once a run has taken an update while suspended in a wait (cleat#4511).** 0.6.1 records such an update with a marker that is part of the event's checksum, and a 0.6.0 worker does not know the marker. A 0.6.0 worker that claims a run carrying one fails the replay's checksum verification BEFORE any workflow code runs (`checksum verification failed: ... step 2: checksum mismatch`), and the run goes to `failed`. Only runs that received an update while suspended in a wait, after the upgrade to 0.6.1, are affected; every history written before it replays as it did. Running 0.6.0 and 0.6.1 workers side by side is what exposes a run to this, which is why every 0.6.0 worker is stopped first.

  **Measured on one PostgreSQL, with real worker binaries (0.6.0 at 70e51029; the 0.6.1 worker was a build of this change's first version, before its review fixes). A run that failed this way:**

  - **Does not come back when it is woken again on 0.6.1.** A `done` signal was already pending and the 0.6.1 worker claimed the run: it stayed `failed` (3 of 3 runs).
  - **Did complete under the admin `re-replay` in ONE history shape, on 3 of 3 runs.** The shape: a Go workflow that handles two updates inside one `AwaitSignals` loop (`update_handler, await_signals, update_received, update_completed, await_signals, update_received, update_completed, await_signals`), whose next step after its last wait is the end of the workflow, with its `done` signal already pending. The run reached `done` each time; the result, read on the last two, was `{"n": 2}`, both updates replayed. The commands, on a worker started with `--enable-admin-api`: `POST /api/admin/instances/<run id>/re-replay`, headers `Authorization: Bearer <api key>` and `X-Confirm: re-replay`, body `{"generation": <the run's current lease generation>}`; the answer was `200 {"status":"queued_for_replay"}`.
  - **Was NOT shown to complete in any other shape, and cleat#4535 shows two where `re-replay` fails.** There, on develop at 460bade1 (before this change, so the failure was produced by corrupting one stored checksum on a suspended run, not by a rollback), `re-replay` answered `200`, the run was claimed again and failed again with `replay divergence at step N: expected call, got admin_action`, in both histories tried: a call, an `await_signals` of one hour, then a second call; and a call, a four-second sleep, then a second call. What those two have that the recovered one does not is a guest call after the wait. That is an observation about the three histories, not an explanation: why one completes and two do not was not established.
  - **Not measured at all:** `re-replay` of a rolled-back run in any other history shape, on MySQL or SQL Server, or with other updates still pending.

  So treat a rollback as not survivable for the runs that took such an update: re-replay may recover a run and you cannot tell in advance which. Runs that did not take an update inside a wait are not affected.

### Added
- **`cleat setup-wasmtime` (cleat#4609).** On Go 1.27.4 or newer, a project that imports cleat's test packages could not link the wasmtime library the wasmtime-go module ships. In a release `cleat`, `cleat setup-wasmtime` writes the library cleat itself builds against to a per-user cache and points the project's `go.work` at it; it downloads no library and needs no `objcopy` (it still fetches the wasmtime-go module's Go sources through `go` if they are not in the module cache), and `--check` reports whether a project is set up. A `cleat` built from source, or installed with `go install`, does not carry the library and says so; for `go install ...@version` keep using `GOTOOLCHAIN=go1.27.3`.

### Changed
- **The Homebrew formula builds the worker against the official wasmtime release (cleat#4602).** It downloads the pinned wasmtime 48.0.10 c-api archive as a formula resource and prepares the library the same way a checkout does, then builds with Homebrew's Go.
- **`cleat init`'s Go scaffolds no longer write a `// @cleatEntry(name=...)` comment (cleat#4531).** The comment was never read: `cleat build` names a Go entry point after its exported function (every upper-case letter starts a new word, so `SubmitOrder` is `submit_order`), so changing `name=` renamed nothing. The basic, agent, agent-workflow, workflow and fullstack templates, `examples/agent` and the quick start now show the function alone.
- **The bundled wasmtime is updated from 48.0.0 to 48.0.10 (cleat#3701).** The container image and the release binaries now link the official wasmtime
  48.0.10 C library, whose digest is checked when the build fetches it, in place of the 48.0.0 library the `wasmtime-go` module ships. It includes the
  fixes for the wasmtime advisories published for the 48 series: GHSA-2674-w29h-wqvj, GHSA-32h6-97mm-8q3c, GHSA-3982-jqvv-277m, GHSA-3r89-v5mq-j5xf,
  GHSA-43j2-gcp4-m22g, GHSA-5hhx-4wrr-3j9g, GHSA-5m8g-xhq4-4h93, GHSA-5qpp-g3j2-8frx, GHSA-63h4-6cx9-pjfj, GHSA-6fr9-xmw9-5352, GHSA-7v24-42x9-pxf7,
  GHSA-93g3-36p8-x2gc, GHSA-96f6-r43r-8c24, GHSA-9prg-84vf-g5fc, GHSA-9pvw-hwfg-92h5, GHSA-c9gc-w9vx-w86p, GHSA-cfhf-m2cr-62wj, GHSA-f2pq-268w-886c,
  GHSA-f8mm-ggr3-89wh, GHSA-gqmc-89g8-p25r, GHSA-h4wp-g4x3-7398, GHSA-hj27-mpw9-ff4c, GHSA-hmmr-87qq-258j, GHSA-hmwq-g22x-qjw5, GHSA-hw8m-q44c-ggrf,
  GHSA-j2g9-4prp-pf6h, GHSA-j366-h8gg-77pm, GHSA-jqpg-j7w6-42pr, GHSA-jxcf-8qw5-5c33, GHSA-m63x-6p34-q65x, GHSA-m6w2-jwq2-cv2c, GHSA-m9f7-9w4p-gv38,
  GHSA-mghf-wjfp-p5xm, GHSA-mr2v-56j5-cmfc, GHSA-p79w-pv2r-29qp, GHSA-q554-3cjc-rx7p, GHSA-qw58-7h65-crq2, GHSA-r8xh-cgf7-392j, GHSA-rc4p-x33f-vpr2,
  GHSA-vcg5-q8m5-8379, GHSA-w36r-2hch-9xp9, GHSA-w4qr-p94g-mjhv, GHSA-wjc8-633q-pwxr, GHSA-wvgq-g5hf-6gm6, GHSA-xrvr-8678-5wp8. `go install` of a
  tagged version is unchanged and still links the library the module ships; build from a checkout (`make wasmtime-archive` first) to link 48.0.10.
- **Releases are built with Go 1.27.4 (cleat#3701).** Go 1.27.4 carries the fix for GO-2026-6859 (`net/http`). A checkout builds with any Go 1.27 release: it links the official wasmtime library that `make wasmtime-archive` prepares. `go install` by version still needs `GOTOOLCHAIN=go1.27.3`, because it links the library the wasmtime-go module ships, which Go 1.27.4 and newer refuse.

### Fixed
- **On MySQL, a wait that ends after 2038 no longer fails the run** (cleat#4621). `AwaitPromise` or `AwaitSignals` with `WaitForever` (which the engine clamps to 100 years), or a sleep of decades, made the suspension write a `next_wake_at` past the end of MySQL's `timestamp(6)` range, and the run failed with a permanent `Error 1292 (22007): Incorrect datetime value ... for column 'next_wake_at'`. The MySQL store now writes at most 2038-01-01 UTC (no migration). A run parked that way is woken at the cap, re-reads its wait, finds it still unsatisfied and parks again at the cap, and the wait still works afterwards (a promise resolved or a signal delivered completes the run); measured. PostgreSQL and SQL Server were never affected: they accepted 20- and 100-year wake times (measured). The same cap now applies to two more MySQL columns that a guest or an operator can push past 2038: a concurrency key's expiry (a guest-chosen TTL of decades was stored as `0000-00-00`, an expiry in the past, so the key excluded nobody) and a queue's rate-limit token (a rate period of decades failed the whole claim with the same datetime error).
- **On MySQL, settling a promise and waking the run that waits on it are now one transaction, and a wake that fails fails the call** (cleat#4618). `ResolvePromise` and `RejectPromise` wrote the promise and then woke the run in a separate statement whose error was discarded. When that wake failed, the API still answered `{"status":"resolved"}` while the run stayed parked: measured on MySQL 8.4, it resumed only at the await's own deadline (150 s in the measurement), because nothing else reads promise state to make a suspended run runnable. The call now returns the error, the promise stays pending, and the same call can be repeated. PostgreSQL and SQL Server already settled and woke in one transaction.
- **An update handler's result must be a JSON document; plain text, which used to leave the update pending for ever, now fails the update with this message** (`an update handler's result must be a JSON document; got "done"`). **An update whose outcome cannot be stored now also fails, with a reason the caller sees, instead of re-running its handler forever** (cleat#4611; the SDKs encoding a handler's result for you is cleat#4615). Measured on `release/v0.6.1` with PostgreSQL: a handler that returned plain text (`return "done"`) made the host's write of the outcome fail on the result column (it is a JSON column on every dialect), the host logged it and answered the guest "success", the request stayed `pending`, and the SDK's dispatch loop polled the same request again and ran the handler again, about 88 times a second, with the caller's promise pending for the whole 400 s and no error anywhere the caller could see. **A handler's result must be a JSON document**; one that is not now fails the update at once with `an update handler's result must be a JSON document; got "done"` (the same text on PostgreSQL, MySQL and SQL Server, because it is decided before the store is asked): the request is completed with that error and the caller's promise is rejected with it. A store write that fails with a TRANSIENT error (a deadlock, a serialization failure, a dropped connection) is retried up to three attempts, the write only and never the handler, and the request row and the caller's promise are written in one transaction on PostgreSQL, MySQL and SQL Server, so they cannot disagree. A write that still fails (or fails for any other reason) fails the update the same way, with `the update ran but its outcome could not be stored: <the store's error>`, and the handler is not run again. `complete_update` answers the guest `0` when the update was settled either way, and a non-zero error code only when even the failure could not be written (the store is down); a Python guest raises on a non-zero answer, so that segment fails and retries later. Independently, `poll_update` no longer offers a request that the same execution has already completed, so the dispatch loop ends whatever the store does. An **empty** result resolves the caller's promise with `null` (it was completed in the request row but left the promise `pending` forever). **If a handler returns plain text today, return a JSON value instead** (`return "\"done\""` for the string `done`, or an object).
- **The Python SDK's `CleatClient` works against the 0.6 worker API** (cleat#4544). It could not start a workflow (`POST /api/workflows` answered 405; the route is `POST /api/workflows/{name}/start`, with the idempotency key in the `Idempotency-Key` header), could not signal one (`…/signal/{name}` answered 404; the route is `…/signal` with `signal_name` in the body), sent no `Authorization` header and took no key (401 on any worker with authentication on, which is the default), and `send_update` documented "the update response from the workflow" while returning the `202` body. Each call now uses the worker's own route and body, and the constructor takes `api_key=` (or reads `CLEAT_API_KEY`). New: `update(run_id, name, payload, timeout=, retry_if_pending=)` sends an update and waits for the handler's result, raising `UpdateRejected` with the handler's or validator's reason and `TimeoutError` when nothing answers; `list(def_name, state={…}, status, limit, offset)` returns the runs and the worker's `X-Total-Count`; `query(run_id)` reads everything a run published. Errors are `CleatAPIError` (still a `RuntimeError`), carrying `status` and the worker's machine-readable `detail`. **Breaking: `resolve_promise` takes `(run_id, promise_id, value)`**, because the worker addresses a promise through its owning run and the old signature had no route to call. A test now boots the real `cleat-worker` and drives the client against it, so the routes cannot drift from the worker again.
- **A wrong path on the worker's port is a JSON 404 for an API client, not the web UI's `index.html` with 200** (cleat#4517). Plugin routes are mounted at the root of the core API's mux, so only `/api/` paths got a 404 for a path nothing claimed; `POST /plugins/notifications/webhooks` (the real route is `POST /webhooks`) and `GET /notifications/webhooks` reached the single-page-app catch-all, answered 200 with HTML, and a client that checks only the status concluded the call had worked. The catch-all now answers `404 {"error":"not found"}` (the body an unmatched `/api/` path already got) to a request a browser does not make: a method other than GET or HEAD, a request carrying a cleat API key (`Authorization: Bearer cleat_sk_…` or `cleat_op_…`, or an `X-Cleat-API-Key` header), or one whose `Accept` asks for JSON and not HTML. A browser load of a UI route or asset, a bare GET (for example a probe on `/`), and any path a handler claims are unchanged, including the `Authorization: Basic` a browser resends behind a basic-auth proxy and the Bearer JWT an oauth2-proxy forwards, which are not cleat keys. **Limit: an anonymous `curl` of a wrong path with no `Accept` header still reads the UI**, because it cannot be told from a browser load.
- **`cleat build --target python` builds with an editable install of the SDK, and no longer tells a reader of an up-to-date SDK to upgrade it** (cleat#4516). `pip install -e <checkout>/python-sdk` points `cleat_sdk` at the source tree, and `_build/build_wasm.py` is created only when the package is built, so an editable install never had it and the build refused with "That package predates the build tooling it should ship". The CLI now falls back to the `scripts/build_wasm.py` beside the package (the file a built package ships) when `_build/` is missing, `cleat_sdk` sits in a directory with a `setup.py` or `pyproject.toml`, and runs it from that directory, as it does in a checkout. A built package still wins. When no script can be found the message names both causes (a `cleat-sdk` older than the build tooling, or an install that does not carry the script) and says to install without `-e` or build from a checkout. Measured on macOS arm64 with `componentize-py` 0.25.1: an editable install built a 19.0 MB component from outside the checkout (the same directory installed without `-e` also builds).
- **An update sent to a run that is suspended in a wait is now handled when the run wakes for it (cleat#4511).** Before this fix, an update that arrived while a run was waiting in `AwaitSignals`, `AwaitPromise` or a child await was not handled until that wait ended. Measured on a real 0.6.0 worker with a guest in one 15-second `AwaitSignals`: the update's promise stayed `pending` until the wait ended. When it ended, a guest that went on to another wait handled the update there (about 12 seconds after it was sent), and a guest that returned right after the wait never handled it: the update was rejected as the run completed, with `reached terminal status "done" with this update still pending, so it can never be handled`. While the first update was pending, a second update of the same name was refused with `409 update_already_pending` (measured separately, with a one-hour wait). For a wait of hours or days, that is the whole wait. The update is now handled at the wait when the run wakes: the handler runs, the caller's promise resolves, and the run goes back to the same wait, which keeps its original deadline, so an update does not extend a timeout the workflow asked for once. Waiting in short slices was the workaround, and still works. Measured with a real guest and worker for `AwaitSignals`, and at the engine level for the four other waits (`AwaitPromise`, `AwaitChild`, `AwaitAllChildren`, `AwaitAnyChild`); a durable `Sleep` was never affected. It is not new in 0.6.0: it reproduces on v0.5.0 for `AwaitSignals` and the three child waits (`AwaitPromise` was not run there). **Two exceptions, where an update is still handled only when the wait ends:** a wait the worker holds in memory (the worker holds a wait only if it is due within the residency window, which is on by default) is not woken by the update, so the update is handled when that wait ends (measured on a real worker with default flags: an update sent 2.0 seconds into an 8-second held wait was handled at 8.2 seconds); a wait too long to hold is not affected (a 20-second wait and a one-hour wait each handled an update within 0.3 seconds); and an update sent to a run waiting in `WaitForEvent` is not handled until the wait returns (cleat#4539).
- **`cleat_queue_depth`, `--max-queued` and `cleat_scaling_pressure` no longer count a run suspended on a timer or a signal wait as queued** (cleat#4510). `QueueDepth` counted every run whose status is `ready`, and a suspended run is written as `ready` with a future `next_wake_at`, so a deployment whose runs mostly sleep read as having a backlog: one worker read 14 to 16 with about one run active, `--max-queued` could refuse every new start while the workers were idle, and the KEDA pressure metric could scale out with nothing to claim. The count now adds the claim's own predicate, `next_wake_at <= now()`, on PostgreSQL, MySQL and SQL Server (a `terminating` run is still not counted, as before). The metric description, the Grafana panel description, the `--max-queued` help and the KEDA example comment say so. **An operator who sized `--max-queued` or the KEDA threshold against the old, higher number will see lower values on a workload with many parked runs.**
- **A worker at a low `--concurrency` could cap itself at 0 and claim nothing while idle, with nothing in the log (cleat#4498).** Between `--memory-soft-limit` and `--memory-hard-limit` the cap is `round(--concurrency × (1 − pressure))`, which is 0 for any pressure above 0.5 at `--concurrency 1` (above 0.75 at 2). On macOS, where the memory source is the Go heap, a worker at `--concurrency 1` under load stalled for 8 to 74 s with `cleat_concurrency_limit` at 0 and nothing in flight (5 of 10 runs; 0 of 8 with the limits at 1.0). It is unchanged since v0.5.0. The cap is now never below 1 until the hard limit, where it is 0 as before; the dispatcher already subtracts what is in flight, so this is one workflow at a time, not a second on top of a running one. The cgroup v2 reading now subtracts inactive file cache (`memory.stat` `inactive_file`, the kubelet's working set), which the raw `memory.current` counted as use, so a container that has only read files no longer reads as full. The worker logs a WARN when pressure holds its cap at 0 or at the floor (at most one line per 30 s) and an INFO when it lets go. `--memory-soft-limit`'s help and `docs/operations/tuning.md` said it "stops claiming new work"; they now say what it does.

### Known issues
- **Every 0.6.0 known issue still applies, except cleat#4498 (fixed above) and cleat#4511, which this release fixes for a wait that is suspended.** Two waits still handle an update only when the wait ends, as the Fixed entry above says: a wait the worker holds in memory (one due within the residency window; residency is on by default), and `WaitForEvent` (cleat#4539).
- **Known issue: a worker whose `--concurrency` is no larger than the number of runs it holds in memory finishes no other run (cleat#4684).** A run held through a short wait (residency, on by default) keeps its concurrency slot, so a workflow that keeps re-waiting inside the window (an `await_signals` or sleep of up to about 10 s, in a loop) holds its run for as long as it loops.
  MEASURED on the 0.6.1 candidate `3a5c2de4` (row A-0.6.1, one run, Linux arm64 container, Go guest): 10 held at `--concurrency 10`, 0 of 1,000 other runs done after 125 s; the same image with `--resident-max-runs 0` finished the 1,000 (row D-0.6.1).
  MEASURED on develop `1fa342f0`, not on the candidate (rows E9 and E5, one run each): 9 held, 1,000 done in 45.6 s; 5 held, 16 s.
  READ, not run: `cmd/cleat-worker/setup.go` counts every `w.inflight` entry, held runs included, against `--concurrency` (same lines in v0.6.0 and the candidate); v0.6.0 itself was not run. Python and C# guests were not tried.
  **Mitigations:** set `--resident-max-runs 0` (MEASURED on the candidate), or set `--concurrency` above the most runs the worker can hold, which is the smaller of `--resident-max-runs` (default 1024) and what its memory budget allows (`cleat_resident_runs` shows the current count; on an affected worker it reads the same as `--concurrency`, and raising `--concurrency` lets more runs be held, so the count alone does not tell you the safe value) (MEASURED on develop only, rows B and C: `--concurrency 60` with 17 and 50 held finished 1,000 in 14 s and 17 s). Planned fix: 0.7.0.

## [0.6.0] - 2026-11-28

### UPGRADE NOTES
- **A run in flight across this upgrade can diverge at a call whose request used the durable clock after an answered child await or a completed write-ahead-intent call; let in-flight runs finish before upgrading (cleat#4465).** The fix stores the answer's time for every answer written from now on. It cannot repair a row written before it: the row holds one time, and for an `await_child` or `await_all_children` that was answered over a pending record, or a write-ahead-intent call completed over its intent row, that time is when the await or the call STARTED, with nothing in the row that says when it was answered. So a run whose history already holds such a record, and which uses the durable clock (`Now()`) in a later step, replays a clock earlier than the one it recorded with, and the replay can differ from the live run. The ways measured: the clock in the request body of a later call (the request comparison, cleat#4424, refuses it with `replay divergence at step N: ... with a different request`); the clock choosing WHICH call is made (the replay makes the other one: `call S.O, recorded S.P`); and the clock deciding WHETHER a call is made, with a constant request (the replay does not make the recorded call, and reports no divergence at that point). This is not a list of the cases that are affected: any other use of the clock after such a record can differ too, and not always as a refusal. Before upgrading, let those runs finish, or terminate and restart them; there is nothing to do for a run that starts after the upgrade. Every history written before this change carries the old timestamps, whatever build wrote it. A history that was already compacted keeps the timestamps compaction copied, so it keeps them after the upgrade too. **Embedders that do not pass `WithWorkflowStartTime`** (the worker does) seed a replay's clock from the first record's timestamp: when a run's FIRST step is an answered child await or a completed intent call, a `Now()` read before that step now reads later on a replay than it did live, by about how long the step was pending (measured at +131 to +148 ms with two 60 ms waits, against +0 to +2 ms before the change). The worker passes `WithWorkflowStartTime`, so worker deployments are unaffected.
- **Known issue: a held C# run is charged 59 MiB, so the default budget of a 2Gi worker holds 6 of them against 37 Python runs (cleat#4440).** An idle C# instance costs about 17 MiB, but one that has handled large objects stays near 57 MiB because the runtime's large-object heap grows and wasm memory never shrinks. For a worker that serves C# workflows raise the container's memory limit, lower `--resident-memory-percent`, or run C# on its own workers; reducing the cost is planned for 0.7.0. The per-language figures and where each comes from are in the new "Sizing a worker by language" section of the worker configuration reference.
- **A `call`, `call_with_retry`, `call_with_heartbeat`, `send` or `plugin_call` whose request differs from the one recorded now fails replay with a divergence; it used to be handed the recorded answer silently (cleat#4424).** A call is identified by its service and operation (a plugin call by its plugin and function) AND its request body (or input), compared as the same bytes or the same JSON value: key order, insignificant whitespace and how a number is written (`1`, `1.0`, `1e0`) do not matter, because the SDKs serialise one request differently and ABI.md §6.7 promises that a history recorded by one language replays against another. A request that is not JSON, or repeats a key, is compared as bytes. **`fetch` is loosened by the same rule:** its body was compared byte for byte before, so the same JSON body with its keys in another order was a divergence; it now replays, and a different value still diverges. Before, a call that asked the same service the same operation with a different body got the answer recorded for the old body, and the workflow went on as though nothing had changed. Now the replay stops, consuming nothing:

      replay divergence at step 3: call asked for something other than the call recorded there: call svc.op with a different request: [redacted: 38 bytes, sha256=7ae6...], recorded [redacted: 41 bytes, sha256=ed83...].
        actual request: [redacted: 38 bytes, sha256=7ae6...]
        expected request: [redacted: 41 bytes, sha256=ed83...]

  A body is named by its size and a short hash and never printed (cleat#4321). **Who this affects:** a workflow that builds a request from something that is not the same on replay (the wall clock, a random value, a generated id, an unsorted map), which `cleat vet` flags in many cases; `side_effect` or the durable clock gives such a value a recorded form. A run that diverges is finished by terminating it or resetting it, as for any divergence. **Histories written before this change:** no new field is recorded, so none is skipped and none needs a migration. The request and the input were already in every history, 0.5.0's compaction already kept them (read from the v0.5.0 source), and a plugin function that declares secret-only fields has always recorded a failed call's input with those fields masked, which the comparison accepts. An in-flight run therefore diverges after the upgrade only if its code now builds a different request than the one it recorded. **One limit:** a retried or heartbeat call records its request only on the call that ends the run (an attempt or heartbeat record carries none, and a policy refused for its length deliberately records none), so the body is checked there, and a history that stops inside a run is checked on service and operation alone, as before. The streaming plugin call (`plugin_call_streaming`) still compares plugin and function only.
- **`--component-precompile` is ON by default: a Python or C# workflow is compiled in a short-lived child process, so the worker does not keep the compile's memory (cleat#4397). Turn it off with `--component-precompile=false`.** Measured on a real worker in a 2 GiB container with nine distinct Python components: compiling in the worker retained 198 to 308 MiB for each of the first four further components and 44 to 76 for each of the next three (mean 175) and the container was OOM-killed on the ninth (peak 2013 of 2048 MiB), where with the child the same run completed at a peak of 1159 MiB; six components arriving at once killed the in-worker compile within 17 seconds and completed in 41 seconds with the child. **A worker now compiles ONE component at a time**, in the child or in-process, so a burst of runs of distinct components queues instead of compiling together. A child that fails for an ordinary reason falls back to the in-process compile (still one at a time) and is counted on `cleat_component_precompile_fallbacks_total{reason}`; a rate there means the child is failing systematically and the worker is compiling in-process, so read the WARN for the cause. A single run of each configuration on one arm64 machine; x86-64 is not measured. The first Python compile adds about 490 MiB to a worker and most of it stays, and each of the first four further distinct Python components retains 198 to 308 MiB more and each of the next three 44 to 76 (mean 175); loading the child's artifact instead leaves the worker at about 68 MiB (measured in a container, 2026-11-23). It lowers the steady state, **not the compile peak**: the child shares the worker's memory limit. At a 512 MiB limit, a stated tight configuration, the worker compiles its first Python workflow with about 60 MiB to spare (arithmetic, not a measured anon peak); with the flag off it is OOM-killed (3 of 3). `--component-precompile-parallel` (`auto`: parallel unless the memory limit is under 1 GiB) and `--component-precompile-timeout` tune it. A child that fails for an ordinary reason falls back to the in-process compile. A child that is SIGKILLed (the OOM killer) is **not** answered by compiling in the worker, which would kill it: the run is released with a back-off, not failed, no further child is started for that component for 5 minutes, and the worker logs an ERROR and counts `cleat_workflow_releases_total{check="component_compile_refused"}`. Where `memory.oom.group` is 1 (Kubernetes' default on cgroup v2, per its documentation, not measured here) an OOM kill takes the whole container, and the worker warns at start-up. See `docs/reference/worker-config.md`.
- **The Helm chart's default resources are larger, and its autoscaler no longer scales on memory (cleat#4393).** The defaults were requests 100m / 128Mi and limits 500m / 512Mi, which could not run a Python workflow (a Python component compile was OOM-killed at a 512Mi limit and took 11.4 s at 500m of CPU, measured 2026-11-23) and which pinned the HPA at `maxReplicas`, because 80% of a 128Mi request is below what a warmed worker uses. They are now requests 500m CPU / 2Gi memory and limits 2 CPU / 2Gi (a worker reserves its memory: the request equals the limit), `autoscaling.targetMemory` is unset (the HPA renders a memory metric only when it is set), and `values.yaml` says what a worker uses and why. **An install that sets both `resources.requests` and `resources.limits`, and one that sets `autoscaling.targetMemory`, is unaffected. An install that sets only a LIMIT below the new default request (memory under 2Gi, CPU under 500m) is now refused by `helm template` and `helm upgrade`**: Helm merges your values over the chart's, so the default request stays above your new limit, and Kubernetes would reject the pod. The chart says so at render time and names what to set: set `resources.requests` as well. An install on the defaults will get pods that request 2Gi and 500m each, so with `minReplicas: 2` the cluster needs 4 GiB and 1 CPU free to schedule them, and the pre-upgrade migration Job (which shares `resources`) asks for another 2Gi and 500m while the old pods are still running. Set `resources.requests` and `resources.limits` to the old values to keep the old footprint, and expect a Python component compile to be OOM-killed in it.
- **`cleat build --target python` now refuses to build with a `componentize-py` other than 0.25.1, and says how to fix it (cleat#4383, cleat#4355).** `componentize-py` decides which standard-library modules a component contains, and the Python SDK's compatibility tables were measured on 0.25.1 and on no other version, so a build with a different one can contain different modules, and a missing module raises `ModuleNotFoundError` only when the workflow runs, long after the build. The build now stops before it compiles anything (`cleat build` exits 1; the script behind it exits 3), naming both versions and the `pip install componentize-py==0.25.1` that fixes it. A version that cannot be read counts as a mismatch. To build with the version you have anyway, pass `--allow-unmeasured-componentize-py`, or set `CLEAT_ALLOW_UNMEASURED_COMPONENTIZE_PY=1` for a CI job or a container; the build then prints the warning and goes on. The flag is refused with any other `--target`. A script of yours that calls `python-sdk/scripts/build_wasm.py` directly takes the same flag and gets the same exit 3.
- **A held Python or C# run is charged 11 MiB or 59 MiB against the resident-memory budget, and a held Go run 24 MiB (cleat#4377).** Measured on the fixed builds after a guest has allocated and dropped 256 MiB in 4 MiB chunks, plus 1 MiB for the store and session, rounded up: Python 9.5 MiB (1.3 with none) once built with cleat#4382's dense data segments, C# 57.4 MiB (16.8 with none) at cleat#4378's 8 MiB GC segments. **The charge is not an idle instance's cost:** the GC's large-object heap grows under large-object churn, so a C# run that churns reads 65.3 MiB on a default-segment build. **cleat#4386's "49 to 17 MiB" is an idle instance's figure:** a C# workflow that allocates nothing large does cost 16.8 MiB, but an instance that churns large objects stays near 57 MiB (65 on the default GC segments), and the charge covers the one that does. Every figure is still an estimate by language, not a reading. **What is not in them is live data:** wasm memory never shrinks, so a guest that held 100 MiB once keeps it, one for one, and no per-language figure can know that; `--memory-soft-limit`, which reads the cgroup's real use, is the backstop. **This holds only for a component built with those changes:** a Python component built before cleat#4382 costs about 8 MiB more and a C# one built before cleat#4378 about 32 MiB more, and the engine cannot tell the builds apart from the bytes. **Rebuild your components.** The default budget when `--resident-memory-percent` cannot be derived (the worker's memory cannot be read) is 8 runs of the dearest language, which is C# at 59 MiB, so 472 MiB.
- **How many runs a worker holds is a share of its memory (cleat#4377).** `--resident-memory-percent` (default **20**) is the share of the worker's memory limit that held runs may be charged, computed once at start-up and logged with where the figure came from: a cgroup v2 `memory.max`, a cgroup v1 limit, or, with **a warning**, the host's physical memory when there is no limit (on a host shared with other workloads that can be most of what they need: set a container limit or lower the percentage). **`--resident-max-runs` (default 1024) is a ceiling on the count;** the budget normally binds first (on a 2 GiB limit, which is the Helm chart's default since cleat#4393, 410 MiB is about 17 Go runs at the 24 MiB charge, 37 Python at 11 MiB or 6 C# at 59 MiB). **`--resident-memory-budget-mb` above 0 overrides the percentage.** **`--resident-memory-percent 0` turns residency off**, like `--resident-max-runs 0`. If the worker's memory cannot be read at all, the budget is 8 runs of the dearest language and a warning says so. The charge per held run is an estimate by language (Go 24 MiB, Python 11 MiB, C# 59 MiB), a full budget refuses the wait with reason `memory` and it suspends as before, and nothing is evicted to make room. Two gauges, `cleat_resident_memory_budget_bytes` and `cleat_resident_memory_charged_bytes`, show the budget and what is charged.
- **An empty streaming call now records one event, so a run that makes one has an extra row in `event_history` and the events API (cleat#4342).** A `plugin_call_stream_chunk` row with an empty `output`, `stream_data` true, a non-zero `stream_err_code` and no `stream_finish`; it counts against `--max-quota-events` and moves the step numbers after it by one for a NEW run. **The SSE stream endpoint does not serve it** (it is not a chunk the plugin produced), on the history read and on the durable tail; a client reading the events API or the database directly sees the row. **Rolling back across this change:** a 0.5.x worker does not know the data flag and reads the row as an ordinary chunk, so **a run that made an empty streaming call under 0.6.0 may see a one-element stream instead of `null` at that call if it is replayed by 0.5.x**, and an empty stream followed by another stream of the same function replays on 0.5.x exactly as it did before this change (the next stream's chunks served to the empty call, and its function run again). Rolling back across a minor release is not a supported path; this is stated so that nobody finds it out from a workflow.
- **A cancel or a terminate sent to any run of a continue-as-new chain acts on the CURRENT run, and a cooperative cancel no longer vanishes when the run continues (cleat#4340).** `POST /api/workflows/<id>/cancel` (pre-emptive or cooperative) and `POST /api/dead-letters/<id>/terminate` addressed to a run that has continued as new used to act on that old run's own row: a pre-emptive cancel or terminate was refused as already settled (`409`) although the workflow was still running, and a cooperative cancel set a flag nothing read and answered `200`. They now act on the **end of the chain**, exactly once, and the `200` adds **`workflow_id`** (the run acted on) and **`forwarded_from`** (the run you addressed), both absent when the verb acted where it was addressed. A cooperative cancel already requested on a run that then continues is **carried to its successor**, with its reason; before, the successor started un-cancelled. A cancel that races the continue lands on exactly one run and leaves no open successor. A chain whose current run is already settled still answers `409`, and the message now names that run. **Breaking, and deliberate: a cooperative cancel (`POST /api/workflows/<id>/cancel` without `"preemptive"`) to a chain whose current run is `done` or `cancelled` now answers `409 {"detail":"state_conflict"}`, where it used to answer `200 {"status":"cancellation_requested"}` and store a request no run would ever read.** That is the rule a signal follows; a `failed`, `terminated` or `dead_lettered` current run still accepts, because an operator can reopen it and the request is then read. The pre-emptive cancel and terminate already refused a settled run and still do. A client that cooperatively cancelled `done` workflows and read the `200` as success will now see a `409`. No request body changed, and a client that does not read the new reply keys sees what it saw before. See [workflow lifecycle](docs/reference/workflow-lifecycle.md).
- **A signal sent to any run of a continue-as-new chain is delivered to the CURRENT run, and one sent to a run that can never be reopened is refused where it used to be accepted and lost (cleat#4340).** A signal is addressed to a workflow, not to a run. `POST /api/workflows/<id>/signal` to a run that has continued as new used to store the signal under that run's own id, where nothing read it, and answer `200 {"status":"delivered"}`; it now delivers it to the **end of the chain**, exactly once, and the `200` adds **`workflow_id`** (the run that now holds it) and **`forwarded_from`** (the run you addressed), present only when forwarded. A signal already stored on a run (sent, not yet read) when it **continues as new is carried to its successor**, in order, in the transaction that completes the old run; a signal that races the continue lands on exactly one run. A chain whose **current run** is `done` or `cancelled` answers **`409 {"error":…, "detail":"workflow_not_open", "status":"done"|"cancelled", "continued_to":"<run>"}`** and stores nothing (`continued_to` is present only when the run addressed had continued, and names the chain's last run). The refusal is the same under an `Idempotency-Key` and does not spend the key. A run that does not exist or belongs to another tenant is still `404`. **What to do:** a caller that relied on `200` for a run that had finished or been cancelled was having its signal dropped silently; treat `409` as "the workflow is over". A caller that held the id of an early run and signalled it no longer needs to chase `continued_to`. Inside a workflow, `SignalWorkflow` to a target that is closed for good now returns the existing not-found outcome instead of success, and a plugin sees `plugin.ErrWorkflowNotFound` (so an event-trigger awaiter registered for the run is dropped, as for a missing one). **Unchanged, with one wording change:** a `failed`, `terminated` or `dead_lettered` run can be reopened under the same id (`retry`, `re-replay`) and would then read a signal stored before the redrive, so signals to those runs, or to a chain whose current run is one of them, are still accepted and stored. The reply is the same `200`, but `status` is now `"stored"` instead of `"delivered"`, with `run_status` and a `detail` saying the run reads it only if it is retried or re-replayed; a client that compares `status` to `"delivered"` should handle `"stored"`. **Known issue (sharding, experimental):** a signal addressed to a successor by its own id can be routed to a shard that does not hold it; a signal to the first run of a chain is not affected. Whether `failed`, `terminated` and `dead_lettered` should refuse instead is cleat#4345.
- **A promise call's store failure is recorded from this version on; histories recorded before it keep answering success (cleat#4335).** An event written by an earlier version carries no failure, so a replay of one still answers success for a `create_promise`, `resolve_promise` or `reject_promise` whose store write had failed on the original run, as it always did. Only calls made after the upgrade are recorded with their outcome. During a rolling upgrade an older worker that replays a history written by a newer one also answers success for such a call, because it does not read the new field; a workflow that branches on the error from one of these calls can therefore still see the two answers differ until every worker is upgraded.
- **A replay divergence message no longer prints a request, a response or a payload; it gives each one's size and a short hash (cleat#4321).** The message is handed to the workflow and from there reaches the run's stored error, the logs and the API, and by replay time the engine holds the decrypted payload, so a run that encrypted its sensitive payloads still wrote them out in clear text in that sentence, and egress redaction could not reach text that only contains a document. The lines keep their labels (`actual request:`, `expected request:`, `actual body:`, `expected body:`, `actual input:`, `expected (cached) input:`, `expected (cached) output:`, and the `input=` of `schedule_cron`), and each value is now `[redacted: <n> bytes, sha256=<16 hex digits>]`. It covers the plain, retried and heartbeat calls, `fetch` (both the type divergence and "with a different body"), `schedule_cron` (both forms), plugin calls, and the `wait_for_event` message about an output that is not claim-shaped. Equal payloads show equal size and hash, so you can still see whether a payload changed; read what it held from the history (`GET /api/workflows/<id>/history`). Anything that parsed a body out of a divergence message must read the history instead. A run ID in a child await's message is an identifier and is still printed.
- **A history with a call recorded after a pending child await is now refused at replay instead of running that call a second time (cleat#4285).** Who is affected: **in-flight workflows whose guest ignored a child-await suspension** (a guest that swallowed the suspension and went on to make a call: Java before 0.6.0, and any SDK or guest that returns the suspension as an ordinary value or catches the exception). Such a workflow has `[a child await with an empty response, a call it made afterwards]` in its history (an `await_child` that carries an error is an answer, a failed child the guest handled, and is not pending: that history is healthy and is not refused). Before 0.6.0, when the child finished and the workflow resumed, replay left that call unread and the call ran **again**: a service call that must happen once happened twice. Now `await_child`, `await_all_children` and `await_any_child` stop at the pending record with a replay divergence, consuming nothing and running nothing: *"history written by a guest that ignored a child-await suspension before 0.6.0 (cleat#4285); replaying it would run that call a second time. Terminate or reset the workflow."* **Terminate or reset it**, as the message says: the call already ran once, and re-entering replay to skip it is a recovery tool 0.6.0 does not have. **To find them before upgrading, on PostgreSQL:** run `scripts/find-histories-with-a-call-after-a-pending-await.sql` (a test writes 1,215 history shapes through the store, decides each with the engine's own await calls AND with this SQL, and requires the two sets to be equal; a known positive is found, and a defer drain's own call, an answered or failed await, a call recorded BEFORE the await and a finished workflow are not). **What it cannot do:** run it as a role that bypasses row level security (`event_history` is `FORCE ROW LEVEL SECURITY`, and a filtered role returns nothing, which reads like "nobody is affected"); **MySQL and SQL Server: no script provided**, and it was not exercised with `--encrypt-sensitive-payloads`; it may list a drain written before cleat#1155, whose records carry no stamp. **A NAMED GAP: a bad history that was already compacted is NOT refused, and this script does NOT find it.** Compaction deletes the folded events from `event_history`, and a build before cleat#4310 did not carry the drain stamps into the state, so those records are unknown rather than stale, and refusing an unknown would fail a healthy drain. The call recorded after such a compacted pending await can still run twice, exactly as before; there is no script for them. **Narrower than "any later record" on purpose:** only a later record that is a call's *effect* (the engine's own `stoppableFirstEvents` list) counts, not an admin audit row or a delivery. **New histories are not affected:** since #4295 the host refuses the call when it is made, so nothing is recorded after a pending await. **A workflow whose child is still running at the resume also fails now, at the pending await**, where before the host refused its call and it suspended quietly until the child finished and then ran the call again. That is the same outcome reached sooner, and with no extra store read: the finished-child case is what that workflow becomes the moment the child finishes.
- **Once an execution has suspended, the host refuses every call that would start fresh work, so a guest that ignores the suspension can no longer run a service call, a plugin call, a child start or any other effect twice (cleat#4285).** A guest is told to stop when a child await, a wait, a stop or `continue_as_new` suspends the run, and some do not: an SDK returns the suspension as an ordinary value, or the guest catches the exception or discards the error. Every call such a guest then made was recorded after the pending await and ran again on resume, the worst case being an outbound service call. Those calls now run nothing, record nothing and keep the first suspension, and answer the word their own SDK decoder already recognises (the stop word; `1 << 62` for the child awaits; an ordinary error for `list_crons` and `release_lock`; the sleep's own suspend status). A defer drain is exempt when the host runs it, and when the guest runs its own only if that drain began before the suspension or the suspension is a `continue_as_new`; a guest wrapper that runs the defers AFTER a wait suspension (because the guest swallowed it) is refused like any other call. **What you may see:** a guest that swallowed a suspension used to have its later calls run, and run AGAIN when the workflow resumed (a service call twice, a recorded event after the pending await); those calls are now refused, so the service sees none of them and the history holds none. The guest gets the stop word back, which the Go SDK raises as a suspension again (measured with a guest that recovers the suspension and makes one more call; the other SDKs' handling of that answer was not measured). The host logs `a host call was made after the workflow had already suspended and was refused` naming the call; the call is then no longer made twice. A history already written by such a guest still replays as recorded; this changes only what a live segment does after it has suspended. See ABI.md, *Suspension sentinel*.
- **The record that tells a timed-out await from an answered one is written from this version on; a history recorded before it keeps the old answer (cleat#4277).** The shape that stays ambiguous is an `await_promise` event followed at the very next step by a `promise_resolved` or `promise_rejected` event of the same promise, with no `first_read` in the settlement. A replay of one still hands the await the resolution, as it always did, even when the original run had been told it timed out. **To find the runs where it could matter:** look for that pair where the settlement's `timestamp_ms` is later than the await's `timestamp_ms` plus its `timeout_ms`. A settlement recorded inside the await's own window is an answer to it and is never the other shape. The test is a superset: a wake that found the promise already settled after the await's deadline records the same pair and is not affected. Only awaits made after the upgrade are recorded with the marker. The marker is a new field of the settlement event, inside its checksum only when it is set, so no event written before this version changes its checksum. **A worker from before this change (0.5.x, or develop before it) that replays a history written after it fails with a checksum mismatch.** The marker is inside the settlement event's checksum, and every `await_promise` that finds its promise already settled records it, not only the timeout race, so ordinary runs are affected. The replay verifier is on by default (`VerifyWorkflowEvents`, wired in `cmd/cleat-worker/setup.go` with `failOnMismatch` true), and, measured on a real MySQL with the code from before this change, it refused `[await_promise, promise_resolved first_read]` written by the new code with `step 1: checksum mismatch`, where the same shape without the marker verified clean. So upgrade by stopping every worker and then starting the new version, as the rolling-upgrade known issue already says, and do not roll back to an older worker once the new one has run workflows that await promises: an older worker cannot replay what they recorded. Keeping the marker inside the checksum was a deliberate choice, since integrity coverage of the field matters more than tolerance of an older worker.
- **A replay whose `acquire_lock` or `release_lock` call names a different lock than the event recorded at that step now fails as a divergence (cleat#4211, cleat#4152).** These replays used to match on the event type alone: a call asking for lock `b` over a record for lock `a` was handed that record's answer and consumed it, so the workflow was told it held `b` while the store held `a`, and went on inside a critical section it had not entered. A workflow whose code changed which lock it takes or gives back at a step that is already in its history is now stopped at that step with a `replay divergence` error naming what was asked and what was recorded. Every event these two calls write carries the lock key, on its error paths as well as its success path, in every release from v0.3.0 to v0.5.0 (the lock calls and the stores' persist and load are byte-identical across those tags, and the key has been persisted and loaded back since v0.1.0), and it is kept through compaction and through the PostgreSQL, MySQL and SQL Server stores (round-tripped against all three), so a history written by a released version matches the code that wrote it. Nothing else about the two calls changes: `release_lock` is still never refused, including in a defer segment's body, after a shutdown and in a defer draining on a shutting-down worker, where `acquire_lock` is refused, and that is now declared on the call and no longer an entry in a list of exemptions. `set_scope` has the same gap and is the next call moved; cleat#4211 stays open for it.
- **A replay whose `create_promise`, `resolve_promise` or `reject_promise` call names a different promise than the event recorded at that step now fails as a divergence (cleat#4211, cleat#4152).** These replays used to match on the event type alone: a call asking for another promise was handed the recorded call's answer, which was success, and the recorded event was consumed as though it were the new call's. A workflow whose code changed which promise it creates, resolves or rejects at a step that is already in its history is now stopped at that step with a `replay divergence` error naming what was asked and what was recorded, instead of continuing on a history that no longer matched its code. A record without the Service/Op marker (written before cleat#4079, or by `await_promise` for an already-settled promise) is still accepted for a matching promise id. The same check is the dispatcher's rule for every call that moves onto it: each declares what identifies it, or says why it has nothing to compare.
- **A replay whose `set_scope` call names a different virtual object than the event recorded at that step now fails as a divergence (cleat#4211, cleat#4152).** The replay accepted the FIRST `scope_acquired` record at a step whatever scope it named, and adopted the scope the guest asked for on the strength of a record for another one; and when a run of failed attempts was followed by a record for another scope or another event type, it returned a bare error, consumed the failed attempts and reported nothing. A workflow whose code changed which scope it takes at a step that is already in its history is now stopped at that step with a `replay divergence` error naming what was asked and what was recorded, counted in `cleat_replay_failures_total`, with the history left unread for the call it belongs to. Every `scope_acquired` event carries the scope key, on its error paths as well as its success path, in every release from v0.1.0 to v0.5.0 (the three records are written with it in each tag, read by parsing the record literals; the key is built as `vo:<type>:<instance>` the same way in all of them, and it has been persisted since v0.1.0), and it is kept through compaction and through the PostgreSQL, MySQL and SQL Server stores (round-tripped against all three, including a run of failed attempts followed by the acquisition), so a history written by a released version matches the code that wrote it. Nothing else about the call changes: taking a scope is refused in a defer segment's body, after a shutdown and after an event that could not be written exactly as before, and clearing a scope (`set_scope` with both names empty) records nothing and is never refused.
- **A worker now holds runs on itself through a short wait by default (cleat#4162); 0.5.0 held none.** A Go, Python or C# run that sleeps, or waits on `await_signals`, for a time inside the window (about 10 s at the defaults: the larger of 10 times the estimated replay time and a 10 s floor, capped at 5 min) is held in memory and woken in place, instead of being suspended and replayed. **At the defaults only short waits are held; long approval waits are not, by design.** The memory this takes is bounded: held runs may be charged **20% of the worker's memory** (`--resident-memory-percent`, or `--resident-memory-budget-mb` above 0, which overrides it), `--resident-max-runs` (default **1024**) is a ceiling on the count, and `--memory-soft-limit` is a second guard; how the budget is derived and what each run is charged is in the cleat#4377 entries. **A worker that dies while it holds runs delays their wakes until they are reclaimed** (in the kill-while-held scenario, a run that sleeps 8 s between two effects, the second effect came 49 to 50 s after the first with a real kill at the defaults, measured three times on PostgreSQL, against 9.2 to 9.5 s with residency off; every effect still happens once; a faster reclaim for held runs is cleat#4275, 0.7.0). **To turn it off, set `--resident-max-runs 0` (or `--resident-memory-percent 0`).** The ceiling and the percentage are starting points, and tuning them on real workflows is cleat#4187. See `docs/reference/worker-config.md`.
- **`await_any_child` now replays through the step dispatcher; a replay that meets a record naming ANOTHER set of children is a divergence instead of being answered, and a guest drain that began before a suspension is no longer refused (cleat#4152, W3b).** The last of the three child awaits moved onto the dispatcher. **Two behaviour changes, each a named row in `the_child_await_move_tightens_only_these_test.go` that fails on the old code:** (1) an `await_any_child` record, answered or empty, whose child set is not this call's is now a replay divergence that consumes nothing; before, an answer recorded for another set was delivered to this call as its own, and another set's empty await was consumed and the call answered after it. A record that names no set is still this call's (the engine always records the set, so only a hand-built history lacks it). (2) the call's own "already suspended" guard is now the dispatcher's refusal, which answers the same word (`1 << 62`) but also lets through a guest's own defer drain that BEGAN BEFORE the suspension (cleat#3429), as `await_child` and `await_all_children` do since W3a; before, that await was refused. **Unchanged, and pinned by the existing table:** the child set is compared as a set in any order, the empties of one set followed by a record that is not its own still re-check the children fresh with that record left unread (so a call recorded after the empties runs again: cleat#4285, now a logged, named exemption), a resuming call still records no second empty row (cleat#3391), and the suspension word is still `1 << 62`.
- **`await_child` and `await_all_children` now replay through the step dispatcher, and a replay that meets a record naming another call is a divergence instead of being answered or re-run over (cleat#4152, W3a).** The two calls moved onto the dispatcher the other durable calls use; the events they record, their order, the checksum chain, what the guest is handed on a healthy replay, the child-await suspension word (`1 << 62`, now written down in ABI.md §2.22, ABI.md §2.23 and ABI.md §2.53) and every suspension are unchanged, and a table recorded from the old code (65 rows) passes on the old and the new. What now fails with a replay divergence naming the record: an `await_child` record, answered or still pending, that names ANOTHER child (it was consumed and handed back as this await's result, or this call's child was checked and its answer recorded over the other call's pending record); an `await_all_children` record, answered or still pending, whose run IDs are not this call's (a pending one was answered over with this call's IDs; an answered one was already a divergence, but one that consumed the record first, and so did a record of another type, which now consumes nothing). A workflow whose code has not changed since its history was recorded does not produce any of these; one whose code was edited between runs can. A record that names no child at all is still read as this call's. **Known and unchanged:** a call a guest makes AFTER a child await that returned the suspension word, when the guest ignored it, is recorded after the pending await and runs again on resume; this move keeps that (cleat#4285 tracks the fix, which comes first as a host-side refusal and then as a divergence).
- **`await_promise` now replays through the step dispatcher, and a replay that meets a record that is not its own is a divergence instead of being consumed or re-run (cleat#4152, W4).** The call moved onto the dispatcher the other durable calls use; the events it records, their order, the checksum chain, what the guest is handed on a healthy replay, and every suspension are unchanged, and a table recorded from the old code (34 rows) passes on the old and the new. Three histories that the old code accepted now fail with a replay divergence naming the record: a recorded settlement of ANOTHER promise, or a settlement the workflow made itself with `resolve_promise` or `reject_promise`, found as the FIRST record at an `await_promise` (it was consumed and handed back as the await's answer; the record that follows an await was always checked); a recorded `await_promise` naming another promise; and a first record that is none of the call's own types (the cleat#4157 class: the call ran its fresh path with the history still unread and recorded at a step that already held an event). A workflow whose code has not changed since its history was recorded does not produce any of the three; one whose code was edited between runs can. An engine with no promise store configured is the one exception to the last: it records nothing for an await, so the next call's record sits at the await's step, and it still answers the no-store error and consumes nothing, as before.
- **`plugin_call` now replays through the step dispatcher, and a replay whose record is not the call's own is a divergence that consumes nothing (cleat#4152, G3).** The call moved onto the dispatcher the other calls use; the events it records, their order, the checksum chain, what the guest is handed on a healthy replay, the re-invocation of a function whose replay policy allows it (cleat#1318), the secret-only field checks and the redaction of a failed call's recorded input, the call-guard refusal and the answer for a worker with no plugin registry are unchanged, and a table of 44 situations, recorded from the code before the move, reads byte-identically for 34 of them. Ten changed. **A divergence used to consume** the record it diverged on, so the call that owned that record lost it and the step count after the report was one past where the call started; the dispatcher reads the record and consumes nothing, so the next call at that step reads the same record and diverges again instead of running fresh. **The first line of the message changed**: a record of another type read `expected plugin_call event, got <type>.` and now reads `expected plugin_call, got <type>.`; a record for another plugin or function read `workflow called p/f but history has q/g.` and now reads `plugin_call asked for something other than the plugin_call recorded there: plugin p/f, recorded q/g.` The `actual input:`, `expected (cached) input:` and `expected (cached) output:` lines under it keep their labels, and each now carries the body's size and a short hash and not its text (see the upgrade note for cleat#4321); the redaction of a secret-only field in the live input still applies before the hash is taken. A tool that parses the first line of a divergence message, rather than the lines under it, needs the new wording. The other five changed rows are the fix recorded in the next entry.
- **`plugin_call_streaming` now replays through the step dispatcher, and a replay whose records are not the call's own is a divergence (cleat#4152, G3).** The events it records (one `plugin_call_stream_chunk` per chunk, and one synthetic finished chunk for a stream-level failure), their order, the chunks published to a live reader, the answer a guest is handed on a healthy replay, the redaction of a failed call's recorded input, the error codes and the answer for a worker with no plugin stream registry are unchanged: a table of 39 situations, recorded from the code before the move (cleat#4339), reads byte-identically for 31 of them, and the eight that changed are listed here (this change adds six rows that read the same on the old code except one, below). **Replay used to check neither the plugin nor the function a record names**, so a record for another function or plugin was served as the call's answer; it is now a divergence (`plugin stream function p/f, recorded q/g`) that consumes nothing. **A record that is not a chunk at the call's step** used to answer SUCCESS with a `null` stream and not advance; it is a divergence now. **Two adjacent streams** used to be read as one (the first replay returned both calls' chunks and the second ran its function live again, recording and publishing its chunks a second time); each run now ends at its finished chunk, so each call is answered its own chunks. A tool that watched for a divergence message on this call had none before; there is one now. **Not changed, and still wrong:** a stream that produces no chunk records nothing, so two adjacent streams of the SAME function, the first empty, are still read as one by a replay (cleat#4342). A history that ends inside a stream that never finished is answered from the chunks it recorded, as before, and the session now leaves replay on that call; and a stopping or suspended session now refuses a streaming call at the replay frontier through the dispatcher's own refusal, as it refuses any call, **including one whose history ends inside a stream: it is answered the stop word and not the recorded chunks** (a ninth changed row).
- **The heartbeat call (`cleat_call_heartbeat`) now replays through the step dispatcher, and a replay whose heartbeats or closing record are not the call's own is a divergence instead of being accepted or re-run (cleat#4152, G3).** The call moved onto the dispatcher the other durable calls use; the events it records, their order, the checksum chain, what the guest is handed on a healthy replay, the interval refusal that records nothing (cleat#4105) and every stop are unchanged, and a table of 33 situations, recorded from the code before the move, reads byte-identically for 27 of them. Six replay-divergence situations changed, and all are cases where the history does not belong to this call. **Heartbeats recorded for another operation were accepted**, because the old loop consumed heartbeats without comparing their service or operation, and the recorded result answered; a history that ended inside such a run was consumed and the call **resumed, performing a real service call**. Both are now a divergence naming the heartbeat, and no call is made. **A divergence used to consume** the heartbeats and then the record at the end of them before reporting, so the call that owned that record lost it; the dispatcher reads the run first and consumes nothing, so the step count after a divergence is the step the call started at. The divergence message is the dispatcher's text followed by the `actual request:` and `expected request:` lines the old message printed, answered in the same layout as before (error code 1, call-error code unknown, length at bits 40-63), which the guest decodes. This is also the first call declared in the durable-call result layout, and it is checked against `ABI.md` (cleat#4297). A workflow that replays a history in which a different call's records sit where a heartbeat call's should be will now fail at that step instead of silently proceeding.
- **The plain call (`cleat_call`) now replays through the step dispatcher, and a replay whose record is not the call's own is a divergence that consumes nothing (cleat#4152, G3).** The call moved onto the dispatcher the other durable calls use; the events it records, their order, the checksum chain, what the guest is handed on a healthy replay, the write-ahead intent path, the cancellation poll, the refusal for a worker presumed lost, the event cap, the hard-stop path and every stop are unchanged, and a table of 43 situations, recorded from the code before the move, reads byte-identically for 39 of them. Four situations changed, all of them a replay that diverges. **A divergence used to consume** the record it diverged on, so the call that owned that record lost it and the step count after the report was one past where the call started; the dispatcher reads the record and consumes nothing, so the next call at that step reads the same record and diverges again instead of running fresh. **The first line of the message changed**: a record of another type read `expected call event, got <type>.` and now reads `expected call, got <type>.`; a record for another service or operation read `workflow called svc.op but history has svc.other.` and now reads `call asked for something other than the call recorded there: call svc.op, recorded svc.other.`. The `actual request:` and `expected request:` lines under it keep their labels (cleat#4152's divergence-detail change restored them for the calls that had lost them), and each now carries the body's size and a short hash and not its text (see the upgrade note for cleat#4321), and `docs/troubleshooting.md` shows the new first line. A tool that parses the first line of a divergence message, rather than reading the lines under it, needs the new wording. The result word the guest decodes is unchanged in layout (error code 1, call-failure code unknown, length at bits 40-63); only the length it carries follows the message. The Prometheus series and package counters the call emits are unchanged on every situation but one, a call made after a divergence, which no longer reaches the service and so counts a second replay failure and no fresh call.
- **The retried call (`cleat_call_retry`) now replays through the step dispatcher, and a replay whose attempts or closing record are not the call's own is a divergence that consumes nothing (cleat#4152, G3).** The call moved onto the dispatcher the other durable calls use; the events it records, their order, the checksum chain, what the guest is handed on a healthy replay, the resume of a policy a crash interrupted (which keeps the first incarnation's step, and so one idempotency key), the host-retry budget and the refusal it records, the attempt ceiling, and every stop are unchanged, and a table of 44 situations, recorded from the code before the move, reads byte-identically for 37 of them. Seven situations changed. **A divergence used to consume** the failed attempts and then the record after them before reporting, so the call that owned that record lost it, and the step count after the report was up to three steps past where the call started; the dispatcher reads the run first and consumes nothing. **Attempts recorded for another operation** used to be reported as "expected call event, got call_attempt_failed", which names the record and not the mistake; they are now reported as a divergence naming the attempt and the operation it was recorded for. **A session that had already suspended** and then made a retried call whose policy was too long for the host-retry budget used to be refused for the policy **and record a `call_retry_refused` event**; it now answers the stop word and records nothing, which is what the host's refusal after a suspension (cleat#4285) is for. A workflow that replays a history in which a different call's records sit where a retried call's should be will now fail at that step with the clearer message. This is also the second call declared in the durable-call result layout, and it is checked against `ABI.md` (cleat#4297).
- **BREAKING: AssemblyScript support is removed (cleat#4023).** `cleat build --target assemblyscript`, the `@cleat/sdk` AssemblyScript package, its examples and the `assemblyscript` guest label are gone, and the engine refuses a module built with them (on `Execute`, `Replay` and `RunDefer`, whether or not it has a backend registered), with a message that says AssemblyScript support was removed and names cleat#4023. **Affected: v0.5.0 and earlier,** which shipped AssemblyScript as a supported tier-2 language. It is dropped outright, with no deprecation period, and there is no migration path: write new workflows in the [TypeScript guest](docs/tutorials/typescript-quick-start.md).
- **A run that records a refused retry policy writes a new history event, `call_retry_refused`, and a worker older than this release cannot replay such a run** (cleat#4032). A policy whose worst-case backoff exceeds the tenant's host-retry budget is refused by the host, and the guest runs it itself; nothing used to be recorded, so a replay answered from the guest's own first failed attempt and the workflow failed on the error the policy was retrying. Telling the two apart is impossible after the fact -- a host-run policy whose first attempt succeeded leaves the same lone `call` record -- so the refusing segment now records the refusal and a replay refuses again only when it finds one. **Downgrading a worker below this release diverges on any run carrying the event:** the old code expects a `call` there and reports `expected call event, got call_retry_refused`, and that is a divergence error, not a retry. The event also has compaction code 37 in the stored history; compaction is backward-compatible in both directions. Histories written before this release carry no `call_retry_refused` record and keep the old behaviour.
- **FIX: a run whose history was compacted failed on its next resume with `checksum mismatch` at its first retained step (cleat#3837).** Compaction deletes the leading event rows; verification and replay then started the first row it kept from an empty predecessor, so every compacted run that resumed with checksum verification on (the default) was failed. Compaction now records the stored checksum of the last row it deletes in the run's compaction state (`prev_checksum`, additive JSON), and verification and replay start the chain from it. **A run compacted by an earlier release has no such field.** It recovers: its first retained event is trusted as the start of its chain, so a change to that one row is not detectable, and every row after it is still checked; a warning is logged once per run. **A run that was compacted and then resumed with `--disable-checksum-verification` before this fix can keep a bad chain past its boundary:** a session chained its new events over the rebuilt prefix, which reproduces the stored chain only when every compacted event rebuilds exactly and nothing was truncated; where it did not, those events carry a wrong predecessor, fail verification once it is back on, and this fix does not repair them. The checksum is unkeyed xxHash64, so this detects corruption and says nothing about tampering. **A run that an earlier version compacted twice or more may have replayed wrong recorded results (a workflow that summed 30 signal payloads finished `done` with 1713 for a correct 1335; measured on PostgreSQL, and v0.5.0 behaves the same).** The second compaction replaced the first one's events with ones taken from the retained tail, and nothing detects it afterwards, so this fix cannot repair or identify such a run. **Fixed in cleat#3838:** a second and later compaction extends the state, so it always covers steps 0 up to the first retained step, and a run is compacted again when its retained history exceeds the threshold again.
- **SECURITY FIX (PostgreSQL, `--encrypt-sensitive-payloads` on): compaction stored decrypted event data in plaintext in `workflow_payloads.compaction_state` (cleat#3774).** **Affected: v0.4.0 and v0.5.0** (the same code; earlier releases were not checked), and develop until this fix. Any workflow with more than `--compaction-threshold` events (default 100) is compacted, and compaction copied the `request`, `response`, `error`, `signal_payload`, `child_input`, `new_input`, `plugin_input`, `plugin_output`, `promise_result` and `promise_error` of the events it compacted into that column as plain JSON (and an open child workflow's input with them), while the same fields stayed sealed in `event_history`. Anyone able to read the database or its backups could read them. MySQL and SQL Server do not offer payload encryption and are not affected. **If you are on 0.5.0 and cannot upgrade yet:** run the worker with a very high `--compaction-threshold` (for example `1000000000`) so compaction never runs; the flag has no off value, and the cost is replay speed on long histories. **That does not cover a definition that sets its own `max_history_length`:** a non-zero value there overrides the flag, so check `SELECT name, version FROM workflow_defs WHERE max_history_length <> 0;` and treat those workflows as compacting. **After upgrading to this release:** (1) new compactions are sealed like every other sensitive column; (2) a state written earlier still reads, so nothing breaks; (3) find what is left in the clear with `SELECT count(*) FROM workflow_payloads WHERE jsonb_typeof(compaction_state) = 'object';` (a sealed state is a JSON string, a plaintext one an object); (4) once every worker is on this release, run `cleatctl reseal-payloads --encryption-key-file <key>` to seal those rows in place (add `--dry-run` first to see the count; it only seals plaintext on a database a worker has run with the flag on). Repeat it until it exits 0: a value a worker changed between the sweep's read and its write is left exactly as the worker wrote it and reported as `changed since read`, with a non-zero exit, so a run that compacts while the sweep is running is never overwritten. An interrupted run is safe to repeat. **Never set `compaction_state` to NULL on a workflow that has not finished.** Compaction deleted the events it summarises from `event_history` in the same transaction that wrote the state, so for a workflow still running, sleeping or waiting this column is the only copy of that history, and nulling it makes the run impossible to replay. It is safe only for a finished workflow, which retention clears anyway. A worker whose key ring cannot open a sealed state now returns the run to the queue for one that can; any other failure to read the state returns it too, at ERROR level, instead of replaying the run without the compacted part.
- **A worker refuses to start on a database connection that is not subject to row-level security when the database holds more than one tenant, whatever `--require-auth` and `--rls-check` say (cleat#3772; PostgreSQL only).** **What stops starting on 0.6.0:** a worker whose role is a superuser or has `BYPASSRLS` (or any other reason the startup check reports: a table owner without `FORCE`, row-level security off on a table with policies, no policies at all) against a database with more than one row in `admin.tenants`, **suspended tenants counted** and dropped ones not. That includes `--require-auth=false`, which used to turn the refusal into a warning, and `--rls-check=off`, which used to skip the check; the check now runs under `off` too. A deployment that starts today on that configuration will not start on 0.6.0. **What still starts:** one tenant, including the tutorial's `--migrate-on-start --require-auth=false` on the superuser DSN, unchanged; and any number of tenants on a role that is subject to the policies. **`--migrate-on-start` on an owner DSN against a multi-tenant database now refuses**, because the owner connection is the superuser one: migrate with `--migrate-only` (or `--migrate-db` as the owner) and serve on `cleat_app`. **Fix:** connect `--db` as `cleat_app` (`ALTER ROLE cleat_app LOGIN PASSWORD '...'`) and keep the owner DSN for `--migrate-db`; the message says so and names the role and the tenant count. **`POST /api/admin/tenants` is refused on such a connection too** (`409`, with the same message), because that route creates a tenant inside the process that would then serve it; add the second tenant through a worker on `cleat_app` (which holds `INSERT` on `admin.tenants`). **`cleat-worker --create-tenant` is not refused**: it is an administrative command whose documented DSN is an owner one, so it still creates the tenant, **prints a WARNING** (exit status unchanged) that any worker already serving this database on a bypassing role is now serving more than one tenant until it restarts, and the next start on that same DSN is what refuses. **Not covered:** a second tenant inserted by direct SQL while a worker is already running does not stop that worker (cleat#3773). SQL Server and MySQL are unchanged: SQL Server's policy applies to every principal, and MySQL is single-tenant. Why: cleat#3740 shows what two tenants on a connection that applies no policy did (a run executed the other tenant's module), and `--require-auth` was the only thing between that and an operator.
- **0.5.0 to 0.6.0 is an in-place upgrade** (cleat#3735). The supported path: **stop every 0.5.0 worker, run 0.6.0's `cleat-worker --migrate-only` against the database, then start the 0.6.0 workers.** Runs in flight are resumed. **Running 0.5.0 and 0.6.0 workers at the same time (a rolling upgrade) is untested and not supported.** If rolling upgrades are wanted later, that is a new decision. **Helm users: a plain `helm upgrade` does not stop anything and succeeds silently** (the migration is a `pre-upgrade` hook, so it runs while the 0.5.0 pods are still Ready): scale the Deployment to 0 and wait for its pods to go first, then `helm upgrade` (the HorizontalPodAutoscaler switches itself off at 0 and Helm restores `replicaCount`; measured on one cluster, cleat#3758). The chart now refuses the upgrade while workers on a 0.5.x image are running, with the commands in its message; it does not fire for the tag `latest` or a digest-only image, and `upgrade.allowLiveWorkers=true` skips it. Raw Kubernetes, Docker Compose and systemd users stop their workers first as well; see `docs/operations/upgrading.md`. Tested in CI on release branches against a database seeded by the published 0.5.0 worker: PostgreSQL, SQL Server and MySQL, one CI job each (cleat#3735). Upgrading from 0.4.0 still requires a fresh database. See `docs/operations/upgrading.md`.
- **BREAKING for Python: a Python component built before this change no longer runs when it calls `await_signals` or `get_scope`; rebuild it with the 0.6.0 Python SDK** (cleat#3786). Those two imports took pointers into the guest's own memory and returned a packed word of lengths. A component host cannot write through a guest pointer, so the host wrote into a buffer of its own and discarded it, and the guest read the right number of bytes from memory nothing had touched. Measured on a real worker, v0.5.0 and the commit before the fix: a signal `go` with payload `{"approved":true}` reached the workflow as 2 + 17 bytes of `0x00` (`timed_out=False`), and `set_scope("order", "o-1")` followed by `get_scope()` raised `CallErrorNotFound (code 3)`, the length of `"o-1"` read as an error code. A workflow that returned what it received could not even finish: PostgreSQL refuses a NUL in the stored result (`result_rejected_by_store`). **So the data was never delivered, and the old call cannot be made to deliver it without changing the import**; it was changed in place rather than adding a second, as for `durable-await-promise` (cleat#3425). `durable-await-signals` is now `func(names, timeout-ms) -> result<signal-outcome, call-failure>` and `get-scope` is `func() -> scope`. **A component built against the old signatures is refused on its first `await_signals` or `get_scope` call, before the host runs it**, with an error that cites cleat#3786 and says to rebuild against cleat >= 0.6.0. Refusing before the host runs matters: it means the signal is not polled or consumed, no `signal_received` event is recorded, and the delivery stays queued for the rebuilt workflow. **What to check:** rebuild and redeploy every Python component that calls `await_signals`, `await_signals_ms` or `get_scope`; a Python workflow that already worked around the blank name by ignoring it needs no change beyond the rebuild. Python components that call neither are unaffected, and so are components in other languages (this is the Python component world's WIT only; the core-module ABI the other SDKs use is unchanged). **Runs in flight:** a run of a pre-fix Python component that reaches one of these calls again, including by **replaying** a history that already contains it, fails with the same refusal; the host does not substitute the recorded value for the guest's blank one. Such a run was already receiving NULs from every `await_signals` it had passed, so it could not have been doing what its author meant, but it will now stop rather than carry on. Drain or terminate those runs, or rebuild and redeploy before upgrading the worker.
- **Python: a workflow that returns a `str` now has a JSON-quoted `result` on PostgreSQL, the same as MySQL** (cleat#3807). The Python entry JSON-encodes its return value, so a returned `str` is stored as a JSON string; PostgreSQL used to serve it with the quotes stripped and now serves it as stored. **Before:** `return "yes"` read back `yes` from `GET /api/workflows/:id`. **After:** it reads back `"yes"`. **What to check:** a client that read a Python workflow's string result as bare text must now unmarshal the JSON. A Python workflow that returns a dict, list or number is unchanged, and so is every Go workflow. Not a rebuild: this is in the worker, so no Python component needs rebuilding for it. See the Changed entry for the fix itself.
- **BREAKING for Python tests: `CleatTestHarness.sleep`, `.await_signals` and `.await_promise` now take SECONDS, as `HostCalls` does** (cleat#3820). They took milliseconds, so the same `h.sleep(5)` that sleeps 5 s on a worker advanced the harness clock 5 ms, and a test whose assertions depended on elapsed time was off by 1000×. **A positional millisecond value cannot be told from seconds**, so `h.sleep(5000)` in an existing test now advances the clock 5000 s: a test that asserts on `now_ms`, or on whether a signal due at a given time arrived inside a wait, will fail; one that asserts on neither will keep passing and stop meaning what it did. Change such a call to `h.sleep_ms(5000)` (or `h.sleep(5)`). The keyword names `duration_ms=` and `timeout_ms=` on the three methods are refused with a `TypeError`. The harness also gains `sleep_ms`, `await_signals_ms` and `await_promise_ms`, which raised `NotImplementedError` under it, and `call` now accepts `timeout_ms=` (it raised `TypeError`). Test code only: nothing about a deployed workflow changes.
- **Retention now covers every tenant a worker serves, not only the worker's own (cleat#3572).** The first sweep after you upgrade (a sweep runs at startup, then every 24 hours) deletes history of other tenants that was never deleted before: with the default `--retention-days 30`, every other tenant's event history of failed runs older than 30 days. It cannot be undone. When the workers of one deployment run different retention flags, the shortest window wins for every tenant they serve. See Changed, "Retention now covers every tenant".
- **SQL Server compares workflow names exactly after migration `011` and the plugin steps `event-triggers` 11, `scheduler` 4 and `jobqueue` 6 (cleat#3635, cleat#3641).** `Acme.checkout` and `acme.checkout` become two workflows, as on PostgreSQL. **Before you upgrade:** the migration refuses, changing nothing, if an instance, route or tag matches its definition only by case, or a schedule's `def_name` does; rename the rows it names and run it again. Run it in a maintenance window: it holds schema locks until it commits. The plugin steps alter `NVARCHAR(MAX)` columns and are not metadata-only, about 9 to 17 s per million `task_queue` rows on the one machine measured. They run under `--migrate-only`, and a worker started without it on a database with them pending refuses. See Changed, the two SQL Server workflow-name entries.
- **MySQL compares workflow names exactly, in case and accent, after migration `012` and the plugin steps `event-triggers` 12, `scheduler` 5 and `jobqueue` 7 (cleat#3640, cleat#3658).** It needs MySQL 8.0.17 or later. **Before you upgrade:** the migration refuses, changing nothing, if an instance, route or tag has no definition of exactly that spelling, or a schedule reaches its definition only by case or accent; the Changed entry has the query that lists them. MySQL cannot roll a migration back, and the conversion is a table copy that blocks writes (reads continue) for its whole duration, so **stop the workers first**; if it stops part-way, run it again. The plugin steps are table copies too: 16.6 s for 1,000,000 `task_queue` rows, measured. See Changed, the two MySQL workflow-name entries.
- **Helm chart: the Deployment no longer sets `spec.replicas` while `autoscaling.enabled` is true, the default (cleat#3761).** With autoscaling on, `replicaCount` is no longer used: set `autoscaling.minReplicas` to the floor you want. **After the 0.5.0 to 0.6.0 stop-first upgrade, with autoscaling on, always run `kubectl scale deployment/<name> --replicas=<autoscaling.minReplicas>`:** under Helm 4's default server-side apply the upgraded Deployment is otherwise left at 0 (at 1 under client-side apply). See Changed, "Behaviour change (Helm chart)".
- **Redaction moved to where data leaves the system (cleat#3581, cleat#3584).** Workflow inputs, signal and update payloads and recorded events are now stored and delivered as sent. The data-plane routes (`GET /api/workflows/{id}`, the lists, `/query`, `/promises`) return them as stored unless asked with `?redact=true`, which the dashboard does; the history, events and stream routes and `cleatctl debug` and `replay` output stay redacted. Rows already stored redacted stay redacted. A deployment that puts credentials in workflow inputs now holds them in `event_history`, so **do not put credentials in workflow inputs: send them through the secrets mechanism (`docs/how-to/use-secrets.md`)**, and turn on payload encryption (PostgreSQL only: `--encrypt-sensitive-payloads` with `--encryption-key-file`) if workflow data can carry secrets. See Changed, "redaction happens where data leaves the system".
- **A run that ends on its workflow deadline now records `error_code` `timeout`, not `unknown` (cleat#3752).** Anything that matches `error_code = 'unknown'` to find deadline expiries must match `timeout`. Status, retry and routing are unchanged. The error message of a run stopped mid-execution by the deadline now reads `execution timed out` where it read `execution failed`. See Changed.
- **Four gauges now report the sum over every tenant a worker serves, not the worker's own tenant (cleat#3572):** `cleat_workflows_stuck`, `cleat_event_history_row_count`, `cleat_concurrency_keys_total` and `cleat_concurrency_keys_expiring_soon`. Dashboards and alerts that assumed the default tenant alone will see the total. There is no per-tenant label. See Changed.
- **`cleat vet` can now exit 1 where it used to print OK (cleat#3524).** It makes the same two refusals as `cleat build`: a `//cleat:exposure` declaration that names two classes or an unknown class, and, under `--channel frozen`, a child workflow start whose name is not a constant. A CI step built on `cleat vet` may start failing on a package `cleat build` already rejected. `--channel` defaults to none; pass the channel you build with. See Changed.
- **A request authenticated by a tenant API key now has the subject `key:<key id>` (cleat#3623).** The audit log's `user_id`, a library install's `installed_by` and a plugin-dependency override's actor now read `key:<key id>` where they read nothing. Anything that parsed those columns as an email or as empty must accept that form. See Changed.
- **A wait for an event now re-checks for a missed wake at most every 5 minutes, not every 6 s (cleat#3806).** A wait's history grows by about 24 events an hour instead of about 950. The cost: a wake whose delivery failed (the publisher stopped between storing the event and signalling the waiter) can take up to 5 minutes to be noticed. The publisher now retries a failed signal twice before giving up. See Changed.
- **A deploy and a library install now refuse a definition or bundle whose `plugin_deps` name a plugin no worker has ever registered (cleat#3600).** The refusal is `422` on `POST /api/definitions` and `POST /api/libraries/{library}/install`, and a non-zero exit from `cleatctl deploy workflow`, `deploy-workflow` and `cleat deploy`; nothing is written. "Registered" means some worker recorded the plugin's name at startup (migration `008`), and the registry starts empty: **a first deploy that names a plugin must come after a worker carrying it has started once, or pass `--allow-missing-plugins`** (`allow_missing_plugins: true` in the REST body; deploy only, an install has no override). An override is recorded in `admin.plugin_dep_overrides`. A definition that declares no `plugin_deps` is unaffected. See Added, "A deploy and a library install now refuse".

### Added
- **`cleat vet --lang python` and `cleat build --target python` now warn about a standard-library import that only happens when the workflow runs (cleat#4266).** componentize-py keeps only the standard-library modules that were imported while the component was being built, so `import csv`, `difflib`, `textwrap`, `pprint` and most of the rest of the standard library, imported inside a function, raised `ModuleNotFoundError` at run time and not at build time. Two new warnings, which never refuse a build and never change the exit status: **PY014** flags a standard-library `import` inside any function, and **PY015** flags the calls measured to import a module on first use (`strptime` needs `_strptime`, `Counter.most_common` needs `heapq`, and the `cp1252`, `shift_jis`, `iso-8859-15`, `utf-8-sig` and `idna` codecs need their `encodings` module), each naming the module to import at the top level of the workflow module. Codecs and calls that were not measured are not flagged.
- **A run held through a signal wait (`await_signals`) now resumes when its signal arrives, instead of being suspended and replayed (cleat#4162): within milliseconds on PostgreSQL (the worker's `--notify-channel` listener nudges held waits on each NOTIFY, at most one recheck per 50 ms per held run, since that channel carries every dispatch wake-up) and within one `--poll` interval on MySQL and SQL Server, which have no NOTIFY.** Residency is ON by default (`--resident-max-runs`, default 1024, is a ceiling on the count and the memory budget normally binds first; 0 turns it off). A held signal wait asks the store whether its signal has arrived once straight after it is held and then every `--poll`, on PostgreSQL, MySQL and SQL Server alike. **At the defaults only short request/reply waits (a timeout up to about 10 s) are held; long approval waits are not, by design.** A signal that lands just before a held run is sent back is not lost: the release wakes the run at once. Each check is counted by the new `cleat_resident_rechecks_total{kind,result}`. Promises, children and updates are not held yet.
- **A worker can hold a run on itself through a durable sleep that is due soon, instead of suspending it and replaying it later (cleat#4162). It is ON by default (held runs may be charged 20% of the worker's memory, `--resident-memory-percent`, and `--resident-max-runs` is a ceiling of 1024 on their count; set either to 0 to turn it off)**, and neither number is a measured optimum: 1024 is the largest count the scheduler was measured at, and tuning both on real workflows is cleat#4187. **If a worker dies while it holds runs, their wakes are delayed until the runs are reclaimed: in the kill-while-held scenario (effect A, an 8 s sleep, effect B), with a real kill at the defaults and the surviving worker's reaper already running, the second effect came 49 to 50 s after the first in three runs on PostgreSQL, against 9.2 to 9.5 s with residency off, and every effect still happened exactly once. That is consistent with the reclaim window (about 47 s at the default `--heartbeat`, from its formula) plus a reaper tick, which is derived, not measured. The runs did not sample where in the heartbeat and the tick the kill fell, so expect up to about 10 s more (derived, not measured); a reaper on a worker that has only just started also waits out its start-up grace; MySQL and SQL Server were not measured. A faster reclaim for held runs is cleat#4275, 0.7.0.** A held run is sent back, and not resumed, when its wait ends and the store no longer has it assigned to this worker (terminated, cancelled or reclaimed while held) or that cannot be established, so a run that is terminated while held cannot act when its timer fires before the next heartbeat. When it is on, a Go, Python or C# guest's `sleep` whose deadline is inside the window keeps its instance and wakes in place when the timer fires, with no claim, no instantiation and no replay; a sleep that is refused for any reason (a language with no measured memory figure, a deadline beyond the window, the run limit or the memory budget reached, the worker over `--memory-soft-limit` or draining) suspends exactly as it always has, and a worker that starts to drain, or reaches its memory hard limit, sends every held run back. New flags: `--resident-max-runs`, `--resident-memory-percent`, `--resident-memory-budget-mb`, `--resident-window-floor`, `--resident-window-cap`, `--resident-replay-multiplier`, `--resident-replay-fixed` and `--resident-replay-per-event`, and four metrics: `cleat_resident_runs`, `cleat_resident_parks_total`, `cleat_resident_refusals_total` and `cleat_resident_evictions_total`. **Limits to read before relying on it:** only Go, Python and C# guests (not Java, Rust or JavaScript) and only durable sleeps and signal waits are held so far; the Python and C# figures are measured on arm64 only; the compiled component is not charged to the budget (the worker's code cache holds it whether or not anything is held), and a hold never outlives its code's cache entry: when the cache evicts a module or component, every held run of it is sent back (promises, children and updates are not held yet); the memory charged per held instance is a measured estimate by language (a guest after it had allocated and dropped 256 MiB), rounded up, and it does not count live data or real workflows (cleat#4377); a held run's wall-clock limits (`--wasm-wall-clock-ceiling`, `--max-workflow-duration`) and its execution fence are paused for the hold and start again at their full duration when it ends, as the next segment of a suspended run's would, so the held time is charged to none of them and the work after the wake gets a full segment (measured on real wasmtime: work 300 ms, a 300 ms wait and work 300 ms under an 800 ms ceiling suspends at the wait with residency off and completes in about 904 ms with it on); a wait whose limit has already ended, or that is due within 100 ms of a deadline that cannot be paused, is not held, and a cancel or terminate ends a held run at once; every `--resident-*` flag is validated at boot even when residency is off; a held run keeps one OS thread, which was measured to about 1,000 held instances and no further; and the multiplier (10x), the window floor (10 s) and cap (5 min) are a starting point and are not measured, so the defaults are deliberately conservative and tuning them on real workflows is cleat#4187. See `docs/reference/worker-config.md` and `docs/design/resident-suspended-runs.md`.
- **C# is a tier-2 language (cleat#4080).** `cleat build --target csharp` builds a C# workflow into a WebAssembly component that runs on the engine's wasmtime backend, with a determinism vet (`cleat vet --lang csharp`), an SDK covering every host call but the one no SDK has, conformance components driven through the real engine, and a quick start (`docs/tutorials/csharp-quick-start.md`) whose example is built and run by a test. Tier 2 means the C# tests must run and pass: a failure not on the (currently empty) known-failures list in `tiers.yaml` fails the required Tier 2 Gate. **Not claimed:** a C# workflow on a real `cleat-worker` against a database, MySQL and SQL Server, a NuGet package (the SDK is a source package imported from a checkout), or typed plugin clients. The toolchain is a prerelease, pinned by digest. See `tiers.yaml`, entry `sdk-csharp`, for the claim and its open items.
- **`cleat build --target csharp` and `cleat vet --lang csharp` now run a determinism vet (tier 2, IN DEVELOPMENT, NOT SUPPORTED; cleat#4080, C# PR 6 of 7).** It refuses what a component cannot run or cannot replay: `Task.Run`, `Task.Factory.StartNew`, `Task.Delay`, a blocking `.Wait()`, `new Thread`, `Thread.Sleep`, `Stopwatch`, `Environment.TickCount`, `RandomNumberGenerator`, `File`/`Directory` and `HttpClient` (which makes the whole component fail to instantiate). Every rule is backed by a measurement on the real engine (`tests/csharp/determinism_probe_test.go`), which is also why `DateTime.UtcNow`, `Random` and `Guid.NewGuid()` are NOT refused: they replay. A catch that can swallow `CleatSuspendException` is a warning. Pure Go, runs before the toolchain is looked for; exit 0 clean, 1 a finding, 2 the vet could not read the project. It reads source by spelling with no type information, so aliases, reflection and delegates are invisible. The C# README said `DateTime.UtcNow`, `Random` and `Guid.NewGuid()` were not replayed and that `Task.Yield` throws; both were wrong and are corrected.
- **`cleat build --target csharp` (tier 2, IN DEVELOPMENT, NOT SUPPORTED; cleat#4080, C# PR 2 of 7).** It builds a C# project to a Component Model component in a digest-pinned .NET SDK container, so it needs docker and downloads the toolchain on the first build. The container is linux/arm64 on an arm64 host (about 6 s warm, 51 s cold) and linux/amd64 otherwise (about 49 s warm, 93 s cold, emulated on Apple Silicon); both produced the same bytes for the test project. Every package it restores is checked against `packages/cleat-csharp/toolchain.packages.tsv` by sha512 and the wasi-sdk archive by sha256, and a build that downloads its own wasi-sdk is refused. The build refuses a missing or malformed `obj/cleat-entry-points.txt` and always stamps `cleat.metadata` with the language `csharp` and the entry points, writing no artifact if it cannot (an unstamped C# component is detected as Python). Exit 0 built, 1 the project was refused, 2 UNMEASURED (docker, network or a pin failed). No SDK exists yet, so no workflow can use it; this is not a support claim.
- **The TypeScript guest has `TextEncoder` and `TextDecoder`** (cleat#3829). Neither existed before (Javy 9.1.0 defines neither), so a library that reached for one failed with `ReferenceError`; the shim implements **UTF-8 only**, and says so rather than guessing: a valid WHATWG label for another encoding (`utf-16le`, `windows-1252`, …) throws `RangeError` naming cleat#3829, and a label WHATWG does not define throws `RangeError` worded like Node's. `TextDecoderStream` and `TextEncoderStream` stay **undefined** rather than becoming throwing stubs, so a library's feature detection sees the truth. Verified against Node — 91 cases comparing VALUES, not accept/refuse: lone surrogates encode to U+FFFD (`EF BF BD`) rather than WTF-8, a BOM is dropped unless `ignoreBOM`, a BOM split across two `stream: true` chunks is still dropped, `fatal: true` raises on invalid input, and `encodeInto` reports the read (UTF-16 code units) and written (bytes) counts Node does. See `packages/cleat-ts/DIVERGENCES.md` rows 3, 7 and 8.
- **Waiting for a webhook is one typed call in Go: `webhookingest.AwaitWebhookWaiter.WaitFor(h, input, timeout)`** (cleat#3794). It is typed access to `h.WaitForEvent`, the engine's single host call for the claim, suspend, re-claim loop (deadline from the durable clock, so a replay computes the same one), and keeps the wake signal's name (`__evt:<type>`) out of the caller's code. `examples/order-lifecycle`'s `awaitPaymentConfirmation` goes from 32 code lines to 13, and from five attempts of six seconds that were two constants to a `paymentWindow` argument. New: `cleat.PluginFunc.WithWake`, `cleat.PluginFunc.WaitFor`, `webhookingest.DefaultEventType`. **A timeout is an error, not a flag**, as `h.WaitForEvent` reports it (text `wait_for_event: no event for <plugin>/<function> within <n>ms`); a zero or sub-millisecond timeout is refused. **A package-level helper that makes a host call on a workflow's behalf is invisible to the build** (it is found by looking for the call in the workflow's own source): one written that way compiled clean and failed every run with a nil pointer, so `WaitFor` is a method on a `cleat` type and is listed in `analyzer.sdkDurableHelpers` and `wasm`'s `sdkHelperImports`. Measured on a real worker against the example with and without the change: an event arriving while waiting, a webhook for a different order (does not release it), a worker restarted mid-wait, and no webhook (compensates after the window). The Python equivalent is not here. **A long wait is affordable, and its history still grows:** while no event arrives the engine re-checks the claim after 6 s, then 12 s, doubling to a cap of 5 minutes, and records two history events each time. Measured on real workers over 62 minutes with no event: 34 events in the first hour and about 24 an hour once past the first few minutes (cleat#3806), against about 950 an hour at a constant 6 s.
- **`?state.<key>=<value>` now works on a deployment that seals `query_state` too, over a window of recent runs** (cleat#3775, part 2 of 2). With `--encrypt-sensitive-payloads` the database cannot match a key in ciphertext, so part 1 answered `422`. The worker now decrypts the tenant's most recent N runs and matches in Go, where N is the new `--query-state-search-window` (default 5,000, at most 50,000, `0` turns it off and restores the `422`, now naming this flag; the default and the ceiling are extrapolated from measurements at 1,000 and 2,000 runs). **It is a window, and the response says so**: `X-Total-Count` counts matches inside it, and `X-Query-State-Window`, `X-Query-State-Scanned`, `X-Query-State-Window-Exhausted` and `X-Query-State-Unreadable` say how much it covered, so "no match" with `Exhausted: false` means there is no such run and with `Exhausted: true` means only that it is not among the most recent ones. The dashboard says the same in words. This decrypts nothing the API does not already decrypt (`GET /api/workflows/{id}/query` does it per run); it is for the caller's own tenant. PostgreSQL only; a sharded deployment that seals still gets the `422`. See `docs/how-to/find-a-run.md`.
- **`GET /api/workflows` can find a run by a value it published: `?state.<key>=<value>`** (cleat#3775, part 1 of 2). `?state.order_id=123` selects the runs whose published state (`SetQueryState`) contains that pair; up to 4 pairs, ANDed, with key and value matched exactly and case-sensitively on every database, composing with the existing filters and paging. It is **unindexed by default** and scoped to the caller's tenant (on PostgreSQL the statement names the tenant itself, so it holds on a connection that bypasses row-level security too). A deployment started with `--encrypt-sensitive-payloads` stores `query_state` as ciphertext and answers **422** naming that flag instead of an empty list; searching such a deployment is part 2. On PostgreSQL the filter is written as `query_state @> …::jsonb`, so an operator who searches very large tables often can add `CREATE INDEX CONCURRENTLY idx_payloads_query_state ON workflow_payloads USING gin (query_state jsonb_path_ops)` with no code change; it is **not** in the baseline, because on a measured write mix it cost about a fifth of throughput and made four updates in five non-HOT. The dashboard's Workflows page has a `key=value` box. See `docs/how-to/find-a-run.md`.
- **Helm chart: a guard refuses an upgrade from 0.5.x while 0.5.x workers are running** (cleat#3758). A plain `helm upgrade` from 0.5.0 migrated the schema under running 0.5.0 workers, then rolled the workers beside the new ones, and printed `Upgrade complete`. `templates/upgrade-guard.yaml` reads the live Deployment before any hook runs and fails the upgrade with the commands to stop the workers. New value `upgrade.allowLiveWorkers` (default `false`) skips it. Limits: not for the tag `latest` or a digest-only image, not for pods still terminating, and silent under `helm template`, `--dry-run` and GitOps renderers. Temporary: removed after 0.6.0 (cleat#3759).
- A tenant key can now read what its tenant has installed and what is published (cleat#3627, follow-up to #3540). `GET /api/library-installs` returns `{"installs": [...]}`: the caller's own rows, each with `library`, `bundle_version`, `installed_at` and `installed_by`, ordered by library, `[]` for none. `GET /api/libraries` (optionally `?library=<name>`) returns `{"bundles": [...]}`: the published catalogue `cleatctl library list` reads, newest first within a library, each bundle with its members' `name`, `version`, `wasm_sha256`, `wasm_length` and `exposure`, never their bytes. Before them a service holding only a tenant key (backendkit, clew-service) could not ask either question without a database handle; both paths were a 404 for it. **The installs list is the caller's tenant only**: the store reads it through the tenant-scoped transaction and also names the tenant in the `WHERE`, and the test installs a different bundle for each of two real tenants on PostgreSQL and SQL Server and asserts neither sees the other's. The catalogue is the same for every tenant (any tenant may install any published library), goes through the install's entitlement hook once per library so it never lists what the install would refuse, and does **not** say who published a bundle (`cleatctl library list` still does). A sharded deployment and MySQL answer 501, like the install. New: `engine.LibraryInstallLister`, `engine.LibraryCatalogue`, `backendkit.Client.InstalledLibraries`, `backendkit.Client.PublishedLibraries`, `backendkit.ErrLibraryReadUnsupported`. No schema change, no new scope.
- An operator can mint a recovery key for a tenant that has locked itself out (cleat#3578): `POST /api/admin/tenants/{tenant}/recovery-key`, with the tenant's id typed back in `X-Confirm` and a mandatory `{"reason": …}`. **Admin-scoped operator keys only**; a provision-scoped key and a tenant key get `403` (whether a provisioner may recover the tenants it created is an open question). It mints a **provisional** key (15 minutes) and only for a tenant with **no live key**, decided in the transaction that mints under the tenant's row lock, the lock `POST /api/keys` takes: a tenant that can still act for itself gets `409 tenant_has_live_keys` and nothing is written, so does a suspended one (`409 tenant_suspended`), and an unknown or dropped one is `404`. The reply carries the secret once with `Cache-Control: no-store`; the tenant mints a permanent key with it and revokes it. The reason is recorded in the audit row on **the tenant's own chain**, hash-covered, beside `operator:<key id>`, and must not contain an API key or a standalone run of 64 hex digits, the shape of a session token (cleat#3669, #3671): a `400` that does not repeat the reason. The second rule also refuses a sha-256 digest, which is the same bytes and which no pattern can tell apart, so cite a digest by its first 12 digits. The secret is in neither the audit row nor the log. **This does not stop an admin recovering a tenant that revoked its keys on purpose**, and the route makes that reachable over HTTP, as `cleat-worker --generate-api-key` already is for a shell: see `docs/operations/admin-api.md`. Also new: `auth.NoteAuditMetadata`, the first use of the audit row's metadata column. Measured on PostgreSQL and SQL Server: eight concurrent recoveries on a keyless tenant win exactly once, and a recovery never overrides a tenant that holds a key while it mints another; the race tests pass 30 of 30 runs and fail 30 of 30 on a mutant that reads the tenant without the lock. No migration.
- A webhook request now carries `X-Webhook-Delivery: <delivery id>` (cleat#3621). The `notifications` plugin sent `X-Webhook-Event` and `X-Webhook-Signature` and nothing that named the delivery, so a receiver could not tell a retry, or a redelivery after cleat#3612, from a new event except by reading the payload; a receiver whose payload has no id of its own had nothing to dedupe on. The value is the `id` that `GET /webhooks/{id}/deliveries` returns for that delivery, the same on the first send, on every retry and after a redelivery, and different for a different delivery. **It is not signed**: `X-Webhook-Signature` is still the HMAC-SHA256 of the body alone, so no verifier changes; a receiver that needs the id authenticated can put it in the payload it sends. Measured before the change with a real receiver on PostgreSQL and MySQL: the header was empty on all ten requests (three attempts of one delivery, a failed-for-good delivery and its redelivery, on each). No schema change.
- `backendkit.Client.InstallLibrary(ctx, library, bundleVersion)` installs a published workflow library bundle into the tenant the client's key belongs to (cleat#3540, PR 4; wraps `POST /api/libraries/{library}/install`). Every refusal is matchable with `errors.Is`, each as itself and no other: `ErrLibraryBundleNotFound` (404), `ErrLibraryDefinitionCollision` (409), `ErrLibraryPluginsUnmet` (422), `ErrLibraryInstallBadRequest` (400), `ErrLibraryInstallForbidden` (403) and `ErrLibraryInstallUnsupported` (501: a sharded deployment, cleat#3606, and MySQL answer that by design), and any 404 *without* the worker's new `detail: "library_bundle_not_found"` code is `ErrLibraryRouteMissing`: the worker answers every unmatched `/api/` path with a JSON 404 of its own, so a worker without the route is indistinguishable from a missing bundle by status or shape, and only that code says the install handler ran. The 422 is an `*UnmetLibraryPluginsError`, which `errors.As` reaches and which carries the list of plugins to deploy; when the worker's reply is longer than the 4096 bytes the client reads, `Truncated` is true rather than the list silently coming back empty. Every refusal also still satisfies `errors.As` for `*UpstreamStatusError`. The one worker change is that code, added to the install route's bundle-not-found 404. No `engine` import. Tenant-facing routes to list installed libraries and the published catalogue are cleat#3627.
- A publish now refuses a library when any tenant already holds workflow names under its prefix (cleat#3629, part 3 of 3). `cleatctl library publish` fails with `ErrLibraryPublishRefused` and lists each tenant and name with the versions it holds, so the operator renames them first; nothing is written. On a sharded deployment every shard is asked before any is written, so a clash on a later shard leaves no earlier shard published, and each shard asks again under its own lock. This replaces the "grandfathering" part 2 described for the publish side: rows already under a prefix stay possible only for a library published before part 2. The rows an install itself wrote do not count, so publishing the next bundle version of an installed library is not refused. **Migration `010` (PostgreSQL and SQL Server, none on MySQL) adds the reader**: a `SECURITY DEFINER` function on PostgreSQL and an `EXECUTE AS OWNER` procedure on SQL Server, executable by `cleat_library_publisher` alone, returning only (tenant, name, versions) for the names under a prefix; the publisher still cannot read a tenant's rows. **It answers only for a library prefix** (a library name, then one `.`): called directly with `''` or `z` it refuses, so the publisher cannot list names it has not guessed. A library-shaped prefix is still answered for (the publisher is an operator credential): the check stops guessing-free listing, it does not make the publisher unable to enumerate. **It reaches the tenants in `admin.tenants` plus the default tenant**: SQL Server's tenant filter has no cross-tenant bypass, so the procedure sets the session context for each in turn and puts the caller's back; a PostgreSQL reader whose owner bypasses row-level security reads every tenant directly. A tenant with workflow rows and no `admin.tenants` row is not seen on SQL Server, or on a PostgreSQL reader whose owner does not bypass row security. Run the migrations before publishing with a worker that has this change.
- A published library's name prefix is now reserved (cleat#3629, part 2 of 3). A tenant's own deploy of any name starting with `<library>.` is refused at any version, on PostgreSQL and SQL Server, through `POST /api/definitions` (`409`), `cleat deploy --db`, `cleatctl deploy workflow` and a sharded deployment (where one shard holding the library refuses the deploy for all of them before any is written); and an install is refused (`409`, naming the names) when the tenant already holds its own workflows under the prefix. This closes the shadowing measured in cleat#3629, where a tenant's own `X@2` was run in place of an installed `X@1`. A row a tenant already holds under a prefix (possible only for a library published before this change) is not touched: it keeps running, and a later deploy or install is refused. Making a publish refuse such a clash up front is part 3. The prefix is compared in SQL with each database's own equality, which is exact on both (SQL Server's names became case-sensitive with migration `011`, cleat#3635), so `ACME.checkout` is not under the `acme.` prefix. A deploy takes a shared lock over the set of library names and a publish an exclusive one, held to commit, so a deploy and a publish can no longer both succeed under one prefix. MySQL has no libraries and takes no check. **Migration `009` (PostgreSQL and SQL Server, none on MySQL) adds the function the deploy check asks** (`library_owning_prefix`, `SECURITY DEFINER` on PostgreSQL and `EXECUTE AS OWNER` on SQL Server): SQL Server's `cleat_admin` login, which `cleatctl` and the cross-tenant tooling deploy through, has no right to read the library schema, so the check cannot select from it (PostgreSQL's per-tenant roles can, and nothing failed there), and the function answers only which library, if any, owns the name it is given. Run the migrations before deploying a worker that has this change.
- A workflow library's members must be named `<library>.<name>` (cleat#3629, part 1 of 3). `cleatctl library publish` refuses a member whose stamped `workflow_name` does not start with the library's name and a dot, or has nothing after the dot, naming the prefix and a name that would pass; the prefix is case-sensitive. A library name can no longer contain a `.`, because it would make two libraries' prefixes overlap. No released version has libraries (v0.5.0 has no install route), so nothing already published is affected. The refusals this prefix exists for, a tenant's own deploy under a published prefix and an install over a tenant's own names under it, are parts 2 and 3: they are part 2, and a publish over names a tenant already holds is part 3.
- A failed webhook delivery can be sent again (cleat#3612). `POST /webhooks/{id}/deliveries/{delivery_id}/redeliver` puts one **`failed`** delivery of that webhook, in that tenant, back to `pending` with `attempt_count = 0` and `next_attempt_at` stamped by the database clock, so the next sweep sends the same payload with the same signature, and returns the row. Anything else is refused and left as it was: a `pending`, `retrying` or `delivered` delivery is a **409** naming its status (a resend would send twice), a webhook that is **disabled** is a 409 (the sweep does not send for it, so the delivery would wait unsent), and an unknown delivery, another webhook's delivery, another tenant's webhook or a deleted webhook is a **404**. The resend is recorded on the delivery: `redelivery_count`, `last_redelivered_at` and `last_redelivered_by` appear in `GET /webhooks/{id}/deliveries`. `last_redelivered_by` is the identity authentication resolved for the request and is **absent when none was**, which is the usual case for an API-key caller; the resend still goes through. One delivery at a time: a bulk form is a separate change. New plugin migration 9 adds the three columns on PostgreSQL, MySQL and SQL Server. Pinned with a real receiver, a real sweep and the real routes on all three dialects. This is what allows 400 to be revisited as a permanent refusal (cleat#3611).
- A workflow library can be published to every shard of a sharded deployment (cleat#3597). `cleatctl --db <admin-shard-publisher-dsn> library publish ... --replicate-to <shard-publisher-dsn>` (repeatable, in the worker's shard order, each with that shard's own publisher login) writes the bundle to the **admin shard first**, where a failure changes nothing anywhere, and then to every other shard; one failing does not stop the rest. There is no transaction across databases, so a publish can reach some shards and not others, and **running the same command again completes it** (every write is idempotent: a shard that already holds the bundle is left as it is). A shard that already holds *different* content under the same key refuses, published content is immutable, and the error says a re-run does not repair that. Every extra DSN is opened and pinged before the first write, so a mistyped or unreachable shard is found with nothing changed, and no connection string's user or password is printed. The same fan-out discipline as workflow definitions (`engine/sharded_store_defs.go`). **Not changed:** a sharded worker still answers `501` to a library install and to tenant provisioning, drop, suspend and resume, by design for now (serving many tenants on a sharded worker is not part of 0.6.0); the install's 501 message now says that, and `worker-config.md` documents that the first shard in `--shards-file` is the admin shard and what it holds today. Tested on two kinds of real database, three scratch databases each, including a partial failure and its repair.
- A deploy and a library install now refuse a definition or bundle whose `plugin_deps` name a plugin no worker has ever registered (cleat#3600). The refusal is `422` on `POST /api/definitions` and on `POST /api/libraries/{library}/install`, and a non-zero exit from `cleatctl deploy workflow`, `deploy-workflow` and `cleat deploy`; it names every missing plugin and which declaration named it (the WASM binary's embedded `plugin_deps`, the definition's own, or both, or for an install the library member), and it writes nothing. "Registered" means some worker recorded the plugin's **name** at startup in a new table, `admin.registered_plugins` (migration `008`, all three dialects), which nothing deletes from, so a deploy does not fail across a rolling restart; it is not a version check and not a liveness check, and the claim-time check in the worker is unchanged. **A first deploy that names a plugin must now come after a worker carrying it has started once, or pass `--allow-missing-plugins`** (`allow_missing_plugins: true` on the REST body; deploy only, an install has no override). **An override is recorded as well as logged**: a row in the new append-only `admin.plugin_dep_overrides` (tenant, definition, who, the missing names) is written before the definition, the deploy is refused if that row cannot be written, and the field changes only the deploy that carries it. A definition that declares no `plugin_deps` is unaffected, and nothing the repository ships declares any. `cleatctl deploy` carries the previous version's `plugin_deps` forward, so a redeploy is refused when one of those plugin names has not been registered by any worker **since migration `008` was applied to that database** (a plugin that registered once stays registered, even after it is retired).
 **UPGRADE NOTE: the registry starts empty, and only a worker running this version writes to it** (an older worker writes nothing, and `admin.workers` has no plugin column to backfill from). So from migration `008` until the first upgraded worker starts, every deploy or install that declares `plugin_deps` is refused. Upgrade at least one worker before deploying definitions that declare `plugin_deps`, or pass `--allow-missing-plugins` (deploy only; an install has no override). During a rolling upgrade an older worker still claims and releases runs exactly as before: the claim-time check against the claiming worker's own plugins is unchanged and the registry plays no part in it.
- The operator can publish and list workflow library bundles (cleat#3597, PR 3b of 4, the non-sharded half): `cleatctl --db <publisher-dsn> library publish <library> <bundle-version> <member.wasm>...` and `cleatctl library list [<library>] [--json]`, on PostgreSQL and SQL Server. They connect with a login that holds `cleat_library_publisher` (insert and read, never update) and are dispatched before the application store is opened. A member is named by its own `cleat.metadata` stamp; every `child_versions` pin must name a member of the same bundle at that version; a published member or bundle is immutable (the same content is a no-op, different content is refused); and a publish is one transaction. A sharded deployment still cannot publish or install (cleat#3597, second half).
- A tenant can be dropped over the admin API (cleat#3552, B3b-2 of the tenant-provisioning design): `DELETE /api/admin/tenants/{tenant}` with the tenant's id typed back in an `X-Confirm` header. It is refused unless the tenant is suspended (`409 not_suspended`) and has no unsettled run (`409 unsettled_runs`, with the count), both checked in the same transaction as the drop under a lock on the tenant's row. An admin-scoped operator key may drop any tenant, a provision-scoped key only a tenant its principal created, a tenant key never; the default tenant never. The drop writes a **tombstone** (`admin.tenant_tombstones`, `007_a_dropped_tenant_leaves_a_tombstone.sql`, PostgreSQL and SQL Server) atomically with itself, holding who dropped, when, and where the dropped tenant's own audit chain ended, because that chain is deleted with the tenant. A repeat answers `200 already_dropped`; creating a tenant under a dropped id answers `409 tenant_id_dropped` and creates nothing; a start for a dropped tenant is refused as for a suspended one (`IsTenantSuspended` counts a tombstone). The request is audited on the **default** tenant's chain, attributed to the operator, not on the chain that is deleted with the tenant, and the audit row is enqueued after the handler returns, so the tombstone is the record that cannot be lost. The drop plan (`GET …/drop-plan`) now also names what a drop **keeps**, in `retained` with a reason for each, starting with the tombstone. A provision-scoped key may drop a tenant its principal created. A dropped tenant's egress allowlist is honoured for up to its cache TTL (30 s by default). A dropped id stays unusable until an admin deletes its tombstone (next entry). See `docs/operations/admin-api.md`.
- A dropped tenant's tombstone can be deleted, which lets its id be provisioned again (cleat#3552, B3b-2b): `DELETE /api/admin/tenants/{tenant}/tombstone` with the tenant's id typed back in `X-Confirm`. **Admin-only**: a provision-scoped key is refused (`403`), so a service that can create tenants can never recreate an id that was dropped. A repeat, or an id that was never dropped, is `404`. **It discards the audit chain anchor**: the tombstone is the only record of where the dropped tenant's own audit chain ended, so the `200` reply carries everything the row held (id, name, org, creator, who dropped it, when, the chain's last `seq` and `hash`) and the worker logs the same fields at `WARN`; archive the reply. The audit row for the request records that it happened, on the default tenant's chain attributed to the operator, but not the contents, because an audit row has no field for them. No migration: the application role already held `DELETE` on the table. New: `TenantStore.DeleteTombstone` and `auth.ErrTombstoneNotFound`. PostgreSQL and SQL Server only. See `docs/operations/admin-api.md`.
- A tenant can install a published workflow library bundle with its own key (cleat#3540, PR 3a of 4): `POST /api/libraries/{library}/install` with `{"bundle_version": "..."}`, on PostgreSQL and SQL Server (MySQL answers 501; so does a sharded deployment, until cleat#3597). It is one transaction for the whole bundle, writes ordinary definition rows into the tenant's own table that name their member and hold no bytes, and copies every non-bytes column of the member (a test derives that list from the database, so a column added to both tables fails it). An upgrade rewrites which bundle the tenant holds and when; reinstalling is idempotent and does not re-enable a disabled version; an install never replaces a definition the tenant deployed (409) and refuses a `public` member for a tenant that has not opted in (400). One hook, `checkLibraryEntitlement`, is consulted before anything is written and allows by default. `WorkflowLoader.ListVersions` now returns a library version's real bytes. **Nothing publishes a bundle yet** (cleat#3597), so no production row has a library until that lands.
- `GET /api/admin/tenants/{tenant}/drop-plan` says what dropping a tenant would remove, and whether it is ready (cleat#3552, B3b-1b of the tenant-provisioning design): row counts for every table that holds the tenant's data, how many of its runs are unsettled, and whether it is suspended. It is `cleatctl drop-tenant`'s preview as an API and removes nothing. An admin-scoped operator key may ask about any tenant, a provision-scoped key only about a tenant its own principal created, a tenant key never. Counts only, never a row. The tenant's data is counted in the tenant's own scope and the `admin.*` tables on the admin connection, because the tenant's scope cannot read three of them (measured on PostgreSQL); a registered plugin table it cannot read is listed as uncounted rather than as zero. The unsettled count reads `workflow_leases` on PostgreSQL and `workflow_instances` on SQL Server, and is tested to be non-zero for a tenant with unsettled runs on both. Nothing drops a tenant over HTTP yet.
- The schema for workflow libraries (cleat#3540, PR 1 of 4), on PostgreSQL and SQL Server; MySQL has no migration 005. Migration `005_workflow_libraries.sql` adds a `library` schema (`library.members`, `bundles`, `bundle_members`) that the application role can read and not write, a `cleat_library_publisher` role that can insert and delete but not update, a nullable `workflow_defs.library` column that makes a definition a reference to a member instead of its own bytes (a row has one or the other, and a referenced member cannot be deleted), and `tenant_library_installs`, which `admin.drop_tenant` removes. Nothing reads or writes them yet: publishing, resolving and installing are the following PRs.
- `POST /api/admin/tenants` creates a tenant, its org (found or created by name) and its first key, and `POST /api/admin/tenants/{tenant}/confirm` with `{"key_id": …}` ends the handshake, making that one key permanent (cleat#3552, B2b-2). Both need an operator credential, and a `cleatctl operator-key create --scope provision --principal <name>` key reaches these two routes and nothing else under `/api/admin/`. The first key is provisional: it authenticates at once and lapses after 15 minutes unless confirmed, so a lost response or a crash before the key is stored is repaired by repeating the same create, which returns a fresh key until one is confirmed and no key afterwards. Only the creating principal can repeat or confirm; a tenant with no recorded creator (made with `--create-tenant`) can be repeated by no one. A caller-chosen `tenant_id` makes the create idempotent. PostgreSQL and SQL Server; MySQL and sharded workers answer `501`. Migration 006 adds `admin.tenants.created_by` and `admin.tenant_api_keys.provisional`. See `docs/operations/admin-api.md`.
- An operator key can be narrowed to a scope (cleat#3552, B2b-1 of the tenant-provisioning design). `cleatctl operator-key create --scope admin|provision --principal <name>`: `admin` is every `/api/admin/*` route, exactly what every key was before, and is the default, so no existing key changes. `provision` reaches only the tenant-create route (its handler is the next change) and requires a principal, the name of the service the key is issued to. The gate is deny-by-default: a key whose scopes admit nothing, or name a scope this binary does not know, reaches nothing. New migration `004_operator_key_scopes.sql` on all three dialects adds `scopes` (default `admin`) and `principal` to `operator_api_keys`. `auth.OperatorStore.CreateOperatorKey` now takes an `OperatorKeySpec`. The operator-key prefix check is also now case-insensitive, so `/API/ADMIN/...` no longer slips past the `/api/` confinement.
- `cleat-worker --create-tenant` and `--create-org` now work on SQL Server (cleat#3552, B2a of the tenant-provisioning design). They were PostgreSQL-only because `auth.CreateTenant` and `auth.CreateOrg` asked the database for the new id with `RETURNING`, which SQL Server spells `OUTPUT`; the id is now made in Go and inserted, so the two dialects differ only in the placeholder. MySQL still refuses: it is single-tenant. Measured on SQL Server from the CI-pinned image: the shipped schema has no row policy on `admin.tenants` or `admin.orgs`, so no session context is needed to create either. Nothing is exposed over HTTP yet.
- A webhook registered with the `notifications` plugin can now have a name (cleat#3538), so an app can find its own webhook by a stable identity instead of by its URL, which changes, or its `events`, which mean something else. `POST /webhooks` and `PUT /webhooks/{id}` take an optional `name`; `GET /webhooks` and `GET /webhooks/{id}` return it (`null` when there is none); `GET /webhooks?name=<name>` answers a list of that one webhook or none. A name is 1 to 128 characters of `a-z`, `0-9`, `.`, `_` and `-`, starting with a letter or digit, and is unique per tenant among webhooks that have not been deleted: a duplicate is a `409` and nothing is written, the same name in two tenants is allowed, deleting a webhook releases its name, and any number of webhooks can have none. A name can be set or changed, not cleared. `backendkit.Client.WebhookByName` does the lookup and returns `backendkit.ErrWebhookNotFound` for none. Migration v8 adds the column on all three dialects; existing webhooks keep a NULL name. Measured on PostgreSQL, MySQL and SQL Server. clew moves onto the name in a later change, after a release that carries this.
- A tenant can rotate its own API keys over HTTP (cleat#3552, B2c of the tenant-provisioning design). `POST /api/keys` mints a key (its secret is returned once, `Cache-Control: no-store`), `GET /api/keys` lists the tenant's keys with a status and never a secret or hash, and `DELETE /api/keys/{key_id}` revokes one. Each acts on the tenant the credential proves, never one named in the request; an operator key is refused (`403`), and with `--require-auth=false` so is everything (`403`). Revoking a tenant's last live key is `409 last_key` unless `?force=true`, serialised on the tenant row so two concurrent revokes leave one; a tenant holds at most 25 live keys (`409 key_limit`). Works on PostgreSQL, SQL Server and MySQL. See docs/operations/admin-api.md.
- `backendkit` can create tenants and act for many of them (cleat#3552, B2d of the tenant-provisioning design). `Client.ForTenant(tenantID, apiKey)` returns a client for one tenant that shares the original's `http.Client` and never inherits its key; `TenantClients` hands out one per tenant from a `KeyResolver` the app supplies, caching nothing. `NewProvisioner(client).EnsureTenant` calls `POST /api/admin/tenants` and `ConfirmKey` ends the handshake; `TenantRequest.TenantID` is required, because it is what makes a retry safe. Each documented refusal has a sentinel error (`ErrTenantExists`, `ErrNameTaken`, `ErrTenantDiffers`, `ErrOrgNotFound`, `ErrNoProvisionalKey`, `ErrProvisioningUnavailable`), and a `FirstKey` is redacted when it is printed, logged or JSON-encoded (read `Secret` to store it; the type's doc says what that does not cover). A confirm's `404` is deliberately left as an `*UpstreamStatusError`: the worker answers it the same for a missing tenant, someone else's tenant and a worker with the admin API off. A test in `cmd/cleat-worker` replays every response through the real handlers and compares it with the golden files backendkit decodes, so the two spellings of the wire format cannot drift. See docs/operations/admin-api.md.
- A tenant can be suspended and resumed over the admin API (cleat#3552, B3a of the tenant-provisioning design). `POST /api/admin/tenants/{tenant}/suspend` and `/resume` set and clear the `suspended` flag, idempotently. An admin operator key may do both on any tenant. A provision-scoped key may **suspend, and only suspend**, a tenant its own principal created (a tenant it did not create, one made offline and one that does not exist all answer the same `404`); it can never resume, because the flag does not record who set it and a provisioner that could clear it could lift a suspension an operator made. A tenant key is refused. Dropping a tenant, a later step, will require it to be suspended first. `Operator.IsAdmin` and `TenantStore.SuspendTenantByCreator` are new; the creator is compared in Go, exactly as the confirm route compares it, because SQL Server's default collation would make a predicate case-insensitive. See docs/operations/admin-api.md.

### Changed
- **The Helm chart and the raw `k8s/` manifests now ask the scheduler to keep worker pods on different nodes, and add a PodDisruptionBudget (cleat#4439).** The chart set no affinity and had no budget, so nothing kept the autoscaler's floor of two workers on separate hardware except the scheduler's own spreading, and a node drain could evict both at once. The Deployment now carries a `topologySpreadConstraint` on `kubernetes.io/hostname` with `maxSkew: 1` and `whenUnsatisfiable: ScheduleAnyway` (`topologySpread` in `values.yaml`), and a `PodDisruptionBudget` with `maxUnavailable: 1` is rendered (`podDisruptionBudget`; `k8s/pdb.yaml` for the raw manifests). **The default spreads but does not refuse**: on a cluster with one schedulable node, or when the other node is full or cordoned, the workers still start together. Set `topologySpread.whenUnsatisfiable=DoNotSchedule` to have a pod stay Pending instead; `topologySpread.zoneKey` adds a zone constraint; `topologySpread.enabled=false` and `podDisruptionBudget.enabled=false` turn either off; `affinity` is still yours to set. Measured on kind (2026-11-23), one of two nodes cordoned: the default started both workers on the one node and strict left the second Pending; the budget refused the second of two back-to-back evictions and, with it off, both were accepted. On two healthy nodes the scheduler separated the workers with the constraint off as well (15 of 15 installs), so on a healthy cluster this makes the requirement explicit rather than changing where pods land. See `docs/operations/zero-downtime-deploy.md`.
- **`cleat vet` warns about a monotonic-clock read in a Python workflow (PY016), and the docs now say the monotonic clock is real elapsed time (cleat#4396).** A Python or C# workflow reads the host's own monotonic clock, and a replay of the same workflow reads different values: measured on componentize-py 0.25.1, two runs of one workflow id read 0.5029 and 0.5021 seconds for the same `time.sleep(0.5)`, and a `while time.monotonic() - t0 < 0.5` loop ran 41 and then 42 iterations. That is not changed here: the clock stays real, because it cannot be pinned on the component path (a shadow of `wasi:clocks/monotonic-clock` replaces its `subscribe-*` functions too, whose pollables the host cannot supply). What changes is that the tooling says so. PY016 is a warning, never an error, for `time.monotonic`, `monotonic_ns`, `perf_counter`, `perf_counter_ns`, and `time.sleep` written through an alias (`import time as t`, `from time import sleep`); a plain `time.sleep` was already the PY004 error, whose message now also says that the sleep blocks its execution for its whole duration and the instance timeout does not interrupt it (cleat#4403). A module-level `time.monotonic()` call is not flagged, because componentize-py evaluates it once while it builds, so a run and its replay read the same value; a module-level *reference* (`clock = time.perf_counter`, called later) is flagged where it is called. Use `h.now()` and subtract two readings for an elapsed time, and `h.sleep()` for a sleep. C# already refused `Stopwatch`, `Environment.TickCount[64]` and `Thread.Sleep`, and Go `time.Now` and `time.Sleep`. **Not flagged:** Java's `System.nanoTime`, and there is no TypeScript vet. `docs/determinism.md` has a new section with what was measured (Python, C#) and what was read from the code (Go), and says that Rust, Java and JavaScript were not looked at, and the Python README's `time` row, which said `time.sleep()` "is not available", now says what was measured.
- **`cleat vet` for Python also warns about `time.process_time()` and `time.process_time_ns()` (PY016, cleat#4396).** They are not monotonic clocks, but they differ between a run and its replay like the monotonic reads do: measured on componentize-py 0.25.1, two runs of one workflow id read `-2.0412` and `-2.0397` seconds, negative on both, so the value does not even measure CPU time in a workflow. Same code and same remedy as the monotonic reads (`h.now()` and `h.sleep()`), with a message that says what these actually read. Still a warning, never an error.
- **The compiled-module cache charges a Python or C# component for what it holds, and its default bound is 1 GiB (cleat#4389).** A component was costed at four times its wasm, which under-counted every one measured on 2026-11-23: Python by 1.35 to 1.5 times and C# by up to 2.2 times, because most of a component's wasm is a memory snapshot and not code, so its length does not predict the compiled cost. A component is now costed at 3.5 times its serialized compiled artifact, which tracked the live cost within 2.0 to 3.0 times across five components (a Python component counts 111 to 153 MB, a C# one 11 to 30 MB). At the old 512 MB default that charge would have held three distinct Python components, so `--wasm-module-cache-max-mb` now defaults to **1024**, which holds about six to seven, with the live cost near 100 MiB each (about 650 MiB for a full cache; measured in a 2 GiB container with the nine distinct Python components, `--component-precompile` (the default in 0.6.0) let the cache fill, 60 held-eligible runs and a further compile complete at a container peak of about 1.1 GiB, where compiling in the worker kept 198 to 308 MiB for each of the first four further distinct components and 44 to 76 for each of the next three (mean 175) and the container was killed on the ninth). A deployment that runs more distinct Python workflows than that will evict and recompile (about 1.5 s each) unless it raises the flag, and one that set the flag itself keeps its value, which now holds fewer components than it did; the reference page has the table and the sizing advice. Core-module workflows (Go, Rust, Java) are charged as before.
- **A Python workflow instance costs about 1.3 MiB of memory instead of 12 MiB (cleat#4382).** wasmtime shares a module's initial memory between instances through a copy-on-write image, but only when the module's data covers at least half of its span (or the span is under 16 MiB). The CPython module covers 49% of 21.7 MiB, so it got no image and every instance copied its 10.6 MiB snapshot (a fit over 1 to 64 instances, measured 2026-11-22). `cleat build --target python` now merges the module's data segments into one, with the gaps zero-filled, so linear memory is byte-for-byte the same and the module gets an image; instantiating a Python workflow also drops from about 6 ms to 0.03 ms. The component is about 11.6 MB larger on disk (18.5 MB to 30.1 MB) and the compiled-module cache charges a component by its compiled size (cleat#4389: 3.5 times its serialized artifact, with a 1 GiB default bound), so a deployment that keeps many distinct large Python components cached may raise `--wasm-module-cache-max-mb`. Residency charges a held Python run 11 MiB against its memory budget, which is the cost after a guest has churned large allocations and not this idle figure (cleat#4377). Rebuild Python workflows to get it: a component built before this change keeps its old cost.
- **A C# workflow instance costs about 17 MiB of memory instead of 49 MiB (cleat#4378).** A .NET guest on WASI started its GC with three 16 MiB heap segments, and the WASI reservation writes every byte it reserves, so an empty workflow occupied 48.7 MiB per instance (a fit over 1 to 64 instances, measured 2026-11-22). The C# SDK now sets the GC segment size to 8 MiB, which makes the same workflow cost 16.7 MiB; 4 MiB, the smallest the GC accepts, would cost 12.7. A workflow that holds many large objects pays about a quarter over its data for segment rounding, and an allocation-heavy one runs a few percent slower with somewhat more GC pause. Set `CleatGcSegmentSizeHex` in the project to change the size. Residency charges a held C# run 59 MiB against its memory budget, which is the cost after a guest has churned large objects and not this idle figure (cleat#4377). Rebuild C# workflows with `cleat build --target csharp` to get it: a component built before this change keeps its old cost.
- **The Python install instructions now pin `componentize-py` exactly, to 0.25.1, and CI installs that same version from one hash-locked file (cleat#4355).** `componentize-py` decides which standard-library modules a Python component contains (cleat#4266), and the Python SDK README's compatibility tables were measured on 0.25.1 and on no other version, while the docs said `componentize-py>=0.12.0` and most CI jobs installed whatever pip resolved. Install it with `pip install cleat-sdk componentize-py==0.25.1`. A newer version is not known to be broken; it is not measured. `scripts/check-componentize-py-pin.py` (Lint) fails if anything installs it unpinned, puts a floor on it, or names another version.
- **Behaviour change: the default `--wasm-memory-max-mb` is now 256 (it was 32), and the per-language C# memory floor is removed (cleat#4171).** A worker with the flag unset now lets a guest's linear memory grow to 256 MiB instead of 32 MiB. It is a ceiling, not a reservation, so a small workflow pays nothing, but a workflow that was being stopped at 32 MiB now is not, and a worker running many workflows at once can in the worst case use `--concurrency` times this; size them together (`--memory-soft-limit` sees guest memory on cgroup v2 and on `/proc/meminfo`, where it is host-wide and also counts everything else on the machine; it is blind only on its last-resort Go-heap source, which macOS falls back to, cleat#4196). C# guests used to get 64 MiB when the flag was unset; the default now clears the 52 MiB a .NET guest needs to start, so the floor (`languageMemoryFloorBytes`) and the worker's practice of passing a limit only when the flag was set are gone, and `TestTheDefaultMemoryLimitClearsTheLargestRuntime` stops the default being lowered below that minimum. An operator who set `--wasm-memory-max-mb` is unaffected. `engine.DefaultMemoryLimitPages` is 4096 (was 512) for every user of the engine, which also moves the default of the wazero runtime that developer tooling runs on to 256 MiB: `cleat run` (embedded), `cleatctl replay` and `cleatctl debug`, `cleat-ts-run`, `cleat-bench` and `cleat/wasmtest` all call `engine.NewRuntime(ctx, 0, 0)`, which takes the default (`grep -rn 'NewRuntime(' --include='*.go' . | grep -v _test.go`). A library user building a wasmtime backend gets the same 256 MiB. Measured cost of a higher ceiling for a parked C# guest after allocation churn is in the residency design (section 9a, cleat#4195).
- **Behaviour change: the default `--wasm-output-buffer-size` is now 1 MiB (it was 32 KiB), the engine's own default and what `ABI.md` states (cleat#4171).** For a core-module guest's direct export call, the host places an input area and an output area of this size past the end of the guest's memory, so a workflow input or result up to 1 MiB now works on a stock worker, and each such call needs twice this value of headroom under `--wasm-memory-max-mb`. Python and C# components take the value and do not use it. The worker's flag, the engine's constant and `docs/reference/worker-config.md` agreed on 32 KiB or 1 MiB at different times; a test now fails if the flag stops matching the engine.
- **`schedule_cron`, `delete_cron` and `list_crons` now replay through the step dispatcher, and a replay that meets the wrong record no longer consumes it (cleat#4152, G1c).** Three host calls moved onto the dispatcher the promise and lock calls use; their events, order, checksum chain, guest-visible results on a healthy replay, and suspension are unchanged, and a golden table recorded from the old code (`engine/a_cron_single_steps_behave_as_recorded_before_the_dispatcher_test.go`) shows every row but eight byte-identical. The eight that move are all replay divergences: each call used to consume the record BEFORE comparing it, so a replay that met a record of another type, or a schedule or workflow it did not ask for, lost the record that belonged to the next call and every later step read the history one place late (the cleat#4152 defect). They now consume nothing. `schedule_cron`'s divergence message is the dispatcher's identity text followed by the old message's `workflow:` and `history:` lines, and it still compares all four arguments (workflow, expression, timezone, input). `delete_cron` still compares only the schedule id and still returns error code 1 with no message to the guest, because the host ABI gives it no output buffer. `list_crons` has no identity to compare. **`list_crons` is still never refused**, in a defer segment, after a refused event write and on shutdown, as before (`Refuse: neverRefuse`); the design's rule would refuse it, which would make it a host stop site every SDK has to check, and that decision is cleat#4239.
- **`side_effect`, its lookup and `defer` now replay through the step dispatcher, and a replay that meets a record of a different call no longer loses that record (cleat#4152).** Three host calls moved onto the one dispatcher that the promise calls use; the events they record, their order, the checksum chain, the guest-visible result and the suspension are unchanged, and a golden table recorded from the old code (`engine/a_side_effect_and_defer_single_steps_behave_as_recorded_before_the_dispatcher_test.go`) shows that every row but three is byte-identical. The three that move: (1) `side_effect`, on a divergence, used to CONSUME the record before checking its type, so the record that belonged to another call was lost and every later step read the history one place late; it now consumes nothing, like every other call and like its own lookup always did; (2) the divergence message of `side_effect` and its lookup is the shared one (`replay divergence at step N: expected side_effect, got <type>.` followed by the `cleat vet` hint) instead of `... expected side_effect event, got <type>`; (3) a debugger's `ReplayQuit` at the lookup's record answers `0`, not the stop sentinel (`cleat debug` only). `defer` is unchanged in every situation, including the ones where it is not refused (an ordinary segment, after a refused event write, on shutdown), which the table now records.
- **`signal_workflow`, `durable_send` and `fetch` now replay through the step dispatcher, and a replay that meets a record naming a different target, service or request no longer swallows it (cleat#4152, G1b).** Three host calls moved onto the dispatcher the promise calls and `side_effect` use; their events, order, checksum chain, guest-visible results and suspension are unchanged, and a golden table recorded from the old code (`engine/a_signal_send_and_fetch_single_steps_behave_as_recorded_before_the_dispatcher_test.go`) shows every row but six byte-identical. The six that move: (1) a replayed `signal_workflow` whose record names **another target or signal** used to be accepted as the recorded send and answered success; it is now a replay divergence (the identity is target and signal name; a delivery record, or a send recorded before cleat#4102, has no discriminator and is still accepted unchecked); (2) a replayed `durable_send` whose record names **another service or operation** is likewise now a divergence, where it used to answer success and dispatch nothing; (3) `fetch`, on a divergence, used to CONSUME the record before comparing it, so the record belonging to another call was lost and every later step read the history one place late; it now consumes nothing, for a record of another type and for a differing method, url or body alike, and (4) its divergence text is the shared one (`fetch asked for something other than the fetch recorded there: <why>`), whose why-string names the method and url or the differing body, in place of the old text that quoted both bodies and the recorded response. Fetch headers are still not compared. A workflow that replayed cleanly before and does so now is unaffected; one that was silently replaying a different signal, send or fetch than the history recorded now fails with a divergence naming the difference.
- **Behaviour change (public API): a start request whose `wasm_instance_timeout_ms` is above 0 and under 250 now gets HTTP 400 (cleat#3922).** `POST /api/workflows/<name>/start` used to accept it. The response names the value, the 250ms floor and why (below about 200ms the hard trap beats the soft kill to a poll, so the defers of a run this timeout stops do not reliably run), and no run is created. `0`, an absent field and 250 and up are unchanged, a negative value is still a 400 for its own reason, and the other three per-run bounds (`wasm_wall_clock_ceiling_ms`, `host_retry_budget_ms`, `max_workflow_duration_ms`) are not subject to it. **If a client sends a small `wasm_instance_timeout_ms`, raise it or drop it before upgrading.** `StartOptions` in `engine` is held to the same floor in every store's `StartNewRunWithOptions`, so a library caller gets the same refusal. Runs already started keep the value they were started with. Documented in `docs/reference/workflow-lifecycle.md`.
- **Behaviour change: `cleatctl set-tenant-setting --wasm-instance-timeout-ms` now refuses a value above 0 and under 250 (cleat#3922).** The same floor as the worker's `--wasm-instance-timeout`, with the same explanation, and nothing is written. `0` (clear it, use the operator's flag) and 250 and up are unchanged. **A value a tenant already has under 250ms is not rewritten and not newly refused:** it is used as it stands, so it still reaches the cliff until an operator raises it, and it does not block changing that tenant's other settings. Find them with `SELECT tenant_id, wasm_instance_timeout_ms FROM tenant_settings WHERE wasm_instance_timeout_ms > 0 AND wasm_instance_timeout_ms < 250;` (as a role that is not subject to row-level security). The table's CHECK still only requires a positive value, so a direct SQL write can store a low one.
- **Behaviour change: `cleat-worker` now refuses to start when `--wasm-instance-timeout` is above 0 and under 250ms (cleat#3922).** A configuration the worker used to accept is now refused: it prints the value, the 250ms floor and the reason, and exits non-zero before it serves anything. `0` (disabled) and every value from 250ms up, including the 30s default, are unchanged. Below about 200ms the hard epoch trap beats the soft kill to a poll, so the defers of a workflow the timeout stops do not reliably run (measured: 100ms ran them 0 of 20 times, 150ms 18 of 20, 200ms and 240ms 20 of 20; `ABI.md`, "There is a cliff below about 200 ms"). **If your deployment sets this flag below 250ms, raise it before upgrading.** The floor covers the worker's flag only: the engine option set directly by a library user, a context deadline and the epoch tick are not checked and still reach the cliff. A tenant's own setting and a run's own override are covered by the next two entries.
- **`cleat build --target python` no longer warns about `wasm-tools` on every default build; the default output is the WASM component, as for `--runtime wasmtime`** (cleat#3818). With no `--runtime` the build used to "produce both formats", decomposing the component with `wasm-tools`, and printed a warning on every machine: `wasm-tools not found, so no core WASM module was produced` without the tool, and `wasm-tools component decompose not available in this version. Install an older wasm-tools` with a current one (1.261.0 has dropped the subcommand), the first being the first thing a new Python user read from a successful build. **Measured** on a hello-world workflow (componentize-py 0.25.1, wasm-tools 1.261.0 and absent): before, both configurations exited 0 with the warning and wrote a component; after, neither warns, both write the same kind of component (header `00 61 73 6d 0d 00 01 00`), and the build no longer writes the second copy of it. `--runtime wasmtime` is unchanged. **Behaviour change:** a default build on a machine whose wasm-tools has `component decompose` would have replaced the output with a core WASM module (read from the code, not run; cleat#3870 then found no release that has the subcommand, so that machine may not exist); it writes the component. The worker runs the component. Core WASM is only for the wazero developer tooling, which you ask for with `--runtime wazero` (needs `wasm-tools`). **Not changed:** `--runtime wazero` with a wasm-tools that cannot decompose still exits 0 with a warning and writes a component, which wazero cannot load; filed separately. **Ran on a worker:** the real-worker Python tests (`go test ./cmd/cleat-worker/ -run Python`, which build with the default) pass: 12 pass, 0 skipped.
- **A wait for an event records far fewer history events: the unprompted re-check backs off from 6 s to a cap of 5 minutes** (cleat#3806). `h.WaitForEvent` re-claimed every 6 s and recorded two events each time, about 950 an hour. Measured on a real PostgreSQL worker over 35 minutes with the same workflow: 556 events before, 24 after, about 24 an hour once past the first five minutes. A history recorded by the 6 s code replays unchanged: a replayed wait uses the timeout it recorded. **The cost: a wake whose delivery failed** (the publisher stopped between storing an event and signalling the waiter) **can now take up to 5 minutes to be noticed, not 6 s.** The publisher now retries a failed signal twice (100 ms, 400 ms) before giving up. A wait of hours still grows, about 24 events an hour.
- **On PostgreSQL, a promise or workflow result that is a JSON string or `null` is now returned exactly as stored** (cleat#3807). The read used `result #>> '{}'`, which text-extracts the value: it stripped the quotes and escapes from a string and turned `null` into an empty result. So `Promise[string].Await` failed in `json.Unmarshal`, and `GET /api/workflows/:id` returned the bare text `yes` as `result`, which is not JSON. **Before:** a workflow that returns the JSON string `"yes"` read back `yes`, a `null` result read back empty, and `Promise[string]` resolved with `"yes"` failed with `invalid character 'y' looking for beginning of value`. **After:** the same reads return `"yes"` and `null`, as MySQL always did, and `Promise[string]` works. Numbers, booleans, objects and arrays were never affected, and a sealed (`--encrypt-sensitive-payloads`) result was already correct. Behaviour change for a client that read a string result as bare text: it now gets JSON text and has to unmarshal it. **A Python workflow returning a `str` now has a JSON-quoted `result` on PostgreSQL, the same as MySQL** (also in UPGRADE NOTES): the entry JSON-encodes its return value, so the stored result is a JSON string, which PostgreSQL served bare (`yes`) and now serves as stored (`"yes"`). A Python workflow that returns a dict, list or number, and every Go workflow (which returns JSON text that is stored as the document itself), is unchanged. cleat's own test for the Python signal path read the bare form and was updated. clew's workflows return objects and are unaffected. Applies to `GetPromise`, `ListPromises` (the promises routes) and `GetWorkflowByID` (the workflow routes). **SQL Server refused any scalar result at write time; that is the next Fixed entry** (cleat#3816).
- **Behaviour change (Helm chart): the Deployment no longer sets `spec.replicas` while `autoscaling.enabled` is true, which is the default (cleat#3761).** The chart rendered `replicas: {{ .Values.replicaCount }}` unconditionally and the HorizontalPodAutoscaler wrote the same field, so under **Helm 4's default server-side apply** the first `helm upgrade` after the autoscaler had changed the count **failed**: `conflict with "k3s" with subresource "scale" using apps/v1: .spec.replicas`, the release left `failed` (measured on k3s v1.31.5, Helm 4.3.0, three times out of three; `--server-side=false` did not fail). **Rendered manifests under default values: exactly one line goes, `replicas: 3` from the Deployment; nothing else changes.** With `autoscaling.enabled=false` the chart renders `replicas: <replicaCount>` as before. **What this changes for you:** with autoscaling on, `replicaCount` is no longer used. A new Deployment starts at 1 and the autoscaler raises it to `autoscaling.minReplicas` (about 15 seconds, measured), so **set `minReplicas` to the floor you want**. **Upgrading a release the 0.5.0 chart created** (not stop-first): under client-side apply (Helm 3, or a release first installed that way) the count drops to 1 for about 14 seconds and the autoscaler restores it; under Helm 4's default server-side apply it is left as it is **if the autoscaler or a `kubectl scale` has changed the count since Helm last applied it; if not, Helm owns the field alone and the count drops to 1 as under client-side apply, then rises to `autoscaling.minReplicas` (about 10 seconds, measured; it settles at `minReplicas`, not at the previous `replicaCount`)**. **The 0.5.0 to 0.6.0 stop-first procedure changes with it:** it used to end with Helm restoring `replicaCount`; with autoscaling on, the upgraded Deployment is left at **0** under server-side apply (and at 1 under client-side), so **always** run `kubectl scale deployment/<name> --replicas=<autoscaling.minReplicas>` after the upgrade when autoscaling is on, whatever the Deployment reads: under server-side apply it is always needed, under client-side apply it is harmless. The refusal message and `docs/operations/upgrading.md` say the same. The stop-first guard itself is unaffected: it reads the live Deployment's replicas, which are still set. Not measured: Helm 3 itself (client-side apply was measured with Helm 4's `--server-side=false`), and a manual `kubectl scale` to a non-zero count with autoscaling OFF followed by `helm upgrade` under server-side apply, which still conflicts on the same field (an adjacent defect, not changed here).
- **Behaviour change: a run that ends because its workflow deadline expired now records `error_code` `timeout`, where it recorded `unknown` (cleat#3752).** `--max-workflow-duration`, a tenant's or a run's lower value: the flag's own text says such a workflow "fail[s] with a timeout error", and `docs/troubleshooting.md` lists `timeout` as "Execution exceeded its deadline", but `NewTimeoutError` had no caller outside `_test.go`, so `timeout` could only be set by an operator's force-fail. All three ways a deadline ends a run are covered: it passed before the guest started, it stopped the guest mid-execution, and it passed while the guest waited on a host call. **Before:** `error_code` `unknown`. **After:** `timeout`, on `GET /api/workflows/{id}`, in `workflow_leases`/`workflow_instances`, and wherever `error_code` is read. **What does not change:** the run's status stays `failed`; it is still not retried, not reclaimed and not dead-lettered (measured on PostgreSQL and SQL Server, and pinned by `TestATimeoutCodeRoutesLikeTheUnknownItReplaced`); no code path branches on the value. **Also changed, the message of the mid-guest case:** it read `host: workflow <id>: execution failed: wasm trap: ... execution time limit exceeded (<d> wall-clock budget, the time left on the workflow's deadline; ...)` and now reads `host: workflow <id>: execution timed out: wasm trap: ... execution time limit exceeded (<d> wall-clock budget, ...)`, so all three expiries start `host: workflow <id>: execution timed out` and one grep finds them. A guest stopped by `--wasm-instance-timeout` (the epoch fence, not the deadline) is unchanged: `unknown`, `execution failed`. **Consumers that match on `error_code = 'unknown'` to find deadline expiries must match `timeout`.** A run dead-lettered because its last call exhausted its retries keeps `retries_exhausted` even if its deadline then expired, as before (`timeout` applies when the deadline is the terminal cause and nothing more specific was recorded). Not covered: a run whose deadline expired after its guest had already returned an error of its own keeps that error's code. The dashboard renders only the message (`wf.error`), so it shows the new wording and nothing about the code. MySQL was read, not measured: its `FailWorkflow` writes the code it is given, as the other two do.
- **Sharding (`--shards-file`) is EXPERIMENTAL in 0.6.0**. `docs/sharding.md` called it supported; it is not a supported configuration of this release and is outside the release gate. The known gaps are tracked: serving more than one tenant on a sharded worker (cleat#3606), `cleat deploy`, `cleatctl deploy` and `cleatctl versions deprecate`, `restore` and `purge` reaching one shard only (cleat#3684), a normal start verifying the first shard's schema version only (cleat#3724), and a shard built with the old `psql` loop not being adopted by `--migrate-only` (cleat#3725). Documentation only; no behaviour changes.
- **`cleat vet` can now exit 1 where it used to print OK (cleat#3524).** `cleat build` took two refusals that `cleat vet` never called, so a CI step built on `cleat vet` passed packages the build then rejected. Both now come from one function that `cleat build` and `cleat vet` both call: a `//cleat:exposure` declaration that names two classes or one that is not `auth`, `public` or `internal`, and, under the new `cleat vet --channel frozen`, a child workflow start whose name is not a compile-time constant. **Anyone running `cleat vet` in CI will see a new failure on a package with either**; a package with neither is unchanged (measured on all 42 Go fixtures under `testdata/` and 15 under `examples/`: no verdict changes, and `cleat vet --json` and `cleat build --json` report the same errors). `--channel` defaults to none, which is the same verdict as any channel but `frozen`, so pass the channel you build with. Both refusals now appear in `--json` and `--ci` output too; `cleat build --json` used to print no JSON at all for the frozen refusal. **The exposure refusal now happens before the compile.** It used to run after it, so a refused `cleat build` left a `.wasm` without its metadata in the `-o` directory; no verdict changes, and a refused build now leaves nothing there (asserted by `TestVetAndBuildGiveOneAnswerOnTheRefusalsOnlyBuildUsedToTake`). In clew's CI this removes the leftover that its `cleat build` step's comment works around; its `ls` check and its verdicts are unchanged.
- **Retention now covers every tenant a worker serves, not only the worker's own (cleat#3572).** The retention loop applied `--retention-days` (on by default, 30), `--completed-workflow-retention-days` and `--dead-letter-retention-days` through the worker's own tenant's store only, so every other tenant on a deployment kept its event history, compaction state and, with the opt-in flags, its completed and dead-lettered runs for ever. It now applies the same flags, with the same cutoffs, to every tenant, each through that tenant's own store under its own row-level security; an arm whose flag is 0 stays off for every tenant. **Upgrade note: the first sweep after upgrading (a sweep runs at startup, then every 24 hours) deletes history of other tenants that was never deleted before: with the default, every other tenant's event history of failed runs older than 30 days.** Nothing here is reversible. There is no per-tenant retention setting (cleat#3707), and **when workers of one deployment run different retention flags, the shortest window wins for every tenant they serve.** `POST /api/admin/retention/sweep` is unchanged: it runs through the worker's own store, so with the application login it reaches the worker's own tenant only, which corrects `docs/operations/admin-api.md`, which said it reached every tenant's data (measured on PostgreSQL; not measured on SQL Server). Needs `--claim-across-tenants` (the default) and a store that can list tenants; MySQL is single-tenant and unchanged. Measured as the RLS role on PostgreSQL and SQL Server: a non-default tenant's failed-run event row and its terminated runs are removed by a worker whose own tenant is the default, one arm at a time, and with the other-tenant pass removed they stay while the worker's own tenant's are still swept.
- **The stuck-workflow, event-history-row and concurrency-key gauges now count every tenant a worker serves, not only the worker's own (cleat#3572).** `cleat_workflows_stuck`, `cleat_event_history_row_count`, `cleat_concurrency_keys_total` and `cleat_concurrency_keys_expiring_soon` are tenant-scoped counts, and the 60-second sweep ran them through the worker's own tenant's store only, so on a worker serving other tenants each described one tenant. Each is now the **sum over every tenant the worker serves**, each counted through that tenant's own store under its own row-level security. There is **no per-tenant label** (the series count is unchanged). **A partial sum is never published as the total:** a count gauge is published only when every query that feeds it answered for the worker's own tenant and for every other tenant, and the tenant list was read and every tenant's store opened; otherwise the gauge keeps its previous value, the sweep logs why, and the pass is counted as `status="incomplete"` in `cleat_background_loops_total{loop_name="metrics_sweep"}`, so a stale total is visible (a failure of the worker's OWN query keeps its old meaning: that gauge keeps its last value and the pass counts as `status="error"`). `cleat_event_history_size_bytes` is **unchanged**: it is the size of the whole table, the same figure whichever tenant's store asks, so it is taken from the worker's own store only and is not summed. **Dashboards and alerts that assumed these described the default tenant alone will now see the total across tenants.** A worker that cannot serve other tenants (no store factory, `--claim-across-tenants=false`) reports its own tenant, as before, and its passes are complete. MetricsStore is implemented by the PostgreSQL store (and the sharded store that wraps it) only, so on SQL Server and MySQL the sweep still does not run, as before. The cost is four statements per tenant per sweep per worker, on top of the per-tenant loops already added for cleat#3573 to consider; measured as the RLS role on PostgreSQL: a non-default tenant's seven event rows move the published row count by seven, and with the other-tenant pass removed they do not.
- Loading a workflow installed from a library now checks the member's bytes against the digest recorded beside them (cleat#3630). `LoadWASM` on PostgreSQL and SQL Server hashes the bytes it reads from `library.members` and, if they do not match `wasm_sha256`, returns `ErrLibraryMemberDigestMismatch` (an `*engine.LibraryMemberDigestMismatchError` naming the library, member, version and both digests) and no bytes, so the worker does not run them. The library schema's `ck_members_digest` constraint already refuses that state, so it can exist only after a table owner removed or disabled the constraint; this is defence in depth against that, not a path a tenant can reach. A sharded `LoadWASM` returns the mismatch as the shard found it: it is no longer replaced by another shard's "not found", and another shard's intact copy no longer stands in for the damaged one. A change of all three of bytes, length and digest together is not detectable by any comparison with the digest, and is not covered. Not covered either, by choice: `GetWorkflowDef` and `ListVersions`, which return the bytes for inspection and entry-point resolution without running them, and `WorkflowLoader.Load`, which compiles them but has no caller outside tests. Also not covered: a worker that already holds the member in its cache does not see the refusal. It revalidates a cached member through `GetWASMLength` and `GetWASMDigest`, and for a library member `GetWASMDigest` returns the digest the member RECORDS, which still names the intact bytes, so that worker goes on running its intact cached copy, silently (the disk cache is revalidated the same way, so a restart does not change it); only a worker with a cold cache refuses. No damaged bytes run either way. Hashing in `GetWASMDigest` would close this at the price of a hash on every revalidation, and is not built. The cost is one SHA-256 over the member on a fresh load: about 7 ms for 19 MiB on an Apple M4, measured, and not measured on a worker host. No migration.
- **Behaviour change (SQL Server): workflow names are compared exactly** (cleat#3635). Until now every workflow-definition name column on SQL Server inherited the database's case-insensitive collation, so `Acme.checkout` and `acme.checkout` were one workflow there and two on PostgreSQL: registering both failed on SQL Server with a duplicate key, and a lookup in the wrong case found the other's row. **Migration `011` converts every stored definition-name column to `Latin1_General_100_BIN2`**: `workflow_defs.name` and `.library`, `workflow_instances.def_name`, `workflow_routing.workflow_name`, `workflow_tags.workflow_name`, `tenant_library_installs.library`, the `library.*` tables, `workflow_memory_samples` and `_stats`, and the stored-only `workflow_schedules.def_name`, `idempotency_keys.def_name`, `event_history.child_name` and `admin.plugin_dep_overrides.definition_name`. After it, a name in the wrong case no longer finds the row, and both spellings can be registered. **Before you upgrade:** the migration REFUSES, changing nothing, when a child row matches its parent only by case (an instance, route or tag whose name differs from its definition's by case, which the old keys accepted) **or when a schedule's `def_name` reaches its definition only by case** (a schedule is never checked against a definition when it is created, and a due schedule starts its workflow by the name it stores, so one that works today would fail at every tick afterwards; a schedule naming no definition in any case was already broken and is not refused). The error names the table, the tenant and the first three rows; rename each child to the parent's exact spelling (or the reverse) and run the migration again. The other three stored-only columns are converted without a check, on purpose: `idempotency_keys.def_name` is compared in Go with `!=` (exact before and after) and no SQL predicate reads it, `event_history.child_name` is written and read back with no SQL predicate, and `admin.plugin_dep_overrides.definition_name` is an append-only audit record of override uses that nothing looks up (a person querying it by name now needs the exact spelling). **The schedule check has no backstop:** the foreign-keyed kinds are re-validated across every tenant by the recreated keys, but a schedule has no key and the check visits only the tenants listed in `admin.tenants` plus the default tenant, so a case-only schedule in a tenant with no `admin.tenants` row passes the migration silently and stops firing afterwards. **It runs in one transaction**, so a failure at any point rolls the whole file back, including the drops: nothing is left half-converted. It takes schema locks on the `workflow_*` tables until it commits, so run it in a maintenance window. **Measured** (2026-10-30, one machine: SQL Server 2022 Developer in Docker on a shared Mac, 10 cores, 1.8 GB database holding 20,000 definitions (16 KiB of WASM each), 1,000,000 instances, 1,000,000 `event_history` rows, 1,000,000 memory samples, 200,000 idempotency keys, 100,000 schedules, 50,000 tags and 40,000 routes): the shipped file took **7.4 s at a host load of 4.4**, and 13.7 to 24.8 s on four further runs while other work on the machine pushed the load to 7 to 27, so read the first as the figure and the rest as how far load moves it. It wrote about 20 MB of log, and the longest wait of a concurrent single-row read of `workflow_defs` was 3.9 s at load 4.4 and up to 14 s under the heaviest load. Before the schedule check was added, nine runs at load 4 to 6 took 5.3 to 10.9 s (median 6.9 s), so the check costs about a second: on 100,000 schedules it alone takes 0.6 to 0.9 s. Its first form took 247 s (a scan of the wide definitions table per schedule row) and was replaced before this release. The four stored-only columns are within the noise: an interleaved comparison of four runs each gave a median of 7.1 s without them and 7.6 s with, and a collation change on an unindexed column of unchanged type is metadata-only. That is one engine version, WASM stored off-row (many small in-row definitions rewrite more of `workflow_defs`' clustered key), and **no concurrent write load was measured**; writes wait on the same locks. **Not converted:** the tables plugins create at boot (`schedules`, `event_subscriptions`, `task_queue`) stay case-insensitive until their own migrations move (cleat#3641); MySQL is cleat#3640; instance and run ids are cleat#3639. The pinned-divergence tests added by cleat#3629 now assert the same behaviour on both databases.
- **Behaviour change (MySQL): workflow names are compared exactly, in case AND accent** (cleat#3640; the SQL Server half is cleat#3635). MySQL's workflow-definition name columns inherited the server default `utf8mb4_0900_ai_ci`, which ignores case and accents: `Acme.checkout` was `acme.checkout` and `résumé` was `resume`. **Migration `012` converts ten columns to `utf8mb4_0900_bin`**: `workflow_defs.name`, `workflow_instances.def_name`, `workflow_routing.workflow_name`, `workflow_tags.workflow_name`, `workflow_memory_samples.def_name`, `workflow_memory_stats.def_name`, `workflow_schedules.def_name`, `idempotency_keys.def_name`, `event_history.child_name` and `plugin_dep_overrides.definition_name`. **Why `utf8mb4_0900_bin` and not `utf8mb4_bin` or `utf8mb4_0900_as_cs`**, measured on MySQL 8.4.11 against PostgreSQL 16 on six probes: PostgreSQL says "different" to all six and only `utf8mb4_0900_bin` does too; `utf8mb4_bin` is PAD SPACE and still equates `x` with `x `; `utf8mb4_0900_as_cs` equates a precomposed `é` with `e` plus a combining accent and ignores a zero-width space. It needs MySQL 8.0.17 or later (CI runs 8.4.11). **Before you upgrade:** the migration REFUSES, changing nothing, when an instance, route or tag has no definition of exactly that spelling (a spelling differing only by case or accent is the one the old keys accepted; a row with no definition at all can only exist if the keys were missing, as after an interrupted run), **or when a schedule's `def_name` reaches its definition only by case or accent** (a schedule is never checked against a definition when it is created, and a due schedule starts its workflow by the name it stores, so one that works today would fail at every tick afterwards; a schedule naming no definition in any case was already broken and is not refused); the message names the table and the first offender. A `workflow_routing` row with no tenant (the one nullable key column) is not an orphan: a foreign key with a NULL component is not enforced, so it never matched a parent by the key. The other stored-only columns are converted without a check, on purpose: `idempotency_keys.def_name` is compared in Go with `!=`, `event_history.child_name` is written and read back with no SQL predicate, and `plugin_dep_overrides.definition_name` is an append-only audit record that nothing looks up. **The schedule check has no backstop**: a case-only schedule in a tenant the migration cannot see (MySQL here is single-tenant, so this is about the default tenant only) is covered, but the foreign-keyed kinds are additionally re-validated when the keys are put back. List every one with `SELECT CAST('workflow_instances' AS CHAR) COLLATE utf8mb4_0900_bin AS child, c.def_name COLLATE utf8mb4_0900_bin AS name, CAST(c.def_version AS CHAR) COLLATE utf8mb4_0900_bin AS detail FROM workflow_instances c WHERE NOT EXISTS (SELECT 1 FROM workflow_defs p WHERE p.tenant_id = c.tenant_id AND p.version = c.def_version AND p.name COLLATE utf8mb4_0900_bin = c.def_name COLLATE utf8mb4_0900_bin) UNION ALL SELECT CAST('workflow_routing' AS CHAR) COLLATE utf8mb4_0900_bin, c.workflow_name COLLATE utf8mb4_0900_bin, CAST(c.target_version AS CHAR) COLLATE utf8mb4_0900_bin FROM workflow_routing c WHERE c.tenant_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM workflow_defs p WHERE p.tenant_id = c.tenant_id AND p.version = c.target_version AND p.name COLLATE utf8mb4_0900_bin = c.workflow_name COLLATE utf8mb4_0900_bin) UNION ALL SELECT CAST('workflow_tags' AS CHAR) COLLATE utf8mb4_0900_bin, c.workflow_name COLLATE utf8mb4_0900_bin, CAST(c.version AS CHAR) COLLATE utf8mb4_0900_bin FROM workflow_tags c WHERE NOT EXISTS (SELECT 1 FROM workflow_defs p WHERE p.tenant_id = c.tenant_id AND p.version = c.version AND p.name COLLATE utf8mb4_0900_bin = c.workflow_name COLLATE utf8mb4_0900_bin) UNION ALL SELECT CAST('workflow_schedules' AS CHAR) COLLATE utf8mb4_0900_bin, c.def_name COLLATE utf8mb4_0900_bin, c.name COLLATE utf8mb4_0900_bin FROM workflow_schedules c WHERE EXISTS (SELECT 1 FROM workflow_defs p WHERE p.tenant_id = c.tenant_id AND p.name = c.def_name) AND NOT EXISTS (SELECT 1 FROM workflow_defs p WHERE p.tenant_id = c.tenant_id AND p.name COLLATE utf8mb4_0900_bin = c.def_name COLLATE utf8mb4_0900_bin)`, fix each, and run the migration again. **MySQL cannot roll a migration back**, and unlike SQL Server's the conversion is a table COPY that blocks writes (reads continue) for the whole copy, with cost that grows with the table, `event_history` and `workflow_instances` above all, so run it with workers stopped. **It is resumable and ends by asserting.** Every step reads the current collation or the key's existence from `information_schema` first and does only what is not yet done, and the last step reads every one of the ten columns and the three keys back and fails, naming the first one left behind, if any is not `utf8mb4_0900_bin` or missing. So **if it stops part-way, run it again**. Where a failure lands depends on what holds the lock, measured with a held shared lock and `lock_wait_timeout=3`: a lock on `event_history` (which the keys tie to `workflow_instances`) fails the run at its first statement with error 1205 and **nothing changed**; a lock on a later table such as `idempotency_keys` left **8 of 10 columns converted and all 3 keys back** (the keys are restored right after the four tables they join, before the six keyless ones), and a row naming a definition that does not exist was refused by the key. The stretch with no keys holds only those four copies; a lock timeout cannot leave it open, but a process that dies inside it (a kill, a crash, a deadlock victim, a full disk) can, and there an orphan can be written. If such a row is still there when you run it again, the preflight refuses it (`no exact parent`, nothing changed): delete or repair it and run again, and a run on a finished database changes nothing. Until it completes some columns are converted and some are not, a comparison between a converted and an unconverted column is silently exact (no error: MySQL lets the binary side win) while two unconverted ones still fold, and the three foreign keys are missing, so nothing announces the state and a failed run must be re-run, not left. **Measured** (cleat#3640, one machine, MySQL 8.4.11 in a container, 128 MB InnoDB buffer pool, a 2.5 GB (data plus indexes) database seeded with 20,000 workflow definitions, 1,000,000 instances, 1,000,000 history events, 200,000 idempotency keys, 100,000 schedules, 50,000 tags and 40,000 routes, host load about 2.5-4.5): the whole file took **127, 135, 187 and 143 s** in four runs (two on each order in which the file puts its keys back; host load 2.2 to 5.2, which these runs cannot separate from the order), each with an instance insert, an event insert and a definition read looping against the database throughout. Plan the window from your own row count and buffer pool, at roughly **2 to 3 minutes per million instances plus a million history events at 128 MB**, and measure on a copy of your data first. **Reads continued**: the longest definition read took 0.2 to 0.8 s. **Writes to the table being rebuilt are blocked** while it is: the longest instance insert waited **64 to 75 s**, and the longest event insert **9 to 28 s**; no probe call failed in any run. (Two of the runs had a second set of probes still looping from the run before, which is why some stalls come in pairs.) Not measured: concurrent write load beyond those probes, a larger buffer pool, other MySQL versions, or any other machine.  **Not converted:** run ids (cleat#3639), and the three columns plugins create at boot: measured on a database with `012` applied, `schedules.workflow_name`, `event_subscriptions.def_name` and `task_queue.def_name` are still `utf8mb4_0900_ai_ci`, so a name compared there still ignores case and accent (cleat#3658 tracks MySQL's; cleat#3641 is SQL Server's). SQL Server was done by migration `011`; MySQL now matches PostgreSQL on every probe above.
- **Behaviour change (SQL Server): the three plugin-owned workflow-name columns compare exactly too, and the change is NOT metadata-only** (cleat#3641; migration `011`, cleat#3635, did the core columns). `eventtriggers` (`event_subscriptions.def_name`, step 11), `scheduler` (`schedules.workflow_name`, step 4) and `jobqueue` (`task_queue.def_name`, step 6) each add one step that runs `ALTER COLUMN ... COLLATE Latin1_General_100_BIN2` with the column's type and nullability unchanged, and a reversal to the database default. **This fixes no user-visible behaviour today:** no SQL anywhere compares these columns (they are written and read back in a select list, with no predicate, join, grouping, ordering, unique index or key on them, and no query outside the three plugins touches those tables), so it makes the schema uniformly exact, which a later comparison (event routing) needs, and nothing else. **The cost is the operator-visible part.** The columns are `NVARCHAR(MAX)`, and #3635's metadata-only result was for an `NVARCHAR(255)` column. Measured on SQL Server 2022 (16.0.4265.3, **Developer Edition only**) on a table with `task_queue`'s column definitions and 1,000,000 rows (720 MB): a plain `ALTER COLUMN` took **17.1 s the first time and 8.8 s on a repeat**, wrote about 2.7 million transaction-log records, and the table's used space went from 719.6 MB to **1,439.3 MB**; a read and an insert both **waited for the whole statement** (longest 8.6 s and 8.7 s of a 9.3 s statement; none failed). Read that as a scaling figure of roughly **9 to 17 s per million rows of this column**, linear across my one size only, and measure on a copy of your own data. `WITH (ONLINE = ON)` took 56 s with a longest read of 0.3 s and a longest insert of 2.4 s, but it is edition-dependent and untested on Standard, so the step does not use it. I did not measure whether rebuilding the table afterwards returns the space, rows with long values, more than 1,000,000 rows, or Standard Edition. **It runs under `--migrate-only`** (and `--migrate-on-start`), with the core migrations, not at worker boot: a worker started without either on a database with these steps pending refuses and changes nothing, naming them (`plugin migration(s) not applied: event-triggers v11, jobqueue v6, scheduler v4`, exit 1; measured on the real binary). `schedules` and `event_subscriptions` are small tables; `task_queue` is the one that holds queued jobs. PostgreSQL needed nothing, and MySQL's plugin columns are still `utf8mb4_0900_ai_ci` (cleat#3658). See `docs/operations/upgrading.md`.
- **Behaviour change (MySQL): the same three plugin-owned workflow-name columns compare exactly, and the change is NOT metadata-only either** (cleat#3658; the SQL Server half is cleat#3641, the core columns are cleat#3640). `event_subscriptions.def_name`, `schedules.workflow_name` and `task_queue.def_name` were still `utf8mb4_0900_ai_ci` after migration `012`, so `Acme.checkout` and `acme.checkout` were one workflow name there and two on PostgreSQL and SQL Server. Three new plugin steps -- `eventtriggers` 12, `scheduler` 5, `jobqueue` 7, **new versions** because MySQL already has the previous steps recorded as applied and a reused version would never execute -- convert them to `utf8mb4_0900_bin`. **Not metadata-only:** `ALGORITHM=INPLACE` is refused (error 1845) on all three tables, so each step is a table copy under `LOCK=SHARED` -- reads continue, writers wait for the whole copy. Measured on MySQL 8.4.11 with a 128 MB buffer pool: `event_subscriptions` 100,000 rows 1.2 s, `schedules` 100,000 rows 1.3 s, `task_queue` 1,000,000 rows 16.6 s and 3,000,614 rows 56.2 s. **No SQL compares these columns**, so this fixes no behaviour you can see; it makes the schema uniform. See `docs/operations/upgrading.md`.
- **Behaviour change: redaction happens where data leaves the system, not where it is stored or consumed** (cleat#3581, cleat#3584). Workflow data is now stored and delivered **as sent**: a start input, a signal payload, an update payload and the events a workflow records are no longer rewritten with `[REDACTED]` on the way in, and no store redacts on the way out, so a replay reads exactly what the workflow was given. Redaction is applied at the observability surfaces instead: `GET /api/workflows/{id}/history`, `GET /api/instances/{id}/events`, the `/stream` SSE (every chunk, historical and live), the dashboard's views, the two `result` log lines in the engine, and what `cleatctl debug` and `cleatctl replay` print (redacted by default; `--no-redact` prints the stored value; the engine is always given the raw history). The event views now redact every string field that can carry data, not the ten they used to. A tenant reading its own workflow's data over the data-plane routes (`GET /api/workflows/{id}`, `/api/instances/{id}`, the workflow and dead-letter lists, `/query`, `/promises`) gets it **as stored**; `?redact=true` on those routes asks for the redacted view, which the dashboard does. The flag can only add redaction: anything but the exact word `true` is the default, and the observability routes do not read it. **Upgrade notes.** Rows already stored redacted stay redacted; nothing is backfilled. Events written from now on are stored with the values the workflow saw, so a deployment that puts credentials in workflow inputs or in what a host call returns now holds them in `event_history` (this was already the case for a host call's response, which the old segment-end redaction never reached: cleat#3584). **Turn on payload encryption** (`--encrypt-sensitive-payloads` with `--encryption-key-file`) if workflow data can carry secrets, and send secrets through the secrets mechanism (`docs/how-to/use-secrets.md`), not workflow inputs. Payload encryption is recommended and not on by default. Removed with this: `PostgresStore`, `MySQLStore` and `MSSQLStore` `WithReadRedactionDisabled` (it had no caller, and there is nothing left to disable). The idempotency input digest is now computed over the input as sent, so two requests that differ only in a sensitive field no longer digest equal (cleat#1170).
- **A request authenticated by a tenant API key now carries the key as its subject, `key:<key id>`** (cleat#3623). It had no subject, so the audit log's `user_id`, a library install's `installed_by` and a plugin-dependency override's actor recorded nothing for the normal way a request authenticates. Those columns now read `key:<key id>`, where the id is the key's own row id (the one `GET /api/keys` lists), never the secret or its hash. Rows written before this stay as they were. A subject that a layer outside the tenant layer already set is kept (in `cleat-worker` plugin middleware runs inside it, so an OAuth session's email set there overwrites the key's subject), and an operator key's `operator:<key id>` is unchanged. Anything that parsed those columns as an email or as empty needs to accept the `key:` form. New: `auth.KeyResolver` (an optional `ResolveAPIKey` beside `ResolveTenantFromAPIKey`, implemented by `auth.TenantStore` and the Postgres, MySQL, SQL Server and sharded stores) and `auth.KeySubjectPrefix`; a custom `TenantResolver` that does not implement it behaves as before, with no subject.
- **The application role can no longer rewrite a tombstone** (cleat#3638). `admin.tenant_tombstones` records where a dropped tenant's own audit chain ended, and is written once, read and deleted by an operator; PostgreSQL migration `007` granted `cleat_app` `SELECT, INSERT, DELETE` and said `UPDATE` was deliberately not granted. It held `UPDATE` anyway, on both dialects -- on PostgreSQL through `001`'s `ALTER DEFAULT PRIVILEGES IN SCHEMA admin`, which applies when a table is created, and on SQL Server through `001`'s schema-level `GRANT ... ON SCHEMA::[admin]` with no table-level `DENY` over it. Migration `011` (PostgreSQL) revokes it and migration `014` (SQL Server) denies it, so the credential a compromised worker holds can no longer rewrite the anchor an earlier copy of a deleted tenant's audit chain is checked against. **No behaviour changes**: no code path updates the row, and `SELECT`, `INSERT` and `DELETE` are untouched. Deploy-step only -- see `docs/operations/upgrading.md`.
- **`packages/cleat-as` pins `glob` to `^14.0.4` with an npm `overrides` entry, to clear Dependabot alert #125 (`minimatch`, GHSA-g3hv-75wg-m249) and a second advisory on `glob` (GHSA-3g3m-2fjr-6pw4)** (cleat#3695). The `minimatch` came from `@as-pect/cli` 9.0.0 (the newest release, a devDependency) -> `glob ^13.0.6` -> `minimatch ^10.2.2`, so Dependabot could not move it: its newest installable version was 10.2.6 and the vulnerable range ends at 11.0.1. Nothing in `@cleat/sdk`'s published package carries `minimatch`; this is test tooling only. The override takes `glob` to 14.0.4 and `minimatch` to 11.0.5; the lockfile also moves `path-scurry` 2.0.2 -> 3.0.0 and `lru-cache` 11.5.2 -> 11.5.3 and adds `@isaacs/nonrecursive-glob-match`. **Remove the override when `@as-pect/cli` depends on `glob` 14 or later**: until then `@as-pect/cli` runs on a `glob` major it does not declare.
- **On SQL Server, `auth.TenantStore`'s scoped reads no longer depend on the driver to clear the tenant they set** (cleat#3678). A scoped read (host binding, the domain count) now pins one connection, sets the tenant on it, reads inside a transaction on it, and carries the clear of the tenant in the read's own batch, so the clear costs no round trip of its own. A read that failed or was cancelled, or whose clear is not shown to have run, clears on a round trip of its own (bounded to five seconds), and if that does not succeed the connection is discarded instead of pooled. A scoped read runs one statement; a second is refused. Before, the connection went back still holding the tenant and the result relied on go-mssqldb answering `database/sql`'s session reset, which is still there as a second layer. Observed: with the shipped driver nothing differed, and on a driver that does not reset the next statement on the pool now reads no tenant. Cost, over three runs of 300 interleaved calls each on a loopback container against the previous code: +3% to +6% at the median (a clear on its own round trip was +35% to +39%), so the microseconds are only a relative cost. PostgreSQL and MySQL are unchanged. The drop path's clear-or-discard is now the same function.

### Fixed
- **Every Java workflow that registered an update handler hung, and the same update was handled again and again (cleat#4524).** `HostCalls.completeUpdate` handed `cleat_complete_update` the six numbers `packStrings` returns as they came, offsets first and lengths after, where the import takes `(ptr, len)` three times. The host read the request id with the result's offset as its length, found no such update and left it pending, so the caller's promise never settled and the dispatch loop took the unanswered poll for a new delivery (37,069 times in one segment in the report). The arguments are now interleaved as `cleatCall` does, in one function a test can feed a recorder. Run live on a Java guest built to wasm: before, the update was re-received on every poll and never completed; after, two polls, the update completed and the caller's promise resolved. No other call in `HostCalls` passes `packStrings` output uncrossed with more than one string.
- **A run that answered a child await, or completed a write-ahead-intent call, replayed with the clock of the moment the await or the call STARTED, so a later call whose request carried `Now()` diverged on replay (cleat#4465).** A history record's timestamp is rebuilt from `event_history.created_at`, and a replay's `Now()` is made from it. An `await_child` or `await_all_children` that found its child still running is recorded EMPTY and answered later at the SAME step, by an upsert over the pending row; a write-ahead-intent call is recorded pending before the call and completed after it, by an UPDATE of the same row. None of those statements set `created_at`, so the row kept the START time while the live run had read the time of the ANSWER. A guest that read `Now()` after the await and put it in the request of its next `call` recorded one request and, on the next wake, replayed another, and the request comparison of cleat#4424 refused it: `replay divergence at step N: call asked for something other than the call recorded there: call S.O with a different request`. clew-dogfood's candidate-pin run hit it on `4de6096f`, as 46 failures in its `slice e2e`. Every answer-over writer now stores the answer record's own time in `created_at`: the five Postgres statements (the per-event flush, the one-event and the many-event batch append, the adaptive flusher's batch and its retry), the MySQL upsert (under the same pending marker as the rest of its assignments), the SQL Server `MERGE`, and `CompleteCallIntent` on all three dialects. The event checksum does not cover the timestamp, so no checksum changes and a chain recorded before still verifies. An `await_promise` was never affected: its settlement is recorded at a new step, and its deadline is read from the pending await's own record, which this change does not touch. Two things a reader of a history will see. A pending child await that is re-recorded on a later wake (its child was still running) now carries the time of the LATEST wake and not the first. And a history compacted before the upgrade keeps the timestamps compaction copied from it (compaction copies `TimestampMs` from the loaded history), so only new compactions carry the corrected ones. The retention bound on replaying a pending intent under its original idempotency key reads a row that was never completed, so it is not moved by this.
- **`--memory-soft-limit` and `--memory-hard-limit` are now fractions of the worker's own cgroup's memory limit, not of the cgroup mount's root (cleat#4431).** The monitor read `/sys/fs/cgroup/memory.max` and `memory.current` at the root of the cgroup mount, which is the worker's own cgroup only inside a private cgroup namespace. Under a host cgroup namespace (`docker run --cgroupns=host`, a systemd unit with `MemoryMax=`, some Kubernetes configurations) a worker in a 512 MiB container read a 12,015 MiB total with the host's 5,987 MiB in use (measured on the real worker, 2026-11-23), so its soft limit was near 9.6 GiB and it never stopped claiming work or held-run admission under real pressure. It now considers every cgroup on its own path that has a `memory.max`, measures each against its own `memory.current`, and at every reading uses the one with the least headroom (the same resolver the residency budget uses), and the same container reads 512 MiB. With no limit at any level it reads the host's memory against host-wide usage (`/proc/meminfo`), as a worker with no cgroup does. **A worker in a private cgroup namespace, which is what a container runtime usually gives, reads exactly what it read before.** The worker logs once at start-up what the monitor measures against. **cgroup v1 is still not read** (the monitor falls back to `/proc/meminfo`, the host's memory). If your workers ran under a host cgroup namespace with a container limit, they will now apply `--memory-soft-limit` at 80% of THAT limit, which is the intended behaviour and is much earlier than before: size `--concurrency` accordingly.
- **A Python or C# component execution can no longer abort the whole worker with `fatal error: invalid pointer found on stack` (cleat#4417).** Registering a component's host functions passed a callback-registry id, a small counter such as `0x215`, from C back into Go as an `unsafe.Pointer`. While that value sat in a pointer-typed stack slot, a stack copy by the Go runtime found a non-pointer where a pointer must be and killed the process, and with it every run on that worker. It was rare (two occurrences are known, one at each of the two registration sites, in 2 of the 105 Tier 1 gate runs whose logs were readable), it was on every component execution's path, and it was there from the first component support. The id now stays an integer in Go: a C function takes it as a `uintptr_t` and makes the call that consumes it itself, so no Go value of pointer type ever holds it. A test fails if a C helper in the package takes an integer and returns a `void *`, or if Go calls the C `add_func` directly. The crash is deterministic when the compiler is told to move the stack at every function prologue (`go test -gcflags='all=-d=maymorestack=runtime.mayMoreStackMove'` over a test that registers a component's host functions): it aborts before this change with the same `fatal error: invalid pointer found on stack` and passes after it. That command is not a test in the tree.
- **On MySQL, a parent's close policy is no longer silently dropped when InnoDB picks its enforcement as a deadlock victim (cleat#4410).** After a terminal verb committed, the transaction that applies the closing parent's policy to its children ran once; a deadlock (error 1213) rolled the whole transaction back, was logged at WARN and was dropped, and nothing re-applied the policy later, so every `TERMINATE` child of that parent kept running under a parent that was gone. The transaction is now run again on a deadlock or lock-wait timeout, the way cancel and terminate already were (cleat#4340), and the WARN it logs after the retries are exhausted names the same step as before. Measured with a deterministic victim on MySQL 8.4.11: both children stayed `ready` before the change and are `terminated` after it. SQL Server and PostgreSQL were not measured here.
- **A Python workflow component can now be uploaded through `POST /api/definitions` (cleat#4400).** The endpoint refused any body over a fixed 10 MiB, and a built Python component is about 19.5 MB (about 26 MB as the base64 the upload carries), so the API answered `413` for every Python workflow. The ceiling is now 64 MiB by default and has its own flag, `--max-definition-body-size`, which the `413` names; `--max-body-size` still does not move it. `cleat deploy` and `cleatctl deploy` write the database directly and were never affected. Memory: the worker holds the whole request while it decodes it, about 3 to 4 times the body at peak in one measurement, so a worker that takes several concurrent uploads should size the flag with that in mind.
- **A worker compiles ONE component at a time, and counts the compiles a failed `--component-precompile` child sent back to it (cleat#4397).** Before, a burst of runs of several DISTINCT Python components compiled all of them at once in the worker (the per-component lock only made runs of the SAME component wait): measured in a 2 GiB container, six first compiles at once took the container from 40 MiB to its limit in 17 seconds and it was killed by the out-of-memory killer, with half of the runs never started. Now they queue, in the child or in the worker, and the same burst starts and finishes all of its runs; the log says when a compile waited. **This removes the simultaneous peak and not the retention:** a compile in the worker keeps for good 198 to 308 MiB for each of the first four further distinct Python components and 44 to 76 for each of the next three (mean 175), so a worker without a precompile child still holds about six distinct Python components at 2 GiB, and the seventh sat at the limit in one run and killed the container in another. A child that fails for an ordinary reason (not killed by the out-of-memory killer) falls back to compiling in the worker; that is now counted on `cleat_component_precompile_fallbacks_total{reason}` (`timeout`, `child_exit`, `record`, `artifact`, `deserialize`, `workdir`, `other`) and the WARN says where to look, because a child that fails systematically turns the flag into compiling in the worker with no other sign. Single runs on one arm64 machine; x86-64 is not measured.
- **A worker refuses to compile a component in its own process when the container has too little memory left, and releases the run instead of dying (`--component-compile-min-headroom-mb`, cleat#4397).** What a compile needs depends on the component: 800 MiB for a Python-sized one, scaled by size down to 256 MiB for a small C# workflow (measured: a C# compile peaked at +11 to +118 MiB, Python at about 500 MiB of scratch plus up to about 300 kept (198 to 308 for each of the first four further components, then 44 to 76)). **A refusal usually lasts until a restart or a larger limit**, because the memory a compile keeps does not come back. Serialising compiles removes the simultaneous peak and not the retention (198 to 308 MiB for each of the first four further distinct Python components and 44 to 76 for each of the next three (mean 175), for good), so a worker that compiles in its own process (the fallback after a failed `--component-precompile` child, and every compile with `--component-precompile=false`) ran out of memory on about the seventh distinct component at a 2 GiB limit: killed in one measured run and sitting at the limit in another. Now it looks at the memory left, from the same cgroup reading as `--memory-soft-limit`, and below the minimum it does not compile: the run is released, not failed, retried after `--component-precompile-refusal-window`, components already compiled keep running, and the refusal is an ERROR and `cleat_workflow_releases_total{check="component_compile_refused",reason="low_headroom"}` (the existing killed-child case is now `reason="child_killed"`). **This is a degraded mode, not a full-speed one:** a worker under memory pressure refuses new components until memory comes back or another worker takes the run. `0` turns it off; with no cgroup v2 limit it reads the host's memory and warns. The 800 is a measured estimate for Python and the scaling is a fit through two measured languages (see the reference).
- **A Python or C# component that calls `wasi:random/insecure-seed` no longer traps, and gets the workflow's seeded entropy (cleat#4396).** The function was shadowed with the callback for a plain `u64`, but the interface returns a `tuple<u64, u64>`, so any guest that called it died with `type mismatch: expected tuple, found u64` instead of reading anything. Nothing had exercised it: no test named the two `insecure` interfaces, and no standard-library path of the guests measured calls them, which is why it went unseen. It now returns two draws of the workflow's seeded source, so a guest that seeds a hash table or a PRNG from it gets the same pair on every replay. `wasi:random/insecure` was already shadowed correctly and is now covered too, at every WASI 0.2 minor the engine registers (0.2.0, 0.2.3, 0.2.6, 0.2.9, 0.2.10). This does not change the monotonic clock, which the same issue is still open for.
- **An agent workflow no longer sends an approval tool's raw output to the model, and the in-process `WaitForEvent` no longer prints the awaited plugin's output in its error (cleat#4390).** When an approval tool answered with something that is not JSON, `agentworkflow` put that output into the tool error, and a tool error is reported to the model on the next turn (unless the caller chose `ToolErrorFail`) and recorded in the `ToolCalls` the run returns, so a third-party model was handed whatever the approval plugin had produced, possibly after the engine had decrypted it. The in-process `WaitForEvent` used by `cleattest`, `localdev` and `embedded` printed the awaited function's output when it was not claim-shaped, the same text the engine's own copy stopped printing (cleat#4321). Both now name the output by its size and the start of its SHA-256, as `[redacted: <n> bytes, sha256=<16 hex digits>]`, so two messages can still be compared. A test or tool that read the output out of either error must read it from the plugin call's own record instead.
- **A run held through a wait now publishes the query state it set before the wait, instead of showing a client nothing for the whole hold (cleat#4358).** With `--resident-max-runs` above zero, a run that is held never returns to the worker, and the worker wrote a run's query state only when its execution returned, so `GET /api/workflows/<id>/query` returned nothing the guest had set before its wait until the run suspended or finished. The example agent's approval wait polls with 2 s sleeps, each held, so the `awaiting_approval` status it sets once before the first poll was never visible. The state is now written, fenced like the finalize it stands in for and sealed when the deployment seals query state, just before a run is held, and only when it has changed since the last write; **if it cannot be written the run is not held** and suspends as it does with residency off, which writes it. A run with unflushed events under `noPerStepFlush` is likewise not held. Residency is opt-in until #4351, so nothing that runs today changes unless `--resident-max-runs` was set; a new method, `WorkflowStore.PublishQueryState`, is added to the store interface, so a custom `WorkflowStore` implementation needs it.
- **A streaming plugin call whose stream produced no chunk no longer makes a replay hand the NEXT stream's chunks to it and run that next call's function a second time (cleat#4342).** An empty stream recorded nothing, so a replay could not tell it from a call that was not there: `[empty A][stream B]` of the same function replayed B's chunks as A's answer, and B reached the replay frontier and **ran its plugin function live again**, recording and publishing its chunks a second time. The call now records a marker, an existing record shape and no new event type (a `plugin_call_stream_chunk` with the data flag and a non-zero error code, a combination no other writer produces, kept true by a source scan), and the guest is answered `null` as it always was. **A history recorded before this change cannot be repaired**: an empty stream in it recorded nothing, so two adjacent streams of the same function with the first empty are still read as one on replay. **One shape is still wrong and is pinned:** an UNFINISHED stream (one that never sent a finished chunk) directly followed by an empty stream of the same function.
- **`create_promise`, `resolve_promise` and `reject_promise` whose promise-store write failed now replay as that failure (cleat#4335, cleat#4203).** The three calls recorded their event first and wrote the store second, so a write that failed (or a worker with no promise store) was reported to the guest as an error while the recorded history said success, and a replay of that history answered **success**. A workflow that branched on the error took one path on its original run and another after a replay. The calls now write the store first and record how it went: a failed write is recorded on the event, and the replay answers the same error, with the same message for `create_promise`, without writing the store again. The failure is part of the event's checksum and survives compaction. This also changes what a crash between the two steps leaves behind: it used to be an event whose row was never written (read from the code, not measured: the replay would answer success with an id nothing had created, and an await of it would wait for ever, because no caller can resolve a promise whose row was never written); it is now a row whose event was never recorded (the replay runs the call again, and for `create_promise` generates a new id, so the first row is an orphan that no guest was given). The known limitation this closes is removed from `docs/determinism.md`.
- **A replayed `plugin_call` whose function may be re-invoked on replay no longer runs the function live while the session is stopping, after it has suspended, or in a defer segment (cleat#4330, cleat#4285).** Every other way a plugin call arrives refused first, but the re-invocation path (cleat#1318: a registration, or a record, that carries both the idempotent and the same-value replay flags) had neither the stop refusal nor the suspension refusal, so a worker that was shutting down, or a guest that ignored a suspension, ran the function again and handed the guest its live answer. It is now refused like every other call, and answers the stop word with nothing run. **What was reachable:** `blobstore.blobGet` (a read) and `llm.embed` (a model call that costs money) are the two functions this repository registers with both flags, and any plugin whose manifest or options declare both qualifies. By policy those functions are idempotent and return the same value, so this was live work after a stop and not a duplicated side effect, unless a third-party plugin declared both flags wrongly. A structural test now reports any host call that reaches live work by a path that skips the refusal, and any step whose recorded-answer path runs live work.
- **Replay's refusal of a call recorded after a pending child await now covers a compacted history exactly where it cannot tell (cleat#4323).** The refusal (cleat#4285) exempted every record expanded from a compaction state, because compaction used to drop the drain stamps the refusal reads. Compaction now carries those stamps (cleat#4310) and records which part of a state carries them (`stamped_from` in the stored compaction state, absent in a state written before it), so only the records of a state compacted by an earlier build stay exempt. A history compacted by this build that holds a call after a pending child await is now refused loudly, as an uncompacted one is, where it used to be replayed quietly and the call ran again.
- **A history that holds a `call_attempt_failed` event (any call that retried) can be compacted again (cleat#4316).** Compaction had a code for that event type and no capture arm, so it refused the whole history, wrote no state and deleted nothing: such a run was never compacted and its history grew without bound, and, because the worker orders compaction candidates by history size and tries ten per store per tick, enough of them would have left no attempt for any other run. This was introduced after 0.5.0 (the event type and its code are not in the 0.5.0 tag), so it never shipped. The capture and expansion now carry the four fields the store persists for it (service, operation, attempt, error). A new test reads every `EventType` declared in `types.go` and requires each to be compactable or named as refused with a reason, so the next new event type cannot poison compaction the same way. **Not changed here:** a run whose compaction is refused for any reason is still retried every tick and still takes a candidate slot; a generic backoff is tracked separately.
- **A run whose history was compacted down to nothing no longer starts over and repeats every call it had made, and compaction now keeps the drain stamps (cleat#4314, cleat#4310).** (1) With a compaction limit of 1 the whole history is compacted and the tail is empty, and the executor used to apply the compaction state only to a non-empty tail, so the resumed workflow re-executed from the start: measured on the real store with a ten-call run compacted after its fourth call, the service received **ten** calls instead of six. The executor now applies the compaction state whenever there is one (`replayHistoryFor`, shared by both executor paths). A limit of 2 or more never produced an empty tail (measured across limits 1 to 6 and up to three events past each: the empty tails were exactly the limit-1 shapes), so the exposure was a limit of 1, set by `--compaction-threshold` or a definition's `max_history_length`; neither has a minimum, and none is added, because the executor is now right for it. (2) `InDeferPhase` and `InDeferSegment` were not carried through compaction (a record that went in stamped came back unstamped, for every event type), so anything that reads them saw a compacted drain or segment record as one written by the workflow body. They are now captured and restored for every event type, in both directions. **What this does not do: records compacted BEFORE this release have already lost their stamps and stay unknown;** the stamps of events compacted by an earlier build cannot be recovered. The stamps are carried for every event type, including `call_attempt_failed`, which could not be compacted at all until cleat#4316.
- **A Java guest stops at a child await that must suspend, as it already did at `sleep` (cleat#4285).** `awaitChild`, `awaitAllChildren` and `awaitAnyChild` answered the host's suspend word (`1<<62`) with `CleatResult.err("... workflow must suspend")`, an ordinary value, so a guest that handled the value and carried on made its next call, which the host recorded after the pending await and ran a second time on the resume. They now throw `SuspendSignal`. A guest that tested the old error to detect "the child is not done yet" no longer sees it, because the call does not return in that case; poll with `pollChild` for a non-blocking check. `Agent.runAgent` is fixed by the same change: a child that was still running used to surface as `RuntimeException("agent: await child ...")`, failing the agent, and now suspends the workflow until the child finishes. This is step 2 of #4285; the host-side refusal of fresh work after a suspend, which covers every SDK, is separate.
- **A timed-out `await_promise` followed by a second await that finds the promise settled now replays as two answers (cleat#4277).** A workflow awaits a promise with a timeout, the await times out, and the very next call awaits the same promise and finds it already settled. The history was `[await_promise, promise_resolved]`, which is byte for byte what ONE await records when it is answered on a wake, so a replay handed the FIRST await the resolution where the original run had been told it timed out (a rejection was the same). A workflow that counts its timeouts or branches on one then took a different path on replay. The settlement that an await's first read of the promise produces is now recorded with a marker, and a replay ends the first await's run before it: the first replays as the timeout it was and the second as the resolution. A pair recorded without the marker still replays as it always did.
- **A Python workflow can call `datetime.strptime`, `time.strptime`, `Counter.most_common` and the `cp1252`, `shift_jis`, `iso-8859-15`, `utf-8-sig` and `idna` codecs without importing anything extra (cleat#4266).** `componentize-py` keeps only the standard-library modules imported while the component is built, and these calls import a helper (`_strptime`, `heapq`, an `encodings` module) the first time they run, so they raised `ModuleNotFoundError` or `LookupError: unknown encoding` at run time even though the workflow's own imports were all at the top. `cleat_sdk` now imports those helpers, and every workflow imports `cleat_sdk`, so they are in every component. It costs about 0.4 to 0.5 MiB of component size (2.5 to 3 percent, measured on warm builds). `cleat vet`'s PY015 no longer warns for these calls. **This is a short measured list, not a preload of the standard library, and other lazily importing calls are unchanged:** a module that is not imported at the top level of the workflow, and not in this list, is still missing at run time. See the Python SDK README.
- **A Python or C# workflow execution no longer leaves its host-function registrations behind (cleat#4257).** Every component execution registered one registry entry per linked host function (57 on a minimal guest: 50 cleat imports, 7 WASI determinism) and nothing ever removed them, so each execution kept its per-execution backend, and through it the execution session, reachable for the life of the process. An execution now removes exactly the entries it registered when it returns, by any path, after its store and linker are released. Ids are now minted from a counter and never from the registry's size, which would have collided as soon as anything was removed. Also removed: two write-only registry fields and three dead C statics in the component path. Core-module (Go, Rust, AssemblyScript, TinyGo) executions were not affected.
- **A heartbeat call resumed after a lost worker now carries the idempotency key of the step its first incarnation started at, not a later one (cleat#4247).** `DurableCallWithHeartbeat` records one `heartbeat` event per tick. When a worker was lost mid-call, the reclaimed run replayed those heartbeats, which advanced the step, and then ran the call again with an idempotency key derived from the step AFTER them: a different key from the first incarnation's, so a service that deduplicates on the key performed the call a second time. The replay now remembers the step of the first heartbeat it consumes (the step the call started at, since nothing else is recorded while it runs) and the fresh call derives its key from that; the events it records still take the session's own steps in order. A call that was lost before any heartbeat was recorded has nothing to recover and is unchanged. This is the same rule `DurableCallWithRetry` has followed since cleat#1145. Whether a given service sees a duplicate depends on the caller forwarding the key and the service deduplicating by it; what changed is the key the engine hands the caller.
- **A retried call that has no attempt to make no longer panics the worker (cleat#4244).** A retry policy with zero or negative max attempts is now refused instead of crashing the worker: `DurableCallWithRetry` with `maxAttempts` below 1 never entered its retry loop, so the terminal event was built from a nil error and the host panicked. The Go SDK reaches it with a `cleat.RetryPolicy` that sets no `MaxAttempts`, and the Rust, Java and Python SDKs pass the value unvalidated. The engine now refuses it at the entry with the same bad-parameter result an unreadable non-retryable list gets, makes no call and records nothing, for a fresh call and a replay alike; a call that is being stopped (a defer segment, a shutdown, a refused event write) still answers the suspend sentinel, which wins over any refusal. The same nil error was reachable on a resume: `DurableCallWithRetry` records each failed attempt, so a worker lost mid-policy leaves attempt events and no terminal event, and the reclaimed run continues from them. When the recorded attempts already equalled the resumed policy's `maxAttempts` (reachable when a worker restarts with a lower `--max-retries` than the run that recorded them), the loop never ran, the terminal event was built from a nil error and the call dereferenced it. The resume now makes no further service call and records the same retries-exhausted failure a policy that ran out normally records, carrying the error of the last recorded attempt. Its error class is not carried (only the message is read back from the attempt event), so the terminal event's class is empty. What a worker did with the panic was not established.
- **A compacted history checked only the NAME of a recorded signal send, not the workflow it was sent to (cleat#4231).** Compaction kept a `signal_workflow` record's signal name, payload and outcome and dropped its target run, so a replay of a compacted send could not tell a send to another workflow from the recorded one, and a workflow that had changed which run it signals replayed the old send as its own. Compaction now carries the target (it is the record's `run_id` column, so no event checksum changes). A history compacted by an earlier build has no target on its send, and for those records the replay still compares the name only, as it did.
- **A call made under a retry policy kept performing attempts after one of its events could not be written, and a reclaim then performed them all again (cleat#4210).** cleat#4160 stopped a run at its next host call once a recorded event's write was refused, but a retried call makes several service attempts inside ONE host call and writes each failed attempt's event before its backoff, and the attempt loop never looked at that stop. So after the first failed attempt's write was refused the loop made the next attempt for real, reported success to the guest, and left none of it in `event_history`; a worker lost afterwards replayed the shorter history and performed the call again. The loop now returns the stop before every attempt after the first. Found by the fault-injection harness (cleat#4169): scenario `retry`, fault `dbwrite` at the call's first and second attempt, which failed on every run; `R#3` passed because no attempt follows the last one. Measured: those two cases fail 3 of 3 on develop and pass with the guard, and kill-then-reclaim for the same scenario still recovers.
- **FIX: a replayed `acquire_lock`, `release_lock` or `set_scope` over a recorded event that belonged to another call swallowed that event (cleat#4201).** The three replays advanced the step before they checked the event's type, so a guest that reached one of them where the history held a different event (a code change between runs, or non-determinism: the cases replay divergence exists for) got error code 1, was moved one step on in the history, and reported no divergence and no replay-failure metric. They now check the type first, leave the step where it was and report the divergence, as every other replay checked here already did. Measured on a session in replay over a `create_promise`: the control (`resolve_promise`) left `stepCount` at 0 and the three left it at 1; after the fix all four leave it at 0 and each call over its own event still consumes exactly that step. Not measured: what the guest's next call did against the misaligned history. A loose scan (`advanceReplayStep(` followed by an event-type comparison within a few lines, not before it) matched 8 more replay blocks that were NOT read, and are filed as cleat#4206 for the same check.
- **A Python or C# workflow that registered a defer and then slept ran the defer's cleanup at its first suspension, and could not resume (cleat#4194).** The component path drained a guest's defer table at EVERY suspension; only a defer segment is meant to drain, and the core-module path already guarded the call with `deferPhase`. So `h.defer_func(cleanup); h.call(...); h.sleep(5)` made the cleanup call while the workflow was merely waiting, recorded it in history at the step the workflow's next call belonged to, and the resumed run failed with `replay divergence at step N: workflow called ... but history has <the cleanup>`. **Present in 0.4.0 and 0.5.0** (the unconditional call arrived on 2026-09-04 with the stop-is-unrepresentable change, #667; measured by reading `v0.5.0:engine/component_cgo.go`, not by running that release). The drain is now taken only in a defer segment (`deferPhase`) and when the suspension is a **continue-as-new**, which ENDS the run: a component guest that raises its suspend sentinel after `continue_as_new` (the SDK's own pattern) does not drain by itself, so without that second condition its cleanup would never run, where a Go guest runs it once. Defer segments (a failed, terminated or killed run's cleanup) are unchanged. Held, for Python and for C#, by a sleep test (the cleanup does not run at the suspension) and a continue-as-new test (it runs exactly once); each is red under the mutant that breaks its side.
- **FIX: a Python or C# workflow whose host call took longer than `--wasm-instance-timeout` was killed (cleat#4174).** A durable call, a plugin call or a streaming plugin call that spent more than 30 s (the default) waiting in the host, an LLM call or a slow API for example, failed the run with `execution time limit exceeded (30s wall-clock budget; configure with --wasm-instance-timeout)`, against the flag's own help ("time the guest spends blocked in a host call ... is NOT charged"). Measured on a stock worker with one durable call to a service that sleeps and nothing else: a 25 s service completed, a 40 s service **failed after 44 s** with the call dispatched once and the service answering. The core-module path (Go) brackets host time (`hostBudget`) so the fence charges only guest execution; the component path (Python, C#) did not. It does now: one bracket in the component callback dispatcher covers every host import, as `hostFunc` does for core, and the guest's deadline is re-armed with what it has left when a host call returns. **The fence still kills a runaway guest**: a guest-side tight loop is killed at the timeout, with or without a host call before it (`TestASlowHostCallIsNotChargedToTheInstanceFence`). That test runs through a real worker with a 10 s fence and a 16 s host call (Python durable call, plugin call and streaming plugin call; a Go core control) and `TestCSharpASlowHostCallIsNotChargedToTheInstanceFence` does the same through a real C# component. **v0.4.0 and v0.5.0 are affected, by reading both tags' source** (their `engine/component_cgo.go` has no bracket and their core backend does); not executed there. A side effect, as on the core path: the guest's execution budget now starts when the guest starts running, not when the store is created, so time spent instantiating the component (CPython's own start-up, for Python) no longer comes out of it; instantiation still runs under the timeout as its own bound.
- **Rust and TypeScript: a side effect asks the host first, so its function runs exactly once across the first run and every replay** (cleat#4113, part 4 of 6; the TypeScript guest is the Rust `cleat-js-plugin` over the Rust SDK). Rust gains `HostCalls::side_effect_with(f)`, `side_effect_typed_with(f)` and the lookup `side_effect_recorded()`; the existing `side_effect(&str)` and `side_effect_typed(&T)` take an already computed value, so they cannot freeze anything, and their docs say so and name the new methods (nothing is removed). TypeScript's `ctx.sideEffect(compute)` keeps its signature and now asks first, synchronously, so the order of host calls in the history is unchanged. Verified through really built guests: the function ran once in the first run and 0 times in the replay, for both. `scripts/sdk-host-call-coverage-baseline.json`: Rust surface 73 to 76 methods, covered 58 to 59 (`side_effect_recorded` and `side_effect_typed_with` have no fixture call). **UPGRADE NOTE: a guest built with this SDK needs a worker that has this version's `cleat_side_effect_recorded` import, or it fails to link.** For Rust that is a module that calls `side_effect`, `side_effect_with` or `side_effect_typed_with`; **for TypeScript it is every workflow rebuilt with this plugin, including one that never calls `sideEffect`** (measured on `answer.ts`: the import count in the built module is 0 on develop and 1 here, because the plugin imports it unconditionally). Upgrade the workers before deploying rebuilt guests; guests already built are unaffected.
- **Java: `HostCalls.sideEffectOnce(Supplier<String>)` asks the host first, so its function runs exactly once across the first run and every replay** (cleat#4113, part 5 of 6). `sideEffect(String)` takes a value computed before the host could be asked, so it cannot freeze anything; its javadoc says so and points at the new method (nothing is removed). A new name rather than an overload, because the stop-bit guard finds a method by name and checks the first declaration only. Verified through a really built TeaVM guest: the function ran once in the first run and 0 times in the replay. A second `@CleatEntry` in a fixture needs its generated export wrapper named from the fixture's main class, or TeaVM drops the export and the build says the entry is not exported. **UPGRADE NOTE: a Java module that calls `sideEffectOnce` imports `cleat_side_effect_recorded` and needs a worker that provides it, or it fails to link;** not measured: whether a module that never calls it still carries the import. Upgrade the workers before deploying such a module.
- **Python: `HostCalls.side_effect` takes a function and asks the host first, so the function runs exactly once across the first run and every replay** (cleat#4113, part 3 of 6). It took the already computed value, which could not freeze anything (and did not match `LocalHostCalls.side_effect(fn)` or the Go method, nor its own docstring). `side_effect(fn)` now asks `side-effect-recorded` before calling `fn`; the string form still works and now gets the recorded value on replay instead of a failure, but its computation still runs on every replay, and the docstring says so. Verified through a really built component: the function ran 0 times in the replay, 1 in the first run. `python-sdk/cleat_sdk/_wit` was regenerated with componentize-py 0.25.1 and the diff is exactly the new import.
- **A parent's await on a child that continues as new could be handed `{}` as the child's final result, on PostgreSQL, MySQL and SQL Server, and a sharded store (cleat#4069).** `GetChildResult` followed the child's continue-as-new chain to its last run and then read that run's row in a separate statement; if the chain moved on in between, it read a run the chain had left (finalised `done` with an empty result) and returned it as a settled outcome, which the parent then recorded durably in its own history. It now asks for a successor again after the read and keeps following the chain, as `GetTerminalRun` has since cleat#4061. Reproduced on all three dialects before the fix (13 to 69 wrong settled answers in a few hundred polls while the chain moved; none with a chain that did not move) and none after.
- **A component guest can now receive a host-call response up to 2 MiB, up from 64 KiB, and Go and Rust core-module guests grow to the same ceiling** (cleat#4132). The component path allocated `make([]byte, 65536)` before every host call, so a service reply, plugin result or fetched body over 64 KiB failed with call-error 7 for a Python or C# workflow however large the host's own was, where a Go workflow could receive up to 1 MiB and a Rust one only 64 KiB; AI-app responses routinely exceed 64 KiB. The 26 dispatchers now share one buffer that is **sized to what the host call writes** (so a 200-byte reply allocates 200 bytes, not the ceiling), up to the new `--wasm-max-response-bytes` / `engine.MaxHostCallResponseBytes`, default 2 MiB. Over the ceiling the call still fails visibly with code 7 and the prefix. The Go adapter's `_cleatOutBufCeiling` is raised from 1 MiB to 2 MiB, and the Rust SDK's fixed 64 KiB buffer now starts at 64 KiB and **doubles on each reported truncation up to 2 MiB** (as the Go adapter does since cleat#1384; the call that truncates cannot be rescued, so the first oversize response on Go or Rust fails and the buffer is larger for the calls after it; the TypeScript SDK rides on the Rust one and was not separately measured). **A guest-compiled ceiling is not operator-configurable:** raising the flag above 2 MiB does not raise what a Go or Rust workflow can receive until it is rebuilt (documented in `worker-config.md`). The new setting is deliberately **not** `--wasm-output-buffer-size`, which sizes the entry-point input and result regions in linear memory and would grow every instance by 4 MiB at 2 MiB. **One response is unchanged in every language: an `await_signals` payload stays at 65,535 bytes (its result word carries a 16-bit length), and `poll_signal` / `poll_update` still truncate silently on the host (reported in review, predates this change, not changed here).** **Affected: v0.5.0.**
- **A replayed host call that meets some OTHER event with history still unread no longer runs the rest of the replay fresh** (cleat#4157, the class of cleat#4153). `ContinueAsNew`, `ContinueAsNewWithVersion`, `RegisterUpdateHandler`, `CreatePromise`, `DurableDefer`, `ResolvePromise`, `RejectPromise`, `DurableCompleteUpdate`, `SignalWorkflow` and a waiting `DurableAwaitSignals` called `exitReplay()` at a foreign event and went on as a fresh call, so every later call already recorded in the history took its fresh path: **a service call recorded after it executed AGAIN (a duplicate side effect) and the new event was appended at a step that already had one.** `ResolvePromise` and `RejectPromise` also consumed the foreign event first. They now report a replay divergence (error code 1, the step and both event types in the message, the failure metric), leave the event unconsumed and the session replaying, and append nothing. **Affected: v0.5.0**, measured with the new guard run against the tag (8f9a59b4): exactly those ten calls. Measured through `SignalWorkflow` on a history the original run produced (a send refused for authorization recorded nothing on v0.5.0, the guest made a durable call, and the replay's send then ran fresh): the recorded call executed a second time and two events were appended to the history being replayed. **Upgrade note:** a workflow whose code now makes a different call at a step than its history recorded fails with a replay divergence where it used to continue (and duplicate); a no-wait `await_signals` that timed out in a history written before cleat#4151 recorded nothing, and is NOT a divergence: it replays as the timeout. `TestNoHostCallLeavesReplayWithHistoryUnread` runs every `HostHandler` method, from the interface, against every `EventType`, so a host call added later is probed without being listed. Classified by reading, not changed: five sites resume the call's own pending or failed record (`AwaitChild`, `AwaitAnyChild`, `replayAwaitAllChildren`, `AwaitPromise`, `replaySetScope`), which is the history's last event when a run is resumed; whether a defer segment's drain can append after one is not measured.
- **A plugin stream of exactly one finished chunk succeeded fresh and failed on every replay of its own history (cleat#4117).** `plugin_call_streaming` records a stream-level failure as one synthetic chunk at index 0 with `finish` set, and a stream function that sends a single final chunk records the identical row, so replay read the success as a failure whose message was the chunk's text. Any workflow that streamed a short answer in one chunk (a tool returning its whole reply as one chunk) took the error path after every suspension or worker loss. A chunk the plugin produced is now recorded with `stream_data`, and a lone finished chunk is read as a failure only if it does not carry it. **Era rule:** the marker is on the success side, so every record already in `event_history` replays exactly as before; a one-chunk success recorded by an older host still replays as the failure, since nothing recorded then distinguishes it. A worker older than this release replaying a newer history ignores the key and keeps the old behaviour; and because a checksum is re-derived from the parsed record, such a worker may also hash a new chunk differently in a mixed-version window (the same property `stream_err_code` has; from reading the code, not measured).

- **A worker flag's default and its engine constant can no longer disagree silently, and `--wasm-instance-timeout`'s help said the opposite of what the engine does (cleat#4172).** Each default now lives once, in the engine, and the worker's flag takes it from there: `--wasm-instance-timeout`, `--wasm-wall-clock-ceiling` (new `engine.DefaultWasmWallClockCeiling`), `--wasm-memory-max-mb`, `--max-retries` and the four `--batch-flush-*` flags (new `engine.DefaultBatchFlush*`, which `NewAdaptiveFlusher` and `NewTenantFlusherRegistry` also use; they each held their own copy of the four numbers). **No default changes value.** Three tests in `cmd/cleat-worker/every_engine_default_has_one_owner_test.go` keep it so: every exported engine `Default*` is either used by the worker or listed with the reason it has no flag; a flag that restates an engine value must be declared from it (a literal that merely equals it today is reported, which a value comparison cannot see) and carry its value; and a flag that deliberately overrides an engine default is a recorded decision that fails when either number moves. **One override is recorded, not fixed (cleat#4171):** `--compaction-threshold` stays 100 against `DefaultCompactionThreshold` 1000, **a deliberate override**; `--wasm-output-buffer-size` was the other, and is now 1 MiB like the engine's (the cleat#4171 entry above). **Text corrected:** `--wasm-instance-timeout`'s help, its startup-refusal message and `docs/reference/worker-config.md` said "0 disables the timeout"; the engine reads a value of 0 or less as the 30 s default, so an operator who set 0 to turn the fence off still had it (`TestAZeroInstanceTimeoutIsTheDefaultNotDisabled`). The documented-default check (`TestEveryDocumentedFlagDefaultMatchesTheCode`) compares the docs with the flags; this change makes the flags comparable with the engine, so the chain docs, flag, engine is checked end to end for the flags the new tests name.
- **A workflow that awaited a promise that was not yet settled, and was then replayed after it resumed, ran every durable call after the await a SECOND time on every later replay, and could take a different branch than the original run (cleat#4177).** `await_promise` left replay at its own pending record while history continued past it: a completed await records its outcome at the NEXT step (the pending row stays), and a timed-out await records nothing, so the guest's next call is recorded straight after the pending row. Every later replay (after a sleep, a signal, a crash or reclaim, or a defer segment) then re-ran everything after the await, and a promise that had settled in between turned a recorded timeout into `resolved`. The stored history looked correct because flush's immutability guard keeps the duplicate events out, so the side effects ran twice with nothing to show it. A replay now answers the await from history (the outcome record that follows, else the timeout it was) and stays in replay. **`set_scope` had the same defect after a failed acquisition (cleat#4177):** the retry that ends a run of failed attempts is recorded at the next step, so every later replay re-acquired the concurrency key and re-ran what followed. Measured against a real event_history, five wakes after the key was free gave five acquisitions. `await_child` and `await_all_children` were measured with the same probe and are not affected (their completion overwrites the pending row at the same step); `await_any_child` was fixed in cleat#3391. Present in v0.5.0, which has the identical code.
- **A terminated or cancelled workflow's defer segment ran the user's side-effect FUNCTION before refusing to record its value (cleat#4143).** `side_effect` has two host calls, the lookup (`side_effect_recorded`, cleat#4113) and the record, and an SDK that asks first runs the user's function between them, which may call an API. The segment's refusal covered the record but not the lookup: at the replay frontier (a segment over a run with history starts in replay, so the body's first new side effect arrives there) the lookup answered "not recorded" with no stop check, so the function ran for a workflow that had already terminated and only its record was refused. Measured through the real C# SDK: the defer body saw the function run once in a segment over a history cut at the frontier. The lookup now refuses at the frontier before it answers, and a recorded value is still read. **Not in v0.5.0**: the lookup arrived after it (#4119, 2026-11-19), and no SDK on `develop` asks first yet, so this closes the hole before the SDKs that do (cleat#4146 to #4149, #4116) land.
- **A terminated or cancelled workflow's defer segment recorded the body's `ContinueAsNew` and then lost its cleanup (cleat#4159).** A segment replays the run's history and the body's next call arrives at the replay frontier. When that call was `ContinueAsNew` or `ContinueAsNewWithVersion` the host recorded a `continue_as_new` event in the history of a workflow being terminated, and returned success. A guest that went on, as the Go guest did because its adapter did not test the stop sentinel on this call, ran into its own defer drain, where the cleanup's call was refused and the whole defer table consumed: **the registered cleanup ran 0 times**, where an ordinary resume runs it once. No continuation run started and the workflow ended terminated, which is why this went unnoticed. Measured on a real worker. Both calls are now refused in a defer segment, and every SDK treats the refusal as a stop: the Go adapters, Rust (`stop_requested`) and Java (`Memory.throwIfStopped`), which both read a stop as an error code of 0, a success; Python and C# already did. **Affects v0.5.0** by reading the tag's source (no stop check in `ContinueAsNew`, terminate defer segments present); the loss itself was measured on `develop`, not on a v0.5.0 build.
- **FIX: a recorded event whose durable write fails now stops the run instead of letting the guest carry on past it (cleat#4160).** A write that failed past the flush retry window was logged (`recordEvent flushEvent failed`) and ignored, and the guest ran on: measured with a mock database and two durable calls, both calls executed, two events were in memory and only the second was written (step 1 present, step 0 missing), and nothing suspended; with a permanent write error both executed and none was written. The segment-end write heals such a hole if the database is back and the worker survives to the end of the segment; a worker lost before then replays the persisted prefix, reaches the hole and re-executes every step after it. Now the first failed write (other than a lost fence, whose handling is unchanged) sets a stop on the session: the NEXT fresh host call is refused with the stop, the run suspends for 5 seconds, and on reclaim at most one step runs again instead of everything after the hole. **A quota refusal** (`event quota exceeded`, `--max-quota-events`) is now a typed error (`ErrEventQuotaExceeded`), is no longer retried as if transient (each refused write cost the whole 750 ms flush window), and is answered with the event cap's continue-as-new. New metric `cleat_event_write_failures_total{reason="quota"|"error"}` and a WARN log `recorded event could not be written; stopping the run at its next host call`. **v0.4.0 and v0.5.0 are affected**; read from the v0.5.0 source (the write failure is logged and the guest continues), not executed there. **Operator-visible change:** a run whose database refuses its events for a permanent reason (not quota) is now suspended and re-attempted every 5 seconds instead of running on and failing at the segment-end write; the metric and the WARN log are how to see it, and **there is no bound yet** (no counter survives a suspend: `reclaim_count` is incremented only by the reaper, so a bound is filed as a follow-up). **Not measured:** a worker lost between the failed write and the segment end, end to end. `TestEveryRecordedEventSiteIsClassified` makes every function that records an event either check the stop or carry a written reason it need not.
- **A terminated or cancelled workflow's defer segment no longer makes the body's next call, takes a lock, or records a side effect** (cleat#4143, cleat#4140). A defer segment replays the run's recorded history and so starts in replay, which means the body's first new call arrives on the **replay** half of the host call, at the end of the history. `stopBeforeNewWork`, the refusal that keeps a segment to its defers, sat only on the other half for `durable_call`, `durable_call_heartbeat`, `plugin_call`, `plugin_call_streaming`, `side_effect` and `acquire_lock_ms`, so the replay half left replay and went on to the fresh path, which did the work. Measured on a real worker (PostgreSQL, `executeWorkflow`, an HTTP service) with an ordinary resume as the control: a run killed after registering a defer, then **terminated**, made its body's next call `work/body` and **never ran the registered cleanup**; cancelled, the same. The refusal now sits at the top of `freshCall`, `freshCallWithHeartbeat`, `freshPluginCall`, `freshPluginCallStreaming`, `freshSideEffect` and `freshAcquireLock`, which both ways in reach, as `freshSetScope` does (cleat#4091); `DurableCallWithRetry` is covered through `freshCall` (it was reached the same way). A defer body's own calls still run (`inDeferDrain`), and `release_lock` is unchanged on purpose: a cleanup must be able to release. The stop-site inventories are re-keyed to the new sites, and `TestEveryReplayToFreshHandOffReachesARefusalOrIsNamed` fails when any function that leaves replay reaches neither a refusal nor a named reason. Narrower than "every terminate": a wait (sleep, await) is shielded because the SDK polls for updates before it and a segment refuses that poll, so the exposure is a history that ends where the body's next operation is one of the calls above. A component guest (C#) hits the same frontier, because only a failed or dead-lettered segment is armed with stop-at-last-stoppable. **Affects v0.5.0**: the tag has the defer-segment arming in `cmd/cleat-worker/setup.go` and the entry-only placement in all six functions (read from the tag's source; v0.5.0 itself was not run).
- **A call under a retry policy made only ONE attempt, and failed on its first failure, when it was the first thing a resumed run did after replaying its history (cleat#4152).** A run that is lost and picked up again (a worker crash, a reclaim, a deploy or shutdown) replays its recorded events, and a `call_retry` that follows the last of them directly arrived on a session that was still replaying with nothing left to replay. `DurableCallWithRetry` looked for attempts to resume, found none, and handed the call to the plain replay path, which makes one call without the policy: measured on a real worker, a service that fails twice and then succeeds was asked once and the run ended `failed`, where the same call in the run's first segment, or after a sleep or an await, was asked three times and succeeded. The host-retry budget check sat on the other branch, so a policy too long for the budget was not judged there either. The call now leaves replay at the frontier and takes the fresh path, so it gets its whole policy, its budget check and, in a terminate's defer segment, the same refusal as any other new work. A run that waited first (an update poll leaves replay) was never affected, and neither was one that suspended mid-policy. **Affects v0.5.0**: read from the tag's source, not run. Retry policies built in the SDK's own loop (above the host-retry budget) are unaffected, and the engine has no retry loop for heartbeat or plugin calls.
- **`cleat vet` and `cleat build` no longer refuse `time.Now()`, `crypto/rand`, `math/rand` or a map range inside the function literal passed to `SideEffect` / `SideEffectTyped`** (cleat#4123). With `side_effect` freezing a value (cleat#4113) that function is where those belong, and the closure scan refused them there (E003, E017, E021), so the feature could not be used for what it is for. The exemption covers only the **value**-nondeterminism codes (E003, E007, E017, E018, E021) and only in a literal written at the call, including the explicit `SideEffectTyped[T](h, ...)` form: a goroutine (E001), channel (E002), interface call (E008) and the rest stay refused inside it, and the same construct elsewhere in the workflow, or after the literal, is still refused; a `SideEffect` method on a type that is not `cleat.HostCalls` earns nothing. Verified by building a fixture in which each construct appears inside and outside a literal (exempt inside, refused outside), and by four mutants: nothing exempt (the exempt rows go red), everything exempt inside the literal (the goroutine, channel and interface rows go red), the explicit-instantiation form not unwrapped, and map ranges not exempt. **Measured, and not what the issue assumed:** a named function passed to `SideEffect` is not refused today either, because the scan validates only functions that call a host method; that is pinned by a test.
- **A component guest no longer receives a garbage `code` with a failed host call that answers in the simple layout** (cleat#4107). `decodeCallOutcome` read the call-failure code from bits 8-39 for every layout, which is right for `packDurableCallResult` and wrong for `packSimpleResult`, whose bits 8-39 are 24 zero bits and the **low byte of the message length**: a cron refusal with a 48-character message arrived as code `0x30000000`, and one whose message was a multiple of 256 bytes as 0. It is now 0 (unclassified) for every simple word; the errCode byte is a different taxonomy (4 is "quota", where call error 4 is "invalid request") and is deliberately not mapped onto it. The pairing is structural: the extractor parameter became a `hostWordLayout` that chooses the string extractor and the code rule together, so the two cannot disagree. Affects the five dispatchers that answer in the simple layout: child-workflow, child-workflow-with-options, side-effect, fetch and schedule-cron; SDKs mapped the garbage to the unclassified base class, which is why nothing visibly broke.
- **A component guest no longer receives a garbage `code` with a failed host call that answers in the simple layout** (cleat#4107). `decodeCallOutcome` read the call-failure code from bits 8-39 for every layout, which is right for `packDurableCallResult` and wrong for `packSimpleResult`, whose bits 8-39 are 24 zero bits and the **low byte of the message length**: a cron refusal with a 48-character message arrived as code `0x30000000`, and one whose message was a multiple of 256 bytes as 0. It is now 0 (unclassified) for every simple word; the errCode byte is a different taxonomy (4 is "quota", where call error 4 is "invalid request") and is deliberately not mapped onto it. The pairing is structural: the extractor parameter became a `hostWordLayout` that chooses the string extractor and the code rule together, so the two cannot disagree. Affects the six dispatchers that answer in the simple layout: child-workflow, child-workflow-with-options, side-effect, fetch, schedule-cron and durable-defer (the last since cleat#4079 part 3); SDKs mapped the garbage to the unclassified base class, which is why nothing visibly broke.
- **`side_effect` freezes a value, as `docs/migration/from-temporal.md` §6 already said it did (cleat#4113).** The host compared the value a guest passed with the one in the history and **failed the replay when they differed**, so a side effect holding anything that is not reproducible (the guide's own `uuid.NewString()` example, a clock read, an API answer) failed its first replay; and every SDK computed the value before asking, so the function ran on every replay too. **Affected: v0.5.0.** Two changes, the first in this PR and the SDK halves following one PR per SDK: (1) `cleat_side_effect` now **returns the recorded value on replay whatever the guest passed**, so a component built before this change stops failing; its function still runs on replay, because it cannot know better. (2) A new additive import, `cleat_side_effect_recorded` (WIT `side-effect-recorded`, ABI.md §2.43a), lets an SDK ask whether the history already holds the value **before** running its function, so the function runs exactly once across the first run and every replay. **UPGRADE NOTE: upgrade workers before rebuilding components** — a component that imports `side-effect-recorded` is refused at instantiation by a worker that predates it, as for any newer import. **What replay no longer detects:** a side effect whose function recomputes a different value used to fail the replay as a non-determinism bug; that is now the normal case and is not reported. The function a side effect runs must not make host calls (each consumes a step), the same rule Temporal states.
- **`run_detached` / `start_detached` no longer report success and record a made-up run id when the child-workflow store refuses the start** (cleat#4114). The engine dropped the store's error, recorded `detached-<name>-<step>` as the run id and returned success, so a guest was told a run had started that no store ever issued, and the recorded id looked real to anything reading the history. The guest now gets error code 3 with `detached run "<name>": start failed: <the store's text>` in the run-id buffer (`start_detached`; `run_detached` has no buffer, so its guest sees the code), the same code `child_workflow` gives for a failed start. **The refusal is recorded** (a `run_detached` event carrying the message and no run id; the payload and compaction now carry that field) so a replay refuses again with the same text instead of finding a different event where this one should be. **Affected: v0.5.0.** **Mixed versions:** a worker older than this release replays such an event as a start with an empty run id. With **no** child-workflow store configured (dev runners, unit tests) the synthesised id is unchanged, as for `child_workflow`; whether that should be an error is a separate decision.
- **A component guest's request payload is now bounded by `--wasm-max-string-len`, as a core-module guest's already was, and the limit is 2 MiB for every language** (cleat#4130). The component path copied every guest string argument whole (`readStrArg`, no length check), so a Python or C# workflow could hand the host a request, child input, signal, log line, fetch body or side-effect value as large as its own memory, while a Go or Rust core-module guest was refused over the limit. All 33 such reads in `engine/component_callbacks.go` now go through `readPayloadArg`, which compares against the **configured** `engine.MaxWasmStringLen`. A refused call runs no handler method and records no event, and refuses the way the dispatcher already refuses a bad name: err(call-failure) classified invalid-request with the argument, its size and the limit in the text; `errBadParam` for a call that returns a u64; and a trap (or `""` while draining defers) for a call that returns a bare string. **The default is now 2 MiB (2097152) everywhere**, matching Temporal's per-payload limit and DBOS's guidance: the worker's `--wasm-max-string-len` was 64 KiB and the engine package's `DefaultMaxWasmStringLen` was 1 MiB, and the flag is what a running worker used; the flag now takes its default from the constant and a test pins them together. **Behaviour change:** Python and C# requests over 2 MiB are now refused instead of stored, and Go and Rust core-module requests may now be up to 2 MiB, up from 64 KiB. **Affected: v0.5.0.** Responses are a separate bound (cleat#4132).
- **Python's own "wait forever" returned at once: `await_signals(names, 0)` came back `timed_out=True` within seconds, and `sleep_ms(2**63-1)` completed immediately (cleat#4105).** The Python SDK spells "no timeout" as `i64::MAX` ms (`await_signals` with `timeout_seconds <= 0` sends it, `INFINITE_TIMEOUT_MS`), the host multiplies the milliseconds a guest hands it by `time.Millisecond`, and that product wraps negative past 292 years: `i64::MAX` ms is **-1 ms**, so the wake-up landed in the past. **Measured on a real worker** (PostgreSQL, a Python component built from the repo SDK, the unfixed and the fixed binary on one database, Python 3.12, componentize-py 0.25.1): `await_signals(["go"], 0)` returned `{"timed_out": true}` within 3 s, with no signal sent; a control with a 4 s timeout behaved as asked (`ready` at 2 s, timed out after 4 s) on both binaries; `sleep_ms(2**63-1)` was `done` within 3 s. **After the fix** the same wait-forever run stays `ready`, and a signal delivered to it ends it with `timed_out: false`; the sleep stays `ready`. **A replay of such an await also reported a timeout that never happened** (measured through the engine, not on a worker). The same wrap hit other calls, **measured through the engine**: `await_promise` wakes now; a schedule-invoke delay past 292 years is delivered at once; a lock TTL that large reaches the store negative (a lock born expired); a retry policy with such an interval passes the host-retry budget check; the retry backoff product and the WASI sleep wrap too (the backoff by arithmetic, pinned by test rows, not run through the engine). **One site also panicked:** `durable-call-heartbeat` with an interval of 0 or less reaches `time.NewTicker`, which panics (`non-positive interval for NewTicker`). **Measured on a real worker** (a C# component, same method): the worker's workflow-level recover turned it into one run with `status=failed` and `error: panic: non-positive interval for NewTicker`; **the worker survived and the next workflow ran normally**, so this was a guest failing its own run, not a worker outage (repeated panics and what a callback panic leaves in the wasmtime store are not measured). **Fix:** every guest-supplied wait is clamped to 100 years before it meets `time.Millisecond` (`engine/guest_duration.go`), on the value used and never on what is recorded, so a history keeps what the guest asked for; a heartbeat interval of zero or less is **refused** with a call failure (`callErrorInvalidRequest`, message `heartbeat interval must be at least 1 ms, got N`), records nothing and makes no service call. Zero and negative values at the other calls keep their meanings (sleep 0 completes, await 0 times out). **Affected: v0.5.0** (each affected line is in that tag; the Python and C# runs above were on develop, not on a v0.5.0 binary). **A run that already recorded an `i64::MAX` await replays differently after the fix:** it used to time out on replay and now keeps waiting, which is what it asked for. **Not measured at worker level:** Python `await_promise` and the other calls in the engine-measured list.
- **Go: `SideEffect` asks the host whether the value is recorded before it runs its function, so the function runs exactly once across the first run and every replay** (cleat#4113, part 2 of 6; the host half is the entry above). The Go adapter generator wires the new `cleat_side_effect_recorded` import whenever a workflow calls `SideEffect` (directly or through `SideEffectTyped`), via `compositeRequires`. `HostCallsOptions` gains `SideEffectRecorded`; `nil` keeps the old behaviour, so the in-process dev runners are unchanged. **`cleattest` replays a side effect by step too**: it used to match by the value the function computed, so a function whose value differs on every call re-ran there and could pass in a test what the engine would freeze; `SideEffectRecorded` is now implemented (the n-th `SideEffect` of a replay gets the n-th one recorded, and its function does not run), and a side effect past the end of the recording runs its function and counts as a replay divergence. The build no longer refuses `time.Now()` or `crypto/rand` inside the function passed to `SideEffect` (cleat#4123, merged separately). **UPGRADE NOTE: a Go workflow rebuilt with this SDK imports `cleat_side_effect_recorded` and does not load on a worker that does not provide it (it fails to instantiate with an unknown import; measured on wasmtime in review). Upgrade the workers before deploying rebuilt workflows; guests already built are unaffected.** `cleattest` now counts a side effect past the end of the recorded ones as a replay divergence even when its value equals a recorded one.
- **A Python workflow could not take or release a lock: `acquire_lock`, `acquire_lock_ms` and `release_lock` raised `TypeError`, and the host would have trapped had they got through (cleat#4081).** Two defects, each enough on its own. The SDK called the component binding with the core-module argument list, a scratch pointer and a key length, where the binding takes the key itself (`durable_acquire_lock(key, ttl_ms)`), so every call failed with `durable_acquire_lock() takes 2 positional arguments but 3 were given` before reaching the host. And the engine answered both lock imports with a `u64` where the WIT declares `s64`; wasmtime checks a callback's result against the declared type, so once the SDK passed the right arguments the call trapped with `type mismatch: expected s64, found u64`. These are the only two `s64` results in the WIT, which is why nothing else was affected. **v0.4.0 and v0.5.0 are both affected**: each tag contains the same wrapper calls and the same `u64` result in the lock dispatchers (read from the tags' source, not executed there). `python-sdk/tests/test_host_call_arguments_match_the_component_bindings.py` now compares every call to a component binding against the generated binding's signature, and `TestAPythonWorkflowCanHoldAndReleaseALock` runs the lock calls through a real component.
- **A terminated workflow's defer segment could delete a cron schedule the workflow never reached (cleat#4083).** `delete_cron` lacked the defer-segment guard `schedule_cron` has: when a segment replayed a terminated workflow past the end of its recorded history, the workflow BODY's `delete_cron` ran against the store. Measured on a real PostgreSQL store, the row was removed; it now returns the stop sentinel and the row survives. A defer BODY that deletes its own workflow's schedule is unchanged, which the test asserts alongside an ordinary session as the control. The Go, Java and Rust SDKs now test the stop and unwind on it. Python cannot receive it, because `durable-delete-cron` is declared in the WIT with no return value: the refused call has no effect and the guest continues, so its next new-work call is refused in its own right (TypeScript uses the same WIT function and was not separately checked). `list_crons` is left unguarded: it reads the store and changes no schedule. v0.5.0 is affected (read from the tag's source, not executed there).
- **A component workflow killed by the execution fence no longer starts a second, useless component instance (cleat#4079, part 1 of 3).** After a kill the engine ran a per-defer pass that asked the backend to execute the entry point `cleat_defer_<id>`. For a component that is a FRESH instance (a full CPython start for Python, about 1.7 s on top of the kill) calling `run` with an entry name no guest honours: the defer's closure lives in the instance that was killed, and a trapped component instance cannot be re-entered, so it could never run a defer, and for a guest that ignores the entry key it would run the workflow body again (on the two paths that can reach a component it ran with no handler, which is what kept it from reaching a service; the third caller is the wazero path, which cannot hold a component). The pass is now skipped for a component, with a warning that its defers were not run. Core-module languages are unchanged: they drain in place. This does NOT make the defers of a killed component run; that is the later parts of cleat#4079. Measured on a Python workflow that registers a defer and then loops: before, the backend was asked to execute `[run cleat_defer_defer-0]`; after, `[run]`.
- **`re-replay` of a terminated run whose defer segment had run failed with a replay divergence; it is now refused up front, with a message that says why (cleat#4094).** A run terminated while it was running or sleeping runs its defers in a segment, whose events are appended after the last event the body recorded. A redrive replays the body, reaches that point and makes a fresh call at a step the segment already filled: `replay divergence at step 1: workflow called work.body but history has cleanup.after_sleep`. Measured on PostgreSQL, MySQL and SQL Server. `re-replay` now returns a conflict for a `terminated` or `cancelled` run whose history holds defer-phase events, and tells the operator to start a new run. **Two limits, both documented in `docs/reference/workflow-lifecycle.md`:** a dead-lettered run terminated off the queue after an ordinary failure's own cleanup is refused too, although it would replay, because the two cannot be told apart without a marker; and a `failed` run that ran a segment (a killed run, after cleat#4079) is not refused and can still diverge on `re-replay` or `retry`; this is documented, with no schema change.
- **BREAKING for component guests (Python, C#): a component built before this change is refused on its first `durable-defer` call; rebuild it against the 0.6.0 SDK** (cleat#4079, part 3 of 3). `durable-defer` was `func(desc) -> string` and is now `func(desc) -> result<string, call-failure>`, so that the engine can stop a guest AT a defer registration the way it already stops one at a call (the same reason `await_signals` changed, cleat#3786). The refusal happens before the host runs, with an error that says to rebuild, because wasmtime checks a dynamically typed host function against its caller only after the host work has run. The Python SDK now registers the closure BEFORE the host call and treats a stop as "leave the body in the table", so the drain that follows an unwind still finds it; an SDK or a hand-written guest must do the same (`engine/testdata/csharp_defer_order/Program.cs` `RegisterDefer` is the reference). The C# spike fixture was rebuilt against the new WIT; the previous binary is kept as `defer_order_pre4079.wasm`, the stale component the refusal test runs. Go guests are unaffected.
- **FIX: a component run killed by the execution fence now runs its defers (cleat#4079, part 3 of 3).** A trapped component instance cannot be re-entered, so a Python or C# run killed mid-body lost every defer it had registered: the cleanup for an effect that had already happened (a refund, a lock release) never ran. The worker now marks such a run `terminating`, carrying the outcome the failure would have had and its error, and the next claim replays the recorded history on a fresh instance, **stops it at the last host call the engine can refuse**, runs the guest's defers, and applies the recorded outcome. By design, `terminating` for a killed run with defers is accepted; a kill that classifies `dead_lettered` still gets its segment and ends `dead_lettered`. Measured with real Python components through a real worker on PostgreSQL: a kill after a call and a kill right after a `defer_func` each ran the cleanup exactly once and ended `failed`; a kill after an exhausted retry policy ended `dead_lettered` with `retries_exhausted`; a run that registered no defer still goes straight to `failed`, and an ordinary exception (not a kill) still runs its defer once with no event marked as a segment's; a cleanup that itself never returns is cut off by the 30-second drain budget and the run still ends with its recorded outcome. **What changes for an operator:** such a run reads `terminating` for the length of the replay and cleanup (bounded by the 5-minute defer-phase deadline if the worker vanishes); its status is `terminating`, not `failed`, until the segment finishes. **What changes for a workflow author:** the cleanup runs after a kill at a call whose effect happened but whose result is withheld, so it must not assume the last call failed. **Side effects, both intended:** `finishDeferPhase` now records `failed` and `dead_lettered` outcomes in the workflow metrics (a force-failed or terminating-parent run that ends `failed` through a segment was not counted before), and `FinalizeDeferPhase` writes the failure into the run's idempotency key for any outcome other than `done` on all three dialects, which also closes that gap for `terminate`'s non-`done` outcomes. Component runs only; core-module (Go) guests keep their in-process drain. Known limit: only effectful calls and defer registrations are stop points, so a kill after `set_query_state`, `create_promise` or `delete_cron` stops at the previous stop point.
- **`re-replay` and `retry` refuse a run whose history holds a defer segment's events, using a host-set marker (cleat#4079, cleat#4094).** Every event a defer segment records now carries `in_defer_segment`, set by the engine and never by the guest, so a guest's own cleanup after an ordinary failure is distinguishable from a segment. `re-replay` refuses any run with a marked event (any status), and `retry` refuses a dead-lettered one, each with a conflict that says to start a new run; an ordinary dead-lettered run with its own drain still retries, and a failed run with only its own drain still re-replays. The marker ships, with the residual stated: **histories written before this change carry no marker**, so for them `re-replay` keeps cleat#4094's scan (a `terminated` or `cancelled` run with a defer-phase event is refused), and there is no signal saying which engine wrote a history, so a dead-lettered run terminated off the queue after an ordinary failure's own drain is still refused although it would replay. An old `failed` run that ran a segment is not refused and can still diverge. See `docs/reference/workflow-lifecycle.md`.
- **A defer segment's body can no longer settle a promise: `resolve_promise`, `reject_promise` and `reply_to_signal` are refused, for every guest language (cleat#4079).** Settling a promise is an effect another run may be waiting on, and the host did not refuse it in a defer segment, so a terminated workflow's cleanup body, or a killed component run's segment, could make the call past its recorded history. **What was and was not measured:** the host's refusing sites are listed by `hostStopSites` and these two had none; whether a real promise store performed the settlement from a segment was NOT measured (cleat#4101 asks for it), so this is a closed door and not a fixed defect. The refusal rides in bit 31 of the packed `u64` the two imports already return, as `send` and `run_detached` do, so **no WIT signature changes for them** and the only BREAKING import in this release remains `durable-defer`. A guest that does not test bit 31 reads the refusal as a successful settlement (the word's low byte is 0), so the SDKs were checked and changed where needed: the Rust and Java SDKs now test the bit before decoding, the Go adapters panic with `ErrSuspend`, and Python already raised `SuspendSentinel` (`reply_to_signal` is an SDK method over `resolve_promise` and inherits it). Each is pinned by a source guard that goes red naming the call when its check is removed. Their events now carry `Service = "promise"` and `Op = "resolve"` or `"reject"`, because `await_promise` of an already-settled promise records the same event type with the same fields and is a read: the killed-run stop point is chosen by that `Op`, and a stop at the await would let it return normally and the guest run on. Histories written before this change have no `Op`; their settlements are not stop points, so a kill after one stops earlier and skips it, which loses nothing a replay needed. **Compaction keeps them:** a compacted history is rebuilt from a stored state, and for these two event types that state kept only the promise id and the result or error, so a settlement folded into a compacted prefix came back with no `Service` or `Op` and stopped being a stop point. A kill after such a settlement then stopped at the call before it and the cleanup ran without seeing it. Both directions of compaction now carry the two fields. The event checksum does not cover them (`eventRecordToPayload` hashes the promise fields only), so nothing broke the chain and nothing else would have noticed. Compatibility, from the code: the compaction state is JSON decoded with a plain `json.Unmarshal` on all three dialects and `svc`/`op` already exist on its event type, so an old worker reading a new state decodes it and expands these events as it always did (the settlement is not a stop point, today's behaviour), and a new worker reading an old state sees no `Op`, the same safe direction. Measured end to end on PostgreSQL with real Python components: a kill right after each of the three settlements runs the cleanup once, the cleanup sees the call that preceded the settlement, the settlement is recorded once and is not repeated by the segment, and a control with an await of a settled promise does not become the stop point. A related correction: `delete_cron` is also refused by the host in a segment (cleat#4083), but its component WIT function returns nothing, so a component guest cannot be told to stop at it and it is deliberately not a stop point.
- **FIX: `await_promise` with a `timeout_ms` of 0 (or negative) no longer re-claims itself in a loop; and a positive timeout can no longer reach the host as 0 or wrap negative in four SDKs (cleat#4144).** The host suspended the run with a deadline of now, so every wake replayed to the recorded await and suspended again with a deadline of now: the loop cleat#1331 closed for `await_signals`, writing nothing and occupying a claim each cycle. **At the host, zero or negative now means do not wait**, as it does for `await_signals` and a durable sleep: an already-settled promise is still returned, and a pending one reports a timeout at once. **The no-wait outcome is recorded, and a replay returns it from the record (cleat#4153).** The first version of this fix recorded nothing, as `await_signals` did, and two defects were measured in replaying such a history: a replay that ran after the promise settled (or a signal arrived) returned the VALUE where the original run had been told it timed out, so a poll loop took a different branch on its first resume; and with no event at that step the replay found a LATER event there and fell out of the replay branch with history unread, so **a durable call already recorded after the poll executed again**, a duplicate side effect. **`await_signals` with a timeout of 0 or less had both defects in v0.5.0** (measured on `8f9a59b4`: after a replayed poll the session was no longer replaying and the recorded call ran a second time); it now records one `await_signals` event too, and a replay returns the timeout from it. A poll loop therefore records one event per iteration, so prefer a positive timeout to a zero-timeout poll loop. **A poll counts toward the event cap and stops at it**, as a durable call does (`--max-quota-events`): at the cap it starts the auto-continue-as-new and the guest unwinds with the stop. Measured through a real worker before this was done: a poll loop at a cap of 25 kept recording past it, every write refused by the quota (`event quota exceeded`) and retried for the flush window, about a second per poll with the event not persisted, until the 30 s instance timeout killed the run; at the same cap the loop now ends as a continue-as-new after 24 claims with no growth in per-claim time. The cap lived only in the durable-call path, so any recorded event outside it can still write into a refused quota: filed separately. **An in-flight run** that was suspended in the old `await_promise(0)` loop, or whose history holds an `await_promise` or `await_signals` recorded with a timeout of 0, replays that wait as a timeout and no longer delivers a value that arrives later; those runs were spinning, and passing 0 to mean "wait for ever" was never supported. A history that recorded a positive timeout is unaffected, and so is a legacy recorded 0 resumed with a positive argument. **SDK-side, found while measuring that:** a POSITIVE timeout that truncated to 0 ms, or wrapped negative, reached the host as something else. Python (`await_signals(0.0004)` and `await_promise(0.0004)`, and `send_signal_and_wait`), C# (`AwaitSignals`/`AwaitPromise` with a `TimeSpan` under a millisecond), Rust (`await_signals`/`await_promise` with a sub-millisecond `Duration`) and Go (`AwaitPromise` with a sub-millisecond `Duration`) now round a positive wait UP to 1 ms; Python's `await_signals(0.0004)` and C#'s `AwaitSignals` with a tiny `TimeSpan` used to wait for ever, because those SDKs read 0 as unlimited. Java's `awaitSignals(names, Long.MAX_VALUE)` and `awaitPromise(id, Long.MAX_VALUE)`, the documented way to wait without a limit, computed `-1000` ms and the host did not wait; Rust's `Duration::MAX` and Go's `AwaitPromiseMs` with a very large count wrapped the same way. All three now saturate at the largest value, which the host clamps to 100 years (cleat#4105). The TypeScript `waitForSignal` and `awaitPromise` round a positive fraction up and treat `Infinity` as the explicit wait without a limit; their 24-hour default for an omitted timeout is unchanged. **Behaviour change:** a caller of `await_promise` in Go, Rust, Java, C#, TypeScript or Python that passed 0 meaning "wait for ever" got the loop and now gets a timeout; to wait without a limit pass a very large value (Java `Long.MAX_VALUE`, Go a large `Duration`, TypeScript `Infinity`, Python `INFINITE_TIMEOUT_MS`). **NOT changed, and still open:** what `<= 0` means is not the same in every SDK (Python's and C#'s `await_signals` read it as unlimited, Go's `AwaitSignals` refuses it, the others pass it to the host), and `wait_for_event` is a total budget and is untouched. **Not measured:** the claim rate on a real worker, the rest of the Rust and Java suites, the C# `Bindings` call sites (the managed tests compile only the runtime, so `WaitDuration` is tested and its two callers are not built), and the TypeScript call sites (the helper is tested; no module was built). **This also fixed a livelock, reported by the chaos harness (seed 4175; not reproduced by the author of the fix):** on `develop` with no injected fault, `await_signals(0); call C; call D; sleep 300ms; call E` never finished, because every wake replayed the prefix and re-performed C and D (669 requests served, the run stuck in `running`); with the fix the same generator passes all six kill-and-reclaim boundaries.
- **A timeout of zero or less means DO NOT WAIT in every SDK, and waiting without a limit is explicit (cleat#4144).** At the host this was already true of `await_signals` (cleat#1331) and is now true of `await_promise` (previous entry); the SDKs disagreed: Python's and C#'s `await_signals` turned `<= 0` into an unlimited wait before the host saw it, Go refused it, and the rest passed it through. They now agree. **Behaviour change, Python and C#:** `await_signals` with a timeout of 0 or less now times out immediately (a signal that is already waiting is still returned) instead of waiting for ever. A workflow that passed 0 to wait for ever, such as a long-lived entity loop, now spins through timeouts or finishes early: pass `None` or `INFINITE_TIMEOUT_MS` (Python; `await_signals_ms` takes both, `await_signals` and `await_promise` take `None`) or `Timeout.InfiniteTimeSpan` / `HostCalls.WaitForeverMs` (C#) to wait without a limit. The Python README example and the Python worker fixture that used 0 for this are changed. The explicit forms in every SDK: Go `cleat.WaitForever` (new; saturating), Rust `Duration::MAX` (saturating) or `i64::MAX`, Java `Long.MAX_VALUE` (saturating), TypeScript `Infinity`, Python `None` / `INFINITE_TIMEOUT_MS`, C# `Timeout.InfiniteTimeSpan` / `WaitForeverMs`. Go's `AwaitSignals` already refused a timeout that rounds to 0 ms or less with `TimedOut` and an error; that stays, and is now documented as the uniform rule. The quorum loops (all SDKs) and the Go selector compute a shrinking budget and reach 0 when a deadline passes; they already tested for it before waiting, and a test now pins that a passed deadline times out and never reaches an unlimited wait (Python and Go). **Not measured:** the test doubles other than Python's harness and `local_host` (Go `cleattest`/`localdev`/`embedded`, Rust `cleat-test`, Java `TestHostCalls`), which keep their own reading of 0; the claim rate on a real worker; and any caller outside this tree that passes a computed or literal 0 to `await_signals` in Python or C# expecting an unlimited wait.
- **`GET /api/workflows/{id}/terminal` could return a run that had already continued as new, instead of the end of the chain (cleat#4061).** The endpoint finds the last run of a ContinueAsNew chain and then reads that run's row, as separate statements; if the chain moved on in between, the reply was the run it had left: status `done` with an empty result, because a run that continues as new is finalised that way. A client polling for a terminal status took it for the answer and the real end was one or two runs further on. The lookup now asks for a successor again after reading the row and keeps walking, on every dialect and on a sharded store, at the cost of one extra successor lookup per call. It is the same walk `GetTerminalRun` has always done and the same "as of now" contract, now consistent within one call. `TestTypeScriptContinueAsNewOnARealWorker` saw it twice in CI, on SQL Server and on MySQL, as a chain "ending" at `{}`; that test now prints the whole chain and its duration if it recurs. Not changed here: `GetChildResult`, the signal and the promise lookups find the end of a chain the same way (`terminalRunID`) and were not audited for this.
- **`signal_workflow` now reports a failed delivery to the calling workflow (cleat#4102). v0.5.0 is affected.** When the signal store refused the delivery, the engine logged the error, dropped it, and returned success to the guest, after recording a `signal_received` event that said the signal was sent. Replay returns what the event says and never delivers again, so the signal was lost for good and the workflow was told otherwise; a workflow that signalled another to wake it could wait forever. **Behaviour change:** a workflow whose signal fails now gets an error instead of a silent success (Python raises `RuntimeError`, Go returns an error, and every SDK reads any non-zero code as a failure), so it fails unless it handles the error. Handle it to keep the old behaviour. The call returns `errCode` 3 (the store returned an error: nothing was delivered, retryable) or 4 (the target does not exist **or belongs to another tenant**, terminal), in the same result word as the existing authorization code 2, so no signature changes and a guest that has not been taught the names still sees a failure. The code is identical for a foreign and a nonexistent target on purpose, so the cross-tenant existence oracle that cleat#2218 and cleat#2227 closed stays closed; this is checked against real stores on every dialect. **Order and replay:** the engine now delivers FIRST and records the outcome after (`Service = "signal"`, `Op = "send"`, the outcome in `Response`), and replay returns the recorded outcome without delivering or authorizing again. Recording first lost the signal on a store error and on a crash between the two steps; delivering first turns the crash case into a duplicate. **Delivery is therefore at-least-once:** a crash between delivery and record re-delivers on replay and the target can receive the signal twice (ABI.md section 2.16). Effectively-once is a follow-up and not in this change: the stores already have an idempotent delivery path (`DeliverSignalIdempotent`, cleat#1121, key and delivery in one transaction, used today only by the HTTP signal endpoint), so a key derived from the sender run and step could absorb the duplicate without a new index. The authorization refusal is recorded the same way: it used to record nothing, so a replay re-ran the authorization check, which could answer differently from the one the guest was told about. **A send is a stop point for a killed run's defer segment:** a kill right after `signal_workflow` replays up to the send and runs the cleanup there, so the cleanup sees the signal the guest sent, and the segment does not send it again. A signal DELIVERED to an `await_signals` records the same event type and is not one, which is why the stop point is chosen by `Service` and `Op`; a send recorded before this change has no `Op`, so a kill after one stops earlier. The outcome is inside the event checksum (conditioned on `Op`, so every existing `signal_received` row hashes as before, checked against a golden payload) and survives compaction. A send recorded before this change has no `Op` and replays as the success it was reported as. Two existing unit tests pinned the old behaviour (`TestSignalWorkflowStoreError` asserted "error logged, not surfaced" and `TestSignalWorkflowAuthDenied` asserted no event on a refusal); both came from a bulk coverage commit (ac77f2c3, #183) as a description of the code at the time, with no rationale, and both are flipped. **Not changed:** a workflow engine with no signal store configured still records the event and reports success (see the pull request for who constructs one). **Not run:** nothing in an SDK was taught the names of codes 3 and 4 yet, so a guest sees "host error code 3".
- **A component whose toolchain imports a WASI 0.2 version other than `@0.2.9` was given the host's real clock and entropy, with no error (cleat#4078).** The engine shadows `wasi:clocks/wall-clock` and `wasi:random/*` with the durable clock and the workflow-seeded source, but the linker matches an import name exactly, version included, and the shadows were registered at `@0.2.9` only -- the version componentize-py emits. A C# component (`componentize-dotnet`) imports `@0.2.6`, so its `DateTime.UtcNow`, `Random` and `Guid` differed on every replay. The shadows are now registered at every version the component imports, found by walking its import section (about 5 microseconds on a 1 MB component, 10 on Python's 19 MB). Measured with one tiny component per minor (0.2.0, 0.2.3, 0.2.6, 0.2.9, 0.2.10): the four that were not `@0.2.9` read the real time and differed between two runs of one workflow id before; all five read the pinned clock and agree after.
- **The memory limit is higher by default for a guest language whose runtime cannot start in 32 MiB (C#: 64 MiB), and only when `--wasm-memory-max-mb` is not passed (cleat#4077).** A .NET guest needs 52 MiB just to start and otherwise dies with `.NET runtime failed to initialize`, which names neither the limit nor the cause. The worker used to pass the flag's own default (32) as if the operator had chosen it; it now passes the limit only when the flag was set, and a value that was set is honoured as given for every language. No other language's limit changes.
- **A refused Rust SDK call now reports why, instead of returning 64 KiB of NUL bytes as its error** (cleat#4035). When the ABI wrapper refuses a parameter before the handler runs — an empty workflow name, an empty service or operation, a malformed payload — it returns `errBadParam` (`0xFFFFFFFF_00000001`) **without writing a message**. The wrapper then decodes a length of `4294967295` out of the sentinel, `read_result` clamps it to the 64 KiB output buffer, and because that buffer is zero-filled the string is non-empty: the guest gets 65,536 NUL bytes as the error text, and the human-readable fallback below it is unreachable on exactly the path it was written for. **Eight calls decoded the error payload this way**, not one: `schedule_cron`, `list_crons`, `call`/`cleat_call`, `plugin_call`, `plugin_call_streaming`, `call_heartbeat`, `fetch` and `cleat_call_with_retry`. `list_crons` takes no parameter, so its own route to the refusal is narrower than the others'; the other seven are reached by any parameter the ABI wrapper refuses. All eight now decode through `host_message_or`, which truncates at the first NUL — correct because the host writes UTF-8 with no interior NUL and an unwritten buffer is zeroed — and falls back to the call's own message naming the host error code. **v0.5.0 IS AFFECTED ON ALL EIGHT CALLS**: the published crate carries this decoder at every one of them — `read_result(&buf, result_len)` in `schedule_cron` (:1516) and `list_crons` (:1560), and `read_result(&resp_buf, response_len)` in the six durable sites (`cleat_call`, `plugin_call`, `cleat_call_heartbeat`, `plugin_call_streaming`, `cleat_fetch`, `cleat_call_with_retry`), whose `errBadParam` also decodes `0xFFFFFF` out of bits 40-63 and clamps to the same 64 KiB buffer. So a Rust user on 0.5.0 sees the NUL error on any of the eight until they upgrade. The TypeScript guest was never affected — its binding works around it (`host_reason` in `crates/cleat-js-plugin/src/groups/schedules.rs`). Ships in 0.7.0.
- **In the Java SDK, `cleatFetch`, `jsonParse` and `jsonStringify` returned an error or an empty string on every call, because they read the host's answer with the wrong length decoder (cleat#4039; the Java half; the Rust half is the `cleat_fetch` entry in this section).** The host packs these three with `packSimpleResult` (length in bits 32-63), and the Java wrappers decoded them with the `cleat_call` decoder (length in bits 40-63), so the length read as `written >> 8`: zero for any answer under 256 bytes and a truncation above it. A Java workflow's `cleatFetch` therefore failed with `cleatFetch: failed to parse response`, and `jsonParse` / `jsonStringify` returned `""`. **v0.5.0 is affected; there is no workaround short of calling `cleatCall` yourself.** The other Java host calls -- `cleatCall`, `cleatCallRetry`, `cleatCallHeartbeat`, `waitForEvent` and the plugin calls -- use `packDurableCallResult` and were correct.
- **A killed TypeScript workflow now runs the deferred cleanup it registered** (cleat#3922, the parity half of cleat#3826). Every other core-module SDK's defers run when the host stops a workflow; the JavaScript guest's did not, because the stop was a wasmtime trap and rquickjs's borrow guards never ran their destructors, so the host's drain panicked (`RefCell already borrowed`) and trapped in turn. The guest now polls a new host call, `cleat_interrupt_requested() -> i32`, from a QuickJS interrupt handler, and the host answers `1` when the budget is nearly spent; QuickJS then raises an exception user code cannot catch, which unwinds the Rust frames instead of abandoning them, and the drain runs. Measured 2026-11-17: the defer body ran 5 of 5 runs, and a guest wrapping its loop in `try`/`catch`/`finally` ran neither the `catch` nor the `finally`. **Two arms, because the default configuration has no fuel:** the reserve is taken from remaining fuel when `--wasm-instruction-limit` is set, and from the remaining instance timeout otherwise, which is the default. The two reserves have different rules. The **epoch** one (the instance timeout, which is always armed) is the smaller of 250ms, a tenth of the budget and half of it, but never below 120ms — two 50ms epoch ticks plus a poll gap — because the deadline is armed in whole ticks and a reserve under two ticks can be overtaken by the hard trap before any poll sees it. The **fuel** one (`--wasm-instruction-limit` set) is the smaller of 33,554,432 fuel units (32 × 1024 × 1024) and a tenth of the instruction limit, with no floor. **The kill can arrive EARLY** — a workflow is stopped with part of its budget unspent: up to the reserve above about a second, and **up to half the budget on a sub-second one**, where the floor binds. That is the price of stopping while the guest can still clean up. The first stop also gives back **100ms** of budget, once per execution, so the unwind cannot lose a race against a deadline that was one epoch tick away; the worst case a runaway workflow occupies a worker is therefore the instance timeout plus that 100ms plus the defer budget. **A workflow that crashes on its own is unaffected**: the mapping from the trap to a limit error applies only when the host raised the interrupt, so a genuine `unreachable` still surfaces as a trap. **Residual:** a guest whose work never returns to the JavaScript bytecode loop — a loop dominated by native string allocation, or one very large `JSON.parse` — can still reach the hard trap before the poll, and then its defers are still lost; measured numbers are in `packages/cleat-ts/DIVERGENCES.md` D1. Ships in 0.7.0.
- **A Rust guest's `cleat_fetch` returned an empty or truncated body, so its fetch failed with `parse fetch response: EOF while parsing a value` (cleat#4039).** `HostCalls::cleat_fetch` read the response length at bits 40-63 of the host's return value, where the engine packs it at bits 32-63, so every response under 256 bytes decoded as zero bytes and a larger one as its length divided by 256. It now reads it where it is packed. **Affected: every released version, for Rust guests that call `cleat_fetch`** (the 0.5.0 SDK included); nothing else in the Rust SDK has the mismatch (the other six wrappers on that decoder call hosts that pack the same way). The AssemblyScript SDK is correct, and the Python SDK reaches fetch through `cleat_call`, so neither is affected. **The Java SDK's `cleatFetch` decodes the same way and is not fixed here; see cleat#4039.**
- **`continue_as_new_versioned` now starts the next run on the version it asked for, and refuses loudly when that version is not deployed (cleat#4041).** A `cleat-worker` passed the run's CURRENT version to the store whatever the guest requested, so the request was recorded, replayed and compacted and then ignored: a chain asked to move to version 2 ended on version 1 and completed normally, with no error anywhere. **Affected: every released version, from every SDK** (Go `ContinueAsNewWithVersion`, Rust `continue_as_new_versioned`, TypeScript `continueAsNew(input, {version})`); the plain `continue_as_new` is unchanged and stays on the current version. **If the requested version is not deployed, or is deprecated, the run now FAILS** with `continue_as_new: version N of "name" was requested for the next run but is not deployed (or is deprecated); the run is failed rather than continued on version M`, and nothing is written (no new run, the old one is not completed). It never falls back to the current version. A failed READ of the definition releases the run to be retried instead of failing it. **A workflow that asked for a version it never actually ran on will now run on it, or fail**, which is the point; check what your chains request before upgrading.
- **A retry policy the host refused as too long for one segment was replayed from history instead of being refused again, so the workflow died on the error the policy existed to retry** (cleat#4032). `DurableCallWithRetry` consulted the recorded history before the tenant's host-retry budget. A guest that is refused falls back to its own loop of ordinary `DurableCall`s -- both the Go and Rust SDKs do -- and those record `call` events; on the next segment `replayRetryAttempts` only resumes on `call_attempt_failed` records, so the walk stopped and `replayCall` returned the **first failed attempt** as the call's answer, while the SDK's loop was never entered. The budget cannot decide this on a replay (it is tenant state, writable through the worker API while a run is in flight: measured, a policy refused at a 1ns budget and replayed at 1h takes the history path and reproduces the defect in the other direction), and neither can the recorded shape alone (a host-run policy whose FIRST attempt succeeded also leaves a lone `call` record; treating that as a refusal is a hard failure for the AssemblyScript, Java and Python SDKs, which have no code-6 fallback). The refusing segment now records `call_retry_refused`, and a replay refuses again only when it finds one; a `call_attempt_failed` record still resumes the policy, and a plain `call` record is replayed and consumed as before. See the UPGRADE NOTE for the downgrade divergence this new event introduces.
- **`result` is read the same way on all three dialects when an update request is read** (cleat#3929). PostgreSQL took it from `result #>> '{}'` and then ran `json.Compact`, which unwrapped a JSON string result and compacted its CONTENT -- `"{\"a\": 1}"` came back as `{"a":1}`, a string result `"yes"` came back as the invalid JSON `yes`, and a JSON `null` result came back as an empty string through COALESCE. SQL Server was the other direction: it handed back the caller's spacing verbatim while MySQL and PostgreSQL compacted. All three now compact the raw column text, so a result reads back as the same JSON text everywhere, with a string result's quotes kept -- the convention the promise path already uses (`GetPromise` compacts after `exactJSONText`, cleat#3807). **Latent, not live:** the read pins `status = 'pending'` and the only statement that writes `result` moves the row to `completed` in the same statement, so no production path can currently read a non-empty result; this becomes observable the moment one does. Sealed rows are unchanged in what they hand back. Ships in 0.7.0.
- **On PostgreSQL, an update payload now reaches the handler exactly as the caller sent it, as it already did on MySQL and SQL Server** (cleat#3903). `GetPendingUpdateRequests` read the column with `payload #>> '{}'` and then ran `json.Compact` over the result, so a payload that was a JSON **string** whose content is JSON had that content compacted: `"{\"a\": 1}"` was handed to the handler as `{"a":1}`, while the same value sent as a signal arrived as `{"a": 1}`, and MySQL and SQL Server returned the space too. The read now goes through `decodeJSONPayload` on the raw column text, which is the same helper the other two dialects and the signal path use: it unwraps a JSON string and returns its content verbatim, and compacts only a value that is not a string, so objects still read back identically on all three dialects. **Behaviour change for a PostgreSQL handler that relied on the compacted form of a string payload** -- it now receives the caller's spacing. Objects, numbers, booleans, `null`, plain strings and **all** signal payloads are unchanged, and the sealed path is unchanged in what it hands back (cleat#3852 made sealed and unsealed agree; they still do). No update `result` or `error_msg` handling changed. Ships in 0.7.0.
- **A compaction tick no longer spends its batch on runs whose sealed compaction state this worker cannot open (cleat#3853).** With `--encrypt-sensitive-payloads` on, a compacted run whose state the key ring cannot open fails on every tick, and the candidate query cannot know which key the worker holds: it offers the run again because the run is over the threshold and its recorded boundary is the first row it still has. The query orders by event count and takes ten, so ten such runs fill the batch and no other run is compacted at all. **Measured on PostgreSQL** (two key rings, ten runs of 50 event rows the worker cannot open, one fresh run of 30 it can, the production threshold and batch, three ticks): every tick selected the same ten, the fresh run was never selected and kept all 30 rows; compacted directly, it succeeded, so the starvation was the selection and not the run. A worker now remembers a run it could not open, keyed by tenant and workflow, for 30 minutes (six ticks at the default `--compaction-interval` of 5m), asks for the batch plus the number remembered (capped at three times the batch), and skips those runs from then on. Only a decryption failure is remembered: a connection failure or a stopped worker is transient, and remembering it would park a healthy run for the window. A restored key recovers without a restart when the entry expires. **Visibly, not silently:** each new entry is logged once with the workflow id and counted as `cleat_background_loops_total{status="sealed_skipped"}`, and `cleat_background_loop_items_processed{loop_name="compaction_skipped"}` reports how many runs are being left out. **The bound:** past 30 unopenable runs in one tenant on one worker, every fetched candidate can still be skipped, and that pass is counted as `status="skip_cap_hit"`; the starvation is reduced, not eliminated, and that counter is the signal that the per-call exclusion list on `GetCompactionCandidates` is needed. PostgreSQL only in practice: MySQL and SQL Server cannot seal payloads in a deployment.
- **A second tenant that appears after startup now stops a worker whose connection bypasses row-level security** (cleat#3773, the follow-up to cleat#3772). Startup refuses such a connection when `admin.tenants` holds more than one tenant, but a tenant could still appear afterwards -- direct SQL, or `cleat-worker --create-tenant` on an owner DSN, which is the documented provisioning path -- and a worker already running kept serving both until it restarted. The dispatch loop now checks at the TOP of every tick, before capacity gating and before any claim path is chosen: with a non-empty RLS-bypass reason recorded at startup and more than one tenant in the database, it logs the startup refusal's own message and exits 1, so the running state equals the state a restart would refuse. **The predicate is byte-for-byte the startup one**: every row of `admin.tenants`, SUSPENDED tenants counted, because suspension stops starts and not reads, and on a bypassing connection a suspended tenant's rows are still readable. **It runs where it cannot be skipped**: not inside the claim path, which is only reached with free capacity and not at all under `--claim-across-tenants=false`. **Cost: one count query per dispatch tick, paid only on a connection that bypasses the policies** -- a worker on a role subject to them returns on the guard's first line and issues nothing. **The window is bounded by the tick rather than zero**: up to about 500 ms while the worker is finding work and about 3 s once it has backed off idle, so a request naming another tenant inside that window is not covered. Two residual limits: the bypass verdict is recorded at startup, so a role that GAINS `BYPASSRLS` while the worker runs is not noticed (the other direction is safe -- revoked still stops); and a count that fails fails open, as the startup check does, and is retried next tick. Ships in 0.7.0.
- **`MySQLStore.WithEncryption` and `MSSQLStore.WithEncryption` now refuse to enable payload encryption instead of half-enabling it** (cleat#3906). Neither dialect can seal payloads, and the worker refuses `--encrypt-sensitive-payloads` for them (`cmd/cleat-worker/main.go:1385`, `:1426`), so the only way to reach the enabled state was to construct the store directly. That state was not inert: `StartChildWorkflowAtomic` routes its event through the shared encoder with this flag (`engine/mysql_store.go`, `engine/mssql_signals_promises.go`), so it sealed a child's start event while every ordinary event written by `AppendEventHistoryBatch` stayed plaintext -- and both dialects read this column in `populateFromPayload` without decrypting, so the sealed row came back as silently empty fields rather than an error. Enabling it now panics at construction, naming the dialect and PostgreSQL, which is the only dialect that can seal; the disabled form (`enabled=false`) is unchanged, so an embedder that passes the option through is not affected. **Behaviour change for an embedder that was silently getting a half-sealed store: it now fails loudly at construction.** Ships in 0.7.0.
- **An event that was stored but never signalled now reaches the workflow waiting for it, within about 45 seconds** (cleat#3835). `PublishEvent` stores an event and then signals its awaiters as a separate step. When the publisher died between the two, or every signal attempt failed, the event sat unclaimed and the waiting workflow found it only by its own re-check, which cleat#3806 backs off to every 300 s. Every worker now sweeps every 30 s for an awaiter whose matching event is unprocessed and older than 15 s, and delivers the signal the publisher did not. It is delivered once however many workers sweep: the awaiter row is deleted first and only the worker whose delete affected a row signals. A delivery that fails puts the awaiter back and is retried by that worker after 30 s, doubling to 10 min. A signal the worker refuses under `--require-signal-auth` (the plugin is not in the workflow's `allowed_signals`) is not retried at that pace: the refusal is now a typed `plugin.ErrSignalNotAllowed`, the awaiter goes straight to the 10-minute backoff, and the worker says so once. A sweep is bounded to 20 s and stops when the worker shuts down. There is nothing to configure. Each delivery logs `event-triggers: reconciled a stranded event to its awaiter` at INFO with the tenant, event type and the event's age.
- **The rest of the worker's 500 answers that put an error's text after a sentence of their own now answer the sentence without the text** (cleat#3883, the end of the class cleat#3878 started). Seven sites answered `"failed to deploy: " + err.Error()` and the like: the tenant-creation row-level-security check, the public-exposure opt-in read on the deploy and library-install routes, the deploy route's default branch, the stored DAG spec, the stored input schema, and the update's promise id. They answer `"<what> failed"` (or `"<what> failed just now; retry shortly"` with a 503 and `Retry-After`, as in cleat#3878) plus a `request_id` that is in the log, through `writeStoreErrorDuring`. A site the first sweep missed because it assigned the text to a variable (`msg := err.Error()` ... `writeError(w, 500, msg)`) is fixed too: the default branch of the admin-operation error mapper answered the driver's text for any unclassified error on retry, cancel, force-complete and the dead-letter routes. **What to check:** a client that matched on the old sentence prefixes (`failed to deploy:`, `checking public exposure opt-in:`) must match `deploying the workflow definition failed` / `checking the tenant's public exposure opt-in failed` or, better, the status. **New: `engine.ErrWorkflowDefNotFound`.** `LoadDAGSpec` and the history-limit lookup returned a plain `workflow def not found: <name> v<n>` error on all three dialects; it is now matchable with `errors.Is` (the text is unchanged), and `GET /api/workflows/{id}/dag` for a run whose definition is gone answers `404` rather than a 500 carrying that sentence. The Lint guard (`scripts/check-no-error-text-in-500.py`) now flags any `.Error()` call, a formatter given an error-named identifier, and an alias of `err.Error()` inside a 500 answer, not only the whole-message shape.
- **Turning on `--encrypt-sensitive-payloads` no longer changes what an update handler is handed on PostgreSQL** (cleat#3852). Unsealed, `GetPendingUpdateRequests` reads the payload column with `payload #>> '{}'`, which strips a JSON string scalar's quotes; sealed, the column holds base64 ciphertext **inside** a JSON string, so that operator hands the reader the ciphertext, the decrypt returns the JSON text that was sealed, and nothing unwrapped it. Every update payload that was a string, a JSON `null` or the empty string therefore read back differently depending on whether the deployment was sealed, while signals (which decrypt and then call `decodeJSONPayload`) were already transparent. The sealed read now goes through `decodeJSONPayload` too, but only when the decrypt actually changed the value, so a row written before encryption was turned on is not unwrapped twice. **Measured** through the store API on PostgreSQL 16, unsealed against sealed over the same database, the payload shapes from the issue: sealed, `"yes"` read back as `"yes"`, `hello` as `"hello"`, `"a\"b"` as `"a\"b"`, `"{\"a\": 1}"` as a JSON-text string rather than a compacted object, `null` as the four characters `null` and the empty payload as `""`; after, all thirteen shapes (objects, a number, a boolean, JSON strings, a plain string, a quote, `null`, empty, clew's string-wrapped object in two spacings, an integer beyond float64's exact range, a non-ASCII string) are byte-identical sealed and unsealed, for update payloads and signal payloads alike. Reverting the fix reddens exactly those eight update rows and leaves the signal rows green, which is what shows the test reaches the sealed branch. **Compatibility note for an existing sealed deployment:** an update handler now receives the same payload an unsealed deployment hands it. Every string update payload loses its JSON quotes (`"yes"` becomes `yes`; `hello` stays `hello`, where a sealed deployment used to hand it `"hello"`), `null` becomes empty and the empty payload becomes empty rather than `""`. Objects, numbers, booleans and **all** signal payloads are unchanged. `result` and `error_msg` are read on the same row, decrypted and **not** unwrapped, so they carry the same asymmetry -- and this change leaves them alone, because a pending row cannot carry either: `CompleteUpdateRequest` is the only writer and sets the result and the status in one statement. The invariant test asserts that rather than assuming it (both empty on both arms, and equal between them), so a change that starts setting a result on a pending row fails the test instead of shipping the asymmetry through those two columns. Ships in 0.7.0. **MySQL and SQL Server are unchanged and cannot seal at all** (`--encrypt-sensitive-payloads` refuses any other driver), but `MySQLStore.WithEncryption` and `MSSQLStore.WithEncryption` accept an option nothing on those dialects can set — a small separate cleanup.
- **The worker's API no longer sends a database driver's error text to a client, and answers 503 (not 500) for a failure a retry can fix** (cleat#3878). 47 places answered a failed store call with a 500 whose whole message was the error's text (34 of them the literal `writeError(w, 500, err.Error())`, the rest the same thing under `http.StatusInternalServerError`, a `writeJSON` map, or another variable name such as `verr`, `serr`, `vErr`, `pErr`, `defErr`); the text can carry hostnames, statement text and role names. They now answer through one helper. **A domain error keeps its own status and message** (a workflow, promise, routing rule or schedule that does not exist is `404`; an existing schedule and an idempotency-key mismatch are `409`). **Anything else answers a fixed body with no text from the error**: `503` with `Retry-After: 1` when the failure is one a retry can succeed after (a deadlock or serialization failure, a lock wait that timed out, a dropped connection, a deadline), `500` otherwise. The full error is logged with a `request_id`, and the same id is in the response body (`{"error": "...", "request_id": "..."}`) and in an `X-Request-Id` header, so an operator can find the log line from a client's report. **What to check:** a client or script that read the driver's text out of a `500` body, or that treated every `5xx` from these routes as "do not retry", needs to read `request_id` and to retry a `503`. The streaming endpoints' `error` events no longer carry the driver's text either. The classifier is tested against the real errors PostgreSQL (55P03), MySQL (1205) and SQL Server (1222) return for a lock wait that times out, with a unique-key violation as the negative control. A Lint guard (`scripts/check-no-error-text-in-500.py`) fails the build when a `500` answer is the text of an error value again; it does not cover a message that concatenates an error into a longer string (`"failed to deploy: " + err.Error()`), which remains at seven sites (cleat#3883).
- **Every run-addressed route now answers a retryable `503` with `Retry-After`, and no driver text, when the read of the run fails** (cleat#3866, following cleat#3799). Ten places read a run and answered `500` with the database driver's error text in the body: `callerOwnsTarget` (signal, cancel and the admin instance routes), `adminTargetStore`, `runExists` (run history, instance events, query state, list promises), and the handlers for get, retry, DAG, update, stream, instance state and dead-letter reprocess. The text can carry hostnames, statement text and role names, and a `500` told a client the failure was not worth retrying. They now answer the `503` the exposure guard already gave (cleat#3785, #3799), log the error server-side and send none of it. **Measured** (store double, the run unreadable, definition `internal`; `TestARunThatCannotBeReadIsNeverServed`): on develop 14 of 36 rows answered `500 {"error":"driver: connection reset by peer"}` (instance events, instance state in both of its routes, run history, query state and list promises with and without a tenant; signal and cancel with a tenant); after, all 36 answer `503` with `Retry-After`, nothing in the body and the error logged. `callerOwnsTarget` and the dead-letter reprocess handler are driven directly. **Behaviour change for a client:** a failed read of the run is `503` (retry), where it was `500`; a run that does not exist is unchanged (`404`). **Not changed:** the other `500`s that carry `err.Error()` after a read of something other than the run (34 sites in `cmd/cleat-worker` after this change, `grep -c 'writeError(w, 500, err.Error())'` summed over the non-test files), which are a separate sweep; and `adminTargetStore`'s named-tenant branch is changed by the same one-line edit but not driven by a test.
- **A route that guards on a run's exposure class now fails closed, with a retryable `503`, when it cannot read the run** (cleat#3799). `refuseIfInternalRun` returned "not refused" when its read of the run failed, leaving the handler to produce its own miss. Signal and cancel do not read the run again, so on a worker whose request carries no tenant (no `--require-auth`) an unreadable run was signalled or cancelled whatever its definition's class. It now answers `503` with `Retry-After`, logs the error and does nothing, as the run routes that already used `refuseIfAbsentOrInternalRun` and an unreadable definition class (cleat#3785) do. **Measured** against the route handlers with the run unreadable and its definition `internal` (store double): with no tenant in the request, signal answered `200 delivered` and cancel `200 cancellation_requested` before, and the other six guarded run routes (get, retry, terminal, DAG, update, stream) answered `500` with the driver's text in the body; after, all eight answer `503` with `Retry-After`, nothing in the body and the error logged. With a tenant in the request, the same six went from `500` to `503`; **signal and cancel stayed at `500` with the driver's text in the body** (they authorise through `callerOwnsTarget`, which reads the run first and answers its own error, so they never reached the guard and were not served); that is the next entry's (cleat#3866). **Behaviour change for a client:** on those routes a failed read of the run is `503` (retry) where it was `500`, and a `503` is safe to retry; a sealed run that fails to decrypt now answers the same `503`. A run that does not exist is unchanged. **Not changed here:** `callerOwnsTarget`'s own `500` and the run routes that read the run themselves, which cleat#3866 changed next. **Not run:** the database-backed worker tests (no DSN set locally; CI runs them), and a real store failing mid-request.
- **With `--no-per-step-flush`, a run that failed or was killed lost its entire event history (cleat#4079, part 2 of 3).** With per-step flush off the engine writes no event as it goes and relies on the worker's finalization at the end of a segment. A run that fails never reaches finalization, and the worker's terminal-failure write carries no events, so nothing ever wrote them. Measured on PostgreSQL, MySQL and SQL Server with a guest that made a call, registered a defer and was killed by the execution fence: **0 of 3 events in the database with the flag off, 3 of 3 with it on.** This applied to every terminal error of every language, core modules included, and it also lost the events the core path's in-place defer drain records. `Execute` now writes the events it held back, through the same fenced, checksum-chained, idempotent writer the flag-on path uses, before it returns, so the worker's terminal write always lands after them. A run that has lost its fence writes nothing and `Execute` returns an error wrapping `ErrFenceLost`. After the fix the flag-off column reads 3 of 3 on all three dialects. Persistence for a FAILED run now sits in the engine under the flag, while a successful or suspended one is still written at the worker's finalization; that asymmetry is deliberate, because it is what the flag-on path does. A default configuration (per-step or batch flush) is unchanged. The wazero path used by the CLI tooling is unchanged (it has no database).
- **MySQL: an event's body is stored as published, not rewritten** (cleat#3873). `ingested_events.event_data` was still a `JSON` column when cleat#1622 converted the rest, so a number outside what MySQL's JSON type keeps exactly (an integer outside [-2^63, 2^64-1], or a decimal needing more than about 17 significant digits) was rewritten in every event the `eventtriggers` plugin stored, and a workflow woken by the event, a run started from a subscription and a retry all read that stored form: `{"x":123456789012345678901234567890}` was stored as `{"x": 1.2345678901234566e29}`. The plugin's step 13 converts it to `LONGTEXT` with `CHECK (JSON_VALID(event_data))`, in one `ALTER` and one table copy. **Upgrade note, MySQL only: the copy blocks writers.** Measured on MySQL 8.4 with 1,000,000 rows (436 MB, about 300 bytes of event data each): 8.1 s; a read issued during the copy returned in 0.6 s, an `INSERT` issued 2.6 s in completed when the copy did, 5.5 s later. It runs under `--migrate-only` with the other migrations, so schedule it as you would any table rebuild; it scales with the table (`ALGORITHM=INPLACE` is refused, error 1845). Events already stored stay as they are: the digits were lost when they were written. PostgreSQL and SQL Server are unchanged. `audit_events.metadata` has the same defect and is not changed here (cleat#3884).
- **`cleat build --target python --runtime wazero` now exits 1 when the `wasm-tools` on PATH has no `component decompose`, instead of exiting 0 with a component wazero cannot load** (cleat#3870). wazero cannot load a WASM Component Model binary, so `--runtime wazero` is only satisfiable by decomposing the component into core WASM. With no `wasm-tools` the build already exited 1; with one that lacks the subcommand it printed a warning, said `Build SUCCESS` and wrote the component. It now prints `Error: --runtime wazero needs core WASM, and the wasm-tools on PATH cannot produce it` and says to build with `--runtime wasmtime` (the default; the worker runs the component, and wazero backs developer tooling only). **Measured** (wasm-tools 1.261.0, componentize-py 0.25.1, hello-world workflow): before, exit 0, the warning, a component (header `00 61 73 6d 0d 00 01 00`); the absent-tool case was already exit 1. **The old advice was `Install an older wasm-tools`, and it is gone, because nothing found supports it:** `wasm-tools component decompose` is absent from every release checked (1.200.0, 1.210.0, 1.220.0, 1.225.0, 1.228.0, 1.229.0, 1.261.0; macOS arm64 binaries, plus 1.200.0 for Linux x86_64), including 1.229.0, which the engine tests' own comment implies has it (it says removed in 1.230). So no version is named. **Not established:** whether the subcommand ever existed in a release, and whether some other way of getting a core module out of a Python component exists (`wasm-tools component unbundle` exists and does something different, untried). **Behaviour change:** a script or CI job that passed `--runtime wazero` and ignored the warning now fails; it was getting a component, not core WASM.
- **On PostgreSQL, an update whose payload was JSON `null` made every later read of that workflow's pending updates fail** (cleat#3822). `POST /api/workflows/{id}/update/{name}` takes its body as the payload, so `null` is one. `GetPendingUpdateRequests` read the column with `payload #>> '{}'`, which is SQL NULL for JSON null, and scanned it into a string (`converting NULL to string is unsupported`). That read is how the route checks for a pending update of the same name, how the guest polls for work (`poll_update` logs the error and reports no work) and where the sweeper looks, so after one `null` update the route answered `500` to every update request for that run, and the `null` update was never delivered, so its caller was never answered. **Measured** through the store API on PostgreSQL 16, MySQL 8.4 and SQL Server 2022: a `null` payload read back as an error on PostgreSQL and as an empty string on the other two; it now reads back as an empty string on PostgreSQL too (unsealed). **A sealed (`--encrypt-sensitive-payloads`) `null` payload read back as `null`** at the time, which is what a sealed value always did: it never errored. cleat#3852 changed that to an empty string, so sealed and unsealed agree. **Not changed, and not decided here:** a string payload reads back unquoted on every dialect when unsealed (`"yes"` reads back `yes`, which a typed handler for a string request would fail to unmarshal; that last step is not run), and **quoted on PostgreSQL when sealed** (`hello` reads back `"hello"`), so turning on payload encryption changes what an update handler is handed. Both were cleat#3822's open question and are fixed by cleat#3852. **Read from the code, not run:** the route's pending-update check, `poll_update` and `failStrandedUpdates` all call this one read, which is why one row was enough to starve the run; I measured the read failing and recovering, not the HTTP route or the poll end to end.
- **SQL Server refused a promise, workflow or update result that was a JSON string, number, boolean or `null`; it now stores it, as PostgreSQL and MySQL always did** (cleat#3816). Three CHECK constraints (`ck_workflow_instances_result`, `ck_workflow_promises_result`, `ck_workflow_update_requests_result`) used one-argument `isjson`, which is 0 for a bare scalar on every version, so `ResolvePromise`, `CompleteWorkflow` and `CompleteUpdateRequest` failed with `conflicted with the CHECK constraint`, and a `Promise[string]` could not be resolved at all. **Migration `019_a_json_scalar_result_is_stored.sql`** replaces them with `isjson([result], VALUE)`, the form 001 already uses on the two payload columns; it needs SQL Server 2022, the supported minimum. **Measured** on SQL Server 2022 (16.0.4295.3), through the store API, plain and sealed, 12 JSON shapes: before the migration 40 writes conflicted with `ck_workflow_instances_result` or `ck_workflow_promises_result` and the third constraint refused the same four scalar values; after it every shape is stored and read back identically. **Still refused:** text that is not JSON (an empty string, `yes`, `{`). **Upgrade:** it runs with the other migrations (`--migrate-only`, or `--migrate-on-start`) in one transaction. The new constraints are added `WITH NOCHECK` because each is strictly weaker than the one it replaces, so no existing row can fail it and a scan of `workflow_instances` would prove nothing; the cost is that `sys.check_constraints.is_not_trusted` reads 1 for these three, which no query here depends on. Applied to a database built without it, then run twice more by hand: the definitions change from `isjson([result])` to `isjson([result],VALUE)` and a re-run is a no-op. **Not measured:** the time the drop and re-add take on a table holding millions of rows (both take a schema-modification lock, which waits for running statements), and a database that already held rows with a result. Behaviour change for a client that read the SQL Server error as a signal: a scalar result is now accepted where it used to fail.
- **A workflow that called a documented SDK function which makes a host call on its behalf built clean, linked no import for it, and failed at run time: `cleat.NewPromiseTyped`, `Promise.Await`, `SagaTyped.Run`, `CallTyped`, `PollUntil`, `AwaitCondition`, `SideEffectTyped`, `RegisterTypedUpdateHandler`, `PluginCallTyped`** (cleat#3803, cleat#3805). The build finds a workflow's host calls by looking for `HostCalls` methods in the workflow's own source. A call inside an SDK function the workflow merely invokes was invisible to that, so `cleat build` printed `0 host functions used` and the run failed on its first line with `CreatePromise can only be called from within a workflow function (the HostCalls runtime was not initialized)`, a message that names the entry point and points away from the cause. A helper that only handed `h` to such a function and made no HostCalls call of its own was not counted as using host calls at all, so `h` was never threaded into it and the run died with a nil pointer dereference. The build learned what an SDK function needs from two hand lists keyed by `Type.Method`; a package-level function had no key, and a method on a generic type never reached the list. **It now reads the function's own body** (following calls to other functions in the dependency, including generic instantiations), so there is no list to keep and the next generic helper is covered without anyone remembering it. A function that hands the host-call runtime to a method on an interface is the one thing the build cannot read; it now **refuses** such a workflow (`cleat build` and `cleat vet`) and says where, rather than emitting a module that may fail at run time. No SDK function is of that kind today. A module that now links more host functions than before is expected: `cleat build` on a workflow using these functions reports a higher `host functions used`. Not affected: a workflow that called `h.CreatePromise` and the other host calls directly, and `cleat.Saga` and `cleat.Selector`, which the lists did cover. The `//cleat:require` directive is unchanged and still honoured.
- **`pip install cleat-sdk` is enough to build a Python workflow; no checkout of this repository is needed** (cleat#3793). The wheel shipped neither the WIT nor `build_wasm.py`, so `cleat build --target python` outside a checkout failed with `finding repo root: go.mod not found`. The wheel now carries `cleat_sdk/wit/cleat.wit` and `cleat_sdk/_build/`, and the CLI looks in a checkout first and then in the `cleat-sdk` installed for the `python3` on `PATH`; `cleat-sdk` 0.5.0 on PyPI predates this and still needs a checkout. New [Python quick start](docs/tutorials/python-quick-start.md), tested end to end. The Python SDK README documented nine methods that do not exist (`cleat_call`, `cleat_log`, `cleat_sleep`, and six more; the real names are `call`, `log`, `sleep`) and, worse, gave timeouts in milliseconds where `sleep`, `await_signals` and `await_promise` take **seconds**, so `h.sleep(5000)` as shown suspends for about 83 minutes. Corrected, along with its examples that used the removed `incr_state`/`has_state` and `send_signal_and_wait`/`reply_to_signal`, and the `componentize-py` commands in the README and the SDK Makefile, which used flags `componentize-py` 0.25 no longer accepts.
- **The Python, Java and AssemblyScript plugin wrappers named plugins the worker does not register, and creating a webhook source without a master key said only `failed to store secret`** (cleat#3789). The wrappers called `webhookingest`, `eventtriggers`, `featureflags`, `kafkaconnect`, `pagerdutyalert` and `slacknotify`; the worker registers the hyphenated names (`webhook-ingest`, `event-triggers`, `feature-flags`, `kafka-connect`, `pagerduty-alert`, `slack-notify`), so every call through those wrappers failed with an unknown plugin. They now use the registered names, and `TestEveryPluginWrapperNamesAPluginAndFunctionTheWorkerRegisters` checks the Python, Java and AssemblyScript wrappers against the worker's own registry (pgvector is deliberately not linked and is listed as such). `POST /ingest/sources` and the notifications routes on a worker with no `CLEAT_SECRET_MASTER_KEY` now answer `500` with `failed to store secret: this worker has no secret master key configured; set CLEAT_SECRET_MASTER_KEY (a base64-encoded 32-byte key) on the worker and restart it`; any other storage failure is still not echoed. New how-to: `docs/how-to/wait-for-a-webhook.md` (source, wait loop, signed delivery; the Go and Python loops were run against a worker). The Java and AssemblyScript renames were not built or run.
- **A database error while checking whether a workflow is `internal` answered `404 workflow definition not found`, which told the client the workflow did not exist and not to retry; it now answers `503` with `Retry-After: 1` and logs the error** (cleat#3785). Every external route that addresses a workflow definition, or a run of one, first reads the definition's exposure class, and it fails closed when it cannot: that stays. What changed is the answer. A momentary store error on a present, enabled definition read as a not-found (and the error was logged nowhere), so a client gave up on a workflow that was fine; `404` is now only for a definition that does not exist or is `internal`, whose bytes are unchanged. The run listing and the schedules listing, which could answer `500` with the driver's text in the body, and the routing-rule and tag listings, answer the same `503`; the driver's error is in the log and never in the response. The check also reads only the `exposure` column: it used to read the whole definition row, including the module's bytes (19 MB for a Python module), once per request. **Behaviour change for a client that treated every 4xx/5xx the same:** a `503` here is safe to retry.
- **Six first-run messages that pointed away from the cause, or alarmed on a healthy run** (cleat#3792). (1) A start whose input is the wrong type against an object schema (a Python `hello(h, name: str)` started with `{"input":"Ada"}`) said `type: want object, got string` with an empty `field`; it now adds the shape it wants, `this entry point takes its input as an object keyed by parameter name: {"name": <string>}`; `field` and `rule` are unchanged. (2) A new worker logged four `WARN`s about `recent database trouble` and then that it `has not reclaimed a stale run in a while; check its database connectivity` in its first ~30 s on a healthy database; inside twice the reclaim window of its start, with no trouble recorded, it now logs one `INFO` line per tick saying a new worker waits out its start-up grace period, and does not count it toward the chronic-skip alarm. After that window a gate still closed behaves as before. (3) The `a SECOND worker will not fit` warning now says `This worker fits` and `Nothing is wrong with a single worker`; its level is unchanged. (5) The `cleat.yaml` `entry_points` mismatch error now says the Go build names an entry point by its function in snake case and does not read a `// @cleatEntry(name=...)` comment. (6) `cleat build --target python|java|rust|assemblyscript -o <dir>` creates `<dir>` first; the Python build used to print `Build SUCCESS` and then fail with `open <dir>/<name>.wasm: no such file or directory`. (9) A Python workflow is stamped with its name, so `cleat deploy` prints `Workflow: hello v1` instead of `Workflow: unknown v1`. Not changed: the `W003` warning on the scaffold's own entry point (left visible on purpose), the API key a worker prints when it finds none, and what a redeploy of version 1 reports.
- **A run waiting on a child, a promise or a group was counted as growing by about one event every 30 s, and a quota or an early `ContinueAsNew` could follow** (cleat#3779). `workflow_instances.event_count` was incremented by the number of records each append carried, and a wake at a still-pending `await_child`, `await_promise` or `await_all_children` records the same step again (an upsert, on purpose), so each wake added one to the count and nothing to the rows; a repeated finalize did the same. Replay's "replay history is shorter than the instance's recorded event count" warning (cleat#1507) therefore fired on healthy runs, and a parent waiting a few minutes on a child could pass `--max-quota-events` (default 50000, on by default: about 17 days of waiting) and log `event quota exceeded` on every wake, and the same inflated count seeds the automatic `ContinueAsNew` threshold, which would roll a run over early. The count is now set to the highest step recorded plus one, on PostgreSQL, MySQL and SQL Server, which a re-record or a repeated append cannot inflate and which stays the number of steps after compaction. **No migration, and no recount:** a run whose count an older worker inflated is set back to the true value by its next append. The warning now means what it says again.
- **Installing cleat from source on a new machine failed at the first command, and on a machine with no C compiler it appeared to succeed** (cleat#3787). Go 1.27.4 and newer cannot link cleat: their cgo rejects the `libwasmtime.a` that wasmtime-go ships (`disallowed LTO section ".llvmbc"`, wasmtime-go#299, the hold in cleat#3701), and go.dev/dl serves the newest Go, so the README's `go install …@latest`, `make setup` followed by `go build`, and the quick-start's own prerequisites all failed on a fresh machine; `make setup` printed `[OK] Go go1.27.4` immediately before step 1 failed. With no C compiler at all Go turns cgo off by itself, `go install …/cleat-worker@latest` exits 0, and the worker it installs cannot run a workflow; it reported that only after `--migrate-only` and `--generate-api-key` had already succeeded, in terms of `CGO_ENABLED=0`, which the reader had not set. The README and the quick-start now lead with the prebuilt release assets (the `cleat` tarball and the worker `.deb`: no Go and no compiler, ten seconds on a bare machine) and give `GOTOOLCHAIN=go1.27.3` and `build-essential` (`gcc` alone is not enough) for building from source. `make setup` / `make tools-go` now fail on Go 1.27.4 or newer with the fix. `cleat-worker` now refuses to start, before touching a database, when it has no wasmtime backend, and says what to install; `--list-plugins` and `--verify-backend` still answer. A worker built with Go 1.27.3 carries GO-2026-6859 (cleat#3701), as do the release assets.
- **Python `await_signals` returned a signal's name and payload as NUL bytes, and `get_scope` raised an error numbered with the length of its own instance key (cleat#3786).** A tier-1 language could not receive a signal or read its own scope. The cause was the shape of the two WIT imports (out-pointers a component host cannot write through), not either dispatcher; they now return values, and a pre-fix component is refused on the call. **Why every test was green:** the engine tests used a mock handler that wrote nothing and asserted only that the packed word came back unchanged, the SDK tests stubbed the import, and the one example that exercised `await_signals` ran its **timeout** branch, the one case whose result was correct. The tests that replace them run a real Python component through the real engine and wasmtime, and through a worker with PostgreSQL. See the UPGRADE NOTES entry: this is breaking for Python components built before the fix.
- **On PostgreSQL with `--encrypt-sensitive-payloads` on, compaction no longer writes the compacted events' sensitive fields in plaintext (cleat#3774; a security fix, see the first UPGRADE NOTE for the affected versions, the workaround and the steps to take).** `PostgresStore.CompactHistory` now seals `workflow_payloads.compaction_state` with the format `workflow_payloads.input` uses (a JSON string literal wrapping per-tenant AES-256-GCM ciphertext) and `LoadCompactionState` opens it. A state written before this fix still reads. A sealed state that will not open is an error wrapping `ErrPayloadDecryption`, not an empty state. `cleatctl reseal-payloads` now covers `compaction_state`: it moves a sealed value to the current key and form, and it seals a plaintext one in place. **Its writes now compare before they set** (for every table it sweeps, not only this column): the replacement is sealed from the value it read, and it was written keyed on the primary key alone, so a worker that wrote a newer value in between would have been overwritten by a sealed copy of the older one (for `compaction_state`, a run that then replays without the events compaction deleted). A value that is no longer what was read is left alone, reported as `changed since read`, and the command exits non-zero until a re-run finds none. **The worker no longer replays a run without its compaction state, whatever the reason it could not be read:** it used to log a warning and replay the tail alone, which diverges from what the run already did, because the compacted prefix exists only in that column. It now returns the run to the queue, for another worker if the cause is a key this worker lacks. A new test fails when a `workflow_payloads` column is neither covered by the reseal sweep nor named as non-sensitive, so the next column added to that table is asked about.

- **On PostgreSQL, a run could execute another tenant's workflow code when its connection bypassed row-level security (cleat#3740).** The reads a run makes of its definition (`LoadWASM`, `GetWASMLength`, `GetWASMDigest`, `LoadWorkflowConfig`, `LoadDAGSpec`, `ListVersions` and `ValidateVersion`) carried no `tenant_id` predicate and relied on row-level security alone. Through a connection the policy does not apply to (a superuser, or a role with `BYPASSRLS`) they answered from whichever tenant's row came first. When two tenants hold the **same workflow name and version**, a run in one of them loaded and ran the other tenant's module, with its own tenant's input. Measured on PostgreSQL 16 as a superuser, in both insertion orders: a tenant A run made the call only tenant B's build makes, and the reverse. Each statement is now scoped to the store's own tenant, as the SQL Server and MySQL statements already were. **Who was exposed:** a worker refuses to start on such a connection by default (`--rls-check=auto` with `--require-auth`, which defaults to true), so this needed `--require-auth=false` or `--rls-check=off`, which `tiers.yaml` does not support. `--tenant-isolation=role` did not change it: the per-tenant pools serve the engine's database handle for host calls, and these reads still run on the shared `--db` pool. The same statements are in v0.5.0 and earlier releases; there is no 0.5.1, so the fix ships in 0.6.0. **`cleatctl replay`, `debug` and `deploy` open their store for the default tenant and take no tenant argument.** Through a bypassing `--db` they could read another tenant's definition; they now read only the default tenant's, so replaying or debugging a workflow that belongs to another tenant reads the default tenant's definition of that name and version, or reports `wasm not found`. `deploy`'s "WASM unchanged" check compared against whichever tenant's row came first and now compares against the default tenant's own. **Not measured:** MySQL (read only: its statements carry the predicate), and the `cleatctl` behaviour above (read from the code).
- **`cleatctl replay` and `debug` now read a run through the store of the tenant that owns it (cleat#3766; it replaces the sentence about them in the cleat#3740 entry above).** `cleatctl` opened one store, for the default tenant, and the two commands take no tenant, so since #3740 a run of any other tenant was read through the wrong one: its definition came back as the default tenant's definition of the same name and version (or `wasm not found`), and its event history as empty (the PostgreSQL history read already carried the store's tenant). The run's own row names its tenant, and the lookup of that row is not tenant-scoped, so both commands now take the tenant from it, with no new flag, and open a store for it: `replay`, `debug` and `debug --watch`. They print a `Tenant:` line when it is not the default tenant, and nothing changes for a run of the default tenant. **A run that is not found now says why:** `not found, or is not visible to this connection's tenant` on a connection that bypasses row-level security, and on one that does not (it is refused outright, `cleat.tenant_id is not set`) that the connection is subject to row-level security and has no tenant context; both say `cleatctl` reads the one `--db` database and has no sharded store, so a run on another shard is not found. **On MySQL a run of another tenant is refused with a message instead:** MySQL keeps each tenant in a database of its own and opening another tenant's store would create its database, which a read-only command must not do. `cleatctl deploy workflow` is unchanged and still deploys to the default tenant only; it now prints `Tenant: 00000000-0000-0000-0000-000000000000 (cleatctl deploys to the default tenant only)` after its `Deployed` line. Whether `deploy` should take a tenant is an open product question. **Measured on PostgreSQL 16, as a superuser:** a run of a non-default tenant with 3 events, whose definition name and version both tenants hold as 25-byte and 10-byte builds, now reports `Events: 3` and `WASM size: 25 bytes` through `replay` and `debug`. **Not measured:** SQL Server and MySQL (the SQL Server path is the same code with that dialect's factory).
- **A workflow whose deadline had already passed when its guest was about to start was reported as a 1 ms `--wasm-instance-timeout` trap (cleat#3746).** When ctx's deadline was already past, the wasmtime backend clamped the guest's budget to one millisecond, ran it for one 50 ms epoch tick and reported `execution time limit exceeded (1ms wall-clock budget; configure with --wasm-instance-timeout)`: a number nobody configured, naming a flag that was not the bound. The time that used the deadline up was spent before the guest started (the native component path compiles the component first, on every call: cleat#3748). The guest is now not started, and the run fails as every other workflow-duration expiry does: `host: workflow <id>: execution timed out`. **When the deadline is what stops a guest that is already running** (the post-start fence is unchanged), the error now says `(<d> wall-clock budget, the time left on the workflow's deadline; configure with --max-workflow-duration, or the tenant's or the run's workflow timeout)` instead of pointing at `--wasm-instance-timeout`, which the guest was inside. The text up to `wall-clock budget` is unchanged, for anything that reads the number. Reproduced deterministically with a synthetic spinning component: a 20 ms ctx deadline against a ~48 ms compile gave `1ms wall-clock budget`; a 100 ms deadline gave `61.97ms`. Only a deployment that sets a workflow-duration bound (`--max-workflow-duration`, a tenant's or a run's lower value) can reach it; the default is no bound. **Public API change in `cleat/wasmtest`:** `WithCallTimeout(d)` and `DefaultCallTimeout` (30 s) are new, and a `WasmTestEnv` no longer carries one 30 s deadline for its whole life. Each `Execute` and `Replay` now gets its own bound (default 30 s, per call), so a test that makes two heavy calls no longer shares a single budget between them. A test that relied on the env's own context expiring 30 s after `NewWasmTestEnv` no longer gets that; its calls are bounded individually. **Also changed, in the legacy per-defer pass** (`runDefers`; no SDK-built guest exports `cleat_defer_<id>`, so only a hand-written guest reaches it): a defer that would start after the pass's shared deadline has gone is no longer started. It used to get one epoch tick (up to 50 ms) under the 1 ms clamp, and a trap. It is now logged as `defer execution failed` with `the workflow's deadline passed before the guest started`. The defer paths that run after a kill or a suspension set their own epoch budgets and do not go through this.
- **`--redact-patterns-file` patterns are now applied (cleat#3583, #3591).** The flag was accepted and its file was read, but nothing consulted what it loaded, so a field an operator named there was not redacted at all: an operator who set it and believed a field was protected was not protected. Each line is now a plain substring matched case-insensitively anywhere in a field name, as `docs/reference/worker-config.md` says (it had described regular expressions, which they never were). **A custom pattern is wider than the built-in word match and has no exception for descriptors**: a custom `token` also redacts `max_tokens`, `token_usage` and `tokenizer_name`, which the built-in `token` leaves alone. A custom line that spells a built-in name is now loaded too; it used to be dropped. Like every redaction since cleat#3581, this applies where data leaves the system, not in storage.
- **`--version-gc-interval` now collects every tenant a worker serves, not only its own (cleat#3708, follow-up to #3572).** The loop ran the collection through the worker's own store only, and the statements behind it carry no tenant predicate (row-level security scopes them), so with the flag on every other tenant kept every old workflow-definition version for ever. With `--claim-across-tenants` it now runs the same collection, same policy, through each served tenant's own store; a version with a running instance is kept whichever tenant it belongs to. **The flag is still off by default**, and with it off nothing is collected for any tenant. **Measured** on PostgreSQL 16.14 as `cleat_app` and on SQL Server 2022: a non-default tenant's versions 1 and 3 of four were collected, version 2 (a run on it) and 4 (newest) kept, and its ineligible versions untouched; the worker's own tenant was the control and passed before and after. MySQL and a sharded store cannot list tenants and are unchanged; MySQL was not run. `POST /api/versions/gc` stays scoped to the caller's tenant. **A hazard that predates this change, fixed in the next entry (cleat#3729):** `GarbageCollectVersions` groups definitions by workflow name alone, and the PostgreSQL definition statements carried no tenant predicate, so on a connection that **bypasses** row-level security (a superuser, or a role with `BYPASSRLS`) one pass treated two tenants' same-named workflows as one and could delete another tenant's versions while keeping the caller's (measured on PostgreSQL as a superuser: tenant B's versions 1 and 2 deleted, the default tenant's 3 and 4 kept, with 2 kept per name). cleat#3729 scopes those statements to the store's own tenant.
- **On PostgreSQL, the workflow-version statements are now scoped to the store's tenant in the SQL, not only by row-level security (cleat#3729).** `ListWorkflowDefs`, `GetWorkflowDef`, `MarkVersionDeprecated`, `PurgeWorkflowDef`, the sharded purge hold, `CountActiveInstances` and `GetActiveInstanceCountsByVersion` carried no tenant predicate, so through a connection that **bypasses** the policy (a superuser, or a role with `BYPASSRLS`; an operator's `--db` DSN commonly is one) a store saw every tenant's definitions, and `GarbageCollectVersions`, which groups by workflow name, treated two tenants' same-named workflows as one. **Measured:** a pass through the default tenant's store deleted another tenant's versions 1 and 2 and kept the default tenant's 3 and 4 (two kept per name); a purge of `(name, 1)` deleted every tenant's version 1; a deprecate changed every tenant's row; another tenant's running instance counted as protecting this tenant's same-numbered version. All of it was reachable from `cleatctl versions gc`, `POST /api/versions/gc` and the worker's `--version-gc-interval` loop, which share these statements. Each statement now carries `tenant_id = <the store's tenant>`, as SQL Server's and MySQL's already did. On a connection the policy applies to nothing changes. **Not changed:** the other `workflow_defs` reads on the execution path (`GetWASM` and the like) still have no predicate on PostgreSQL; tracked separately. SQL Server measured as `sa`: it was already scoped (its policy applies to that login, and its statements carry the predicate); MySQL gives each tenant its own database and is single-tenant by decision.
- A worker that serves other tenants now beats their runs through the isolated heartbeat pool too (cleat#3571, follow-up to #3566). `--heartbeat-max-connections` reserves a pool so a saturated execution pool cannot queue a heartbeat behind it, but only the worker's own tenant's runs used it: another tenant's beat went through that tenant's store on the execution pool, so a burst of execution traffic could delay it past the reclaim window and the run would be taken back while it was still executing. It now uses the same pool re-scoped to the run's tenant (no new connections), on PostgreSQL and SQL Server. MySQL is single-tenant and a sharded store cannot be re-scoped, and both are unchanged. **Measured** on PostgreSQL 16.14 as `cleat_app` and on SQL Server 2022 with the execution pool's only connection held: before, another tenant's beat ran out its 4 s deadline and `heartbeat_at` did not move; after, it lands. The worker's own tenant's run is the control and passed before and after. MySQL was not run.
- `cleat-worker --shards-file <file> --migrate-only` now migrates every shard, not only the first (cleat#3718). It exited 0 after migrating the first shard's database and left the others with no schema, and a normal start then failed on a missing table that named no cause. Now the core migrations run on every shard (plugin migrations stay on the first, the admin shard), every shard's migration chain is checked before any shard is changed, and a shard that cannot be migrated makes the run exit non-zero naming it. `--migrate-on-start` does the same. `--migrate-db` still names the first shard's migration connection only; the other shards are migrated through their own `conn_str`, so that login needs DDL rights. **A shard built with the `psql` loop `docs/sharding.md` used to give has no migration ledger, and `--migrate-only` fails on it at the first object that already exists**; migrating such a shard in place is not covered. A normal start now also checks every shard's migration chain and refuses, naming the shard, when one belongs to another release (the rule the first shard already had, cleat#3405); it still verifies that the schema is not behind for the first shard only. Measured on PostgreSQL 17 with the shipped binary: before, `--migrate-only` exited 0 with 11 migrations recorded on shard 0 and none on shard 1; after, 11 on each. Not run: SQL Server and MySQL (a shards file is PostgreSQL-only), or more than three shards.
- **A worker's memory bookkeeping ignored every tenant but its own (cleat#3572).** Two defects, one cause. The 10-minute memory-sample cleanup trimmed `workflow_memory_samples` through the worker's own store only, and the samples are written to the store of the tenant the workflow belongs to, so every other tenant's samples were never trimmed and grew without bound; it now trims each tenant through that tenant's own store, under that tenant's row-level security, with the same cap. And the 5-minute estimate reload replaced the whole in-memory estimate map with the worker's own tenant's rows, so every reload discarded what every other tenant had learned: the exported per-definition memory estimate gauge, which reads that map, stopped being refreshed for those tenants (it keeps its last value), and their next sample seeded the smoothed estimate from a single value. (Nothing in production reads the map to size a run, so this affected the gauge and the learned estimate, not how workflows were scheduled.) It now replaces only the loaded tenant's keys. Needs `--claim-across-tenants` (the default) and a store that can list tenants, as the stale-run reaper and the other per-tenant loops do. No schema change. Measured as the RLS role on PostgreSQL and SQL Server: a non-default tenant's eight samples are left at the cap of three after one tick, and with the sweep removed they stay at eight while the worker's own tenant's are still trimmed.
- **A workflow of any tenant but the worker's own was never compacted (cleat#3572).** The compaction loop found its candidates, and compacted them, through the worker's own tenant's store only, and both steps scope themselves to their store's tenant, so a long-running workflow of another tenant on the same deployment kept its whole event history however long it grew: unbounded replay cost and an unbounded `event_history` footprint, on a feature that is on by default. It now finds and compacts each other tenant's candidates through that tenant's own store (a candidate is compacted through the store that found it), under that tenant's row-level security, up to 10 per tenant per tick as for the worker's own. Needs `--claim-across-tenants` (the default) and a store that can list tenants; MySQL is single-tenant and unchanged. No schema change. Measured as the RLS role on PostgreSQL and SQL Server: a non-default tenant's 12-event history is folded to its 2-event tail by one tick of a worker whose own tenant is the default, and with the other-tenant pass removed it stays at 12 while the worker's own tenant's is still compacted.
- **Tier 1 ran six `cmd/cleat` tests that build a Java or AssemblyScript guest, and went red when
  Gradle's download host answered 504** — `tiers.yaml` puts those languages in tier 2, but the placement
  guard walked `engine/` only, so nothing noticed that `cmd/cleat` (a tier-1 package) carried
  `TestJavaBuildRefusesAStaleManifest`, `TestJavaBuildRefusesMultipleManifests`,
  `TestJavaExampleEntryPointResolutionLive` and three AssemblyScript siblings (cleat#3690,
  cleat#3689). The guard now walks every `tier1.packages` directory, the six are excluded from
  Tier 1, and it checks that `ci.yml`'s `commands` leg still provisions the toolchain and runs
  `./cmd/...` unfiltered, since `go test -skip` leaves no skip line to say a test runs nowhere.
  Seven other tests that reach a builder stay in Tier 1 because they refuse before any toolchain
  starts (measured with none on `PATH`). `tests/crash`'s agent-loop test was the one exception
  until cleat#3692.
- Tier 1 no longer builds Rust, Java or AssemblyScript clients in `tests/crash` (cleat#3692). The
  agent-loop acceptance ran one subtest per client language, so its `rust`, `java` and
  `assemblyscript` subtests fetched Cargo, Gradle and npm dependencies inside the gate, which
  `tiers.yaml` puts in tier 2, and `tier1.exclude_tests` cannot name a subtest. The tier-2
  clients are now a top-level test of their own, excluded from Tier 1 and run by `ci.yml`'s `crash`
  leg, which provisions the toolchains. The tier-1 test keeps `go` and `python`. `tier1-gate.yml`'s
  rest shards no longer set up a JDK 17 or Rust for it, and the placement guard has no exceptions
  left to name: it checks that the `crash` leg still provisions every language the excluded test
  reaches and runs `./tests/crash/...` unfiltered.
- Dropping a tenant on SQL Server no longer returns a connection to the pool when clearing its session context failed (cleat#3647). `beginDropTx` clears the dropped tenant's session context before releasing the connection it pinned, and ignored the clear's failure; after a request was cancelled inside `admin.drop_tenant` the clear was refused, so the connection went back to the pool still holding that tenant. With the driver's session reset on reuse (go-mssqldb v1.11.2, as shipped) the next statement on the pool ran as no tenant, so nothing was observed to leak: this removes a dependence on the driver on the application login's pool. A connection whose clear fails is now discarded. Pinned by `TestAClientAbortDuringADropLeavesNoTenantOnThePool` (SQL Server).
- A request to a route that skips authentication is no longer answered `401 {"error":"invalid session"}` because of its `Authorization` header (cleat#3654). `POST /ingest/{source_id}` and `POST /slack/interactive` are reachable without a cleat credential, but when `oauthprovider` was loaded a Bearer token of 64 lowercase hex characters on either was looked up as an OAuth session and refused when none matched, while the same request with no header, or with a differently shaped one, reached its handler. `auth.MiddlewareWithMux` now records that the mux resolved a request to one of the exempt patterns, and the plugin leaves such a request alone; nothing else reads it. Observed through the real worker; not observed: whether any deployed sender sends such a header on these routes.
- Two concurrent deploys of one workflow version with different bytes can no longer leave a sharded store's shards holding different code (cleat#3547). The deploy wrote each shard in turn and nothing ordered two deploys across shards, so one shard could end with one deploy's bytes and another with the other's while both returned success. A deploy now takes a PostgreSQL advisory lock on the shard the name hashes to, keyed on the tenant, name and version, and holds it until the last shard is written; a second deploy of the same version waits for it for up to 60 seconds, then fails with `ErrWorkflowDefDeployInProgress` (HTTP 409 from `POST /api/definitions`) and writes nothing. A multi-shard store whose first shard cannot take the lock refuses to deploy rather than running unordered. Replacing a version's bytes is still allowed, as on a single store. Deprecate and purge are not yet under the lock. `cleat deploy --db` writes one shard only and does not take it.
- A purge of a workflow version on a sharded store no longer loses a race with a run starting on one of its shards (cleat#3687). It asked every shard whether it would refuse, rolled that back, and then deleted shard by shard, so a run starting in between made the last shard refuse after the others had committed and left the shards disagreeing about whether the version existed. The purge now runs its DELETE on every shard and holds each open, committing only once every shard's DELETE has succeeded; a run that starts for that version meanwhile waits for the purge instead of slipping between its writes. The deletes are held for at most the cross-shard lock's 60 seconds, counted until every one is held, then everything is rolled back; the 60 seconds does not run during the commits. Still possible: a commit that fails after another shard has committed (the shards after the failing one are rolled back and keep the definition), a crash or a cancel between commits, splits the purge, as before; the error names the shards written and deploying the version again restores them. Documented in `docs/sharding.md`.
- Deprecating or purging a workflow version on a sharded store now takes the same cross-shard lock as a deploy of it (cleat#3547). Each wrote every shard in turn with nothing ordering it against a concurrent write to that version, so a deploy landing between a purge's writes could leave one shard holding a definition the name's own shard no longer had, and two deprecations could leave the shards disagreeing about the flag. A deprecate or purge that cannot take the lock within 60 seconds writes nothing and answers HTTP 409 on `/api/versions/{name}/{version}/deprecate` and `/purge` (it was a 500 for every error). `docs/sharding.md` no longer names `cleatctl` as a way to reach every shard: like `cleat deploy --db` it writes the one database it is given (cleat#3684).
- A store that cannot say whether a tenant is suspended no longer starts work for it silently (cleat#3552). `POST /api/workflows/{name}/start` and a plugin-initiated start asked with a bare type assertion on `engine.TenantSuspensionReader` and skipped the check when a store failed it, which is how the plugin path (cleat#3594) and a sharded store (cleat#3596) went unguarded without anything failing. A store must now either implement the reader or declare `engine.NoTenantSuspensionMarker`, and one that does neither is refused: the HTTP start answers 500 naming the store's type, the plugin start returns `engine.ErrTenantSuspensionUnanswerable`, and a shard that does neither makes a sharded store's answer an error. `MySQLStore` declares the marker, because it is single-tenant and has no `admin.tenants` to read, so nothing changes for it. The check is `engine.TenantSuspended`. Not a break for embedders: both start paths are in `cmd/cleat-worker` (package `main`), which the worker builds only with its own store types, so the only public change is new exports; a fork of the worker that supplies its own `WorkflowStore` needs one of the two.
- A webhook receiver can now refuse an event for good (cleat#3611). The `notifications` delivery loop retried every non-2xx answer, a 4xx included, up to ten times over about 6h21m, so a receiver that said "this will never be accepted" was called again for hours. A **410, 413 or 422** now marks the delivery `failed` on the first attempt, with the same `HTTP <code>: <body>` reason. **400, 401, 403, 404, 408, 425, 429, every 5xx and every network error stay retryable**, on purpose: they are what a receiver answers while its credentials, allow-list or route are wrong or not yet deployed, an operator repairs them from outside, and nothing can resend a `failed` delivery yet (cleat#3612). 400 is in that set because receivers commonly answer it for a failed signature check, which a rotated secret repairs; it is to be revisited when #3612 lands. Pinned on PostgreSQL, MySQL and SQL Server with a real receiver per status code, in both directions.
- A suspended tenant can no longer start work on a sharded worker (cleat#3596). `POST /api/workflows/{name}/start` and a plugin-initiated start both decide whether to refuse a suspended tenant with a type assertion on the store they hold, and `engine.ShardedStore` did not implement `TenantSuspensionReader`, so on a sharded deployment the assertion failed and the check was skipped without a word. Measured through `startPluginWorkflow` on a one-shard store over PostgreSQL: a suspended tenant's start succeeded and created a run. `ShardedStore.IsTenantSuspended` now reports a tenant suspended if **any** shard says so (a shard is a database or a schema in a shared one, and the store cannot know which holds a tenant's row), and a shard that errors or cannot answer makes it an error, which both start paths turn into a refusal. A tenant with no row on any shard is not suspended, as on an unsharded worker. The suspend and resume routes still answer `501` on a sharded worker, so what this protects is a flag set directly on a shard's `admin.tenants` (for example with `cleatctl suspend-tenant` pointed at that shard's database; not exercised against a sharded deployment here).
- `cleat-worker` no longer logs "encryption at rest enabled" when only `--encryption-key-file` is set (cleat#3589). That combination loads a key and seals nothing, because every seal also needs `--encrypt-sensitive-payloads`, so the line told an operator their workflow data was encrypted while it was stored in plaintext. The startup line now says what is true in each state: neither flag (INFO, plaintext), key file only (**WARN**, plaintext, the key is available only to plugins through `plugin.Payloads`), and both flags (INFO, sealed). It is also logged once, where the unsharded path printed it twice. Startup behaviour is unchanged: the key file alone is still accepted.
- A suspended tenant's schedules, event triggers and job queue no longer start runs (cleat#3594). A plugin-initiated start went through `startPluginWorkflow`, which, unlike `POST /api/workflows/{name}/start`, never asked whether the tenant was suspended, so a suspended tenant kept creating runs. They sat `ready` and unclaimed, because the claim takes its tenants from a list that omits a suspended one, and they counted as unsettled. `startPluginWorkflow` now refuses a suspended tenant before it creates anything, and refuses when the flag cannot be read. Measured on PostgreSQL: a suspended tenant's plugin start returned a run id and left a `ready`, unassigned run; after the change it returns an error and the tenant's run-row count is unchanged, and resuming the tenant lets the next start create one. The refusal is an ordinary error from the host's `StartWorkflow`, so the scheduler, event-triggers and job-queue log it at ERROR as they log any failed start; none retries it in a loop (read from their code, not run). A store that cannot answer (MySQL, which is single-tenant, and a sharded store) is not refused, as with the HTTP start. `cleatctl suspend-tenant`'s help text now says what it stops.
- A terminating run of a non-default tenant is no longer left in `terminating` past its defer-phase deadline unless a worker of its own tenant sweeps (cleat#3572). A workflow that owes cleanup is terminated in two phases: it enters `terminating`, and a worker replays it to run its defers; if the cleanup cannot finish, `ExpireDeferPhases` applies the recorded outcome once the deadline passes. That sweep scopes itself to its store's tenant, and the reaper tick ran it through the worker's own store only. The test that drives one sweep through the real stores (PostgreSQL as `cleat_app`, and SQL Server through the real factory) fails under the old behaviour on both: the worker's own tenant's overdue phase ends, a non-default tenant's stays `terminating`; with the change both end, and a phase still inside its deadline is left alone. The tick now also sweeps each other tenant through that tenant's own store, behind `--claim-across-tenants` like the stale-run reaper and with the same failure scoping: one tenant's failure is logged and does not count as this worker's database trouble. Unlike the stale-run reaper it has no stall guard, because it decides from a deadline the database recorded and not from a heartbeat this worker may not have seen. MySQL is single-tenant. Retention and the other own-tenant loops are still own-tenant only.
- A finished run's stale concurrency key no longer refuses its tenant's new runs for seven days unless the tenant is the worker's own (cleat#3572). A run's key is released after the commit that makes it terminal, and that release is best-effort by design, so a database blip right after the commit, or a worker dying between the two, leaves a key held by a finished run. The claim picks the tenant's next run under that key and refuses it on every poll (the insert conflicts with the stale row and the holder is not the new run); only `ReapExpiredConcurrencyKeys` frees it earlier than the 7-day `claimedKeyTTL`. That reaper scopes itself to its store's tenant, and the loop ran it through the worker's own store only. Measured on PostgreSQL as `cleat_app`: for the worker's own tenant the key is freed and the new run claims; for a non-default tenant the worker's reaper removed 0 rows, the key stayed, the new run stayed refused, and only that tenant's own reaper freed it. The loop now also reaps each other tenant's keys, queue holders and rate tokens through that tenant's own store, the way the claim, the heartbeat (#3566) and the stale-run reaper (#3570) already visit each tenant, and with the same failure scoping: one tenant's failure is logged and does not count as this worker's database trouble. A worker that cannot serve other tenants (no `--claim-across-tenants`, no store factory) still reaps its own only. SQL Server has the same predicate and was measured the same way, with the same result under the old behaviour; MySQL is single-tenant. Retention and the other own-tenant loops are still own-tenant only (cleat#3572).
- A transient database error while reading a tenant's limits no longer relaxes a tighter-than-operator limit for the whole execution (cleat#3565). The engine read the tenant's settings (and the run's own limits) once, and on any error logged a warning and remembered "no overrides" for the execution, on the argument that the worker's flags are "never wider". They are wider for exactly the tenants that set a tighter limit: a tenant with `wasm_instance_timeout` of 2s against a 30s flag ran its guest under 30s after one dropped connection, and nothing but a log line said so. Now a failed read is retried (three attempts, 100 ms then 200 ms apart) and only a successful read is kept; if it still fails the execution does not start, returns `engine.ErrLimitsUnavailable`, and the worker releases the run with the unservable backoff (5 s by default) instead of recording a failure, so the run keeps its history and is tried again. A cancelled context (a fence, a shutdown) is still reported as the cancellation, not as unreadable limits. **Behaviour change:** a worker whose settings table stays unreadable now stops running workflows, where it used to run them under the flags; each refused attempt logs `could not read this workflow's limits` at ERROR (at most once per run per interval) and counts as a `limits_unavailable` release in `cleat_workflow_releases_total`. The earlier test that pinned the fall-back (`TestAFailedSettingsReadFallsBackToTheFlagsRatherThanFailingTheWorkflow`) is replaced. Why the run in the CI report was fenced 22 ms after its claim, and whether a fenced runaway run ever reaches a terminal state, are cleat#3566.
- `cleat init --template basic <name>` no longer writes the whole argument as the project's module path (cleat#3557). A name with a space or a quote, or an absolute path, gave a `go.mod` that `go mod tidy` refuses (`usage: module module/path`, `malformed module path`), so the project could never build, `init` still exited 0, and its own closing advice, `go mod tidy`, could not fix it. The module is now named for the last element of the directory, as `go mod init` run there would: `cleat init /abs/path/foo` and `cleat init sub/foo` give `module foo` (`sub/foo` used to give `module sub/foo`). A last element that is not an import path (a space, a quote, `$`, `;`, a non-ASCII letter, a leading dash) is refused before anything is written: exit 1, no directory created, and the message names the characters a directory name may use. The check is `module.CheckImportPath`, the one `go mod init` applies; `module.CheckPath`, which the issue suggested, also demands a dot in the first element and would refuse `foo`. So are the names the go command will not take as a module although they are import paths: `go`, `std`, `cmd`, `toolchain`, and the name of any standard library package (`fmt`, `os`, `unsafe`, `runtime`, ...; a name that is only the start of such paths, like `text` or `archive`, is fine). The standard library's names are read from the toolchain that will run `go mod tidy` (`go list std`), so a package added in a later Go is covered. Only `basic` is affected: `agent`, `agent-workflow`, `workflow` and `fullstack` write a fixed `github.com/example/...` module and still scaffold any name.
- An operator key's admin request is now audited as the operator (cleat#3559). The `audit-log` plugin recorded it on the default tenant's chain with an empty `user_id`, identical to that tenant's own requests and with no trace of which key acted. The row's `user_id` is now `operator:<KeyID>` (the key's random identifier, shown by `cleatctl operator-key list`, not derived from the key). The row goes on the chain of the tenant the admin handler says it acted on (`auth.NoteAuditTarget`, said only after the workflow is found in that tenant's store), so that tenant's owner can see who acted on them and an unknown tenant UUID in a URL starts no chain; a request that acted on no tenant (health, drain, a 404) stays on the default tenant's chain, now distinguishable. A tenant in the request context is ignored for an operator request, since an operator has none and anything there did not authenticate.
- `cleat init` now ends its output with what is wrong when the scaffold's `go mod tidy` fails, and the command that fixes it (cleat#3533). It still exits 0, so a user who is offline or behind a proxy still gets a project, but the warning it printed sat in the middle of the output with `Created ... project` after it, and for the full-stack template two more lines after that, so the last thing a user read was that all was well. The last line is now `WARNING: <dir> was created but will not build yet: its dependencies were not resolved (the cause is above). Fix it with: cd <dir> && go mod tidy`, on stderr. When the cause is a network or stream error that a re-run usually clears, the parenthesis reads `(the cause is above, and looks like a transient network error, so re-running the command usually fixes it)` (cleat#3659, #3673). A cause it does not recognise keeps the wording above, and so do a refused connection and a disabled proxy, since re-running clears neither. `init` does not retry. A successful `init` prints nothing new.
- A minted operator key now works on a real worker (cleat#3555). `GET /api/admin/health` with a valid `cleat_op_` key answered `401 invalid or revoked API key`: the operator layer authenticated the key and then handed the request to the tenant layer behind it, which looked the key up as a tenant key. An admitted operator request is now served around the tenant and host-binding layers, which an operator key has no tenant or domain to satisfy. Nothing changes for a tenant key, an unknown or forged key, or an operator key on a non-admin route (still `403`). The chain is now built by `composeAuthChain` (`cmd/cleat-worker/auth_chain.go`), which `main` and the new full-chain test both call; every earlier test ran the operator layer over a stub or put the operator in the request context by hand, so none could have seen this.
- `PUT /webhooks/{id}` no longer answers `404 webhook not found` for a webhook that exists when the update changes nothing (cleat#3541). On MySQL the handler's `updated_at = now()` has second precision and MySQL reports rows *changed*, so a second PUT within a second of the row's last update, one that sets only values the row already holds or rotates only the secret, affected 0 rows and was read as a missing webhook. Measured before the change on MySQL: `{"enabled": true}` sent four times to an enabled webhook answered 200, 404, 404, 404; PostgreSQL and SQL Server answered 200 every time. An update that affects 0 rows now asks whether the webhook exists (the statement the other read paths use), so an id that never existed, another tenant's webhook and a deleted one still answer 404. A client that PUTs its desired state on every start, as clew's `ensureDispatchWebhook` does, no longer fails a restart that lands within a second of its last PUT. The other plugins' update handlers share the `updated_at = now()` shape and were not changed here. No schema change.
- `PUT /schedules/{id}` answers `404 schedule not found`, not `200 {"status":"updated"}`, when the schedule is deleted between the handler's existence check and its update (cleat#3551). The update's affected-row count was discarded, so an `UPDATE` that matched nothing was reported as done. On 0 rows the handler now asks whether the schedule exists, so a `PUT` that changes nothing is still `200` on MySQL (which counts rows changed, as in cleat#3541 and cleat#3550).
- `PUT /datadog/configs/{id}`, `PUT /pagerduty/configs/{id}` and `PUT /slack/configs/{id}` no longer answer `404 config not found` for a config that exists when the update changes nothing (cleat#3550, the same defect cleat#3541 fixed for `PUT /webhooks/{id}`). On MySQL the handler's `updated_at = now()` has second precision and MySQL reports rows *changed*, so a second PUT within a second of the config's last update that sets only values it already holds affected 0 rows and was read as a missing config; measured before the change on MySQL, the second of two identical PUTs answered 404 in all three plugins, while PostgreSQL and SQL Server answered 200. An update that affects 0 rows now asks whether the config exists for the tenant, so an id that never existed and another tenant's config still answer 404. No schema change.
- A webhook with `enabled = false` no longer receives deliveries (cleat#3539). The flag was stored, listed and written back by `PUT /webhooks/{id}`, and read by nothing that sends, so a disabled webhook went on being queued and POSTed to. Now `send_webhook` on a disabled webhook fails with `webhook disabled: <id>` (a different error from `webhook not found`), and deliveries already queued are held, not sent and not changed, and go out when the webhook is re-enabled. A held delivery shows as `pending` or `retrying` in `GET /webhooks/{id}/deliveries`, and held rows are kept for as long as the webhook stays disabled; deleting the webhook cancels them. **Behaviour change:** a workflow that calls `send_webhook` with a webhook someone disabled now gets an error where it used to succeed, so an app that disables a webhook it considers retired while runs still hold its id will see those runs fail at the send. (clew#317 leaves a retired row behind for exactly that reason and does not disable it.)
- A sharded store now replicates each workflow definition to every shard (cleat#3545). A deploy wrote the definition to the shard its name hashes to, but each run is placed by its run ID, and `workflow_payloads_def_fkey` is a foreign key inside one database, so a run on any other shard failed to start. Deploy, deprecate and purge now reach every shard (the error names the shards written and the ones that failed; a purge is asked of every shard first and changes nothing if any refuses, which a shard holding finished runs of the version routinely does), the cleat#3497 refusal counts open runs on every shard before any is written, `ListWorkflowDefs` returns each version once, and `CountActiveInstances` sums every shard. Tags and routing rules stay on the shard the name hashes to. Nothing is migrated: a definition already on one shard is copied by deploying it again. `cleat deploy --db` still writes the one database it is given.
- `cleat vet` and `cleat build --json` no longer reject a Go package that `cleat build` accepts (cleat#3524). The filter that drops threading errors for functions the transform auto-threads ran only in `cleat build`'s plain path, so on a package with pass-through functions in a global-`h` package (`testdata/autothread`) `cleat build` exited 0 while `cleat vet` and `cleat build --json` exited 1 with the stale error. It now runs once, inside `analyze`, so all three agree on the analysis verdict (at that point `cleat build` could still refuse a frozen child it cannot pin or a bad `//cleat:exposure`, which `cleat vet` did not; those two are now shared, see the next entry, and code generation and the WASM compile remain `cleat build` only). `docs/reference/cli.md` now says to run `cleat vet` before pushing a Go workflow, since `go build`, `go vet` and `go test` do not run these checks.
- Two workers can no longer POST the same webhook delivery (cleat#3526). Every worker runs the `notifications` delivery loop, which read due rows with a plain `SELECT` and sent the POST before any status change, so two sweeps that overlapped both sent it; `send_webhook` is registered `Idempotent: false`. Measured before the change: the receiver saw two POSTs of one delivery on PostgreSQL, MySQL and SQL Server. A sweep now claims each row before sending it, with a compare-and-swap that moves the row's due time forward by a lease (`deliveryLease`, 60 seconds: the 30-second delivery HTTP timeout plus a 30-second margin, derived from the same constant), using the database's clock; only the sweep whose update changed the row sends it. A worker that dies after claiming frees the row when the lease runs out, and a delivery whose webhook was deleted since it was read is not sent. A delivery that fails before its status is recorded is now retried after the lease rather than at the next 30-second tick. The sweep's per-tick "work cycle completed" line is logged at debug when nothing was due. No schema change.
- A webhook sent with `send_webhook` is now attempted as soon as it is recorded, not at the delivery loop's next 30-second tick (cleat#3525). `send_webhook` wakes the `notifications` delivery loop of the same process through a one-slot channel, so the first attempt on the worker that ran the workflow follows in milliseconds rather than 0 to 30 seconds later. Measured: the first POST arrived 20 to 34 ms after `send_webhook` returned on PostgreSQL, MySQL and SQL Server, with the interval left at 30 seconds; with the wake-up removed the test sees no POST within 10 seconds on all three. Other workers' loops are not woken, retries still follow the backoff schedule (1m, 5m, 15m, then 1h), and the 30-second tick is unchanged. No schema change, no new setting.
- `cleat lock <package>` no longer drops a hand-added `cleat.lock` entry, and `cleat lock --update` says which versions it replaced (cleat#3521). `cleat lock <package>` wrote the lock from the scan alone, so a child started from an imported package, which is in the lock only because someone listed it, was removed with no message; it now re-resolves the children the scan finds and keeps every other entry. `cleat lock --update` still re-resolves every name in the lock, as its help says, but it replaced a version chosen by hand without saying so; it now prints `Changed <name>: vA -> vB` for each. `--update <package>` used to ignore the package; it now behaves like `cleat lock <package>`.
- `cleat --db <dsn> build`, `cleat --tenant <uuid> build` and the same before `vet` work (cleat#3519). `build` and `vet` parsed `os.Args[2:]`, which still held the global flag and its value after `main` had consumed them, so the value was read as the package and the command failed (`flag --channel was given after the path ...`, or `cannot read directory <uuid>`). `--tenant` was documented as "must come BEFORE the subcommand" for build-time child resolution, so the documented spelling did not work; only `CLEAT_DATABASE_URL` and `CLEAT_TENANT_ID` did. Every other subcommand already read the arguments after the global flags.
- `cleat build` with a database no longer drops a hand-added `cleat.lock` entry (cleat#3508). It resolved the children the scan found and wrote the lock, and returned the pins, from exactly those, so a child started from an imported package (which the scan cannot see, and which is in the lock only because someone listed it) was dropped from the file and from the built module whenever the workflow's own package had at least one nameable child. The resolved children are now merged into the existing lock: they are re-resolved, every other entry is kept unchanged in the file and in the pins, and the build says which it kept. An entry for a child that is no longer called is kept too: remove it from `cleat.lock` by hand. `cleat lock` does not prune either.
- A worker no longer keeps running a definition's old bytes after they are replaced in the store (cleat#3516). `Worker.loadWASM` validated its in-memory entry by length alone, so a same-length replacement was served stale for the life of the process, and it returned a disk-cache entry without asking the store, so a replacement of any size was. That undid the deliberate hot-fix cleat#3497 allows (`cleat deploy --force`). The cached entry is now compared by content: each store computes a SHA-256 of the stored bytes in the database (`engine.WASMDigester`, on PostgreSQL, MySQL, SQL Server and the sharded store), the length is still checked on every hit, the digest is checked at most every 5 seconds per definition and always before a disk-cache entry is trusted, and a replacement repoints the disk index. A same-length replacement can therefore go unnoticed for up to 5 seconds (now stated in `cleat deploy --force`'s help and in docs/reference/cli.md); a store that cannot hash falls back to reading the bytes. `engine.WorkflowLoader` has the same disk-cache shape and is not changed here (it has no production caller, cleat#3511).
- `cleat build` is reproducible across `-o` paths. It compiles in the output directory and did not pass `-trimpath`, so that directory's path was recorded in the WASM and one source tree built to two output paths gave two different sha256s. Any byte-comparing guard, including the refusal proposed in cleat#3497, would have read a rebuild of unchanged source as a changed workflow. With `-o` inside a git checkout the Go toolchain also stamped the commit (`vcs.revision`, `vcs.time`, `vcs.modified`), so the bytes changed on every commit. The build now passes `-trimpath` and `-buildvcs=false` (cleat#3501). Only the Go build path is changed and measured; the Rust, Java, Python and AssemblyScript builds are not.
- `engine.WorkflowLoader.Deploy` could never succeed: its upsert had `disabled_at IS NULL` inside the `SET` list, which PostgreSQL rejects as a syntax error (cleat#3511). It now deploys through `PostgresStore.DeployWorkflowDef`, so it records the definition for the default tenant and, like the other deploy paths, refuses to replace the WASM of a version that still has open runs (cleat#3497). The three tests it had drove a mock database that accepts any statement and are replaced by tests against a real PostgreSQL. The loader remains PostgreSQL-only, and nothing in this repository outside tests calls the method.
- `cleat deploy`, `deploy-workflow` and the worker's upload API no longer replace the WASM of a workflow version that still has open runs when the new bytes differ (cleat#3497). `cleat build` stamps version 1 by default and `cleat deploy` honours the stamp, so the ordinary build-and-deploy loop replaced v1's bytes under in-flight runs, which then replayed their history under the new code. The refusal is in each store's `DeployWorkflowDef` (PostgreSQL, MySQL, SQL Server) and in `cleat deploy`, from one shared check, and names the version and the number of open runs. Identical bytes stay an idempotent redeploy. `cleat deploy --force` and `deploy-workflow --force` replace the bytes on purpose; the upload API answers `409` and has no force option. Not changed: `cleat build --version` still defaults to 1.
- `cleat build --channel frozen` pins a child named through a constant and refuses one whose name is computed at run time. The scan took a child's name only from a string literal at the call site, so a child named through a Go `const` (as clew's does) got no pin while the metadata still said `frozen`. A named constant or constant expression is now resolved and pinned. A name computed at run time makes a frozen build fail, naming each `file:line`; other channels are unchanged, and `cleat lock` warns about the same calls. A frozen build now also carries `cleat.lock`'s pins when its own package starts no child, so a child started from an imported package is pinned if the lock lists it; with no lock it cannot be pinned, and the build warns (cleat#3500). The build does not discover imported-package children. Go build path only: the Rust, Java, AssemblyScript and Python builds are not changed.
- `POST /api/definitions` no longer creates a version that no worker will run (cleat#3513). It assigned the next free version number when `version` was left out and stored the binary unchanged, so a default build (stamped 1) uploaded twice became version 2 with a binary that says 1, and a binary stamped 0 became version 1; a worker returns a run whose binary stamp differs from its version to the queue, so neither ever executed. The version is now the binary's stamp, a `version` that disagrees with it is a `400` naming both numbers, and a stamp that is not positive is a `400`; a binary with no stamp at all still gets the next free number. This changes a response from a silently broken `201` to a `400`, and a default build uploaded twice now answers version 1 both times.
- Release images (`cleat-worker:vX.Y.Z`) now carry the OCI labels `source`, `revision`, `ref.name` and `version`. v0.4.0 and v0.5.0 were published with none, so a release image did not say what commit it was built from (cleat#3487). Those two tags are not re-published; v0.5.0's provenance is the digest its Release run exported. The labels come from one script shared with the develop and rc image workflows, and `Release Dry Run` now fails if a built image lacks them.
- `CountActiveInstances` and `GetActiveInstanceCountsByVersion` now count a `terminating` run as active on all three dialects (cleat#3506). They counted only `ready` and `running`, so a version whose only open run was mid-shutdown, running its defer phase, read as idle: its count was 0 in `cleatctl versions` and the version metrics, and the version GC tried to purge it. The purge did not delete anything, because the foreign key from the run refuses it, so the visible effect was a GC error on every cycle in place of a skip, and wrong counts shown to operators. The counts now use the same definition of "not settled" as the rest of the engine.
- **A terminated workflow's defer segment could create a promise and take a virtual-object scope it never reached (cleat#4091).** `create_promise` and `set_scope` lacked the defer-segment guard the other new-work calls have. Measured on a real PostgreSQL store, a segment's workflow body (past recorded history, outside a defer body) wrote a promise row and a history event that the terminal transition persists, and took a 24-hour `vo:` key in the concurrency-key store that blocks live workflows wanting the same virtual object. Both now return the stop sentinel and change nothing; a defer body's own call is unchanged. The Go adapters check the sentinel, and the Java and Rust SDKs unwind on it. Python and TypeScript cannot receive it because both WIT functions return a plain string, so the refusal arrives as an empty string; the refused call has no effect. Of the four calls the cleat#4079 audit left open, `poll_update` was already guarded (the audit's engine had no update store, which returns before the guard) and `set_query_state` changes nothing durable. v0.5.0 is affected (read from the tag's source, not executed there).

### Removed
- **`engine.WorkflowLoader` (with `NewWorkflowLoader`, `Deploy`, `Deprecate`, `Load`, `ListVersions`, `ActiveVersions`, `ResolveLatestVersion`, `CacheStats`), `engine.ResolveChildVersion` and `engine.ChildWorkflowOptions` are deleted** (cleat#3765). Nothing in this repository's production code called any of them: the worker deploys, deprecates and lists versions through the store, and resolves a child's version through the unexported `resolveChildVersion` the engine uses. They were tenant-blind (`WorkflowLoader` read and wrote `workflow_defs` and `workflow_instances` without a tenant), so they were a hazard for any embedder that did call them. **What to check:** a Go program that imports `github.com/cleat-team/cleat/engine` and uses one of these will no longer compile; this repository's other modules were checked, external importers were not. Use `Store.MarkVersionDeprecated` and the store's version methods. `cleat.ChildWorkflowOptions` (the SDK type) is a different type and is unchanged. The tests of the deleted code went with it.

### Known issues

- **Sharding is experimental in 0.6.0.** It is not part of the release gate and can change or be removed without the notice a supported feature gets. Five gaps are open and tracked: serving more than one tenant on a sharded worker is not supported (cleat#3606); `cleat deploy`, `cleatctl deploy` and `cleatctl versions deprecate`, `restore` and `purge` write one database and sit outside the cross-shard deploy lock (cleat#3684); a normal start verifies the schema version of the first shard only (cleat#3724); a shard built with the old `psql` loop is not adopted by `--migrate-only` (cleat#3725); a request addressed to a continued run's successor by the successor's own id goes to the shard that id maps to, so whenever the successor's row is on another shard (half the chains in a two-shard measurement on PostgreSQL) a signal or a terminate is refused as not found with no effect, and **a cooperative cancel, the default, is accepted and dropped** (measured at the store call the HTTP cancel uses; that the HTTP response is 200 is read from the code, not run); an error that names the chain's latest run for you to re-address can point at an id refused the same way. **Address a continued chain by its first run's id**: a signal and a cancel sent there were forwarded and applied once (cleat#4381). See `docs/sharding.md`.
- **The 0.6.0 binaries are built on go1.27.3 and carry the `net/http` finding GO-2026-6859.** The fix is in go1.27.4, which cannot link `wasmtime-go` (wasmtime-go#299), so the release stays on go1.27.3. The `govulncheck` gate carries a waiver for this finding through 2026-12-11.
- **Rolling upgrades are untested and unsupported.** Stop every 0.5.0 worker before starting 0.6.0 (see the upgrade notes above), and do not roll back to 0.5.x once 0.6.0 has run workflows: a 0.5.x worker cannot replay some histories 0.6.0 writes.
- **Python workflows cannot currently be built for `--runtime wazero`** (cleat#3881). `cleat build --target python --runtime wazero` needs `wasm-tools component decompose`, and no `wasm-tools` release tested has it (1.200.0 to 1.261.0), so the wazero developer tooling cannot replay or debug Python workflows. The default runtime, wasmtime, is unaffected. The build now exits 1 with a message that points at the default runtime, instead of reporting success with a wrong artifact (cleat#3880).
- **A history written before 0.6.0 by a guest that swallowed a child-await suspension, and compacted before you upgrade, is not refused at replay (cleat#4285).** A history that was not compacted is refused (see the upgrade notes). To find the affected workflows before upgrading, `scripts/find-histories-with-a-call-after-a-pending-await.sql` is PostgreSQL only, has no MySQL or SQL Server version, and must run as a role that bypasses row-level security.
- **A worker at its `--concurrency` limit does not take new work until its next `--poll` tick, so a saturated worker can run far below its capacity, and a signal's resume can wait up to one `--poll` (cleat#4311).** A worker with no free slot sleeps a whole `--poll` before it looks for work again, and neither a finished run nor a NOTIFY wakes it. The throughput cost holds with residency on (the default) and off: measured 2026-11-25 on PostgreSQL with one worker and a minimal workflow at `--concurrency 2` and `--poll 500ms`, 40 queued runs took 9.9 s to finish (4 runs a second). The resume delay was measured with residency off: at `--concurrency 1` and `--poll 500ms`, a signal's resume took 355–412 ms, against 55–125 ms when the worker had a free slot. With residency on, it applies to a signal wait the worker does not hold (at the defaults, one whose timeout is longer than about 10 s). Workflows whose runs take longer than one `--poll` are affected less; a shorter `--poll` reduces the wait (a median resume of 120 ms at `--poll 100ms`, measured 2026-11-21 with residency off).
- **Python: a standard-library module that a workflow first imports while it RUNS may be missing (cleat#4266).** `componentize-py` keeps only the standard-library modules that were imported when the component was built, so `import csv` (or `difflib`, `textwrap`, `pprint`, ...) inside a function raises `ModuleNotFoundError` when the workflow runs, not when it is built. Measured on `componentize-py` 0.25.1 (CPython 3.14.0 for wasi), of the 297 standard-library names, 130 import at run time with no help and 167 do not; 119 of those 167 work once imported at the top level of the workflow module, 42 are never available (`ssl`, `ctypes` and `mmap` among them), and 6 were not tried. **The SDK now carries the helpers for `datetime.strptime`, `time.strptime`, `Counter.most_common` and the `cp1252`, `shift_jis`, `iso-8859-15`, `utf-8-sig` and `idna` codecs, so those need no import of yours.** Other calls that import a helper on first use were not measured and are probably the same, `zoneinfo` has no time-zone data, `hashlib` has no `pbkdf2_hmac` or `scrypt`, and `asyncio` does not work in a workflow at all (its event loop needs a socket pair, and sockets are denied). **Import every standard-library module you use at the top level of the workflow module.** `cleat vet` (PY014, PY015) warns about the imports and calls it knows of, and `cleat build` refuses a `componentize-py` that is not 0.25.1, the version this was measured on (`--allow-unmeasured-componentize-py` overrides it). The counts were measured before the SDK carried those helpers and were not re-measured. See the Python SDK README.
- **The WASI surface is only partly governed by a policy (cleat#1381).** For Go and TypeScript workflows (core modules on wasmtime), a policy table decides each of the 46 WASI preview1 functions: 14 are deterministic, 2 are intercepted, and the other 30 trap. Python and C# workflows (components) are offered the whole WASI preview2 surface: the wall clock and random sources are replaced with durable ones, and file and network access fail because the worker grants no directories and no network. Configuration denies them; no policy decides it.

- **Residency is on by default (cleat#4162): a worker crash during a hold delays the wake.** The wake waits for the reaper's reclaim: in a run that sleeps 8 s between two effects, the second came 49 to 50 s after the first (three runs on PostgreSQL at the defaults, with a real kill), against about 9 s with residency off, and up to about 10 s more is possible (derived, not measured); exactly-once holds. The fast path is cleat#4275 (0.7.0). How many runs a worker holds, and for how long, is tuned in cleat#4187.
- **A workflow's monotonic clock is real elapsed time in every language, so a replay reads different values (cleat#4396).** A guest that reads `time.monotonic()` or `time.perf_counter()` in Python, `Stopwatch` or `Environment.TickCount64` in C#, or the monotonic clock in a Go guest (Go read from the engine code, not measured) gets the host's elapsed time, and anything computed from it (an elapsed time, a loop that runs until a deadline) differs between a run and its replay. Measured on `componentize-py` 0.25.1: two runs of one workflow id read 0.5029 and 0.5021 seconds for the same `time.sleep(0.5)`, and a deadline loop ran 41 and then 42 iterations. The clock cannot be pinned for Python and C# guests, because shadowing it would also replace pollable-returning functions the host cannot supply. Use `h.now()` and subtract two readings, and `h.sleep()` for a sleep. `cleat vet` warns for Python (PY016) and refuses `Stopwatch` and `TickCount` for C#. In Python, `time.sleep` also blocks the worker for its whole duration and the instance timeout does not interrupt it (cleat#4403). Not measured: Rust, Java and TypeScript guests.
- **A worker at a low `--concurrency` can stop claiming work while it is idle, for tens of seconds, with no log line (cleat#4498).** Above `--memory-soft-limit` (0.8 by default) the worker scales its claim limit down with memory pressure and rounds it, so at `--concurrency 1` a pressure over 0.5 sets the limit to 0 and nothing is claimed until the pressure falls; `cleat_concurrency_limit` then reads 0. On macOS, which has no cgroup and no `/proc/meminfo`, the pressure is read from the Go heap's own statistics: measured on a loaded Mac at `--concurrency 1`, 5 of 10 runs waited more than 8 s to start (the four that were timed took 17 to 74 s) with nothing running and nothing held, and with `--memory-soft-limit 1.0 --memory-hard-limit 1.0`, which turns the memory guard off, 8 of 8 ran without a stall. Under a Linux cgroup v2 limit the reading includes page cache, so a container that reads files does the same while its working set is well under the limit: in a 512 MiB container at `--concurrency 1` with the page cache held near 90%, 2 of 3 runs waited 55 and 73 s for their first claim (measured on development code whose memory reading and rounding are the same as 0.6.0's). At the default `--concurrency 10` the limit reaches 0 only near 95% pressure (read from the code). This is unchanged since 0.5.0.
- **An update sent to a run that is already suspended in a wait is not handled until the wait ends, and is rejected if the workflow returns right after the wait (cleat#4511).** A run suspended in `AwaitSignals` (`await_signals` in Python), in an await of a promise, or in an await of one child, all children or any child handles an update at once only if the update was already pending when the run reached the wait. An update that arrives later wakes the run, but the replay suspends again without handling it: the update's promise stays `pending` until the wait ends, and every other update of the same name sent meanwhile is refused with `409 update_already_pending`. If the workflow then reaches another wait, the update is handled there; if it returns instead, the update is rejected with "... with this update still pending, so it can never be handled" and its handler never runs. A wait of hours or days therefore holds every update for that long. A sleep is not affected. Measured on 0.6.0: with a real worker on PostgreSQL for `AwaitSignals` in Go and Python (the same reproduction also failed in Rust, TypeScript, C# and Java; each outcome after the wait was measured once: handled at a following wait after a timeout, and rejected on return after a timeout and after a signal), and in the engine against hand-built histories for the promise and child waits. A run waiting in `WaitForEvent` is affected too (cleat#4539; read from the code and measured in the engine on development code, not run end to end). **Workaround: wait in short slices**, for example `AwaitSignals(names, time.Second)` in a loop, so that each wait ends soon after an update arrives. Each slice wakes the run and writes to its history, so at one second that is about 86,400 wakes a day for each waiting run (derived, not measured).

## [0.5.0] - 2026-10-27

### UPGRADE NOTES — breaking

- **0.5.0 requires a fresh database. There is no upgrade path from 0.4.0, and a 0.5.0 worker
  refuses a 0.4.0 database rather than run on it.** cleat#3405, owner decision D18. 0.4.0 and
  0.5.0 record migrations under the same version numbers for different files, so before this
  release a 0.5.0 worker on a 0.4.0 database would have applied nothing and run against the
  wrong schema. `schema_migrations` now records each applied file's name and SHA-256 (cleat#3431).
  At `--migrate-only`, at a normal start and at `--migrate-on-start`, before it changes
  anything, `cleat-worker` compares what the database recorded with what the binary ships. It
  exits non-zero with an error containing `foreign migration chain`, which names up to five
  mismatched versions and counts the rest. Every database migrated before 0.5.0 is refused,
  including databases from earlier develop builds, because none carries the identity columns.
  A refused database is left exactly as it was found. **What to do:** provision a fresh
  database for 0.5.0, and run 0.4.0 and 0.5.0 side by side until 0.4.0 has drained. See
  `docs/operations/upgrading.md`. In-place upgrade is the first candidate for 0.6.0.

- **On PostgreSQL, `workflow_instances` is split: lease state lives in `workflow_leases` and
  the large payloads in `workflow_payloads`.** cleat#3245 (B1 to B5b). **MySQL and SQL Server
  are unchanged:** they keep the single `workflow_instances` table and have neither new table.
  On PostgreSQL, `workflow_instances` is now five columns: `id`, `tenant_id`,
  `parent_close_policy`, `event_count` and `history_swept_at`. The lease columns are written to
  `workflow_leases` alone, and the lease row's own UPDATE is the fence. The `workflow_defs`
  foreign key that guards against deleting a definition under a live run moved to
  `workflow_payloads`. The retired `admin.claim_workflows` function is gone; cross-tenant
  claiming has used per-tenant rotation since cleat#1926 (see `tiers.yaml`, cleat#3441).
  **What to check, on PostgreSQL only:** anything outside cleat that reads `workflow_instances`
  columns directly, such as dashboards, reports or ad hoc SQL, must read `workflow_leases` or
  `workflow_payloads` instead.

- **`plugin.Environment.Mux` is now `plugin.Dispatcher` (`ServeHTTP` only), not `ServeMux`
  (`*http.ServeMux`).** Closes cleat#2279 item 3. `env.Mux` let a plugin call
  `Handle`/`HandleFunc` on it directly from `Init`, registering a route on the host's real mux
  that bypassed the request-body-size limit every route registered through
  `HasRoutes.RegisterRoutes(Router)` gets (cleat#2232). No in-tree plugin did this — all 11 that
  stored `env.Mux` only used it afterward to serve an already-registered request, chiefly in
  their own tests (`p.mux.ServeHTTP(rec, req)`), which `Dispatcher` still supports; their own
  `mux` field's type changed from `*http.ServeMux` to `plugin.Dispatcher` in the same change, and
  a handful of tests that also used the field as a `plugin.Router` or passed it somewhere typed
  `*http.ServeMux` now assert it (`p.mux.(*http.ServeMux)`), which they can do safely because they
  construct it as one directly. An out-of-tree plugin that called `env.Mux.Handle(...)` itself
  will not compile until it registers through `RegisterRoutes` instead.

- **A Python workflow that raises now FAILS the run; it used to complete.** Closes cleat#3433
  (owner decision D28). The SDK's entry wrapper caught the exception and returned
  `{"error": "<message>"}` as an ordinary completed result, so `Execute` returned no error and
  the worker recorded a success: no retry, no dead-lettering, no failure alert, and a parent
  awaiting the run as a child saw a result. Every other SDK already failed the run. The
  `run-outcome` variant in `python-sdk/wit/cleat.wit` gained a `failed(string)` case, appended
  after `suspended`, and a raise now arrives as a failure carrying the exception's type and message
  (`ValueError: boom`; the type alone for an exception with no text, such as `KeyError()`).
  **What to check:** anything that read the `{"error": ...}` output of a Python workflow that
  raised must now read the run's failure instead, and a Python workflow that raises on purpose
  to "return an error" will now be retried or dead-lettered like any failed run. A workflow that
  *returns* a dictionary with an `error` key is unaffected: that is a result, and stays one.
  **Skew, measured:** the change is in both the SDK and the worker, and a Python component only
  gets the new behaviour when it is *rebuilt* with the new SDK. A component built with an older
  SDK keeps returning `{"error": ...}` as a completed result on any worker. A component built
  with the new SDK and run on a worker that predates this change still fails the run when it
  raises, but the failure is reported as `wasm trap: ... not a run-outcome variant` with no
  exception message; upgrade the worker before, or together with, rebuilding Python components.

- **A Python component built before 0.5.0 no longer runs: rebuild it with the 0.5.0 Python SDK.**
  Closes cleat#3425 (owner decision D29). `durable-await-promise` in `python-sdk/wit/cleat.wit`
  was `func(id, timeout-ms) -> string` and is now `-> result<await-outcome, call-failure>`,
  where `await-outcome` is `resolved(string) | rejected(string) | timed-out`. The old type had
  no place to say how a wait ended, so a Python guest could not tell the endings apart
  (measured on a real component before the change): a **rejected** promise arrived as its
  reason with `rejected=False`, as if it had resolved to it; a **genuine timeout** arrived as
  `""` with `timed_out=False`, identical to a promise resolved with an empty value; a **host
  error** (for example no promise store) arrived as its message, as the resolved value; and a
  **fresh suspend** let the guest run on, making its next durable call, before the run
  suspended. Now `await_promise` returns `PromiseResult(rejected=True)` with the reason,
  `PromiseResult(timed_out=True)`, raises `CleatCallError` for a host error, and unwinds on a
  stop. **A component built against the old signature is refused on its first
  `await_promise` call**, before the host runs the await, with an error that names
  `durable-await-promise` and says `Rebuild the workflow with the 0.5.0 Python SDK`; it does
  not fall back to the old behaviour. **What to check:** rebuild and redeploy every Python
  component that calls `await_promise`, and a Python workflow that treated `""` as "timed out"
  or "rejected" must now test `timed_out` / `rejected`. Python components that never call
  `await_promise` are unaffected. Components in other languages are unaffected: this is the
  Python component world's WIT only; the core-module ABI that the other SDKs use is unchanged.

### Added

- **`cleat-worker --enable-workflow-fetch` serves `cleat_fetch`.** Closes cleat#3377
  (IMPROVEMENT-PLAN.d 3.317, option 2). Off by default; while off, `cleat_fetch` fails with an
  error that names the flag instead of saying only that embedding is the way. On, the worker
  installs a `Fetcher` that goes through the same egress guard as `DurableCall("http", "fetch")`:
  the floor is always refused, `--egress-allowlist` narrows the deployment, and the requesting
  tenant's own list (`cleatctl egress-allow`) must permit the host, so the flag grants no
  destination by itself. A response larger than `--workflow-fetch-max-response-bytes` (default
  1 MiB) fails the call with an error naming the cap. The `Idempotency-Key` header that
  `http.fetch` sends is not sent, and `${secret:name}` references are not resolved. ABI.md 2.48 no longer calls `cleat_fetch` embedder-only.

- **`backendkit.Client` gains `UpdateWorkflow`, `CancelWorkflow`, `StreamWorkflow` and an API key.**
  Closes cleat#3368. Each wraps a route the worker already served:
  `POST /api/workflows/{id}/update/{name}` (returns the update's promise id; a second update of
  the same name in flight is the new sentinel `ErrUpdateAlreadyPending`),
  `POST /api/workflows/{id}/cancel` (`CancelOptions{Reason, Preemptive}`; returns the worker's
  `cancellation_requested` / `cancelled`), and `GET /api/workflows/{id}/stream` (server-sent events
  to a callback, resumable with `StreamOptions.LastEventID`, and not cut off by `HTTPClient`'s
  30 s request timeout). `Client.APIKey` / `New(url, WithAPIKey(key))` sends
  `Authorization: Bearer <key>` on every request -- typed methods, `PluginRoute`, `Health` and the
  stream. `New` takes variadic options, so existing calls compile unchanged. The four examples that
  each carried a private `authTransport` (`order-lifecycle`, `ai-agent-platform`,
  `integration-hub`, `b2b-saas-control-plane`) use the option instead. The DBOS-pair counts move
  with them: order-lifecycle 731 → 723 and b2b-saas-control-plane 641 → 631
  (`scripts/dbos-pair-loc.sh`), recorded as "Corrected" entries in each pair's README.

### Fixed

- **History compaction could lose events.** Closes cleat#3409 and cleat#3395. `CompactHistory`
  deleted the old events, then took its generation fence, and committed whether or not the fence
  held. If a reclaim moved the generation in between, the steps below `keepStep` were gone and no
  snapshot covered them. Measured on all three dialects. It now takes the fence first, and a lost
  fence rolls back and returns an error.

- **A Python `run_detached` started nothing, and `defer_phase` never reached the host.** Closes
  cleat#3428. On the component path both imports linked to a do-nothing fallback. Neither raised,
  so `run_detached` completed without starting a workflow. Both now reach their host functions.

- **A Python `poll_child` or `await_any_child` trapped on the component path.** Closes cleat#3390.
  Both imports linked to the same fallback, and the guest trapped on a type mismatch. Both now
  reach their host functions. `poll_child` also raised `TypeError` for every finished child: the
  SDK mis-decoded the host's answer. That is fixed in the same change.

- **A suspending `AwaitPromise` looked like a timeout.** Closes cleat#3383. A guest took its timeout
  branch, so a side effect there ran before the run suspended. The engine now returns the stop, and
  every SDK checks for it.

- **`dagrun.TopologicalSort` ordered each level in Go map order.** Closes cleat#3393. The order
  differed between a run and its replay, so a workflow that started one child per task in level
  order could have replay pair recorded child runs with the wrong tasks. dagrun's own executor
  was unaffected. Each level is now ordered by priority, then name.

- **A component (Python) guest could make the host call a service, promise, signal, lock or
  workflow with a name the core-module path refuses.** Closes cleat#3436. The core-module host
  functions run `validServiceName` (`[a-zA-Z0-9._-]+`, non-empty) on those names before any
  handler sees them; the component dispatchers read the same strings with `readStrArg` and
  passed them on, so `""` and `"bad name!"` reached the service caller, the promise store and
  the signal store while the SDK returned normally. The dispatchers now refuse as the core path
  does, in the shape each import's WIT type allows: `result<_, call-failure>` imports return
  `err(failed)` classified invalid-request (the SDK raises `CleatCallPermanentError`), `u64`/`s64`
  imports return `errBadParam`, and a bare `-> string` (or no result) cannot carry a failure and
  traps the guest, except in a defer segment, where it answers `""` so the cleanup still runs.
  Nothing is recorded in the history for a refused call. A guard compares, for every import,
  how many names the core host function and its dispatcher validate. 27 of 27 differ on the
  previous tree, none do now.

- **A Python guest could not tell how a wait on a promise ended.** Closes cleat#3425. See the
  upgrade note above for the behaviour change and what a pre-0.5.0 component now does. The
  wait's four non-resolved endings (a rejection, a timeout, a host error, a stop) were all
  flattened into one string by the component dispatcher, which read only the packed word's
  length field. They are now the cases of the WIT type, and the stop-correspondence guard's
  open-finding exemption for `AwaitPromise` is deleted: it is a `call-failure.suspended` like
  every other result-returning function. Each ending is driven through a real componentized
  guest, and each of six mutations (rejection treated as an error, the stop test removed, the
  timed-out flag ignored, the old-component refusal removed, and two in the Python SDK) fails
  exactly its own test.

- **A Python workflow that raised reported success.** Closes cleat#3433. See the upgrade note
  above for the behaviour change and the skew between SDK and worker. The `{"error": ...}`
  result was the entry wrapper catching the exception to keep it from crossing the ABI as a
  trap, which is still why it catches; it now reports what it caught as the `failed` case of
  `run-outcome` instead of as a completed result. The host marks it as a failure the guest
  reported, so it is not labelled a wasm trap. Not a shape check on the result: a workflow may
  legitimately return `{"error": ...}`, and a host that sniffed for it could not tell that
  from a raise. A raising guest and an error-shaped return are both tested against a real
  componentized guest.
- **A parent whose `AwaitAnyChild` waited across two or more wakes re-ran everything after the await on every later wake, so a `StartChild` after it started a new child each time.** Closes cleat#3391. `Selector.Select` over children only is the same call and had the same effect. The first wake that found the child still running recorded an empty suspend, and each later wake recorded another one at the next step. When the child finished, its result was written against that second row, and the event upsert only reopens `await_child`, `await_promise` and `await_all_children` rows, so the result was dropped and every following wake found the child done again and carried on fresh. A wake that replays the call's suspend and finds the child still running now records nothing, so the result lands at the next step as an ordinary insert; and a replay skips every directly following empty `await_any_child` record of the same call (the same set of child run IDs, in any order, since `dagrun` lists them from a map) before looking for the result, which also reads histories written before the fix. A call that arrives after its segment has already suspended no longer records a second, different empty suspend beside the first, and a replay never carries one call across another call's records. A run already stuck by the bug (an empty record at the step its `StartChild` was later recorded) is not repaired. The regression test drives four wakes of a running child and five of a finished one against a real `event_history`, and the follow-up operation ran five times in five wakes before the fix.
- **A Go workflow's `AwaitAllChildren` did not unwind when a child was still running.** Closes cleat#3385. The engine answers a fan-in with a suspend sentinel (`1<<62`) while any child is unfinished, which is the normal case, and the generated guest adapter for `AwaitAllChildren` never tested it: it read the sentinel as a result length of `1<<30` and parsed that much memory, where `AwaitChild` and `AwaitAnyChild` panic with `cleat.ErrSuspend`. The adapter now tests the same bit. The engine reported such a run as suspended either way, because a suspension wins over the trap that accompanied it, so the `AwaitAllChildren` row in the host-call harness stayed green throughout and could not have caught it; the new test reads the guest's own `recover()` instead. This fixes the Go guest adapter only; the other SDKs' decoders are not changed here.
- **An AssemblyScript or Java workflow's `awaitAllChildren` did not honour the suspend sentinel while a child was still running.** cleat#3430, the AssemblyScript and Java halves (the Python half is cleat#3429). Neither wrapper tested the sentinel (`1<<62`) that the engine returns for an unfinished fan-in, as their `awaitChild` and `awaitAnyChild` do. Measured with a guest that records a side effect after each await: in AssemblyScript the sentinel was parsed as a length, the decode failed, and the guest died on the await; in Java the workflow was handed an `Ok` whose value was the whole 64 KiB output buffer, and ran on with it. Both now treat the sentinel like the other two awaits (AssemblyScript marks the workflow suspended and returns `null`; Java returns an `Err` saying the workflow must suspend). The engine reports a suspension whichever of the three happened, so the host-call harness rows stayed green throughout; the new tests read the guest's own record after the await, with `AwaitChild` and `AwaitAnyChild` as controls.
- **The Python SDK's `fetch()` read an HTTP reply with no status as `200`.** Closes cleat#3413.
  `HostCalls.fetch` and `CleatTestHarness.fetch` both returned `data.get("status", 200)`, so a
  reply that was malformed, or used the old `status_code` key, looked like a success the host never
  reported. They now read `status`, then `status_code`, and report `0` when neither is a number,
  matching the Go and Java decoders for a well-formed reply (for a malformed one, such as `{"status":"200"}`, Go returns an unmarshal error where Python reports `0`). A guest that compared the status to `200` could not tell the
  difference before; one that wrote `status >= 400` still cannot distinguish `0` from success, so
  check for `200 <= status < 300` rather than for failure. The worker always sends `status`, so on
  a stock worker this changes nothing; it matters for an embedder's own fetcher.

- **The Go SDK's `DurableFetch` (and so `FetchGet`, `DurableFetchJSON`, `FetchGetJSON`) returned
  status 0 for every response on a real worker, and so did the Java SDK's `cleatFetch`.** Closes
  cleat#3408. Both decoded `{"status_code":N}`; the worker's `http.fetch` and the embedded runner
  answer `{"status":N,"headers":{...},"body":"..."}`, which the Rust, Python and AssemblyScript SDKs
  already read. The Go SDK's own tests stubbed the host with the key it read, so nothing noticed.
  Both now read `status` and still accept `status_code` when `status` is absent, for an embedder's
  `Fetcher` that chose the old key. A new test runs a real Go guest's `DurableFetch` through the
  real worker handler. Four documents (the order-lifecycle playbook, the fullstack template README
  and `main.go`, `examples/order-lifecycle`) also said `DurableCall("http","fetch")` was
  embedder-only and could not run on a stock worker; it can, for hosts the tenant's egress
  allowlist permits.

- **`Selector.Select` races a pending child against its timers and signals.** Closes cleat#3369.
  The children were checked with `AwaitChild`, which suspends on a running child, so a workflow
  that added a child, a timer and a signal woke only when the child finished: the timer and the
  signal could never win, which is the race `Selector` exists for. Children are now checked
  with `PollChild` (answered as of the durable clock, so replay sees what the first run saw);
  while a child is pending beside a timer or a signal, the wait is bounded by a child poll that
  starts at 1 s and doubles to 30 s, so a completed child is seen within that and a long race
  records a bounded number of durable waits. With only children added, `Select` uses
  `AwaitAnyChild` and polls nothing. A child that failed now resolves its future: `Select`
  returns its runID with `Err()` set (it never won before). The type and `AddChildWorkflow`
  docs, which said child futures were unsupported and made `Select` return an error, now say
  what it does. `Selector.Select`'s import list gains `cleat_poll_child` and
  `cleat_await_any_child` and drops `cleat_await_child`, so a workflow using it must be rebuilt.
  **`PollChild` answers a FAILED child as of the durable clock too:** only "completed" was gated
  on the child's `completed_at` (#847), so a child that failed after a parent's recorded wait
  read "failed" when the poll before that wait was replayed, and the parent branched off its own
  history. A store read that errors is now a host error rather than a "failed" status, so a
  database blip no longer reads as the child failing.

- **A plugin route whose pattern overlapped one of the host's four always-anonymous routes
  (`POST /ingest/{source_id}`, the two `/oauth/{provider}/...` routes, `POST /slack/interactive`),
  but was not textually identical to it, was never recognized as auth-exempt, so
  `plugin.MaxBodyFromConfig` on it was never refused.** Closes cleat#2279 item 1.
  `isPluginAuthExemptPattern` (`cmd/cleat-worker/plugin_exempt_routes.go`) compared the registering
  pattern against the hand-maintained exempt list by exact string equality; a differently-named
  wildcard (`POST /ingest/{sid}`), a method-less pattern (`/ingest/{source_id}`, which matches
  `POST` along with everything else), a subtree pattern (`POST /ingest/{source_id}/`) or a
  host-qualified one (`POST example.com/ingest/{source_id}`) all serve the same anonymously-
  reachable traffic but were missed. It now decides by overlap — could any single request match
  both patterns, each considered alone — deliberately erring toward over-flagging (forcing
  `plugin.MaxBody` instead of `MaxBodyFromConfig` on a route that is not actually exempt once
  every other route is registered too, which costs nothing) rather than under-flagging. The
  registration-time panic this triggers also now names which plugin's `RegisterRoutes` call
  triggered it, not only the pattern.
- **A plugin route's own tighter `plugin.MaxBody(n, h)` cap, when it was what actually bound
  (`n` under `--plugin-max-body-size`), produced a 413 that named `--plugin-max-body-size` anyway
  — a byte count that would not match the flag's own configured value.** Closes cleat#2279's nit.
  The 413 now names the flag only when the flag is what bound, and this route's own declared
  limit otherwise.

### Changed

- **Go toolchain bumped to go1.27.3.** Closes cleat#3375. `govulncheck` reported one new reachable
  finding on every head, `GO-2026-6809` (`crypto/x509`, fixed in go1.27.3), reached from
  `engine.wasmtimeBackend.Execute` and `dagrun.LoadFromJSON`; it turned the required
  `Vulnerability Check` red on every open PR (first seen on #3373, against a base tree whose last
  green run predated the advisory). Same shape as cleat#3251: the `toolchain` line in all 8 `go.mod`
  files plus `go.work`, and the two `golang:` image pins (tag and digest together, as Lint requires).
  No `go` directive moved, so `scripts/check-test-only-code.sh`'s go1.27.1 staticcheck override is
  unchanged and its note says why.

- **`workflow_instances`' two heartbeat indexes (`idx_instances_heartbeat`, `idx_instances_stale`)
  no longer index `heartbeat_at`, and the table's `fillfactor` is now 70.** PostgreSQL only.
  Closes cleat#3272 and cleat#3274 (cleat#3245 Phase 2, one combined PR per owner decision).
  Measured before being built: landing either change alone produced **zero** observable
  HOT-update or WAL benefit; only together did they, on a synthetic population (~44% HOT ratio
  and ~37% WAL reduction on a fresh batch of heartbeats). `idx_instances_heartbeat`'s
  `heartbeat_at` column was confirmed unused by its only consumer (`HeartbeatBatchFenced`'s
  SELECT) and dropping it cost nothing. `idx_instances_stale`'s was genuinely load-bearing for
  the reaper's stale-heartbeat sweep (`ReapStaleInstances`/`ListStaleHolders`); dropping it too
  trades a bounded, periodic cost that scales with the concurrently-running population (tens of
  milliseconds, measured up to 100,000 concurrently-running workflows) for the continuous
  per-heartbeat win. `fillfactor` is not retroactive: an already-packed table sees no HOT
  improvement until ordinary churn rewrites its pages, or an operator runs `VACUUM FULL`
  during a maintenance window. MySQL and SQL Server are untouched (Phase 1's H5 finding was
  inconclusive, and the owner scoped Phase 2 to PostgreSQL).

- **Go toolchain bumped to go1.27.2; `golang.org/x/net` bumped to v0.60.0.** Closes cleat#3251.
  `govulncheck` reported 12 real, reachable findings against this repo's code on every head whose
  code reaches them: 7 stdlib (`net/http`, `html/template`, `crypto/tls`, `mime/multipart`,
  `net/textproto`), fixed in go1.27.2, and 5 in `golang.org/x/net` (including an HTTP/2 HPACK
  encoder race, `GO-2026-6617`), fixed in `x/net@v0.60.0`. Bumped the `toolchain` line in all 8
  `go.mod` files plus `go.work`, `golang.org/x/net` in the 5 modules that declare it directly (the
  other 3 picked up the same bump transitively via `go mod tidy`, through `go.sum` entries that
  carry no reachable code), and the two `FROM golang:` Dockerfile pins to match. No CI workflow
  edits: every `setup-go` step already reads `go-version-file`, so the version follows `go.mod`
  automatically. Verified: `go build`/`go vet`/`go test -run='^$'` clean across all 8 modules,
  `golangci-lint run ./...` 0 issues, `govulncheck ./...` reports 0 vulnerabilities your code calls
  in every module (one pre-existing, unrelated, unfixable finding remains --
  `golang.org/x/crypto/openpgp`'s `GO-2026-5932`, `Fixed in: N/A`, not reachable from this repo's
  code and not part of this issue's scope), and the three toolchain-consistency guards
  (`check-go-toolchain-pins.py`, `check-go-work-floor.sh`, `check-onboarding-go-version.sh`) all
  pass.

- **`cleatctl reseal-payloads` now re-seals the six tables cleat#2312 added encryption to, not
  just `event_history`.** Closes cleat#3241. A key rotation could move `event_history`'s own
  encrypted columns off a retired key, but rows already written to `workflow_instances`,
  `workflow_signals`, `workflow_promises`, `workflow_update_requests`, `workflow_schedules` and
  `idempotency_keys` stayed readable (the previous-key path still opens them) without ever being
  rewritten onto the current key -- so a rotation meant to retire a key fleet-wide could not
  complete for those tables. Generalized over each table's own primary key (a single bigint, a
  single text column, two-column text pairs, a uuid+text pair that doubles as the tenant column,
  and a bytea+uuid pair) by casting every key column to `::text` for both the read and the write,
  since `resealValue`'s existing form-detection logic is already shape-driven rather than
  type-driven and needed no changes. Reported as its own section per table in the command's
  output, folded into the same combined exit-status rule as `event_history`. Verified with new
  live-Postgres tests covering all six tables' legacy-ciphertext conversion, idempotency and
  `--dry-run` behavior, plus a falsification (disabling the write step reproduces the exact
  unconverted symptom on every table).
- **`--encrypt-sensitive-payloads` now covers the columns it was documented, and believed, to
  cover.** Closes cleat#2312. Measured by cleat-review during review of #2308: the flag's docs
  said "workflow input, output and error [are] encrypted at rest", but only 11 `event_history`
  columns were actually sealed. Per the owner's ruling on the issue ("3A"), this adds real
  per-tenant AES-256-GCM encryption, on every write and read path, for
  `workflow_instances` (`input`, `result`, `error_msg`, `error_code`, `error_op`,
  `cancellation_reason`, `query_state`), `workflow_signals.payload`,
  `workflow_promises.result`/`.error_msg`, `workflow_update_requests.payload`/`.result`/
  `.error_msg`, `workflow_schedules.input`, and `idempotency_keys.error_msg`.
  Found and fixed along the way: several read sites used PostgreSQL's `#>>'{}'` text-extraction
  operator, which strips a JSON string's surrounding quotes at the SQL level — decrypting that
  value with the jsonb-wire-format decoder silently judged it "never sealed" and returned
  ciphertext as the decrypted value, with no error. `GetQueryState`'s `query_state ->> $2` SQL
  lookup cannot index into an encrypted JSON-string-scalar column either, so it now routes
  through `ListQueryState` and decrypts first. `ListWorkflows`'s `InputContains`/`ErrorContains`
  filters are refused outright under encryption (`ErrSearchUnavailableUnderEncryption`) rather
  than silently searching ciphertext and reporting a false "no results". `cleatctl
  reseal-payloads` still rewrites only `event_history`; extending it to the six tables above is
  tracked as a follow-up, cleat#3241.
- **A Python workflow with more than one `@cleat_entry` function could not run at all.**
  Closes cleat#2937. A Python guest compiles to a single Component Model export literally named
  `run` (`python-sdk/wit/cleat.wit`), whatever its workflow's own logical entry-point names are —
  unlike a core-module guest (Go, Rust, Java, AssemblyScript), which exports a function named
  after the entry point itself. `ExecuteComponentCGo` was looking up the *logical* name as a
  component export, so any start failed with `component export "PlaceOrder" not found` against a
  component that exports `run` and nothing else by that name. It now always calls the `run`
  export and carries the logical name into the input JSON as `__cleat_entry__` instead, which is
  the key `entry.py`'s own dispatcher already reads to pick a wrapper when a module registers
  more than one — that half of the mechanism was already correct and simply never fed.
- **`plugin.Rebind` is deprecated.** (cleat#2270, finishing cleat#2259's split.) `plugin.RebindArgs`
  now translates SQL Server itself rather than delegating to `Rebind`, so every dialect is
  translated in exactly one place. The ~190 call sites across `plugins/**` that paired a redundant
  `plugin.Rebind(query, dialect)` wrapper with a `plugin.PluginDB`/`plugin.PluginTx` method
  (`p.db.Exec`/`Query`/`QueryRow`) — safe but doing nothing, since the adapter already calls
  `RebindArgs` internally — have been removed. `Rebind` itself is kept as a shim for an
  out-of-tree plugin or a caller holding a raw driver handle; prefer `RebindArgs` directly, or
  `plugins/plugintest.ExecRebound`/`QueryRebound`/`QueryRowRebound` in a test.

### Known issues

- **Cross-tenant claiming is supported only on PostgreSQL and SQL Server (tier 2).** On MySQL,
  and on a sharded worker, the worker cannot list tenants. It falls back to claiming for its own
  tenant and logs that it cannot rotate. The MySQL case is measured by the end-to-end test in
  cleat#3446; the sharded case is read from the code. See `tiers.yaml`.
- **A 0.5.0 Python component cannot run on an older worker.** Two changes are in both the SDK and
  the worker: the `failed` run outcome (cleat#3433, D28) and the result-typed
  `durable-await-promise` (cleat#3425, D29). Upgrade the worker before, or together with, rebuilding
  Python components.
- **The upgrade-refusal check (cleat#3386) runs on PostgreSQL only.** The refusal is unit-tested on
  all three dialects (cleat#3431); the end-to-end job seeds and refuses on PostgreSQL.
- **The Go module `github.com/cleat-team/cleat@v0.5.0` is the first v0.5.0 tag's tree.** The tag was
  re-pointed after its first release run failed on a stale dashboard bundle (cleat#3467, cleat#3471).
  By then proxy.golang.org had cached v0.5.0 from commit `fe052198`, and sum.golang.org had recorded
  its checksum. Both records are permanent. Through the default proxy, the module resolves to that
  tree. It differs from the re-pointed tag `8f9a59b4` only in `cmd/cleat-worker/web/dist/`, a
  dashboard bundle built from the same source by an older toolchain. With `GOPROXY=direct` and the
  checksum database on, `go` stops with "verifying module: checksum mismatch … SECURITY ERROR".
  Fetch v0.5.0 through the proxy. The two hashes are expected: the proxy's tree is
  `h1:d14Li81arnskubHoHeQa4QxoS91dOR+3mSBHKyccLkw=`, and the re-pointed tag's tree is
  `h1:+CPzCpD2346iAGAmzIHcJZeadwPKdR5deZ0jp6mTW2Q=`. If a `go.sum` holds the second (for example,
  written on a machine that fetched directly), a proxy user fails the same way. Replace that line
  with the first. Any other hash is not this issue. The binaries, image, Homebrew formula and Helm
  chart are built from `8f9a59b4`. The `cleat/v0.5.0` module is tagged only after this re-point,
  so it is not affected.

## [0.4.0] - 2026-10-06

### UPGRADE NOTES — breaking

- **A typed plugin registration (`plugin.RegisterTyped`) now rejects a request carrying a field
  its `Req` struct does not declare, instead of silently dropping it.** Closes cleat#2660: a
  `cleat/pluginclients` caller compiled against a newer SDK can send a `Req` field the deployed
  plugin's older version does not have. Before this, `RegisterTyped` decoded with plain
  `json.Unmarshal`, which silently drops an unrecognised field — the call still returned success,
  and the caller had no way to tell their extra field was ignored. It now decodes with
  `json.NewDecoder(...).DisallowUnknownFields()`, so the call fails loudly at the boundary
  instead. **Plugin-side only** — the typed *client*'s own decode (`PluginCallTyped`,
  `cleat/plugin.go`) is deliberately left lenient, per the owner's decision on cleat#2597 (see
  "Plugin Clients" in [`docs/reference/sdk-api.md`](docs/reference/sdk-api.md)), because applying
  this same strictness there would turn every additive `Resp` field into a rollout hazard for no
  compatibility benefit. **Consequence for rollout order:** a `Req` field addition is no longer
  unconditionally safe regardless of deploy order — the plugin must be upgraded to declare a new
  field before any client starts sending it, or that client's calls now fail instead of the field
  being silently dropped. Only `plugins/email` and `plugins/webhookingest` use `RegisterTyped`
  today.

- **`webhookingest.await_webhook` now requires `source_id`; an empty one errors instead of
  matching any source.** Before this, an empty `source_id` polled across every source for the
  tenant — a real, working filter. cleat#2649 moved `await_webhook` onto the same correlated
  claim/register mechanism `event-triggers.await_event` uses (`eventtriggers.ClaimOrRegisterAwaiter`),
  where every source's events are keyed by `key1 = <that source's own id>` so that two sources
  can never wake each other's awaiters (`key1` is an equality match, not a wildcard — there is no
  dialect-portable way to express "any source" against it without reopening the exact
  cross-source collision the key exists to prevent). An empty `source_id` now returns
  `webhook-ingest: source_id is required for correlated await` immediately, rather than silently
  registering an awaiter that can never match (a permanent hang) or matching every tenant source
  indiscriminately. cleat-review checked every tracked caller (the SDK plugin-harness workflows in
  all five guest languages, `examples/order-lifecycle`, every webhookingest test and doc) on
  2026-09-29 and found none relies on the any-source form. **Replay note:** a workflow already
  mid-`await_webhook` with an empty `source_id` under the old code replays into this new error
  once the worker upgrades — acceptable, since the feature is unreleased at production scale, but
  worth knowing if you have a long-running workflow using it today.

- **A `webhook_sources` row with `signal_workflow_id` configured no longer signals inline at
  ingest.** cleat#2649 removed `handleIngestWebhook`'s legacy push (the same PR that adds
  `await_webhook`'s correlated claim, to avoid leaving two delivery mechanisms for the same event
  coexisting at ingest time — see the design doc's §13 phasing). `background.go`'s existing retry
  sweep (`processBatch`, a ~30s tick) is the only delivery left for this static, non-correlated
  binding, so a bound workflow now hears about a webhook on that cadence instead of immediately,
  and the payload shape it receives from the retry path is the raw `webhook_events.payload` column
  rather than the inline push's wrapped `{"source_id":...,"payload":...}` envelope. Whether this
  static-binding feature is kept at all, and what `webhook_events.processed` should mean now that
  `await_webhook` no longer reads it, is tracked separately in cleat#2689 — resolved below, retired
  entirely.

- **`signal_workflow_id`/`signal_name` are retired: the `webhook_sources` columns, the
  `create_source`/API fields, and `background.go`'s retry/dead-letter sweep
  (`processBatch`/`retryEvent`/`markRetryFailed`) are all removed.** cleat#2689, closing the
  question the previous entry left open. The static, non-correlated 1:1 binding these implemented
  cannot serve more than one concurrent workflow waiting on a shared source — exactly the
  limitation cleat#2625/cleat#2649 built correlated `await_webhook` into existence to remove — so
  once every source gets a correlated, per-order wait for free (cleat#2697), the binding had no
  remaining case it served. `signal_workflow_id`/`signal_name` sent in a `POST /ingest/sources`
  body are now **rejected with 400** naming cleat#2689, rather than silently ignored — a caller
  configuring a binding that no longer does anything gets told so, instead of getting a 201 and a
  source that quietly never signals. `webhook_events.retry_count`/`last_retry_at` are dropped with
  them (written only by the deleted sweep); `status`/`error_msg`/`processed` survive unchanged,
  still written by `handleDeleteSource`'s cancellation.

  **Migration note, and an upgrade step if you are running 0.3.0, 0.3.1 or 0.3.2:** Version 10
  (`plugins/webhookingest/migrations.go`) drops the four columns outright, with no backfill —
  but unlike the previous entry's "0.3.0 requires a fresh database" (which is true of the
  0.2.0→0.3.0 transition specifically, since the columns didn't exist before then), 0.3.0/0.3.1/
  0.3.2 all shipped `signal_workflow_id` with a working push-to-signal path. **Before upgrading**,
  run this against your database and, for every row it returns, migrate that workflow onto
  correlated `await_webhook` (cleat#2625/cleat#2649) first:
  ```sql
  SELECT id, tenant_id, signal_workflow_id, signal_name
  FROM webhook_sources
  WHERE signal_workflow_id IS NOT NULL AND deleted_at IS NULL;
  ```
  Skipping this step does not fail the upgrade, but it cannot be undone afterwards: bound sources
  stop receiving signals with no error or warning, and because v10 drops the column, the SELECT
  above no longer works — run it first.

- **`await_webhook`'s `Keys` and a source's own `correlation_key_field` must now agree on whether
  a second correlation key exists at all, or the call errors instead of hanging forever.**
  cleat-review's finding on cleat#2697: `Keys` (cleat#2649) and `correlation_key_field` are strict
  equality on both sides (`""` is a sentinel, not a wildcard), so a mismatch between them was
  silent in *both* directions before this — `{"found": false}` forever, indistinguishable from "no
  webhook has arrived yet". Two ways to hit it: (1) calling `await_webhook` with `Keys` set against
  a source that has no `correlation_key_field` configured — every published event's key2 is `""`
  while the await's is the passed key, and they never meet; (2) setting `correlation_key_field` on
  an **existing** source that already has callers doing key-less `await_webhook` calls — those
  calls now register key2 `""` against events whose key2 is the extracted value, and silently stop
  matching. `await_webhook` now reads the source row and errors immediately
  (`webhook-ingest: Keys were passed but source ... has no correlation_key_field configured ...` /
  `webhook-ingest: source ... has correlation_key_field ... configured, but no Keys were passed
  ...`) instead of registering an awaiter that can never match. **Consequence:** adding
  `correlation_key_field` to a source that already has key-less `await_webhook` callers is now a
  breaking change for those callers, surfaced immediately rather than as a silent hang — update
  every caller of that source to pass `Keys` in the same change that adds the field.

- **`POST /api/workflows/{name}/start` now validates `input` against the definition's stored
  entry-point schema by default, and a mismatch is a 400 where it previously started the run.**
  cleat#1981, part 2 of cleat#1980's typed invocation: cleat#1980 computed a JSON Schema per entry
  point at `cleat build` time and stored it on `workflow_defs.entry_point_schemas`, but nothing
  validated against it until now. The 400 body names the failing field and the schema rule
  (`required`/`type`), and no run is created for a rejected request.
  - **A `null` value for a scalar, struct or fixed-array parameter is now a 400, where the Go
    binding previously bound the zero value.** Owner decision on cleat#2927: `encoding/json`
    treats `null` as a no-op for these kinds (the field keeps its zero value, no error), which is
    the same "null looks like zero" ambiguity cleat#1065 named for absent parameters — the
    validator now closes it for present-but-null ones too, deliberately **stricter than the
    binding** rather than matching it. A live caller that was sending `null` to mean "use the zero
    value" for one of these kinds now gets a 400 instead of silent success.
  - `null` remains accepted for a pointer, slice or map parameter (`*T`, `[]T`, `map[K]V`) —
    `encoding/json` resets these to `nil` on `null`, which is a real, distinct value these types
    can hold, not merely the absence of one.
  - **Definitions with no stored schema are unaffected and start untyped, as before** — this
    includes Rust, Java and AssemblyScript (no entry-point schema emitter exists for these yet),
    any Python build from before cleat#2914, and any Go build from before cleat#1980.
  - **Escape hatch:** `cleatctl deploy workflow <name> <wasm-file> --no-validate-input` disables
    validation for that one deployed version, even if it carries a schema. Per-definition only, set
    at deploy time — there is no per-request override, so a caller cannot switch validation off for
    its own requests.

- **Python entry points now compute and validate against a JSON Schema too, from `@cleat_entry`'s
  own type hints — two owner-ruled breaking changes, both stricter than the unmodified SDK.**
  cleat#2914, the Python half of cleat#1980's typed invocation. `cleat build --target python` now
  also writes a `<wasm>.schema.json` sidecar (via the new `cleat_sdk.jsonschema_emitter`), so a
  Python workflow rebuilt and redeployed after this starts validating its input the same as a Go
  one — the "unaffected" bullet above now covers Python builds from before this change only, not
  Python in general. (cleat#2936 — a pre-existing bug independent of this change, where
  `wasm.ReadMetadata` and `stamp_metadata.py` both rejected every Component Model binary outright,
  so the `entry_points` stamp this relies on never survived on a real `componentize-py` build — is
  now fixed; see that issue.)
  - **Every Python parameter is nullable, not only the pointer/slice/map subset Go's binding
    makes nullable.** `cleat_sdk.entry._from_dict`'s very first check is `if value is None: return
    None`, unconditionally, for every declared type — so a plain required `str` or `int`
    parameter sent JSON `null` is accepted (bound to Python `None`), unlike the equivalent Go
    parameter, which the bullet above makes a 400.
  - **Owner decision, 2026-10-01: a nested dataclass field's absence IS now enforced by the
    schema, as a pre-start 400** — e.g. a declared `address: Address` where `Address` has a
    required `city` field, and the caller's `address` object omits `city`, now gets
    `{"error": "...", "field": "address.city", "rule": "required"}` with no run created. Before
    this, the same payload got a 201: the resulting `TypeError` is raised *inside*
    `export_wrapper`'s own exception boundary and reported as a completed run's
    `{"error": "Address.__init__() missing 1 required positional argument: 'city'"}` — a run that
    did exist, just failed immediately. A top-level parameter's absence was already enforced this
    way since cleat#1690; this extends the same rule to every nesting level.
  - **Owner decision, 2026-10-01: leaf and container parameter VALUES are validated by declared
    type, and a mismatch is a 400 — broader than the null-only ruling two bullets up, and a
    documented departure from what the unmodified SDK does.** Measured directly against
    `_from_dict`: a `user_id: str` parameter sent the JSON number `42` was bound as the Python int
    `42` unchanged (no coercion, no error); a `cart: list[int]` parameter sent the JSON string
    `"notalist"` was bound as that raw string unchanged; a dataclass-typed parameter sent a
    non-object value was passed through un-coerced the same way. All three are now a 400
    (`"rule": "type"`) instead. "The schema must describe what the binding does, not what might be
    nicer" (cleat#2914's own text) would have argued for the opposite — leaving these
    unconstrained — but the owner ruled to ship strict, for the same reason as the null case: close
    a permissiveness gap in the SDK rather than encode it permanently into the schema.

- **The Go-only `cleat/ai/agent` library is deleted, and so are `cleat/ai/llm` and
  `cleat/ai/pgvector`.** None of the three had an importer outside `cleat/ai` (verified with
  `git grep -ln '"[^"]*/ai/\(agent\|llm\|pgvector\)"'`, which matched only `ai/agent` importing
  `ai/llm`). **Use `run_agent` instead** — an agent is now a workflow, reached from every SDK by
  starting it as a child; see "Agent Workflows" in
  [`docs/reference/sdk-api.md`](docs/reference/sdk-api.md). An external caller of
  `agent.Run(ctx, client, cfg, msg, executeTool)` has no drop-in replacement: the tool executor
  that took a callback becomes a declarative tool list, which is the point — a callback cannot
  survive a crash and be resumed, and a durable step can. Sanctioned by the owner's 2026-09-22
  ruling that breaking changes are acceptable here. (cleat#1983)

### Added

- **Agents are usable from every SDK, because the loop is a workflow rather than a library.**
  `cleat/agentworkflow` implements it once, and each SDK's surface is a single `run_agent`-style
  call that starts it as a child and awaits it — `agentworkflow.RunAsChild` in Go and
  `cleat_sdk.agent.run_agent` in Python; Rust, Java and AssemblyScript are cleat#2978
  rather than an unasserted gap. **Each LLM turn and each tool call is a durable step**, so an
  agent survives a crash mid-conversation and resumes without asking the model again for turns it
  already completed and without repeating a tool call whose effect already happened. Tools come in
  the three kinds a workflow can reach — `service` (`DurableCall`), `plugin` (`PluginCall`) and
  `workflow` (a child, awaited) — without the model being told which. The two agent templates'
  hand-written loops, one per language and neither tested, are deleted. (cleat#1983)

- **`cleat/pluginclients` is new public SDK surface**: generated, typed callers for the bundled
  `webhookingest` and `email` plugins (`cleat/pluginclients/webhookingest`, `cleat/pluginclients/email`),
  replacing hand-written JSON built against `h.PluginCall`. These types ship inside the `cleat` SDK
  module and are covered by the SDK's compatibility promise like any other exported type — see
  "Plugin Clients" in [`docs/reference/sdk-api.md`](docs/reference/sdk-api.md) for what that promise
  currently commits to, and what is still an open policy question (cleat#2597, cleat#2660).

- **A saga publishes its own progress, and `cleat.Saga.RunWithResult` returns what it did.**
  `SagaResult` carries the steps completed, the compensations that ran and **succeeded**, and the
  compensations that ran and **failed** — three lists rather than two because "ran" is not
  "succeeded": a compensation that runs and fails has undone nothing, so reporting it as unwound
  would say the opposite of what happened. `Run`'s signature is unchanged and it delegates, so no
  existing caller is edited to get the publishing, and `RunWithResult` is there for a caller that
  wants the result programmatically instead of as published text. (cleat#2627)

### Changed

- **A saga now writes query state as a side effect of running.** `Saga.Run`, unchanged in
  signature, publishes `status` (`"done"` on success, `"failed"` on a forward error), `failed_step`,
  and the `compensated` / `unwind_failed` lists — plus `current_step` before each step. **This is a
  behaviour change for every existing caller**, and it is the thing to check on upgrade: a workflow
  that maintains its own `status` around a saga will now see the saga's value where it previously
  saw its own. Two in-tree examples needed correcting for it — `order-lifecycle`, which must now say
  `"approved"` once the approval gate clears (otherwise an order being charged still reads as
  awaiting a decision, and its UI keeps offering the Approve/Reject controls), and `travel`, whose
  cancel-after-booking path must say `"canceled"` (otherwise a cancelled booking finalizes as
  `"done"`). The published keys are the ones `order-lifecycle` already wrote by hand, with one
  substitution: the step in progress is `current_step`, the step's own name, rather than an
  app-chosen word — that word is app-specific vocabulary the saga cannot know, so an author who
  wants it still writes it. (cleat#2627)

### Fixed

- **`cleat build` could warn `error scanning WASM imports: invalid section size at offset N` on a
  module that builds, deploys and runs correctly.** `ScanWasmImports` (`wasm/scan.go`) walked
  sections with an "align to next section boundary" step that advanced one byte whenever the byte
  after a section's content was `0x00` — but `0x00` is not padding, it is the **custom section's
  id**, and Go emits custom sections (the `name` and `producers` sections, DWARF) on every
  non-trivial module. The step ate the id of the first custom section that followed another
  section, and from there the walk read section *content* as section headers. The symptom depends
  on the trailing bytes, and both directions were measured on one artifact: on the reported module
  the misread ends in a truncated LEB (the warning above), and on the tutorial's own module the
  walk instead **fabricated two imports out of DWARF text** (`runtime.mallocgcSmallScanNoHeader…`,
  `runtime.persistentalloc1…`) and returned 23 imports for a binary that declares 21. The step is
  removed, so the walk stays synchronised across custom sections. Nothing about the produced
  module, its schema sidecar or the deploy path was ever affected — this scanner's only caller is
  the post-build orphan-import diagnostic (`cmd/cleat/main.go`), which prints warnings and changes
  no exit code — but a desynchronised read that lands on an `env` + `cleat_*` pair makes that
  diagnostic report a call path the closure analysis never missed, and on the other layout it
  silently skips the check entirely. (cleat#3069)

- **`slack-notify`'s leftover-`slack_signing_secret` boot WARN said the key "has no effect",
  which was false** — its presence is exactly what makes `slacknotify.signing_secret` required at
  boot (`RequiredDeploymentSecrets`, twenty lines below the WARN, keys on the same signal). An
  operator who read only the WARN would conclude they could ignore the boot refusal that key's own
  presence caused. The message now says the value is ignored but the presence still requires a
  secret, and names removing the key as the one thing an outbound-only deployment needs to do.
  `slack-notify` also now implements `plugin.HasDeploymentSecretRemedyHint`, so that
  removal alternative is appended to the boot-refusal error itself rather than living only in a
  WARN. (cleat#2235)

- **The heartbeat fence could cancel the execution it had NOT judged, when this worker re-claimed its
  own run after a suspend.** `heartbeatAndFenceInFlight` snapshots the in-flight set and only then asks
  the store which runs were superseded; a suspend makes the worker re-claim its OWN run milliseconds
  later, and claiming Stores by `wf.ID`, so the successor's registration silently replaced the judged
  one in the three maps the fence reads. The fence then read the generation live and cancelled the
  execution that had just claimed — which died in its pre-replay reads, and `engine/executor.go:249`
  reported the resulting `context.Canceled` as a fatal "checksum verification failed", failing a run
  that should simply have run on. The fence now judges against the generation it SENT rather than the
  one live in the maps, and a run's teardown deregisters with `sync.Map.CompareAndDelete` of its own
  entry instead of a `Delete` by id, so a predecessor finishing can no longer remove a successor's
  registration either. The fence's WARN now also carries `sent_generation` beside `generation`, so a
  hit reads as the re-claim it is rather than as a run superseded by itself. **Scoped to the fence and
  its maps:** the general conversion of a fence cancel into a failed run (`engine/executor.go:249`) is
  a separate change and is not made here. (cleat#2942)

- **`llm.chat` priced a model it did not recognise as one of the provider's mid-range models,
  silently, in both directions at once** — a spend ceiling (`Cost` is what it enforces against)
  permitted 5x the intended spend on an under-priced model and tripped ~16x early on an
  over-priced one. Closed by collapsing every provider's own price table (each carrying an
  identical `default:` guess — `openai.go`, `anthropic.go`, and two more the issue had not found,
  `gemini.go` and `mistral.go`) into one (`providers/pricing.go`), used by every provider's cost
  computation and by `list_models`, which previously carried a second, differently-shaped table
  (one blended $/1k figure that only agreed with the split prompt/completion rate at a 1:1 ratio,
  which a real call never has). A model absent from the table is now priced at the provider's
  highest known rate — conservative, the safe direction for a ceiling — and flagged via a new
  `ChatOutput.estimated_cost` field plus a log line, rather than returned as an indistinguishable
  mid-range number. Also fixed: Groq delegates to `OpenAIChat` for parsing, and Groq's model names
  never matched a case in OpenAI's table, so **100% of Groq calls**, not just unrecognised ones,
  were priced at OpenAI's rate; and cost now keys on the model the provider actually served
  (`result.Model`) rather than the one requested (`input.Model`), so a provider that substitutes a
  model bills at the substituted model's rate — **except Gemini, whose response carries no served-model
  field at all** (the model only ever appears in the request URL), so `input.Model` is the only
  candidate there; a limit of that API, not a gap in this fix. (cleat#2572)

- **`deploy/mssql/900-app-role.sh` reported the `cleat_app` login ready when it had not been added
  to `cleat_app_role`, and exited 0.** `sqlcmd` returns a SQL error through ERRORLEVEL only when
  given `-b`, so `ALTER ROLE cleat_app_role ADD MEMBER cleat_app` failing — a database whose
  migrate step has not run, or ran a chain without `migrations/mssql/008_app_login.sql` — printed
  `Msg 15151 ... Cannot alter the role 'cleat_app_role', because it does not exist`, followed by
  the script's own `cleat_app is ready ... a member of cleat_app_role` line, and then exited 0. The
  deployment is left with a `cleat_app` that is not in the role, so every GRANT and the DENY on
  `deployment_secrets` that the role carries are simply absent, and nothing failed. PostgreSQL's
  script never had this (it passes `-v ON_ERROR_STOP=1`) and the `mysql` client exits non-zero on
  its own; SQL Server was the one dialect whose client had to be asked. Found by the first test to
  ever execute these scripts — see §3.344. (cleat#2939)

- **Every example app's live run-state panel rendered empty, because
  `backendkit.Client.GetWorkflowState` requested `/api/workflows/{id}/state` — a route that does not
  exist.** Every call answered 404, and every caller read that as "no state", so `order-lifecycle`,
  `integration-hub` and `ai-agent-platform` each showed a running workflow with nothing published
  against it. The listing is `/query` with **no** `key`; `?key=` reads a single key instead. Five
  call sites. It survived because the method's unit test pinned the dead path and served a body the
  worker never sends — the test and the method agreed with each other, and neither asked the route.
  (cleat#2573)

- **`wasm.ReadMetadata`/`WriteMetadata` and `stamp_metadata.py` rejected every WASM Component
  Model binary outright, so the `cleat.metadata` custom section never worked on Python's actual
  build output.** `cleat build --target python` compiles via `componentize-py`, which emits a
  Component Model binary, not a core module — its header shares the core module's 4-byte magic but
  encodes what follows differently (a u16 LE version plus a u16 LE "layer" field, fixed at 1 for a
  component, rather than the core module's single u32 LE version). The header check only ever
  recognized the core-module encoding, so every read/write of a Python workflow's embedded metadata
  failed with "not a valid WASM binary (bad magic/version)" / "unsupported WASM version" — including
  the `entry_points` stamp cleat#2914 added, which this is why it shipped dormant. A worker
  resolving a Python workflow's entry point with no explicit `__entry_point` in the start request
  has therefore always failed outright. Reading the stamp back is a prerequisite for that path
  rather than the whole of it: a component exports `run` no matter how many `@cleat_entry`
  functions it has, while the stamp carries the logical name, so which of the two
  `determineEntryPoint` should return is still open (cleat#2937). The custom-section walk itself
  needed no change: a component's custom sections (id 0) frame identically to a core module's,
  verified by hand-walking all 642 top-level sections of a real `componentize-py` artifact and
  landing exactly at EOF. **Deliberately not widened**: `readImportSection`/`readImportModuleNames`
  (`wasm/metadata.go`) and the section readers in `wasm/memory.go`/`wasm/sizereport.go` all
  interpret non-zero section IDs with core-module-only meaning (e.g. section ID 2 means "import" in
  a core module and "core instance" in a component) — widening those the same way would silently
  misparse a component's bytes rather than failing loudly, so they stay core-module-only on
  purpose. (cleat#2936)
- **`cleatctl deploy workflow` recorded a `workflow_defs` row whose version disagreed with the
  version stamped in the binary it stored, so a redeploy of a rebuilt workflow looped forever and
  never ran.** The command is documented as "deploys a new version"
  ([workflow-versioning.md](docs/explanation/workflow-versioning.md)) and assigns
  `MAX(version)+1`, but it stored the artifact byte-for-byte — still carrying whatever
  `cleat build --version` had written, 1 by default. `cmd/cleat-worker`'s pre-flight releases a
  run whose binary reports a different `workflow_version` from the `workflow_defs` row it was
  queued against, on every claim, so the run never executed. The deploy now restamps
  `cleat.metadata`'s `workflow_version` to the version it assigns, making the binary and its row
  agree by construction. Only that one key is rewritten: `wasm.Metadata` models the keys the
  engine reads, and builds write others it does not (`stamp_metadata.py` adds `sdk_language`,
  `sdk_version` and `created_at`), so the restamp patches the raw payload rather than rebuilding
  it from the struct and dropping them. (cleat#2944)

- **`cleat build --target python` stamped `workflow_version: 0`, so a Python workflow never ran.**
  `runBuildPython` never took `--version` — `runBuildJava`, `runBuildAssemblyScript` and
  `runBuildRust` all do — so `stamp_metadata.py`'s `env_or_arg("CLEAT_WORKFLOW_VERSION", ...)` found
  nothing and fell back to its own default of 0. That was inert while the stamp was unreadable, and
  stopped being inert the moment the entry above made it readable: `cmd/cleat-worker`'s version
  pre-flight then compared that 0 against the `def_version` a deploy records (`cleat deploy` prefers
  the stamp and defaults `--version` to 1) and released the run back to the queue on every claim,
  so a Python workflow looped between claim and release and never executed. The Python build now
  stamps the version it was asked for. (cleat#2936)

## [0.3.0] - 2026-09-27

**This release requires a fresh database.** There is no upgrade path from
v0.2.0 — read the upgrade notes below before installing. **v0.3.1 and v0.3.2
were patch releases within this series**: they have no sections of their own,
and everything that changed in them is recorded here.

### UPGRADE NOTES — breaking

- **Every dialect's schema now ships as a compacted baseline, not a numbered migration chain.**
  `migrations/{postgres,mysql,mssql}/` each hold `001_schema.sql`, `002_defaults.sql` and
  `003_procedures.sql`, replacing 87, 70 and 77 numbered files respectively. Each baseline is
  generated — `scripts/gen-postgres-baseline.py`, `scripts/gen-mysql-baseline.py`, and
  `scripts/gen-mssql-baseline/`. (cleat#2059, cleat#2416, cleat#2433, cleat#2434)

  No behavioural change is intended on any dialect. On PostgreSQL none was measured either: the
  A/B differential reports an **empty catalog diff** against the chain it replaces, on a fresh
  cluster. Its baseline is produced by `scripts/gen-postgres-baseline.py` from a `pg_dump` of a
  database built by that chain, so every table carries its final column set and every routine is
  its last definition *by construction*, rather than by someone taking the last of ten by hand.
  That generator is committed, so the artifact is re-derivable and verified to reproduce `001`
  and `003` byte-identically from that dump. (`002` seeds rows, which a schema-only dump cannot
  carry, and is hand-written.)

  The other two dialects' baselines are generated from their own trees by their own scripts, and
  **they do not carry the same verification.** SQL Server has a committed verify mode —
  `scripts/gen-mssql-baseline/verify.go`, run as `-mode=verify` from the `Test SQL Server` job —
  and a known-positive battery (`scripts/mssql-baseline-known-positive.sh`). **MySQL has
  neither:** `scripts/gen-mysql-baseline.py` is a generator with no `-mode`, no known-positive
  script, and no workflow reference at all, so nothing in CI invokes it. That asymmetry is
  stated here rather than smoothed over, because a reader comparing the three trees would
  otherwise reasonably assume they match.

  **Consequences.**
  - **Anything that names a `migrations/<dialect>/NNN` file is now wrong, on all three
    dialects.** That includes comments and docs across the repository — a tracked follow-up,
    and a larger one than this changelog: numbered citations across `docs/` resolve to files
    this rebaseline deleted, and the count is not repeated here because it grows with each
    compaction rather than shrinking. Older entries in *this* changelog are the same problem
    (cleat#2424). A runbook or deployment script that applied a numbered file, or pinned one
    by name, must apply the three in lexical order instead.
  - **On SQL Server, "the three" is not the whole set for a `--claim-across-tenants`
    deployment.** That one additionally applies
    `migrations/mssql/optional/cross_tenant_claim.sql`, which the runner never picks up — the
    mechanism is the directory rather than a flag, so it has no version number and is not in
    `schema_migrations`, and this rebaseline does not touch it. Its own header names what is
    lost without it: the worker stops seeing cross-tenant claims. PostgreSQL and MySQL have no
    `optional/` directory, and on PostgreSQL the equivalent objects *were* numbered migrations
    and are inside the baseline, so this asymmetry is SQL Server's alone.
  - **Cluster-level facts are absent from the baseline, and no per-database check could have
    seen them go.** A database dump carries no `CREATE ROLE` and no role *membership*, because
    `pg_auth_members` and `pg_shdescription` are cluster-wide — so the catalog diff that
    verified this rebaseline compared two databases and was blind to the difference. Three
    statements were deleted with the chain and restored explicitly:
    `GRANT cleat_sweep TO cleat_app WITH INHERIT FALSE` (plus its loop over the
    `cleat_tenant_%` roles), `COMMENT ON ROLE cleat_sweep`, and one defensive attribute
    correction. **`WITH INHERIT FALSE` is load-bearing** — a plain grant lets the app role read
    every tenant's rows — and the retention path runs `SET LOCAL ROLE cleat_sweep`, so a
    missing membership is a hard `42501` on every sweep rather than a silent degradation.
  - **Partitioning is not in *this* change**, and it is in the release: it moves
    `event_history`'s primary key, which no existing database can be migrated into, so the code
    it requires travels with it. See the next entry.

  None of this is visible to a fresh install, which is the only kind 0.3.0 supports — there is
  nothing to upgrade *from*. It is called out because the migration tree an operator goes to
  read is no longer shaped like the one every previous release documented.

- **`event_history` is hash-partitioned on `tenant_id` into 64 buckets, and its primary key is
  now `(tenant_id, workflow_id, step)`.** (cleat#2059, cleat#2421)

  **PostgreSQL only.** MySQL is single-tenant by owner decision and SQL Server's partitions are
  not separate objects, so both keep the plain table and are held to expand/contract instead.
  Like the rebaseline above, this is possible only because 0.3.0 ships a fresh database: moving
  the primary key is not something an existing database can be migrated into.

  **Consequences.**
  - **Every `ON CONFLICT` target on `event_history` must carry the partition key.** PostgreSQL
    requires a conflict target to match a unique index, and on a partitioned table that index
    must cover the partition key — so the old `(workflow_id, step)` fails outright with `42P10`,
    `there is no unique or exclusion constraint matching the ON CONFLICT specification`. Every
    site now names `(tenant_id, workflow_id, step)`, in the Go statements and inside the
    generated routine bodies alike. The coverage is asserted as a **predicate** rather than
    counted — `engine/every_event_history_conflict_target_covers_the_partition_key_test.go`
    fails on a new site that omits it — so a deployment with its own `INSERT` into
    `event_history` must change its conflict target the same way, and the test is the thing that
    keeps that true rather than a number.
  - **Row-level security does not propagate to partitions, and privilege is the boundary that
    holds first.** Measured on the generated schema: the parent was
    `relrowsecurity=t/relforcerowsecurity=t` while **all 64 children were `f/f`** with no policy
    of their own, so each child now carries `ENABLE` + `FORCE` and its parent's policy. Worth
    being exact about which mechanism refuses what — a read against a child is refused by
    *privilege* first, because the parent's `GRANT` does not extend to its partitions, and the
    policy only does any work once that privilege has been granted. A deployment that customises
    grants on `event_history` must grant on the partitions too.
  - **The defect that actually broke it was `ONLY` on the primary key.** `pg_dump` emits
    `ALTER TABLE ONLY <t> ADD CONSTRAINT <t>_pkey`, and on a partitioned table `ONLY` suppresses
    the recursion to its partitions — so the unique index landed on the parent alone, no
    partition carried a matching one, and the table could serve **no** conflict target at all,
    including the ones already corrected.

  See `docs/schema-partitioning-design.md`; its status line is the authority on what shipped.

- **Security: a child workflow's `child_workflow` event was written in plain text in the
  parent's `event_history`, with `--encrypt-sensitive-payloads` on.** (cleat#2312, cleat#2328)

  `PostgresStore.StartChildWorkflowAtomic` -- the function the live `ChildWorkflow` host call
  actually uses (`engine/children.go:244`) -- built its own hand-rolled `INSERT INTO
  event_history` for the `child_workflow` event and never called `encodeEventForStorage`, the
  one function every other write path routes through. So a child workflow's `child_input`, and
  the `payload` column carrying its `parent_workflow_id`/`parent_close_policy`, were plaintext on
  disk regardless of the flag -- despite `child_input` being named in `EncryptedEventColumns` and
  `TestEncryptedEventColumnsIsComplete` implying full coverage; that test only ever calls
  `encodeEventForStorage` directly, so it had no visibility into a write path that bypassed it.
  Found doing the measure-and-document follow-up on cleat#2312, confirmed live with a marker
  string before being fixed. `engine/store_children.go`'s `StartChildWorkflowAtomic` now calls
  `encodeEventForStorage` like every other writer
  (`TestAChildWorkflowEventIsEncryptedLikeAnyOther`). The MySQL and SQL Server twins of this
  function (`engine/mysql_store.go`, `engine/mssql_signals_promises.go`) had the identical
  hand-rolled INSERT and were converted too, for parity -- a no-op on those dialects today, since
  encryption at rest is not supported there and `--encrypt-sensitive-payloads` is refused at
  worker startup unless `--driver=postgres`. All three were also missing the `payload_encoding`
  column outright -- omitted from the INSERT's column list, rather than explicitly written. Its
  value is still `NULL` for a `child_workflow` event either way: `payloadEncodingFor` returns `nil`
  when the record's `Request`/`Response` are both empty, which is always true for this event type.
  The fix makes that `NULL` the encoder's explicit, reviewed answer rather than an accident of the
  column being left out of the statement -- the same value, reached the correct way, which matters
  once any dialect other than Postgres gains real encryption and this stops being a no-op.
  `TestEveryEventHistoryWriteRoutesThroughTheEncoder` guards every `INSERT INTO event_history` in
  `engine/` against this regressing again: each site must call the encoder or be named on an
  exemption list with a reason (MySQL/MSSQL sites with nothing to encrypt, and Postgres sites that
  consume an already-encoded value built elsewhere). Its own first version was blind to two of the
  thirteen production sites: MySQL spells this `INSERT IGNORE INTO event_history`, not
  `INSERT INTO`, so `mysql_store.go` and `mysql_events.go` evaded a guard whose pattern only knew
  the other two dialects' spelling -- found re-deriving the site count against cleat-review's
  independent sweep, not by review alone.

  **To upgrade:** `cleatctl reseal-payloads` does **not** repair rows already affected by this.
  Measured directly: seeded a `child_workflow` event with a plaintext `child_input` and ran
  `reseal-payloads --dry-run` against it -- it reported `not ciphertext: 2` (the `child_input` and
  `payload` columns) and left both untouched. A JSON object is not valid base64 (`{`, `"`, `:` are
  outside the alphabet), so `resealValue` classifies plaintext JSON the same way it classifies a
  column that was never supposed to be encrypted, and there is nothing in the stored row that
  tells the two apart. If a deployment ran with `--encrypt-sensitive-payloads` on and used child
  workflows before this fix, treat those `child_workflow` events' `child_input` and `payload` as
  unencrypted for that period; there is no tool in this release that finds or reseals them.

  Also see the entry below (cleat#2305) for the sharded-worker plaintext bug found the same
  week -- a different code path, the same shape of gap, and the same answer on `reseal-payloads`.

- **Security: a sharded worker (`--shards-file`) with `--encrypt-sensitive-payloads` and
  `--encryption-key-file` set wrote `event_history` in plain text, with no error, and the
  affected workflows still ended `done`.** (cleat#2305)

  `cmd/cleat-worker/main.go`'s sharded branch declared its own `payloadEncryption` variable that
  shadowed the one `loadPayloadEncryption` populated from the flags, so every shard's store
  factory was built with `WithEncryption(nil, true)` — encryption silently off — regardless of
  what `--encryption-key-file` pointed at. The non-sharded path was unaffected; this was specific
  to `--shards-file`. Found by cleat-review reviewing #2308; a real sharded worker with a real
  crash test now asserts against it
  (`tests/crash/payload_encryption_rotation_test.go`,
  `TestPayloadEncryptionShardedWorkerDoesNotWritePlaintext`).

  **To upgrade:** a sharded deployment that ran with `--encrypt-sensitive-payloads` before this
  fix has `event_history` rows written in plain text that believed they were encrypted.
  `cleatctl reseal-payloads` does **not** repair them: it converts ciphertext sealed under a
  previous key, and classifies a plain-text row as `unreadable` rather than as something to
  reseal, since nothing distinguishes "plaintext" from "ciphertext under a key I don't have" at
  that layer. There is no tool in this release that finds or reseals these rows; treat any
  sharded deployment that ran with encryption on before this fix as having unencrypted sensitive
  data in `event_history` for that period.

- **`cmd/cleat-worker` now catches `SIGHUP` and logs it rather than exiting.** (cleat#1992)

  Previously `SIGHUP` had no handler installed, so it fell through to the default action and
  terminated the process — the same as an unhandled `SIGTERM`, but without draining in-flight
  work first. It is now caught alongside `SIGINT`/`SIGTERM` and logged as "config/key hot-reload
  is not implemented yet (cleat#1992), ignoring"; the process keeps running. **Who is affected:**
  any deployment or process supervisor that sent `SIGHUP` to reload configuration, or relied on it
  to restart the worker, now gets neither — send `SIGTERM` for a graceful drain-and-exit instead.

- **cleat now requires Go 1.27 (`go 1.27.0`, `toolchain go1.27.1`), and CI, the images and the linter are pinned to it.** (cleat#2216)

  All eight `go.mod`/`go.work` files moved from `go 1.26.0` to `go 1.27.0` with `toolchain go1.27.1`, so the
  release is built, tested and linted on the toolchain users will run. **To upgrade:** building from source
  needs Go 1.27; with `GOTOOLCHAIN=auto` (the default) an older `go` downloads 1.27.1 itself. The container
  images build on `golang:1.27.1-bookworm`, pinned by digest. Nothing about the runtime, the WASM ABI or the
  wire format changed.

  For contributors: every `actions/setup-go` step now reads `go-version-file: go.mod` (go.work for the
  lint job); `go-version: stable` and hard-coded versions are gone, and `scripts/check-go-toolchain-pins.py`
  fails a PR that brings one back (it also checks that every module carries the same `toolchain` line and
  that every `FROM golang:` is that exact version). The job names `Test Go (... ) on 1.26` are unchanged
  because they are required status checks; the `1.26` in them is a label, not the toolchain. golangci-lint
  moved from v1.64.7, which could not read Go 1.27's export data and reported nothing, to v2.14.0, with
  the same set of checks (`.golangci.yml` is now the v2 format) and a planted known-positive that must be
  reported on every run.

- **The seven tenant-facing `/backups/*` HTTP routes are gone; backup configuration is
  operator-only, via `cleatctl backup`.** (cleat#2247)

  `POST/GET/PUT/DELETE /backups/configs`, `GET /backups/configs/{id}`, `GET /backups/history` and
  `POST /backups/configs/{id}/run` are all removed, along with `backup_config`/`backup_history`'s
  `tenant_id` column and row-level security on every dialect (migration v4). Any tenant could
  previously schedule an unfiltered `pg_dump` against the whole deployment DSN on a cron of its own
  choosing. **To upgrade:** replace any caller of those routes with `cleatctl backup
  config-create`/`config-list`/`config-update`/`config-delete`/`run`/`history`, run by an operator
  with database access, not a tenant API key. Existing `backup_history` rows are preserved; a
  config's own `tenant_id` value is dropped along with the column, since nothing reads it once the
  table is no longer tenant-scoped.

- **Every `/api/admin/*` route is off until `--enable-admin-api` is set, and answers 404 while it is off.** (cleat#2267)

  `POST`/`GET /api/admin/drain` answered 202 to any tenant's ordinary API key, so any tenant could take
  workers out of rotation. `--enable-admin-api` gated only force-complete, force-fail, re-replay and resolve
  (the retention sweep checked it inside its own handler), and the drain route was registered bare. All of
  them are now registered through one gate. **To upgrade:** a script or runbook that calls
  `/api/admin/drain` must start the worker with `--enable-admin-api`. **Helm:** the chart's `preStop` hook
  used to drain through this route and now only sleeps, because `adminApi.enabled` defaults to `false`;
  set it to `true` (with `auth.adminApiKey` or `auth.existingSecret`) to get the drain call back, knowing what
  that turns on. (Until cleat#2285 was fixed, neither setting let a run in flight finish: SIGTERM failed it.)

  **While the flag is on, any authenticated key of any tenant can drain the worker and trigger a retention
  sweep**, because cleat has no operator credential yet (cleat#2169). The worker logs a warning at startup
  that says so. The tenant-scoped operations (force-complete, force-fail, re-replay, resolve) still only act on
  the caller's own workflows. See [The admin API](docs/operations/admin-api.md) for the audit of which routes
  are worker-level and which are tenant-scoped.

- **A `--plugin-config` file carrying a leftover `sendgrid_api_key` with no `email_enabled` now
  refuses to start the worker, instead of silently disabling email.** (cleat#1992)

  `email-notify`'s SendGrid key moved out of `--plugin-config` into a deployment secret, gated
  behind a new `email_enabled` field. A config file still carrying `sendgrid_api_key` but not yet
  `email_enabled` used to read as "email is not configured" and disable the plugin quietly, with
  only an INFO log line — a deployment that had genuinely been sending email would stop, with no
  clear signal why. It now refuses to boot instead. To upgrade: add `"email_enabled": true` to
  `--plugin-config`, move the key with
  `cleatctl set-deployment-secret --name email.sendgrid_api_key`, then remove `sendgrid_api_key`
  from `--plugin-config` (a leftover key alongside `email_enabled: true` logs a WARN instead, and
  is otherwise harmless). See `docs/how-to/use-deployment-secrets.md`.

- **`dd_config.api_key` and `pd_config.routing_key` move into tenant secrets; the plaintext
  columns are dropped.** (cleat#1992)

  datadog-export and pagerduty-alert used to store the Datadog API key and the PagerDuty
  routing key in plain SQL columns. They now go through the same `plugin.Secrets` envelope
  encryption every other tenant secret uses, under the names
  `datadogexport.api_key.<config-id>` and `pagerdutyalert.routing_key.<config-id>` (one secret
  per config, not one per tenant, since a tenant can have more than one config of each kind).
  Admin routes are unchanged (`POST`/`PUT .../configs` still take `api_key`/`routing_key` in the
  request body, and responses still redact it) — only where the value lives has changed.

  No migration procedure is needed: **0.3.0 requires a fresh database, with no upgrade path
  from v0.2.0** (cleat#2058, owner decision 3). A fresh database never has a plaintext
  `api_key`/`routing_key` row to move, so `datadog-export`'s v4 migration and `pagerduty-alert`'s
  v3 migration simply drop the columns (`plugin.Migration.Up`, plain SQL) with nothing to carry
  forward.

- **`webhook_sources.secret` and `webhook_config.secret_configured`'s underlying secret move into
  tenant secrets, and a signing secret is now REQUIRED, not optional, on both plugins.**
  (cleat#1992, cleat#2172, owner decision (b))

  `webhook-ingest` and `notifications` follow the same `plugin.Secrets` envelope-encryption move
  as `dd_config`/`pd_config` above, under `webhook-ingest.source_secret.<source-id>` and
  `notifications.webhook_secret.<webhook-id>` respectively. **Unlike that change, this one also
  changes behaviour, not just storage:**

  - `POST /ingest/sources` (webhook-ingest) and `POST /webhooks` (notifications) now **reject a
    request with no `secret`** (400). Previously the secret was optional, and a source/webhook
    created without one accepted unsigned deliveries.
  - `POST /ingest/{source_id}` (webhook-ingest's public, auth-exempt ingest route) now refuses
    **every** request that lacks a valid `X-Hub-Signature-256` header (401), or whose secret
    cannot be read from the tenant secrets store — not found, retired, or any other lookup
    error (503). A lookup failure is never treated as "no secret configured."
  - `notifications`' outbound delivery loop applies the same rule in the other direction: a
    webhook whose secret cannot be read fails that delivery attempt (retried, then eventually
    marked failed) rather than sending an unsigned payload.
  - `PUT /webhooks/{id}` (notifications) can still **rotate** a secret, but can no longer
    **clear** one back to empty — `{"secret":""}` on an existing webhook is now rejected (400).
    `webhook-ingest` has no update route for sources, so this half does not apply there.

  **Who is affected:** any caller that created a source/webhook with no secret, or that relied on
  ingest/delivery accepting unsigned payloads — none can exist on a fresh 0.3.0 database, since
  creation without a secret is now refused at the door, but an integration built against the
  0.2.0 API contract (secret optional) will need to start sending one. See
  `docs/playbooks/integration-hub.md`, "Webhook ingest now requires a signing secret," for the
  operational detail.

  No migration procedure is needed for the same reason as `dd_config`/`pd_config`: **0.3.0
  requires a fresh database, with no upgrade path from v0.2.0** (cleat#2058, owner decision 3).

- **`slack-notify`'s request-signing secret moves to a deployment secret, `POST /slack/interactive`
  is now reachable without a cleat API key, and it refuses every unsigned request.**
  (cleat#1992, cleat#2172, owner decision, option A)

  Two problems, one fix. `--require-auth`'s default-on exemption list did not include
  `/slack/interactive`, so on a default deployment Slack's own POST — which carries no cleat API
  key — was 401ed before `slack-notify`'s own signature check ever ran; the interactive-approval
  flow could not work at all. And that signature check itself only ran `if p.slackSigningSecret
  != ""`, so an unset secret meant every request was accepted **unverified**, which would have
  been the live behaviour the moment (1) was fixed on its own.

  `/slack/interactive` is now on the same hand-maintained public-route list as
  `POST /ingest/{source_id}` and the OAuth callback (`cmd/cleat-worker/main.go`), and the
  signature check is unconditional: a signing secret that is missing, unreadable, empty, or
  retired refuses the request (401) the same way a bad signature does. There is no configuration
  under which an unsigned request is accepted. The request body is now bounded (1 MiB — a Slack
  interactive payload is a few KB) before anything is read from it, since the route no longer
  requires authentication to reach; the stale-request window is now symmetric (a request stamped
  more than 5 minutes in the future is refused, not just one more than 5 minutes in the past). The
  secret itself moves to `slacknotify.signing_secret`, read live on every request rather than
  cached at `Init` — see `docs/how-to/use-deployment-secrets.md`, which also explains why
  `slack-notify` does **not** refuse to start the worker unconditionally the way `email-notify`
  and `llm` do: it also serves outbound webhook notifications that do not need this secret, so an
  ordinary deployment with no history of `/slack/interactive` usage starts fine with none
  configured. It refuses to start **conditionally**: if `--plugin-config` still carries the
  legacy `slack_signing_secret` field — proof this deployment used interactive callbacks before —
  and `slacknotify.signing_secret` cannot be resolved, the worker refuses to start rather than
  silently 401ing every button click after the upgrade.

  **Who is affected:** any deployment using Slack's interactive (button-click) callbacks must set
  `slacknotify.signing_secret` via `cleatctl set-deployment-secret` before those callbacks will
  work — previously they silently accepted unsigned requests (or, with auth on, could not be
  reached by Slack at all). Such a deployment will now also refuse to start if it upgrades without
  moving the secret first. A leftover `slack_signing_secret` in `--plugin-config` otherwise does
  nothing and logs a WARN at boot naming the replacement command.

- **`scheduled-backup`'s Postgres backup-target DSN moves to a deployment secret,
  `scheduledbackup.dsn`, fetched fresh on every backup attempt rather than cached at `Init`, and
  it now refuses to start the worker under the same conditional rule as `slack-notify`.**
  (cleat#1992)

  `Config.DSN` is gone; a worker configured for scheduled backups no longer needs the DSN in
  `--plugin-config` at all. This also removed an unconditional boot-time gate: `Run`'s background
  loop used to refuse to start when `Config.DSN` was empty, which would have made setting the
  deployment secret after the worker was already running silently do nothing until the next
  restart — the opposite of what a deployment secret is for. The loop now polls unconditionally,
  the same as the `scheduler` plugin's own always-on loop; an unresolvable `scheduledbackup.dsn`
  surfaces per attempt, recorded as a `failed` row in `backup_history` with a generic
  tenant-facing message ("backup target credentials unavailable; contact the operator" — the
  detailed error goes to the operator log instead), exactly like any other `pg_dump` failure,
  rather than silencing scheduled backups deployment-wide.

  `scheduled-backup` now implements `plugin.HasRequiredDeploymentSecrets`
  **conditionally**, by the same precedent `slack-notify` set above (cleat#2172, owner decision
  option A): if `--plugin-config` still carries the legacy `dsn` field — proof this deployment ran
  scheduled backups against a real database before upgrading, since a fresh database does not
  reset an operator's `--plugin-config` — and `scheduledbackup.dsn` cannot be resolved, the worker
  refuses to start rather than silently failing every backup attempt until someone needs a
  restore and finds nothing there. A deployment that has never set `dsn` is never asked for
  `scheduledbackup.dsn` and boots exactly as before. See `docs/how-to/use-deployment-secrets.md`.

  **Who is affected:** any deployment using scheduled backups must set `scheduledbackup.dsn` via
  `cleatctl set-deployment-secret`. A leftover `dsn` in `--plugin-config` otherwise logs a WARN at
  boot naming the replacement command; a deployment carrying a leftover `dsn` with no
  `scheduledbackup.dsn` set will now refuse to start on upgrade, where it previously started
  fine and used the DSN directly.

- **`blobstore`'s S3 access key pair moves to deployment secrets, and its `minio-go` client
  now re-resolves credentials on a 60s TTL instead of holding a static pair for the client's
  entire lifetime.** (cleat#1992)

  `access_key_id`/`secret_access_key` are no longer read from `--plugin-config`; they move to
  `blobstore.access_key_id`/`blobstore.secret_access_key`. Unlike every other plugin converted so
  far, the S3 client is still built once at `Init`, not per call — a custom `credentials.Provider`
  (`deploymentSecretsCredentialsProvider`, `plugins/blobstore/backend.go`) gates minio-go's own
  credential cache with a 60s TTL instead, so a rotated or retired key pair still takes effect
  without a worker restart, just not on the very next S3 call the way a bare `Get` would. A
  deployment secret that cannot be resolved fails the S3 request outright — it is never treated as
  an unsigned (i.e. effectively anonymous) request, and is never chained to a different credential
  source. A new `use_iam_credentials: true` config flag opts a deployment with no static keys at
  all — EC2 instance profile, ECS task role, or `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY` in the
  worker's own environment — out of this table entirely, using the original credential chain
  unchanged. See `docs/how-to/use-deployment-secrets.md`.

  **BREAKING CHANGE: the AWS env-var/instance-profile/task-role credential chain is no longer the
  default for an s3 backend with no static keys — it is now opt-in via `"use_iam_credentials":
  true`.** Previously, `{"backend":"s3"}` with no `access_key_id` in `--plugin-config` fell back to
  that chain silently. As of this change, the same config now requires
  `blobstore.access_key_id`/`blobstore.secret_access_key` in the deployment secret store and, with
  neither those secrets nor `use_iam_credentials: true` set, **refuses to start the worker** — the
  same fail-closed check `email-notify`/`llm`/`slack-notify` already had, and unconditional: it does
  not depend on whether `--plugin-config` carries a leftover key pair.

  **Who is affected:** any deployment running `blobstore` with `"backend":"s3"` and no
  `"use_iam_credentials": true` — whether or not it ever had a static `access_key_id`/
  `secret_access_key` in `--plugin-config`. This includes every IAM-role deployment that relied on
  the old silent fallback: **before upgrading, either set both**
  `blobstore.access_key_id`/`blobstore.secret_access_key` with `cleatctl set-deployment-secret`, **or
  add `"use_iam_credentials": true`** to `--plugin-config` to keep using the instance-profile/task-role
  chain explicitly. The boot refusal names both options. A leftover key pair alongside the default
  memory backend, or alongside `"use_iam_credentials": true`, was already unused before this
  conversion and does not block startup — it still logs a WARN at boot naming the replacement
  commands, but is not treated as an upgrade hazard.

- **`oauth_config.client_secret` moves into tenant secrets; the plaintext column is dropped.
  `oauth_sessions.session_token`/`access_token`/`refresh_token` are no longer stored in any
  form, plaintext or sealed.** (cleat#1992, cleat#2295, cleat#2296)

  `client_secret` follows the same `plugin.Secrets` envelope-encryption move as `dd_config`/
  `pd_config` above, under `oauthprovider.client_secret.<provider>` (one secret per provider per
  tenant — `oauth_config`'s own primary key is already `(tenant_id, provider)`, so no
  per-config-id scheme is needed the way `dd_config`/`pd_config` require). No migration procedure
  is needed for the same reason as those: **0.3.0 requires a fresh database, with no upgrade path
  from v0.2.0** (cleat#2058, owner decision 3).

  The three session-table columns took a different path than an ordinary `plugin.Secrets` move.
  An earlier version of this change sealed them via `plugin.Payloads` instead (cleat#1992);
  cleat-review found that broke every login on a deployment with no `--encryption-key-file`
  set — which was every deployment shipped so far, since a nil `Payloads` fails closed rather
  than falling back to plaintext. Since nothing reads these three columns back (session lookup
  is by `token_hash`, a separate column, unaffected by any of this), the fix is to stop storing
  them at all rather than to fix the seal. A config row that has no matching secret is now
  distinguished from every other lookup failure internally (`plugin.ErrSecretNotFound`), logged
  server-side as `secret_not_found=true` — but `/login` and `/callback` still return the same
  generic "oauth config not found" to the caller either way. `/login` is unauthenticated, so a
  response naming `cleatctl set-secret` or cleat's internal secret-naming scheme would hand an
  anonymous caller both an existence oracle and detail about the deployment's own tooling
  (cleat-review, cleat#2295). Check the worker log for `secret_not_found` when diagnosing.

  **Who is affected:** anyone who queried `oauth_config.client_secret` directly, or who relied on
  `oauth_sessions.session_token`/`access_token`/`refresh_token` holding a value (sealed or
  plaintext) after a login — no shipped code path ever read the latter three back, so this is
  not expected to affect a real integration. Set the client secret with
  `cleatctl set-secret <tenant> --name oauthprovider.client_secret.<provider>` before inserting
  or updating an `oauth_config` row. See `docs/how-to/connect-any-identity-provider.md`.

- **A `cleatctl quota set` that creates a new tenant-quota row now enforces it by default.**
  (cleat#2046)

  `enforce` used to default to `false` on a fresh row, whether written by `cleatctl` or by the
  column's own SQL default: a quota counted and reported but never refused a run. `quota set
  --tenant X --limit-count N --window-seconds N` with no `--enforce` flag now creates the row
  with `enforce=true`, and the `tenant_quota.enforce` column's SQL default changes from
  `FALSE`/`0` to `TRUE`/`1` on all three dialects (a new plugin migration,
  `plugins/tenantquota/migrations.go` v3).

  **Who is affected: an operator who runs `quota set` on a tenant/resource that has no row
  yet, without passing `--enforce`.** That command now enforces the limit it creates, where it
  previously only tracked it. Pass `--enforce=false` to keep the old soft-tracking behaviour for
  a new row. **Existing rows are untouched** — the migration changes only the column default,
  which SQL applies solely to a row that omits the value, and `cleatctl` always supplies
  `enforce` explicitly; an `UPDATE` (an existing row, `quota set` with no `--enforce`) keeps
  whatever the row already had. A tenant with no `tenant_quota` row still has no limit at all —
  there is no tenant-creation hook that writes one (`cleatctl --create-tenant` is Postgres-only,
  cleat#1114, and unrelated to this).

- **A worker no longer migrates the database when it starts; migration is a deploy step.**
  (cleat#2117)

  `cleat-worker --migrate-only` applies the core and plugin migrations and exits `0` (any
  failure is non-zero). It is idempotent, needs no master key, and is safe if two run at
  once. A normal start now **verifies** the schema and refuses to start, with the
  remediation in the message, if a migration this binary ships is not applied. **One-line
  migration:** run `cleat-worker --migrate-only --db "$CLEAT_DATABASE_URL"` (with
  `--migrate-db` for a role that has DDL rights) before starting workers, or start a
  single-node or development worker with `--migrate-on-start`, which restores the old behaviour.

  **A schema ahead of the binary still starts**, with a warning naming both versions, so a
  rolling upgrade (which migrates to the new version while old workers are still running)
  does not wedge on the workers it is replacing. A schema *behind* is refused.

  Concurrent migrators are now safe on **every** dialect. Measured before this change, four
  concurrent runs against an empty database: PostgreSQL 4 of 4 succeeded; **MySQL 1 of 4 and
  SQL Server 1 of 4** (the rest failed with `Duplicate key name`, a deadlock, and "already an
  object named"). MySQL and SQL Server now queue on a named lock, as PostgreSQL always did.

  Shipped launch sites updated: the Helm chart (a pre-install/pre-upgrade hook Job, `migration.*`
  values), `k8s/migrate-job.yaml`, the `.deb` systemd unit (`ExecStartPre`),
  `docker-compose.cluster.yml` (a one-shot `migrate` service), and the three `cleat init`
  templates and `make` dev target (`--migrate-on-start`). Anything of your own that starts a
  worker against a fresh or older database needs one of the two.

- **A `TERMINATE` close-policy child is now recorded `status='terminated'`, not
  `status='failed'`.** (cleat#1978)

  When a closing parent's `TERMINATE`-policy child is closed by
  `enforceParentClosePolicy`, its row now gets `status='terminated'`,
  `error_op='parent_close'`, `error_code=NULL`, and an `error_msg` naming the
  **parent's actual outcome** — "parent workflow completed", "parent workflow
  failed", "parent workflow was dead-lettered", "parent workflow was
  terminated", "parent workflow was cancelled", or, for `ContinueAsNew`,
  "parent continued as new (run \<id\>)" (`parentOutcomeMessage`,
  `engine/store_lifecycle.go`).

  Previously it wrote `status='failed'` with a fixed `error_msg` of "parent
  workflow terminated" **regardless of why the parent actually closed** — a
  parent that completed successfully still left its TERMINATE children
  reading "terminated" in their error text.

  **Consequences for callers.**
  - A parent or grandparent awaiting such a child via `GetChildResult`/
    `AwaitChild` now sees `Error` prefixed `"[TERMINATED] "` (per cleat#1974's
    existing convention for a directly-terminated child) rather than the
    ordinary failure shape. The child still reports `Completed=true,
    Failed=true` either way, so nothing that only checks those two fields
    needs to change.
  - Any code, dashboard, or alert that filters `workflow_instances` on
    `status='failed'` and expected TERMINATE-policy children to be included
    must now also check `status='terminated'`.
  - `docs/reference/workflow-lifecycle.md`'s status table is updated to
    match.

- **`--max-quota-events` now defaults to 50,000 instead of unlimited.** (cleat#1829)

  A workflow run that writes more than 50,000 events is now **continued as
  new** at that point rather than growing without bound. This is a rollover,
  not a failure: the durable call is refused before dispatch, so no side effect
  happens, the guest's defers drain as they do for an explicit
  `ContinueAsNew`, and the executor records a `continue_as_new` suspension.

  Previously the default was `0` = unlimited, and `--retention-days` did not
  help — it sweeps *terminal* runs, and a runaway is not terminal, so one
  looping workflow could fill `event_history`.

  **If you have a legitimate run that exceeds 50,000 events**, set
  `--max-quota-events` higher, or `0` to restore the old unbounded behaviour.
  The number is a starting point rather than a measurement.

  `--max-quota-children`, `--max-quota-concurrency-keys` and
  `--max-quota-schedules` are **unchanged and still unlimited**, deliberately:
  exceeding those fails the workflow rather than rolling it over, so a default
  would break working deployments.

- **A start payload that omits a declared entry-point parameter is now refused,
  instead of binding the zero value.** (cleat#1065)

  Previously an absent `string` bound `""` and an absent `int` bound `0`, in Go
  and AssemblyScript. Python has always refused, and Rust refuses unless the
  field is `Option<T>` or carries `#[serde(default)]` — so the SDKs disagreed
  about the same payload.

  Zero-binding **cannot tell "sent zero" from "sent nothing"**, permanently, for
  every caller. The workflow runs, the result is plausible, and nothing records
  that the value is not the one that was sent. The information belongs to the
  caller and was destroyed at the boundary.

  **Declaring a parameter optional is how a workflow says absence is meaningful:**

  | SDK | spelling |
  |---|---|
  | Go | `*T` — binds `nil` when absent |
  | AssemblyScript | a declaration-site default — `note: string = "x"` |
  | Python | a Python-level default |
  | Rust | `Option<T>` or `#[serde(default)]` |

  **Consequences.**
  - **This is a compile-time change, not a runtime one.** The binding lives in
    code generated into the guest module, so an already-deployed `.wasm` keeps
    the old behaviour until it is rebuilt. There is no flag day: a workflow
    adopts the new contract when someone recompiles it.
  - **No ABI bump.** The wire protocol, function signatures and memory contract
    are unchanged; what changed is the acceptance rule inside generated guest
    code, which `CurrentABIVersion` does not describe.
  - **A single `string` parameter is unaffected.** It receives the whole payload
    rather than a value looked up by name, so "absent" does not apply to it.
    Python has no such fast path and still refuses; that divergence is recorded
    in `tests/conformance/entry_point_binding_cases.json`.
  - **A composite parameter already refused** on absence. This makes absence
    uniform across types rather than adding a rule for scalars.
  - **A STORED payload is bound by whichever guest is current when it fires,
    not by the one that was current when it was written.** Rebuilding a target
    workflow changes the contract every payload already persisted for it is
    judged against. It is not re-validated at write time and cannot be: the
    module's `cleat.metadata` section carries no entry-point parameter list, so
    the host has nothing to check an input against.

    **Three dispatch paths do this, not one.** A cron schedule is the one that
    surfaced it (cleat#1705); naming only that one would describe the exposure
    as narrower than it is.

    | plugin | stored input | written by |
    |---|---|---|
    | `scheduler` | `schedules.input` | whoever registered the schedule |
    | `jobqueue` | `task_queue.input` | whoever enqueued the job |
    | `eventtriggers` | `event_subscriptions.input_template`, merged with the event body | an operator, plus the publisher |

        grep -rln 'env.StartWorkflow' --include='*.go' plugins/ | grep -v _test.go

    `jobqueue` is the sharpest of the three: a row whose `input` is NULL is
    dispatched as `{}` (`plugins/jobqueue/background.go`), which refuses **every**
    declared parameter rather than one. `eventtriggers` is the most exposed,
    because the workflow author controls neither half of the payload — the
    template is an operator's and the event body is a publisher's.

    There is no "bind it the old way" mode, and the reason is structural rather
    than a decision deferred: the binding lives in generated guest code, so a
    payload has no contract version to pin to. Pinning one would mean carrying
    a declared-parameter list and a binding epoch through every SDK's metadata.
    **The migration is the same as for any caller** — send the parameter, or
    declare it optional.

    **Where it surfaces.** The schedule fires, the run is claimed, and the guest
    refuses it, once per occurrence for as long as the schedule exists. The
    refusal reaches `workflow_instances.error_msg` and the API's `error` field,
    so it is queryable — but the scheduler counts the firing as *started*,
    because it only reports failures from `StartWorkflow`, and nothing links a
    failed run back to the schedule that started it.

  - **The pre-landing measurement did not cover this, and the denominator is
    why.** It was quoted as "0 confirmed omissions in 112 literal starts",
    which is accurate and answers a narrower question than it appears to: it
    scanned literal **start** calls. A cron payload is not a start call — it is
    a `ScheduleCron` argument, or a `POST /api/schedules` body — so the whole
    population of stored inputs was outside the scan. Re-measured across
    `cleat-ports` after the fact (cleat#1705):

    | | count |
    |---|---|
    | literal starts scanned before landing | 112, **0** omissions |
    | `ScheduleCron` call sites | 1, and it **omits** a declared parameter |
    | `create_schedule` **with** an input | 5, all complete |
    | `create_schedule` **without** an input | 7 |

    The one `ScheduleCron` site is what broke. The 7 input-less schedules are
    latent rather than failing: their crons (`*/5 * * * *`, `0 7 * * *`, daily)
    do not fire inside a test run, so nothing exercises them.

    Parse that population rather than grepping it — three of those
    `create_schedule` calls carry `inp=` on a continuation line, and a
    line-oriented count reports them as input-less, which inflates the
    omission count in the alarming direction.

- **`plugin.HasRoutes.RegisterRoutes` now takes a `plugin.Router`, not `*http.ServeMux`.**
  (cleat#2232)

  Twenty-six plugin HTTP handlers across 17 plugins read a request body with no size ceiling at
  all, reachable anonymously through `POST /ingest/{source_id}` and `POST /slack/interactive` —
  both exempt from tenant auth by design. A plugin cannot be handed a body-size limit through a
  mux it registers *on*, only through one it registers *with*, so `RegisterRoutes`'s parameter
  changed from `*http.ServeMux` to the new `plugin.Router` interface (`Handle`/`HandleFunc`,
  structurally satisfied by `*http.ServeMux` and by the host's own body-limiting adapter alike).

  Every `RegisterRoutes` implementation in this tree took the one-line signature update in the
  same change. A plugin built outside this tree against the old signature silently stops
  satisfying `plugin.HasRoutes` — its routes never register, and previously nothing said why; the
  worker now logs an ERROR at boot naming the plugin and the fix (`RegisterRoutes(mux
  plugin.Router) error`).

  New request-body ceiling: `--plugin-max-body-size` (default 1 MiB) bounds every plugin route
  that does not declare its own. A route declares a tighter cap with `plugin.MaxBody(n, h)`
  (effective limit is `min(n, --plugin-max-body-size)`, so the flag can always tighten it
  further), or an unconditional, operator-config-owned ceiling with
  `plugin.MaxBodyFromConfig(n, knob, h)` (ignores the flag entirely, and PANICS at registration --
  refusing to boot -- if used on `POST /ingest/{source_id}`, `GET /oauth/{provider}/callback` or
  `POST /slack/interactive`, since the flag must always bound a route no credential guards).
  `blobstore`'s `PUT /blobs/{key...}` uses
  `MaxBodyFromConfig` against its own `max_blob_size` setting (default 10 MiB);
  `slacknotify`'s `POST /slack/interactive` uses `MaxBody` against its fixed 1 MiB callback size.
  **Concretely: a blob upload over 10 MiB, which used to be unbounded, now gets a 413 instead of
  being accepted.** (cleat#2279)

- **`plugin.Rebind` no longer rewrites `$N` placeholders to `?` for MySQL. A caller that pairs
  `Rebind`'s output with a raw `*sql.DB`/`*sql.Tx`/`*sql.Conn` (bypassing `plugin.PluginDB`) must
  switch to `plugin.RebindArgs`.** (cleat#2259)

  MySQL's `?` placeholder binds by **text occurrence order**, not by the `$N` number that was in
  the source before rewriting — any statement whose `$N` tokens are not already written in
  ascending order silently mis-bound its arguments on MySQL, and `Rebind` had no way to reorder
  them (it returns one string, not a reordered argument list). `Rebind` is now the identity for
  MySQL; the real `$N` → `?` rewrite, together with the argument reorder MySQL's positional
  binding needs, happens only inside the new `plugin.RebindArgs(query, dialect, args) (string,
  []any, error)`.

  **Who is affected:** nobody using `plugin.PluginDB`/`plugin.PluginTx` (`p.db.Exec`,
  `p.db.QueryRow`, and their transactional equivalents) — those already call `RebindArgs`
  internally, so an existing `Rebind()` call at one of those ~150 sites is now a redundant no-op
  for MySQL rather than a rewrite, and does not need to be removed. Only a plugin (in this repo
  or out of tree) that hands `Rebind`'s output straight to a raw driver handle is affected; it
  must call `RebindArgs` directly and use the reordered argument list it returns, not the
  original one.

  `RebindArgs` also fails closed on two shapes no permutation of arguments can make correct: a
  query mixing a literal `?` with `$N` placeholders, and an argument no `$N` in the query
  references.

- **A literal secret in a plugin's secret-only field (e.g. `llm.chat`'s `api_key`) is now refused
  before the plugin runs, instead of reaching `event_history` in plain text.** (cleat#2043)

  `${secret:NAME}` substitution (cleat#1987) only ever *resolved* a reference — nothing stopped a
  workflow writing the literal credential directly, and the plugin itself only ever saw the
  post-resolution string, so it had no way to tell a literal from a resolved reference either
  (cleat#1988/#2023 added the `api_key` field to `llm.chatRequest` but explicitly could not close
  this half). `plugin.FuncOptions.SecretOnlyFields` now lets a registration name which top-level
  JSON fields must hold exactly a `${secret:NAME}` reference; `llm`'s `chat` and `chat_stream`
  declare `["api_key"]`. A call whose declared field holds a literal, an ambiguous case-variant
  duplicate (`api_key` and `API_KEY` present together), an exact duplicate (the same key spelled
  identically twice), or input that is not a JSON object at all — malformed JSON, or valid JSON
  that is an array, a string, or a top-level `null` — is refused before the plugin function is
  invoked, and the `event_history` row records the refusal with the field's value replaced by a
  fixed marker rather than the caller's input.

  **Who is affected:** any workflow passing a literal instead of `${secret:NAME}` for `llm.chat`'s
  or `llm.chat_stream`'s `api_key` now gets a refusal instead of the call proceeding. The failure
  is classified the same as a plugin call the service itself failed (retryable by classification),
  but retrying with the same literal input refuses identically every time — the fix is to switch
  to `${secret:NAME}`. See [SecretOnlyFields](docs/contributor/plugins/plugin-developer-guide.md#hashostfunctions--workflow-callable-functions)
  for plugin authors declaring their own credential fields.

  **To upgrade:** this closes the leak going forward; it does not repair history already written.
  A literal `api_key` recorded to `event_history` before this fix is still there in plain text,
  for the same reason a plaintext row from before cleat#1988/#2023 still is. There is no tool in
  this release that finds or redacts these rows. **Treat any credential ever passed as a literal
  to `llm.chat`'s or `llm.chat_stream`'s `api_key` field as compromised and rotate it.**

  **Finding rows to confirm the scope before rotating.** These are read-only surveys, not a
  repair tool — they tell you whether any row exists, not how to fix it. Run as a role that can
  read across tenants (a plain `psql`/`mysql`/`sqlcmd` connection as an admin, not through a
  tenant-scoped RLS pool — on MSSQL that means a session with `sp_set_session_context` set, or
  `cleat_admin` role membership, or the query returns nothing regardless of what's in the table),
  and exclude the redaction marker this fix itself now writes (`[secret-only field, literal
  value refused]`) so a POST-fix refusal doesn't read as a PRE-fix leak. Each query below was run
  2026-09-25 against a row seeded with a literal, one with a resolved `${secret:...}` reference,
  one already redacted by this fix, and one on an unrelated plugin — only the literal row
  matched, on all three dialects:

  ```sql
  -- PostgreSQL. If this deployment ever ran --encrypt-sensitive-payloads, plugin_input on
  -- encrypted rows is ciphertext and this regex will not match them -- it can only clear rows,
  -- never rule a deployment in or out, once encryption has been in use.
  SELECT tenant_id, workflow_id, step, created_at
  FROM event_history
  WHERE plugin_name = 'llm' AND plugin_func IN ('chat', 'chat_stream')
    AND plugin_input ~* '"api_key"\s*:\s*"(?!\$\{secret:)'
    AND plugin_input NOT LIKE '%secret-only field, literal value refused%';

  -- MySQL. Payload encryption is not implemented on this dialect (see
  -- engine/event_storage_encoding.go), so plugin_input is always plain text here.
  SELECT tenant_id, workflow_id, step, created_at
  FROM event_history
  WHERE plugin_name = 'llm' AND plugin_func IN ('chat', 'chat_stream')
    AND plugin_input REGEXP '"api_key"[[:space:]]*:[[:space:]]*"(\\$\\{secret:)?'
    AND plugin_input NOT REGEXP '\\$\\{secret:'
    AND plugin_input NOT LIKE '%secret-only field, literal value refused%';

  -- SQL Server. No regex operator; LIKE with the literal quote-colon shape, same caveats.
  SELECT tenant_id, workflow_id, step, created_at
  FROM event_history
  WHERE plugin_name = 'llm' AND plugin_func IN ('chat', 'chat_stream')
    AND plugin_input LIKE '%"api_key"%'
    AND plugin_input NOT LIKE '%${secret:%'
    AND plugin_input NOT LIKE '%secret-only field, literal value refused%';
  ```

  A hit means a literal reached this row; a JSON field is unordered and can hold escaped
  characters these patterns do not account for, so treat a clean result as inconclusive rather
  than as proof nothing was ever recorded, and a row with the field spelled `API_KEY` or another
  case variant as a hit too (case-insensitive match on PostgreSQL and MySQL above; add a second
  `LIKE '%"API_KEY"%'` clause on SQL Server if auditing for that).

- **`--uninstall-plugin` now refuses up front on MySQL and SQL Server for any plugin whose Down
  chain is not proven by its own end-to-end test.** (cleat#2306)

  Nothing had ever run a plugin's Down SQL against a real database until cleat#1290 gave it a
  caller; measured 2026-09-25, 7 of 18 plugins' uninstall fails outright on MySQL and 17 of 18 on
  SQL Server, and a failed reversal is not a no-op — `RunDownMigrations` stops at the first error,
  and a partial reversal has already left a SQL Server database permanently unmigratable
  (`notifications`: `Cannot find the object webhook_delivery (4902)`, with no further migration
  able to run). `--uninstall-plugin` now checks the plugin against a short allow-list before
  touching anything (including before `--uninstall-dry-run`'s report) and refuses with a message
  naming what dialect it ran on and which plugins are verified there. `scheduled-backup` is the
  only plugin listed today — it is the only one with a real end-to-end uninstall test
  (`plugins/scheduledbackup/a_v4_down_keeps_uninstall_working_test.go`). PostgreSQL is unaffected
  (cleat-review's measurement found all 18 clean there). **To upgrade:** `--uninstall-plugin` on
  MySQL or SQL Server for any plugin other than `scheduled-backup` now refuses where it previously
  would have attempted the reversal — including for a plugin whose Down happens to work today but
  has never been proven by a test. There is no override; the fix is a test in the shape of
  `TestUninstallSchedulerBackupOnEveryDialect`, after which the plugin is added to
  `plugin.provenPluginDialects` (cleat#2306's phase 2 tracks doing this for every plugin).

- **Terminating a workflow that has registered `defer` bodies is now asynchronous,
  and runs those bodies before the workflow becomes terminal.**

  Previously `TerminateWorkflow` wrote `status = 'terminated'` and then released
  the workflow's sticky assignment and concurrency keys. The registered defers
  never ran — and the resources a defer body would have released were dropped
  anyway, by the host, in the wrong order, with nothing recording that anything
  was owed.

  Now such a workflow goes to a new non-terminal status, **`terminating`**,
  carrying the outcome it will be given. A worker claims it like any other
  workflow, replays its history as a *defer segment* — the body does not run
  again; it is refused any new work — runs the outstanding defer bodies, and only
  then applies the recorded outcome and releases the resources.

  **Consequences.**
  - A caller that terminates and immediately reads `status` may see `terminating`
    rather than `terminated`, and must poll. This is `tiers.yaml`'s decision D6.
  - A workflow with **no** registered defers still terminates in one step, as
    before. Most deployments will see no change at all.
  - Terminating a workflow that is already in its defer phase terminates it
    immediately, cutting the cleanup short.
  - A defer phase never changes the outcome: if it traps, times out, or cannot
    start, the recorded outcome is applied anyway and the lost cleanup is logged.
    `defer_phase_deadline` (5 minutes) bounds it.
  - **What changed in the schema:** `admin.claim_workflows` and the partial
    indexes its claim uses are widened; MySQL needed no change. All of it is in
    the baseline, so there is nothing to apply.

  **A closing parent's `TERMINATE` children work the same way**, and the change
  matters more there because it is a bulk operation: one closing parent used to
  drop every child's concurrency keys and sticky assignment at once, before any
  of their defers had run. A child that owes cleanup now goes to `terminating`
  carrying `pending_terminal_status = 'failed'` — the close policy's own
  outcome, not `terminated` — and is failed once its defers have run. A child
  that owes none is failed immediately, as before.

  The admin force-resolve verbs are unchanged: they still terminate in one step
  and still skip their defers.

  See IMPROVEMENT-PLAN §3.75, §3.112 and §3.114, and
  `docs/reference/workflow-lifecycle.md` for the whole state machine.

- **Workflow definition names are now per-tenant.** `workflow_defs`' primary key
  becomes `(tenant_id, name, version)`, and the three foreign keys that reference
  it — from `workflow_instances`, `workflow_tags` and `workflow_routing` — carry
  `tenant_id` too.

  Two tenants can now each hold their own `order-processor`. Previously the name
  was a shared namespace: the second tenant to deploy one was refused, and before
  that (pre-0.2.0) it silently overwrote the first.

  **Consequences.** A deploy no longer returns `409` for a name another tenant
  holds — there is no conflict to report. `ErrWorkflowDefOwnedByAnotherTenant` is
  removed, along with the default-tenant adoption window that let a definition
  deployed before per-tenant ownership stay reachable by every tenant; on
  PostgreSQL that also removes `OR tenant_id = '00000000-...'` from
  `tenant_isolation_defs`, bringing it into line with SQL Server, which never had
  it. A workflow started for a tenant that has not deployed the definition it
  names is refused by the foreign key.

  **MySQL only:** `workflow_defs.tenant_id` was nullable with no default, unlike
  the other two dialects — which a primary-key column cannot be. It is now
  `NOT NULL DEFAULT`, matching the other two.

  See IMPROVEMENT-PLAN §3.77 and D7 in `tiers.yaml`.

- **Cross-schema child workflows are removed.** The `cleat_child_workflow_in_schema`
  host call, the `cleat:host-calls/durable-extended-children` component interface,
  the `--peer-schemas` worker flag and the corresponding surface in the Go, Rust,
  Java, Python and AssemblyScript SDKs are all gone. A worker started with
  `--peer-schemas` now fails on an unknown flag.

  It let a workflow start a child by writing a row directly into another
  PostgreSQL schema. That makes the other deployment's schema part of your API and
  its migrations part of your compatibility surface, and it had no settled answer
  for whose tenant the child belonged to — the definition lookup in the peer schema
  carried no tenant predicate, and where the target tenant could not be recovered
  from the schema name the insert ran with no tenant context at all.

  **Use the other pool's API instead**, the same way any two services talk. Nothing
  in `tiers.yaml` claimed this feature at any tier and no end-to-end test exercised
  it. See IMPROVEMENT-PLAN §3.78.

  ABI host-function count goes 59 → 58 on both backends. `CurrentABIVersion` is
  unchanged: nothing that remains changed shape.

- **Terminating a parent now closes its children.** `TerminateWorkflow` never
  called `enforceParentClosePolicy`, on any dialect, so terminating a parent
  left its `TERMINATE`-policy children running and its `REQUEST_CANCEL`
  children unflagged — while force-completing or force-failing the *same*
  parent closed them. Measured 2026-09-02: a child of a parent closed with
  `TerminateWorkflow` stayed `ready`; the same child under `AdminForceComplete`
  went to `failed`.

  Who this breaks: a deployment that relied on `terminate` being the narrow
  "stop this one workflow" verb. Its children now close with it —
  `TERMINATE` children are failed with `parent workflow terminated`, and
  `REQUEST_CANCEL` children have cancellation requested. `ABANDON` children are
  unaffected, as they always were.

  The design document says this is what should happen (*"`enforceParentClosePolicy`
  runs on parent terminal transition"*, *"children are cancelled with their
  parent, preventing orphan workflows"*), and the deciding argument is internal
  consistency: `adminForceResolve` is an operator verb on an unclaimed workflow
  setting a terminal status with a direct `UPDATE` — the same shape as
  `TerminateWorkflow` in every respect — and it enforced the policy. See
  IMPROVEMENT-PLAN §3.79.

- **An identity allowlist for the OAuth provider, enforced by default.** (cleat#2340)

  An `oauth_allowed_identities` table (plugin migration v6, on all three dialects) lets a tenant
  restrict which identities may sign in through a given provider — the half of cleat#2340 that a
  deployment needs before it can expose OAuth login to more than a hand-picked set of people.

  **The check is unconditional: there is no flag to turn it on.** A `(tenant, provider)` pair with
  no rows denies every login for that pair until an operator writes one, so a deployment that
  configures OAuth admits nobody until it says who. That is deliberate, and it is the whole reason
  there is no switch. The obvious alternative — treating "no rows for this tenant+provider" as "no
  allowlist configured, admit everyone" — fails **open**, and fails open in the direction hardest
  to notice: an operator who means to allow three addresses and mistypes the tenant id on the
  `INSERT` gets a deployment that admits anyone, with no error anywhere. "There is no list" and
  "this person is not on the list" are deliberately the same answer, because nothing reading that
  table could tell the two apart either. A refusal is a 403 with code `identity_not_allowlisted`
  and a `Warn` log line naming the identity that was refused, so the operator's next step is
  written down where they will look for it.

  An earlier revision of this branch gated the check on an `oauth_config.allowlist_enabled` column
  defaulting `false`, so an upgraded cleat admitted exactly whoever it admitted before until an
  operator opted in. **The column was removed before release** (cleat#2371, on the owner's
  decision): it never shipped, so nothing has to migrate off it, and the opt-in was itself the
  failure mode — a deployment configured for OAuth, with nobody able to sign in, presenting a
  symptom indistinguishable from a misconfigured allowlist. What remains awkward is real and is
  not hidden by removing the column: a fresh OAuth deployment admits nobody until an operator
  writes a row. When this entry was first written that meant a hand-written `INSERT`, which was
  the whole of the management surface; `cleatctl oauth-allow` now writes them, and see the entry
  below for it and for what a minted key is worth.

  A row carries an `identity_type` of `email` or `subject`, and either kind matching admits, so a
  tenant can migrate from email addresses to OIDC `sub` (or GitHub's numeric id) without a cutover.
  An `email` row matches only a **verified** address — GitHub's `/user/emails` is consulted
  for `primary AND verified`, and an unverified address is treated as a label, never as a key —
  because an email can be reassigned by whoever controls the domain while a `sub` cannot. The
  comparison runs in Go rather than in SQL so the normalization rule (case-folded email,
  case-**sensitive** subject, per OIDC Core §2) lives in one unit-tested place instead of being
  spelled per-dialect in a `WHERE`.

  Migration v6's SQL Server DDL initially named its value column `identity`, which is a T-SQL
  reserved word: `CREATE TABLE` failed with `Incorrect syntax near the keyword 'identity'`, and
  because `plugin.RunMigrations` is fatal at boot that is not a broken feature but a worker that
  will not start on SQL Server at all. It is `identity_value` now. Worth recording how it was
  found, because the SQL Server leg of `TestPluginMigrations_AllDialects` had been **skipping** for
  want of a bootable container, so the DDL had never executed on any dialect while the 900-byte
  clustered-key arithmetic in its comment had been checked by hand and was correct — the migration
  test's green said nothing about the dialect it was skipping, and the column had been renamed
  rather than quoted so that the hand-written `INSERT`s this table's design calls for do not have
  to remember brackets on one dialect and not the others.

- **`/livez`, `/readyz`, database-reachability metrics and alert rules: a database incident now looks different from a worker incident.** (cleat#2007)

  `/livez` says the process and its background loops are ticking and never looks at the database, so a
  database outage does not restart workers. `/readyz` is 503 while the worker has not finished starting, is
  draining, or its database did not answer its last deadline-bounded call, so a load balancer stops sending
  traffic a worker cannot serve. `/healthz` stays as an alias of `/livez`. The Helm chart and
  `k8s/deployment.yaml` now use `/livez` for liveness and `/readyz` for readiness (both used `/healthz`, so a
  worker that could not reach its database stayed "ready"). New metrics: `cleat_db_reachable`,
  `cleat_db_last_success_timestamp_seconds`, `cleat_db_consecutive_failures`, `cleat_db_probe_duration_seconds`
  (each with a `dialect` label). A call counts as failed if it errors or runs past its deadline, and the
  deadline is now enforced by a timer: against a real `docker pause` the gauge used to flip only at unpause.
  Two log lines mark the transitions: `database unreachable (deadline exceeded)` and `database reachable again
  after 43s`. `monitoring/prometheus/alerts.yml` tells the two incidents apart (every worker reports 0: the
  database; one worker reports 0 among healthy peers: that worker), suppresses the reaper's echo of an outage,
  and is unit-tested with `promtool test rules` in CI.

  **Breaking:** the unauthenticated health bodies contain only `ok`, `degraded` and reason codes
  (`background_loop_stuck`, `database_unreachable`, `starting`, `draining`, `memory_pressure`,
  `plugin_unhealthy`). `stale_loops` (loop names) and `pressure` are gone from them, and `reasons` lists every
  degraded reason (memory pressure no longer hides an unhealthy plugin). The detail is on the new
  authenticated `GET /api/admin/health`. Degraded states (memory pressure, an unhealthy plugin) are 200 on every
  probe; only the database, draining, starting and a stuck loop are 503. `backendkit`'s `Health()` now calls
  `/readyz`.

  `/livez` does not fail because a background loop is stuck in a call the database is holding: a stale loop
  is put down to the database only while the database has not answered since it went quiet and that is
  still being observed, with a 30-second grace after recovery. Measured against a real `docker pause`.

  **The audit log no longer records the infrastructure probes** (`/healthz`, `/livez`, `/readyz`, `/metrics`): a
  fixed list, not configurable, and the same one that is exempt from authentication.

- **The audit log is now tamper-evident: each tenant's rows form a SHA-256 hash chain, and `cleatctl audit verify` checks it.** (cleat#2047)

  Every `audit_events` row carries `seq`, `prev_hash` and `row_hash`, and each tenant has a head
  row in `audit_chain_heads`. An edited row, a row removed from the middle, and rows removed from
  the end are each reported, by kind, at the first place they occur. `cleatctl audit verify
  (--tenant <id> | --all-tenants) [--json]` exits `0` clean, `1` on a break, and `2` when it could
  not look, and the two non-zero values are different on purpose.

  **What it is not:** the chain proves the integrity of what was recorded, not that everything was
  recorded, and it does not stop a database administrator who rewrites a whole chain and its head
  together. `docs/reference/audit-log.md` states both, with the encoding an offline verifier needs.

  **Export.** `GET /audit/export` streams the caller's tenant as JSON Lines (any authenticated caller of
  the tenant, like `/audit/events`), ending in a `checkpoint` record so a truncated export is visible,
  and `GET /audit/verify` reports the chain. `cleatctl audit export (--tenant | --all-tenants)` is the
  operator variant: there is deliberately no cross-tenant HTTP endpoint. Every event record is
  verifiable offline with `plugins/auditlog/testdata/audit_chain_reference.py verify-export`, and the
  record schema is documented as a contract in `docs/reference/audit-log.md`.

  **An export never ends in a checkpoint over a hole.** Rows removed while it runs (a retention sweep) fail
  the export (`409` before anything was sent, otherwise the connection is aborted and `cleatctl` says
  `INCOMPLETE`) rather than leave a gap that verifies. The checkpoint records `from`, `to` and `after_seq`, so
  `verify-export` knows which completeness rules apply. The checkpoint itself is unsigned, so an edit can
  present a full export as a range or a resumed one: the options say what the caller knows (`--require-full`,
  `--expect-head`, `--expect-floor`, `--expect-after`, `--expect-unchained`), each pins the kind of export
  expected, and a bare run prints a `NOTE` saying what it did not establish. An anchor is a point the chain
  passes through, so one recorded earlier still verifies an honest later export; one that retention has
  removed is reported as retired. At least one anchor must match a record in the file, or the run is
  INCONCLUSIVE (exit 2), because retirement is decided by the checkpoint and a forger writes that; only
  `--expect-head` can, so `--expect-floor` and `--expect-after` always need it beside them. The chain is unkeyed, so records above the highest anchor can
  be rewritten and re-hashed: the run says how many. An unchained record after a chained one is refused, as is
  any in a resumed export, and the checkpoint records `unchained`. The behaviour of every kind x option x edit
  is one table, `chain_export_matrix_test.go`.

  **`GET /audit/events` no longer answers 500 on SQL Server:** it wrote a literal `LIMIT`.

  Behaviour changes to know about:
  - **Existing rows are not backfilled.** They stay unchained and are outside the guarantee.
  - **Retention is per tenant.** It deletes an expired prefix of a tenant's chain (at most 5,000 rows
    per tenant per hourly sweep) and records a floor, instead of one cross-tenant `DELETE`. A backlog
    of expired rows now drains over several sweeps.
  - **Each request is a short transaction that locks its tenant's head row,** so a tenant's appends
    serialise. Different tenants do not contend.
  - **Text that cannot be stored (invalid UTF-8, NUL) is replaced with U+FFFD instead of dropping the
    whole event.**
  - **A value too long for its column is truncated with a `...[truncated]` marker instead of failing the
    insert** (`path` 700 characters and 800 UTF-16 units, `method` 255, the free-text columns 4,096). On
    MySQL and SQL Server an over-long path used to leave no audit row at all.
  - **The MySQL `audit_events.timestamp` column becomes `DATETIME(6)` holding UTC** (it was
    `TIMESTAMP(6)`, which stops at 2038).
  - **`cleatctl audit verify --retention-days N`** also reports a retention floor that covers rows too
    young to have expired.
  - **Verify also reports `rows_below_floor`:** chained rows that survive at or below the recorded floor.
    Retention deletes them in the same transaction that moves the floor, so a floor moved by a single
    `UPDATE` no longer hides an edit beneath it (cleat#2188).

- **Tenant-secrets master-key rotation: a key ring and `cleatctl reseal-secrets`.** (cleat#1991)

  A key is now named by an integer version. `CLEAT_SECRET_MASTER_KEY_VERSION` (default `1`, which is what every
  existing row carries), `CLEAT_SECRET_MASTER_KEY_PREVIOUS` and `CLEAT_SECRET_MASTER_KEY_PREVIOUS_VERSION` let a
  worker open rows sealed under the key being retired while sealing new ones under the new key. `cleatctl
  reseal-secrets [--dry-run]` re-seals every row online, verifying before it writes and writing conditionally so a
  concurrent `set-secret` is not undone. A worker that cannot open some stored version refuses to start and names it.
  See `docs/how-to/use-secrets.md`.

  **The system now checks it.** Every worker publishes the key versions it can open in `admin.workers`, and a
  write at version *v* (`set-secret`, and each row `reseal-secrets` moves) is refused while any live worker
  cannot open *v*, naming the worker. The worker's start (publish its keys, read every stored secret) and a
  write (read the registry, write the row) are serialised by one named database lock, so a worker cannot start
  while a write is landing that it would then be unable to read. A worker whose membership loop stalled longer
  than its stale window re-registers and re-checks, and stops if it now holds a secret it cannot open.

  **Upgrade notes.**
  - **Every worker now registers in `admin.workers`**, not only those started with
    `--cluster-connection-budget`. The connection share still counts only workers that have a budget, so a
    mixed fleet divides what it did before.
  - **Complete the upgrade before the first rotation.** A worker from before this release is invisible to the
    gate unless it registered under the connection budget, and a registry row with no key set is read as
    "opens version 1 only".
  - A worker stalled for more than five minutes while still serving is invisible to a writer; see
    `docs/how-to/use-secrets.md`.

- **`cleat build --target rust` refuses a workflow that iterates a `HashMap` or `HashSet` (R008).**
  (cleat#1864)

  Iterating a map is idiomatic Rust requiring no unusual act, unlike every other rule this checker
  enforces (opening a file, spawning a thread, reading the clock) — so it was the rule an author was
  least likely to suspect was missing. `HashMap`/`HashSet` default to a per-process random hash
  seed, so their enumeration order is not guaranteed by the language.

  **This is hardening, not a fix for an observed divergence.** cleat intercepts the WASI
  `random_get` import a `HashMap`'s hasher seeds from and binds it to a value deterministic in
  (workflow ID, step), so two replays of one workflow see the same order today regardless. The rule
  guards a language guarantee cleat is not relying on staying true, and its message does not claim
  otherwise.

  Construction, insertion, lookup and removal on a `HashMap`/`HashSet` are unaffected — only
  enumerating one (`for x in m`, `.iter()`, `.keys()`, `.values()`, `.into_iter()`, `.drain()`)
  triggers R008, which suggests `BTreeMap`/`BTreeSet`.

  **Detected via syntactic binding tracking, not a full type checker**, matching this checker's
  existing no-toolchain design: a function parameter's declared type or a `let`'s type
  annotation/constructor call is tracked within that function, and an enumerating use of a tracked
  name is reported. Two shapes are known, documented limits rather than silent misses — a map
  reached through a struct field, and one enumerated inline off a `.collect::<HashMap<_, _>>()`
  chain with no intermediate binding — see `testdata/vet-checks/rust/known_limit_*`.

- **Pre-emptive cancellation, with a terminal status of its own.**
  `POST /api/workflows/:id/cancel` accepts `{"preemptive": true}`, which stops the workflow and
  records **`cancelled`** rather than asking it to stop. (cleat#1153)

  **Why it exists.** Cancellation was cooperative *and unobservable*: `RequestCancellation` set a
  flag and left both stopping and reporting to the workflow, and `cancelled` was an error code
  rather than a status the engine ever wrote. So a run that honoured a cancellation and one that
  simply finished were **both `done`**, and an operator could not answer "did this stop because I
  asked it to?".

  **It runs the defers it owes.** A workflow with registered `defer` bodies goes to `terminating`
  carrying `cancelled` as its recorded outcome, is re-claimed, replays its history as a defer
  segment, and only then becomes `cancelled`. That is the same two-phase transition `terminate`
  uses, shared rather than rebuilt.

  **Asynchronous, like terminate**, and for the same reason (`tiers.yaml` decision D6). The
  endpoint answers `{"status": "cancelled"}`, which names the *outcome*; a caller that needs to
  know the run has finished polls the status.

  **Not a breaking change.** `preemptive` defaults to `false`: a client sending `{"reason": "..."}`
  gets the cooperative path and the `cancellation_requested` response exactly as before.

  **`cancelled` is a new terminal status**, so a client that switches exhaustively on workflow
  status should add a case. It is excluded from the active-child count, from parent close
  policies, and from every other "is this run settled?" predicate — see
  `docs/reference/workflow-lifecycle.md`.

- **The rate limiter refuses a cluster-wide limit it cannot honour, instead of quietly giving you
  a per-process one.** (cleat#1581)

  `mode: "db"` with no database configured used to log a warning and fall back to `memory`. The
  worker started, and because the memory limiter is an in-process map, **every worker served the
  full configured rate** — a four-worker deployment enforced four times the limit it was told to.
  An unrecognised mode did the same thing more quietly: the middleware tests `mode == "db"` and
  treats everything else as memory, so `"DB"`, `"database"` and any other near-miss also selected
  per-process limiting.

  Both now return an error from the plugin's `Init`, naming the reason.

  **Who is affected: only deployments that are already not getting what they asked for.** The
  default is unchanged (`memory`), and a config that does not set `mode` behaves exactly as
  before. If a worker now refuses to start, it was silently enforcing the wrong limits before.
  The fix is to supply a database or to say `mode: "memory"` and mean it.

- **An update name is now reusable.** `POST /api/workflows/:id/update/:name` may be called any
  number of times over a run's life; each request is a row of its own with its own `promise_id`.
  Previously a name was consumed for the life of the workflow and the second request was refused
  with `409 update_name_used`. That `detail` value no longer occurs — `update_already_pending` is
  the only remaining 409 on this endpoint, and it clears when the in-flight request is answered.
  A client that branches on `detail` keeps working. (cleat#1416)

  **Schema change:** `workflow_update_requests` gains a `request_id` column and is keyed
  `(workflow_id, request_id)` instead of `(workflow_id, update_name)`. Existing rows are backfilled
  from `update_name`, which is unique per workflow under the old key, so a workflow suspended
  mid-update across the upgrade completes against the correct row.

  Updates are **not** idempotent: a caller that retries after its first request was answered gets a
  new update rather than a replay. Carry your own key in the payload if you need at-most-once.

- **OAuth login is Postgres-only in this release: `/oauth/{provider}/login` and
  `/oauth/{provider}/callback` return `501` on MySQL and SQL Server.** (cleat#2340)

  A login mints a credential, and `auth.TenantStore.RevokeAPIKey` already refuses on
  non-Postgres — there is no revocation path there for a session token issued by a login
  (`auth.RevokeAPIKeyByHash` does not exist at all), so a credential minted on MySQL or
  SQL Server could not be withdrawn once issued. Rather than ship a login whose
  credentials cannot be revoked, both handlers refuse at their first statement and the
  worker logs the limitation once at startup.

  The refusal is per-request rather than at plugin `Init`: every bundled plugin
  initializes on every boot against one flat configuration with no reliable "am I
  configured" signal, so refusing at `Init` would stop every MySQL or SQL Server worker
  from starting at all, whether or not anyone there uses OAuth — the failure mode
  cleat#2202 hit with the email plugin.

  **Who is affected:** a MySQL or SQL Server deployment that uses OAuth login. Use API
  keys on those dialects for this release. Nothing else about such a deployment changes,
  and no other plugin's routes are affected.

- **A literal route sibling of a public wildcard is no longer treated as public, and a plugin stuck on
  the pre-cleat#2232 route signature now refuses to boot instead of silently registering nothing.**
  (cleat#2274, cleat#2277)

  `auth.Middleware`/`auth.HostBindingMiddleware` decided whether a request was public by matching it
  against a throwaway `*http.ServeMux` built from only the exempt patterns, not the real serving mux.
  A literal route that happens to share a path segment with a public wildcard — `POST /ingest/sources`
  beside the public `POST /ingest/{source_id}` — matched the wildcard on the throwaway mux and was
  let through with no credential at all. `auth.MiddlewareWithMux`/`auth.HostBindingMiddlewareWithMux`
  now resolve the exemption against the same `*http.ServeMux` the worker actually serves from, so a
  request is public only when the real mux itself would route it to an exempt pattern.
  `HostBindingMiddleware`, the mux-less wrapper, is removed — every caller now passes the real mux.

  Separately, `checkPluginRouteSignatures` (added with cleat#2232's `plugin.Router` interface) already
  detected a plugin still implementing the old `RegisterRoutes(mux *http.ServeMux) error` signature,
  but only logged a warning: the worker kept booting with that plugin's routes silently unregistered.
  It now returns an error that `cleat-worker`'s `main` treats as fatal, refusing to start rather than
  serving with a route table that does not match what a plugin author believes is wired up.

- **A worker that cannot decrypt a run's history now releases the run instead of failing it, or completing it on garbage.** (cleat#2311)

  The store swallowed a payload decryption failure: it put `"[DECRYPTION_FAILED]"` in the field and carried
  on. A worker holding the wrong key (a mis-ordered key rotation, a mis-deploy) therefore ended the run
  FAILED permanently on the checksum chain, or, with `--disable-checksum-verification`, ended it DONE having
  run the guest on the placeholder. A worker holding the right key could have finished it either way.
  `LoadEventHistory` (the read replay acts on) now returns an error wrapping `engine.ErrPayloadDecryption`
  for any of the ten encrypted event fields, or for a sealed `payload` column, that will not open; a value
  that is not shaped like a sealed one is plaintext and is read as it is, so runs whose history was written
  before `--encrypt-sensitive-payloads` was switched on, by sharded workers before cleat#2308, or as
  plaintext child events before cleat#2328, still load (one edge: a plaintext string field that happens to be
  valid base64 of 28 or more bytes is read as sealed and refused, since there is no envelope to tell them
  apart); the worker
  treats that like a plugin it lacks (cleat#1710) and releases the run with `--unservable-release-backoff`,
  so a worker with the key picks it up. The history stream's `error` event says so in one sentence, and the
  paginated and streaming-chunk reads that display history still show the placeholder for a field they cannot
  read.

  Also from the same change, because a worker that cannot read a history must not write to it either: every
  admin verb that appends an event (`POST /api/admin/instances/{id}/force-complete`, `.../force-fail`,
  `.../re-replay`, the dead-letter retry) checks, inside the transaction that would write it, that the history
  can be decrypted, and answers 409 (`state_conflict`, "this worker cannot read workflow ... Nothing was
  changed") otherwise, with the status change rolled back. `.../steps/{n}/resolve` refuses the same way.
  Before, force-fail and force-complete answered 200 and appended an `admin_action` sealed under the wrong key,
  after which no single-key worker could re-replay, retry or resolve the run; re-replay did the same when its
  history load failed, and resolve returned a 500 carrying the decrypt text. A run released this way is counted
  in the new `cleat_workflow_releases_total{check}` (`check="history_decrypt"` for this case; the version and
  plugin checks are counted too) and logged at WARN once per five minutes per run (a stuck run wrote about 23 MB
  of identical lines a day; the store's own per-field decrypt WARN is now silent on the replay read, which
  returns the failure instead). The worker's own store and the shard stores now carry the metrics instance, so
  `cleat_decryption_errors_total` moves on the default and the sharded paths (it was a no-op there).

  Not covered (cleat#2324): a worker started WITHOUT `--encrypt-sensitive-payloads` has no key ring to fail
  against, and nothing in a sealed column marks it as ciphertext (by design, engine/encryption.go has no
  envelope). Measured: such a worker ends the run FAILED on the checksum chain, or DONE with
  `--disable-checksum-verification`, exactly as before this change.

- **SIGTERM drains before it cancels, and a run cut off by shutdown is released, never failed.** (cleat#2285)

  The signal handler cancelled the worker's context at once. Every in-flight durable wait was aborted and the
  run was written FAILED (`finalize workflow: begin tx: context canceled`), a terminal status nothing
  reclaims, so a rolling deploy lost every run it interrupted. The worker now stops claiming and waits up to
  `--shutdown-grace` (default 20s; Helm `worker.shutdownGrace`) with heartbeats alive; a run that finishes in
  time is finalized normally. What is still running when the grace ends is cancelled and **released** for another
  worker to replay, on every path that ends a run because the worker is going away (the outcome that comes back,
  a finalize or continue-as-new that could not begin, the defer phase). The guest is told to stop rather than
  that a call failed, so a workflow that compensates on error does not run its compensation on a fault that
  never happened.

  **What this does not promise.** A durable call still in flight when the grace ends can run twice: the worker
  does not abort an HTTP call already on the wire, and another worker may replay the step (cleat#2287). A
  genuine failure that lands during shutdown is delayed rather than lost: the run is released and fails again,
  for real, on the worker that picks it up. If your calls run longer than 20s, raise `--shutdown-grace` and the
  orchestrator's kill deadline with it.

  Also changed: `GET /api/admin/drain` no longer completes the drain or stops the worker (it is read-only), and
  `POST /api/admin/drain` is a cordon that does not exit the process. The chart sets
  `terminationGracePeriodSeconds: 60` (was the 30s default), `k8s/deployment.yaml` likewise, and the compose
  files set `stop_grace_period: 60s` (Docker's 10s default would cut the drain off).

- **The audit log no longer drops events silently when the database is slow or down.** (cleat#2168)

  A request that finds the audit buffer full now waits up to 1s for room (`audit_enqueue_wait_ms`), and an
  event whose insert fails is retried with backoff until `audit_retry_deadline_ms` (60s) instead of being
  discarded on the first error. A retry checks by event id that the first attempt did not commit before
  appending, so a lost commit acknowledgement does not record the event twice. What is still given up is
  counted, logged at Error (at most once a second per reason), and reported: the new metric
  `cleat_plugin_events_lost_total{plugin,reason}` (reasons `buffer_full`, `insert_failed`, `shutdown`,
  `shutdown_inflight`, with a Grafana panel), and `/healthz` answers `200` with `"degraded": true, "reason":
  "plugin_unhealthy"` (a reason code only; the endpoint is unauthenticated) for five minutes after a loss (not
  503: a stalled audit table must not restart the worker). Plugin health is computed by a background loop and
  cached, so a probe never runs plugin code. Four workers now drain the buffer, and shutdown drains it for up
  to 10s on a timer that does not wait for a database call the driver will not cancel: what is queued is
  counted `shutdown`, and what is inside such a call is counted `shutdown_inflight` (an upper bound, since it
  may still commit).
  A row's timestamp is now the time of the request rather than of the append, so **chain order (seq) may
  differ from timestamp order**; the chain follows commit order and verifies either way. Anything that polls
  `/audit/events` or `/audit/export` by time can miss a retried row and should follow `seq`. There is still
  no durable spool: a killed process loses what is in its buffer. The five config keys are prefixed
  (`audit_buffer_size`, `audit_workers`, `audit_enqueue_wait_ms`, `audit_retry_deadline_ms`,
  `audit_shutdown_drain_ms`), because the plugin config is one flat object; zero or negative means the
  default, and buffer 1,000,000, 64 workers, enqueue wait 30s, retry deadline 1h and shutdown drain 25s are
  the caps. New public surface: `plugin.Environment.EventsLost`, the metric, and the `/healthz` shape.

- **A worker with no `CLEAT_SECRET_MASTER_KEY` now refuses to start on PostgreSQL and SQL Server when the
  database holds secrets, as it always did on MySQL.** (cleat#2123)

  The startup check read `tenant_secrets` across all tenants, and that read cannot see the table there: on
  PostgreSQL it raised (and the caller treated the error as "cannot tell"), on SQL Server it returned 0. So a
  worker started without the key against a database full of secrets booted normally and failed on the first
  workflow that resolved one, from inside a plugin call, with an error that does not mention keys.

  The check now reads each tenant's rows under that tenant's own context, **suspended tenants included**, and
  runs after the migrations. **A read that fails now refuses to start** rather than passing: with no key and a
  table it cannot read, the worker cannot tell whether it would fail on its first plugin call.

  **Upgrade note.** A deployment that was silently running without the key while holding secrets will now
  refuse to start. That is the check working; set `CLEAT_SECRET_MASTER_KEY` to the key the secrets were sealed
  with.

- **A sharded deployment now honours per-tenant and per-run limit overrides, and says so when it
  can't.** (cleat#1853)

  `ShardedStore` was also missing `GetTenantSettings` and `GetRunLimits`, which all three dialect
  stores implement. Both are reached by a type assertion that returns **with no log at all** on
  failure, so every workflow on a sharded deployment silently got the worker's flag values for
  `WasmInstanceTimeout`, `WasmWallClockCeiling`, `HostRetryBudget` and `MaxWorkflowDuration`,
  regardless of what a tenant or a run had configured.

  **This is not a limit escape.** A tenant's settings are already clamped to the operator's, and a
  run's to its tenant's, so the fallback can only ever be wider than intended, never past the
  operator's ceiling.

  Both now route to the shard that has the answer. `GetRunLimits` routes by workflow ID, like the
  rest of `ShardedStore`. `GetTenantSettings` has no workflow ID to route by — every shard was
  opened for the same tenant — so it tries each shard and uses the first non-empty result, which
  survives an operator having written the override to only one shard (the writer, `cleatctl
  set-tenant-setting`, takes one connection and has no fan-out across shards). A shard that
  genuinely cannot answer now logs a warning naming itself, once per request, instead of nothing.

- **The reaper's reclaim-timeout default was too tight to safely cover a single
  failed-then-retried heartbeat, and an idle worker had no way to detect a
  database stall at all.** After a database stall, every running instance's
  `heartbeat_at` ages past the stale threshold at once; whichever worker's
  reaper reaches the database first after recovery could reclaim a run that is
  still alive, including its own. `engine.DBPinger` gives an otherwise-idle
  worker (nothing in flight, so no heartbeat write to prove liveness with) a
  real liveness signal, and `reapingIsSafe()` now requires both a recent
  confirmed contact-OK and an elapsed grace period since the last recorded
  trouble before trusting a stale `heartbeat_at` as evidence of a dead holder.

  **`--reclaim-timeout`'s derived default changes from `2*heartbeat` (floored
  at 10s) to `heartbeat + 3*dbCallDeadline(heartbeat) + heartbeatRetryInterval(heartbeat)
  + reclaimSlack` (floored at 10s) — about 14.5s at the default 5s
  `--heartbeat`, up from 10s.** This is a wider safety margin, not a
  behaviour anyone has to opt into: the old value undercounted a single
  heartbeat call that fails and is retried. A real network-level stall (not
  just a slow-but-reachable server) also keeps a failing call blocked until
  the stall itself clears rather than until its own client-side deadline —
  measured directly against a real PostgreSQL container under `docker
  pause` — so the invariant also accounts for the wait before that retry is
  even issued, which at `--heartbeat` below one second gets no faster a
  retry than the worker's own ordinary cadence. Finally, the modeled worst
  case has zero margin at `--heartbeat` >= 4s (the two formulas are
  algebraically identical there), and does not account for the retry
  needing a fresh connection — real and documented on SQL Server, which
  marks a connection bad after a cancelled call whose own cancel-drain also
  fails, exactly what a genuine stall produces — so `reclaimSlack` (a fixed
  1s) covers what the model leaves out rather than widening a term that
  means something else. An explicit `--reclaim-timeout` is unaffected.

  MySQL's `ReapStaleInstances` also now runs inside an explicit transaction —
  under `interpolateParams=true`, the previous autocommit statement could keep
  committing server-side after the caller's context was cancelled, so a
  caller-visible "deadline exceeded" did not mean the reclaim had not
  happened. Postgres and SQL Server were already transactional here.
  cleat#2005.

### Added

- **OAuth login works end to end, and an allowlisted identity gets a real `cleat_sk_...` key —
  which carries FULL TENANT ACCESS.** (cleat#2340)

  Before this, OAuth login did not work anywhere: `/login` completed and the callback returned a
  session token that core auth rejected with 401 everywhere under the default `--require-auth`,
  because `auth.MiddlewareWithMux` reads a Bearer token as an API key and had never heard of
  oauthprovider's private session format. The fix is not a second credential format — it is that
  `finishLogin` now mints a real `admin.tenant_api_keys` row, so `auth`, host binding, revocation
  and the admin API all see an ordinary key. Every request path is unchanged; nothing about how
  any endpoint is called has moved.

  **A key minted this way is not scoped.** `tenant_api_keys` has no role or scope column, so an
  operator who admits an identity to the allowlist is granting that person the same power as any
  other tenant API key: deploying workflow code (`POST /api/definitions`, `/api/versions`),
  reprocessing runs, schedules and plugins, and `/api/admin/*` where it is enabled. **OAuth login
  is operator SSO, and the allowlist is an operator list — add only identities you would hand
  that tenant's API key to.** The owner chose this over adding a role column for 0.3.0, and the
  price of the choice is that the warning has to be where the operator reads it: it prints in
  the usage text of every `cleatctl oauth-allow` invocation and again in the output of `add`.

  A minted key expires at `min(expires_in, 24h)`, defaulting to 24h when the provider reports
  nothing — an IdP that omits `expires_in` must not produce a permanent credential by omission —
  and is tagged `oauth_identity` with the row that admitted it, so removing that row can revoke
  it. The credential is delivered once, in the body of a same-origin response that is not
  cacheable and not framable; it is never put in a URL, a `Location` header or a query string,
  and never in a cookie — a cookie-borne credential would force core auth to accept cookies and
  expose every state-changing endpoint to CSRF.

  `cleatctl oauth-allow list|add|remove <tenant> --provider <p> [--type email|subject]` manages
  the allowlist. `remove` also revokes the live keys that row minted, in the same command: a
  removal that left the credential authenticating until it expired would mean the operator
  removed nothing in practice, and nothing on the deployment would say so. It reports how many
  keys it disabled, because "0" is the number an operator wants to see before walking away.
  Removal finds rows by the matcher's own rule — on the TYPE as well as the value, both compared in
  Go — rather than by the spelling typed, because this table's only writer before the CLI existed
  was a hand-written `INSERT`, and a row that `list` shows but `remove` cannot name is a dead end.
  The type axis is what review caught: the value axis was folded in Go from the start, while the
  type was matched with `identity_type = $3` exactly, so a row stored `' email '` was admitted and
  minted keys while a removal could not see it at all.

  The background loop also soft-disables OAuth-minted keys whose expiry has passed. **That is
  bookkeeping, not enforcement** — `ResolveTenantFromAPIKey` already refuses an expired key at
  read time, on all three dialects, so a worker that never ran the loop would not authenticate
  one. What the sweep keeps true is that `disabled_at IS NULL` keeps meaning "this key
  authenticates" for keys this feature minted, so an operator counting an identity's live keys
  does not count credentials that stopped working when their expiry went by.

  **PostgreSQL only in 0.3.0**, matching `RevokeAPIKey`'s existing dialect limit and the owner's
  decision. `/login` and `/callback` answer 501 with a message naming the limit on MySQL and SQL
  Server rather than half-working, and `cleatctl oauth-allow` refuses there for the same reason.
  MySQL/MSSQL support is a follow-up. Not listed as breaking: OAuth login did not work before
  this, so no deployment loses a capability it had — what changes is that the feature now works,
  and that a deployment which had configured OAuth and admitted everyone no longer does.

  Two things about this were measured rather than assumed, and both changed an implementation
  that read correctly. Design v2 section 7 put the expiry sweep in the plugin, alongside the
  abandoned-login sweep already there; written that way it cannot run at all, because a plugin's
  cross-tenant statement executes under `SET LOCAL ROLE cleat_sweep` and that role holds **no**
  privilege on `admin.tenant_api_keys` — `permission denied for table tenant_api_keys (42501)`,
  every tick, disabling nothing, into a background loop nobody reads. The write moved to the
  worker's own connection, which is the connection that holds the grant, and therefore the same
  side of the boundary `Environment.MintOAuthAPIKey` already sits on. And the plugin's own
  regression test for that sweep was initially blind to its dialect gate: with the gate deleted,
  the host's own off-Postgres refusal left every row untouched, so a rows-only assertion reported
  the mutation green. The test counts host calls now, which is the only thing that separates "this
  loop asked nothing" from "this loop asked and was refused".

- **`--uninstall-plugin` on MySQL: 10 more plugins move from refused to verified.** (cleat#2306
  phase 2)

  `audit-log`, `datadog-export`, `eventstore`, `feature-flags`, `kvstore`, `notifications`,
  `pagerduty-alert`, `rate-limiter`, `slack-notify` and `tenant-quota` join `scheduled-backup` in
  `plugin.provenPluginDialects` for MySQL: the phase-2 sweep
  (`TestUninstallDownChainIsClassifiedOnEveryDialect`,
  `cmd/cleat-worker/a_uninstall_down_chain_is_classified_on_every_dialect_test.go`) found their
  Down chains already clean there, matching cleat-review's original #2290 measurement, and the
  table-driven harness itself is what proves it now for every plugin, on every dialect, rather
  than the one-off test the phase-1 entry above required per plugin. Every other loaded plugin is
  classified too — as `outcomeRecoverable` or `outcomeUnrecoverable` in the same file's
  `knownBrokenPluginDown` — so an unclassified (plugin, dialect) pair fails CI outright instead
  of shipping silent, the same guarantee phase 1 gave `--uninstall-plugin` at the operator
  boundary.

  The harness's recoverable/unrecoverable split is schema-verified, not just exit-code-verified:
  it snapshots the schema after the initial install and compares it (via the new
  `migration/catalogdiff` package) against the schema after a failed Down's follow-up
  `--migrate-only` run, rather than trusting that run's `nil` error. That caught three pairs
  where the follow-up succeeds but the recovered schema is silently missing an object the failed
  Down destroyed — `blobstore`/MySQL (loses the `workflow_blob_refs` table),
  `oauth-provider`/MSSQL (loses `oauth_sessions.nonce`), `webhook-ingest`/MSSQL (loses
  `webhook_events.error_msg`) — found during cleat-review's PR #2346 verification and
  reclassified `outcomeUnrecoverable` before landing, rather than advertised as recoverable via
  `--migrate-only`.

- **`--uninstall-plugin` on SQL Server: 11 more plugins move from refused to verified.** (cleat#2342, cleat#2343, cleat#2367)

  The ten plugins the phase-2 sweep had found clean on MySQL (`audit-log`, `datadog-export`,
  `eventstore`, `feature-flags`, `kvstore`, `notifications`, `pagerduty-alert`, `rate-limiter`,
  `slack-notify`, `tenant-quota`) plus `jobqueue` now join `scheduled-backup` in
  `plugin.provenPluginDialects` for SQL Server. One shared defect had held all eleven back:
  `RunDownMigrations` ran the Down SQL — which drops the table — before dropping the SECURITY POLICY
  that referenced it, so every plugin with a tenant-scoped table failed with Msg 3729 before it ever
  reached a policy drop. `unapplyTenantScoping` now drops the policy first (cleat#2342), and the
  reversal also unregisters the tables from `admin.plugin_tables` (cleat#2343) so
  `admin.drop_tenant` and `admin.grant_plugin_to_tenant` no longer read a stale row naming a table
  the uninstall just dropped.

- **API keys can expire and carry an `oauth_identity`: `admin.tenant_api_keys` gains `expires_at` and `oauth_identity` columns on all three dialects, and an expired key stops authenticating.** (cleat#2352)

  `expires_at` is nullable and `NULL` means "no expiry", so every key created before this migration
  keeps authenticating unchanged. `ResolveTenantFromAPIKey` now rejects an expired key exactly as it
  already rejected a disabled one, on PostgreSQL, MySQL and SQL Server alike. New
  `TenantStore.RevokeAPIKeyByHash` revokes by sha256 hash (Postgres-only, mirroring `RevokeAPIKey`) for
  the OAuth logout path in #2340, which holds only the hash and never the DB-generated key id.
  `cleatctl revoke-api-key` (and `--list`) gain an `EXPIRES` column and distinguish `revoked`/`expired`/
  `active`; the worker's startup key-count now excludes expired and disabled keys. `oauth_identity` is
  added on all three dialects for schema-shape parity (matching the `disabled_at` precedent) and left
  unwired — the #2340 minting path is what populates it. This is the schema/plumbing half of #2340; the
  oauthprovider plugin logic that mints short-lived keys lands separately.

- **`--encryption-key-file-previous`: `cmd/cleat-worker` can hold a previous payload-encryption key alongside the current one, for rolling key rotation.** (cleat#1992, #2308)

  `engine.PayloadEncryption` has supported a two-key ring since before this flag existed
  (`cleatctl reseal-payloads` was already built on it); the worker never exposed it, so rotating
  the key set by `--encryption-key-file` required stopping every worker first. `--encryption-key-file-previous`
  is read-only — every new seal still uses `--encryption-key-file` — and requires
  `--encryption-key-file` to also be set; a worker started with only the previous-key flag now
  refuses to start rather than silently ignoring it. See
  [`docs/how-to/rotate-payload-encryption-key.md`](docs/how-to/rotate-payload-encryption-key.md)
  for the rollout sequence a rolling rotation needs to stay safe, and cleat#2311 for a
  pre-existing gap the sequencing works around rather than closes.

- **`/metrics` is valid Prometheus text again: histograms had doubled label braces and non-cumulative
  buckets, so Prometheus dropped every scrape.** (cleat#2266)

  Every histogram line was written `name_bucket{{a="b"},le="1"}`, and the buckets were per-bucket counts
  with `le="+Inf"` not equal to `_count`. Prometheus rejects a scrape as a whole, so with the bundled
  stack `up` read 0 (`CleatWorkerDown` fired on healthy workers) and no cleat metric was stored, including
  `cleat_db_reachable`. The braces are emitted once, buckets are cumulative and `+Inf` is `_count`, so
  `histogram_quantile` over `cleat_claim_latency_seconds`, `cleat_poll_wait_seconds` and the rest now gives
  real answers. CI runs `promtool check metrics` against what the three booted cluster workers actually serve.

- **`cleatctl quota get|set|list`, the operator surface for `tenant-quota`.** (cleat#2046)

  `quota get --tenant X [--resource R]` reads a tenant's quota row(s); `quota set --tenant X
  --resource R --limit-count N --window-seconds N [--enforce=true|false]` creates or updates
  one; `quota list [--tenant X]` lists rows for one tenant (every dialect) or every tenant
  (Postgres and MySQL — refused on SQL Server, where `tenant_quota`'s row-level security policy
  has no cross-tenant bypass, so an unscoped connection would read back an empty table rather
  than an honest error). All three work on Postgres, MySQL and SQL Server.

  **Stale-write refusal, mirroring `set-tenant-setting`.** `quota set` reads the current row
  first; a concurrent writer's change since that read refuses the write (`409`-shaped, not a
  silent overwrite) rather than clobbering it, and says so with a re-read command.

- **`audit-log` now records who: `user_id` on every row was the empty string, always.** (cleat#1881)

  The identity was already available — `oauth-provider` resolves an OAuth session to an email and
  puts it in request context — but nothing read it. A new neutral `auth.SubjectFromContext`
  (populated by `oauth-provider`, readable by any plugin) closes the gap without one plugin
  importing the other; an unauthenticated request still records an empty `user_id` and is never
  refused over a missing identity.

  **The ordering this depends on is now declared, not inherited from the alphabet.** `audit-log`
  reads context after the request has passed through every plugin wrapped around it, so it only
  sees `oauth-provider`'s value because `"oauth-provider"` happens to sort after `"audit-log"` in
  the tie-break `plugin.Discover()` falls back to when neither plugin declares a relationship.
  Renaming either plugin would have silently reverted `user_id` to always-empty with no test
  failing. A new plugin-contract clause (C14) and guard pin the real registered order instead —
  `plugin.PluginInfo.Requires` was considered and rejected for this, since it makes plugin
  discovery fail outright if the required plugin isn't registered, which is the wrong coupling
  between two independently-optional features.

- **`completed_by` on the workflow object** — the worker that performed the terminal write.
  `assigned_to` is a *lease*, not an audit field: every terminal write clears it while fencing on
  it, so it is blank on every finished run and cannot answer "which worker ran this" after the
  fact. Measured on a live database, `assigned_to` was blank on 185 of 185 terminal runs.
  (cleat#1118)

  **Schema change:** `workflow_instances` gains a nullable `completed_by`. `finalize_workflow_status`
  is re-emitted to record it, in its `done` and `failed` branches; the `ready` branch deliberately
  does not, because that run goes back on the queue and recording there would name whoever yielded.

  Returned by both read paths — `GET /api/workflows/:id` and the workflow listing.

  **Nothing is backfilled.** The column is NULL on every row written before the migration, and on
  any run that reached a terminal state without ever being claimed — no worker ran it. A run
  terminated through its *defer phase* names the worker that ran the defer phase rather than the
  workflow body: that transition clears the lease deliberately, to fence the old owner out.

- **`allowed_signals` can be set.** `GET` and `PUT
  /api/workflows/{id}/allowed-signals` read and replace the list
  `--require-signal-auth` checks a caller against, backed by
  `WorkflowStore.SetAllowedSignalCallers` on all three dialects. Until now
  nothing in cleat could write that column, so 0.2.0's note below — that the
  flag denied every signal with no supported remedy — described a gap that is
  now closed.

  `PUT` replaces the whole list; send it without a caller to revoke, or `[]` to
  clear. Both verbs are scoped to the calling tenant, and a workflow belonging
  to another tenant answers `404` rather than `403`, so the endpoint cannot be
  used to find out which ids exist.

  **`--require-signal-auth` still defaults to `false`.** Every workflow starts
  with an empty list and nothing sets one at start time, so enabling the flag
  denies every signal until callers are granted per workflow. Grant first, then
  enable. See `docs/reference/worker-config.md`.

- **An operator can resolve a call left ambiguous by a crash.** `POST
  /api/admin/instances/{id}/steps/{step}/resolve`, with `X-Confirm:
  resolve-step` and `{"response": "..."}`, records an outcome for a durable
  call that was in flight when the process died.

  Such a call leaves a pending row, and replay reports it as `[AMBIGUOUS]` and
  says to check the external service before retrying — with nowhere to put the
  answer. An `AmbiguityResolver` could supply one, but the resolve path returns
  immediately when none is configured, which is most deployments, so the
  workflow reported the same ambiguity on every replay forever.

  The response is written to the event as though the call had returned it,
  because that is what replay has to see. What keeps it honest is the new
  `resolved_by` field, written to the same row in the same statement: the
  outcome is usable by replay and permanently marked as **asserted by an
  operator rather than observed**. The row must still be pending, so an
  operator racing a worker cannot overwrite a real result — whoever writes
  first wins. IMPROVEMENT-PLAN §1.4 phase F.

- **An operator can re-replay a stopped workflow.** `POST
  /api/admin/instances/{id}/re-replay`, with `X-Confirm: re-replay` and
  `{"generation": N}`, returns a `failed`, `terminated` or `dead_lettered`
  workflow to `ready`: the claim, heartbeat and error fields are cleared and
  the generation is bumped, so a stale worker's late write cannot land. History
  is **kept** — the workflow resumes from what it recorded rather than starting
  over. The non-terminal statuses are refused because the dispatcher owns them.

  Re-replay refuses a workflow whose history holds an unresolved ambiguous
  call, and names the step: replaying one stops again in the same place for the
  same reason, so it points at the resolve endpoint above instead. This was the
  last of the three admin operations that was a stub returning
  `not implemented` on all three dialects. IMPROVEMENT-PLAN §3.20.

- **`GET /api/workflows/{id}/history` reports `err_code` and `resolved_by` per
  event.** `err_code` is how the caller classified a failed call — the
  `ErrorCode` a `ServiceCaller` supplied through `CleatError` — recorded at the
  time of the failure, where history previously collapsed the whole
  classification to a single retryable-or-not bit. Its vocabulary is the one
  `workflow_instances.error_code` already stores, so one operator query matches
  in both tables.

  It is for reading, not for deciding: `err_non_retryable` stays authoritative
  for retry behaviour, deliberately. The two can legitimately disagree, because
  the guest's own retry policy travels across the ABI — and deriving
  retryability from the class instead would let an upgrade change the retry
  behaviour of workflows already in flight, which is the determinism bug §2.35
  exists to prevent. Both fields survive history compaction.
  IMPROVEMENT-PLAN §2.35.

### Changed

### Fixed

- **Tier 1 Gate ran 8 of `tiers.yaml`'s 12 declared packages; `./monitoring/...`, `./tests/integrity/...`,
  `./tests/upgrade/...` and `./tests/crash/...` ran under no tier-1 gate at all.** (cleat#2085)

  `scripts/tier-gate.sh` read each `tier1.*` list with its own hand-rolled `awk`, and four of those
  patterns ended their block at the first line that was not a `- ` entry — which is what a comment
  line is. `tier1.packages` carries a five-line comment immediately before `./monitoring/...`
  (`tiers.yaml` says those four were added 2026-09-05), so the extraction stopped there and
  returned 8 of 12. The two counters that existed to catch exactly this, `NPKG` and `NDECL`, were
  the same pattern written twice, so they agreed at 8 == 8 and the sanity check confirmed the short
  read it was there to detect.

  The whole of §2a2 was dead as a consequence: it guards on `./tests/crash/...` being listed, using
  that same truncated extraction, so the `CLEAT_CRASH_DB` precondition never fired. Measured on one
  machine in one shell with `CLEAT_CRASH_DB` unset — the old extraction reports "does not fire" and
  the new one fails the gate, which is what that block has always said it does.

  Every `tier1.*` read now comes from one PyYAML parse, the same parser and the same key
  `scripts/check-required-contexts.py` already read — that script returned 12 while the gate
  returned 8, and nothing compared them. The parse fails closed with its own exit status `2` (it
  could not establish what was being measured, which is not a finding about the tree), and the
  package count is cross-checked against a deliberately different line-range scan that *can*
  disagree with it. `pip install pyyaml` is added to both tier-1 jobs for the same reason: a gate
  that cannot read its own manifest must not report a green.

- **`RunDownMigrations` now reports every table it un-scoped, including declaration-only migrations.** (cleat#2367 follow-up)

  A declaration-only migration (a `TenantScoped` list with no `Up`/`Down` — `kvstore` v2's shape,
  cleat#1277) still un-scopes its tables on reversal, but the code path that untracked it never
  appended `m.TenantScoped` to the result's `TenantScopedTables`, so `--uninstall-plugin`'s
  un-scope report under-counted for every plugin with such a migration. It now records them the
  same way a DDL migration's tables are.

- **A busy MySQL or SQL Server worker no longer drops events: adaptive batch flushing is PostgreSQL-only.** (cleat#2348)

  The batch writer's fence check and INSERT are PostgreSQL SQL (`set_config`, `$1::jsonb`, `jsonb_populate_recordset`,
  `ON CONFLICT`). Batch mode is on by default and is entered on the step rate alone (above `--batch-flush-enter-rate`,
  default 500 steps/sec), on every driver. Measured against the real worker on MySQL 8.4 and SQL Server 2022: every event
  routed through it failed (`Error 1305 ... set_config does not exist`; `'set_config' is not a recognized built-in function
  name`), was retried for the whole flush retry window (750 ms by default) and then dropped, and the run carried on, so
  history came up short with only an `adaptive flush failed` ERROR line to say so. On MySQL under default settings and
  1,500 fast workflows it entered batch mode at ~1,180 steps/sec and logged ~4,400 failed flushes for ~4,500 steps; on SQL
  Server it also flapped in and out of batch mode (55 transitions in one 200-workflow run). Runs held open mid-flight showed
  11 of 40 events missing on SQL Server and every event after entry missing on MySQL. Earlier builds did this on those two
  drivers whenever a worker crossed the rate.

  Those two drivers now always flush each step directly (`Engine.getAdaptiveFlusher` refuses the batch path for a MySQL or
  SQL Server store, and the worker does not build the flusher registry or open its connection pool for them, so the
  connection census drops by `--batch-flush-max-connections` on those drivers). The worker logs one INFO line at startup,
  `adaptive batch flushing is PostgreSQL-only: ...`, unless batching was already disabled. `--batch-flush-*` flags have
  no effect on those drivers. PostgreSQL is unchanged. Real-database tests on all three dialects
  (`TestAWorkerAboveTheEnterRateKeepsPersistingEveryEvent`, with PostgreSQL as the control that must use the batch writer)
  and a source scan that fails when a store implementing `perStepEventFlusher` is not named in the gate.

- **The fullstack template's page works: `make web` serves it through a same-origin proxy that holds the API key.** (cleat#2307)

  The page called the worker directly, which cannot work: the worker sends no CORS headers, so a browser refuses
  the calls from any other origin, and the worker requires a key that a page must never hold. The template now
  ships `proxy/main.go` (standard library only, run by `make web`, on `http://127.0.0.1:3000`): it serves the page
  and forwards exactly two calls, `POST /api/workflows/my-fullstack-app/start` and
  `GET /api/workflows/{id}/query?key=status`, adding the key from `CLEAT_API_KEY` or the file named by
  `CLEAT_API_KEY_FILE` (the file wins; with neither it refuses to start). Every other path is a 404 and every
  other method a 405; the browser's `Authorization` and `Cookie` are dropped, upstream `Set-Cookie` and every
  response header but `Content-Type` are dropped (and that is served as JSON or plain text, never HTML, under a sandbox CSP), redirects are not followed, and the key is never logged. It
  listens on loopback by default (any other address needs `-allow-remote`), serves the page's script as its own
  file so the page needs no inline script, refuses an oversized body before calling the worker, and while it
  listens on loopback it refuses a foreign `Origin` (403), a non-JSON `POST` (415)
  and a non-loopback `Host` (421, the DNS-rebinding case). The template's CI test now runs `make web` and drives
  the page's calls through it to `complete`, and asserts each of those refusals and that the key appears in no
  response and no log line. Worker-side CORS is not added.

- **`runDueBackups` advanced `next_run_at` from inside the due-rows scan loop, on the same
  transaction while its own result set was still open.** (cleat#2291)

  On PostgreSQL the second statement failed outright ("there is already a query being processed
  on this connection"), leaving `next_run_at` unadvanced, so the config stayed due and a later
  poll (or a concurrent worker) could dispatch it again. On MySQL the failed statement poisoned
  the connection ("driver: bad connection"), and since that error was only logged, the config
  was fired anyway on every single poll — never advancing, dispatching every ~60s indefinitely.
  The advance now runs after the due-rows cursor closes, and its error is no longer just logged:
  a config whose advance fails is dropped from that poll's dispatch rather than fired blind.

  On PostgreSQL specifically, an isolated per-config failure also used to abort the *whole*
  claim transaction — unlike MySQL and SQL Server, where a single statement error leaves the
  transaction usable, Postgres marks the entire transaction aborted, so one bad config's
  `UPDATE` silently took every *other* due config in that poll down with it too. The advance now
  runs under a `SAVEPOINT` on Postgres, rolled back on error, so a failing config no longer
  blocks its siblings.

  `executeScheduledBackup` no longer recomputes and overwrites `next_run_at`/`last_run_at` after
  a backup finishes — the claim transaction above is now the only place either column is
  written. Previously, a manual "run now" (`cleatctl backup-run`, which just sets
  `next_run_at = now()`) issued while a scheduled backup was still in flight could have its
  `next_run_at` clobbered by that backup's own completion-time write, silently dropping the
  manual trigger; measured losing it on PostgreSQL. One consequence: `LAST_RUN_AT` in
  `cleatctl backup-list`'s output now means when the backup was *dispatched* (claimed), not when
  it *completed* — check `backup-history` for completion status and timing.

- **The migration runners no longer race database/sql over their pinned connection.** (cleat#2215)

  A migration whose context ended mid-transaction (a test or a library caller that passes a deadline or
  cancellable context to the runner, or a lock wait that outlasted it) could panic with a nil pointer
  dereference in `Runner.session`'s release: database/sql starts a goroutine for every transaction begun on a
  cancellable context and, when the context ends, closes the pinned `*sql.Conn` from that goroutine while the
  runner is still using it to `RESET` its session settings and unlock. It is a nanosecond window
  (`Conn.grabConn` checks `done`, then takes the lock), so it showed up in CI under load and twice ejected a PR
  from the merge queue. The worker's own `--migrate-only` is not a trigger: its context has no deadline and the
  signal handler is installed after that mode exits, so SIGTERM ends the process outright (exit 143).

  The cancellation does not need a driver without session-reset hooks: with lib/pq 1.12.3, which has them, the
  cancel watcher marks the connection bad, so the async `Rollback` returns `driver.ErrBadConn` and database/sql
  closes the pinned connection from that goroutine all the same. A fake driver copying that behaviour panicked
  10, 6 and 6 times per 4.8M iterations on the old pattern and never on the new one. Migration transactions are now begun on a context the
  run's context cannot cancel (`internal/pinnedtx`); statements inside them still take that context, so a
  blocked statement is cancelled as before and the runner's own `Rollback` ends the transaction. The wait for a
  lock is still bounded by `lock_timeout` on PostgreSQL and by `GET_LOCK`/`sp_getapplock` (15 minutes) on MySQL
  and SQL Server; nothing that was bounded became unbounded. The same change covers plugin migrations.

- **The fullstack template's documented path reaches a `done` run.** (cleat#2067)

  Re-measured on `develop` on a stock `postgres:16`: of the six breaks in the issue, the superuser worker, the
  silent `make deploy` and the missing entry point had already been fixed by other changes, and three were not.
  Fixed here, in `cmd/cleat/templates/fullstack/`:
  - **The first run ended `failed`.** `SubmitOrder` called `http.fetch` on `https://example.invalid/validate`, which
    the egress policy refuses, and a comment said the failure dead-letters (it does not: the run ends `failed`; only
    a durable call that exhausts its retries dead-letters). The workflow now validates its input and waits three
    durable seconds where your payment call goes, so the first run finishes `done` and `charging` is visible to a
    poller. The README shows the `DurableCall` that replaces the sleep.
  - **The README's rate-limiter warning was stale.** `db` mode with no database refuses to start (cleat#1581); it
    no longer "warns and falls back to `memory`". The README now says what to look for
    (`rate-limiter: initialized mode=db`).
  - **The published-state route was wrong.** The README, `web/index.html` and a comment named
    `GET /api/workflows/{id}/state`, which does not exist (404); it is `/query?key=`. `web/index.html` also cannot call
    the worker as a file (the worker sends no CORS headers; cleat#2307) and says so.
  - `docker-compose.yml`: the host ports (`CLEAT_PG_PORT`, `CLEAT_API_PORT`) and the worker image
    (`CLEAT_WORKER_IMAGE`, for the days before a release has published `ghcr.io/cleat-team/cleat-worker`) can be
    overridden, and the obsolete `version:` key, which made every `docker compose` command warn, is gone from all
    three templates.

  Still open: the image is not on ghcr until a release publishes it (cleat#2064 added the step; `v0.2.0` predates it).

  The template's CI test no longer steps around any of this: it builds the repository's Dockerfile and runs the
  scaffold's own `make up`, `make logs`, `make deploy` and `make run` against its own `docker-compose.yml` (only the
  image and the host ports substituted), asserts the run ends `done` with `status` = `complete`, and runs the
  scaffold's own `go test ./...` (whose `SubmitOrder` test now advances the simulated clock; the first draft hung on
  the durable sleep). Each of the superuser worker, a `make deploy` with no database, the failing placeholder, a
  missing `--plugin-config` and a `/state` route in the README was reinstated one at a time and fails it.

- **`oauth-provider` builds an identity provider's EC signing key with `ecdsa.ParseUncompressedPublicKey`.** (cleat#2300)

  `parseJWK` made the key by setting `X` and `Y` on an `ecdsa.PublicKey` and calling `IsOnCurve`, which Go 1.26
  deprecates in favour of the parse function (the linter reported it once the toolchain moved to 1.27, cleat#2216).
  Behaviour is unchanged for every key that was accepted or refused before: a coordinate is still read as a number
  (a stripped or zero-padded one is accepted, since some providers send those), and one that does not fit the curve
  is refused with the existing `EC point is not on <curve>` message. The new function also refuses the point at
  infinity. Nothing else in the plugin changed.

- **`--require-host-match` now boots and serves as the role a deployment runs as (cleat#2258).**
  The boot check counted `tenant_domains`, and every authenticated request looked its Host up in
  it, both on a connection that carried no tenant. As `cleat_app` on PostgreSQL the count raised
  `cleat.tenant_id is not set` and the worker exited; on SQL Server the security policy filtered
  every row, so the worker refused with "tenant_domains is empty" while a domain was registered.
  Both reads now run under the tenant they are about, and the boot check counts across every
  tenant (suspended ones included). It still refuses when no domain is registered, and a Host
  another tenant owns is still answered exactly as an unregistered one. MySQL, which is a
  database per tenant, was not affected.

- **`GET /api/workflows/{id}/stream` answered 500 "streaming not supported by this server" on every default build.** (cleat#2254)

  Every plugin middleware wraps the core mux, and the audit-log's response-writer wrapper embedded
  `http.ResponseWriter` without a `Flush()`, so every handler behind it that asks for an
  `http.Flusher` was refused: the workflow stream route, eventstore's SSE route and the audit NDJSON
  export. The wrappers in audit-log, tenant-quota and backendkit now pass `Flush` and `Unwrap` through.
  A test serves a real request through the real plugin middleware chain, and another fails the build
  for any type that embeds `http.ResponseWriter` without both methods. The stream tests never met a
  wrapper before, because they call the handler directly with a recorder that has a `Flush`.

- **Write-ahead call intent now works on a sharded deployment, and an operator can resolve an
  ambiguous call there.** (cleat#1778)

  `ShardedStore` implemented `WorkflowStore` and not the two call-intent interfaces, so on a
  sharded worker:

  - Declaring any operation in `--write-ahead-intent-ops` made that operation **fail outright**.
    The engine refuses rather than downgrading to at-least-once — deliberately, since a
    durability guarantee that is configured, believed and absent is the failure this feature
    exists to remove — so the call was not dispatched and the error named the store.
  - `ResolveStep`, the documented way out of an ambiguous call, answered
    `store *engine.ShardedStore cannot resolve call intents`. An operator holding an answer from
    the external service had no way to record it.

  All three intent methods now route to the shard that owns the workflow, like every other
  per-workflow operation. The pending row, its completion, the replay that reports it ambiguous
  and the operator's resolution all land in the same database.

  **Who is affected: sharded deployments that declared a write-ahead operation.** Unsharded
  deployments are unchanged — the three dialect stores always implemented these methods. A shard
  whose store cannot honour the guarantee still fails loudly, and now names the shard.

- **Closing a workflow left concurrency slots and sticky-worker assignments
  held until their TTL.** `releaseWorkflowResources` runs the two best-effort
  cleanups that follow every commit taking a workflow out of the runnable set.
  Two paths committed such a transition without it:

  - `MySQLStore.TerminateWorkflow` execed its `UPDATE` and returned, where
    PostgreSQL and SQL Server both released. One slot per terminated workflow,
    on a tier-1 dialect (IMPROVEMENT-PLAN §3.76).
  - `enforceParentClosePolicy`'s TERMINATE arm failed every child of a closing
    parent and released nothing, **on all three dialects** — so one closing
    parent stranded a slot per child (IMPROVEMENT-PLAN §3.80).

  Bounded rather than leaked: `concurrency_keys.expires_at` is `NOT NULL` and
  the reaper deletes expired rows, so the slots freed themselves at the key's
  TTL. They freed themselves silently, with every workflow queued on those keys
  waiting out the window for nothing.

- **The reaper can no longer be fooled into reclaiming a live run by a
  whole-fleet database stall, only by a genuinely dead worker.** #2166
  covers a worker that itself observed database trouble; this covers the
  complementary gap — a fleet-wide stall silences heartbeat *writes* while
  reads keep working, so every running row ages past the reclaim threshold
  together, and whichever worker's reaper reaches the database first after
  recovery reclaims runs that are still alive, including its own, with no
  trouble ever recorded on its own side.

  A new optional `DBStallDetector` capability (implemented on all three
  dialect stores) reports the shape of the currently-stale set: how many
  running rows have missed at least one heartbeat, how many distinct
  workers they belong to, and whether not even one running row anywhere in
  scope has a heartbeat newer than the detection threshold. The reaper
  suppresses reclaiming for one tick whenever no recent heartbeat has
  landed anywhere, across more than one worker — a single fresh survivor
  anywhere blocks suspicion outright — and keeps suppressing until either
  the stale set genuinely clears or the full reclaim window elapses a
  second time, at which point it reclaims anyway and logs once: a
  persistent stall-shaped set is by then more likely a genuine mass
  failure than a database outage. A sharded deployment evaluates and
  suppresses each shard independently, so one stalled shard cannot pause
  reclaiming on a healthy sibling. If the shape probe itself fails, that
  shard's reclaim is skipped for the tick rather than proceeding
  unsuppressed — a slow or failing read over the very table about to be
  updated is itself stall-shaped, so "could not check" fails closed.

  Detection deliberately uses a **shorter** threshold than reclaim
  eligibility itself: gating suspicion on the same window `reclaimAfter()`
  reclaims at would miss a fleet stall lasting somewhat less than that
  window, because individual rows cross it staggered rather than all at
  once, and each gets reclaimed the instant it does — precisely the harm
  this exists to prevent. **Full protection holds for stalls up to about
  23s at the default `--heartbeat` (detection latency plus the reclaim
  window), degrading to none by about 33s** (one more reaper tick, the
  worst case for when the stall is first observed) — see
  `stallProtectionLower`/`stallProtectionUpper` in `cmd/cleat-worker`.
  Suppression is sticky once an episode opens: a tick where one worker's
  heartbeat lands first — un-suspecting the shape while its siblings are
  still individually stale — keeps suppressing on the same episode clock
  rather than releasing the laggards on that survivor's heartbeat alone.
  This protection is per-episode, not per-row: a reaper that never
  observed the stall's opening tick has no episode to be sticky about, and
  can still reclaim a laggard within about one heartbeat retry interval
  plus reconnect time of one worker's heartbeat landing while its
  siblings' have not — the gap between one worker's recovery and the rest
  is not itself modeled here.

  **Worst case, a genuinely dead worker's run now takes up to about 39s to
  reclaim at the default `--heartbeat`** (twice the ~14.5s reclaim window
  plus one reaper tick), up from that window alone, if its discovery
  happens to coincide with an unrelated fleet-wide stall being suppressed.
  New metric `cleat_suspected_db_stall_total`, labeled by shard, counts
  every tick this suppression fires. cleat#2006.

- **`ReapStaleInstances` truncated its reclaim timeout to whole seconds on
  all three dialects, halving #2166's 1s `reclaimSlack` at the default
  ~14.5s `--reclaim-timeout`** (PG: `"%d seconds"` over
  `int(timeout.Seconds())`; MySQL: `INTERVAL ? SECOND` over `int(...)`;
  MSSQL: `DATEADD(SECOND, ...)` over `int(...)`). At the default, a row
  actually became reclaimable at 14s rather than 14.5s; at `--heartbeat
  2.9s` (R=10.9s), only 0.1s of the documented slack remained. #2180 fixed
  the same truncation in `StaleSetShape` only, so the stall detector's
  `Stale` count (millisecond-precise) and the reap statement it feeds
  (second-truncated) could disagree about which rows were reclaimable, up
  to just under a second apart. Now millisecond-precise (microsecond on
  MySQL) on all three, matching `StaleSetShape`. cleat#2189.

- **A crash or rolling deploy between AwaitChild's (or AwaitPromise's, or
  AwaitAllChildren's) pending write and its completing write could
  permanently FAIL the parent with a step-N checksum mismatch on replay.**
  (cleat#2333)

  All three suspend on a step with a "pending" event holding nothing, then
  write a second, completing event to the SAME step once the real outcome
  is known. Every dialect's completing write was an unconditional
  INSERT/UPSERT with no guard distinguishing "complete this still-pending
  row" from "silently re-accept a stray duplicate" — so a retried pending
  write, replayed after the real completion had already landed and been
  checksummed, would overwrite it and desync the chain `VerifyWorkflowEvents`
  recomputes on every replay-with-history.

  Each dialect's completing write is now restricted to rows that are still
  genuinely pending (`event_type IN ('await_child','await_promise',
  'await_all_children')` and `response`/`error`/`promise_result`/
  `promise_error` all `NULL`): a `WHERE` clause on Postgres's
  `DO UPDATE`, per-column `IF()` guards on MySQL's
  `ON DUPLICATE KEY UPDATE` (which has no `WHERE`), and MSSQL's
  `INSERT ... SELECT` rewritten as a `MERGE` with a `WHEN MATCHED` guard.

  Two related gaps surfaced while fixing this and are fixed alongside it:
  MySQL's INSERT was missing `payload_encoding` from its column list
  outright, and none of the six completing-write sites ever transitioned
  `event_type` from `'await_promise'` to `'promise_resolved'`/
  `'promise_rejected'` — a pre-existing bug independent of the crash
  scenario, since `AwaitPromise`'s own replay branches on that column to
  decide whether to trust history or re-check the promise store. Fixing the
  transition also closes a residual raised in review: `PromiseResult`/
  `PromiseError` have no non-empty guarantee the way `AwaitChild`'s
  `Response` does, so a promise resolved or rejected with the empty string
  is column-for-column identical to a still-pending row — but once
  `event_type` correctly leaves the pending set, the row is immutable
  regardless of what those columns hold.

  `AwaitChild` has the same residual on its error side, with no comparable
  escape hatch: its `event_type` never transitions between pending and
  complete, both writes use `EventTypeAwaitChild`. `ForceFail` validates
  `workflowID`/`generation`/`operator`/`errorCode` but never `errorMsg`, so
  an operator can force-fail a child with an empty message; that reaches
  the completing write as `Err == ""`, column-identical on both `response`
  and `error` to the pending row it completes. A new `nonEmptyChildError`
  helper substitutes a sentinel message whenever a failed or dead-lettered
  child's error would otherwise be empty, closing the gap the same way
  `COALESCE(result, '{}')` already does for a done child's result.

- **`GET /oauth/{provider}/login` accepted any `?tenant_id=` from any host, so with
  `--require-host-match` set an anonymous caller could start a login against a tenant
  whose host they were not on.** (cleat#2340)

  cleat#2319 added `/login` to `pluginAuthExemptPatterns` so an anonymous browser could
  start a login at all: the auth middleware refused it with 401, because a browser
  arriving at `/login` has no cleat credential to present. That list is shared, and
  `auth.HostBindingMiddlewareWithMux` is handed it as its `publicPatterns`
  (`cmd/cleat-worker/main.go`) — where a listed route is a **skip**, not an additional
  check: host binding returns before it has looked at the request's Host. So exempting
  the route did not merely let an unauthenticated request through, it removed the host
  check from the one route that both chooses its own tenant from a request parameter and
  mints a credential.

  `handleLogin` now performs that comparison itself, against
  `plugin.Environment.HostResolver`, using the same `auth.NormalizeHost` the middleware
  uses. A tenant that does not own the request's host is refused with `400`, before any
  redirect is constructed. A worker with `--require-host-match` set but no resolver
  refuses with `500` rather than reading "cannot check" as "check passed", as does a
  resolver that returns an error. The check is conditional on `--require-host-match`,
  which defaults to off, so a deployment that does not set it behaves exactly as before.

  `/callback` deliberately does not carry this check: its tenant comes from the `state`
  row it looks up, not from a request parameter, so there is no caller-chosen tenant for
  a host check to disagree with — the gap was specifically `?tenant_id=`, which only
  `/login` takes. Binding the callback's `state` to the browser with a CSRF cookie is a
  separate, later piece of cleat#2340 and is not part of this change.

- **An abandoned OAuth login left its `oauth_sessions` row behind forever.** (cleat#2340)

  `handleLogin` writes a row when a login starts and `handleCallback` completes it. One
  that is never completed — the tab is closed, the identity provider refuses, the user
  returns after the 5-minute PKCE window — leaves a row whose `token_hash` is still
  `NULL`, and nothing in the plugin ever touched that row again. The row count is driven
  by how many logins are *started*, which no operator controls, so it grew without bound.

  A background sweep now deletes rows that are both `token_hash IS NULL` and past
  `expires_at`, every 5 minutes. `token_hash IS NULL` is the discriminator rather than
  `expires_at` alone, because a *completed* session's row also goes past its expiry once
  the session lapses, and that row must not be swept here: session expiry is enforced by
  reading `expires_at` on each request, not by deleting the row, which leaves a completed
  row readable after it expires for anything that later needs it. The sweep runs on all
  three dialects and is a no-op on MySQL and SQL Server, where `/login` refuses before a
  row is ever written.

## [0.2.0] - 2026-08-10

### UPGRADE NOTES — breaking

- **SQL Server 2022 is now the minimum.** The `payload` columns use
  `ISJSON(payload, VALUE)`, whose second argument requires 2022, so that they
  payload columns accept the JSON scalars PostgreSQL and MySQL have always
  accepted — without it, `DeliverSignal` and `CreateUpdateRequest` failed on
  any SQL Server built from the shipped schema. `README.md` and
  `docs/reference/database-backends.md` previously said 2017+; nothing has ever
  tested below 2022.
- **`--require-signal-auth` now defaults to `false`.** It gates a check that
  reads `workflow_instances.allowed_signals`, and nothing in cleat can write
  that column — no store method, no API endpoint, no CLI verb, no SDK call. The
  check denies when the list is empty, so with the flag on by default every
  cross-workflow signal, every plugin-originated signal and every external HTTP
  signal was denied, and the documented remedy (add `"*"` to `allowed_signals`)
  could not be carried out. A deployment that wants the old behaviour can pass
  `--require-signal-auth=true`, but should know that it denies every signal.
  The default goes back to `true` when there is a way to populate the list.

- **A deploy no longer overwrites a workflow definition owned by another
  tenant; it fails instead.** `workflow_defs` is keyed by `(name, version)`
  with no tenant in the key, and all three backends upserted on that key — so
  the second tenant to deploy a given name silently replaced the first
  tenant's WASM bytes, and the first tenant's workflows then executed the
  second tenant's code. `DeployWorkflowDef` now records the deploying tenant
  and refuses to write over a definition that belongs to someone else,
  returning an error wrapping `engine.ErrWorkflowDefOwnedByAnotherTenant`.

  Who this breaks: a multi-tenant deployment in which two tenants deploy the
  same definition name. That previously "worked" in the sense that one row
  survived and served both; it now fails for whichever tenant does not own the
  name. If you were relying on one shared definition across tenants, deploy it
  as the default tenant (`00000000-0000-0000-0000-000000000000`) and do not
  redeploy it as a specific tenant — a definition owned by the default tenant
  stays readable by every tenant, which is what this table's PostgreSQL RLS
  policy has always allowed.

  What upgrades cleanly: every definition in an existing database is owned by
  the default tenant, because `PostgresStore` hardcoded that value and
  `MSSQLStore`'s `MERGE` omitted the column. Such a definition is *adopted* by
  the first tenant that redeploys it, so ordinary redeploys keep working and
  ownership takes effect from then on. Until a definition has been redeployed
  once, a tenant other than its creator can still take it over.

  This does not make two tenants able to hold the same name — that needs the
  tenant in the primary key, and with it three foreign keys per dialect. The
  name remains a global namespace; squatting one is now loud instead of
  silent. IMPROVEMENT-PLAN §3.12.

  **Everything above in this entry was superseded by "Workflow definition
  names are now per-tenant" under [0.3.0] above (§3.77, D7), not just the
  shared-definition advice.** Definition names are per-tenant now, so: a
  deploy no longer refuses a name another tenant holds
  (`engine.ErrWorkflowDefOwnedByAnotherTenant` is removed, and a deploy
  returns no `409` for this at all -- there is no conflict to report, per the
  [0.3.0] entry); the adoption window is gone (`canAdoptDef` was deleted in
  the same change, so a tenant other than a definition's creator can no
  longer take it over, adopted or not); the default-tenant RLS exemption is
  gone (`tenant_id = cleat.assert_tenant_set() OR tenant_id = '00000000-...'`
  lost its `OR` clause, so the shared-definition advice under "Who this
  breaks" above no longer works on any dialect); and the primary key already
  carries `tenant_id` -- `workflow_defs`' PK is `(tenant_id, name, version)`
  on both PostgreSQL (`migrations/postgres/001_schema.sql:975`) and SQL
  Server (`migrations/mssql/001_schema.sql:512`), so "the name remains a
  global namespace" above is also no longer true: two tenants can hold the
  same name today. cleat#2620.

- **Workers now refuse to start on a PostgreSQL connection that bypasses
  row-level security.** Every tenant-scoped table has RLS enabled and FORCEd,
  and for `GetWorkflowByID` and `ListWorkflows` those policies are the only
  tenant isolation there is — neither carries an application-level `tenant_id`
  filter. PostgreSQL never applies RLS to a superuser, so a superuser
  connection returned every tenant's data from those calls. Every
  configuration previously shipped connected as one.

  With `--require-auth` (default true), a worker whose `--db` role is a
  superuser, has `BYPASSRLS`, or owns the tables without `FORCE` will now log
  the reason and exit rather than serve traffic it cannot isolate.

  To upgrade:

  1. Give the engine a `cleat_app` role with what it needs — no ownership, no
     DDL. 0.2.0 applied this as a numbered migration, which the 0.3.0 rebaseline
     absorbed into the schema baseline (cleat#2416).
  2. Give it a password: `ALTER ROLE cleat_app LOGIN PASSWORD '...';` That
     migration deliberately did not, so no credential ever lived in the
     repository. (`docker-compose.cluster.yml` does this from
     `CLEAT_APP_PASSWORD` via `deploy/postgres/900-app-role.sh`, but
     `docker-entrypoint-initdb.d` only runs on a *first* initialisation, so an
     existing deployment must run it by hand.)
  3. Point `--db` at `cleat_app`, and pass the previous owner DSN as
     `--migrate-db` — migrations need DDL rights that `cleat_app` does not
     have. `--migrate-db` defaults to `--db`.

  `--rls-check=off` restores the old behaviour for a single-tenant deployment
  that does not want this. `--rls-check=require` refuses regardless of
  `--require-auth`.

- **The root `schema.sql` has been deleted.** `migrations/postgres/` is the
  only schema source. The deleted file was a second, hand-maintained copy that
  had drifted into a strict subset: no `finalize_workflow_status` (which the
  engine calls on every workflow completion, with no fallback), no RLS
  policies, and no `admin.tenants`. A database built from it could not complete
  a workflow. Apply every file in `migrations/postgres/` in lexical order.

- **`docker-compose.cluster.yml` mount layout changed.** `migrations/postgres`
  is now mounted read-only at `/opt/cleat/migrations` and applied by
  `deploy/postgres/100-apply-migrations.sh`; `deploy/postgres` is
  `/docker-entrypoint-initdb.d`. Deployments that copied the old volume block
  must update it.

- **`DURABLE_TEST_DB` is renamed to `CLEAT_TEST_DB`.** The old name still works
  and warns.

- **`engine/testutil.TestDB` now fails instead of skipping** when a DSN is
  configured for its dialect but cannot be reached. Asking for a database and
  not getting one is a broken configuration, not an absent one — this is how a
  CI job stayed green for months without ever connecting. With no DSN
  configured it still skips.

### Added
- Engine test coverage for WASM backends (wasmtime, wazero) exceeding 40%
- Integration tests for MySQL and MSSQL store backends
- Unit tests for SignalWorkflow, DurableScheduleInvoke, and RegisterUpdateHandler
- WasmDiskCache and in-memory WASM cache unit tests
- CGO dispatch layer unit tests for component_cgo.go
- Engine streaming, deferral, dispatch, and callbacks unit tests
- Mock-DB coverage for WorkflowLoader DB methods
- Multi-backend coverage for MySQL and MSSQL store methods
- Concurrency key and shard error-path tests for ShardedStore
- WASM lock, memory, and scan unit tests
- Plugin loader, migration, events, credentials, and encryption tests
- Engine/app.go comprehensive test suite (22 functions, 100% coverage)
- QueryBuilder and Dialect SQL helper unit tests
- Regression tests for critical-path PostgresStore methods

### Changed
- Project renamed from "durable" to "cleat" across the codebase

### Removed
- TinyGo support for compiling Go workflows to WASM. TinyGo is an
  embedded-systems toolchain and lacked the standard library coverage this
  project needs. The standard Go toolchain targeting `wasip1` (`--target go`)
  is now the only supported way to compile Go workflows to WASM.

### Fixed
- Multi-database CI failures in MySQL and MSSQL integration tests
- Tenant isolation: restore tenant_id filter on GetWorkflowByID
- JSONB handling in PostgreSQL store
- All 54 MySQL integration tests now pass
- MSSQL test container configuration to avoid MCR pull block
- Error message quality improvements for CLI, worker, and engine
- Race condition fixes for concurrent workflow execution
- Wasmtime memory buffer and signal handling fixes
- Plugin test failures in manifest and eventtriggers
- Auth middleware and tenant store test repairs
- Project root detection in engine tests
- ABIVersion type comparison in mssql_store_test.go
- Expand fake SQL driver coverage for admin-prefixed queries
- Corrected CompleteWorkflow status assertion from "completed" to "done"
- MySQL test schema TEXT to VARCHAR for assigned_to column
- **`CreateUpdateRequest` rejected ordinary payloads.** A non-JSON update
  payload failed outright on MySQL and SQL Server, and one containing a quote
  or a backslash failed on all three — `workflow_update_requests.payload` never
  received the JSON encoding signals got in the same fix. Both the encode and
  the decode are now shared, so every dialect stores and returns what the
  caller passed in.
- **Workflows could not complete on SQL Server.** `json.Marshal` of a nil map
  returns `null`, not nil, so a workflow with no query handlers wrote the JSON
  value `null` into `query_state` — which PostgreSQL and MySQL accept and the
  shipped SQL Server schema rejects with
  `CHECK (ISJSON(query_state) = 1)`. `CompleteWorkflow`, `FailWorkflow` and
  `ContinueAsNew` all failed there. On the other two dialects the query state
  was silently stored as `null` rather than `{}`.
- **`CreateSchedule` could not create a schedule on SQL Server.**
  `json.RawMessage` binds as `VARBINARY`, so `workflow_schedules.input` was
  written as the binary rendering of the JSON, and the shipped schema's
  `CHECK (ISJSON(input) = 1)` rejected the row. Every scheduled workflow on a
  SQL Server built from `migrations/mssql/001_schema.sql` failed to be
  created. The test schema declared no such constraint, which is why the suite
  never showed it.
- **No `cleat-worker` could start against MySQL either.** The migration runner
  split each file on every `;`, including semicolons inside comments and inside
  stored-procedure bodies, so neither shipped MySQL file could be applied:
  `001_schema.sql` failed with `Error 1064` on a semicolon in a comment, and
  `003_procedures.sql` — which creates `finalize_workflow_status`, the
  procedure the engine calls on every workflow completion with no fallback —
  was cut into fragments and its `DELIMITER` directive sent to the server. A
  worker pointed at a MySQL database whose schema had not been built by hand
  logged the error and exited. Statement splitting is now comment-, string- and
  `DELIMITER`-aware, and `multi-db-ci.yml` runs the migration tests against
  live MySQL and SQL Server.
- No `cleat-worker` could start against PostgreSQL: a session-scoped
  `SET search_path` in the migration files broke the migration runner's own
  bookkeeping, and concurrent workers raced each other's DDL at boot. Both
  migration runners now hold an advisory lock, and the core runner
  schema-qualifies its tracking table.
- The shipped schema created its objects in a schema named after the
  connecting role rather than `public`, because `POSTGRES_USER=cleat` collides
  with a schema `001_schema.sql` creates.
- `ContinueAsNew` had never worked on PostgreSQL (an INSERT listed nine columns
  and supplied eight values).
- `AssignedTo` was overwritten with an empty string on every claim.
- `tenant_id` was not written by `CreatePromise`, `DeliverSignal` or
  `CreateSchedule`, so those rows were invisible to the tenant that created
  them.
- `PollSignal` deleted the signals it read, contradicting its own contract and
  both other backends. It is on the live signaller path.
- The auto-generated startup API key was never created on any PostgreSQL
  deployment: the count query named `tenant_api_keys` unqualified while the
  table is `admin.tenant_api_keys`. With `--require-auth` defaulting to true, a
  fresh cluster had no key and no way in.
- `cleat build` chose its output `.wasm` filename at random, because entry
  points were read from a map in iteration order.
- The `kvstore` and `feature-flags` plugins did not work on MySQL or SQL
  Server: unquoted `key` (a reserved word in both), no `LIMIT` on SQL Server,
  and JSON columns that could be neither read nor written there.

## [0.1.0] - 2026-05-13

### Added
- Durable execution engine with deterministic replay model
- Multi-database support: PostgreSQL, MySQL, SQL Server (MSSQL)
- WASM compilation pipeline (Go to wasip1, TinyGo support)
- 22 built-in plugins (blobstore, event-triggers, feature-flags, kafka-connect,
  llm, notifications, pagerduty-alert, slack-notify, webhook-ingest, and more)
- 5 language SDKs: Go, Rust, Python, Java, AssemblyScript
- Svelte 5 admin dashboard with embedded web UI
- CLI toolchain: build, vet, deploy, versions, schedule
- Prometheus metrics endpoint and OpenTelemetry tracing support
- wazero WASM runtime (pure Go, no CGo required)
- PostgreSQL-backed work queue, timer service, and blob store
- Deterministic replay from event history (Temporal-style model)
- Saga pattern with compensating transactions
- Durable promises for cross-workflow coordination
- Virtual Object (entity workflow) pattern for stateful actors
- Continue-as-new for workflow history compaction
- Heartbeat support for long-running operations
- Server-side retry with configurable backoff policy
- Signal patterns (fire-and-forget, request-response, polling)
- Update handler pattern (bi-directional RPC with validation)
- Query handlers for read-only workflow state inspection
- Sharded store for horizontal scalability
- Tenant isolation with schema-per-tenant support
- Workflow versioning with minimum version support

[Unreleased]: https://github.com/cleat-team/cleat/compare/v0.6.1...HEAD
[0.6.1]: https://github.com/cleat-team/cleat/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/cleat-team/cleat/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/cleat-team/cleat/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/cleat-team/cleat/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/cleat-team/cleat/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/cleat-team/cleat/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/cleat-team/cleat/releases/tag/v0.1.0
