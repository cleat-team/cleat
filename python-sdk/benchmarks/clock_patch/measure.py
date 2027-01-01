"""cleat#5313: measure a guest-side clock patch for Python. MEASUREMENT ONLY.

Nothing here is imported by the SDK. ``install_patch`` is a *prototype* that lives in this file
and replaces ``time.monotonic``/``monotonic_ns``/``perf_counter``/``perf_counter_ns``/
``process_time``/``process_time_ns`` with a clock read from a host, and ``time.sleep`` with the
host's sleep. The question is what that does to code that polls or waits on those clocks.

Run (see README.md beside this file)::

    PYTHONPATH=python-sdk python3.14 python-sdk/benchmarks/clock_patch/measure.py --all --out rows.jsonl

Method, in one paragraph. A *cell* is one (id, clock model, host, run) and runs as ONE child
process with its own cap, so no patch leaks between cells and ``ru_maxrss`` is per cell. The child
arms ``ITIMER_REAL``; on expiry it flushes a final counters line and raises ``_CapHit`` (a
``BaseException``, so a workload's ``except Exception`` cannot swallow it). The hooks also flush a
counters line at least once a second, and the parent decodes the last one if it has to SIGKILL
the child. A cell with no counters line at all is UNMEASURED, never zero.

Nothing in this file is the wasm guest: it is native CPython, ``kqueue``/``epoll`` rather than WASI
``poll_oneoff``, and the host is a Python model of the engine clock (``EngineClockHost``), not the
engine.
"""

from __future__ import annotations

import argparse
import gc
import json
import os
import platform
import resource
import signal
import sys
import time
import tracemalloc
from types import SimpleNamespace
from typing import Any

from cleat_sdk.host_calls import SuspendSentinel
from cleat_sdk.local_host import LocalHostCalls

# The originals, captured before anything can patch them. Everything in this file that must
# not see the patch (timers, the hosts' own waiting, the cap) uses these.
_O = SimpleNamespace(
    monotonic=time.monotonic,
    monotonic_ns=time.monotonic_ns,
    perf_counter=time.perf_counter,
    perf_counter_ns=time.perf_counter_ns,
    process_time=time.process_time,
    process_time_ns=time.process_time_ns,
    sleep=time.sleep,
    time=time.time,
)
_CLOCKS = ("monotonic", "monotonic_ns", "perf_counter", "perf_counter_ns", "process_time",
           "process_time_ns")
_NS_CLOCKS = ("monotonic_ns", "perf_counter_ns", "process_time_ns")
_MS = 1_000_000  # ns per ms


def emit(obj: dict[str, Any]) -> None:
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()


class _CapHit(BaseException):
    """The cell's own timer expired."""


# ---------------------------------------------------------------------------------------------
# Hosts
# ---------------------------------------------------------------------------------------------


class EngineClockHost(LocalHostCalls):
    """A model of the engine's clock, built on engine facts (see the design doc).

    ``now()`` records no event and returns ``max(_now_ms, last_event_ts)``
    (``engine/lifecycle.go:401-428``). ``sleep_ms`` records no event either
    (``engine/durablecalls.go:961``) and completes at once when its deadline is behind real time.
    "0 events" is therefore a PROPERTY OF THIS MODEL, read from the engine code, not measured.
    """

    def __init__(self, mode: str = "record", start_ms: int | None = None) -> None:
        super().__init__(mode)
        s = int(_O.time() * 1000) if start_ms is None else int(start_ms)
        self._now_ms = s
        self._last_event_ts = s
        self.start_ms = s
        self.would_wait_ms = 0

    def now(self) -> int:
        return max(self._now_ms, self._last_event_ts)

    def sleep_ms(self, timeout_ms: int) -> bool:
        if timeout_ms <= 0:
            return False
        self._now_ms = max(self._now_ms, self.now()) + timeout_ms
        real_ms = int(_O.time() * 1000)
        if self._now_ms <= real_ms:
            return False
        rem = self._now_ms - real_ms
        if self._mode == "replay":
            self.would_wait_ms += rem
        _O.sleep(rem / 1000.0)
        return False


class FreshEngineHost(EngineClockHost):
    """The refused-park path: a fresh sleep raises ``SuspendSentinel`` (``host_calls.py:2027``)."""

    def sleep_ms(self, timeout_ms: int) -> bool:
        if self._mode == "record" and timeout_ms > 0:
            raise SuspendSentinel("sleep")
        return super().sleep_ms(timeout_ms)


def make_host(kind: str, p: dict[str, Any]) -> LocalHostCalls:
    mode = p.get("mode", "record")
    if kind == "engine":
        return EngineClockHost(mode, p.get("start_ms"))
    if kind == "fresh":
        return FreshEngineHost(mode, p.get("start_ms"))
    if kind == "local":
        return LocalHostCalls(mode)
    raise ValueError(f"unknown host {kind!r}")


# ---------------------------------------------------------------------------------------------
# The prototype patch
# ---------------------------------------------------------------------------------------------


