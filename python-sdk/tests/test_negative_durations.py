"""A negative duration reaches the host as 0, or is refused, instead of trapping at the u64 boundary (cleat#5361).

``HostCalls.sleep_ms`` was fixed for this in cleat#5186 (see ``test_a_negative_sleep_completes_at_once.py``). The same
uncatchable ``OverflowError`` (``wit_dylib_pop_u64``: "can't convert negative int to unsigned") remained for every other
duration-shaped WIT ``u64`` the SDK passes: the retry intervals, the heartbeat interval, the promise TTL, the schedule delay and
the per-call timeout that ``HostCalls.call`` conveys through ``durable-call-with-retry``.

These tests read what the host is actually given. Each fake mirrors the trap by raising ``OverflowError`` for any negative ``int``
argument, so a regression fails with the trap's own exception and not only a wrong value. The trap itself is a model here, read from
the issue's measurement and not re-measured by this file.
"""

from __future__ import annotations

import pytest

import cleat_sdk.host_calls as hc
from cleat_sdk import CleatCallPermanentError, HostCalls, RetryPolicy

TRAP = "can't convert negative int to unsigned"


def _trapping(seen: list[tuple], answer):
    """A fake import: records its positional arguments, traps on a negative int like componentize-py."""

    def fake(*args):
        for a in args:
            if isinstance(a, int) and not isinstance(a, bool) and a < 0:
                raise OverflowError(TRAP)
        seen.append(args)
        return answer

    return fake


class _CallError:
    def __init__(self, code: int, message: str) -> None:
        self.code = code
        self.message = message


class _Failed:
    def __init__(self, code: int, message: str) -> None:
        self.value = _CallError(code, message)


# -- durable-call-with-retry: initial-interval-ms, max-interval-ms ----------------------------------------------------------------
# args: service, operation, request, max_attempts, initial_interval_ms, backoff_100x, max_interval_ms, non_retryable_errors
INITIAL, MAX = 4, 6


@pytest.mark.parametrize("ms", [-5000, -1, 0, 1500])
def test_retry_initial_interval_reaches_the_host_clamped(monkeypatch, ms: int) -> None:
    seen: list[tuple] = []
    monkeypatch.setattr(hc, "_import_cleat_call_retry", _trapping(seen, "ok"))
    HostCalls().call_with_retry("svc", "op", "{}", RetryPolicy(initial_interval_ms=ms))
    assert len(seen) == 1
    assert seen[0][INITIAL] == max(ms, 0)
    assert seen[0][MAX] == 30000  # the other slot is untouched


@pytest.mark.parametrize("ms", [0, 30000])
def test_retry_max_interval_0_and_positive_pass_unchanged(monkeypatch, ms: int) -> None:
    seen: list[tuple] = []
    monkeypatch.setattr(hc, "_import_cleat_call_retry", _trapping(seen, "ok"))
    HostCalls().call_with_retry("svc", "op", "{}", RetryPolicy(max_interval_ms=ms))
    assert [a[MAX] for a in seen] == [ms]


@pytest.mark.parametrize("ms", [-1, -30000])
def test_a_negative_retry_max_interval_is_refused_before_the_host(monkeypatch, ms: int) -> None:
    seen: list[tuple] = []
    monkeypatch.setattr(hc, "_import_cleat_call_retry", _trapping(seen, "ok"))
    with pytest.raises(ValueError, match="max_interval_ms"):
        HostCalls().call_with_retry("svc", "op", "{}", RetryPolicy(max_interval_ms=ms))
    assert seen == []


# -- durable-call-with-heartbeat: heartbeat-interval-ms ---------------------------------------------------------------------------
HEARTBEAT = 3


@pytest.mark.parametrize("ms", [-1, 0, 2000])
def test_heartbeat_interval_reaches_the_host_clamped(monkeypatch, ms: int) -> None:
    seen: list[tuple] = []
    monkeypatch.setattr(hc, "_import_cleat_call_heartbeat", _trapping(seen, "ok"))
    HostCalls().call_with_heartbeat("svc", "op", "{}", ms)
    assert [a[HEARTBEAT] for a in seen] == [max(ms, 0)]


def test_a_negative_heartbeat_ends_as_the_hosts_permanent_error(monkeypatch) -> None:
    """The host refuses an interval of 0 (engine/heartbeats.go); a negative must end the same way, not trap."""

    def host(service, operation, request, interval_ms):
        if interval_ms < 0:
            raise OverflowError(TRAP)
        if interval_ms == 0:
            err = hc._WitErr()
            err.value = _Failed(4, "cleat: heartbeat interval must be at least 1 ms, got 0")
            raise err
        return "ok"

    monkeypatch.setattr(hc, "_import_cleat_call_heartbeat", host)
    with pytest.raises(CleatCallPermanentError) as exc:
        HostCalls().call_with_heartbeat("svc", "op", "{}", -1)
    assert exc.value.call_error_code == 4


# -- durable-create-promise: ttl-ms ------------------------------------------------------------------------------------------------
@pytest.mark.parametrize(("ttl", "sent"), [(None, 0), (-1, 0), (0, 0), (5000, 5000)])
def test_promise_ttl_reaches_the_host_clamped(monkeypatch, ttl: int | None, sent: int) -> None:
    seen: list[tuple] = []
    monkeypatch.setattr(hc, "_import_cleat_create_promise", _trapping(seen, "promise-id"))
    assert HostCalls().create_promise("p", ttl_ms=ttl) == "promise-id"
    assert seen == [("p", sent)]


# -- durable-schedule-invoke: delay-ms ---------------------------------------------------------------------------------------------
@pytest.mark.parametrize("ms", [-1, 0, 250])
def test_schedule_delay_reaches_the_host_clamped(monkeypatch, ms: int) -> None:
    seen: list[tuple] = []
    monkeypatch.setattr(hc, "_import_cleat_schedule_invoke", _trapping(seen, 0))  # status 0, no error
    HostCalls().schedule_invoke("svc", "op", "{}", ms)
    assert seen == [("svc", "op", "{}", max(ms, 0))]


# -- HostCalls.call(..., timeout_ms=...): both interval slots of durable-call-with-retry -------------------------------------------
@pytest.mark.parametrize("ms", [-1, 0, 700])
def test_call_with_timeout_ms_reaches_the_host_clamped(monkeypatch, ms: int) -> None:
    seen: list[tuple] = []
    monkeypatch.setattr(hc, "_USING_WASM", True)  # the branch reads the module global at call time
    monkeypatch.setattr(hc, "_import_cleat_call_retry", _trapping(seen, "ok"))
    HostCalls().call("svc", "op", "{}", timeout_ms=ms)
    assert len(seen) == 1
    assert seen[0][3] == 1  # max_attempts: a single attempt
    assert seen[0][INITIAL] == max(ms, 0)
    assert seen[0][MAX] == max(ms, 0)
