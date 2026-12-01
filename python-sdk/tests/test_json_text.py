"""cleat#4615: an update handler's result is a JSON document by construction.

``JsonText`` is a ``typing.NewType``, so the guarantee that a handler cannot return bare text is
a static one, given by the author's own mypy or pyright, and nothing in this repository's CI
runs a type checker over a workflow. What IS tested here is what ``json_text`` and ``raw_json``
do at run time, and -- stated as a test so a future change is a decision -- that a handler which
returns bare text still runs.
"""

from __future__ import annotations

import json

import pytest

import cleat_sdk
from cleat_sdk import JsonText, json_text, raw_json
from cleat_sdk.local_host import LocalHostCalls


class TestJsonText:
    def test_json_text_encodes_a_value_once(self) -> None:
        assert json_text("done") == '"done"'
        assert json_text(42) == "42"
        assert json_text(None) == "null"
        assert json_text({"approved": True}) == '{"approved": true}'
        assert json_text([1, 2]) == "[1, 2]"
        # Text that looks like JSON is still a string here, not a second document.
        assert json_text('{"a":1}') == '"{\\"a\\":1}"'

    @pytest.mark.parametrize("bad", [float("nan"), float("inf"), float("-inf")])
    def test_json_text_refuses_what_json_cannot_say(self, bad: float) -> None:
        with pytest.raises(ValueError, match="not encodable as JSON"):
            json_text(bad)

    def test_json_text_refuses_a_type_json_cannot_encode(self) -> None:
        with pytest.raises(ValueError, match="not encodable as JSON"):
            json_text(object())
        circular: list = []
        circular.append(circular)
        with pytest.raises(ValueError, match="not encodable as JSON"):
            json_text(circular)

    @pytest.mark.parametrize(
        "ok", ['{"approved":true}', '"done"', "42", "null", "[1,2]", ' {"a" : 1} ', "1e999", "-0"]
    )
    def test_raw_json_passes_a_document_through_unchanged(self, ok: str) -> None:
        assert raw_json(ok) == ok

    @pytest.mark.parametrize(
        "bad",
        [
            "done", "", "   ", '{"a":', "{'a':1}", 'done"', "01", "1.", "+1", "NaN", "Infinity",
            "-Infinity", "[1,]", "{} {}", '"a\tb"', "tru", "\xa01"
        ],
    )  # fmt: skip
    def test_raw_json_refuses_text_that_is_not_a_document(self, bad: str) -> None:
        with pytest.raises(ValueError, match=r"not a JSON document.*json_text\(value\)"):
            raw_json(bad)

    def test_raw_json_does_not_encode_again_and_says_what_to_use(self) -> None:
        # The pair that must not be confused: the same text through each.
        assert raw_json('"a"') != json_text('"a"')
        with pytest.raises(ValueError) as info:
            raw_json("done")
        assert "'done'" in str(info.value), "the error must quote what it was given"

    def test_raw_json_refuses_non_text(self) -> None:
        with pytest.raises(TypeError, match="json_text"):
            raw_json({"a": 1})  # type: ignore[arg-type]
        with pytest.raises(TypeError):
            raw_json(None)  # type: ignore[arg-type]

    def test_deep_nesting_is_refused_rather_than_crashing(self) -> None:
        # Measured on 3.9 and 3.12: json.loads raises RecursionError past about a thousand
        # levels. The host accepts ten thousand, so this errs toward refusing.
        assert raw_json("[" * 100 + "]" * 100)
        with pytest.raises(ValueError, match="not a JSON document"):
            raw_json("[" * 100_000 + "]" * 100_000)

    def test_a_result_is_a_str_to_the_wire(self) -> None:
        # The wire is unchanged by this type: what reaches the host is the document text.
        assert isinstance(json_text({"a": 1}), str)
        assert json.loads(json_text({"a": 1})) == {"a": 1}

    def test_the_names_are_exported(self) -> None:
        for name in ("JsonText", "json_text", "raw_json"):
            assert name in cleat_sdk.__all__, f"{name} is not in cleat_sdk.__all__"


class TestHandlersReturningJsonText:
    def test_a_handler_returning_none_completes_with_no_result_and_no_error(self) -> None:
        host = LocalHostCalls()
        host.register_update_handler("nothing", lambda payload: None)
        host.enqueue_update("nothing", "{}", "")
        host.dispatch_updates()
        (name, _rid, result, error) = host.completed_updates()[0]
        assert (name, result, error) == ("nothing", "", "")

    def test_a_handler_whose_raw_json_refuses_answers_with_the_error(self) -> None:
        # The author's mistake surfaces at the author's line, as the caller's error.
        host = LocalHostCalls()
        host.register_update_handler("plain", lambda payload: raw_json("done"))
        host.enqueue_update("plain", "{}", "")
        host.dispatch_updates()
        (_name, _rid, result, error) = host.completed_updates()[0]
        assert result == ""
        assert "not a JSON document" in error and "'done'" in error

    def test_a_handler_returning_bare_text_still_runs_at_run_time(self) -> None:
        # THE LIMIT OF THIS TYPE, as a test. JsonText is erased at run time, so a handler
        # that returns bare text is a type error under mypy or pyright (where the return type is visible) and nothing else here:
        # the SDK does not check, and the host's check (cleat#4611) is what refuses it.
        # If a run-time check is ever added, this test should change on purpose.
        host = LocalHostCalls()
        host.register_update_handler("plain", lambda payload: "done")  # type: ignore[arg-type,return-value]
        host.enqueue_update("plain", "{}", "")
        host.dispatch_updates()
        (_name, _rid, result, error) = host.completed_updates()[0]
        assert (result, error) == ("done", "")


def test_jsontext_is_a_newtype_over_str() -> None:
    # JsonText(...) does not check, which is why the docstring tells authors to use the helpers.
    assert JsonText("not json") == "not json"