class Ctx:
    """Mutable state shared by the patch, the hooks and the cell."""

    def __init__(self, cell: str, model: str, host_kind: str, params: dict[str, Any]) -> None:
        self.cell = cell
        self.model = model
        self.host_kind = host_kind
        self.p = params
        self.host: LocalHostCalls = make_host(host_kind, params)
        self.reads = 0
        self.sleeps = 0
        self.in_host = False
        self.extra: dict[str, Any] = {}
        self.t0 = _O.perf_counter()
        self.last_flush = self.t0
        self.jump_ns = int(float(params.get("jump_s", 0.0)) * 1_000_000_000)

    def counters(self) -> dict[str, Any]:
        d = {"cell": self.cell, "model": self.model, "elapsed_s": _O.perf_counter() - self.t0,
             "patched_reads": self.reads, "patched_sleeps": self.sleeps}
        d.update(self.extra)
        return d

    def flush(self, now: float | None = None) -> None:
        self.last_flush = _O.perf_counter() if now is None else now
        emit({"counters": self.counters()})

    def clock_ns(self) -> int:
        """The model's clock, in ns. ``reads`` has already been incremented for this read."""
        base = self.host.now() * _MS
        if self.model == "M1":
            return base
        if self.model == "M2":  # step-per-read: +1 ms per patched read (#1300)
            return base + self.reads * _MS
        if self.model == "M3":  # durable-sourced jump: +J per read (#1386)
            return base + self.reads * self.jump_ns
        raise ValueError(self.model)


def install_patch(ctx: Ctx) -> None:
    """Replace the six clocks and ``time.sleep``. ``time.time`` is left alone (PY005 owns it)."""
    if ctx.model == "M0":
        return

    def make_clock(name: str):
        orig = getattr(_O, name)
        as_ns = name in _NS_CLOCKS

        def patched():
            if ctx.in_host:  # the host's own waiting must see the real clock
                return orig()
            ctx.reads += 1
            now = _O.perf_counter()
            if now - ctx.last_flush >= 1.0:
                ctx.flush(now)
            ns = ctx.clock_ns()
            return ns if as_ns else ns / 1e9

        patched._cp_patched = True  # type: ignore[attr-defined]
        patched.__name__ = name
        return patched

    for name in _CLOCKS:
        setattr(time, name, make_clock(name))

    def patched_sleep(seconds: float) -> None:
        if ctx.in_host:  # LocalHostCalls.sleep_ms calls the module attribute `time.sleep`
            _O.sleep(seconds)
            return
        ctx.sleeps += 1
        ctx.in_host = True
        try:
            ctx.host.sleep_ms(int(seconds * 1000))
        finally:
            ctx.in_host = False

    patched_sleep._cp_patched = True  # type: ignore[attr-defined]
    time.sleep = patched_sleep  # type: ignore[assignment]


def is_patched() -> bool:
    return bool(getattr(time.monotonic, "_cp_patched", False))


# ---------------------------------------------------------------------------------------------
# Workloads. Each takes the Ctx and returns a dict of cell metrics.
# ---------------------------------------------------------------------------------------------


def _install_selector_counter(ctx: Ctx) -> None:
    import selectors

    cls = selectors.DefaultSelector
    orig = cls.select
    ctx.extra["selector_wakeups"] = 0

    def counted(self, timeout=None):
        ctx.extra["selector_wakeups"] += 1
        return orig(self, timeout)

    cls.select = counted  # type: ignore[method-assign]


def w_asyncio_sleep(ctx: Ctx) -> dict[str, Any]:
    import asyncio

    async def main() -> None:
        await asyncio.sleep(ctx.p["t"])

    asyncio.run(main())
    return {}


def w_wait_for(ctx: Ctx) -> dict[str, Any]:
    import asyncio

    async def main() -> bool:
        fut = asyncio.get_running_loop().create_future()
        try:
            await asyncio.wait_for(fut, ctx.p["t"])
        except TimeoutError:
            return True
        return False

    return {"timed_out": asyncio.run(main())}


def w_call_later(ctx: Ctx) -> dict[str, Any]:
    import asyncio

    async def main() -> None:
        loop = asyncio.get_running_loop()
        done = asyncio.Event()
        loop.call_later(ctx.p["t"], done.set)
        await done.wait()

    asyncio.run(main())
    return {}


def w_poll(ctx: Ctx) -> dict[str, Any]:
    deadline = time.monotonic() + ctx.p["t"]
    n = 0
    sleep_s = ctx.p.get("sleep_s")
    while time.monotonic() < deadline:
        n += 1
        if sleep_s:
            time.sleep(sleep_s)
    return {"loop_iterations": n}


def w_event_wait(ctx: Ctx) -> dict[str, Any]:
    import threading

    return {"event_set": threading.Event().wait(ctx.p["t"])}


def w_queue_get(ctx: Ctx) -> dict[str, Any]:
    import queue

    try:
        queue.Queue().get(timeout=ctx.p["t"])
    except queue.Empty:
        return {"raised_empty": True}
    return {"raised_empty": False}


