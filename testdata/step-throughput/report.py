#!/usr/bin/env python3
"""Print the doc's tables from raw.jsonl, so every number in docs/benchmarks/step-throughput.md is a number in a row.

    report.py [raw.jsonl]

Reads rows, groups them by invocation, prints markdown. It computes medians and the derived decomposition; it measures nothing.
"""
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))


def med(v):
    v = sorted(v)
    return None if not v else (v[len(v) // 2] if len(v) % 2 else (v[len(v) // 2 - 1] + v[len(v) // 2]) / 2)


def f(x, d=1):
    return "-" if x is None else ("%.*f" % (d, x) if isinstance(x, float) else str(x))


def main():
    path = sys.argv[1] if len(sys.argv) > 1 else os.path.join(HERE, "raw.jsonl")
    rows = [json.loads(l) for l in open(path)]
    invs = []
    for r in rows:
        if r["kind"] == "invocation":
            invs.append(r["invocation_id"])
    for iid in invs:
        mine = [r for r in rows if r.get("invocation_id") == iid]
        inv = [r for r in mine if r["kind"] == "invocation"][0]
        runs = [r for r in mine if r["kind"] == "run"]
        print("\n#### %s (`%s`), profile %s, pg_args %s, worker_args %s, expected %s\n" % (
            inv["label"], iid, inv["profile"], inv["pg_args"], inv["worker_args"], inv["expected"]))
        print("| phase | status | reason(s) | outcome | K | steps/s (per run) | agg steps/s | window s | e2e s | p50 ms | p90 ms | p99 ms | max ms "
              "| worker CPU s (cores) | PG CPU s (cores) raw | PG cores net | load before/after | http 429 |")
        print("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|")
        for r in runs:
            print("| %s | %s | %s | %s | %d | %s | %s | %s | %s | %s | %s | %s | %s | %s (%s) | %s (%s) | %s | %.2f / %.2f | %d |" % (
                r["phase"], r["status"], ",".join(r["reasons"]) or "-", r["run_outcome"], r["concurrent"], f(r.get("steps_per_s"), 1),
                f(r.get("agg_steps_per_s"), 1), f(r.get("window_s"), 2), f(r["e2e_s"], 2), f(r.get("p50_ms"), 0), f(r.get("p90_ms"), 0),
                f(r.get("p99_ms"), 0), f(r.get("max_ms"), 0), f(r.get("worker_cpu_s"), 2), f(r.get("worker_cores"), 3), f(r.get("pg_cpu_s"), 2),
                f(r.get("pg_cores"), 3), f(r.get("pg_cores_net"), 3), r["load_before"], r["load_after"], r["http_429"]))
        ok = [r["steps_per_s"] for r in runs if r["phase"] == "measured" and r["status"] == "ok" and r.get("steps_per_s")]
        total = [r for r in runs if r["phase"] == "measured"]
        print("\nmedian steps/s over status-ok measured runs: **%s** (n_ok/n_total = %d/%d), min-max %s-%s" % (
            f(med(ok), 1), len(ok), len(total), f(min(ok), 1) if ok else "-", f(max(ok), 1) if ok else "-"))
        for r in runs:
            if r["status"] != "ok" and r["phase"] == "measured":
                print("- not ok: `%s` reasons %s: %s p4a_hits=%s" % (r["run_outcome"], r["reasons"], r.get("reason_text"), r.get("p4a_hits")))
        if inv.get("pg_stat_statements_top10"):
            print("\npg_stat_statements top 10 by total exec time (one measured run, after `pg_stat_statements_reset()`):\n")
            print("| calls | total ms | mean ms | statement |\n|---:|---:|---:|---|")
            for q in inv["pg_stat_statements_top10"]:
                print("| %d | %.1f | %.4f | `%s` |" % (q["calls"], q["total_ms"], q["mean_ms"], q["query"].replace("|", "\\|")))
        print("\ninvocation row: pg_sampler_cost_usec=%s (upper bound), p5_inv=%s, settings_ok=%s, auto_conf=%s, pg_port_changed=%s, worker_log_p4a_hits_total=%s"
              % (inv.get("pg_sampler_cost_usec"), inv.get("p5_inv"), inv.get("settings_ok"), inv.get("auto_conf_settings"), inv.get("pg_port_changed"),
                 inv.get("worker_log_p4a_hits_total")))
        rtt = [r for r in mine if r["kind"] == "rtt"]
        if rtt:
            print("\nRTT probe (mean us per iteration; round trips per iteration are MEASURED as socket writes):\n")
            print("| path | status | probe | select1 | select_param | step_shape | step_shape round trips | step_shape p50 | step_shape p99 | step_shape first100 / last100 |\n|---|---|---|---:|---:|---:|---:|---:|---:|---|")
            for r in rtt:
                if r.get("status") == "ok":
                    s = r["step_shape"]
                    rts = s.get("round_trips_per_iter")
                    probe = "current" if "expected_round_trips" in s else "SUPERSEDED (declared 5 round trips)"
                    print("| %s | ok | %s | %.0f | %.0f | %.0f | %s | %.0f | %.0f | %.0f / %.0f |" % (r["path"], probe, r["select1"]["mean_us"], r["select_param"]["mean_us"],
                          s["mean_us"], "%.2f" % rts if "expected_round_trips" in s else "5 (declared)", s["p50_us"], s["p99_us"], s["first100_mean_us"], s["last100_mean_us"]))
                else:
                    print("| %s | %s (%s) | | | | | | |" % (r["path"], r.get("status"), r.get("error")))
    # headline summary and decomposition
    head = [r for r in rows if r["kind"] == "run" and r["phase"] == "measured" and r["role"] == "headline" and r["label"].startswith("H")]
    print("\n### Headline summary\n")
    per = {}
    for r in head:
        per.setdefault(r["label"], []).append(r)
    meds = {}
    for lab, rs in per.items():
        ok = [r["steps_per_s"] for r in rs if r["status"] == "ok" and r.get("steps_per_s")]
        meds[lab] = med(ok)
        print("- %s: median %s steps/s over %d ok of %d runs" % (lab, f(meds[lab], 1), len(ok), len(rs)))
    allok = [r["steps_per_s"] for r in head if r["status"] == "ok" and r.get("steps_per_s")]
    print("- all headline runs: median %s steps/s over n_ok/n_total = %d/%d (min %s, max %s)" % (
        f(med(allok), 1), len(allok), len(head), f(min(allok), 1) if allok else "-", f(max(allok), 1) if allok else "-"))
    vals = [v for v in meds.values() if v]
    if len(vals) >= 2:
        mean = sum(vals) / len(vals)
        spread = (max(vals) - min(vals)) / mean * 100
        tol = max(10, int(spread // 5 + 1) * 5)
        print("- per-invocation medians %s; spread (max-min)/mean = %.1f%%, tolerance = max(10, next 5%%) = **%d%%** (k = %d)" % (
            {k: round(v, 1) for k, v in meds.items() if v}, spread, tol, len(vals)))
    # decomposition from the CURRENT probe's rows at stock server settings (no ALTER SYSTEM setting in effect). Rows from the
    # superseded probe (no expected_round_trips) are excluded: they counted 5 round trips and made 7.
    stock = [r for r in rows if r["kind"] == "rtt" and r.get("status") == "ok" and "expected_round_trips" in r["step_shape"]
             and not r.get("auto_conf_settings")]
    if stock and allok:
        t_ms = 1000.0 / med(allok)
        print("\n### Decomposition (DERIVED from the headline median and the current probe's RTT rows; stock settings)\n")
        print("t = 1 / median steps/s = %.3f ms per step" % t_ms)
        print("rtt rows used: %s" % sorted(set(r["label"] for r in stock)))
        pieces = {}
        for p in ("host_forward", "container_tcp", "container_unix"):
            v = [r for r in stock if r["path"] == p]
            if v:
                pieces[p] = {k: med([r[k]["mean_us"] for r in v]) / 1000.0 for k in ("select1", "select_param", "step_shape")}
                print("- %s (median of %d rows): select1 %.3f ms, select_param %.3f ms, step_shape %.3f ms (%d round trips; %d x select1 = %.3f ms)" % (
                    p, len(v), pieces[p]["select1"], pieces[p]["select_param"], pieces[p]["step_shape"], ENGINE_RT, ENGINE_RT, ENGINE_RT * pieces[p]["select1"]))
        if "host_forward" in pieces:
            S = pieces["host_forward"]["step_shape"]
            print("- S_host = %.3f ms; residual t - S_host = %.3f ms (%.0f%% of t)" % (S, t_ms - S, 100 * (t_ms - S) / t_ms))
            if "container_tcp" in pieces:
                St = pieces["container_tcp"]["step_shape"]
                print("- S_tcp = %.3f ms; S_host - S_tcp = %.3f ms" % (St, S - St))
            if "container_unix" in pieces and "container_tcp" in pieces:
                print("- S_tcp - S_unix = %.3f ms" % (pieces["container_tcp"]["step_shape"] - pieces["container_unix"]["step_shape"]))


ENGINE_RT = 8  # the engine's per-step flush over lib/pq: see run.py ENGINE_FLUSH_ROUND_TRIPS


if __name__ == "__main__":
    main()
