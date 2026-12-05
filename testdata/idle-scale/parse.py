#!/usr/bin/env python3
"""Pure logic, self-test and table rendering for the cleat#4554 idle-long-lived-runs measurement.

    parse.py --self-test                  the arithmetic and every precondition, no container (exit 0 pass, 1 finding, 2 could not read)
    parse.py --table raw.jsonl            render the report's tables from the committed rows

No database and no Docker: row.py imports this module for `percentile`, `summarise_trickle`,
`idle_precondition` and `ceiling_ms`, which is why those four are importable and pure.

Exit codes (CLAUDE.md, "give I could not look its own exit status"): 0 passed; 1 a finding (an
assertion failed: go and look at the thing it names); 2 UNMEASURED (an input was absent or malformed:
the check is broken, the subject may be fine).
"""
import json
import math
import sys


class Unmeasured(Exception):
    """The check could not establish what it measures: UNMEASURED, never a pass and never a finding."""


def percentile(samples, p):
    """Nearest rank, one definition and no other: idx = ceil(p*n) - 1, 0-based into the sorted samples.

    p99 of 1..100 is 99 (index 98); p50 of 1..100 is 50 (index 49); p99 of 200 samples is the 3rd
    worst (index 197); p99 of 101 samples is the 2nd worst (index 99); p99 of 31 samples is index 30,
    the maximum; p99 of one sample is that sample. An empty sample set is UNMEASURED, never 0.
    """
    if not samples:
        raise Unmeasured("UNMEASURED: a percentile over an empty sample set is not defined")
    s = sorted(samples)
    n = len(s)
    idx = int(math.ceil(p * n)) - 1
    if idx < 0:
        idx = 0
    if idx >= n:
        idx = n - 1
    return s[idx]


def summarise_trickle(issued, rows, settle_bound_ms):
    """The settled denominator, the pending (censored) tail, and the remainders.

    `rows` are dicts with `status` ('pending' | 'resolved' | 'rejected') and `secs` (the database's
    resolved_at - created_at, in seconds, or None). Percentiles are over the RESOLVED subset only:
    a promise still pending at the settle bound is not a settled sample, it is a censored tail --
    reporting the settled p99 without it silently shortens the distribution. So a pending count
    returns `censored_ms = settle_bound_ms`, the lower bound the settled p99 cannot go below.
    """
    resolved = [r["secs"] for r in rows if r.get("status") == "resolved" and r.get("secs") is not None]
    pending = sum(1 for r in rows if r.get("status") == "pending")
    rejected = sum(1 for r in rows if r.get("status") == "rejected")
    settled = len(resolved)
    out = {"issued": issued, "settled": settled, "pending": pending, "rejected": rejected,
           "unaccounted": issued - settled - pending - rejected,
           "samples": settled, "p50_ms": None, "p99_ms": None, "max_ms": None,
           "censored_ms": None}
    if settled == 0:
        raise Unmeasured("UNMEASURED: 0 of %d updates settled; there is no latency to report" % issued)
    ms = [x * 1000.0 for x in resolved]
    out["p50_ms"] = percentile(ms, 0.50)
    out["p99_ms"] = percentile(ms, 0.99)
    out["max_ms"] = max(ms)
    if pending:
        out["censored_ms"] = settle_bound_ms
    return out


def idle_precondition(snapshot, n):
    """ok only when every one of the N runs is suspended in the long wait, none is held, none is queued.

    A zero the check could not read is not a zero: resident_runs_readable false is UNMEASURED, not 0,
    and is reported separately from resident_runs == 1 (a held run, which is a real one).
    """
    settled = snapshot.get("settled")
    not_ready = snapshot.get("not_ready")
    readable = snapshot.get("resident_runs_readable")
    resident = snapshot.get("resident_runs")
    if not readable:
        return {"ok": False, "unmeasured": True,
                "reason": "the residency gauge could not be read: an unreadable gauge is UNMEASURED, not zero"}
    if settled != n or not_ready != 0:
        return {"ok": False, "unmeasured": False,
                "reason": "%s of %s settled in the long wait, %s not ready" % (settled, n, not_ready)}
    if resident != 0:
        return {"ok": False, "unmeasured": False,
                "reason": "%s run(s) held on the worker, not suspended in the store" % resident}
    return {"ok": True, "unmeasured": False, "reason": None}


