"""A negative sleep completes at once instead of trapping at the u64 boundary (cleat#5186).

``HostCalls.sleep_ms`` used to hand its argument to the ``durable-sleep`` import unchanged. That import takes a WIT ``u64``, and
componentize-py raises an uncatchable ``OverflowError`` (``wit_dylib_pop_u64``) on a negative int, which ended the whole run. These tests
read what the host is actually given. The fake mirrors that trap, so a regression fails with the trap's own exception and not only a wrong
value. The trap itself is a model here, read from the issue's measurement and not re-measured by this file.
"""

from __future__ import annotations

import pytest

from cleat_sdk import HostCalls, SuspendSentinel
from cleat_sdk.memory import SUSPEND_SENTINEL

COMPLETED_WORD = 0  # status 0 (bits 56-63): the sleep already completed
SUSPEND_WORD = 1 << 56  # status 1: suspend


def _given_to_the_host(call, answer: int = COMPLETED_WORD):
    """Run ``call(HostCalls())`` against a fake sleep import; return (values seen, call's result)."""
    seen: list[int] = []

    def fake(duration_ms: int) -> int:
        if duration_ms < 0:
            raise OverflowError("can't convert negative int to unsigned")
        seen.append(duration_ms)
        return answer

    with pytest.MonkeyPatch.context() as mp:
        mp.setattr("cleat_sdk.host_calls._import_cleat_sleep", fake)
        result = call(HostCalls())
    return seen, result


def test_a_negative_sleep_ms_reaches_the_host_as_0() -> None:
    seen, result = _given_to_the_host(lambda h: h.sleep_ms(-1))
    assert seen == [0]
    assert result is False


def test_a_large_negative_sleep_ms_reaches_the_host_as_0() -> None:
    seen, _ = _given_to_the_host(lambda h: h.sleep_ms(-5000))
    assert seen == [0]


def test_a_negative_sleep_in_seconds_reaches_the_host_as_0() -> None:
    seen, _ = _given_to_the_host(lambda h: h.sleep(-1))
    assert seen == [0]


def test_sleep_ms_0_reaches_the_host_as_0() -> None:
    seen, _ = _given_to_the_host(lambda h: h.sleep_ms(0))
    assert seen == [0]


def test_a_positive_sleep_ms_passes_unchanged() -> None:
    seen, _ = _given_to_the_host(lambda h: h.sleep_ms(1500))
    assert seen == [1500]


def test_a_positive_sleep_in_seconds_passes_unchanged() -> None:
    seen, _ = _given_to_the_host(lambda h: h.sleep(1.5))
    assert seen == [1500]


@pytest.mark.parametrize("ms", [1500, 0, -1])
def test_a_fresh_sleep_still_suspends_on_the_suspend_status(ms: int) -> None:
    with pytest.raises(SuspendSentinel):
        _given_to_the_host(lambda h: h.sleep_ms(ms), answer=SUSPEND_WORD)


def test_a_fresh_sleep_still_suspends_on_the_sentinel() -> None:
    with pytest.raises(SuspendSentinel):
        _given_to_the_host(lambda h: h.sleep_ms(1500), answer=SUSPEND_SENTINEL)


def test_a_replayed_sleep_returns_false() -> None:
    seen, result = _given_to_the_host(lambda h: h.sleep_ms(1500), answer=COMPLETED_WORD)
    assert seen == [1500]
    assert result is False
