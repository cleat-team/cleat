"""``wait_for_event``: an update arriving during the wait is handled at its wake.

cleat#4539, the Python half.  The host answers a resumable wait with call-error
9 (ABI.md 2.61) when an update is pending -- ``"D,K"``, an OUTCOME and not a
failure -- and the SDK dispatches the updates and calls again with the deadline
``D`` and the attempt ``K`` it was handed.  These tests fake the binding, so
they pin the SDK's own loop; the engine's decoding of the packed word is pinned
by ``engine/component_wait_for_event_dispatch_test.go``, and no Python guest
executes an interrupted wait end to end yet (UNMEASURED -- see the PR).
"""

import pytest

import cleat_sdk.host_calls as hc
from cleat_sdk.host_calls import HostCalls, SuspendSentinel

_RESUMABLE = "cleat_sdk.host_calls._import_cleat_wait_for_event_resumable"
_OLD = "cleat_sdk.host_calls._import_cleat_wait_for_event"


class _Failed:
    def __init__(self, code: int, message: str) -> None:
        self.value = type("CallError", (), {"code": code, "message": message})()


def _raising(failure: object):
    def call(*_a: object, **_k: object) -> object:
        err = hc._WitErr()
        err.value = failure
        raise err

    return call


def _interruption(text: str):
    def call(*_a: object, **_k: object) -> object:
        err = hc._WitErr()
        err.value = _Failed(hc._CALL_ERROR_UPDATE_PENDING, text)
        raise err

    return call


def _host(monkeypatch: pytest.MonkeyPatch, log: list) -> HostCalls:
    """A HostCalls whose dispatch is observable and does nothing else."""
    h = HostCalls()
    monkeypatch.setattr(h, "dispatch_updates", lambda: log.append(("dispatch",)))
    return h


def _scripted(monkeypatch: pytest.MonkeyPatch, log: list, responses: list):
    """Install a resumable import that records its calls and answers in order.

    An Element of ``responses`` is either a string (the claimed event) or the
    ``"D,K"`` text of an interruption.  It never answers code 9 for ever: the
    method loops until an event or an exception, and a fake that always
    interrupts would spin (CONTRACT.md's bounded-test rule).
    """
    remaining = list(responses)

    def call(plugin, function, input, names, timeout_ms, deadline_ms, start_attempt):
        log.append(("call", timeout_ms, deadline_ms, start_attempt))
        nxt = remaining.pop(0)
        if isinstance(nxt, str) and "," in nxt:
            err = hc._WitErr()
            err.value = _Failed(hc._CALL_ERROR_UPDATE_PENDING, nxt)
            raise err
        return nxt

    monkeypatch.setattr(_RESUMABLE, call)


def test_an_interrupted_wait_dispatches_and_resumes_with_the_carried_deadline(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    log: list = []
    h = _host(monkeypatch, log)
    _scripted(monkeypatch, log, ["1700000000000,3", "{}"])

    assert h.wait_for_event_ms("webhook", "claim", {"id": 1}, ["event"], 1000) == "{}"

    assert log == [
        ("dispatch",),
        ("call", 1000, 0, 0),
        ("dispatch",),
        ("call", 1000, 1700000000000, 3),
    ]


def test_the_interrupted_payload_is_not_an_event(monkeypatch: pytest.MonkeyPatch) -> None:
    log: list = []
    h = _host(monkeypatch, log)

    def call(*a):
        log.append(("call",))
        return _interruption("not-a-deadline")()

    monkeypatch.setattr(_RESUMABLE, call)

    with pytest.raises(hc.CleatCallError) as exc:
        h.wait_for_event_ms("webhook", "claim", {}, ["event"], 1000)
    assert "not-a-deadline" in str(exc.value)
    # One call and one entry dispatch: the text was never returned as an event.
    assert [e[0] for e in log] == ["dispatch", "call"]


def test_a_stop_unwinds_rather_than_returning_an_event(monkeypatch: pytest.MonkeyPatch) -> None:
    h = _host(monkeypatch, [])
    monkeypatch.setattr(_RESUMABLE, _raising(hc._CallFailureSuspended()))

    with pytest.raises(SuspendSentinel):
        h.wait_for_event_ms("webhook", "claim", {}, ["event"], 1000)


def test_a_host_failure_raises_as_the_old_wait_did(monkeypatch: pytest.MonkeyPatch) -> None:
    h = _host(monkeypatch, [])
    monkeypatch.setattr(_RESUMABLE, _raising(_Failed(2, "boom")))

    with pytest.raises(hc.CleatCallError) as exc:
        h.wait_for_event_ms("webhook", "claim", {}, ["event"], 1000)
    assert "boom" in str(exc.value)

    # And on the inert path, the same classification.
    h2 = HostCalls()
    h2._dispatching_updates = True
    monkeypatch.setattr(_OLD, _raising(_Failed(2, "boom")))
    with pytest.raises(hc.CleatCallError) as exc2:
        h2.wait_for_event_ms("webhook", "claim", {}, ["event"], 1000)
    assert "boom" in str(exc2.value)


def test_a_wait_inside_an_update_handler_uses_the_old_import(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    old_calls: list = []
    resumable_calls: list = []
    monkeypatch.setattr(
        _OLD,
        lambda *a: (old_calls.append(a), "{}")[1],
    )
    monkeypatch.setattr(
        _RESUMABLE,
        lambda *a: (resumable_calls.append(a), "{}")[1],
    )

    h = HostCalls()
    h._dispatching_updates = True
    assert h.wait_for_event_ms("webhook", "claim", {}, ["event"], 1000) == "{}"

    assert len(old_calls) == 1
    assert resumable_calls == []


def test_two_interruptions_carry_d_unchanged_and_k_from_the_host(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    log: list = []
    h = _host(monkeypatch, log)
    _scripted(monkeypatch, log, ["1700000000000,1", "1700000000000,2", "{}"])

    assert h.wait_for_event_ms("webhook", "claim", {}, ["event"], 1000) == "{}"

    calls = [e for e in log if e[0] == "call"]
    assert calls == [
        ("call", 1000, 0, 0),
        ("call", 1000, 1700000000000, 1),
        ("call", 1000, 1700000000000, 2),
    ]


def test_an_unlimited_timeout_is_refused(monkeypatch: pytest.MonkeyPatch) -> None:
    calls: list = []
    monkeypatch.setattr(_RESUMABLE, lambda *a: (calls.append(a), "{}")[1])
    h = _host(monkeypatch, [])

    for fn, arg in (
        (h.wait_for_event, None),
        (h.wait_for_event_ms, None),
        (h.wait_for_event_ms, hc.INFINITE_TIMEOUT_MS),
    ):
        with pytest.raises(ValueError, match="no unlimited form"):
            fn("webhook", "claim", {}, ["event"], arg)
    assert calls == [], "a refused timeout must not reach the binding"

    # A finite timeout still does.
    assert h.wait_for_event_ms("webhook", "claim", {}, ["event"], 1000) == "{}"
    assert len(calls) == 1
