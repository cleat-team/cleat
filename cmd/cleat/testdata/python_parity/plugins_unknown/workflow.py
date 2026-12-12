"""Parity fixture for cleat#4526: one plugin by literal and one chosen at run time (plugin_deps_unknown)."""

from cleat_sdk.entry import cleat_entry
from cleat_sdk.host_calls import HostCalls


@cleat_entry("PlaceOrder")
def place_order(h: HostCalls, user_id: str, which: str) -> dict:
    h.plugin_call("audit-log", "record_event", {"user": user_id})
    return {"echo": h.plugin_call(which, "run", {})}