def _gc_hooks() -> dict[int, int]:
    coll = {0: 0, 1: 0, 2: 0}

    def cb(phase: str, info: dict[str, Any]) -> None:
        if phase == "start":
            coll[info["generation"]] += 1

    gc.callbacks.append(cb)
    return coll


def w_churn(ctx: Ctx) -> dict[str, Any]:
    """(b): one durable sleep at iteration 0, then N iterations of cyclic garbage + one clock read."""
    n = int(ctx.p["n"])
    coll = _gc_hooks()
    if ctx.p.get("gcoff"):
        gc.disable()
    if ctx.p.get("traced"):
        tracemalloc.start()
    ctx.host.sleep_ms(500)
    for _ in range(n):
        a: list[Any] = []
        b = [a]
        a.append(b)
        time.monotonic()
    out: dict[str, Any] = {"n": n, "collections": {str(k): v for k, v in coll.items()}}
    if ctx.p.get("traced"):
        out["tracemalloc_peak_bytes"] = tracemalloc.get_traced_memory()[1]
        tracemalloc.stop()
    out["gc_enabled_at_end"] = gc.isenabled()
    return out


def w_churn_local(ctx: Ctx) -> dict[str, Any]:
    """(b) on LocalHostCalls record mode: every patched read appends an event."""
    n = int(ctx.p["n"])
    tracemalloc.start()
    for _ in range(n):
        time.monotonic()
    cur, peak = tracemalloc.get_traced_memory()
    tracemalloc.stop()
    return {"n": n, "tracemalloc_current_bytes": cur, "tracemalloc_peak_bytes": peak,
            "events": len(ctx.host._event_log)}


def w_c_sleep(ctx: Ctx) -> dict[str, Any]:
    """c1/c2/c2k: read, sleep 0.5 s, read."""
    t0 = time.monotonic()
    time.sleep(0.5)
    t1 = time.monotonic()
    h = ctx.host
    return {"t0": t0, "t1": t1, "delta": round(t1 - t0, 6), "now_ms_final": h._now_ms,
            "would_wait_ms": getattr(h, "would_wait_ms", None)}


def w_c3(ctx: Ctx) -> dict[str, Any]:
    """c3: record the sleep alone on LocalHostCalls; replay with reads around it."""
    out: dict[str, Any] = {}
    rec = ctx.host  # LocalHostCalls, record mode, patched
    time.sleep(0.5)
    out["record_events"] = [e.method for e in rec._event_log]
    rep = LocalHostCalls("replay")
    rep._event_log = list(rec._event_log)
    ctx.host = rep  # the patch follows ctx.host
    t0 = time.monotonic()
    time.sleep(0.5)
    t1 = time.monotonic()
    out.update(replay_delta=round(t1 - t0, 6), replay_t0=t0, replay_abs_equals_host_ctor_ms=
               (round(t0 * 1000) == rep._now_ms))
    # c3b: a read BETWEEN events on record is an event replay never consumes.
    rec2 = LocalHostCalls("record")
    ctx.host = rec2
    time.monotonic()
    time.sleep(0.01)
    time.monotonic()
    out["record2_events"] = [e.method for e in rec2._event_log]
    rep2 = LocalHostCalls("replay")
    rep2._event_log = list(rec2._event_log)
    ctx.host = rep2
    try:
        time.monotonic()
        time.sleep(0.01)
        out["replay2"] = "ok"
    except RuntimeError as e:
        out["replay2"] = f"RuntimeError: {e}"
    return out


def w_c4(ctx: Ctx) -> dict[str, Any]:
    t0 = time.perf_counter()
    w0 = _O.perf_counter()
    time.sleep(0.0005)  # int(0.5) == 0: sleep_ms(0), no wait
    waited = _O.perf_counter() - w0
    t1 = time.perf_counter()
    try:
        _ = 1000 / (time.perf_counter() - t0)
        zde = False
    except ZeroDivisionError:
        zde = True
    cg = time.clock_gettime(time.CLOCK_MONOTONIC)
    return {"clock_gettime_differs_from_patched_monotonic": abs(cg - time.monotonic()) > 1.0,
            "sub_ms_delta": t1 - t0, "real_s_in_sleep_0_5ms": waited, "zero_division": zde,
            "sleeps": ctx.sleeps}


def w_c5(ctx: Ctx) -> dict[str, Any]:
    """c5: a dependency's retry loop around time.sleep swallows SuspendSentinel (an Exception)."""
    swallowed = 0
    for _ in range(3):
        try:
            time.sleep(1)
            break
        except Exception:  # noqa: BLE001 - the dependency pattern under test
            swallowed += 1
    out: dict[str, Any] = {"swallowed": swallowed, "suspend_is_exception": issubclass(
        SuspendSentinel, Exception)}

    import asyncio

    async def main() -> dict[str, Any]:
        loop = asyncio.get_running_loop()
        lost: list[str] = []
        loop.set_exception_handler(lambda _l, c: lost.append(type(c.get("exception")).__name__))

        async def f() -> None:
            time.sleep(1)

        res: dict[str, Any] = {}
        try:
            await loop.create_task(f())
            res["awaited_task"] = "returned"
        except SuspendSentinel:
            res["awaited_task"] = "SuspendSentinel propagated"
        t = loop.create_task(f())
        await asyncio.sleep(0)
        del t
        gc.collect()
        await asyncio.sleep(0)
        res["fire_and_forget_lost"] = lost
        return res

    out.update(asyncio.run(main()))
    return out


