"""``cleat_sdk.vet`` error for a real-time clock read or sleep in workflow code (cleat#4396).

A Python or C# workflow reads the host's own monotonic clock: ``wasi:clocks/monotonic-clock`` is not shadowed, because a shadow replaces the whole
interface and its ``subscribe-instant`` / ``subscribe-duration`` return pollables the host cannot supply. Measured 2026-11-23 on componentize-py
0.25.1 with the probe from cleat#4396: two runs of one workflow id read different monotonic values (``mono_delta`` 0.5029 and 0.5021 for a
``time.sleep(0.5)``) and a ``while monotonic() - t0 < 0.5`` loop ran 41 then 42 iterations. The owner decided to keep the clock real and say so, so what
changed is this check. It was a warning under cleat#4396 and is an error since cleat#5310 (owner decision, 2026-12-27), so a workflow that reads these clocks no longer builds.

- **PY016** (an ERROR since cleat#5310; a warning under cleat#4396) ``time.monotonic``, ``time.monotonic_ns``, ``time.perf_counter``, ``time.perf_counter_ns``,
  ``time.process_time``, ``time.process_time_ns``, and a
  ``time.sleep`` written through an alias. A ``time.sleep`` written as ``time.sleep`` is the existing PY004 ERROR and is not reported twice.

What these tests pin is the RULE: which spellings are flagged, where, and what the message tells the author. The measurements are in the issue.
"""

from __future__ import annotations

import json
import textwrap

import pytest

from cleat_sdk import vet
from cleat_sdk.vet import MONOTONIC_CLOCK_CALLS, PROCESS_TIME_CALLS, analyze_file

MONOTONIC = ["monotonic", "monotonic_ns", "perf_counter", "perf_counter_ns"]
PROCESS_TIME = ["process_time", "process_time_ns"]


def _analyze(tmp_path, source: str):
    f = tmp_path / "wf.py"
    f.write_text(textwrap.dedent(source))
    return analyze_file(str(f))


def _by_code(result, code: str) -> list[dict]:
    """The ERRORS carrying ``code``. A warning carrying it fails here first, so every ``== []`` below is two-sided: a regression of PY016 back to a
    warning would otherwise leave the errors empty and pass every negative case."""
    assert [w for w in result.warnings if w["code"] == code] == [], f"{code} reported as a warning: it is an error since cleat#5310"
    return [e for e in result.errors if e["code"] == code]


def _codes(items) -> set[str]:
    return {i["code"] for i in items}


def _wrap(body: str, top: str = "") -> str:
    """A workflow module: ``top`` at module level, ``body`` inside the entry function."""
    inner = textwrap.indent(textwrap.dedent(body).strip("\n"), "    ")
    return (
        "from cleat_sdk import HostCalls, cleat_entry\n"
        f"{textwrap.dedent(top)}\n"
        '@cleat_entry("wf")\n'
        "def wf(h: HostCalls, request: dict) -> str:\n"
        f"{inner}\n"
        "    return ''\n"
    )


# ---------------------------------------------------------------------------
# The calls
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("name", MONOTONIC)
def test_py016_flags_each_monotonic_call(tmp_path, name) -> None:
    """KNOWN POSITIVE: each of the four calls, written as the SDK's own docs would write them, is an error and not a warning (cleat#5310)."""
    result = _analyze(tmp_path, _wrap(f"started = time.{name}()", top="import time\n"))
    found = _by_code(result, "PY016")
    assert len(found) == 1, result.errors
    w = found[0]
    assert f"time.{name}()" in w["message"]
    assert "replay" in w["message"]
    assert "h.now()" in w["suggestion"]
    assert "PY016" not in _codes(result.warnings), "PY016 is an error: it refuses the build"
    assert w["line"] == 6 and w["file"].endswith("wf.py"), w


def test_py016_the_table_is_exactly_the_four_calls() -> None:
    """The table is the rule: a fifth entry or a missing one changes what authors are told."""
    assert sorted(MONOTONIC_CLOCK_CALLS) == sorted(MONOTONIC)


def test_py016_a_reference_without_a_call_is_flagged(tmp_path) -> None:
    """``clock = time.perf_counter`` and ``timeit``-style ``default_timer=time.monotonic`` read the clock later."""
    result = _analyze(tmp_path, _wrap("clock = time.perf_counter\nclock()", top="import time\n"))
    assert len(_by_code(result, "PY016")) == 1


