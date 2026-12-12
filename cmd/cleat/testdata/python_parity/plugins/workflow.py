"""Parity fixture for cleat#4526: a workflow that names two plugins, one directly and one through a local module."""

import helper
from cleat_sdk.entry import cleat_entry
from cleat_sdk.host_calls import HostCalls


@cleat_entry("PlaceOrder")
def place_order(h: HostCalls, user_id: str) -> dict:
    h.plugin_call("audit-log", "record_event", {"user": user_id})
    return helper.notify(h, user_id)