def w_d(ctx: Ctx) -> dict[str, Any]:
    n = int(ctx.p["n"])
    seen = set()
    for _ in range(n):
        seen.add(time.monotonic_ns())
    return {"reads": n, "distinct_values": len(seen), "events": len(ctx.host._event_log)}


_STDLIB_MODS = ("asyncio", "threading", "queue", "sched", "timeit", "selectors", "socket",
                "subprocess", "concurrent.futures", "logging", "http.client", "urllib.request",
                "ssl", "sqlite3", "multiprocessing")


def w_cov(ctx: Ctx) -> dict[str, Any]:
    """Coverage: identity scan (bound at import: NOT covered) against a source scan."""
    import ast
    import importlib
    import inspect
    import re

    names = {*_CLOCKS, "sleep", "time"}
    originals = {id(getattr(_O, n)): n for n in names}
    for m in _STDLIB_MODS:
        importlib.import_module(m)
    bound: dict[str, str] = {}
    files: dict[str, str] = {}
    for modname in sorted(sys.modules):
        top = modname.split(".")[0]
        if not any(modname == m or modname.startswith(m + ".") or top == m.split(".")[0]
                   for m in _STDLIB_MODS):
            continue
        mod = sys.modules[modname]
        try:
            src = inspect.getsourcefile(mod)
        except TypeError:
            src = None
        if src:
            files[modname] = src
        for k, v in list(vars(mod).items()):
            if id(v) in originals and modname != "time" and not k.startswith("__"):
                bound[f"{modname}.{k}"] = originals[id(v)]
    # Source scan: pair first (whole file), then filter.
    attr_re = re.compile(r"\btime\.(monotonic_ns|monotonic|perf_counter_ns|perf_counter|"
                         r"process_time_ns|process_time|sleep)\(")
    from_re = re.compile(r"^\s*from\s+time\s+import\s+([^\n#]+)", re.M)
    src_attr: dict[str, int] = {}
    src_from: dict[str, list[str]] = {}
    ast_from: dict[str, list[str]] = {}
    for modname, path in files.items():
        try:
            text = open(path, encoding="utf-8").read()  # noqa: SIM115
        except OSError:
            continue
        a = len(attr_re.findall(text))
        if a:
            src_attr[modname] = a
        f = [x for ln in from_re.findall(text)
             for x in re.findall(r"(\w+)(?:\s+as\s+\w+)?", ln) if x in names]
        if f:
            src_from[modname] = f
        try:
            tree = ast.parse(text)
        except SyntaxError:
            continue
        af = [al.name for n in ast.walk(tree) if isinstance(n, ast.ImportFrom) and n.module == "time"
              for al in n.names if al.name in names]
        if af:
            ast_from[modname] = af
    return {
        "modules_scanned": len(files),
        "bound_at_import_NOT_covered": bound,
        "source_attr_call_covered": src_attr,
        "source_from_import_regex": src_from,
        "source_from_import_ast": ast_from,
        "regex_ast_disagree": sorted(set(src_from) ^ set(ast_from)),
    }


# cell id -> (workload, preconditions)
WORKLOADS = {
    "a1": w_asyncio_sleep, "a2": w_asyncio_sleep, "a3a": w_wait_for, "a3b": w_call_later,
    "a4": w_poll, "a5": w_poll, "a6a": w_event_wait, "a6b": w_queue_get, "a6l": w_queue_get,
    "b": w_churn, "bloc": w_churn_local,
    "c1": w_c_sleep, "c2": w_c_sleep, "c2k": w_c_sleep, "c3": w_c3, "c4": w_c4, "c5": w_c5,
    "d1e": w_d, "d1l": w_d, "d2": w_d, "cov": w_cov,
}
ASYNC_CELLS = {"a1", "a2", "a3a", "a3b"}


# ---------------------------------------------------------------------------------------------
# Child: run one cell
# ---------------------------------------------------------------------------------------------


