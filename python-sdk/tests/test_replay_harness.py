"""cleat#5322: replay recording and divergence under CleatTestHarness.

The Python form of Go's ``EnableReplay`` / ``StartReplay`` / ``AssertReplayDivergence``
(``cleat/cleattest/cleattest.go:837-870``). Each test pins one rule of the harness's
"Replay" docstring. A workflow here is a plain ``def wf(h, ...)``: no WASM, no worker, no
network, no clock.
"""

from __future__ import annotations

import json

import pytest

from cleat_sdk.host_calls import INFINITE_TIMEOUT_MS, RetryPolicy, SignalResult, SuspendSentinel
from cleat_sdk.test_harness import CleatTestHarness, RecordedCall

CHARGE = '{"charged": true}'
AUDIT = '{"audit": 1}'


def order(h: CleatTestHarness, amount: int = 10) -> tuple[str, str]:
    """The workflow under test: two durable calls."""
    return (
        h.call("payments", "charge", {"amount": amount}),
        h.call("audit", "record", {"kind": "charge"}),
    )


def recorded(wf=order) -> CleatTestHarness:
    """A harness that has recorded one run of ``wf`` and then started replay."""
    h = CleatTestHarness()
    h.stub_call("payments", "charge", CHARGE)
    h.stub_call("audit", "record", AUDIT)
    h.enable_replay()
    wf(h)
    h.start_replay()
    return h


def keys(h: CleatTestHarness) -> list[str]:
    return [r.args for r in h._replay_history]


# P1
def test_unchanged_replay_has_no_divergence_and_the_same_results():
    h = CleatTestHarness()
    h.stub_call("payments", "charge", CHARGE)
    h.stub_call("audit", "record", AUDIT)
    h.enable_replay()
    first = order(h)
    rows = len(h.call_history)
    h.start_replay()
    second = order(h)  # no stub is registered: a hit must not need one
    assert second == first == (CHARGE, AUDIT)
    assert len(h.call_history) == rows, "a hit adds no call_history row"
    h.assert_replay_divergence(0)


# P2
def test_a_changed_argument_is_one_divergence_and_runs_the_live_path():
    h = recorded()
    h.stub_call("payments", "charge", '{"charged": "again"}')
    result = order(h, amount=11)
    assert result == ('{"charged": "again"}', AUDIT)  # the miss ran live; the audit call hit
    assert h._call_stubs == [], "the miss consumed its stub"
    assert [r.request for r in h.call_history][-1] == '{"amount": 11}'
    h.assert_replay_divergence(1)


# P3
def test_a_changed_call_order_is_not_a_divergence():
    h = recorded()

    def swapped(h):
        return (h.call("audit", "record", {"kind": "charge"}), h.call("payments", "charge", {"amount": 10}))

    assert swapped(h) == (AUDIT, CHARGE)
    h.assert_replay_divergence(0)


# P4
def test_a_call_made_only_on_replay_is_one_divergence():
    h = recorded()
    h.stub_call("risk", "score", '{"score": 3}')
    order(h)
    assert h.call("risk", "score", {}) == '{"score": 3}'
    h.assert_replay_divergence(1)


# P5
def test_the_recorded_answer_wins_over_a_new_stub_for_the_same_key():
    h = recorded()
    h.stub_call("payments", "charge", '{"charged": "NEW"}')
    assert h.call("payments", "charge", {"amount": 10}) == CHARGE
    assert len(h._call_stubs) == 1, "the replay-phase stub was not consumed"
    h.assert_replay_divergence(0)


# P6
def test_a_record_is_not_consumed_by_a_hit():
    h = recorded()
    assert h.call("payments", "charge", {"amount": 10}) == CHARGE
    assert h.call("payments", "charge", {"amount": 10}) == CHARGE
    h.assert_replay_divergence(0)


# P7
def test_a_recorded_error_is_raised_again_on_replay():
    h = CleatTestHarness()
    h.stub_call("payments", "charge", error="card declined")
    h.enable_replay()
    with pytest.raises(RuntimeError, match="card declined") as first:
        h.call("payments", "charge", {"amount": 10})
    rows = len(h.call_history)
    h.start_replay()
    with pytest.raises(RuntimeError, match="card declined") as second:
        h.call("payments", "charge", {"amount": 10})
    assert second.value is first.value
    assert len(h.call_history) == rows
    h.assert_replay_divergence(0)


