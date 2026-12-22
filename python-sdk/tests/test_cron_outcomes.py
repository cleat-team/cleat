"""``delete_cron`` and ``list_crons`` decode ``result<..., call-failure>`` (cleat#5176, cleat#5177).

``durable-delete-cron`` had no return value, so a delete the host failed or refused in a
defer segment reached no guest: the call returned normally and the guest ran on.
``durable-list-crons`` was ``-> string``, so a store failure arrived as a successful string
holding the message, which ``list_crons`` then tried to parse as JSON. They are now
``result<_, call-failure>`` and ``result<string, call-failure>``; ``list_crons`` goes through
``_call_or_raise`` and ``delete_cron`` through ``_call_or_raise_unit``, which also refuses an
``ok`` that carries a value.

These are the guest half and run in milliseconds. The end-to-end half builds a real component
and runs it: engine.TestPythonGuestDeleteCron*, TestPythonGuestListCrons*.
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


class TestDeleteCronOutcomes:
    def test_a_unit_ok_returns_none(self, monkeypatch):
        seen = []
        _patch(monkeypatch, "_import_cleat_delete_cron", lambda sid: seen.append(sid))
        assert HostCalls().delete_cron("cron-1") is None
        assert seen == ["cron-1"]

    def test_a_stop_unwinds_instead_of_returning(self, monkeypatch):
        """The whole point: before the change the refusal reached no guest and the call returned."""
        _patch(monkeypatch, "_import_cleat_delete_cron", _raising(_Suspended()))
        with pytest.raises(SuspendSentinel):
            HostCalls().delete_cron("cron-1")

    def test_a_store_failure_raises_cleat_call_error(self, monkeypatch):
        _patch(monkeypatch, "_import_cleat_delete_cron", _raising(_Failed(0, "")))
        with pytest.raises(CleatCallError) as exc:
            HostCalls().delete_cron("cron-1")
        assert exc.value.call_error_code == 0
        assert not isinstance(exc.value, CleatCallPermanentError)
        assert "delete_cron" in str(exc.value)

    def test_an_invalid_id_is_a_permanent_error_carrying_code_4(self, monkeypatch):
        _patch(
            monkeypatch,
            "_import_cleat_delete_cron",
            _raising(_Failed(4, "cleat: durable-delete-cron: scheduleID is not a valid name")),
        )
        with pytest.raises(CleatCallPermanentError) as exc:
            HostCalls().delete_cron("bad name!")
        assert exc.value.call_error_code == 4
        assert "is not a valid name" in str(exc.value)

    def test_an_ok_that_carries_a_value_is_refused_not_read_as_success(self, monkeypatch):
        """A core-module build hands back a packed integer; a unit ok is ``None`` and nothing else."""
        _patch(monkeypatch, "_import_cleat_delete_cron", lambda sid: 0)
        with pytest.raises(TypeError):
            HostCalls().delete_cron("cron-1")


class TestListCronsOutcomes:
    def test_ok_returns_the_parsed_array(self, monkeypatch):
        _patch(monkeypatch, "_import_cleat_list_crons", lambda: '[{"schedule_id":"cron-1"}]')
        assert HostCalls().list_crons() == [{"schedule_id": "cron-1"}]

    def test_ok_empty_means_no_schedules(self, monkeypatch):
        _patch(monkeypatch, "_import_cleat_list_crons", lambda: "")
        assert HostCalls().list_crons() == []

    def test_a_store_failure_raises_and_is_not_parsed_as_json(self, monkeypatch):
        """Before the change the message arrived as a successful string and ``json.loads`` choked on it."""
        _patch(
            monkeypatch,
            "_import_cleat_list_crons",
            _raising(_Failed(0, "no workflow store configured: workflow w cannot list schedules")),
        )
        with pytest.raises(CleatCallError) as exc:
            HostCalls().list_crons()
        assert "no workflow store configured" in str(exc.value)

    def test_a_stop_unwinds(self, monkeypatch):
        """The host does not produce this today (the call is never refused); the type carries it."""
        _patch(monkeypatch, "_import_cleat_list_crons", _raising(_Suspended()))
        with pytest.raises(SuspendSentinel):
            HostCalls().list_crons()