def run_cell(cell: str, model: str, host_kind: str, cap: float, params: dict[str, Any]) -> None:
    ctx = Ctx(cell, model, host_kind, params)
    pre: dict[str, Any] = {"python": platform.python_version()}
    reasons: list[str] = []
    if cell in ("a6a", "a6b"):
        import queue
        import threading  # noqa: F401

        pre["early_import"] = True
    if cell == "a6l":
        pre["queue_absent_before_patch"] = "queue" not in sys.modules
        if not pre["queue_absent_before_patch"]:
            reasons.append("'queue' already in sys.modules before install_patch")
    if cell in ASYNC_CELLS:
        _install_selector_counter(ctx)
    install_patch(ctx)
    pre["patched"] = is_patched()
    if pre["patched"] != (model != "M0"):
        reasons.append(f"patched={pre['patched']} but model {model}")
    if model != "M0" and pre["patched"]:
        real_host, ctx.host = ctx.host, LocalHostCalls("record")
        try:
            time.sleep(0.001)
            pre["host_guard"] = len(ctx.host._event_log) == 1
        except RecursionError:
            pre["host_guard"] = False
        finally:
            ctx.host = real_host
            ctx.sleeps = 0
        if not pre["host_guard"]:
            reasons.append("host did not see the original time.sleep")
    if cell == "a6a" or cell == "a6b":
        import queue

        pre["queue_time_is_original"] = queue.time is _O.monotonic
        if not pre["queue_time_is_original"]:
            reasons.append("queue.time is not the original monotonic")
    if reasons:
        emit({"row": {"cell": cell, "model": model, "host": host_kind, "status": "UNMEASURED",
                      "reason": "; ".join(reasons), "pre": pre}})
        return

    def on_alarm(_signum: int, _frame: Any) -> None:
        ctx.flush()
        raise _CapHit

    signal.signal(signal.SIGALRM, on_alarm)
    ctx.t0 = ctx.last_flush = _O.perf_counter()
    cpu0 = _O.process_time()
    signal.setitimer(signal.ITIMER_REAL, cap)
    finished = True
    metrics: dict[str, Any] = {}
    error = None
    try:
        metrics = WORKLOADS[cell](ctx)
    except _CapHit:
        finished = False
    except Exception as e:  # noqa: BLE001 - a workload that raises is a row, not a crash
        error = f"{type(e).__name__}: {e}"
    signal.setitimer(signal.ITIMER_REAL, 0)
    wall = cap if not finished else _O.perf_counter() - ctx.t0
    row = {
        "cell": cell, "model": model, "host": host_kind, "python": platform.python_version(),
        "workload": WORKLOADS[cell].__name__, "params": params,
        "start_ms": getattr(ctx.host, "start_ms", None),
        "wall_s": round(wall, 4), "cpu_s": round(_O.process_time() - cpu0, 4),
        "finished": finished, "killed": False, "patched_reads": ctx.reads,
        "events_recorded": len(getattr(ctx.host, "_event_log", [])),
        "ru_maxrss_bytes": resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
        * (1 if sys.platform == "darwin" else 1024),
        "pre": pre, "status": "MEASURED" if error is None else "UNMEASURED",
    }
    if error:
        row["reason"] = error
    row.update(ctx.extra)
    if ctx.extra.get("selector_wakeups"):
        row["reads_per_wakeup"] = round(ctx.reads / ctx.extra["selector_wakeups"], 3)
    row.update(metrics)
    emit({"row": row})


# ---------------------------------------------------------------------------------------------
# Parent: the cell matrix, one child per cell
# ---------------------------------------------------------------------------------------------

def spawn(cell: str, model: str, host: str, cap: float, params: dict[str, Any]) -> dict[str, Any]:
    import subprocess

    cmd = [sys.executable, "-u", os.path.abspath(__file__), "--cell", cell, "--model", model,
           "--host", host, "--cap", str(cap), "--params", json.dumps(params)]
    base = {"cell": cell, "model": model, "host": host, "params": params,
            "python": platform.python_version()}
    try:
        r = subprocess.run(cmd, capture_output=True, timeout=cap + 5, check=False)
        out, killed, rc = r.stdout, False, r.returncode
        err = r.stderr
    except subprocess.TimeoutExpired as e:
        out, killed, rc, err = e.stdout or b"", True, None, e.stderr or b""
    last_counters, row = None, None
    for ln in out.decode("utf-8", "replace").splitlines():
        try:
            o = json.loads(ln)
        except ValueError:
            continue
        if "row" in o:
            row = o["row"]
        elif "counters" in o:
            last_counters = o["counters"]
    if row is not None:
        row.setdefault("params", params)
        row["child_rc"] = rc
        return row
    if killed and last_counters is not None:
        # killed=true is itself a measured fact for criterion (a): the cell reached its cap.
        return {**base, "status": "MEASURED", "finished": False, "killed": True, "wall_s": cap,
                "patched_reads": last_counters.get("patched_reads"), "counters": last_counters}
    tail = err.decode("utf-8", "replace").strip().splitlines()[-3:]
    return {**base, "status": "UNMEASURED", "finished": False, "killed": killed,
            "reason": f"no row and no counters line (rc={rc}, killed={killed}): {' | '.join(tail)}"}


