"""``await_child``, ``await_all_children`` and ``await_any_child`` decode ``result<string, call-failure>`` (cleat#5185).

The three imports were typed ``-> string``, so a child that had not finished reached a
Python guest as an empty answer in a defer segment or the guest's own drain: for
``await_child`` that is ``""``, for ``await_all_children`` it read as ``[]`` ("no
children") and for ``await_any_child`` as a raised error. The guest then ran on behind
an unfinished wait. The host now answers ``err(suspended)`` in every context, and all
three wrappers go through ``_call_or_raise``, the decoder ``create_promise`` and
``poll_update`` use.

These are the guest half and run in milliseconds. The end-to-end half builds a real
component and runs it: engine.TestPythonGuestsOwnDeferDrainStopsAtAPendingChildAwait,
TestPythonGuestsDeferBodyAwaitingAPendingChildStopsTheDrain.
"""

from __future__ import annotations

import json

import pytest

import cleat_sdk.host_calls as hc
from cleat_sdk import HostCalls
from cleat_sdk.host_calls import ChildResult, CleatCallError, SuspendSentinel


class _Suspended:
    """Stands in for ``call-failure.suspended`` (see test_call_outcomes)."""


class _CallError:
    def __init__(self, code: int, message: str) -> None:
        self.code = code
        self.message = message


class _Failed:
    def __init__(self, code: int, message: str) -> None:
        self.value = _CallError(code, message)


@pytest.fixture(autouse=True)
def _suspended_is_the_sdks_own_class(monkeypatch):
    monkeypatch.setattr(hc, "_CallFailureSuspended", _Suspended)


def _raising(value):
    def impl(*_args):
        err = hc._WitErr()
        err.value = value
        raise err

    return impl


def _patch(monkeypatch, name: str, impl) -> None:
    monkeypatch.setattr(hc, name, impl, raising=False)


# (import to patch, the call under test). The wrappers differ in what they do with an ``ok``; they must not differ in what an ``err`` does.
_CALLS = {
    "await_child": ("_import_cleat_await_child", lambda h: h.await_child("run-a")),
    "await_all_children": (
        "_import_cleat_await_all_children",
        lambda h: h.await_all_children(["run-a"]),
    ),
    "await_any_child": ("_import_cleat_await_any_child", lambda h: h.await_any_child(["run-a"])),
}


@pytest.mark.parametrize("name", sorted(_CALLS))
class TestEveryAwaitTreatsTheErrCasesTheSameWay:
    def test_suspended_unwinds(self, monkeypatch, name):
        """The whole point: before the change a pending await was an empty answer and the guest ran on."""
        imp, call = _CALLS[name]
        _patch(monkeypatch, imp, _raising(_Suspended()))
        with pytest.raises(SuspendSentinel):
            call(HostCalls())

    def test_failed_raises_a_call_error_carrying_the_message(self, monkeypatch, name):
        imp, call = _CALLS[name]
        _patch(monkeypatch, imp, _raising(_Failed(0, "child exploded")))
        with pytest.raises(CleatCallError) as exc:
            call(HostCalls())
        assert "child exploded" in str(exc.value)

    def test_a_non_string_ok_is_refused_not_read_as_an_answer(self, monkeypatch, name):
        """A core-module build handing back a packed integer is not a component-path answer."""
        imp, call = _CALLS[name]
        _patch(monkeypatch, imp, lambda *_a: 0)
        with pytest.raises(TypeError):
            call(HostCalls())


class TestOk:
    def test_await_child_returns_the_result_text(self, monkeypatch):
        _patch(monkeypatch, "_import_cleat_await_child", lambda _rid: '{"v":1}')
        assert HostCalls().await_child("run-a") == '{"v":1}'

    def test_await_child_ok_empty_is_a_result_not_a_stop(self, monkeypatch):
        """``ok("")`` is a child that returned nothing. A stop is a different arm, so the two cannot be confused."""
        _patch(monkeypatch, "_import_cleat_await_child", lambda _rid: "")
        assert HostCalls().await_child("run-a") == ""

    def test_await_all_children_reads_the_document(self, monkeypatch):
        doc = json.dumps([{"run_id": "run-a", "result": "1"}, {"run_id": "run-b", "result": "", "error": "boom"}])
        _patch(monkeypatch, "_import_cleat_await_all_children", lambda _ids: doc)
        got = HostCalls().await_all_children(["run-a", "run-b"])
        assert got == [ChildResult("run-a", "1", None), ChildResult("run-b", "", "boom")]

    def test_await_all_children_never_returns_an_empty_list_for_an_empty_answer(self, monkeypatch):
        """``""`` used to mean "no children", and was also a pending wait. It is neither now: it is refused."""
        _patch(monkeypatch, "_import_cleat_await_all_children", lambda _ids: "")
        with pytest.raises(ValueError):
            HostCalls().await_all_children(["run-a"])

    def test_await_any_child_reads_the_winner(self, monkeypatch):
        doc = json.dumps({"run_id": "run-a", "result": "1"})
        _patch(monkeypatch, "_import_cleat_await_any_child", lambda _ids: doc)
        assert HostCalls().await_any_child(["run-a"]) == ChildResult("run-a", "1", None)
