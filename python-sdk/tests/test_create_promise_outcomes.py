"""``create_promise`` decodes ``result<string, call-failure>`` (cleat#5170).

``durable-create-promise`` was typed ``-> string``, so the host's two failure
cases arrived at a Python guest as values: a defer-segment refusal as an EMPTY
promise id (the guest ran on past a call the host had refused), and a replay
divergence as the divergence message used AS the id. The import is now
``result<string, call-failure>`` and ``create_promise`` goes through
``_call_or_raise``, the same decoder ``await_promise_ms`` uses.

These are the guest half and run in milliseconds. The end-to-end half builds a
real component and runs it: engine.TestPythonGuestCreatePromise*.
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


def _patch_import(monkeypatch, impl) -> None:
    """Route ``create_promise`` at a stand-in for the WIT import."""
    monkeypatch.setattr(hc, "_import_cleat_create_promise", impl)


class TestCreatePromiseOutcomes:
    def test_ok_returns_the_generated_id(self, monkeypatch):
        _patch_import(monkeypatch, lambda name, ttl_ms: "4f7a2c1e-promise-id")
        assert HostCalls().create_promise("order") == "4f7a2c1e-promise-id"

    def test_a_stop_unwinds_instead_of_returning_an_empty_id(self, monkeypatch):
        """The whole point: before the change this was ``""`` and the guest ran on."""

        def stopped(name, ttl_ms):
            err = hc._WitErr()
            err.value = _Suspended()
            raise err

        _patch_import(monkeypatch, stopped)
        with pytest.raises(SuspendSentinel):
            HostCalls().create_promise("order")

    def test_a_failure_raises_a_call_error(self, monkeypatch):
        def failed(name, ttl_ms):
            err = hc._WitErr()
            err.value = _Failed(0, "no promise store configured")
            raise err

        _patch_import(monkeypatch, failed)
        with pytest.raises(CleatCallError) as exc:
            HostCalls().create_promise("order")
        assert "no promise store configured" in str(exc.value)

    def test_an_invalid_name_is_a_permanent_error_carrying_code_4(self, monkeypatch):
        """The name refusal used to TRAP; it is now err(failed) with code 4."""

        def refused(name, ttl_ms):
            err = hc._WitErr()
            err.value = _Failed(4, "cleat: 'bad name!' is not a valid name")
            raise err

        _patch_import(monkeypatch, refused)
        with pytest.raises(CleatCallPermanentError) as exc:
            HostCalls().create_promise("bad name!")
        assert exc.value.call_error_code == 4
        assert "is not a valid name" in str(exc.value)

    def test_outside_wasm_the_stub_still_says_so(self):
        """Importing the SDK outside a component must not pretend to work."""
        with pytest.raises(NotImplementedError):
            HostCalls().create_promise("order")
