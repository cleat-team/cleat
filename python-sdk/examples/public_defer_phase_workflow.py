"""``HostCalls.defer_phase`` called by workflow code — the fixture for the public binding (cleat#5192).

The SDK's own drain brackets every deferred function with ``defer_phase``. This
workflow makes the bracket itself, around one call from the body, so the host
marks that call and no other. It is the Python half of
engine/a_public_defer_phase_call_marks_only_the_calls_it_brackets_test.go.
"""

from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("public_defer_phase_probe")
def public_defer_phase_probe(h: HostCalls) -> str:
    """Three calls, the middle one inside a ``defer_phase`` bracket."""
    h.call("before", "run", {})
    h.defer_phase(True)
    h.call("inside", "run", {})
    h.defer_phase(False)
    h.call("after", "run", {})
    return "done"
