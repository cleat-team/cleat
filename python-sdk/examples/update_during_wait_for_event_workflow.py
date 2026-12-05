"""A Python guest that waits for an event while an update arrives (cleat#4539).

The guest of ``engine/python_wait_for_event_update_wake_test.go``; the Python twin of
``examples/rust-workflow``'s ``update_during_wait_for_event`` entry, which
``engine/rust_wait_for_event_update_wake_test.go`` drives through the same engine-side driver.

It registers one update handler, waits 60 seconds for ``claimplug/claim`` to claim
``__evt:claim``, and returns what happened: how many updates the handler applied, the event it
got (empty on a timeout), and whether the wait failed. The test asserts when the update was
handled from the history, not from this result -- the result only says it was applied exactly
once and that the guest completed.

No Python workflow should read this file as an example of an application: the wait it makes is
the SDK's own ``wait_for_event``, and this entry exists so a real component can be measured.
"""

import json

from cleat_sdk import CleatCallError, HostCalls, cleat_entry, raw_json
from cleat_sdk.host_calls import SuspendSentinel


@cleat_entry("update_during_wait_for_event")
def update_during_wait_for_event(h: HostCalls, mode: str = "") -> str:
    """Wait for the claim, dispatch whatever arrives during it, and report.

    ``mode`` is accepted and unused: the engine-side driver sends ``{"mode": ""}`` to every guest
    it drives (the Rust and Go fixtures read it), so this entry takes the same input shape. A
    stop is re-raised, never caught: it must unwind the guest.
    """
    applied = 0

    def bump(_payload: str):
        nonlocal applied
        applied += 1
        return raw_json(json.dumps({"n": applied}))

    h.register_update_handler("bump", bump)
    try:
        event = h.wait_for_event("claimplug", "claim", {}, ["__evt:claim"], 60)
        error = ""
    except SuspendSentinel:
        raise
    except CleatCallError as exc:
        event, error = "", str(exc)
    # The wait returns at its original deadline; an update that arrived after the hold's last
    # recheck is still pending here, and this dispatch point is where the guest handles it.
    h.dispatch_updates()
    return json.dumps({"n": applied, "event": event, "failed": bool(error), "error": error})