def test_py016_the_message_names_the_remedy_and_the_reason(tmp_path) -> None:
    """The author is told what to use instead and why, which is what makes it a warning someone acts on."""
    result = _analyze(tmp_path, _wrap("time.monotonic()", top="import time\n"))
    w = _by_code(result, "PY016")[0]
    assert "differs between a run and its replay" in w["message"]
    assert "h.now()" in w["suggestion"] and "h.sleep(" in w["suggestion"]


# ---------------------------------------------------------------------------
# Spellings
# ---------------------------------------------------------------------------


def test_py016_module_alias(tmp_path) -> None:
    result = _analyze(tmp_path, _wrap("t.monotonic()", top="import time as t\n"))
    assert len(_by_code(result, "PY016")) == 1


@pytest.mark.parametrize("name", MONOTONIC)
def test_py016_from_import(tmp_path, name) -> None:
    result = _analyze(tmp_path, _wrap(f"{name}()", top=f"from time import {name}\n"))
    found = _by_code(result, "PY016")
    assert len(found) == 1, result.errors
    assert f"time.{name}()" in found[0]["message"]


def test_py016_from_import_with_an_alias(tmp_path) -> None:
    result = _analyze(tmp_path, _wrap("clock()", top="from time import perf_counter_ns as clock\n"))
    found = _by_code(result, "PY016")
    assert len(found) == 1
    assert "time.perf_counter_ns()" in found[0]["message"], (
        "the message names the real function, not the alias"
    )


def test_py016_an_import_inside_the_function_is_resolved_too(tmp_path) -> None:
    result = _analyze(tmp_path, _wrap("from time import monotonic\nmonotonic()"))
    assert len(_by_code(result, "PY016")) == 1


# ---------------------------------------------------------------------------
# time.sleep: PY004 is the error, through an alias too (cleat#4403)
# ---------------------------------------------------------------------------


def test_time_sleep_written_plainly_is_the_existing_error_and_not_reported_twice(tmp_path) -> None:
    """The direct spelling is PY004 (an error, unchanged); PY016 must not repeat it."""
    result = _analyze(tmp_path, _wrap("time.sleep(1)", top="import time\n"))
    assert "PY004" in _codes(result.errors)
    assert _by_code(result, "PY016") == []


def test_time_sleep_through_an_alias_is_the_same_py004_error(tmp_path) -> None:
    """PY004 used to match the spelling ``time.sleep`` and nothing else, and the alias was only a PY016 warning under cleat#4396, before PY016 was an error. It blocks the same way (cleat#4403), so it is the same error."""
    for top, body in (
        ("import time as t\n", "t.sleep(1)"),
        ("from time import sleep\n", "sleep(1)"),
        ("from time import sleep as nap\n", "nap(1)"),
    ):
        result = _analyze(tmp_path, _wrap(body, top=top))
        errors = [e for e in result.errors if e["code"] == "PY004"]
        assert len(errors) == 1, (top, body, result.warnings, result.errors)
        assert "time.sleep()" in errors[0]["message"] and "alias" in errors[0]["message"]
        assert "h.sleep(" in errors[0]["suggestion"]
        assert _by_code(result, "PY016") == [], "reported once, as PY004, not also as PY016"


def test_the_sleep_message_states_what_was_measured_about_the_instance_timeout(tmp_path) -> None:
    """cleat#4403, measured: an in-guest sleep blocks its execution for the whole duration and the instance timeout does not interrupt it."""
    errors = _analyze(tmp_path, _wrap("t.sleep(1)", top="import time as t\n")).errors
    sleep = next(e for e in errors if e["code"] == "PY004")["message"]
    assert "instance timeout" in sleep and "cleat#4403" in sleep
    errors = _analyze(tmp_path, _wrap("time.sleep(1)", top="import time\n")).errors
    error = next(e["message"] for e in errors if e["code"] == "PY004")
    assert "instance timeout" in error and "cleat#4403" in error


# ---------------------------------------------------------------------------
# Not flagged
# ---------------------------------------------------------------------------


def test_py016_the_durable_clock_is_not_flagged(tmp_path) -> None:
    """NEGATIVE CONTROL: the remedy the warning recommends is itself clean."""
    result = _analyze(
        tmp_path,
        _wrap("started = h.now()\nh.sleep(1)\nelapsed_ms = h.now() - started", top="import time\n"),
    )
    assert _by_code(result, "PY016") == []


def test_py016_wall_clock_and_other_time_functions_are_not_this_rule(tmp_path) -> None:
    """``time.time`` is PY005's; ``time.strftime`` is not a clock read this rule is about."""
    result = _analyze(tmp_path, _wrap("time.strftime('%Y')\ntime.gmtime(0)", top="import time\n"))
    assert _by_code(result, "PY016") == []


