"""``HostCalls.defer_phase``: the public binding over ``_import_cleat_defer_phase`` (cleat#5192).

The component-level behaviour (the host marking the bracketed call and no other)
is measured by engine/a_public_defer_phase_call_marks_only_the_calls_it_brackets_test.go
and by the hostcalls ``durable-defer-phase`` case. These tests cover what is the
SDK's alone: that the bool reaches the import, that the SDK's own guard flag is
left alone, and that off WASM it does nothing.
"""

from __future__ import annotations

import pytest

from cleat_sdk import defer as defer_mod
from cleat_sdk import host_calls as hc
from cleat_sdk.host_calls import HostCalls
from cleat_sdk.local_host import LocalHostCalls


def test_forwards_the_bool_and_returns_none(monkeypatch: pytest.MonkeyPatch) -> None:
    seen: list[bool] = []
    monkeypatch.setattr(hc, "_import_cleat_defer_phase", seen.append)

    h = HostCalls()
    assert h.defer_phase(True) is None
    assert h.defer_phase(False) is None

    assert seen == [True, False]


def test_a_truthy_non_bool_reaches_the_import_as_a_bool(monkeypatch: pytest.MonkeyPatch) -> None:
    """The WIT parameter is a bool; a stray int must not reach the lowering as an int."""
    seen: list[object] = []
    monkeypatch.setattr(hc, "_import_cleat_defer_phase", seen.append)

    HostCalls().defer_phase(1)  # type: ignore[arg-type]

    assert seen == [True]
    assert type(seen[0]) is bool


def test_does_not_touch_the_sdks_own_guard_flag(monkeypatch: pytest.MonkeyPatch) -> None:
    """Only the host is told. ``continue_as_new`` still runs between the two calls."""
    monkeypatch.setattr(hc, "_import_cleat_defer_phase", lambda on: None)
    assert defer_mod.in_defer_phase() is False

    h = HostCalls()
    h.defer_phase(True)
    assert defer_mod.in_defer_phase() is False
    h.defer_phase(False)
    assert defer_mod.in_defer_phase() is False


def test_off_wasm_the_real_stub_is_a_no_op() -> None:
    """No monkeypatch: the stub this CPython process binds must not raise."""
    h = HostCalls()
    assert h.defer_phase(True) is None
    assert h.defer_phase(False) is None


def test_local_host_accepts_it_and_does_nothing() -> None:
    local = LocalHostCalls()
    assert local.defer_phase(True) is None
    assert local.defer_phase(False) is None
