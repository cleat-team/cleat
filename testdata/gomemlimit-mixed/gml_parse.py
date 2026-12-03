#!/usr/bin/env python3
"""Parsers and arithmetic for the cleat#4395 GOMEMLIMIT measurement. No database and no Docker.

    gml_parse.py --self-test            run the fixtures below (exit 0 pass, 1 finding, 2 could not read what it measures)
    gml_parse.py --table raw.jsonl [--load L]   print the summary tables the document quotes
    gml_parse.py --phases raw.jsonl     print the large-heap rows split at the signal (recording phase against resume)

Exit codes: 0 passed; 1 a finding (an assertion failed: go and look at the thing it names); 2 UNMEASURED (an input was absent or malformed: the
check is broken, the subject may be fine).
"""
import json
import math
import re
import sys

MIB = 1 << 20
GO_CHARGE_MIB = 24   # engine/resident.go:34
PY_CHARGE_MIB = 11   # engine/resident.go:41


class Unmeasured(Exception):
    pass


def parse_kv(text):
    """'key value' lines (/proc/1/status has 'Key:\\tvalue kB', cgroup files 'key value')."""
    out = {}
    for line in text.splitlines():
        m = re.match(r"^\s*([A-Za-z_][\w.]*):?\s+(-?\d+)", line)
        if m:
            out[m.group(1)] = int(m.group(2))
    return out


def parse_status(text):
    kv = parse_kv(text)
    for k in ("RssAnon", "RssFile", "Threads"):
        if k not in kv:
            raise Unmeasured("UNMEASURED: %s absent from /proc/1/status" % k)
    return {"rss_anon_kib": kv["RssAnon"], "rss_file_kib": kv["RssFile"], "threads": kv["Threads"], "vm_hwm_kib": kv.get("VmHWM")}


def parse_heap_trailer(text):
    """The `# Name = value` lines at the end of /debug/pprof/heap?debug=1 (runtime.MemStats). Stack is 'StackInuse / StackSys'."""
    out = {}
    for line in text.splitlines():
        m = re.match(r"^# ([A-Za-z]+) = (\d+)(?: / (\d+))?\s*$", line)
        if not m:
            continue
        if m.group(1) == "Stack":
            if m.group(3) is None:
                raise Unmeasured("UNMEASURED: '# Stack' line has no 'inuse / sys' pair: %r" % line)
            out["StackInuse"], out["StackSys"] = int(m.group(2)), int(m.group(3))
        else:
            out[m.group(1)] = int(m.group(2))
    for k in ("HeapSys", "HeapInuse", "HeapReleased", "StackSys", "Sys", "NumGC"):
        if k not in out:
            raise Unmeasured("UNMEASURED: %s absent from the pprof heap trailer" % k)
    return out


def split(rss_anon_kib, heap):
    """The Go share as a per-process RANGE. go_inuse = HeapInuse + StackSys; go_held = Sys - HeapReleased.
    nongo_low = RssAnon - go_held (the most Go can own), nongo_high = RssAnon - go_inuse (the least Go can own)."""
    go_inuse = heap["HeapInuse"] + heap["StackSys"]
    go_held = heap["Sys"] - heap["HeapReleased"]
    rss = rss_anon_kib * 1024
    low, high = rss - go_held, rss - go_inuse
    clamped = low < 0 or high < 0
    return {"go_inuse_mib": go_inuse / MIB, "go_held_mib": go_held / MIB, "nongo_low_mib": max(low, 0) / MIB,
            "nongo_high_mib": max(high, 0) / MIB, "clamped": clamped}


def parse_metrics(text):
    """Prometheus text: {'name' or 'name{labels}': value}. A missing name is absent, never 0."""
    out = {}
    for line in text.splitlines():
        if not line or line.startswith("#"):
            continue
        m = re.match(r"^([A-Za-z_:][\w:]*(?:\{[^}]*\})?)\s+(\S+)", line)
        if m:
            try:
                out[m.group(1)] = float(m.group(2))
            except ValueError:
                pass
    return out


def metric_sum(metrics, name):
    """Sum of a family over its labels; None when the family is absent."""
    vals = [v for k, v in metrics.items() if k == name or k.startswith(name + "{")]
    return sum(vals) if vals else None


def solve_held(held, charged_mib):
    """g + p = held and 24g + 11p = charged  =>  p = (24*held - charged)/13. Integers or 'unsolved'."""
    if held is None or charged_mib is None:
        return {"held_go": "unsolved", "held_py": "unsolved"}
    p = (GO_CHARGE_MIB * held - charged_mib) / (GO_CHARGE_MIB - PY_CHARGE_MIB)
    g = held - p
    if abs(p - round(p)) > 0.01 or abs(g - round(g)) > 0.01 or p < -0.01 or g < -0.01:
        return {"held_go": "unsolved", "held_py": "unsolved", "held_inputs": [held, charged_mib]}
    return {"held_go": int(round(g)), "held_py": int(round(p))}