def ceiling_ms(p99_ms):
    """(raw_p99, multiplier, bar): bar = ceil(2 x raw_p99 / 50) x 50, rounded UP to a multiple of 50 ms.

    At p99 = 11 ms that is 11.0 x 2 = 22.0 -> 50 ms, a 4.5x bar. The multiplier is the policy; the
    rounding is the bar. Naming only "2 x p99" as the margin is false once the rounding is applied.
    """
    raw = float(p99_ms)
    mult = 2
    bar = int(math.ceil(2 * raw / 50.0) * 50)
    return raw, mult, bar


def wake_check(row):
    """A WAKE row is usable only with >= 100 samples and a proven wasmtime backend; it recomputes p99
    from the row's own samples so the Go and Python derivations must agree."""
    problems = []
    if row.get("backend") != "wasmtime":
        problems.append("backend is %r, not wasmtime" % row.get("backend"))
    samples = row.get("samples_ms") or []
    if len(samples) < 100:
        problems.append("%d samples: a p99 over fewer than 100 is noise" % len(samples))
    if len(samples) != row.get("samples"):
        problems.append("samples=%r but %d timings are present" % (row.get("samples"), len(samples)))
    if problems:
        return problems
    for k, p in (("p50_ms", 0.50), ("p99_ms", 0.99), ("max_ms", None)):
        want = max(samples) if p is None else percentile(samples, p)
        if abs(want - row[k]) > 1e-6:
            problems.append("recomputed %s %.6f != row %s %.6f" % (k, want, k, row[k]))
    return problems


# --------------------------------------------------------------------------- self-test

def _case(name, fn, fails):
    """Run one fixture. The message names the case and the wrong answer it would otherwise produce."""
    try:
        fn()
    except AssertionError as e:
        fails.append("%s: %s" % (name, e))
    except Unmeasured as e:
        fails.append("%s: raised UNMEASURED unexpectedly (%s)" % (name, e))


