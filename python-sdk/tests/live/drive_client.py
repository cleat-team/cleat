"""Drives CleatClient against a REAL cleat-worker and checks every answer (cleat#4544).

Not collected by pytest (the name does not start with ``test_``) and not run by the
Python SDK job: it needs a worker, a database and a deployed definition, so
``cmd/cleat-worker/a_python_client_works_against_a_real_worker_test.go`` boots those
and runs this with ``python -I``. It prints one ``STEP <name> ok`` line per check and
exits non-zero on the first that fails, with the answer the worker gave.

Environment: CLEAT_URL, CLEAT_API_KEY, CLEAT_DEF (the deployed definition name),
CLEAT_TAG (a value unique to this run, so a filter can tell this run from another).
"""

from __future__ import annotations

import json
import os
import sys
import time
import uuid

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".."))

from cleat_sdk.client import CleatAPIError, CleatClient, UpdateRejected

URL = os.environ["CLEAT_URL"]
KEY = os.environ["CLEAT_API_KEY"]
DEF = os.environ["CLEAT_DEF"]
TAG = os.environ["CLEAT_TAG"]


def step(name: str) -> None:
    print(f"STEP {name} ok", flush=True)


def expect(cond: bool, what: str, got: object) -> None:
    if not cond:
        print(f"FAIL {what}: got {got!r}", flush=True)
        sys.exit(1)


def expect_error(status: int, detail: str, what: str, fn) -> CleatAPIError:
    try:
        got = fn()
    except CleatAPIError as e:
        expect(e.status == status and e.detail == detail, what, (e.status, e.detail, e.error))
        return e
    print(f"FAIL {what}: no error, got {got!r}", flush=True)
    sys.exit(1)


def wait_for(pred, what: str, timeout: float = 30.0):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        last = pred()
        if last:
            return last
        time.sleep(0.2)
    print(f"FAIL timed out waiting for {what}: last {last!r}", flush=True)
    sys.exit(1)


# The control: with no key the worker refuses, so everything below that works is the key working.
anon = CleatClient(URL, api_key="")
expect_error(401, "", "a client with no key is refused", lambda: anon.get_workflow_status(str(uuid.uuid4())))
step("a request without a key is 401")

c = CleatClient(URL, api_key=KEY)

# start, with an idempotency key. The key travels in a header: a body field would be ignored, and the repeat
# below would then be a second run.
idem = f"idem-{TAG}"
run = c.start_workflow(DEF, {"tag": TAG}, idempotency_key=idem)
expect(bool(run) and isinstance(run, str), "start_workflow returns a run id", run)
again = c.start_workflow(DEF, {"tag": TAG}, idempotency_key=idem)
expect(again == run, "the same idempotency key and input returns the original run", (run, again))
expect_error(
    409,
    "idempotency_key_input_mismatch",
    "the same key with another input is refused",
    lambda: c.start_workflow(DEF, {"tag": TAG + "-other"}, idempotency_key=idem),
)
step("start_workflow, and its idempotency key")

status = c.get_workflow_status(run)
expect(status.get("id") == run, "get_workflow_status names the run", status)
step("get_workflow_status")

# published state: the run publishes tag and applied as it starts.
expect(wait_for(lambda: c.get_query_state(run, "tag") == TAG, "the run to publish its tag") is True, "tag", None)
expect(c.get_query_state(run, "no-such-key") is None, "an unpublished key reads as None", c.get_query_state(run, "no-such-key"))
snapshot = c.query(run)
expect(snapshot.get("tag") == TAG and "applied" in snapshot, "query() returns everything published", snapshot)
step("get_query_state and query")

# list: by definition, by what the run published, and paged.
runs, total = c.list(DEF, state={"tag": json.dumps(TAG)})
expect([r["id"] for r in runs] == [run] and total == 1, "list by published state finds exactly this run", (runs, total))
other_tag = c.list(DEF, state={"tag": json.dumps(TAG + "-nobody")})
expect(other_tag == ([], 0), "list by another value finds nothing (the filter is applied)", other_tag)
second = c.start_workflow(DEF, {"tag": TAG + "-second"})
page, total_all = c.list(DEF, limit=1)
expect(len(page) == 1 and total_all >= 2, "limit pages and the total counts the whole filter", (len(page), total_all))
step("list")

