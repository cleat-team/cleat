"""create_promise outcomes -- what a guest receives for each way a create can end.

Fixture for engine/python_create_promise_outcomes_e2e_test.go (cleat#5170).

``durable-create-promise`` was typed ``-> string``, which flattened its failure
cases into values: a defer-segment refusal arrived as an EMPTY promise id (the
guest ran on past a call the host had refused) and a replay divergence arrived as
the divergence message used AS the id. It is now
``result<string, call-failure>``, and the SDK raises for both. The entry reports
exactly what the SDK handed back, then makes a durable call, so a test can tell a
guest that STOPPED at the create from one that ran on past it.
"""

import json

from cleat_sdk import HostCalls, cleat_entry
from cleat_sdk.host_calls import SuspendSentinel


@cleat_entry("create_promise_outcome")
def create_promise_outcome(h: HostCalls, name: str) -> str:
    """Create ``name`` and report what the SDK handed back.

    A host refusal or a replay divergence is caught and reported by class and
    message so a test can assert on it; a stop is NOT caught (``SuspendSentinel``
    must unwind).
    """
    try:
        got = h.create_promise(name)
    except SuspendSentinel:
        raise
    except Exception as exc:
        return json.dumps({"raised": type(exc).__name__, "message": str(exc)})
    h.call("after", "side_effect", {})
    return json.dumps({"id": got})