def self_test():
    fails = []

    def p99_is_99():
        assert percentile(list(range(1, 101)), 0.99) == 99, \
            "p99 of 1..100 must be 99, got %r (the adjacent int(p*n) definition returns 100, the maximum)" % percentile(list(range(1, 101)), 0.99)
        assert percentile(list(range(1, 101)), 0.50) == 50, "p50 of 1..100 must be 50"
        assert percentile([7.5], 0.99) == 7.5, "p99 of one sample is that sample"

    def wake_samples_are_the_denominator():
        s = list(range(1, 102))
        assert percentile(s, 0.99) == 100, \
            "p99 of 101 must be index 99, the 2nd worst (100); got %r -- %r would be the maximum" % (percentile(s, 0.99), percentile(s, 0.99))
        s31 = list(range(1, 32))
        assert percentile(s31, 0.99) == 31, "p99 of 31 is index 30, the maximum; a 31-sample row labelled p99 publishes the slowest replay"
        row = {"backend": "wasmtime", "samples": 31, "samples_ms": [float(x) for x in s31], "p50_ms": 16.0, "p99_ms": 31.0, "max_ms": 31.0}
        assert wake_check(row), "a 31-sample WAKE row must be refused: a p99 printed without >= 100 samples is noise"

    def settled_denominator():
        out = summarise_trickle(3, [{"status": "resolved", "secs": 0.01}, {"status": "resolved", "secs": 0.02},
                                    {"status": "pending", "secs": None}], 30000)
        assert (out["settled"], out["pending"], out["samples"]) == (2, 1, 2), "3 issued, 2 settled -> settled and pending both reported"

    def pending_is_not_settled():
        out = summarise_trickle(10, [{"status": "resolved", "secs": 0.001 * i} for i in range(1, 9)]
                                + [{"status": "pending", "secs": None}], 30000)
        assert out["settled"] == 8 and out["pending"] == 1, "a pending promise must be excluded from the percentiles and counted as pending"
        assert out["max_ms"] == 8.0, "the max must come from the settled subset only"

    def dropped_sample_is_carried():
        out = summarise_trickle(10, [{"status": "resolved", "secs": 0.001 * i} for i in range(1, 9)]
                                + [{"status": "pending", "secs": None}], 30000)
        assert out["unaccounted"] == 1, "10 issued, 8 settled, 1 pending -> unaccounted must be 1, reported as a finding"

    def nothing_settled_is_unmeasured():
        try:
            summarise_trickle(5, [{"status": "pending", "secs": None}] * 5, 30000)
        except Unmeasured:
            return
        raise AssertionError("settled = 0 must be UNMEASURED with a reason, never p99 = 0")

    def censored_tail_is_reported():
        out = summarise_trickle(200, [{"status": "resolved", "secs": 0.011}] * 160 + [{"status": "pending", "secs": None}] * 40, 30000)
        assert out["censored_ms"] == 30000, \
            "40 of 200 pending at the bound must publish p99 >= 30000 ms beside the settled p99, not silently shorten it"

    def unsettled_burst_unmeasured():
        p = idle_precondition({"settled": 999, "not_ready": 0, "resident_runs": 0, "resident_runs_readable": True}, 1000)
        assert not p["ok"] and "999 of 1000" in p["reason"], "999 of 1000 must be refused, naming the counts; got %r" % p

    def held_run_refused():
        p = idle_precondition({"settled": 1000, "not_ready": 0, "resident_runs": 1, "resident_runs_readable": True}, 1000)
        assert not p["ok"], "resident_runs = 1 must be refused: a held run is not the suspended case"

    def unreadable_gauge_unmeasured():
        p = idle_precondition({"settled": 1000, "not_ready": 0, "resident_runs": 0, "resident_runs_readable": False}, 1000)
        assert not p["ok"] and p["unmeasured"], "an unreadable gauge must be UNMEASURED, not zero"
        assert "could not be read" in p["reason"], "the reason must say the gauge was not read"

    def unmeasured_row_never_a_pass():
        text = render([{"phase": "row", "row": "go-n1000", "lang": "go", "n": 1000, "status": "unmeasured",
                        "reason": "disk gate", "trickle": {"settled": 0, "issued": 0}}])
        assert "UNMEASURED" in text and "disk gate" in text, "an unmeasured row must print as UNMEASURED with its reason"

    def ceiling_carries_multiplier_and_rounding():
        raw, mult, bar = ceiling_ms(11.0)
        assert (raw, mult, bar) == (11.0, 2, 50), "ceiling_ms(11.0) must be (11.0, 2, 50); got %r" % ((raw, mult, bar),)
        raw, mult, bar = ceiling_ms(400.0)
        assert bar == 800, "ceiling_ms(400.0) must round 800 up to 800 (already a multiple of 50)"

    def table_refuses_a_bad_wake_row():
        # --table must REFUSE an unusable WAKE row, not print it: this is the path a reader actually runs.
        s31 = [float(x) for x in range(1, 32)]
        try:
            render([{"phase": "wake", "lang": "go", "backend": "wasmtime", "samples": 31,
                     "samples_ms": s31, "p50_ms": 16.0, "p99_ms": 31.0, "max_ms": 31.0}])
        except Unmeasured as e:
            assert "samples" in str(e) and "100" in str(e), \
                "the refusal must name the sample count it needs; got %r" % (str(e),)
            return
        raise AssertionError("--table rendered a 31-sample WAKE row; a p99 over fewer than 100 samples is noise")

    for name, fn in [
        ("p99 of 1..100 is 99", p99_is_99),
        ("the wake row's sample count is its denominator", wake_samples_are_the_denominator),
        ("the settled denominator", settled_denominator),
        ("a pending promise is not a settled sample", pending_is_not_settled),
        ("a dropped sample is carried", dropped_sample_is_carried),
        ("nothing settled is UNMEASURED", nothing_settled_is_unmeasured),
        ("a pending tail is censored, not dropped", censored_tail_is_reported),
        ("a burst that did not settle is UNMEASURED", unsettled_burst_unmeasured),
        ("a held run is not the suspended case", held_run_refused),
        ("an unreadable gauge is UNMEASURED", unreadable_gauge_unmeasured),
        ("an unmeasured row is never a pass", unmeasured_row_never_a_pass),
        ("the ceiling carries its multiplier and its rounding", ceiling_carries_multiplier_and_rounding),
        ("the table refuses a bad WAKE row", table_refuses_a_bad_wake_row),
    ]:
        _case(name, fn, fails)
    if fails:
        print("FAIL (finding):")
        for f in fails:
            print("  " + f)
        return 1
    print("idle-scale parse self-test: ok (%d cases)" % 13)
    return 0