# list, cleat#4541: the state operators and the state a listing carries. The counts are what show the
# operators are the complement of each other on the real worker (a run that never published the key counts on the
# `!=` side), so they are asserted as a partition of the definition's runs and not as numbers.
mine = json.dumps(TAG)
_, total_def = c.list(DEF, limit=1)
_, eq = c.list(DEF, state={"tag": mine}, limit=1)
_, ne = c.list(DEF, state_ne={"tag": mine}, limit=1)
expect(eq == 1 and eq + ne == total_def, "state= and state_ne= partition the definition's runs", (eq, ne, total_def))
found, _ = c.list(DEF, state_in={"tag": [mine, json.dumps("nobody")]})
expect([r["id"] for r in found] == [run], "state_in finds the run by one of its values", found)
excluded, _ = c.list(DEF, state_not_in={"tag": [mine]})
expect(run not in [r["id"] for r in excluded], "state_not_in leaves the run out", [r["id"] for r in excluded])
withstate, _ = c.list(DEF, state={"tag": mine}, include_state=True)
expect(len(withstate) == 1 and withstate[0]["state"]["tag"] == mine, "include_state returns what the run published", withstate)
keyed, _ = c.list(DEF, state={"tag": mine}, state_keys=["tag", "never-published"])
expect(keyed[0]["state"] == {"tag": mine}, "state_keys keeps only the keys asked for", keyed)
bare, _ = c.list(DEF, state={"tag": mine})
expect("state" not in bare[0], "a listing that did not ask carries no state", bare)
step("list with the state operators and include_state")

# list_page, cleat#4541 part b: oldest first, and a walk by cursor that returns every run once and ends on the
# worker's say-so. The newest-first listing is the oracle, and the oldest-first walk is its exact reverse.
newest_first = [r["id"] for r in c.list(DEF, limit=1000)[0]]
expect(len(newest_first) >= 2, "there are at least two runs of the definition to page over", newest_first)
walked: list[str] = []
page = c.list_page(DEF, limit=1, order_by="created_at", direction="asc")
for _ in range(len(newest_first) + 2):
    walked.extend(r["id"] for r in page.runs)
    if page.next_cursor is None:
        break
    page = c.list_page(DEF, limit=1, order_by="created_at", direction="asc", cursor=page.next_cursor)
else:
    expect(False, "the cursor walk ended", walked)
expect(walked == list(reversed(newest_first)), "a walk by cursor, oldest first, is the newest-first listing reversed", (walked, newest_first))
try:
    c.list_page(DEF, order_by="state.tag")
    expect(False, "ordering by an undeclared state key is refused", None)
except CleatAPIError as e:
    expect(e.status == 400 and "--sortable-state-key" in str(e) and "tag" in str(e), "the refusal names the undeclared key and flag", (e.status, str(e)))
step("list_page, oldest first, by cursor")

# start_workflow_result, cleat#4548: the start answers with the run's own created_at and status, so the run can be the
# app's record with no second read. The listing is the oracle: it orders by created_at, so the two must be one value,
# as the same string the worker serialises for both. A replay under the same key answers the same created_at.
record_key = "record-" + uuid.uuid4().hex
started = c.start_workflow_result(DEF, {"tag": TAG + "-record"}, idempotency_key=record_key)
expect(started.id != "" and started.idempotent_replay is False, "an original is not a replay", started)
expect(started.status not in (None, ""), "an original carries the run's status", started)
expect(started.created_at is not None, "an original carries created_at", started)
listed_runs, _ = c.list(DEF, limit=1000)
listed = {r["id"]: r for r in listed_runs}
expect(started.id in listed, "the started run is in the listing", started.id)
expect(started.created_at == listed[started.id]["created_at"], "the start's created_at is the listing's, as the same string", (started.created_at, listed[started.id]["created_at"]))
again = c.start_workflow_result(DEF, {"tag": TAG + "-record"}, idempotency_key=record_key)
expect(again.idempotent_replay is True and again.id == started.id, "a replay names the original run", again)
expect(again.created_at == started.created_at, "a replay carries the original's created_at", (started.created_at, again.created_at))
step("start_workflow_result carries created_at and status")

