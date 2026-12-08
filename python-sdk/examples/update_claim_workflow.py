"""Update claim workflow - registers one update handler, dispatches once, and returns.

The guest of ``engine/python_update_handler_round_trip_test.go`` (cleat#4615). No Python
entry point ran an update handler against the real engine before this one: the SDK's own
tests drive ``dispatch_updates`` through ``LocalHost``, which has no host to complete a
request against, so a change to the handler's type could break the wire with every Python
test green. The handler's answer is a fixed object so the test can read it back from the
caller's promise. ``dispatch_updates`` is called by hand because this entry makes no other
host call that is a dispatch point.
"""

import json
from dataclasses import dataclass

from cleat_sdk import HostCalls, cleat_entry, raw_json


@dataclass
class ClaimRequest:
    user_id: str


@cleat_entry("claim_update")
def claim_update(h: HostCalls, request: ClaimRequest) -> str:
    """Register the "claim" handler, deliver what is pending, return."""
    h.register_update_handler("claim", lambda payload: raw_json('{"claimed":true}'))
    h.dispatch_updates()
    return json.dumps({"status": "done", "user_id": request.user_id})