def a_matrix() -> list[tuple[str, str, str, float, dict[str, Any]]]:
    """(cell, model, host, cap, params). Caps are per cell; the parent adds 5 s."""
    m: list[tuple[str, str, str, float, dict[str, Any]]] = []
    for mod, cap in (("M0", 10), ("M1", 10), ("M3", 10), ("M2", 120)):
        m.append(("a1", mod, "engine", cap, {"t": 0.5, "req_s": 0.5, "jump_s": 1.0}))
    m.append(("a2", "M2", "engine", 30, {"t": 0.1, "req_s": 0.1}))
    m.extend((cell, mod, "engine", 10, {"t": 0.5, "req_s": 0.5})
             for cell in ("a3a", "a3b") for mod in ("M0", "M1"))
    for mod in ("M0", "M1"):
        m.append(("a4", mod, "engine", 5, {"t": 0.5, "req_s": 0.5}))
        m.append(("a5", mod, "engine", 10, {"t": 0.5, "req_s": 0.5, "sleep_s": 0.01}))
        m.extend((cell, mod, "engine", 10, {"t": 0.5, "req_s": 0.5})
                 for cell in ("a6a", "a6b", "a6l"))
    return m


ARMS = [("M0", 0.0), ("M1", 0.0), ("M3", 1.0), ("M3", 3600.0), ("M2", 0.0)]


