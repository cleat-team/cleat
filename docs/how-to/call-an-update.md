# Call an update from your app

An update is a request and a reply into a running workflow. Your app sends the request,
gets a promise id back at once, and reads the workflow's answer from that promise. The
workflow side (registering the handler) is in
[the SDK reference](../reference/sdk-api.md); this page is the
caller's side.

The examples assume:

```bash
CLEAT=http://localhost:8080        # your worker's API address
CLEAT_API_KEY=...                  # an API key for the run's tenant
RUN=<run id>
```

## Send the request

```bash
curl -s -X POST -H "Authorization: Bearer $CLEAT_API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"approved":true,"reason":"ok"}' \
  "$CLEAT/api/workflows/$RUN/update/approve"
# {"promise_id":"…"}      (HTTP 202)
```

To keep the id for the next step:

```bash
PROMISE=$(curl -s -X POST -H "Authorization: Bearer $CLEAT_API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"approved":true,"reason":"ok"}' \
  "$CLEAT/api/workflows/$RUN/update/approve" | jq -r .promise_id)
```

The body is the payload. There is no envelope, and the server does not parse it. An
empty body becomes `{}`. A `202` means the request was stored, not that it was handled.

**What the handler receives is the body's JSON value, not always the same bytes:**

| you send | the handler gets |
|---|---|
| `{"a": 1, "b": 2}` | `{"a":1,"b":2}` (compacted; on PostgreSQL the key order may change) |
| `"approve"` (a JSON string) | `approve`, without the quotes |
| `null` | `""` |
| `approve` (not JSON) | `approve`, byte for byte |