GC_RE = re.compile(r"gc (\d+) @([\d.]+)s (\d+)%: [\d.+]+ ms clock, ([\d.+/]+) ms cpu")


def parse_gctrace(lines):
    """Each line -> {n, t_s, pct, a, b, c, d, e (ms cpu), P}. A cpu field that is not a+b/c/d+e is UNMEASURED and names the line."""
    out = []
    for line in lines:
        m = GC_RE.search(line)
        if not m:
            continue
        parts = re.split(r"[+/]", m.group(4))
        if len(parts) != 5:
            raise Unmeasured("UNMEASURED: gctrace cpu field has %d parts, expected 5 (a+b/c/d+e): %r" % (len(parts), line.strip()))
        a, b, c, d, e = (float(x) for x in parts)
        pm = re.search(r"(\d+) P\b", line)
        out.append({"n": int(m.group(1)), "t_s": float(m.group(2)), "pct": int(m.group(3)), "a": a, "b": b, "c": c, "d": d, "e": e,
                    "P": int(pm.group(1)) if pm else None})
    return out


def gc_window(events, t0_s, t1_s, procs):
    """Cycles and the share of (window x procs) spent in GC. gc_cpu_share leaves out d (idle-mark time, which uses otherwise idle Ps);
    gc_cpu_share_with_idle adds it. The document uses the first."""
    sel = [x for x in events if t0_s < x["t_s"] <= t1_s]
    span_ms = (t1_s - t0_s) * 1000.0
    if span_ms <= 0 or not procs:
        raise Unmeasured("UNMEASURED: empty GC window or unknown GOMAXPROCS")
    base = sum(x["a"] + x["b"] + x["c"] + x["e"] for x in sel)
    idle = sum(x["d"] for x in sel)
    return {"gc_cycles_window": len(sel), "gc_cpu_share": base / (span_ms * procs), "gc_cpu_share_with_idle": (base + idle) / (span_ms * procs)}


def burst_core(completed_epoch_s):
    """max - min of the completion instants of the short runs (database clock): the burst without the compile in front of it."""
    if len(completed_epoch_s) < 2:
        raise Unmeasured("UNMEASURED: fewer than two completion instants")
    return max(completed_epoch_s) - min(completed_epoch_s)


def driver_bound(issue_s, core_s):
    return core_s > 0 and issue_s >= 0.8 * core_s


def margin_mib(child_max_rss_kib, artifact_bytes):
    """M = the compile scratch = child peak - the artifact (which the cache bound already charges), rounded UP to 64 MiB."""
    scratch = child_max_rss_kib / 1024.0 - artifact_bytes / MIB
    return int(math.ceil(max(scratch, 0) / 64.0) * 64)


def margin_full_mib(child_max_rss_kib):
    return int(math.ceil(child_max_rss_kib / 1024.0 / 64.0) * 64)


def formula_mib(container_mib, cache_mib, resident_budget_mib, m_mib):
    return container_mib - (cache_mib + resident_budget_mib + m_mib)


def parse_compile_line(text):
    out = {}
    for k in ("compile_ms", "artifact_bytes", "child_max_rss_kib"):
        m = re.search(r"\b%s\"?[=:]\s*(\d+)" % k, text)
        if m:
            out[k] = int(m.group(1))
    return out


# --------------------------------------------------------------------------- self-test

TRAILER = """heap profile: 1: 100 [1: 100] @ heap/1048576
# runtime.MemStats
# Alloc = 30000000
# HeapSys = 60000000
# HeapIdle = 20000000
# HeapInuse = 40000000
# HeapReleased = 10000000
# NumGC = 12
# Stack = 1000000 / 2000000
# Sys = 80000000
"""
STATUS = "Name:\tcleat-worker\nVmHWM:\t  500000 kB\nRssAnon:\t  200000 kB\nRssFile:\t   30000 kB\nThreads:\t  17\n"
METRICS = """# HELP x y
cleat_resident_runs 22
cleat_resident_memory_charged_bytes 4.17333e+08
cleat_resident_refusals_total{reason="pressure"} 3
cleat_resident_refusals_total{reason="count"} 1
"""
GC3 = ["gc 1 @0.5s 1%: 0.01+1.0+0.02 ms clock, 0.1+0.2/0.4/0.8+0.02 ms cpu, 4->4->2 MB, 5 MB goal, 0 MB stacks, 0 MB globals, 10 P",
       "gc 2 @1.5s 1%: 0.01+1.0+0.02 ms clock, 0.1+0.2/0.4/0.8+0.02 ms cpu, 4->4->2 MB, 5 MB goal, 0 MB stacks, 0 MB globals, 10 P",
       "gc 3 @2.5s 1%: 0.01+1.0+0.02 ms clock, 0.1+0.2/0.4/0.8+0.02 ms cpu, 4->4->2 MB, 5 MB goal, 0 MB stacks, 0 MB globals, 10 P"]


