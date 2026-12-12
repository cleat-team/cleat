"""Fixture for the ``JsonText`` guarantee (cleat#4671). Never imported or run.

``JsonText`` is a ``typing.NewType``, erased at run time, so "an update handler
cannot return bare text" is a claim only a type checker can make. This module
holds the forms that must be rejected and the forms that must be accepted, and
``scripts/check_types.py`` runs mypy over it and compares what mypy reports
with the markers below, line by line:

* ``# expect: a, b``  -- mypy must report exactly these error codes on the line.
* ``# good: name``    -- mypy must report nothing on the line.

An unmarked line must report nothing. pytest does not collect this file (its
name is not ``test_*``); the runner is the only thing that reads it.
"""

from cleat_sdk import HostCalls, JsonText, LocalHostCalls, json_text, raw_json


def bad_forms(h: HostCalls, lh: LocalHostCalls) -> None:
    h.register_update_handler("bare", lambda p: "done")  # expect: arg-type, return-value

    def typed(payload: str) -> str:
        return "done"

    h.register_update_handler("typed", typed)  # expect: arg-type
    lh.register_update_handler("bare", lambda p: "done")  # expect: arg-type, return-value


def good_forms(h: HostCalls) -> None:
    h.register_update_handler("j", lambda p: json_text("done"))  # good: json_text
    h.register_update_handler("r", lambda p: raw_json('"done"'))  # good: raw_json
    h.register_update_handler("n", lambda p: None)  # good: none

    def ok(payload: str) -> JsonText:
        return json_text(payload)

    h.register_update_handler("ok", ok)  # good: jsontext_return

    # A known gap, stated in docs/how-to/call-an-update.md: an unannotated def
    # gives the checker no return type to refuse. If mypy ever starts reporting
    # this line the check goes red, and that page has to change with it.
    def un(payload):
        return "x"

    h.register_update_handler("un", un)  # good: unannotated_passes