So send an object, and do not verify a signature over the raw body inside the handler.
The string row is an open decision in
[cleat#3822](https://github.com/cleat-team/cleat/issues/3822); it is the same on all three
databases.

## Get the answer

The answer is the promise's outcome. There is no single-promise endpoint, so list the
run's promises and pick yours:

```bash
curl -s -H "Authorization: Bearer $CLEAT_API_KEY" "$CLEAT/api/workflows/$RUN/promises" |
  jq --arg id "$PROMISE" '.[] | select(.promise_id == $id)'
```

The list is a bare JSON array holding **every** promise of the run. Each element has:

| field | |
|---|---|
| `promise_id` | the id from the `202` |
| `promise_name` | `update:<name>` |
| `status` | `pending`, then `resolved` or `rejected` |
| `result` | a **string** holding the handler's JSON; omitted when empty |
| `error_msg` | the rejection text; omitted when empty |
| `created_at`, `resolved_at` | `resolved_at` is omitted until settled |

Poll with a bound, and stop when it is no longer `pending`:

```bash
for i in $(seq 60); do
  P=$(curl -s -H "Authorization: Bearer $CLEAT_API_KEY" "$CLEAT/api/workflows/$RUN/promises" |
      jq -c --arg id "$PROMISE" '.[] | select(.promise_id == $id)')
  [ -n "$P" ] && [ "$(jq -r .status <<<"$P")" != pending ] && break
  sleep 1
done
jq -r '.status, (.error_msg // empty)' <<<"$P"
jq -r '.result // empty | fromjson' <<<"$P"     # the handler's answer
```

**Read the answer from `result`.** It is the answer to ask for. The state the handler
published is stored before the promise is settled (cleat#4546, fixed), so a read of the
run's query state made after the promise settles sees it; but the promise is the
handler's own answer, and a read of anything else is a read of something it did not
return.

**When the loop runs out**, there are three cases:

- **Your `promise_id` is not in the list.** The server creates the promise after it
  stores the request, and only logs a warning if that fails; the `202` is still sent. The
  outcome is unknown: stop polling.
- **It is in the list, still `pending`.** The run may not have reached a dispatch point
  yet (see [How soon it is handled](#how-soon-it-is-handled)). Or the handler returned
  something that is not JSON (see below). Or, rarely, the run handled the update in the
  milliseconds between the request being stored and the promise being created, and the
  promise is then never settled (derived from the code, not measured). The worker log
  carries `complete_update: storing the outcome` for a failed settle. Or the store failed
  while the update completed, and the promise waits for recovery (see
  [If the store fails while the update completes](#if-the-store-fails-while-the-update-completes)):
  seconds on a database that comes back, and about a reclaim timeout (about 47 s by default)
  when the worker is lost.
- Otherwise, report it and stop. Do not poll forever.

## Return an answer the caller can use

These apply in every SDK unless a line says otherwise.

- **Return JSON text.** In Python, `return json_text({...})`.
  In Java the handler returns a `JsonResult` and a bare string does not compile:
  `return JsonResult.of(value)` encodes a value once, and `return JsonResult.raw(text)`
  checks text you already have.
  In Go the handler returns a `cleat.JSONResult` and a bare string does not compile:
  `return cleat.JSON(value)` encodes a value once, and `return cleat.RawJSON(text)`
  checks text you already have.
  The result is stored as JSON, and **a handler's result must be a JSON document**: a bare
  `done` is not one (the JSON text for that string is `"done"`, quotes included). A result that is not JSON fails the update at once, with the same message
  on every database: the caller's promise is `rejected` with
  `an update handler's result must be a JSON document; got "done"` and the request is
  completed with that error; the handler is not run again. (Before 0.6.1 the database refused
  it, the refusal was only logged, the caller's promise stayed `pending` and the SDK's next
  poll delivered the same request again, running the handler again about 88 times a second
  on PostgreSQL, measured: cleat#4611.) An **empty** result is an outcome and resolves the caller's
  promise with `null` (before 0.6.1 the request was completed but the promise stayed `pending`
  forever). To return nothing explicitly, return the text `null`. If the
  outcome cannot be stored for another reason (a deadlock, a lost connection), the update
  fails the same way with `the update ran but its outcome could not be stored: <the store's
  error>`.
- **In Rust** the handler returns `Result<Json, String>`, and bare text does not compile:
  `Json::value(&v)` encodes a value once, `Json::raw(text)` checks text you already have, and
  `Json::none()` is no result (cleat#4615).
- **In Python** the handler returns a `JsonText` (or `None` for no result): `json_text(value)` encodes
  a value once, and `raw_json(text)` checks text you already have. **This is a static type and
  nothing more**: a handler that returns bare text is a type error under mypy **only where
  the checker can see its return type** (a lambda, or a def annotated with a return type; an
  unannotated def passes, measured with mypy 2.4.1; pyright was not run) and still runs, and the host's check above is
  what refuses it. Nothing in this repository's CI type-checks a workflow (cleat#4615, cleat#4671).
- **In C#** the handler returns a `JsonResult?`, and bare text does not compile (CS0029):
  `JsonResult.Of("done")` encodes a value once (that is the document `"done"`), `JsonResult.Of(node)`
  encodes a `JsonNode`, `JsonResult.Of(value, context)` encodes a typed value through your
  `JsonSerializerContext`, `JsonResult.Raw(text)` checks text you already have, and `JsonResult.None`
  or `null` is no result (cleat#4615). `Raw("done")` throws an `ArgumentException`, and `Raw` also refuses
  a string holding a lone surrogate. `Of` does not refuse one: it writes the six-character escape `\uFFFD`,
  so the host receives a valid document but not the string you passed.
- **Know what the payload looks like** (the table above). A string body arrives unquoted,
  so `json.loads` on it fails or reads something else. The example below expects an object.
  The same asymmetry bites a handler that echoes its payload back: the payload may be bare
  text, and the result must be a JSON document, so echo it encoded (in Go,
  `cleat.JSON(payload)`), not as it came.
- **To reject, raise.** In Python the exception text becomes the promise's `error_msg`
  and `status` is `rejected`:

  ```python
  def handle_approve(payload: str) -> str:
      data = json.loads(payload)
      if not data.get("approved") and not data.get("reason"):
          raise ValueError("reason is required when approved is false")
      ...
  ```

  An exception whose message is empty counts as a success with an empty result, so give
  every exception a message.
- **Python: the validator returns only a `bool`**, so its refusal always reads
  `update '<name>' failed validation`. A validator that **raises** rejects with the
  exception text instead, so catch parse errors inside it. Use the validator for a cheap
  shape check that needs no explanation, and raise in the handler when the caller needs to
  know what to fix. The validator runs first and does no durable work.
- **Java:** the validator returns `null` (or `""`) to accept, or a message, which becomes
  `error_msg` verbatim and stops the handler from running. The handler returns a `JsonResult`. A
  `RuntimeException`'s message becomes `error_msg`, and an exception with an empty message
  is a success with an empty result, which resolves the caller's promise with `null`.
- **Go:** the validator returns `error` and the handler returns `(cleat.JSONResult, error)`;
  either error's text becomes `error_msg`.

## When the server refuses

In the order the server checks:

| status | body | means | what to do |
|---|---|---|---|
| `401` | `invalid or revoked API key`, or `authentication required` | no valid key, or no tenant on the request | fix the key. A run in another tenant reads as the `404` below |
| `404` | `workflow not found` | no such run (an internal run reads the same) | check the id |
| `503` with `Retry-After` | `… retry shortly` | the run, or the store, could not be read just now | retry after the `Retry-After` interval |
| `500` | `the server could not complete this request`, with a `request_id` | any other store error | **do not retry in a loop**; give the `request_id` to an operator |
| `409` | `workflow is <status> and cannot accept updates; it has no future segment to deliver one in` | the run is `done`, `failed`, `terminated`, `dead_lettered`, `cancelled` or `terminating`; the body also carries `"detail":"workflow_terminal"` and the run's `status` ([the codes](../reference/sdk-api.md#an-update-to-a-run-that-has-finished)). Checked before the body is read | stop |
| `413` | body too large | the body exceeds the signal body limit | send less |
| `409` | `update already pending with name: <name>`, `"detail":"update_already_pending"` | one request per name may be in flight | wait for it, or recover its promise (below) |

Branch on `detail`, not on the text. The pending check is a check, not a constraint, so
two racing requests can both be accepted, each with its own promise.

**If you lost the `promise_id`** (a client timeout on the POST), find it in the list by
`promise_name == "update:<name>"`, without filtering on `status`, and take the newest
`created_at`. A name is reusable over a run's life. If that promise is already `resolved`
or `rejected`, it is your answer. A re-sent request that finds nothing pending gets a
new `202`, not a `409`, so check the list before you re-send. The newest promise under a
name can belong to another client that sent the same name, which is one more reason for
your own key (below).

**After the 202**, the run can end before it handles the update. The promise is then
rejected, not refused (unless the run ended by a path that never reaches the worker's terminal sweep, in which case it can stay `pending`; see the reference below): `update_stranded status=<s>: workflow <id> reached terminal status "<s>" with this
update still pending, so it can never be handled`. Branch on the `update_stranded` prefix, not on the rest
([the codes](../reference/sdk-api.md#an-update-to-a-run-that-has-finished)).

### If the store fails while the update completes

The promise is settled only after the handler's completion is written to the run's
history (cleat#4662). It used to be settled whatever that write did, so a caller could be
told "resolved" for a completion the history did not hold.

- **Default (per-step flush on).** If the write fails, the run suspends for 5 s
  (`eventWriteRetryAfter`, `engine/lifecycle.go`) and is claimed again; after a lost
  connection at the segment end it is released and reclaimed, repeatedly for as long as the
  outage lasts. The completion is written, and
  the promise then settles with the handler's **recorded** answer. The wait starts with the
  worker's `--flush-retry-window` (default 750 ms; its help tells operators to raise it to
  their failover budget, which can exceed a client's own timeout by itself), then the
  suspension, then the reclaim: `--reclaim-timeout` is derived from `--heartbeat` and is
  about 47 s at the 5 s default when a worker is lost.
- **If the completion can never be written,** and the segment-end error is not a lost
  connection, the run fails and the promise is rejected with the terminal-status reason
  (above). A refusal whose message looks like a lost connection is released and the run is
  reclaimed and replayed instead (`isConnectionError`, `cmd/cleat-worker/setup.go`), so a
  permanent outage with such a message never fails the run: the caller waits until the
  outage clears or the run ends.
- **A run that ends while the promise is pending rejects it**, including a run terminated just
  after its completion was written: the history then records the update as completed and the
  promise says it was rejected. The same happens if a store refuses to settle the replayed
  completion for good: the settle is retried once per execution, and the caller is not answered
  until the run ends.
- **With `--no-per-step-flush`, or an engine with no database,** the promise settles when the
  handler returns, before the completion is durable.
- **A run that continues as new because it reached its event quota** settles at once: the
  completion is written by the transaction that ends the run.

**Caller-side limits.** The worker has no server-side wait: the caller polls
`GET /api/workflows/:id/promises`. The Python client's `CleatClient.update` waits 30 s by
default and then raises `TimeoutError`, which means "not answered yet", not "not applied" (its
docstring says so). The 5 s suspension and the release path fit inside it; the worker-loss
path (about 47 s by default) does not. While the request is pending, a second update of the
same name is refused with `409 update_already_pending`, so after a `TimeoutError` pass
`retry_if_pending=True` or a longer `timeout` rather than resending. The Go client returns the
promise id and does not wait.

### Updates are not idempotent

A retry after a timeout is a second update. For at-most-once, put your own request key in
the payload and have the handler skip a key it has already applied. That key also protects
you if the guest's handler code runs again in a replay after a failure: a replay re-runs
guest code, though its durable calls come from history and are not executed again.

## How soon it is handled

An update is handled at the run's next **dispatch point**: a durable call that checks for
pending updates before it suspends.

| SDK | dispatch points |
|---|---|
| Python | `sleep`/`sleep_ms`, `await_signals`/`await_signals_ms`, `await_child`, `await_promise`/`await_promise_ms`, and a hand call to `dispatch_updates()` |
| Java | `cleatSleep`/`cleatSleepMs`, `awaitSignals`/`awaitSignalsMs`, `awaitChild`, `awaitPromise`/`awaitPromiseMs`, `waitForEventMs` (see cleat#4539 below), and a hand call to `dispatchUpdates()` |
| Go | `DurableSleep`, `AwaitSignals`, `AwaitPromise`, `AwaitChild`, `AwaitAllChildren`, `AwaitAnyChild`, `WaitForEvent` (before the call, and at each wake inside it; see cleat#4539 below) |

A tight loop of durable calls that never suspends handles no updates. In Python,
`await_all_children` and `await_any_child` are not dispatch points, and in Java
`awaitAllChildren` is not. Calling
`h.dispatch_updates()` (Python) or `dispatchUpdates()` (Java) before them handles only updates **already pending**; one that
arrives during the wait still waits for the run's next dispatch point.

A run already suspended in a dispatching wait is woken, handles the update, and keeps the
wait's original deadline. A wait that is being held in memory (due within
`--resident-window-floor`, 10 s by default, up to `--resident-window-cap`, 5 min) handles
the update when it ends. A durable sleep is a dispatch point, and it was not affected by
cleat#4511 below.

## Known issues

- **`WaitForEvent`**: in **Go**, an update that arrives while the run is inside a slice of the wait is
  handled at the wake that follows it, and the wait keeps its original deadline; one that is pending
  when a slice expires is still handled only when the wait returns. In **Rust, Java, TypeScript and
  Python**, on a worker, an update that arrives while the run is in the wait is not handled until it
  returns ([cleat#4539](https://github.com/cleat-team/cleat/issues/4539), open; those SDKs' halves are
  separate changes).
- **On 0.6.0**, [cleat#4511](https://github.com/cleat-team/cleat/issues/4511): an update
  that arrives while the run is suspended in one long wait is not handled until that wait
  ends. It is fixed in 0.6.1. Until then, wait in short slices, for example
  a loop of 30-second `await_signals`; the cost is one wake per slice per waiting run
  (see the 0.6.0 entry in [CHANGELOG](../../CHANGELOG.md)). Read
  [Upgrading](../operations/upgrading.md) before you upgrade.

## A complete workflow

[`python-sdk/examples/update_handler_workflow.py`](../../python-sdk/examples/update_handler_workflow.py)
registers a handler and then waits in short slices, so it is alive to handle the update.
