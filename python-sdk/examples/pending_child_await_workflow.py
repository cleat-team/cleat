"""Awaiting a child that has not finished — what a Python guest does next.

Fixture for engine/python_pending_child_await_e2e_test.go (cleat#3429, cleat#5185).

The host answers a wait on an unfinished child by recording the wait, setting
its suspension, and answering ``err(suspended)``: the three awaits are typed
``result<string, call-failure>``, so the SDK raises ``SuspendSentinel`` on it, in
an ordinary segment, a host defer segment and the guest's own drain alike. Each
entry here follows the await with a durable call that has a side effect, because
the question is not only what the await returns but whether the workflow RUNS ON
past it before the run suspends.
"""

import json

from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("await_child_pending")
def await_child_pending(h: HostCalls, pending: str) -> str:
    got = h.await_child(pending)
    h.call("after", "side_effect", {})
    return json.dumps({"bytes": len(got)})


@cleat_entry("await_all_children_pending")
def await_all_children_pending(h: HostCalls, pending: str) -> str:
    got = h.await_all_children([pending])
    h.call("after", "side_effect", {})
    return json.dumps({"results": len(got)})


@cleat_entry("await_any_child_pending")
def await_any_child_pending(h: HostCalls, pending: str) -> str:
    h.await_any_child([pending])
    h.call("after", "side_effect", {})
    return "done"


@cleat_entry("await_child_with_defer")
def await_child_with_defer(h: HostCalls, pending: str) -> str:
    """A cleanup, a wait on an unfinished child, then a side effect.

    Replayed as a DEFER SEGMENT (the workflow was terminated while it waited),
    the host must still run the cleanup and must not run the side effect.
    """
    h.defer_func(lambda: h.call("cleanup", "release", {}))
    h.await_child(pending)
    h.call("after", "side_effect", {})
    return "done"


@cleat_entry("defer_drain_stops_at_a_pending_await")
def defer_drain_stops_at_a_pending_await(h: HostCalls, pending: str) -> str:
    """The guest's OWN drain, with a defer body that waits on an unfinished child.

    The body fails, so the guest runs its defers itself. Defers run last to
    first: B waits on the pending child and then calls, and A was queued before
    it. The await answers ``err(suspended)``, so B unwinds and the drain STOPS
    (ABI.md R1): neither B's call nor A runs on this segment. The wake replays
    the body, and the drain runs them once the child has finished.
    """
    h.defer_func(lambda: h.call("cleanup", "A", {}))

    def b() -> None:
        h.await_child(pending)
        h.call("cleanup", "B", {})

    h.defer_func(b)
    h.call("work", "body", {})
    raise RuntimeError("boom")


def _defer_body_awaiting(h: HostCalls, wait) -> str:
    """A cleanup A, then a NEWER defer that waits on a pending child and calls ``after``.

    The body returns, so the guest drains: the newer defer runs first, its wait
    answers ``err(suspended)``, and R1 stops the drain before ``after`` and before A.
    """
    h.defer_func(lambda: h.call("cleanup", "A", {}))

    def d() -> None:
        wait()
        h.call("cleanup", "after", {})

    h.defer_func(d)
    return "done"


@cleat_entry("defer_body_awaits_child")
def defer_body_awaits_child(h: HostCalls, pending: str) -> str:
    return _defer_body_awaiting(h, lambda: h.await_child(pending))


@cleat_entry("defer_body_awaits_all_children")
def defer_body_awaits_all_children(h: HostCalls, pending: str) -> str:
    return _defer_body_awaiting(h, lambda: h.await_all_children([pending]))


@cleat_entry("defer_body_awaits_any_child")
def defer_body_awaits_any_child(h: HostCalls, pending: str) -> str:
    return _defer_body_awaiting(h, lambda: h.await_any_child([pending]))