def test_py016_an_unrelated_object_with_the_same_method_name_is_not_flagged(tmp_path) -> None:
    """``monotonic`` is a common name. Only a name that resolves to the ``time`` module counts."""
    result = _analyze(
        tmp_path,
        _wrap(
            "m = Meter()\nm.monotonic()\nperf_counter = 3\nprint_nothing = perf_counter",
            top="class Meter:\n    def monotonic(self):\n        return 0\n",
        ),
    )
    assert _by_code(result, "PY016") == []


def test_py016_only_what_the_workflow_executes_is_checked(tmp_path) -> None:
    """Scope is the determinism scope: a helper the entry reaches is checked, a harness it never calls is not (the PY010 rule, same reason)."""
    source = (
        "import time\n"
        "from cleat_sdk import HostCalls, cleat_entry\n"
        "def reached():\n"
        "    return time.monotonic()\n"
        "def harness_only():\n"
        "    return time.perf_counter()\n"
        '@cleat_entry("wf")\n'
        "def wf(h: HostCalls, request: dict) -> str:\n"
        "    reached()\n"
        "    return ''\n"
    )
    found = _by_code(_analyze(tmp_path, source), "PY016")
    assert [w["line"] for w in found] == [4], found


def test_py016_a_module_level_call_is_not_flagged_because_it_is_a_build_time_constant(
    tmp_path,
) -> None:
    """``T0 = time.monotonic()`` at module level is evaluated once, while componentize-py builds, so a run and its replay read the same value.

    Measured in review (cleat#4428): the same ``2.607878167`` on both runs. The scope is the functions an entry point reaches, as for every other rule here.
    """
    result = _analyze(
        tmp_path, _wrap("return_value = T0", top="import time\nT0 = time.monotonic()\n")
    )
    assert _by_code(result, "PY016") == []


def test_py016_a_module_level_reference_is_flagged_where_it_is_called(tmp_path) -> None:
    """KNOWN POSITIVE for the half that was missed: ``clock = time.perf_counter`` at module level, ``clock()`` in the entry.

    Measured in review (cleat#4428): ``clock()`` read 0.0199 and then 0.0109 on two runs of one workflow id, the real clock at run time, while the
    module-level CALL above was frozen. The warning is at the use, line 6 of the module, because that is where the clock is read.
    """
    result = _analyze(
        tmp_path, _wrap("t0 = clock()", top="import time\nclock = time.perf_counter\n")
    )
    found = _by_code(result, "PY016")
    assert len(found) == 1, result.errors
    assert "time.perf_counter()" in found[0]["message"]
    assert found[0]["line"] == 7, found


def test_py016_module_level_references_in_every_spelling(tmp_path) -> None:
    """Plain, annotated and aliased-module forms, and ``time.sleep`` held in a name (PY004 matches the spelling ``time.sleep`` only)."""
    for top, body, function in (
        ("import time\nclock: object = time.monotonic_ns\n", "clock()", "time.monotonic_ns()"),
        ("import time as t\nclock = t.perf_counter_ns\n", "clock()", "time.perf_counter_ns()"),
    ):
        found = _by_code(_analyze(tmp_path, _wrap(body, top=top)), "PY016")
        assert len(found) == 1, (top, body, found)
        assert function in found[0]["message"]


def test_a_module_level_reference_to_time_sleep_is_the_py004_error_where_it_is_called(tmp_path) -> None:
    """``nap = time.sleep`` then ``nap(1)``: the plain-spelling rule cannot see it, the alias rule can, and it is the error."""
    result = _analyze(tmp_path, _wrap("nap(1)", top="import time\nnap = time.sleep\n"))
    assert [e["code"] for e in result.errors if e["code"] == "PY004"] == ["PY004"], (result.errors, result.warnings)


def test_py016_a_module_level_reference_that_is_never_called_warns_nowhere(tmp_path) -> None:
    """The warning is at the use. An alias nothing calls reads no clock, and an unrelated module-level assignment is not an alias."""
    result = _analyze(
        tmp_path,
        _wrap(
            "unused = (label, other)",
            top="import time\nclock = time.perf_counter\nlabel = time.timezone\nother = len\n",
        ),
    )
    assert _by_code(result, "PY016") == []


def test_py016_a_module_level_reference_to_an_unrelated_object_is_not_an_alias(tmp_path) -> None:
    """``tick = meter.monotonic`` is a method of a name that is not the ``time`` module. Calling ``tick()`` reads whatever that object reads."""
    top = "class Meter:\n    def monotonic(self):\n        return 0\n\nmeter = Meter()\ntick = meter.monotonic\n"
    assert _by_code(_analyze(tmp_path, _wrap("tick()", top=top)), "PY016") == []