# --------------------------------------------------------------------------- tables

def _fmt(v, nd=1):
    if v is None:
        return "-"
    if isinstance(v, float):
        return ("%." + str(nd) + "f") % v
    return str(v)


ROW_COLS = ["row", "lang", "n", "status", "settled/issued", "p50_ms", "p99_ms", "max_ms", "censored",
            "idle_cpu_s", "idle_cpu_pct", "baseline_pct", "peak_rss_mib", "samples", "reason"]


def row_values(r):
    t = r.get("trickle") or {}
    idle = r.get("idle") or {}
    settled, issued = t.get("settled"), t.get("issued")
    censored = "-"
    if t.get("censored_ms") is not None:
        censored = "p99 >= %d ms (%s pending)" % (t["censored_ms"], t.get("pending"))
    denom = "%s/%s" % (settled if settled is not None else "-", issued if issued is not None else "-")
    return [r.get("row"), r.get("lang"), r.get("n"), r.get("status"), denom,
            _fmt(t.get("p50_ms")), _fmt(t.get("p99_ms")), _fmt(t.get("max_ms")), censored,
            _fmt(idle.get("cpu_s")), _fmt(idle.get("cpu_pct")), _fmt(idle.get("cpu_pct_baseline")),
            _fmt(idle.get("peak_rss_mib")), _fmt(t.get("samples")), r.get("reason") or "-"]


WAKE_COLS = ["lang", "entry", "samples", "p50_ms", "p99_ms", "max_ms", "min_ms", "backend", "wasm_bytes"]


def render(rows):
    """Render the report's tables. An unmeasured row prints as UNMEASURED, with its reason."""
    out = []
    tbl = [r for r in rows if r.get("phase") == "row"]
    if tbl:
        out.append("| " + " | ".join(ROW_COLS) + " |")
        out.append("|" + "---|" * len(ROW_COLS))
        for r in tbl:
            vals = row_values(r)
            if r.get("status") != "ok" and vals[3] != "UNMEASURED":
                vals[3] = "UNMEASURED" if r.get("status") == "unmeasured" else "FAILED"
            out.append("| " + " | ".join(str(v) for v in vals) + " |")
    wake = [r for r in rows if r.get("phase") == "wake"]
    if wake:
        # A WAKE row is REFUSED, not printed, when wake_check finds it unusable: fewer than 100 samples,
        # a backend other than wasmtime, or percentiles that do not re-derive from its own timings. Without
        # this call the check ran only under --self-test and --table would publish a bad row as if fine.
        problems = ["%s: %s" % (r.get("lang") or "?", ", ".join(p)) for r in wake if (p := wake_check(r))]
        if problems:
            raise Unmeasured("UNMEASURED: a WAKE row cannot be published: " + "; ".join(problems))
        out.append("")
        out.append("| " + " | ".join(WAKE_COLS) + " |")
        out.append("|" + "---|" * len(WAKE_COLS))
        for r in wake:
            out.append("| " + " | ".join(_fmt(r.get(c), 3 if isinstance(r.get(c), float) else 1) for c in WAKE_COLS) + " |")
    if not out:
        raise Unmeasured("UNMEASURED: no row or wake records in the input")
    return "\n".join(out)


def table(path):
    try:
        with open(path) as f:
            rows = [json.loads(line) for line in f if line.strip()]
    except (OSError, ValueError) as e:
        raise Unmeasured("UNMEASURED: cannot read %s as JSON lines: %s (a failure of the check, not a finding about the rows)" % (path, e))
    print(render(rows))
    return 0


def main(argv):
    try:
        if "--self-test" in argv:
            return self_test()
        if "--table" in argv:
            return table(argv[argv.index("--table") + 1])
    except (Unmeasured, IndexError) as e:
        print(str(e) if isinstance(e, Unmeasured) else "UNMEASURED: missing argument")
        return 2
    print(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