def _eq(name, got, want, fails):
    if got != want:
        fails.append("%s: got %r, want %r" % (name, got, want))


def self_test():
    fails = []
    st = parse_status(STATUS)
    _eq("RssAnon", st["rss_anon_kib"], 200000, fails)
    h = parse_heap_trailer(TRAILER)
    _eq("StackSys is the SECOND number of 'Stack = a / b'", h["StackSys"], 2000000, fails)
    s = split(st["rss_anon_kib"], h)
    # go_inuse = 40,000,000 + 2,000,000 = 42,000,000 B; go_held = 80,000,000 - 10,000,000 = 70,000,000 B; rss = 204,800,000 B
    _eq("split go_inuse_mib", round(s["go_inuse_mib"], 3), round(42000000 / MIB, 3), fails)
    _eq("split go_held_mib", round(s["go_held_mib"], 3), round(70000000 / MIB, 3), fails)
    _eq("split nongo_low_mib", round(s["nongo_low_mib"], 3), round((204800000 - 70000000) / MIB, 3), fails)
    _eq("split nongo_high_mib", round(s["nongo_high_mib"], 3), round((204800000 - 42000000) / MIB, 3), fails)
    _eq("split clamped", s["clamped"], False, fails)
    m = parse_metrics(METRICS)
    _eq("refusals family sum", metric_sum(m, "cleat_resident_refusals_total"), 4.0, fails)
    _eq("absent family is None, not 0", metric_sum(m, "cleat_nope"), None, fails)
    # 12 Go + 10 Python: 22 held, 12*24 + 10*11 = 398 MiB charged
    _eq("held solve", solve_held(22, 398), {"held_go": 12, "held_py": 10}, fails)
    _eq("held solve unsolved text", solve_held(22, 399.5).get("held_go"), "unsolved", fails)
    ev = parse_gctrace(GC3)
    w = gc_window(ev, 0.0, 2.0, 10)  # selects @0.5 and @1.5
    _eq("gc cycles in window", w["gc_cycles_window"], 2, fails)
    # per line: a+b+c+e = 0.1+0.2+0.4+0.02 = 0.72 ms; two lines = 1.44 ms over 2000 ms x 10 P
    _eq("gc_cpu_share (no d)", round(w["gc_cpu_share"], 9), round(1.44 / 20000, 9), fails)
    _eq("gc_cpu_share_with_idle", round(w["gc_cpu_share_with_idle"], 9), round((1.44 + 1.6) / 20000, 9), fails)
    _eq("burst_core_s", burst_core([100.0, 101.5, 104.25]), 4.25, fails)
    _eq("driver_bound", (driver_bound(3.5, 4.25), driver_bound(1.0, 4.25)), (True, False), fails)
    # child peak 570,916 KiB = 557.5 MiB; artifact 100 MiB -> scratch 457.5 -> 512; full -> 576
    _eq("margin M", margin_mib(570916, 100 * MIB), 512, fails)
    _eq("margin full", margin_full_mib(570916), 576, fails)
    _eq("formula F", round(formula_mib(2048, 1024, 409.6, 512), 6), 102.4, fails)
    cl = parse_compile_line('msg="component compiled in a child process" child_pid=9 compile_ms=1012 artifact_bytes=52428800 child_max_rss_kib=570916')
    _eq("compile line", cl, {"compile_ms": 1012, "artifact_bytes": 52428800, "child_max_rss_kib": 570916}, fails)
    cj = parse_compile_line('{"msg":"component compiled in a child process","compile_ms":1012,"artifact_bytes":52428800,"child_max_rss_kib":570916}')
    _eq("compile line (JSON log)", cj, cl, fails)
    # phase_values: final > pre (the resume set the peak), final == pre (the resume is only bounded), killed row with no pre-signal reading
    PRE = {"cg_peak": 1000 * MIB, "go_inuse_mib": 11.0, "rss_anon_kib": 180 * 1024, "nongo_low_mib": 160.0, "nongo_high_mib": 169.0, "ws_ratio": 0.09}
    up = phase_values({"row": "a", "status": "ok", "cg_peak_mib": 1700.0, "max_ws_ratio_all": 0.7}, PRE, {"max_ws_ratio": 0.5})
    _eq("phase: final > pre -> resume high-water is the final", (up[2], up[3], up[4], up[6]), (1000.0, 1700.0, "1700.0", 180.0), fails)
    eq = phase_values({"row": "b", "status": "ok", "cg_peak_mib": 1000.0, "max_ws_ratio_all": 0.4}, PRE, None)
    _eq("phase: final == pre -> bounded, never 0 added", eq[4], "<= 1000.0", fails)
    kd = phase_values({"row": "c", "status": "killed", "cg_peak_mib": 1419.0}, None, None)
    _eq("phase: killed row has no resume figure and no pre-signal fields", (kd[2], kd[4], kd[5], kd[6]), (None, None, None, None), fails)
    # wrong input must be UNMEASURED (exit 2), each named
    for label, fn, want in [
        ("trailer without HeapReleased", lambda: parse_heap_trailer(TRAILER.replace("# HeapReleased = 10000000\n", "")), "HeapReleased absent"),
        ("Stack without a pair", lambda: parse_heap_trailer(TRAILER.replace("1000000 / 2000000", "1000000")), "no 'inuse / sys' pair"),
        ("gctrace with four cpu parts", lambda: parse_gctrace([GC3[0].replace("0.1+0.2/0.4/0.8+0.02", "0.1+0.2/0.4/0.8")]), "4 parts"),
        ("status without RssAnon", lambda: parse_status("Threads:\t3\nRssFile:\t1 kB\n"), "RssAnon absent"),
    ]:
        try:
            fn()
            fails.append("%s: did not raise UNMEASURED" % label)
        except Unmeasured as e:
            if want not in str(e):
                fails.append("%s: raised %r, want text %r" % (label, str(e), want))
    if fails:
        print("FAIL (finding):")
        for f in fails:
            print("  " + f)
        return 1
    print("gml_parse self-test: ok")
    return 0


