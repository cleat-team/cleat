"""The quorum's remaining budget is a function of the durable clock, not the real one (cleat#5312).

``await_signals_with_quorum`` used to read ``time.monotonic_ns()`` in guest code. A replay does not reproduce that clock, so the
deadline restarted whenever the guest was re-executed and the budget sent to each wait depended on how fast the replay ran. It now
reads ``now()`` twice and subtracts. These tests drive the REAL method with a scripted durable clock and read the argument each
wait is given; only ``await_signals_ms`` is replaced, so the budget arithmetic under test is the production one.
"""

from __future__ import annotations

import time

import pytest

from cleat_sdk.host_calls import HostCalls, SignalResult
from cleat_sdk.test_harness import CleatTestHarness

# An arbitrary durable instant. No assertion depends on its value, only on differences from it.
T = 1_000_000_000_000


class _ScriptedHost(HostCalls):
    """Replaces only the wait. Each scripted delivery sets the durable clock to its time, as a recorded row's timestamp would."""

    def __init__(self, deliveries: list[tuple[str, int]]) -> None:
        super().__init__()
        self._deliveries = list(deliveries)
        self.durable_ms = T
        self.waits: list[tuple[list[str], int]] = []

    def await_signals_ms(self, signal_names: list[str], timeout_ms: int | None) -> SignalResult:
        assert timeout_ms is not None
        self.waits.append((list(signal_names), timeout_ms))
        if not self._deliveries:
            return SignalResult(name="", payload="", timed_out=True)
        name, at_ms = self._deliveries.pop(0)
        self.durable_ms = at_ms
        return SignalResult(name=name, payload="", timed_out=False)


def _run(
    monkeypatch: pytest.MonkeyPatch,
    deliveries: list[tuple[str, int]],
    *,
    timeout_ms: int = 10_000,
    real_ns_step: int = 0,
) -> tuple[_ScriptedHost, list[str] | str]:
    """One quorum of 2 over a, b; the real clock advances ``real_ns_step`` per read (0 = frozen)."""
    host = _ScriptedHost(deliveries)
    real = {"ns": 5_000_000_000}

    def real_clock() -> int:
        real["ns"] += real_ns_step
        return real["ns"]

    monkeypatch.setattr(time, "monotonic_ns", real_clock)
    monkeypatch.setattr("cleat_sdk.host_calls._import_cleat_now", lambda: host.durable_ms)
    try:
        got = host.await_signals_with_quorum(["a", "b"], 2, -1, timeout_ms)
    except RuntimeError as e:
        return host, str(e)
    return host, [r.name for r in got]


def test_the_budget_sent_is_the_timeout_less_durable_time_elapsed(monkeypatch: pytest.MonkeyPatch) -> None:
    host, outcome = _run(monkeypatch, [("a", T + 9000), ("b", T + 9500)])
    assert host.waits == [(["a", "b"], 10_000), (["b"], 1_000)]
    assert outcome == ["a", "b"]


def test_a_durable_clock_past_the_deadline_times_out_in_the_guest(monkeypatch: pytest.MonkeyPatch) -> None:
    host, outcome = _run(monkeypatch, [("a", T + 10_000), ("b", T + 10_001)])
    assert isinstance(outcome, str) and "quorum timeout: got 1/2" in outcome
    assert len(host.waits) == 1, "the guest raised without a second wait; the history a replay reads has no such row"


def test_a_replay_with_a_different_real_clock_sends_the_same_budgets(monkeypatch: pytest.MonkeyPatch) -> None:
    """The replay test. One durable script, run twice: the real clock frozen, then advancing 7 s per read."""
    script = [("a", T + 9000), ("b", T + 9500)]
    run1_host, run1 = _run(monkeypatch, script, real_ns_step=0)
    run2_host, run2 = _run(monkeypatch, script, real_ns_step=7_000_000_000)
    assert run1_host.waits == run2_host.waits == [(["a", "b"], 10_000), (["b"], 1_000)]
    assert run1 == run2 == ["a", "b"]


def test_a_replay_of_a_timeout_takes_the_same_branch_whatever_the_real_clock(monkeypatch: pytest.MonkeyPatch) -> None:
    """The branch that replay could change: a delivery at the deadline raises in the guest, however slowly the replay runs."""
    script = [("a", T + 10_000)]
    fast_host, fast = _run(monkeypatch, script, real_ns_step=0)
    slow_host, slow = _run(monkeypatch, script, real_ns_step=7_000_000_000)
    assert fast_host.waits == slow_host.waits == [(["a", "b"], 10_000)]
    assert fast == slow and isinstance(fast, str) and "quorum timeout: got 1/2" in fast


def test_the_real_monotonic_clock_is_never_read(monkeypatch: pytest.MonkeyPatch) -> None:
    host = _ScriptedHost([("a", T + 9000), ("b", T + 9500)])

    def boom() -> int:
        raise AssertionError("real clock read")

    monkeypatch.setattr(time, "monotonic_ns", boom)
    monkeypatch.setattr("cleat_sdk.host_calls._import_cleat_now", lambda: host.durable_ms)
    assert [r.name for r in host.await_signals_with_quorum(["a", "b"], 2, -1, 10_000)] == ["a", "b"]


def test_the_budget_runs_from_the_last_recorded_row_not_from_the_first_wait(monkeypatch: pytest.MonkeyPatch) -> None:
    """Pins a documented consequence (see the docstring's ``timeout_ms``): the anchor is the durable clock when the call starts.

    A workflow whose last recorded row is old (here 90 s, as after a queue wait before its first claim) gets a budget that is already
    spent by the time a signal lands 2 s into the first wait. The host's own wait does not see that time.
    """
    host, outcome = _run(monkeypatch, [("a", T + 92_000)], timeout_ms=60_000)
    assert host.waits == [(["a", "b"], 60_000)]
    assert isinstance(outcome, str) and "quorum timeout: got 1/2" in outcome


def test_the_harness_quorum_is_unchanged() -> None:
    """``CleatTestHarness`` inherits the method and its ``now()`` is ``now_ms``; queued signals are deliverable at once."""
    h = CleatTestHarness()
    h.stub_signal("a", "")
    h.stub_signal("b", "")
    before = h.now_ms
    got = h.await_signals_with_quorum(["a", "b"], 2, -1, 5000)
    assert sorted(r.name for r in got) == ["a", "b"]
    assert h.now_ms == before
