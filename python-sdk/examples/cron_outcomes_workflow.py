"""delete_cron and list_crons outcomes -- what a guest receives for each way a call can end.

Fixture for engine/python_cron_outcomes_e2e_test.go (cleat#5176, cleat#5177).

``durable-delete-cron`` had NO return value, so a failed delete, a bad id and a
delete refused in a defer segment all reached the guest as a normal return with
nothing to say otherwise. ``durable-list-crons`` was ``-> string``, so a store
failure arrived as a successful string holding the refusal message. Both are now
``result<..., call-failure>`` and the SDK raises for the stop and the failures.
Each entry reports exactly what the SDK handed back, then makes a durable call, so
a test can tell a guest that STOPPED at the call from one that ran on past it.
"""

import json

from cleat_sdk import HostCalls, cleat_entry
from cleat_sdk.host_calls import SuspendSentinel


@cleat_entry("delete_cron_outcome")
def delete_cron_outcome(h: HostCalls, schedule_id: str) -> str:
    """Delete one schedule and report what the SDK handed back.

    A refusal is caught and reported by class and message so a test can assert
    on it; a stop is NOT caught (``SuspendSentinel`` must unwind).
    """
    try:
        got = h.delete_cron(schedule_id)
    except SuspendSentinel:
        raise
    except Exception as exc:
        return json.dumps({"raised": type(exc).__name__, "message": str(exc)})
    h.call("after", "side_effect", {})
    return json.dumps({"value": got})


@cleat_entry("list_crons_outcome")
def list_crons_outcome(h: HostCalls) -> str:
    """List the schedules and report what the SDK handed back (the parsed array, or the refusal)."""
    try:
        got = h.list_crons()
    except SuspendSentinel:
        raise
    except Exception as exc:
        return json.dumps({"raised": type(exc).__name__, "message": str(exc)})
    h.call("after", "side_effect", {})
    return json.dumps({"value": got})


@cleat_entry("delete_cron_after_defer")
def delete_cron_after_defer(h: HostCalls, schedule_id: str) -> str:
    """Delete one schedule with a defer registered, and let the defer body say how far the guest got.

    In a defer segment the delete is the frontier and the host refuses it with the stop, which must
    unwind the guest (``SuspendSentinel`` is not caught here) so the defer body still runs. The body
    names what the guest had done in the OPERATION of its call: ``saw-`` if the guest stopped at the
    delete, ``saw-deleted`` if it ran on past it. A guest that never received the refusal (the import
    had no return value until 0.8.0) is the second.
    """
    effects: list[str] = []
    h.defer_func(lambda: h.call("svc", "saw-" + "-".join(effects), {}))
    h.delete_cron(schedule_id)
    effects.append("deleted")
    h.call("svc", "after", {})
    return json.dumps({"value": "done"})