def run_b(out_rows: list[dict[str, Any]], runs: int, n: int, n_traced: int, local: bool,
          cap: float, log) -> None:
    orders = ([list(ARMS), list(reversed(ARMS)), list(ARMS)] * ((runs + 2) // 3))[:runs]
    for run, order in enumerate(orders, 1):
        for model, jump in order:
            arm = f"{model}{'' if model != 'M3' else '-' + str(int(jump)) + 's'}"
            rec = spawn("b", model, "engine", cap,
                        {"n": n, "mode": "record", "jump_s": jump, "arm": arm, "run": run,
                         "leg": "record"})
            rec["arm"], rec["run"], rec["leg"] = arm, run, "record"
            out_rows.append(rec)
            log(rec)
            sm = rec.get("start_ms")
            if sm is None:
                continue
            for leg, nn, traced in (("replay", n, False), ("replay-traced", n_traced, True)):
                row = spawn("b", model, "engine", cap,
                            {"n": nn, "mode": "replay", "start_ms": sm, "jump_s": jump,
                             "traced": traced, "arm": arm, "run": run, "leg": leg})
                row["arm"], row["run"], row["leg"] = arm, run, leg
                out_rows.append(row)
                log(row)
    # Known-positive: gc.disable() retains every cycle. Same N as the reference (M0, traced).
    for tag, off in (("gc-on-ref", False), ("gc-disabled", True)):
        row = spawn("b", "M0", "engine", cap,
                    {"n": 200_000, "mode": "replay", "start_ms": int(_O.time() * 1000) - 5000,
                     "traced": True, "gcoff": off, "arm": tag, "run": 0, "leg": "control"})
        row["arm"], row["run"], row["leg"] = tag, 0, "control"
        out_rows.append(row)
        log(row)
    if local:
        row = spawn("bloc", "M1", "local", cap, {"n": 200_000, "arm": "M1-local", "run": 1})
        row["arm"], row["run"], row["leg"] = "M1-local", 1, "local"
        out_rows.append(row)
        log(row)


def cd_matrix(rows: list[dict[str, Any]], log) -> None:
    def go(cell: str, model: str, host: str, cap: float, params: dict[str, Any], tag: str = ""):
        r = spawn(cell, model, host, cap, params)
        r["tag"] = tag or cell
        rows.append(r)
        log(r)
        return r

    c1 = go("c1", "M1", "engine", 10, {"mode": "record"})
    sm = c1.get("start_ms")
    if sm is not None:
        go("c2", "M1", "engine", 10, {"mode": "replay", "start_ms": sm})
    go("c2k", "M1", "engine", 10, {"mode": "replay", "start_ms": int(_O.time() * 1000)})
    go("c3", "M1", "local", 20, {})
    go("c4", "M1", "engine", 10, {})
    go("c5", "M1", "fresh", 20, {})
    go("d1e", "M1", "engine", 20, {"n": 10_000}, "d1-engine")
    go("d1l", "M1", "local", 20, {"n": 10_000}, "d1-local")
    go("d2", "M2", "engine", 20, {"n": 10_000})
    go("cov", "M0", "engine", 60, {})


def _within(v: float, lo: float, hi: float) -> bool:
    return lo <= v <= hi


def evaluate(rows: list[dict[str, Any]], b_runs: int = 3) -> dict[str, Any]:
    """The pre-registered go/no-go rule, applied to EngineClockHost rows (see the design doc).

    ``b_runs`` is the number of runs (b) registered per arm; a run missing from either M0 or M1
    makes (b) UNMEASURED, whatever the surviving rows say."""
    def find(cell: str, model: str, **kw: Any) -> dict[str, Any] | None:
        for r in rows:
            if r.get("cell") == cell and r.get("model") == model and all(
                    r.get(k) == v for k, v in kw.items()):
                return r
        return None

    unmeasured: list[str] = []
    failed: list[str] = []

    def ok(r: dict[str, Any] | None, name: str, done: bool = False) -> bool:
        """MEASURED; with ``done``, also finished (a capped or killed row has no metrics)."""
        if r is None or r.get("status") != "MEASURED":
            unmeasured.append(f"{name}: {'row missing' if r is None else (r.get('reason') or r.get('status'))}")
            return False
        if done and (not r.get("finished") or r.get("killed")):
            unmeasured.append(f"{name}: reached its cap, no metrics")
            return False
        return True

    # (a): M1 required rows, with M0 baselines and the a2 control.
    a2 = find("a2", "M2")
    ctrl_a = ok(a2, "a2") and a2["finished"] and a2["wall_s"] >= 2 * a2["params"]["req_s"]
    if a2 is not None and a2.get("status") == "MEASURED" and not ctrl_a:
        unmeasured.append("a2 control did not stretch: (a) UNMEASURED")
    a_detail: dict[str, Any] = {}
    for cell in ("a1", "a3a", "a3b", "a4", "a5", "a6l") if ctrl_a else ():
        r1, r0 = find(cell, "M1"), find(cell, "M0")
        if not (ok(r1, f"{cell}/M1") and ok(r0, f"{cell}/M0")):
            continue
        req = r1["params"]["req_s"]
        base_ok = r0["finished"] and _within(r0["wall_s"], 0.5 * req, 2 * req)
        reached_cap = (not r1["finished"]) or r1.get("killed", False)
        in_band = r1["finished"] and _within(r1["wall_s"], 0.5 * req, 2 * req)
        a_detail[cell] = {"M0_wall_s": r0["wall_s"], "M1_wall_s": r1["wall_s"],
                          "M1_reached_cap": reached_cap, "M1_in_band": in_band,
                          "M1_reads": r1.get("patched_reads")}
        if not base_ok:
            unmeasured.append(f"{cell}/M0 baseline outside [0.5x, 2x] of its wait: instrument?")
        elif not in_band:
            failed.append(f"(a) {cell}/M1: wall {r1['wall_s']} s against a {req} s wait"
                          f"{' (reached its cap)' if reached_cap else ''}")
    # (b)
    b_detail: dict[str, Any] = {}
    gk0, gk1 = find("b", "M0", arm="gc-on-ref"), find("b", "M0", arm="gc-disabled")
    ctrl_b = False
    if ok(gk0, "b/gc-on-ref", True) and ok(gk1, "b/gc-disabled", True):
        zero = all(v == 0 for v in gk1["collections"].values())
        high = gk1["tracemalloc_peak_bytes"] >= 2 * gk0["tracemalloc_peak_bytes"]
        ctrl_b = zero and high
        b_detail["control"] = {"collections_zero": zero, "peak_ge_2x_ref": high,
                               "ref_peak": gk0["tracemalloc_peak_bytes"],
                               "disabled_peak": gk1["tracemalloc_peak_bytes"]}
        if not ctrl_b:
            unmeasured.append("(b) control: gc.disable did not read 0 collections AND a peak "
                              ">= 2x the gc-on reference: (b) UNMEASURED")
    # Every one of the runs (b) registered must be present and MEASURED, for M0 and M1 alike, in
    # all three legs: a run dropped from both arms would still leave the arm counts equal, so the
    # expected (arm, run) set is walked rather than the surviving rows counted. A record leg with
    # no start_ms is also a missing run: its replay legs were never spawned.
    def b_runs_of(arm: str) -> list[dict[str, Any]] | None:
        """The arm's record, replay and replay-traced rows for runs 1..b_runs, or None."""
        sel: list[dict[str, Any]] = []
        good = True
        for run in range(1, b_runs + 1):
            for leg in ("record", "replay", "replay-traced"):
                name = f"b/{leg}/{arm}/run{run}"
                r = find("b", arm, leg=leg, arm=arm, run=run)
                if not ok(r, name, True):
                    good = False
                elif leg == "record" and r.get("start_ms") is None:
                    unmeasured.append(f"{name}: record row has no start_ms")
                    good = False
                elif leg != "record":
                    sel.append(r)
        return sel if good and sel else None

    m0, m1 = b_runs_of("M0"), b_runs_of("M1")
    if not ctrl_b:
        pass  # the control row failed: (b) is UNMEASURED, no band is computed
    elif m0 is None or m1 is None:
        unmeasured.append("(b): an M0/M1 record or replay row is missing, capped or not MEASURED: "
                          "(b) UNMEASURED")
    else:
        m0p = [r for r in m0 if r["leg"] == "replay"]
        m1p = [r for r in m1 if r["leg"] == "replay"]
        m0t = [r for r in m0 if r["leg"] == "replay-traced"]
        m1t = [r for r in m1 if r["leg"] == "replay-traced"]
        for gen in ("0", "1", "2"):
            lo = 0.9 * min(r["collections"][gen] for r in m0p)
            hi = 1.1 * max(r["collections"][gen] for r in m0p)
            vals = [r["collections"][gen] for r in m1p]
            b_detail[f"collections_gen{gen}"] = {"M0": [r["collections"][gen] for r in m0p],
                                                 "M1": vals, "band": [lo, hi]}
            if not all(_within(v, lo, hi) for v in vals):
                failed.append(f"(b) collections gen{gen}: M1 {vals} outside [{lo}, {hi}]")
        lo = 0.9 * min(r["tracemalloc_peak_bytes"] for r in m0t)
        hi = 1.1 * max(r["tracemalloc_peak_bytes"] for r in m0t)
        vals = [r["tracemalloc_peak_bytes"] for r in m1t]
        b_detail["tracemalloc_peak"] = {"M0": [r["tracemalloc_peak_bytes"] for r in m0t],
                                        "M1": vals, "band": [lo, hi]}
        if not all(_within(v, lo, hi) for v in vals):
            failed.append(f"(b) tracemalloc peak: M1 {vals} outside [{lo:.0f}, {hi:.0f}]")
    # (c) and (d)
    c1, c2, c2k = find("c1", "M1"), find("c2", "M1"), find("c2k", "M1")
    c_detail: dict[str, Any] = {}
    if ok(c1, "c1", True) and ok(c2, "c2", True) and ok(c2k, "c2k", True):
        if (c2k.get("would_wait_ms") or 0) < 100:
            unmeasured.append("c2k control read would_wait_ms < 100: (c) UNMEASURED")
        else:
            c1ok = (_within(c1["wall_s"], 0.45, 0.65) and c1["delta"] == 0.5
                    and c1["now_ms_final"] == c1["start_ms"] + 500)
            c2ok = (c2["wall_s"] < 0.05 and c2["would_wait_ms"] == 0 and c2["delta"] == 0.5
                    and c2["t0"] == c1["t0"] and c2["t1"] == c1["t1"])
            c_detail = {"c1_holds": c1ok, "c2_holds": c2ok, "c2k_would_wait_ms": c2k["would_wait_ms"]}
            if not c1ok:
                failed.append("(c) c1 did not hold")
            if not c2ok:
                failed.append("(c) c2 did not hold")
    d1, d2 = find("d1e", "M1"), find("d2", "M2")
    if ok(d1, "d1e", True) and ok(d2, "d2", True):
        if d2["distinct_values"] != d2["reads"]:
            unmeasured.append("d2 control did not read one distinct value per read: (d) UNMEASURED")
        elif d1["distinct_values"] != 1:
            failed.append(f"(d) d1: {d1['distinct_values']} distinct values, want 1")
        c_detail.update(d1_distinct=d1["distinct_values"], d2_distinct=d2["distinct_values"])
    verdict = "NO-GO" if failed else ("UNMEASURED" if unmeasured else "GO")
    return {"verdict": verdict, "failed": failed, "unmeasured": unmeasured,
            "a": a_detail, "b": b_detail, "c_d": c_detail}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--all", action="store_true")
    ap.add_argument("--cell")
    ap.add_argument("--model", default="M0")
    ap.add_argument("--host", default="engine")
    ap.add_argument("--cap", type=float, default=10.0)
    ap.add_argument("--params", default="{}")
    ap.add_argument("--out")
    ap.add_argument("--only", default="abcd", help="which blocks to run with --all")
    ap.add_argument("--runs", type=int, default=3, help="(b) runs per arm")
    ap.add_argument("--n", type=int, default=2_000_000, help="(b) iterations")
    ap.add_argument("--n-traced", type=int, default=2_000_000, help="(b) iterations, tracemalloc leg")
    ap.add_argument("--b-cap", type=float, default=120.0)
    args = ap.parse_args()
    if args.runs < 1:
        ap.error("--runs must be at least 1")
    if args.cell:
        run_cell(args.cell, args.model, args.host, args.cap, json.loads(args.params))
        return 0
    if not args.all:
        ap.error("pass --all or --cell")
    py = platform.python_version()
    out = args.out or os.path.join(os.environ.get("TMPDIR", "/tmp"), f"clock-patch-{py}.jsonl")
    rows: list[dict[str, Any]] = []
    fh = open(out, "w", encoding="utf-8")  # noqa: SIM115

    def log(r: dict[str, Any]) -> None:
        fh.write(json.dumps(r) + "\n")
        fh.flush()
        keys = ("cell", "arm", "leg", "model", "host", "status", "finished", "killed", "wall_s",
                "patched_reads", "selector_wakeups")
        sys.stdout.write(" ".join(f"{k}={r.get(k)}" for k in keys if k in r) + "\n")
        sys.stdout.flush()

    wall0 = _O.perf_counter()
    if "a" in args.only:
        for cell, model, host, cap, params in a_matrix():
            r = spawn(cell, model, host, cap, params)
            rows.append(r)
            log(r)
    if "b" in args.only:
        run_b(rows, args.runs, args.n, args.n_traced, True, args.b_cap, log)
    if "c" in args.only or "d" in args.only:
        cd_matrix(rows, log)
    v = evaluate(rows, args.runs if "b" in args.only else 3)
    v["python"] = py
    v["total_wall_s"] = round(_O.perf_counter() - wall0, 1)
    fh.write(json.dumps({"verdict": v}) + "\n")
    fh.close()
    sys.stdout.write("VERDICT " + json.dumps(v, indent=1) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