def test_py016_a_clock_call_in_a_module_level_def_header_is_a_build_time_constant(tmp_path) -> None:
    """A default and a decorator are evaluated when the ``def`` statement runs, which for a module-level ``def`` is while componentize-py builds.

    So ``def helper(t0=time.monotonic())`` is the module-level ``T0 = time.monotonic()`` above in another place, and is not flagged (cleat#4436).
    KNOWN POSITIVE in the same source: the call in ``helper``'s BODY is flagged, so ``helper`` is in scope and the empty header is not "never checked".
    """
    top = (
        "import functools\n"
        "import time\n"
        "@functools.lru_cache(maxsize=int(time.monotonic()))\n"
        "def helper(t0=time.monotonic(), *, t1=time.perf_counter_ns()):\n"
        "    x = time.perf_counter()\n"
        "    return t0\n"
    )
    found = _by_code(_analyze(tmp_path, _wrap("helper()", top=top)), "PY016")
    assert [w["line"] for w in found] == [6], found
    assert "time.perf_counter()" in found[0]["message"]


def test_py016_a_clock_reference_as_a_default_is_flagged_at_the_default(tmp_path) -> None:
    """``def helper(clock=time.perf_counter): return clock()`` reads the real clock at run time, through the parameter.

    The default is evaluated at build time like a module-level statement, so the module-level split applies: a CALL is a constant, a REFERENCE
    is a live clock. The parameter is not tracked, so the warning is at the default, as it was before cleat#4436.
    """
    top = (
        "import time\n"
        "from time import monotonic_ns as m\n"
        "def helper(clock=time.perf_counter, *, ns=m):\n"
        "    return clock() + ns()\n"
    )
    found = _by_code(_analyze(tmp_path, _wrap("helper()", top=top)), "PY016")
    assert sorted((w["line"], w["message"].split("(")[0]) for w in found) == [
        (4, "time.monotonic_ns"),
        (4, "time.perf_counter"),
    ], found


def test_py016_an_alias_of_an_imported_clock_is_flagged_where_it_is_called(tmp_path) -> None:
    """KNOWN POSITIVE for the false negative in cleat#4436: ``from time import perf_counter`` then ``clock = perf_counter``, two hops from the import."""
    result = _analyze(
        tmp_path, _wrap("t0 = clock()", top="from time import perf_counter\nclock = perf_counter\n")
    )
    found = _by_code(result, "PY016")
    assert len(found) == 1, result.errors
    assert "time.perf_counter()" in found[0]["message"]
    assert found[0]["line"] == 7, found


def test_py016_an_alias_chain_resolves_at_any_depth_in_file_order(tmp_path) -> None:
    """Each alias is recorded as the ``time`` function it names, so one pass in file order resolves a chain of any length, from either form."""
    for top, body, function in (
        ("from time import monotonic_ns as m\na = m\nb = a\nc: object = b\n", "c()", "time.monotonic_ns()"),
        ("import time\na = time.perf_counter\nb = a\n", "b()", "time.perf_counter()"),
    ):
        found = _by_code(_analyze(tmp_path, _wrap(body, top=top)), "PY016")
        assert len(found) == 1, (top, found)
        assert function in found[0]["message"]


def test_py016_a_name_not_already_recorded_as_a_clock_is_not_an_alias(tmp_path) -> None:
    """``a = b``, ``b = a`` and ``x = len`` name nothing recorded, so none of them is followed, and the cycle cannot loop.

    The chain is one in-order pass that records a name only when its value is ALREADY recorded. A resolver that followed names recursively would
    raise ``RecursionError`` on ``a = b`` / ``b = a``; one that recorded any name would warn ``time.len()`` here.
    """
    result = _analyze(tmp_path, _wrap("y = (a, b, x)\nx()", top="a = b\nb = a\nx = len\n"))
    assert _by_code(result, "PY016") == []
    assert [e for e in result.errors if e["code"] == "PY004"] == []


def test_a_two_hop_alias_of_time_sleep_is_the_py004_error_where_it_is_called(tmp_path) -> None:
    """``from time import sleep`` then ``nap = sleep``: the chain is shared with ``time.sleep``, so the alias is the PY004 error, as one hop is."""
    result = _analyze(tmp_path, _wrap("nap(1)", top="from time import sleep\nnap = sleep\n"))
    assert [(e["code"], e["line"]) for e in result.errors if e["code"] == "PY004"] == [("PY004", 7)], result.errors


