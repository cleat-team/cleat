#!/usr/bin/env python3
"""Render Markdown tables from recorded benchmark rows."""
import argparse
import json
import math
from pathlib import Path
import statistics
import sys


def percentile(values, p):
    return sorted(values)[math.ceil(p * len(values)) - 1]


def summary(values):
    return " | ".join(f"{percentile(values, p):.1f}" for p in (0.50, 0.99, 1))


def verdict(row):
    samples = row["samples"]
    if row["status"] != "ok":
        if not row["reasons"]:
            raise ValueError(f"{row['cell']}: missing reason")
        return "UNMEASURED"
    if row["reasons"] or not samples:
        raise ValueError(f"{row['cell']}: successful row has reasons or no samples")
    if row["kind"] == "wake":
        if row["cycles_requested"] != len(samples) or row["cycles_ok"] != len(samples):
            raise ValueError(f"{row['cell']}: cycle count mismatch")
        if any(s["ms"] < 0 or not math.isfinite(s["ms"]) for s in samples):
            raise ValueError(f"{row['cell']}: invalid latency")
        for s in samples:
            # Check stored values before rendering. The driver checks timestamp ordering.
            if "bracket_ms" in s and (s["bracket_ms"] < 0 or
                    not all(math.isfinite(s[k]) for k in ("bracket_ms", "lower_ms"))):
                raise ValueError(f"{row['cell']}: invalid HTTP bracket")
    elif row["kind"] == "capacity":
        held = [s["held"] for s in samples]
        expected = row["expected_held"]
        if (max(held) != expected or statistics.median(held) < expected - max(1, expected // 20)
                or not row["drained"] or row["asked"] < expected):
            raise ValueError(f"{row['cell']}: plateau mismatch or holds did not drain")
        expected_reason = row["expected_refusal"]
        reasons = {reason for reason, value in row["refusal_deltas"].items() if value > 0}
        if reasons != ({expected_reason} if expected_reason else set()):
            raise ValueError(f"{row['cell']}: refusal reasons mismatch")
    elif row["kind"] == "arrival":
        if abs(row["p_hat"] - row["window_memory_refusals"] / row["window_attempts"]) > 1e-9:
            raise ValueError(f"{row['cell']}: p_hat does not match its counts")
        if row["probe"]["status"] not in ("pass", "unmeasured") or (
                row["probe"]["status"] != "pass" and row["window_memory_refusals"] == 0):
            raise ValueError(f"{row['cell']}: probe status {row['probe']['status']!r} "
                             f"({row['probe'].get('reason')}) and no memory refusals in the window")
    else:
        raise ValueError(f"{row['cell']}: unknown row kind")
    return "MEASURED"


def render(rows):
    measured, missing = [], []
    for row in rows:
        (measured if verdict(row) == "MEASURED" else missing).append(row)
    print("| MEASURED wake cell | n | p50 ms | p99 ms | max ms | HTTP lower p50 ms | HTTP width p50 ms | First / last ms |")
    print("|---|---:|---:|---:|---:|---:|---:|---:|")
    for row in measured:
        if row["kind"] != "wake":
            continue
        samples = row["samples"]
        bounds = "— | —"
        if "bracket_ms" in samples[0]:
            bounds = " | ".join(f"{percentile([s[k] for s in samples], .5):.1f}"
                                for k in ("lower_ms", "bracket_ms"))
        values = [s["ms"] for s in samples]
        print(f"| {row['cell']} | {len(values)} | {summary(values)} | {bounds} | {values[0]:.1f} / {values[-1]:.1f} |")
    print()
    print("| MEASURED capacity cell | Asked | Held min / median / max | RSS min / median / max MiB | Threads median | Goroutines median | DB connections max | DB commits/s | Resident rechecks/s | Probe ms | Refusals |")
    print("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|")
    for row in measured:
        if row["kind"] != "capacity":
            continue
        samples = row["samples"]
        held = [s["held"] for s in samples]
        rss_mib = [s["rss_kib"] / 1024 for s in samples]
        rss = f"{min(rss_mib):.1f} / {statistics.median(rss_mib):.1f} / {max(rss_mib):.1f}"
        threads, goroutines = (statistics.median(s[k] for s in samples)
                               for k in ("threads", "goroutines"))
        db = max(sum(int(line.rsplit("|", 1)[1]) for line in s["pg_activity"].splitlines()) for s in samples)
        rate = row["postgres_commits"] / row["observation_s"]
        first, last = samples[0], samples[-1]
        rechecks = "—"
        if first.get("rechecks") is not None and last.get("rechecks") is not None:
            rechecks = f"{(last['rechecks'] - first['rechecks']) / (last['elapsed_s'] - first['elapsed_s']):.1f}"
        refusals = ", ".join(f"{key}={value}" for key, value in row["refusal_deltas"].items()) or "0"
        print(f"| {row['cell']} | {row['asked']} | {min(held)} / {statistics.median(held):g} / {max(held)} "
              f"| {rss} | {threads:g} | {goroutines:g} | {db} | {rate:.1f} | {rechecks} | {row['probe_ms']:.1f} | {refusals} |")
    arrivals = [row for row in measured if row["kind"] == "arrival"]
    if arrivals:
        print()
        print("| MEASURED arrival cell | C | hold s | rho asked / set | attempts | memory refusals | refused % [tear range] | Erlang B at set % | 1-99% band % | whole-run % | probe |")
        print("|---|---:|---:|---|---:|---:|---|---:|---|---:|---|")
        for row in arrivals:
            hi = f"{100 * row['p_hi']:.2f}" if row["p_hi"] is not None else "?"
            print(f"| {row['cell']} | {row['c']} | {row['hold_ms'] / 1000:g} | {row['rho_asked']:.2f} / {row['rho_set']:.2f} "
                  f"| {row['window_attempts']} | {row['window_memory_refusals']} "
                  f"| {100 * row['p_hat']:.2f} [{100 * row['p_lo']:.2f}-{hi}] | {100 * row['erlang_b_set']:.2f} "
                  f"| {100 * row['band'][0]:.2f}-{100 * row['band'][1]:.2f} | {100 * row['p_cohort']:.2f} | {row['probe']['status']} |")
    busy_rows = [row for row in measured if "busy" in row]
    if busy_rows:
        print()
        print("| MEASURED busy cell | Solo compute run ms | Busy starts | Window s | Worker CPU s/s | PostgreSQL CPU s/s |")
        print("|---|---:|---:|---:|---:|---:|")
        for row in busy_rows:
            busy = row["busy"]
            wall = row["wall_s"]
            print(f"| {row['cell']} | {busy['solo_ms']:.1f} | {len(busy['starts_ms'])} | {wall:.1f} "
                  f"| {row['worker_cpu_s']/wall:.2f} | {row['postgres_cpu_s']/wall:.2f} |")
    if missing:
        print()
        print("| UNMEASURED cell | Samples retained for inspection | Reason |")
        print("|---|---:|---|")
        for row in missing:
            reasons = ", ".join(row["reasons"]).replace("|", r"\|").replace("\n", " ")
            print(f"| {row['cell']} | {len(row['samples'])} | {reasons} |")


def self_test():
    values = list(range(1, 41))
    assert (percentile(values, .50), percentile(values, .95), percentile(values, .99)) == (20, 38, 40), "nearest-rank index"
    row = {"cell": "sample", "kind": "wake", "status": "ok", "reasons": [],
           "cycles_requested": 1, "cycles_ok": 1, "samples": [{"ms": 5, "lower_ms": -3, "bracket_ms": 8}]}
    assert verdict(row) == "MEASURED"
    for patch, reason in [
        ({"cycles_ok": 0}, "cycle count mismatch"),
        ({"samples": [{"ms": 5, "lower_ms": 8, "bracket_ms": -3}]}, "invalid HTTP bracket"),
        ({"samples": [{"ms": 5, "lower_ms": math.inf, "bracket_ms": 8}]}, "invalid HTTP bracket"),
        ({"status": "unmeasured"}, "missing reason"),
    ]:
        try:
            verdict(dict(row, **patch))
        except ValueError as exc:
            assert reason in str(exc), str(exc)
        else:
            raise AssertionError(f"expected {reason}")
    capacity = {"cell": "capacity", "kind": "capacity", "status": "ok", "reasons": [],
                "samples": [{"held": 32}], "expected_held": 32, "asked": 48, "drained": True,
                "expected_refusal": "count", "refusal_deltas": {"count": 16}}
    assert verdict(capacity) == "MEASURED"
    try:
        verdict(dict(capacity, refusal_deltas={"window": 16}))
    except ValueError as exc:
        assert "refusal reasons mismatch" in str(exc)
    else:
        raise AssertionError("expected refusal reasons mismatch")
    arrival = {"cell": "a", "kind": "arrival", "status": "ok", "reasons": [], "samples": [{}],
               "p_hat": 0.1, "window_memory_refusals": 10, "window_attempts": 100, "probe": {"status": "pass"}}
    assert verdict(arrival) == "MEASURED"
    for patch in ({"window_attempts": 90}, {"window_memory_refusals": 0, "p_hat": 0.0, "probe": {"status": "unmeasured"}}):
        try:
            verdict(dict(arrival, **patch))
        except ValueError:
            pass
        else:
            raise AssertionError("expected an arrival row to be refused")
    print("wake report self-test passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("rows", nargs="?", type=Path, default=Path(__file__).with_name("raw.jsonl"))
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args()
    try:
        if args.self_test:
            self_test()
        else:
            with args.rows.open() as source:
                render([json.loads(line) for line in source if line.strip()])
    except (ValueError, KeyError, OSError) as exc:
        print(exc, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
