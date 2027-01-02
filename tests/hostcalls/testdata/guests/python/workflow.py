"""The Python script guest of the cross-SDK host-call conformance suite (cleat#4193,
docs/design/cross-sdk-conformance.md sections 5.2 and 5.4). One entry, `run`, interprets a JSON step
list; each step is looked up in a dispatch table of the SDK's real public bindings, run, and mapped
onto the closed outcome vocabulary of section 3.4. The input is the step list and nothing else: no
`want` crosses into the guest, so an outcome cannot be shaped to fit an expectation.

    input:  {"nonce": "<run nonce>", "noBrackets": false, "steps": [{"op": "<name>", "args": {...}, "body": [...]}, ...]}
    output: {"outcomes": [<outcome>, ...]}   one per top-level step, written only when the run completes

Every step is bracketed through the SDK's log binding with `cleat-hostcalls/<nonce>/open/<path>` and
`.../close/<path>`, and the script ends with `.../return`, so the runner can tell which host calls a
step's own binding made (section 5.4). `noBrackets` suppresses every bracket and is the self-test's
known-negative only: the runner never sets it for a real case.

The arms call the SDK's public method names (`h.current_workflow_id()`, `h.side_effect(...)`, ...),
because the method surface scripts/sdk-host-call-coverage.py computes for Python is the set of public
methods of `HostCalls`; the op table records the same names and section 6.6 checks them. The helpers
take `h` explicitly rather than being methods, because `cleat vet --lang python` (PY011) requires every
function in the durable closure to carry a HostCalls parameter; a method's `self` does not count, and a
build that fails the vet emits no artifact.

There is deliberately NO arm for the three K3 ops whose call-table rows have no WIT identity
(interrupt_requested, json_parse, json_stringify): they are outside Python's identity set, and an arm
would be a fabricated `ok` rather than a conformance result. `uuid` does have an arm: Python binds it.

The guest never catches the SDK's stop signal (`SuspendSentinel`, host_calls.py:328): the entry
wrapper owns that exception (entry.py:664), and a step that stops the run unwinds through it, so no
outcome list is written.
"""

import json as _json

from cleat_sdk import (
    ChildWorkflowOptions,
    HostCalls,
    RetryPolicy,
    SuspendSentinel,
    cleat_entry,
)
from cleat_sdk.host_calls import CleatCallError, CleatCallTransientError


class _State:
    """The run's loop state: the bracket nonce, whether brackets are on, and the outcomes written so far."""

    def __init__(self, nonce, brackets):
        self.nonce = nonce
        self.brackets = brackets
        self.outcomes = {}


def _bracket(h, state, what):
    if state.brackets:
        h.log("cleat-hostcalls/" + state.nonce + "/" + what)


def _run_body(h, state, steps, prefix):
    for i, step in enumerate(steps):
        _run_step(h, state, step, prefix + str(i))


def _run_step(h, state, step, path):
    """One step: the open bracket, the arm, the outcome, and the close bracket (section 5.4).

    An exception from the arm is the step's `raised` outcome, not a failure of the run: an SDK-layer
    refusal dispatches nothing, so the raw trace has `open p` and `close p` with no dispatch between
    them. The stop is the one exception -- it belongs to the entry wrapper and must unwind, so no
    outcome and no close is written for it (the Go guest's dispatch panics the same way).
    """
    _bracket(h, state, "open/" + path)
    try:
        outcome = _dispatch(h, state, step, path)
    except SuspendSentinel:
        # A stop belongs to the entry wrapper (entry.py:664), which reports the suspension; catching it
        # here would report a workflow that is still running as one that finished.
        raise
    except Exception as err:  # noqa: BLE001 - the guest's own argument errors are outcomes
        outcome = _raised(err)
    outcome["path"] = path
    outcome["op"] = step.get("op", "")
    state.outcomes[path] = outcome
    _bracket(h, state, "close/" + path)
    return outcome


def _arg(h, state, step, name):
    """One argument: a literal, or the `value` of an earlier step's `ok` outcome for
    {"$from": "<path>"}. A reference to anything but an `ok` raises the design's text; the runner
    turns that text into UNMEASURED (section 3.3)."""
    args = step.get("args") or {}
    if name not in args:
        return None
    raw = args[name]
    if isinstance(raw, dict) and "$from" in raw:
        prior = state.outcomes.get(raw["$from"])
        if prior is None or prior.get("kind") != "ok":
            raise RuntimeError("cleat-hostcalls: $from %s is not ok" % raw["$from"])
        return prior.get("value")
    return raw


