"""The cross-SDK defer-suspension fixture (ABI.md section 2.10c, cleat#4183)."""

from cleat_sdk import HostCalls, cleat_entry


@cleat_entry("defer_suspends_in_drain")
def defer_suspends_in_drain(h: HostCalls) -> dict:
    h.defer_func(lambda: h.call("cleanup", "older", {}))

    def newer() -> None:
        h.call("cleanup", "newer_before", {})
        h.sleep_ms(60000)
        h.call("cleanup", "newer_after", {})

    h.defer_func(newer)
    h.call("work", "body", {})
    return {"result": "done"}
