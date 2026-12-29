"""LocalHostCalls must consume, on replay, every call it recorded (cleat#5341).

``now``, ``random``, ``current_workflow_id``, ``current_run_id``, ``version``
and ``min_version`` called ``_record`` and had no replay branch. A recorded
workflow that read the clock either side of a ``sleep_ms`` therefore failed
its replay at the first ``sleep_ms`` with
``Replay mismatch at cursor 0: expected 'sleep_ms', got 'now'``: the replay
never consumed the ``now`` entry, so every later ``_replay_next`` was one
entry behind. It was measured on a real guest in the cleat#5313 clock-patch
measurement.

Nothing caught it because the one replay test (``test_local_host.py``)
replays ``host_side_effect`` alone, and the one census over this class
(``test_local_host_mirrors_host_calls.py``) compares method NAMES with
``HostCalls`` and never looks at replay.

Real ``sleep_ms`` sleeps in record mode, so every script here uses 5 ms.
"""

import ast
from collections.abc import Callable
from pathlib import Path
from typing import Any

import pytest

import cleat_sdk.local_host as local_host_module
from cleat_sdk.local_host import LocalHostCalls

LOCAL_CALLS = (
    "now",
    "random",
    "current_workflow_id",
    "current_run_id",
    "version",
    "min_version",
)

# One value per call that no default LocalHostCalls would ever return, so a
# replay that answers from the live attribute instead of the log is visible.
SENTINEL: dict[str, Any] = {
    "now": 1_700_000_000_123,
    "random": 7,
    "current_workflow_id": "recorded-wf",
    "current_run_id": "recorded-run",
    "version": 9,
    "min_version": 3,
}


def _record_then_replay(
    script: Callable[[LocalHostCalls], Any],
) -> tuple[Any, Any, list[dict], LocalHostCalls]:
    """Run ``script`` in record mode, then again on a fresh replay host."""
    h = LocalHostCalls()
    recorded = script(h)
    log = h.get_event_log()
    r = LocalHostCalls(mode="replay")
    r.load_event_log(log)
    replayed = script(r)
    return recorded, replayed, log, r


def _read_around_sleeps(name: str) -> Callable[[LocalHostCalls], list[Any]]:
    def script(h: LocalHostCalls) -> list[Any]:
        x = getattr(h, name)()
        h.sleep_ms(5)
        y = getattr(h, name)()
        h.sleep_ms(5)
        return [x, y]

    return script


def test_issue_5341_clock_read_either_side_of_a_sleep_replays() -> None:
    def script(h: LocalHostCalls) -> list[int]:
        a = h.now()
        h.sleep_ms(5)
        b = h.now()
        return [a, b]

    recorded, replayed, log, r = _record_then_replay(script)
    assert replayed == recorded
    assert recorded[1] - recorded[0] == 5  # record mode advances the clock by the sleep
    assert r._replay_cursor == len(log)


@pytest.mark.parametrize("name", LOCAL_CALLS)
def test_every_local_call_replays_around_a_sleep(name: str) -> None:
    recorded, replayed, log, r = _record_then_replay(_read_around_sleeps(name))
    assert replayed == recorded
    assert [e["method"] for e in log] == [name, "sleep_ms", name, "sleep_ms"]
    assert r._replay_cursor == len(log)


@pytest.mark.parametrize("name", LOCAL_CALLS)
def test_replay_returns_the_recorded_value_not_the_live_one(name: str) -> None:
    h = LocalHostCalls()
    getattr(h, name)()
    h.sleep_ms(5)
    log = h.get_event_log()
    assert log[0]["method"] == name
    log[0]["result"] = SENTINEL[name]

    r = LocalHostCalls(mode="replay")
    r.load_event_log(log)
    assert getattr(r, name)() == SENTINEL[name]
    r.sleep_ms(5)
    assert r._replay_cursor == len(log)


def test_a_full_local_call_sequence_replays() -> None:
    def script(h: LocalHostCalls) -> list[Any]:
        out: list[Any] = [h.now(), h.random()]
        h.sleep_ms(5)
        out += [h.current_workflow_id(), h.current_run_id()]
        h.log("x")
        out += [h.version(), h.min_version()]
        h.sleep_ms(5)
        out.append(h.now())
        return out

    h = LocalHostCalls()
    recorded = script(h)
    r = LocalHostCalls(mode="replay")
    r.load_event_log(h.get_event_log())
    # Nothing the replay host holds may leak into what it returns.
    r._now_ms = 0
    r._workflow_id = "other"
    r._run_id = "other"
    r._workflow_version = 99
    r._workflow_min_version = 98
    assert script(r) == recorded