# --------------------------------------------------------------------------- tables

def _fmt(v, nd=1):
    if v is None:
        return "-"
    if isinstance(v, float):
        return ("%." + str(nd) + "f") % v
    return str(v)


COLS = {
    "kp-empty": ["limit_label", "status", "rss_anon_mib", "cg_anon_mib", "cg_current_mib", "cg_sum_anon_file_kernel_sock_mib", "cg_agrees"],
    "kp-compile": ["row", "status", "baseline_rss_anon_mib", "max_rss_anon_mib", "peak_delta_rss_anon_mib", "max_go_inuse_mib", "rss_anon_loaded_mib",
                   "go_inuse_loaded_mib", "go_held_loaded_mib", "nongo_low_loaded_mib", "nongo_high_loaded_mib", "max_other_anon_mib", "child_max_rss_kib",
                   "artifact_bytes", "compile_ms", "compile_window_s", "cg_peak_mib"],
    "mixed": ["row", "rep", "status", "rss_anon_loaded_mib_min", "rss_anon_loaded_mib", "go_inuse_loaded_mib_min", "go_inuse_loaded_mib", "go_held_loaded_mib",
              "nongo_low_loaded_mib", "nongo_high_loaded_mib", "max_go_inuse_mib", "max_rss_anon_mib", "max_other_anon_mib", "cg_current_loaded_mib",
              "cg_peak_mib", "max_ws_ratio_all", "soft_crossed", "oom_kill", "gc_cycles_during", "gc_cpu_share_during", "gc_cpu_share_with_idle_during",
              "gc_cycles_idle_min", "gctrace_pct_cumulative", "worker_cpu_s", "burst_s", "burst_core_s", "driver_bound", "held_go_max", "held_py_max",
              "runs_completed", "runs_failed", "child_max_rss_kib", "compiles_seen", "threads_max"],
    "bigheap": ["row", "rep", "status", "max_go_inuse_mib", "max_go_held_mib", "max_rss_anon_mib", "max_other_anon_mib",
                "cg_peak_mib", "max_ws_ratio_all", "soft_crossed", "pressure_seen", "oom_kill", "gc_cycles_during", "gc_cpu_share_during", "resume_s",
                "resume_core_s", "worker_cpu_s", "runs_completed", "reason"],
    "softcross": ["row", "status", "runs_started", "runs_held", "stop_reason", "max_ws_ratio_all", "share_ws_ge_080", "max_pressure", "min_conc_limit",
                  "refusals_pressure_delta", "soft_crossed", "hard_crossed", "log_floor", "log_hard", "burst_done", "burst_core_s", "cg_peak_mib", "window_ok",
                  "oom_kill", "gc_cycles_during", "reason"],
}


