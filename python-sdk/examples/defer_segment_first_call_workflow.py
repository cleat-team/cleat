"""One host call made first from a defer segment's body, and what the guest saw of it.

Fixture for engine/python_defer_segment_body_first_call_e2e_test.go (cleat#4101).

The entry registers a defer whose body names, in the OPERATION of its one service call, how far the
guest got: ``saw-`` if the guest stopped at the call under test, ``saw-<effects>`` if it ran on past
it. Then it makes exactly one call, chosen by ``mode``, and records what the call handed back.

The run ends in a suspension whenever the host refuses a later call of a stopped workflow, so a check
on the suspension, or on the calls the guest could still make, passes against a guest that ignored the
stop; the defer body's operation name does not. ``SuspendSentinel`` is deliberately not caught.
"""

import json

from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("first_call")
def first_call(h: HostCalls, mode: str, arg: str) -> str:
    """Make the one call ``mode`` names, with ``arg`` as its key or id, then one ordinary call."""
    effects: list[str] = []
    h.defer_func(lambda: h.call("svc", "saw-" + "-".join(effects), {}))

    if mode == "resolve_promise":
        h.resolve_promise(arg, '"v"')
    elif mode == "reject_promise":
        h.reject_promise(arg, "no")
    elif mode == "reply_to_signal":
        h.reply_to_signal(arg, '"r"')
    elif mode == "await_promise_ms":
        got = h.await_promise_ms(arg, 60000)
        if got.timed_out:
            effects.append("timedout")
        elif got.rejected:
            effects.append("rejected")
        else:
            effects.append("resolved")
    elif mode == "list_crons":
        effects.append(f"n{len(h.list_crons())}")
    elif mode == "acquire_lock_ms":
        effects.append("true" if h.acquire_lock_ms(arg, 3600000) else "false")
    elif mode == "release_lock":
        h.release_lock(arg)
    else:
        raise ValueError("unknown mode " + mode)

    effects.append("returned")
    h.call("svc", "after", {})
    return json.dumps({"effects": effects})