def test_uuid_replays_from_the_recorded_workflow_id() -> None:
    h = LocalHostCalls()
    recorded = h.uuid("s")
    h.sleep_ms(5)
    r = LocalHostCalls(mode="replay")
    r.load_event_log(h.get_event_log())
    r._workflow_id = "other"
    assert r.uuid("s") == recorded
    r.sleep_ms(5)  # would raise a mismatch if uuid left its entry unconsumed


def test_a_replayed_clock_read_with_no_recorded_entry_is_a_mismatch() -> None:
    h = LocalHostCalls()
    h.sleep_ms(5)
    r = LocalHostCalls(mode="replay")
    r.load_event_log(h.get_event_log())
    with pytest.raises(
        RuntimeError, match=r"Replay mismatch at cursor 0: expected 'now', got 'sleep_ms'"
    ):
        r.now()


# ----------------------------------------------------------------------
# Census: every method that records must also replay what it records.
# ----------------------------------------------------------------------

_NON_CONSTANT = "<non-constant first argument>"


def _first_arg_names(method: ast.AST, attr: str) -> set[str]:
    names: set[str] = set()
    for node in ast.walk(method):
        if (
            isinstance(node, ast.Call)
            and isinstance(node.func, ast.Attribute)
            and node.func.attr == attr
            and isinstance(node.func.value, ast.Name)
            and node.func.value.id == "self"
        ):
            arg = node.args[0] if node.args else None
            if isinstance(arg, ast.Constant) and isinstance(arg.value, str):
                names.add(arg.value)
            else:
                names.add(_NON_CONSTANT)
    return names


def _scan(source: str) -> dict[str, tuple[set[str], set[str]]]:
    """Return ``{method: (recorded names, replayed names)}`` for LocalHostCalls.

    Names are the string first argument of ``self._record(...)`` and
    ``self._replay_next(...)``, not the method's own name: ``host_side_effect``
    records and replays ``"side_effect"``.
    """
    out: dict[str, tuple[set[str], set[str]]] = {}
    for cls in ast.walk(ast.parse(source)):
        if isinstance(cls, ast.ClassDef) and cls.name == "LocalHostCalls":
            for m in cls.body:
                if isinstance(m, (ast.FunctionDef, ast.AsyncFunctionDef)):
                    rec = _first_arg_names(m, "_record")
                    if rec:
                        out[m.name] = (rec, _first_arg_names(m, "_replay_next"))
    return out


def _unreplayed(source: str) -> dict[str, set[str]]:
    """Methods whose recorded names are not all replayed, with the missing names."""
    return {
        m: rec - rep
        for m, (rec, rep) in _scan(source).items()
        if _NON_CONSTANT in rec or not rec <= rep
    }


def test_every_recorded_local_host_call_has_a_replay_path() -> None:
    source = Path(local_host_module.__file__).read_text()
    assert _unreplayed(source) == {}, (
        "these LocalHostCalls methods call self._record(<name>) with no matching "
        "self._replay_next(<name>), so a replay leaves the entry unconsumed and every "
        "later call is one entry behind (cleat#5341)"
    )
    # The scan must see the methods it exists to check, or the line above is vacuous.
    recorded = set().union(*(rec for rec, _ in _scan(source).values()))
    assert recorded >= set(LOCAL_CALLS) | {"sleep_ms", "side_effect"}


def test_census_reports_a_method_that_records_without_replaying() -> None:
    source = (
        "class LocalHostCalls:\n"
        "    def now(self):\n"
        "        r = 1\n"
        "        self._record('now', result=r)\n"
        "        return r\n"
        "    def log(self, m):\n"
        "        if self._mode == 'replay':\n"
        "            self._replay_next('log')\n"
        "            return\n"
        "        self._record('log', message=m)\n"
        "    def dynamic(self, n):\n"
        "        self._record(n, result=1)\n"
    )
    assert _unreplayed(source) == {"now": {"now"}, "dynamic": {_NON_CONSTANT}}