def _read_rows(path):
    try:
        with open(path) as f:
            return [json.loads(line) for line in f if line.strip()]
    except (OSError, ValueError) as e:
        raise Unmeasured("UNMEASURED: cannot read %s as JSON lines: %s (a failure of the check, not a finding about the rows)" % (path, e))


def table(path, load=None):
    rows = _read_rows(path)
    loads = [load] if load else list(COLS)
    if load and load not in COLS:
        raise Unmeasured("UNMEASURED: unknown --load %r (known: %s)" % (load, ", ".join(COLS)))
    printed = 0
    for ld in loads:
        summ = [r for r in rows if r.get("phase") == "summary" and r.get("load") == ld]
        if not summ:
            continue
        printed += 1
        cols = COLS[ld]
        print("\n### %s\n" % ld)
        print("| " + " | ".join(cols) + " |")
        print("|" + "---|" * len(cols))
        for r in summ:
            print("| " + " | ".join(_fmt(r.get(c), 2 if isinstance(r.get(c), float) and abs(r.get(c)) < 1 else 1) for c in cols) + " |")
    if not printed:
        raise Unmeasured("UNMEASURED: no summary rows selected from %s for load %s" % (path, load or "(any)"))
    return 0


def phase_values(s, pre, dur):
    """One `bigheap` row split at the signal. `memory.peak` is a high-water mark, so final = max(recording, resume): the RESUME's own high-water is
    the final value only when final > the pre-signal peak (the resume set it); when final == pre the resume's high-water is only bounded above by it
    (`<= N`). The difference final - pre is NOT what the resume used (a lower recording peak inflates it), so it is not computed."""
    pp = pre["cg_peak"] / MIB if pre and pre.get("cg_peak") is not None else None
    fp = s.get("cg_peak_mib")
    if pp is None or fp is None:
        rhw = None
    elif fp > pp + 0.05:
        rhw = "%.1f" % fp
    else:
        rhw = "<= %.1f" % pp
    rss = pre["rss_anon_kib"] / 1024.0 if pre and pre.get("rss_anon_kib") is not None else None
    return [s["row"], s.get("status"), pp, fp, rhw, pre.get("go_inuse_mib") if pre else None, rss,
            pre.get("nongo_low_mib") if pre else None, pre.get("nongo_high_mib") if pre else None,
            pre.get("ws_ratio") if pre else None, dur.get("max_ws_ratio") if dur else None, s.get("max_ws_ratio_all")]


PHASE_COLS = ["row", "status", "recording_peak_mib", "final_peak_mib", "resume_high_water_mib", "pre_go_inuse_mib", "pre_rss_anon_mib",
              "pre_nongo_low_mib", "pre_nongo_high_mib", "pre_ws_ratio", "resume_max_ws_ratio", "max_ws_ratio_all"]


def phases(path):
    """Per `bigheap` row: the recording phase's memory.peak (the reading taken once all ten runs are suspended, BEFORE the signal), the row's final
    memory.peak, the resume's own high-water where it is known, and the split of the worker process at the pre-signal reading."""
    rows = [r for r in _read_rows(path) if r.get("load") == "bigheap"]
    summ = [r for r in rows if r.get("phase") == "summary"]
    if not summ:
        raise Unmeasured("UNMEASURED: no bigheap summary rows in %s" % path)
    print("| " + " | ".join(PHASE_COLS) + " |")
    print("|" + "---|" * len(PHASE_COLS))
    for s in summ:
        pre = [r for r in rows if r["row"] == s["row"] and r.get("phase") == "loaded-pre-signal"]
        dur = [r for r in rows if r["row"] == s["row"] and r.get("phase") == "during"]
        v = phase_values(s, pre[0] if pre else None, dur[0] if dur else None)
        print("| " + " | ".join(x if isinstance(x, str) else _fmt(x, 2 if isinstance(x, float) and abs(x) < 1 else 1) for x in v) + " |")
    return 0


def main(argv):
    try:
        if "--self-test" in argv:
            return self_test()
        if "--table" in argv:
            return table(argv[argv.index("--table") + 1], argv[argv.index("--load") + 1] if "--load" in argv else None)
        if "--phases" in argv:
            return phases(argv[argv.index("--phases") + 1])
    except (Unmeasured, IndexError) as e:
        print(str(e) if isinstance(e, Unmeasured) else "UNMEASURED: missing argument")
        return 2
    print(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
