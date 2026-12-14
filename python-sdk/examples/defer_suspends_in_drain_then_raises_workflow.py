"""The defer-suspension fixture's error path (ABI.md section 2.10c R1, cleat#4183).

The same two defers as defer_suspends_in_drain_workflow.py, and a body that RAISES after its call, so the guest drain that
runs is the one in @cleat_entry's error handler rather than the one after a returning body. Kept in its own module: a module
with two entries dispatches on a "__cleat_entry__" input key, and the cross-SDK fixture's input is {}.
"""

from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("defer_suspends_in_drain_then_raises")
def defer_suspends_in_drain_then_raises(h: HostCalls) -> dict:
    h.defer_func(lambda: h.call("cleanup", "older", {}))

    def newer() -> None:
        h.call("cleanup", "newer_before", {})
        h.sleep_ms(60000)
        h.call("cleanup", "newer_after", {})

    h.defer_func(newer)
    h.call("work", "body", {})
    raise RuntimeError("defer_suspends_in_drain_then_raises: the body fails after its call, on purpose")