# P8
def test_reset_clears_the_recording_and_the_phase():
    h = recorded()
    h.reset()
    with pytest.raises(AssertionError, match="enable_replay"):
        h.assert_replay_divergence(0)
    # After a reset the history is empty, so a replay of the same workflow diverges on every call.
    h.stub_call("payments", "charge", CHARGE)
    h.stub_call("audit", "record", AUDIT)
    h.enable_replay()
    h.start_replay()
    order(h)
    h.assert_replay_divergence(2)


def test_a_workflow_with_no_host_calls_records_and_replays_nothing():
    h = CleatTestHarness()
    h.enable_replay()
    h.start_replay()
    h.assert_replay_divergence(0)
    assert h._replay_history == []


# P9
def test_the_assert_refuses_until_replay_has_started():
    h = CleatTestHarness()
    with pytest.raises(AssertionError, match="enable_replay\\(\\) has not been called"):
        h.assert_replay_divergence(0)
    h.enable_replay()
    with pytest.raises(AssertionError, match="start_replay\\(\\) has not been called since"):
        h.assert_replay_divergence(0)
    g = CleatTestHarness()
    g.start_replay()  # without enable_replay(): there is nothing to replay
    with pytest.raises(AssertionError, match="enable_replay\\(\\) has not been called"):
        g.assert_replay_divergence(0)


# P10
def test_plugin_call_is_keyed_on_the_bare_plugin_name():
    h = CleatTestHarness()
    h.stub_call("plugin:slack", "send_message", '{"ts": "1"}')
    h.enable_replay()
    h.plugin_call("slack", "send_message", {"text": "hi"})
    assert keys(h) == ['PluginCall|slack|send_message|{"text": "hi"}']
    h.start_replay()
    assert h.plugin_call("slack", "send_message", {"text": "hi"}) == '{"ts": "1"}'
    h.assert_replay_divergence(0)
    h.stub_call("plugin:slack", "send_message", '{"ts": "2"}')
    assert h.plugin_call("slack", "send_message", {"text": "bye"}) == '{"ts": "2"}'
    h.assert_replay_divergence(1)


# P11
def test_a_fetch_is_recorded_and_a_changed_url_diverges():
    h = CleatTestHarness()
    h.stub_call("http", "fetch", json.dumps({"status": 200, "body": "A"}))
    h.enable_replay()
    assert h.fetch("https://a.example/x") == ("A", 200)
    h.start_replay()
    assert h.fetch("https://a.example/x") == ("A", 200)  # a hit needs no stub
    h.assert_replay_divergence(0)
    h.stub_call("http", "fetch", json.dumps({"status": 404, "body": "B"}))
    assert h.fetch("https://b.example/x") == ("B", 404)
    h.assert_replay_divergence(1)


# P12
@pytest.mark.parametrize(
    "recorded_arg, replayed_arg, divergence",
    [
        ({"a": 1, "b": 2}, {"b": 2, "a": 1}, 1),  # dict order is part of the text
        (1, 1.0, 1),  # json.dumps(1) != json.dumps(1.0)
        ('{"a":1}', {"a": 1}, 1),  # a str passes through; the dict has a space
        (None, "null", 0),  # None marshals to the text null: the same key
        ({"a": 1}, {"a": 1}, 0),  # the control: an equal argument is a hit
    ],
)
def test_the_key_is_the_raw_argument_text_not_a_canonical_form(
    recorded_arg, replayed_arg, divergence
):
    h = CleatTestHarness()
    h.stub_call("svc", "op", "first")
    h.enable_replay()
    h.call("svc", "op", recorded_arg)
    h.start_replay()
    h.stub_call("svc", "op", "second")
    h.call("svc", "op", replayed_arg)
    h.assert_replay_divergence(divergence)


# P13
def test_the_mismatch_message_names_expected_and_actual():
    h = recorded()
    h.stub_call("payments", "charge", CHARGE)
    h.call("payments", "charge", {"amount": 99})
    with pytest.raises(AssertionError) as e:
        h.assert_replay_divergence(0)
    assert str(e.value) == "CleatTestHarness: expected replay divergence count 0, got 1"


