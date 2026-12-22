"""poll_update and set_scope outcomes -- what a guest receives for each way a call can end.

Fixture for engine/python_string_callback_outcomes_e2e_test.go (cleat#5145).

``durable-poll-update`` and ``set-scope`` were typed ``-> string``, which flattened
their failure cases into values: a poll or a set-scope refused in a defer segment
arrived as the EMPTY string (which means "nothing pending" and "no previous scope",
so the guest ran on past a call the host had refused), and a set-scope store
failure or replay divergence arrived as "" or as the divergence text used AS the
previous scope. Both are now ``result<string, call-failure>``, and the SDK raises
for the stop and the failures. Each entry reports exactly what the SDK handed back,
then makes a durable call, so a test can tell a guest that STOPPED at the call from
one that ran on past it.
"""

import json

from cleat_sdk import HostCalls, cleat_entry
from cleat_sdk.host_calls import SuspendSentinel


@cleat_entry("poll_update_outcome")
def poll_update_outcome(h: HostCalls) -> str:
    """Poll once and report what the SDK handed back.

    A refusal is caught and reported by class and message so a test can assert
    on it; a stop is NOT caught (``SuspendSentinel`` must unwind).
    """
    try:
        got = h.poll_update()
    except SuspendSentinel:
        raise
    except Exception as exc:
        return json.dumps({"raised": type(exc).__name__, "message": str(exc)})
    h.call("after", "side_effect", {})
    return json.dumps({"value": got})


@cleat_entry("set_scope_outcome")
def set_scope_outcome(
    h: HostCalls,
    object_type: str,
    instance_key: str,
    then_type: str = "",
    then_key: str = "",
) -> str:
    """Set a scope, optionally set a second one, and report what the SDK handed back.

    ``value`` is the previous scope the LAST call returned; ``first`` is the
    previous scope the first call returned when a second one was made. A refusal
    is caught and reported by class and message; a stop is NOT caught.
    """
    try:
        first = h.set_scope(object_type, instance_key)
        got = first
        if then_type:
            got = h.set_scope(then_type, then_key)
    except SuspendSentinel:
        raise
    except Exception as exc:
        return json.dumps({"raised": type(exc).__name__, "message": str(exc)})
    h.call("after", "side_effect", {})
    return json.dumps({"first": first, "value": got})
