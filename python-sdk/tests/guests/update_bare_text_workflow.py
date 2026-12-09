"""The guest behind cleat#4672: what a Python update handler observes when the host refuses its bare-text result.

``engine/python_update_handler_round_trip_test.go`` compiles this file and runs it on the real engine. The guest registers two update handlers: ``plain``
returns bare text (through a ``# type: ignore``, the only way to write that past the type), and ``json`` returns a JSON document as a control. It wraps the
SDK's host import ``complete_update`` so that the raw word the host answered is recorded per request, runs ``dispatch_updates``, and returns what it saw as its own
result for the test to read back. Nothing here decides what is right: the test does.

Run on its own it needs a host that serves two update requests, so it is a fixture and not an example, and it lives under ``tests/`` for that reason.
"""

import json
from dataclasses import dataclass
from typing import Any

import cleat_sdk.host_calls as host_calls
from cleat_sdk import HostCalls, cleat_entry, raw_json
from cleat_sdk.host_calls import SuspendSentinel


@dataclass
class Req:
    user_id: str


@cleat_entry("bare_text_update")
def bare_text_update(h: HostCalls, request: Req) -> str:
    obs: dict[str, Any] = {
        "handler_runs": 0,
        # request id (the host's own composite key, as the import receives it) -> the raw word the host import answered.
        "raw_returns": {},
        # False when dispatch_updates returned normally; otherwise "<ExceptionType>: <message>" of what escaped it.
        "complete_update_raised": None,
        "events": [],
    }

    real = host_calls._import_cleat_complete_update

    def spy(request_id: str, outcome: str, err: str) -> int:
        word = real(request_id, outcome, err)
        obs["raw_returns"][request_id] = word
        return word

    def plain(payload: str) -> str:
        obs["handler_runs"] += 1
        obs["events"].append("handler entered")
        return "done"  # type: ignore[return-value]

    h.register_update_handler("plain", plain)
    h.register_update_handler("json", lambda payload: raw_json('{"ok":true}'))

    host_calls._import_cleat_complete_update = spy
    try:
        try:
            h.dispatch_updates()
            obs["complete_update_raised"] = False
        except SuspendSentinel:
            raise  # a stopping run is not an observation; let the engine see it
        except BaseException as exc:  # noqa: BLE001 -- recording what escaped is the point
            obs["complete_update_raised"] = f"{type(exc).__name__}: {exc}"
    finally:
        host_calls._import_cleat_complete_update = real
    obs["events"].append("dispatch_updates returned to the workflow body")
    return json.dumps(obs)