# P14
def test_every_family_is_recorded_under_the_go_key():
    h = CleatTestHarness()
    h.stub_call("svc", "op", "r")
    h.stub_call("plugin:pl", "fn", "p")
    h.stub_child_workflow("kid", "child-result")
    h.stub_signal("sig", "payload")
    h.enable_replay()
    h.call("svc", "op", {"a": 1})
    h.plugin_call("pl", "fn", {"x": 2})
    h.sleep_ms(500)
    h.await_signals_ms(["sig", "other"], None)
    h.poll_signal("sig")
    h.poll_cancellation()
    run_id = h.child_workflow("kid", {"c": 3})
    h.await_child(run_id)
    h.now()
    h.random()
    h.version()
    h.min_version()
    h.defer("later")
    h.continue_as_new({"n": 1})
    h.send("svc", "fire", {"s": 4})
    h.schedule_invoke("svc", "later", {"s": 5}, 250)
    assert keys(h) == [
        'DurableCall|svc|op|{"a": 1}',
        'PluginCall|pl|fn|{"x": 2}',
        "DurableSleep|500",
        f"DurableAwaitSignals|[sig other]|{INFINITE_TIMEOUT_MS}",
        "PollSignal|sig",
        "PollCancellation",
        'ChildWorkflow|kid|{"c": 3}',
        f"AwaitChild|{run_id}",
        "Now",
        "Random",
        "Version",
        "MinVersion",
        "DurableDefer|later",
        'ContinueAsNew|{"n": 1}',
        'DurableSend|svc|fire|{"s": 4}',
        'ScheduleInvoke|svc|later|{"s": 5}|250',
    ]
    assert [r.function for r in h._replay_history] == [
        "DurableCall", "PluginCall", "DurableSleep", "DurableAwaitSignals", "PollSignal",
        "PollCancellation", "ChildWorkflow", "AwaitChild", "Now", "Random", "Version",
        "MinVersion", "DurableDefer", "ContinueAsNew", "DurableSend", "ScheduleInvoke",
    ]  # fmt: skip
    # And the whole run replays clean, with every typed result intact and no stub left.
    h.start_replay()
    h.call("svc", "op", {"a": 1})
    h.plugin_call("pl", "fn", {"x": 2})
    h.sleep_ms(500)
    got = h.await_signals_ms(["sig", "other"], None)
    assert isinstance(got, SignalResult) and (got.name, got.payload, got.timed_out) == ("sig", "payload", False)
    assert h.poll_signal("sig") == ("", False)
    assert h.poll_cancellation() == (False, "")
    assert h.child_workflow("kid", {"c": 3}) == run_id
    assert h.await_child(run_id) == "child-result"
    h.now(), h.random(), h.version(), h.min_version()
    h.defer("later")
    h.continue_as_new({"n": 1})
    h.send("svc", "fire", {"s": 4})
    h.schedule_invoke("svc", "later", {"s": 5}, 250)
    h.assert_replay_divergence(0)


def test_delegating_methods_are_recorded_through_the_method_they_call():
    h = CleatTestHarness()
    fetched = json.dumps({"status": 200, "body": '{"v": 1}'})
    for _ in range(5):
        h.stub_call("svc", "op", '{"v": 1}')
    for _ in range(4):
        h.stub_call("http", "fetch", fetched)
    h.enable_replay()
    h.call_with_retry("svc", "op", {"r": 1}, RetryPolicy())
    h.call_with_heartbeat("svc", "op", {"r": 2}, 1000)
    h.call_typed("svc", "op", {"r": 3}, dict)
    h.fetch("https://x.example/a")
    h.fetch_json("https://x.example/b")
    h.fetch_get("https://x.example/c")
    h.fetch_get_json("https://x.example/d")
    h.sleep(2)
    run_id = h.child_workflow("kid", {})
    h.await_all_children([run_id])
    got = keys(h)
    assert got[:3] == [
        'DurableCall|svc|op|{"r": 1}',
        'DurableCall|svc|op|{"r": 2}',
        'DurableCall|svc|op|{"r": 3}',
    ]
    assert [k.split("|")[:3] for k in got[3:7]] == [["DurableCall", "http", "fetch"]] * 4
    assert got[7:] == ["DurableSleep|2000", "ChildWorkflow|kid|{}", f"AwaitChild|{run_id}"]
    h.start_replay()
    h.call_with_retry("svc", "op", {"r": 1}, RetryPolicy())
    h.call_with_heartbeat("svc", "op", {"r": 2}, 1000)
    assert h.call_typed("svc", "op", {"r": 3}, dict) == {"v": 1}
    h.fetch("https://x.example/a")
    h.fetch_json("https://x.example/b")
    h.fetch_get("https://x.example/c")
    h.fetch_get_json("https://x.example/d")
    h.sleep(2)
    h.assert_replay_divergence(0)