# update: waits for the handler's answer, not the 202.
r1 = c.update(run, "bump", {}, timeout=30)
expect(r1 == {"n": 1}, "update returns the handler's result", r1)
r2 = c.update(run, "bump", {}, timeout=30)
expect(r2 == {"n": 2}, "a second update sees the first", r2)
raw = c.send_update(run, "bump", {})
expect(set(raw) == {"promise_id"}, "send_update returns the 202 body, not a result", raw)
wait_for(lambda: c.get_query_state(run, "applied") == 3, "the third bump to be applied")
step("update, and send_update")

# a handler's refusal and a validator's refusal both raise, with the reason.
try:
    c.update(run, "refuse", {}, timeout=30)
    expect(False, "a refusing handler raises UpdateRejected", None)
except UpdateRejected as e:
    expect("the handler refuses" in e.error_msg, "the handler's reason is carried", e.error_msg)
try:
    c.update(run, "bump", {"invalid": True}, timeout=30)
    expect(False, "a refusing validator raises UpdateRejected", None)
except UpdateRejected as e:
    expect("the validator refuses" in e.error_msg, "the validator's reason is carried", e.error_msg)
step("a handler's refusal raises UpdateRejected")

# update_already_pending: two updates of one name with the first unanswered. The guest dispatches once a second,
# so the second request arrives while the first is pending unless the dispatch fell between the two calls;
# a refusal is therefore tried a few times, and what must hold is that retry_if_pending then gets BOTH answered.
first = c.send_update(run, "bump", {})
refused = None
try:
    c.send_update(run, "bump", {})
except CleatAPIError as e:
    refused = e
if refused is not None:
    expect(refused.status == 409 and refused.detail == "update_already_pending", "a second pending update is refused", (refused.status, refused.detail))
    step("update_already_pending is 409 with its detail")
queued = c.update(run, "bump", {}, timeout=30, retry_if_pending=True)
expect(isinstance(queued, dict) and queued.get("n", 0) >= 5, "retry_if_pending waits for the slot and then answers", queued)
step("retry_if_pending")

# signal: ends the first phase, and the signal's payload is what the run carries on with. The run then waits on a promise.
c.send_signal(run, "done", {"by": "python"})
promise_id = wait_for(lambda: c.get_query_state(run, "promise"), "the run to publish the promise it waits on")
expect(c.get_workflow_status(run).get("status") not in ("done", "failed", "terminated"), "the run is still waiting on its promise", None)
step("send_signal")

# resolve_promise: the run id is part of the route, and the value is what the run's AwaitPromise returns.
c.resolve_promise(run, promise_id, json.dumps({"approved": True}))
final = wait_for(
    lambda: (lambda s: s if s.get("status") in ("done", "failed", "terminated") else None)(c.get_workflow_status(run)),
    "the run to finish",
)
expect(final.get("status") == "done", "the run finished once its promise was resolved", final)
result = final.get("result")
parsed = json.loads(result) if isinstance(result, str) else result
expect(json.loads(parsed["signal"]) == {"by": "python"}, "the signal's payload reached the run", parsed)
expect(json.loads(parsed["approval"]) == {"approved": True}, "the resolved value reached the run", parsed)
step("resolve_promise")

# an update to a finished run is refused, with the worker's words.
e = expect_error(409, "workflow_terminal", "an update to a finished run is refused", lambda: c.update(run, "bump", {}, timeout=5))
expect("cannot accept updates" in e.error, "the refusal says why", e.error)
step("an update to a finished run is a 409")

# a signal to a run that does not exist.
expect_error(404, "", "a signal to an unknown run is 404", lambda: c.send_signal(str(uuid.uuid4()), "done", {}))
step("a signal to an unknown run is 404")

# leave nothing running: the second run is ended the same way.
c.send_signal(second, "done", {})
second_promise = wait_for(lambda: c.get_query_state(second, "promise"), "the second run's promise")
c.resolve_promise(second, second_promise, '"ok"')
step("cleanup")
print("DONE", flush=True)