def _string(h, state, step, name, default):
    raw = _arg(h, state, step, name)
    if raw is None:
        return default
    if isinstance(raw, str):
        return raw
    return _json.dumps(raw)


def _int(h, state, step, name, default):
    """A numeric argument, so a case can state an interval or a policy field as a JSON number."""
    raw = _arg(h, state, step, name)
    if raw is None:
        return default
    return int(raw)


def _bool(h, state, step, name, default):
    """A boolean argument. A value that is not a JSON boolean is an error, so a case that writes "true" as text is not read as true."""
    raw = _arg(h, state, step, name)
    if raw is None:
        return default
    if not isinstance(raw, bool):
        raise ValueError(f"cleat-hostcalls: argument {name} is not a boolean: {raw!r}")
    return raw


def _strings(h, state, step, name):
    """An argument that is a JSON array of strings (a list parameter's ids or names). A missing argument is an empty list."""
    raw = _arg(h, state, step, name)
    if raw is None:
        return []
    return [str(item) for item in raw]


def _document(fields):
    """A document with its empty fields omitted, so both script guests state the same JSON for a result the SDK
    leaves empty: a zero-value key is omitted, never null (cleat/runtime_children.go:9-13, the Go guest's documentOf)."""
    return {k: v for k, v in fields.items() if v not in ("", None)}


def _child_document(child):
    """One child's result as the document both guests state. A dataclass is not JSON-serialisable (the entry's
    json.dumps(default=str) would turn it into its repr), so every field is unpacked by name."""
    fields = {"run_id": child.run_id, "result": child.result}
    if child.error is not None:
        fields["error"] = child.error
    return _document(fields)