# ---------------------------------------------------------------------------
# time.process_time / time.process_time_ns
# ---------------------------------------------------------------------------


def test_py016_the_process_time_table_is_exactly_the_two_calls() -> None:
    assert sorted(PROCESS_TIME_CALLS) == sorted(PROCESS_TIME)


@pytest.mark.parametrize("name", PROCESS_TIME)
def test_py016_flags_each_process_time_call(tmp_path, name) -> None:
    """KNOWN POSITIVE. Measured 2026-11-23: two runs of one workflow id read -2.0412 and -2.0397 seconds (negative on both), so the value differs
    between a run and its replay. It is PY016, an error, with the same remedy as the monotonic reads."""
    result = _analyze(tmp_path, _wrap(f"cpu = time.{name}()", top="import time\n"))
    found = _by_code(result, "PY016")
    assert len(found) == 1, result.errors
    assert f"time.{name}()" in found[0]["message"]
    assert "h.now()" in found[0]["suggestion"]
    assert "PY016" not in _codes(result.warnings), "PY016 is an error: it refuses the build"


@pytest.mark.parametrize("name", PROCESS_TIME)
def test_py016_the_process_time_message_says_what_it_reads_not_what_the_monotonic_reads_do(
    tmp_path, name
) -> None:
    """``process_time`` is not the monotonic clock, and the message must not call it that."""
    message = _by_code(_analyze(tmp_path, _wrap(f"time.{name}()", top="import time\n")), "PY016")[
        0
    ]["message"]
    assert "process-time clock" in message and "monotonic" not in message
    assert "differs between a run and its replay" in message


@pytest.mark.parametrize("name", PROCESS_TIME)
def test_py016_process_time_through_an_import_and_an_alias(tmp_path, name) -> None:
    for top, body in (
        (f"from time import {name}\n", f"{name}()"),
        (f"from time import {name} as cpu\n", "cpu()"),
        ("import time as t\n", f"t.{name}()"),
        (f"import time\nclock = time.{name}\n", "clock()"),
    ):
        found = _by_code(_analyze(tmp_path, _wrap(body, top=top)), "PY016")
        assert len(found) == 1, (top, body, found)
        assert f"time.{name}()" in found[0]["message"]


# ---------------------------------------------------------------------------
# The CLI: the exit status is what ``cleat build`` reads (cleat#5310)
# ---------------------------------------------------------------------------


def _run_cli(monkeypatch, capsys, path, *flags: str) -> tuple[int, str]:
    monkeypatch.setattr("sys.argv", ["vet", *flags, str(path)])
    code = vet.main()
    return code, capsys.readouterr().out


def test_py016_cli_exits_1_on_a_monotonic_read(tmp_path, monkeypatch, capsys) -> None:
    """KNOWN POSITIVE for the refusal: a workflow that reads the monotonic clock makes the vet exit 1, which ``cleat build`` reports as a violation."""
    f = tmp_path / "wf.py"
    f.write_text(_wrap("started = time.monotonic()", top="import time\n"))
    code, out = _run_cli(monkeypatch, capsys, f)
    assert code == 1, out
    assert "PY016" in out and "1 errors" in out, out


def test_py016_cli_exits_0_on_a_clean_workflow(tmp_path, monkeypatch, capsys) -> None:
    """NEGATIVE CONTROL for the row above: the same file without the read exits 0, so the exit status is about PY016 and not about the harness."""
    f = tmp_path / "wf.py"
    f.write_text(_wrap("started = h.now()"))
    code, out = _run_cli(monkeypatch, capsys, f)
    assert code == 0, out
    assert "PY016" not in out


def test_py016_cli_json_puts_py016_under_errors(tmp_path, monkeypatch, capsys) -> None:
    f = tmp_path / "wf.py"
    f.write_text(_wrap("started = time.perf_counter()", top="import time\n"))
    code, out = _run_cli(monkeypatch, capsys, f, "--json")
    assert code == 1
    report = json.loads(out)
    assert [e["code"] for e in report["errors"]] == ["PY016"], report
    assert "PY016" not in _codes(report["warnings"]), report


def test_py017_is_still_a_warning(tmp_path) -> None:
    """Only PY016 changed severity: a blocking wait stays a warning and does not refuse a build."""
    result = _analyze(tmp_path, _wrap("select.select([], [], [], 1)", top="import select\n"))
    assert "PY017" in _codes(result.warnings), (result.errors, result.warnings)
    assert "PY017" not in _codes(result.errors)
