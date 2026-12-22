"""``poll_update`` and ``set_scope`` decode ``result<string, call-failure>`` (cleat#5145).

``durable-poll-update`` and ``set-scope`` were typed ``-> string``, so a stop arrived
at a Python guest as the empty string: for a poll that means "nothing pending", and
for a set-scope it is also what a run's first call returns, so the guest ran on past
a call the host had refused. Both imports are now ``result<string, call-failure>``
and both wrappers go through ``_call_or_raise``, the decoder ``create_promise`` and
``await_promise_ms`` use.

These are the guest half and run in milliseconds. The end-to-end half builds a real
component and runs it: engine.TestPythonGuestPollUpdate*, TestPythonGuestSetScope*.
"""

from __future__ import annotations

import pytest

import cleat_sdk.host_calls as hc
from cleat_sdk import HostCalls
from cleat_sdk.host_calls import (
    CleatCallError,
    CleatCallPermanentError,
    SuspendSentinel,
)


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
    monkeypatch.setattr(hc, name, impl)


class TestPollUpdateOutcomes:
    def test_ok_returns_the_envelope(self, monkeypatch):
        envelope = '{"name":"rename","payload":"{}","request_id":"u:1:p"}'
        _patch(monkeypatch, "_import_cleat_poll_update", lambda: envelope)
        assert HostCalls().poll_update() == envelope

    def test_ok_empty_means_nothing_pending(self, monkeypatch):
        _patch(monkeypatch, "_import_cleat_poll_update", lambda: "")
        assert HostCalls().poll_update() == ""

    def test_a_stop_unwinds_instead_of_reporting_nothing_pending(self, monkeypatch):
        """The whole point: before the change this was ``""`` and the guest ran on."""
        _patch(monkeypatch, "_import_cleat_poll_update", _raising(_Suspended()))
        with pytest.raises(SuspendSentinel):
            HostCalls().poll_update()

    def test_a_failure_raises_the_class_its_code_maps_to(self, monkeypatch):
        _patch(monkeypatch, "_import_cleat_poll_update", _raising(_Failed(4, "refused")))
        with pytest.raises(CleatCallPermanentError) as exc:
            HostCalls().poll_update()
        assert exc.value.call_error_code == 4

    def test_dispatch_updates_unwinds_on_a_stop(self, monkeypatch):
        """``dispatch_updates`` runs before every sleep and await; a stop at its poll must propagate."""
        monkeypatch.setattr(hc, "_USING_WASM", True)
        _patch(monkeypatch, "_import_cleat_poll_update", _raising(_Suspended()))
        h = HostCalls()
        with pytest.raises(SuspendSentinel):
            h.dispatch_updates()
        assert h._dispatching_updates is False, "the reentrancy guard must be cleared by the unwind"


class TestSetScopeOutcomes:
    def test_ok_returns_the_previous_scope_and_updates_the_prefix(self, monkeypatch):
        _patch(monkeypatch, "_import_set_scope", lambda t, k: "vo:old:k:")
        h = HostCalls()
        assert h.set_scope("Customer", "c-42") == "vo:old:k:"
        assert h._scope_prefix == "vo:Customer:c-42:"

    def test_a_stop_unwinds_and_leaves_the_prefix_alone(self, monkeypatch):
        _patch(monkeypatch, "_import_set_scope", _raising(_Suspended()))
        h = HostCalls()
        h._scope_prefix = "vo:Held:h-1:"
        with pytest.raises(SuspendSentinel):
            h.set_scope("Customer", "c-42")
        assert h._scope_prefix == "vo:Held:h-1:", "a refused set_scope must not move the local scope prefix"

    def test_a_failure_raises_and_leaves_the_prefix_alone(self, monkeypatch):
        _patch(monkeypatch, "_import_set_scope", _raising(_Failed(0, "store down")))
        h = HostCalls()
        h._scope_prefix = "vo:Held:h-1:"
        with pytest.raises(CleatCallError) as exc:
            h.set_scope("Customer", "c-42")
        assert "store down" in str(exc.value)
        assert h._scope_prefix == "vo:Held:h-1:"

    def test_an_invalid_name_is_a_permanent_error_carrying_code_4(self, monkeypatch):
        _patch(
            monkeypatch,
            "_import_set_scope",
            _raising(_Failed(4, "cleat: set-scope: objType is not a valid name")),
        )
        with pytest.raises(CleatCallPermanentError) as exc:
            HostCalls().set_scope("bad type!", "c-42")
        assert exc.value.call_error_code == 4
        assert "is not a valid name" in str(exc.value)