def _dispatch(h, state, step, path):
    op = step.get("op", "")
    if op == "log":
        h.log(_string(h, state, step, "message", ""))
        return {"kind": "ok"}
    if op == "now":
        return _number(h.now())
    if op == "random":
        return _number(h.random())
    if op == "version":
        return _number(h.version())
    if op == "min_version":
        return _number(h.min_version())
    if op == "workflow_id":
        return _ok(h.current_workflow_id())
    if op == "run_id":
        return _ok(h.current_run_id())
    if op == "get_scope":
        object_type, instance_key = h.get_scope()
        return {
            "kind": "ok",
            "value": {"object_type": object_type, "instance_key": instance_key},
        }
    if op == "uuid":
        return _ok(h.uuid(_string(h, state, step, "seed", "")))
    if op == "poll_cancellation":
        # The host answers one string and "" means nothing is pending
        # (engine/component_callbacks.go), so not-cancelled is `not_found` on both ABIs.
        cancelled, reason = h.poll_cancellation()
        if not cancelled:
            return {"kind": "not_found"}
        return _ok(reason)
    if op == "poll_signal":
        payload, found = h.poll_signal(_string(h, state, step, "name", ""))
        if not found:
            return {"kind": "not_found"}
        return _ok_document(payload)
    if op == "poll_update":
        # `durable-poll-update` returns result<string, call-failure> (cleat#5145): a poll refused in a defer segment
        # raises SuspendSentinel out of the SDK, which _run_step lets through to the entry wrapper, so the only
        # string this arm sees is an envelope or "" (nothing pending).
        envelope = h.poll_update()
        if envelope == "":
            return {"kind": "not_found"}
        return _ok_document(envelope)
    if op == "poll_child":
        # The SDK's ChildResult carries no status (host_calls.py:2604-2643?), so the guest
        # reconstructs it from what the SDK does expose: None is running, an error is failed.
        result = h.poll_child(_string(h, state, step, "run_id", ""))
        if result is None:
            value = {"status": "running"}
        elif result.error is not None:
            # cleat#5227: a failed child is an answer with the child's error beside the status, as every guest states it.
            value = {"status": "failed"}
            if result.result:
                value["result"] = result.result
            if result.error:
                value["error"] = result.error
        else:
            value = {"status": "completed"}
            if result.result:
                value["result"] = result.result
        return {"kind": "ok", "value": value}
    if op == "side_effect_recorded":
        # The op under test is the lookup `side_effect` makes first (cleat#4113); the
        # closure's value is only what a fresh run records.
        value = _string(h, state, step, "value", "v")
        return _ok(h.side_effect(lambda: value))
    if op == "side_effect":
        # The op under test is the direct write (cleat#5169): no lookup, so on a replay the write is dispatched inside this step's brackets
        # and the host answers the recorded value whatever is passed.
        return _ok(h.host_side_effect(_string(h, state, step, "value", "v")))
    if op in ("call", "service"):
        return _ok_document(
            h.call(
                _string(h, state, step, "svc", "svc"),
                _string(h, state, step, "operation", "op"),
                _string(h, state, step, "request", "{}"),
            )
        )
    if op == "call_retry":
        non_retryable = _string(h, state, step, "non_retryable_errors", "")
        retry = RetryPolicy(
            max_attempts=_int(h, state, step, "max_attempts", 3),
            initial_interval_ms=_int(h, state, step, "initial_interval_ms", 1000),
            backoff_coefficient=_int(h, state, step, "backoff_coefficient_100x", 200) / 100,
            max_interval_ms=_int(h, state, step, "max_interval_ms", 30000),
            non_retryable_errors=non_retryable.split(",") if non_retryable else [],
        )
        return _ok_document(
            h.call_with_retry(
                _string(h, state, step, "svc", "svc"),
                _string(h, state, step, "operation", "op"),
                _string(h, state, step, "request", "{}"),
                retry,
            )
        )
    if op == "call_heartbeat":
        return _ok_document(
            h.call_with_heartbeat(
                _string(h, state, step, "svc", "svc"),
                _string(h, state, step, "operation", "op"),
                _string(h, state, step, "request", "{}"),
                _int(h, state, step, "heartbeat_interval_ms", 1000),
            )
        )
    if op == "send":
        h.send(
            _string(h, state, step, "svc", "svc"),
            _string(h, state, step, "operation", "op"),
            _string(h, state, step, "request", "{}"),
        )
        return {"kind": "ok"}
    if op == "schedule_invoke":
        h.schedule_invoke(
            _string(h, state, step, "svc", "svc"),
            _string(h, state, step, "operation", "op"),
            _string(h, state, step, "request", "{}"),
            _int(h, state, step, "delay_ms", 0),
        )
        return {"kind": "ok"}
    if op == "signal":
        h.signal_workflow(
            _string(h, state, step, "target", ""),
            _string(h, state, step, "signal_name", ""),
            _string(h, state, step, "payload", "{}"),
        )
        return {"kind": "ok"}
    if op == "child_workflow":
        return _ok(
            h.child_workflow(
                _string(h, state, step, "name", ""),
                _string(h, state, step, "input", "{}"),
            )
        )
    if op == "child_workflow_with_options":
        options = ChildWorkflowOptions(
            version=_int(h, state, step, "version", 0),
            priority=_int(h, state, step, "priority", 0),
        )
        return _ok(
            h.child_workflow_with_options(
                _string(h, state, step, "name", ""),
                _string(h, state, step, "input", "{}"),
                options,
            )
        )
    if op == "create_promise":
        ttl = _arg(h, state, step, "ttl_ms")
        return _ok(
            h.create_promise(
                _string(h, state, step, "name", ""),
                None if ttl is None else int(ttl),
            )
        )
    if op == "resolve_promise":
        h.resolve_promise(
            _string(h, state, step, "id", ""),
            _string(h, state, step, "value", ""),
        )
        return {"kind": "ok"}
    if op == "reject_promise":
        h.reject_promise(
            _string(h, state, step, "id", ""),
            _string(h, state, step, "error", ""),
        )
        return {"kind": "ok"}
    if op == "run_detached":
        h.run_detached(
            _string(h, state, step, "name", ""),
            _string(h, state, step, "input", "{}"),
        )
        return {"kind": "ok"}
    if op == "cron_create":
        # The four arguments are the call's replay identity as well as its parameters (engine/schedules.go:87-95), so each is passed as the case
        # names it and none is defaulted here: a variant that changes one of them has to change the guest's call, not this arm.
        return _ok(
            h.schedule_cron(
                _string(h, state, step, "name", ""),
                _string(h, state, step, "expr", ""),
                _string(h, state, step, "tz", ""),
                _string(h, state, step, "input", "{}"),
            )
        )
    if op == "cron_delete":
        # delete_cron answers a unit ok and raises for a failure or a refusal (cleat#5176), so the arm reports a bare ok like resolve_promise's.
        h.delete_cron(_string(h, state, step, "id", ""))
        return {"kind": "ok"}
    if op == "cron_list":
        # The SDK decodes the host's JSON array itself, so the value is the array on both guests (the Go arm's okDocument).
        return _ok(h.list_crons())
    if op == "fetch":
        # host_fetch dispatches the `fetch` WIT import; the SDK's `fetch()` routes through call("http", "fetch") and so is the durable-call row's op, not
        # this one. The response is a JSON document, decoded as the plugin arms' are.
        return _ok_document(
            h.host_fetch(
                _string(h, state, step, "method", ""),
                _string(h, state, step, "url", ""),
                _string(h, state, step, "headers", ""),
                _string(h, state, step, "body", ""),
            )
        )
    if op == "plugin_call":
        return _ok_document(
            h.plugin_call(
                _string(h, state, step, "plugin", ""),
                _string(h, state, step, "function", ""),
                _string(h, state, step, "input", ""),
            )
        )
    if op == "plugin_call_streaming":
        # One call, one yield: the SDK yields the whole stream as one parsed array (host_calls.py), which is the Go arm's channel drained into a
        # list. Neither arm normalises the other's shape (design 3.4).
        return _ok(
            list(
                h.plugin_call_streaming(
                    _string(h, state, step, "plugin", ""),
                    _string(h, state, step, "function", ""),
                    _string(h, state, step, "input", ""),
                )
            )
        )
    if op == "sleep":
        # sleep_ms, the millisecond form: sleep() only converts seconds and dispatches the same WIT function.
        h.sleep_ms(_int(h, state, step, "duration_ms", 0))
        return {"kind": "ok"}
    if op == "await_signals":
        result = h.await_signals_ms(
            _strings(h, state, step, "names"), _int(h, state, step, "timeout_ms", 0)
        )
        if result.timed_out:
            return {"kind": "timed_out"}
        return {
            "kind": "ok",
            "value": _document({"name": result.name, "payload": result.payload}),
        }
    if op == "wait_for_event_resumable":
        # wait_for_event_ms, the millisecond form: outside an update handler it dispatches durable-wait-for-event-resumable (host_calls.py), the one
        # import the script guest can reach; the plain one is reached only inside a handler (cleat#5181).
        return _ok_document(
            h.wait_for_event_ms(
                _string(h, state, step, "plugin", ""),
                _string(h, state, step, "function", ""),
                _string(h, state, step, "input", ""),
                _strings(h, state, step, "names"),
                _int(h, state, step, "timeout_ms", 0),
            )
        )
    if op == "wait_for_event":
        # The plain wait_for_event import, reached the way a running update handler reaches it but with no handler and no poll (cleat#5424). The
        # binding dispatches the plain import only while `_dispatching_updates` is set (host_calls.py:2913-2929), and it is set only inside
        # dispatch_updates (:3202), which is the route wait_for_event_in_handler takes. Here the arm sets the flag itself around the one public call and
        # restores it on every exit path, a stop included, so the binding takes its plain branch with the same import and arguments and
        # dispatches no update poll (dispatch_updates returns at once on the flag, :3195-3201).
        saved = h._dispatching_updates
        h._dispatching_updates = True
        try:
            return _ok_document(
                h.wait_for_event_ms(
                    _string(h, state, step, "plugin", ""),
                    _string(h, state, step, "function", ""),
                    _string(h, state, step, "input", ""),
                    _strings(h, state, step, "names"),
                    _int(h, state, step, "timeout_ms", 0),
                )
            )
        finally:
            h._dispatching_updates = saved
    if op == "wait_for_event_in_handler":
        # The real-world route: register an update handler that waits, then dispatch the pending updates. The earlier limitation was in this guest and
        # not in the SDK: it only ever registered a handler that answers nothing (`register_update_handler`, below). The handler's body calls the
        # public millisecond wait and keeps the answer or the failure in `box`, because the handler's own return value completes the update and
        # is not the step's outcome. A stop raised inside the handler is kept too and re-raised here, where the entry wrapper owns it.
        box = {}

        def _wait_in_handler(_payload):
            try:
                box["value"] = h.wait_for_event_ms(
                    _string(h, state, step, "plugin", ""),
                    _string(h, state, step, "function", ""),
                    _string(h, state, step, "input", ""),
                    _strings(h, state, step, "names"),
                    _int(h, state, step, "timeout_ms", 0),
                )
            except Exception as err:  # noqa: BLE001 - the step reports it; the update is completed with no result
                box["error"] = err

        h.register_update_handler(_string(h, state, step, "update", "wfe"), _wait_in_handler)
        h.dispatch_updates()
        if "error" in box:
            if isinstance(box["error"], SuspendSentinel):
                raise box["error"]
            return _raised(box["error"])
        if "value" not in box:
            raise RuntimeError("hostcallsscript: the update handler never ran, so the wait was never reached")
        return _ok_document(box["value"])
    if op == "await_child":
        return _ok(h.await_child(_string(h, state, step, "run_id", "")))
    if op == "await_all_children":
        results = h.await_all_children(_strings(h, state, step, "run_ids"))
        return {"kind": "ok", "value": [_child_document(r) for r in results]}
    if op == "await_any_child":
        result = h.await_any_child(_strings(h, state, step, "run_ids"))
        return {"kind": "ok", "value": _child_document(result)}
    if op == "await_promise":
        # await_promise_ms, the millisecond form: await_promise() converts seconds and dispatches the same WIT function.
        result = h.await_promise_ms(
            _string(h, state, step, "promise_id", ""), _int(h, state, step, "timeout_ms", 0)
        )
        if result.timed_out:
            return {"kind": "timed_out"}
        if result.rejected:
            # cleat#5227: a rejected promise is a raise with the reason in the text, as on every guest. On the core ABI the result word cannot
            # carry a rejection at all (both a rejection and a host error pack errCode 1), so the raise is the one answer all six can give; this
            # SDK's `rejected` flag is the native field it maps from, with no reading of the text.
            return {"kind": "raised", "text": result.result}
        return {"kind": "ok", "value": {"result": result.result}}
    if op == "continue_as_new":
        # The run suspends with `continue_as_new` on the host's next call, so this arm's `ok` is never written. A str is passed through _marshal
        # unchanged (host_calls.py:1497-1498).
        h.continue_as_new(_string(h, state, step, "input", "{}"))
        return {"kind": "ok"}
    if op == "continue_as_new_versioned":
        # The same call carrying a version; Go has no arm for it (#5190: its generated import disagrees with the host's registration).
        h.continue_as_new_versioned(_string(h, state, step, "input", "{}"), _int(h, state, step, "new_version", 0))
        return {"kind": "ok"}
    if op == "set_scope":
        return _ok(
            h.set_scope(
                _string(h, state, step, "object_type", ""),
                _string(h, state, step, "instance_key", ""),
            )
        )
    if op == "acquire_lock":
        # acquire_lock_ms, the millisecond form: acquire_lock() takes seconds and dispatches the same WIT function.
        acquired = h.acquire_lock_ms(
            _string(h, state, step, "key", ""), _int(h, state, step, "ttl_ms", 60000)
        )
        return {"kind": "ok", "value": acquired}
    if op == "release_lock":
        h.release_lock(_string(h, state, step, "key", ""))
        return {"kind": "ok"}
    if op == "set_query_state":
        h.set_query_state(_string(h, state, step, "key", ""), _string(h, state, step, "value", ""))
        return {"kind": "ok"}
    if op == "defer_phase":
        h.defer_phase(_bool(h, state, step, "on", False))
        return {"kind": "ok"}
    if op == "register_update_handler":
        # The WIT import takes only the name; the handler is guest memory the host never sees. This one answers no result.
        h.register_update_handler(_string(h, state, step, "name", ""), lambda payload: None)
        return {"kind": "ok"}
    if op == "complete_update":
        h.complete_update(
            _string(h, state, step, "request_id", ""),
            _string(h, state, step, "outcome", ""),
            _string(h, state, step, "err", ""),
        )
        return {"kind": "ok"}
    if op == "defer":
        body = step.get("body") or []
        return _ok(h.defer_func(lambda: _run_body(h, state, body, path + ".")))
    if op.strip() == "":
        raise RuntimeError("hostcallsscript: step has no op")
    return {"kind": "unsupported"}


