# Model a long-lived entity with human actions

One run per business object, with people acting on it over days: an order awaiting
approval, an insurance claim, a prior-authorization request. This page assembles the pieces
Cleat already has and links each one rather than repeating it. The worked example is an
`order_approval` workflow whose states are
`pending_review -> claimed -> approved | rejected`, plus `withdrawn` and `expired`.

For the decisions around this pattern (reads, writes, time, failure, upgrades), see
[Design an application on Cleat](design-an-application-on-cleat.md).

The people act through **updates** (they need an answer: "claimed", or "no, it is claimed by
jane"). The one fire-and-forget nudge, withdrawing the order, is a **signal**, named
`withdraw` and deliberately not `cancel`, so it is not confused with the cancel endpoint
([section 4](#4-the-state-machine-and-when-the-run-ends)).

The examples assume:

```bash
CLEAT=http://localhost:8080        # your worker's API address
CLEAT_API_KEY=...                  # an API key for the tenant
```

## 1. One run per entity, and for how long

Start the run when the order is created, with an `Idempotency-Key` built from the business
id **and the definition name**:

```bash
curl -s -X POST -H "Authorization: Bearer $CLEAT_API_KEY" \
  -H "Idempotency-Key: order_approval:order-1042" \
  -H 'Content-Type: application/json' \
  --data '{"order_id":"order-1042","amount_cents":125000,"review_days":14}' \
  "$CLEAT/api/workflows/order_approval/start"
# 201 {"id":"<run id>","idempotent_replay":false,"status":"ready","created_at":"<time>"}
# the same request again:
# 201 {"id":"<run id>","idempotent_replay":true,"status":"ready","created_at":"<the same time>"}
```

The definition name is in the key because the key is scoped to the tenant, not to the
workflow. A second workflow for the same order (shipping, say) that reused `order-1042` would
get `409` with `"detail":"idempotency_key_definition_mismatch"`, not a run of its own. The
other refusal is `idempotency_key_input_mismatch`: the same key with a different input.
(Read from the code: `cmd/cleat-worker/server.go` start handler, `engine/store_lifecycle.go`,
the key lookup on `(key_hash, tenant_id)`.) The full policy is in
[Duplicate calls](../reference/workflow-lifecycle.md#duplicate-calls-one-policy-every-endpoint).

**How long the key holds.** The key deduplicates starts for **30 days**
(`720 * time.Hour`, `engine/db.go`), and the stock worker has no flag to change it. It is also
deleted with its run when retention removes a finished run. After either, the same start
**creates a second run** (`engine/store_lifecycle.go`, the expired-key path; read from the
code, not run). So:

- Retry the start only until you have the run id. **Store that id against the order in your
  app** and address the run by it from then on. Do not re-send the start to "make sure" a run
  exists.
- If you have lost the id, find it by what the run published:
  `GET /api/workflows?def_name=order_approval&state.order_id=order-1042`
  ([Find a run](find-a-run.md)). This is a search, not a lock: two starters that both find
  nothing can both start. It also cannot see a run whose first segment has not ended yet,
  because published state is written when a segment ends. That window is right after the
  start, which is when a lost id is likeliest, so retry the start itself (same key, same
  input) while you are inside the key's lifetime, and use the lookup later.
- To have the server hold "at most one run per order", use a `concurrency_key`; read the
  [caveat that runs sharing the key are serialised](find-a-run.md#if-you-want-exactly-one-run-per-key).

## 2. The workflow

```python
import json
from dataclasses import dataclass

from cleat_sdk import HostCalls, JsonText, Plugins, cleat_entry, json_text

# Each timed-out await_signals records one event in the run's history, and the engine rolls a
# run over at --max-quota-events (default 50,000), restarting it from its ORIGINAL input. So the
# loop keeps its slice count under SLICE_BUDGET: 14 days -> 31 s slices, 30 days -> 65 s.
# On 0.6.0 the slice is also how long an update can wait to be handled (cleat#4511); from
# 0.6.1 it only bounds how soon the loop sees a decision. A deployment that sets
# --max-quota-events below 50,000 must lower SLICE_BUDGET with it.
WAIT_SECONDS = 30
SLICE_BUDGET = 40_000
FINAL = ("approved", "rejected", "withdrawn", "expired")


@dataclass
class OrderRequest:
    order_id: str
    amount_cents: int
    review_days: int = 14
    webhook_id: str = ""


def slice_plan(review_days: int) -> tuple[int, int]:
    """Return (slice seconds, number of slices); pure arithmetic, so replay is deterministic."""
    review_s = review_days * 86400
    slice_s = max(WAIT_SECONDS, -(-review_s // SLICE_BUDGET))  # ceiling division
    return slice_s, review_s // slice_s


@cleat_entry("order_approval")
def order_approval(h: HostCalls, request: OrderRequest) -> dict:
    """One run per order: claimed, then approved or rejected, or withdrawn, or expired."""
    if request.review_days < 1:
        raise ValueError("review_days must be at least 1")
    oid = request.order_id
    slice_s, max_waits = slice_plan(request.review_days)
    state = {"status": "pending_review", "assignee": "", "decided_by": "", "reason": ""}
    seen: dict[str, str] = {}  # request_id -> the action that used it

    def publish() -> None:
        h.set_query_state("order_id", oid)
        h.set_query_state("order_status", state["status"])
        h.set_query_state("assignee", state["assignee"])

    def audit(event_type: str, user: str, event_id: str | None) -> None:
        body = {"event_type": event_type, "details": {"order_id": oid, "by": user}}
        if event_id:
            body["event_id"] = event_id
        h.plugin_call("audit-log", "record_event", body)

    def act(action: str, payload: str) -> JsonText:
        data = json.loads(payload)
        user, rid = data.get("user", ""), data.get("request_id")
        if not user:
            raise ValueError("user is required")
        if rid in seen:  # a retry of the same action returns the answer; any other action is refused
            if seen[rid] != action:
                raise ValueError(f"request_id {rid} was already used for {seen[rid]}")
            return json_text(state)
        status = state["status"]
        if action == "claim":
            if status == "claimed":
                raise ValueError(f"order {oid} is claimed by {state['assignee']}")
            if status != "pending_review":
                raise ValueError(f"order {oid} is already {status}")
        else:
            if status != "claimed":
                raise ValueError(f"order {oid} is {status}, not claimed")
            if user != state["assignee"]:
                raise ValueError(f"only {state['assignee']} can {action} order {oid}")
            if action == "reject" and not data.get("reason"):
                raise ValueError("reason is required to reject")
        # Audit before mutating: if the call fails (the plugin is not loaded on this worker, its
        # store errors) the caller's promise is rejected and the state has not moved.
        # Handler ids live apart from the exit block's "<order>:final", so a caller-chosen
        # request_id can never take it. With no request_id the default dedup key applies.
        audit(f"order.{action}", user, f"{oid}:req:{action}:{rid}" if rid else None)
        if action == "claim":
            state.update(status="claimed", assignee=user)
        else:
            state.update(status="rejected" if action == "reject" else "approved",
                         decided_by=user, reason=data.get("reason", ""))
        if rid:
            seen[rid] = action
        publish()
        return json_text(state)

    for action in ("claim", "approve", "reject"):
        h.register_update_handler(action, handler=lambda p, a=action: act(a, p))

    publish()  # first thing, so the run can be found by state from its first segment
    for _ in range(max_waits):
        if state["status"] in FINAL:
            break
        # An update is handled inside this call, before it suspends. A decision that landed in
        # it stands: a withdraw delivered in the same call does not overwrite it.
        if not h.await_signals(["withdraw"], slice_s).timed_out and state["status"] not in FINAL:
            state["status"] = "withdrawn"
            break
    if state["status"] not in FINAL:
        state["status"] = "expired"

    # One exit for every outcome the body reaches. Notify and audit first, publish last: a
    # failure here leaves the last good published state rather than a decision nobody heard of.
    decided_by = state["decided_by"] or "system"
    if request.webhook_id:
        Plugins(h).send_webhook(request.webhook_id, "order.decided",
                                {"order_id": oid, "order_status": state["status"]})
    audit(f"order.{state['status']}", decided_by, f"{oid}:final")
    publish()
    return state
```

Things the listing does on purpose:

- **Every handler checks, audits, then mutates.** Raising refuses the caller. If the audit
  call itself fails, the caller's promise is rejected and the state has not moved, so the
  answer and the state agree.
- **Ids for the audit trail live in separate namespaces.** A handler's id is
  `<order>:req:<action>:<request_id>`, and the exit block's is `<order>:final`, so a
  caller-chosen `request_id` of `final` cannot take the exit block's id. With no `request_id`,
  the call omits `event_id` and the default deduplication key applies.
- **The slice is derived from `review_days`.** Each timed-out `await_signals` records one event,
  so a loop of fixed 30-second slices writes 2,880 events a day and reaches the default event
  cap in about 17 days (section 8). `slice_plan` keeps the count under 40,000 for any
  `review_days`: 1 day gives 30 s and 2,880 waits, 14 days gives 31 s and 39,019, 30 days gives
  65 s and 39,876 (computed by running `slice_plan`).
- **There is no early `return` in the loop.** Every outcome the body reaches goes through one
  exit block that notifies, audits and publishes the final status.
- **A decision wins over a `withdraw` delivered in the same call**, because `await_signals`
  handles pending updates before it suspends.

## 3. Each human action is an update

Send the request as in [Call an update](call-an-update.md#send-the-request), then read the
answer from the promise as in [Get the answer](call-an-update.md#get-the-answer):

```bash
curl -s -X POST -H "Authorization: Bearer $CLEAT_API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{"user":"jane","request_id":"claim-2025-001"}' \
  "$CLEAT/api/workflows/$RUN/update/claim"
# 202 {"promise_id":"…"}
```

- **Raise to refuse.** The exception text reaches the caller as the promise's `error_msg`,
  with `status: rejected`: `order order-1042 is claimed by jane`. See
  [Return an answer the caller can use](call-an-update.md#return-an-answer-the-caller-can-use).
- **Updates are not idempotent**, so the handlers take a `request_id`. A repeat of the same
  action with the same id returns the current state without acting. The same id under a
  different action is refused (`request_id r1 was already used for claim`), so a caller never
  reads a no-op as a success. A second update of the same name while one is pending gets
  `409` with `"detail":"update_already_pending"`
  ([When the server refuses](call-an-update.md#when-the-server-refuses)).
- **Read the answer from the promise, not from query state**: the state is written when the
  segment ends ([cleat#4546](https://github.com/cleat-team/cleat/issues/4546), open).
- A handler is ordinary workflow code, so it may call host functions (here, `audit-log` and
  `set_query_state`). Dispatch guards against re-entrancy for that case
  (`dispatch_updates`, `python-sdk/cleat_sdk/host_calls.py`).
- **Signal or update?** A signal is for a nudge that needs no reply (`withdraw`). An update is
  for an action the person needs an answer to. The signals tutorial is in Go
  ([Signals](../tutorials/signals-and-human-loop.md)); updates exist in Go too
  ([SDK reference](../reference/sdk-api.md)).

## 4. The state machine, and when the run ends

| from | action | to | refused with |
|---|---|---|---|
| `pending_review` | `claim` | `claimed` | |
| `claimed` | `claim` | | `order <id> is claimed by <assignee>` |
| `approved`, `rejected` | `claim` | | `order <id> is already <status>` |
| `claimed` | `approve` / `reject` by the assignee | `approved` / `rejected` | `reason is required to reject` without a reason |
| `claimed` | `approve` / `reject` by someone else | | `only <assignee> can approve order <id>` |
| any other | `approve` / `reject` | | `order <id> is <status>, not claimed` |

The run ends on a final decision, on the `withdraw` signal, or after `review_days`. Each goes
through the exit block, which publishes the final `order_status`. The loop sees a decision when
the current slice ends, so the completion steps run up to one slice after the approving update
settles. The caller's promise settles at once.

After the run ends, any update gets `409` (`detail: workflow_terminal`) with `workflow is done and cannot accept updates; it
has no future segment to deliver one in` (`handleWorkflowUpdate`, `cmd/cleat-worker/server.go`).
An update accepted with `202` and still pending when the run ends is rejected
([Call an update](call-an-update.md#when-the-server-refuses)).

**A run the body does not finish keeps its last published state**, because `set_query_state`
outlives the run. That run still reads `pending_review` or `claimed`, and stays in a queue.
Read from the code (`server.go` cancel and terminate handlers,
[lifecycle reference](../reference/workflow-lifecycle.md)), it happens when:

- the run **failed** (`failed`), or exhausted its retries (`dead_lettered`);
- an operator used the **cancel endpoint** with `{"preemptive": true}` (`cancelled`), or the
  terminate endpoint (`terminated`). These stop the run; they do not deliver `withdraw`, and
  the exit block does not run;
- an operator **force-completed** the run (`done`). A run that owes no defers is resolved
  without the workflow running (`adminForceResolve`, `engine/store_admin.go`);
- someone sent a plain cancel request. That only records a request the run reads with
  `poll_cancellation()`, which this listing never calls (I did not run this case).

So **withdraw an order with the `withdraw` signal, not the cancel endpoint**, and keep the
endpoints for an operator stopping a misbehaving run. The page registers no defer to publish a
final status: a defer also runs when the engine rolls a run over at the event cap (section 8),
so it would publish a final status for a run that is continuing.

## 5. Queues and dashboards

```bash
# unclaimed orders, with the count
curl -sD - -o /dev/null -H "Authorization: Bearer $CLEAT_API_KEY" \
  "$CLEAT/api/workflows?def_name=order_approval&state.order_status=pending_review" | grep -i x-total-count

# jane's claimed orders
curl -s -H "Authorization: Bearer $CLEAT_API_KEY" \
  "$CLEAT/api/workflows?def_name=order_approval&state.order_status=claimed&state.assignee=jane"
```

`assignee` alone would also match orders jane has already decided, because it is kept. The key
is `order_status` and not `status` so that `state.order_status=` (what the run published) is not
confused with `status=` (the run's lifecycle status, which takes one value).

The rules ([Find a run](find-a-run.md)): exact match with no ranges (so do not use
`amount_cents` as a filter), at most 4 pairs, the value is published when a segment ends (so a
queue lags an action by up to one slice), and a GIN index you can add.

**Runs that never reached the exit block.** Every outcome the body reaches publishes a final
status, so a finished order drops out of the queue by itself. The runs listed in section 4 do
not. Find them with one query per lifecycle status, since `status=` takes one value
(`server.go`, `q.Get("status")`) and it composes with `state.` filters:

```bash
for st in failed dead_lettered cancelled terminated done; do
  for os in pending_review claimed; do
    echo -n "$st/$os: "
    curl -sD - -o /dev/null -H "Authorization: Bearer $CLEAT_API_KEY" \
      "$CLEAT/api/workflows?def_name=order_approval&status=$st&state.order_status=$os" |
      awk -F': ' 'tolower($1)=="x-total-count"{print $2}'
  done
done
```

`done` is safe to include: a normally completed run publishes a final `order_status`, so it
never matches `claimed` or `pending_review`.

**Sealed deployments.** With `--encrypt-sensitive-payloads`, the worker searches only the
tenant's most recent N runs. A long-lived entity is exactly the old run that falls outside the
window, so a queue can silently lose its oldest pending orders. Only the response header
`X-Query-State-Window-Exhausted: true` says so. Check it, or raise
`--query-state-search-window`. See
[the sealed-deployment section](find-a-run.md#a-deployment-that-seals-payloads-is-searched-in-the-worker-over-a-window)
and [cleat#3776](https://github.com/cleat-team/cleat/issues/3776).

## 6. Notify and record

The exit block calls `Plugins(h).send_webhook(...)` and records `order.<status>` in the
audit log.

- **Create the webhook once**, and pass its `id` in the start input. Routes, authentication
  and the delivery format are in
  [Notifications webhooks](use-plugins.md#notifications-webhooks):

  ```bash
  curl -s -X POST -H "X-Cleat-API-Key: $CLEAT_API_KEY" -H 'Content-Type: application/json' \
    --data '{"url":"https://offices.example.com/decisions","secret":"<secret>","name":"order-decisions"}' \
    "$CLEAT/webhooks"
  ```

  `secret` is required and `name` is unique per tenant. Find it again with
  `GET /webhooks?name=order-decisions`. `events` is stored and returned and nothing more:
  `send_webhook` never compares the event type with it. `webhook_id` is part of the start
  input, so re-creating the webhook and re-sending the start under the same key gets
  `409 idempotency_key_input_mismatch`; create it once and keep it.
- **The receiver must reconcile and dedupe.** A call the engine re-executes after a crash, at
  the same step of the same run, returns the same delivery and writes no second row: the
  delivery id is derived from the tenant, workflow, run and step
  (`plugins/notifications/host_functions.go`); a replay of a row a worker wrote before cleat#5300 still writes a second one. The receiver still dedupes, because HTTP delivery
  is retried on a non-2xx (up to a ceiling, after which it ends `failed`), so a lost response sends the same delivery again
  (it carries one `X-Webhook-Delivery` id throughout). Dedupe on `order_id` plus the event type. The
  exit block notifies and audits before it publishes, so a failure there leaves a *failed* run
  with the last good state and not a decision nobody heard of.
- **A receiver on a private address is refused** unless the worker runs with
  `--plugin-egress-allow-private`; the refusal shows only in the delivery's `response_body`
  (see the section above).
- **Audit.** There is no Python wrapper for `audit-log.record_event`, so the listing calls
  `h.plugin_call("audit-log", "record_event", {...})`. It is deduplicated by default and
  `event_id` overrides the key ([Recording from a workflow](../reference/audit-log.md#recording-from-a-workflow)).
  `details.by` is what the caller asserted, because the handler is not told who sent the
  update ([cleat#4514](https://github.com/cleat-team/cleat/issues/4514), open).

## 7. What stays in your app

- **Reference data and anything else your backend owns.** The workflow can read it through a
  service the operator registers (`h.call("orders", "get_order", ...)` with
  `--service-endpoints`, including on a private address). It cannot open a database
  connection itself. See
  [No direct database access from WASM](../../python-sdk/README.md#no-direct-database-access-from-wasm).
- **End-user authentication and per-user visibility.** Cleat authenticates the API caller (an
  API key, or an identity provider for a tenant: see
  [Connect any identity provider](connect-any-identity-provider.md) and
  [multi-tenancy](../reference/multi-tenancy.md)), not your end user. Your app decides who
  may claim or approve, passes the user in the payload, and filters the queues it shows.
- **The run id for each order** (section 1). Data reaches a run as start input, as signals and
  updates, or through a registered service the workflow calls.

## 8. History, and why this stays one run

Every slice is a wait recorded in the run's history, and the run replays that history: 2,880
waits a day at 30 s, 288 at 300 s (derived: 86,400 / slice). That is the cost
[When to use ContinueAsNew](common-patterns.md#when-to-use-continueasnew) names. For this
design, ContinueAsNew is not a fit today (read from the code):

- it starts a new run with a **new id**;
- an update sent to the old id is refused with the `409` above, because the old run is `done`
  and updates, unlike signals and cancel, are not forwarded along the chain
  (`handleWorkflowUpdate`);
- a replayed start returns the first run's id.

**The engine does it on its own if a run writes too much history.** At `--max-quota-events`
(default 50,000, counted over the whole run and not per segment), the engine continues the run
as new **with its original start input** (`triggerEventCapContinueAsNew`,
`engine/durablecalls.go`; `engine/executor.go`; [worker config](../reference/worker-config.md)).
Here that would mean: the claim, the assignee and the seen ids are gone, the new run publishes
`pending_review` again, the id your app stored names a `done` run so every later update gets
the `409`. At a fixed 30 s slice that comes after about 17 days of waiting (derived). This is
why `slice_plan` derives the slice. On 0.6.1, where a woken wait handles an update
at once (#4511), a longer slice costs no update latency: at 300 s the cap is about 173 days
away. An operator can also raise `--max-quota-events`.

## 9. Known limits

- [cleat#4511](https://github.com/cleat-team/cleat/issues/4511): on 0.6.0, an update that
  arrives during one long wait is not handled until that wait ends, so wait in short slices.
  From 0.6.1, a woken wait handles the update and keeps its deadline
  ([How soon it is handled](call-an-update.md#how-soon-it-is-handled)).
- [cleat#4514](https://github.com/cleat-team/cleat/issues/4514) (open): the handler is not told
  who sent the update, so the actor in the payload is caller-asserted.
- The start key lasts 30 days and cannot be configured on the stock worker (section 1).
- Updates are not forwarded across continue-as-new, and the event cap rolls a long-waiting run
  over with its original input (section 8).
- The cancel and terminate endpoints bypass the exit block (section 4).
- [cleat#4546](https://github.com/cleat-team/cleat/issues/4546) (stale state after an
  update), [cleat#4539](https://github.com/cleat-team/cleat/issues/4539) (`WaitForEvent`) and
  [cleat#3776](https://github.com/cleat-team/cleat/issues/3776) (sealed deployments).

## See also

[Call an update](call-an-update.md), [Find a run](find-a-run.md),
[Signals tutorial](../tutorials/signals-and-human-loop.md), and the
[order lifecycle playbook](../playbooks/order-lifecycle.md) for compensation and money-side
idempotency.
