"""``update_caller``: who sent the update the running handler is serving.

cleat#4514, the Python half.  These fake the two WASM bindings the dispatch loop
uses, so they pin the SDK's own state machine without a host or a database:

- inside a handler it is the delivered caller;
- outside, and after the dispatch returns, it is ``None``;
- the second of two updates sees ``None`` when it carried no caller, even
  though the first did -- the clear is what makes that true, not the second
  delivery writing a zero;
- a handler that raises still leaves ``None``;
- a caller document that is not a JSON object is "no caller", matching Go.

``_USING_WASM`` and the two import globals live at MODULE scope and are read
inside the methods, so they are patched on the module; patching the instance
would do nothing and the test would pass vacuously.
"""

from __future__ import annotations

import pytest

import cleat_sdk.host_calls as hc_mod
from cleat_sdk.host_calls import HostCalls
from cleat_sdk.json_text import raw_json


def _host(monkeypatch: pytest.MonkeyPatch, envelopes: list[str]) -> HostCalls:
    it = iter(envelopes)

    def poll() -> str:
        return next(it, "")

    monkeypatch.setattr(hc_mod, "_USING_WASM", True)
    monkeypatch.setattr(hc_mod, "_import_cleat_poll_update", poll)
    monkeypatch.setattr(hc_mod, "_import_cleat_complete_update", lambda *a: 0)
    # register_update_handler always calls its binding, whatever _USING_WASM
    # says, so it needs a fake too.
    monkeypatch.setattr(hc_mod, "_import_cleat_register_update_handler", lambda *a: 0)
    return HostCalls()


def test_update_caller_inside_a_handler_is_the_delivered_caller(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    h = _host(
        monkeypatch,
        [
            '{"name":"approve","payload":"{}","request_id":"r1",'
            '"caller":{"sub":"key:abc"}}'
        ],
    )
    seen: list[tuple[str, str] | None] = []
    h.register_update_handler(
        "approve", lambda payload: (seen.append(h.update_caller()), raw_json("{}"))[1]
    )

    h.dispatch_updates()

    assert seen == [("key:abc", '{"sub":"key:abc"}')], (
        f"the handler did not see the delivered caller: {seen!r}"
    )


def test_a_non_ascii_subject_keeps_its_utf8_text_in_the_document(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # ``document`` is re-encoded, not the envelope's original text, so it needs
    # ensure_ascii=False to match the Go accessor's UTF-8 bytes: the default
    # would render this subject as "José" and the twins' documents would
    # differ for the same caller.
    h = _host(
        monkeypatch,
        [
            '{"name":"approve","payload":"{}","request_id":"r1",'
            '"caller":{"sub":"José"}}'
        ],
    )
    seen: list[tuple[str, str] | None] = []
    h.register_update_handler(
        "approve", lambda payload: (seen.append(h.update_caller()), raw_json("{}"))[1]
    )

    h.dispatch_updates()

    assert seen == [("José", '{"sub":"José"}')], (
        f"the document escaped a non-ASCII subject: {seen!r}"
    )


def test_update_caller_outside_a_handler_is_none(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # The delivered update carries a caller, or this assertion would hold
    # whether or not the clear runs.
    h = _host(
        monkeypatch,
        [
            '{"name":"approve","payload":"{}","request_id":"r1",'
            '"caller":{"sub":"key:abc"}}'
        ],
    )
    ran: list[bool] = []
    h.register_update_handler(
        "approve", lambda payload: (ran.append(True), raw_json("{}"))[1]
    )

    h.dispatch_updates()

    assert ran, "control: the handler did not run, so this proves nothing"
    # Read AFTER dispatch_updates returns: a handler finished and the state must
    # not survive it.
    assert h.update_caller() is None, (
        "the caller of an update that has finished leaked into whatever runs next"
    )


def test_the_second_of_two_updates_without_a_caller_sees_none(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    h = _host(
        monkeypatch,
        [
            '{"name":"first","payload":"{}","request_id":"r1",'
            '"caller":{"sub":"key:abc"}}',
            '{"name":"second","payload":"{}","request_id":"r2"}',
        ],
    )
    first: list[tuple[str, str] | None] = []
    second: list[tuple[str, str] | None] = []
    h.register_update_handler(
        "first", lambda payload: (first.append(h.update_caller()), raw_json("{}"))[1]
    )
    h.register_update_handler(
        "second", lambda payload: (second.append(h.update_caller()), raw_json("{}"))[1]
    )

    h.dispatch_updates()

    assert first == [("key:abc", '{"sub":"key:abc"}')], f"control: {first!r}"
    assert second == [None], (
        f"the second update carried no caller but saw {second!r} -- the previous "
        "delivery's caller leaked into it"
    )


def test_a_raising_handler_still_clears_the_caller(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    h = _host(
        monkeypatch,
        [
            '{"name":"boom","payload":"{}","request_id":"r1",'
            '"caller":{"sub":"key:abc"}}'
        ],
    )

    def boom(payload: str) -> object:
        raise RuntimeError("handler exploded")

    h.register_update_handler("boom", boom)

    h.dispatch_updates()

    assert h.update_caller() is None, (
        "a handler that raised left the caller set: the clear must be in a "
        "finally, not on the success path"
    )


def test_a_non_object_caller_document_is_no_caller(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    # Go requires a JSON object; Python must agree, or the two accessors
    # documented as twins answer "is there one" differently for one envelope.
    envelopes = [
        '{"name":"u","payload":"{}","request_id":"r1","caller":null}',
        '{"name":"u","payload":"{}","request_id":"r2","caller":"x"}',
        '{"name":"u","payload":"{}","request_id":"r3","caller":[1]}',
    ]
    h = _host(monkeypatch, envelopes)
    seen: list[tuple[str, str] | None] = []
    h.register_update_handler(
        "u", lambda payload: (seen.append(h.update_caller()), raw_json("{}"))[1]
    )

    h.dispatch_updates()

    assert seen == [None, None, None], (
        f"a non-object caller document reported a caller: {seen!r}"
    )