def _ok(value):
    return {"kind": "ok", "value": value, "empty": value == ""}


def _number(value):
    return {"kind": "ok", "value": value}


def _ok_document(value):
    """`ok` for a result that is a JSON document: it is decoded, and a string that is not JSON is
    kept as a string (the Go guest's okDocument)."""
    if value != "":
        try:
            return {"kind": "ok", "value": _json.loads(value)}
        except ValueError:
            pass
    return _ok(value)


def _raised(err):
    """An SDK error as `raised`, with only the fields Python's public error exposes: `code` from
    `CleatCallError.call_error_code`, `retryable` from the class hierarchy, and `text`."""
    outcome = {"kind": "raised", "text": str(err)}
    if isinstance(err, CleatCallError):
        outcome["code"] = err.call_error_code
        outcome["retryable"] = isinstance(err, CleatCallTransientError)
    return outcome


@cleat_entry("run")
def run(h: HostCalls, nonce: str, steps: list, noBrackets: bool = False) -> dict:
    state = _State(nonce, not noBrackets)
    # _run_step settles every step's outcome and both of its brackets; a stop unwinds through this
    # loop to the entry wrapper, which reports the suspension (section 5.4).
    outcomes = [_run_step(h, state, step, str(i)) for i, step in enumerate(steps)]
    _bracket(h, state, "return")
    return {"outcomes": outcomes}