# P15
def test_a_changed_send_request_and_a_changed_sleep_are_divergences():
    h = CleatTestHarness()
    h.enable_replay()
    h.send("svc", "notify", {"to": "a"})
    h.sleep_ms(1000)
    t0 = h.now_ms
    h.start_replay()
    h.send("svc", "notify", {"to": "a"})
    h.sleep_ms(1000)
    assert h.now_ms == t0, "a sleep hit does not advance the clock"
    h.assert_replay_divergence(0)
    h.send("svc", "notify", {"to": "b"})
    h.assert_replay_divergence(1)
    h.sleep_ms(2000)
    assert h.now_ms == t0 + 2000, "a miss runs the live path"
    h.assert_replay_divergence(2)


# P16
def test_a_changed_child_input_diverges_and_now_replays_the_recorded_value():
    h = CleatTestHarness()
    h.enable_replay()
    h.child_workflow("kid", {"n": 1})
    h.sleep_ms(1000)
    recorded_now = h.now()
    h.start_replay()
    h.set_time(0)
    h.child_workflow("kid", {"n": 1})
    h.sleep_ms(1000)
    assert h.now() == recorded_now, "now() replays what it returned while recording"
    h.assert_replay_divergence(0)
    h.child_workflow("kid", {"n": 2})  # the workflow does not await_child, so one miss
    h.assert_replay_divergence(1)


# P17
@pytest.mark.parametrize(
    "call",
    [
        lambda h: h.continue_as_new_versioned({}, 2),
        lambda h: h.signal_workflow("run", "sig", {}),
        lambda h: h.acquire_lock("k", 1.0),
        lambda h: h.release_lock("k"),
        lambda h: h.side_effect("x"),
    ],
    ids=["continue_as_new_versioned", "signal_workflow", "acquire_lock", "release_lock", "side_effect"],
)
def test_the_five_unimplemented_families_still_raise_and_record_nothing(call):
    h = CleatTestHarness()
    h.enable_replay()
    with pytest.raises(NotImplementedError):
        call(h)
    assert h._replay_history == []
    h.start_replay()
    with pytest.raises(NotImplementedError):
        call(h)
    h.assert_replay_divergence(0)


# The rules the plan added after review.
def test_a_suspend_is_recorded_as_an_error_and_raised_again():
    h = CleatTestHarness()
    h.enable_replay()
    with pytest.raises(SuspendSentinel):
        h.await_signals_ms(["never"], None)
    h.start_replay()
    with pytest.raises(SuspendSentinel):
        h.await_signals_ms(["never"], None)
    h.assert_replay_divergence(0)


def test_a_base_exception_is_not_recorded(monkeypatch):
    h = CleatTestHarness()

    def interrupted(*_a):
        raise KeyboardInterrupt

    monkeypatch.setattr(h, "_call_live", interrupted)
    h.enable_replay()
    with pytest.raises(KeyboardInterrupt):
        h.call("svc", "op", {})
    assert h._replay_history == []


def test_a_mutable_result_is_copied_on_record_and_on_replay():
    h = CleatTestHarness()
    h.stub_signal("sig", "payload")
    h.enable_replay()
    first = h.await_signals_ms(["sig"], 10)
    first.payload = "MUTATED AFTER RECORDING"
    h.start_replay()
    again = h.await_signals_ms(["sig"], 10)
    assert again.payload == "payload", "the workflow's later mutation did not reach the record"
    again.payload = "MUTATED DURING REPLAY"
    assert h.await_signals_ms(["sig"], 10).payload == "payload", "a hit hands out a copy"
    h.assert_replay_divergence(0)


def test_recorded_call_has_gos_fields():
    assert list(RecordedCall.__dataclass_fields__) == ["function", "args", "response", "error"]


def test_enable_replay_keeps_the_history_it_already_has():
    h = CleatTestHarness()
    h.enable_replay()
    h.now()
    h.enable_replay()
    h.random()
    assert keys(h) == ["Now", "Random"]


def test_the_constant_keys_replay_their_first_record():
    h = CleatTestHarness()
    h.enable_replay()
    h.set_time(1000)
    first = h.now()
    h.set_time(2000)
    h.now()  # recorded again under the same key
    h.start_replay()
    h.set_time(9999)
    assert h.now() == first == 1000
    h.assert_replay_divergence(0)
