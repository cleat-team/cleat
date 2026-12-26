#!/usr/bin/env python3
# cleat#4426: the pure part of the harness. `usable(row, campaign)` names every clause a row fails; `classify` says whether a re-run can help; `disposition` is
# the one rule for "what next for this cell", shared by the scheduler and fit.py. No docker, no clock.
import json, os, sys

GO_TABLE_BYTES = 24 << 20                              # READ, cmd/cleat-worker/config.go:182
ENGINE_PER_RUN_MIB = {"idle": 4.75, "live16": 21.50}   # READ, #5025's engine-process rows, same wasm
CHARGE_BAND_MIB = 3.0                                  # sanity bound only
HOLD_MS = 120000
STOP_CLAUSES = ("identity_config", "guest_requested", "budget_fixed", "guest_effective", "charge_measured", "monitor_total")
STABILITY = ("worker_restart", "held_count", "charge_stable")
CHARGE_DERIVED = ("guest_effective", "charge_measured")
STOP_ABORTS = ("deploy_refused", "start_rejected", "warmup_failed", "harness_exception", "boot_refused")


def pos_int(v):
    return isinstance(v, int) and not isinstance(v, bool) and v > 0


def mem_ok(mi, limit_mib):                              # the ONLY memory comparison
    v = (mi or {}).get("MemAvailable_kb")
    return isinstance(v, int) and not isinstance(v, bool) and v >= limit_mib * 1024


def stored_input_ok(inst, mb):
    i = (inst or {}).get("input")
    if isinstance(i, str):
        try: i = json.loads(i)
        except Exception: return False
    if not isinstance(i, dict): return False
    ok_int = lambda v, want: isinstance(v, int) and not isinstance(v, bool) and v == want
    return i.get("__entry_point") == "hold_then_sleep" and ok_int(i.get("mb"), mb) and ok_int(i.get("ms"), HOLD_MS)


def charge_is_measured(o):
    per = o["charge_m3"] / float(o["n"])
    return per != GO_TABLE_BYTES and abs(per / 2**20 - ENGINE_PER_RUN_MIB[o["guest"]]) <= CHARGE_BAND_MIB


def guest_effective(o):                                # the wasm did what the guest name says: live16 holds >= 17 MiB a run, idle < 8
    per = o["charge_m3"] / float(o["n"])
    return per >= 17 * 2**20 if o["guest"] == "live16" else per < 8 * 2**20


def want_wasm(o, c):
    return c["wasm_unpatched_sha256"] if o.get("control") else c["wasm_sha256"]


def alone_ok(a, own):
    # `own` is how many of this row's containers existed at the sample: none before pg is created, pg and w at baseline and after the held reading
    return isinstance(a, dict) and bool(a.get("complete")) and not a.get("blocked") and a.get("own_excluded") == own


def interval_ok(e):
    # the event stream covered the row's whole window: alive at the end, delivered this row's own pg `create` (start marker) and the `exec` the row ran after its
    # last snapshot (end marker), no neighbour database event
    return isinstance(e, dict) and bool(e.get("complete")) and bool(e.get("stream_alive")) and bool(e.get("marker_seen")) and bool(e.get("end_marker_seen")) and not e.get("blocked")


def _z(o, *keys):
    return all(o.get(k) == 0 for k in keys)


# name, deps (obs fields read), predicate. Evaluated in this order; failing names come back in this order.
CLAUSES = [
    ("phases_complete", (), lambda o, c: o.get("abort") is None and o.get("phases_done") == 11),
    ("identity_config", ("cmdline", "worker_sha256_row", "wasm_sha256_row"), lambda o, c: o["cmdline"] == c["WORKER_ARGS"] and o["worker_sha256_row"] == c["worker_sha256"] and o["wasm_sha256_row"] == want_wasm(o, c)),
    ("guest_requested", ("inst_warmup", "inst_held", "n", "mb"), lambda o, c: (o["inst_warmup"] or {}).get("status") == "done" and stored_input_ok(o["inst_warmup"], 0) and len(o["inst_held"]) == o["n"] and all(stored_input_ok(i, o["mb"]) for i in o["inst_held"])),
    ("worker_restart", ("starttime_base", "starttime_held", "final_restart_count", "final_running", "final_started_at", "started_at_create"), lambda o, c: o["starttime_base"] == o["starttime_held"] and o["final_restart_count"] == 0 and o["final_running"] is True and o["final_started_at"] == o["started_at_create"]),
    ("held_count", ("runs_m0", "runs_m2", "runs_m3", "runs_m4", "n"), lambda o, c: o["runs_m0"] == o["runs_m2"] == 0 and o["runs_m3"] == o["runs_m4"] == o["n"]),
    ("charge_stable", ("charge_m3", "charge_m4"), lambda o, c: o["charge_m3"] == o["charge_m4"] and o["charge_m3"] > 0),
    ("budget_fixed", ("budget_bytes",), lambda o, c: o["budget_bytes"] == 1 << 30),
    ("guest_effective", ("charge_m3", "n", "guest"), lambda o, c: guest_effective(o)),
    ("charge_measured", ("charge_m3", "n", "guest"), lambda o, c: charge_is_measured(o)),
    ("monitor_total", ("mem_total_bytes_m1", "mem_total_bytes_m4"), lambda o, c: o["mem_total_bytes_m1"] == o["mem_total_bytes_m4"] == c["L_MIB"] << 20),
    ("no_refusals", ("refusals_m1", "refusals_m4", "evictions_m1", "evictions_m4"), lambda o, c: o["refusals_m4"] - o["refusals_m1"] == 0 and o["evictions_m4"] - o["evictions_m1"] == 0),
    ("under_soft_limit", ("pressure_m1", "pressure_m3", "pressure_m4"), lambda o, c: o["pressure_m1"] == o["pressure_m3"] == o["pressure_m4"] == 0),
    ("pss_present", ("pss_base_kb", "pss_held_kb", "smaps_missing_base", "smaps_missing_held"), lambda o, c: pos_int(o["pss_base_kb"]) and pos_int(o["pss_held_kb"]) and "Pss" not in o["smaps_missing_base"] and "Pss" not in o["smaps_missing_held"]),
    ("ws_present", ("ws_base_bytes", "ws_held_bytes", "ws_missing_base", "ws_missing_held"), lambda o, c: pos_int(o["ws_base_bytes"]) and pos_int(o["ws_held_bytes"]) and not o["ws_missing_base"] and not o["ws_missing_held"]),
    ("swap", ("swap_kb_base", "swap_pss_kb_base", "swap_kb_held", "swap_pss_kb_held"), lambda o, c: _z(o, "swap_kb_base", "swap_pss_kb_base", "swap_kb_held", "swap_pss_kb_held")),
    ("cgroup_max", ("cg_w_base", "cg_w_held", "cg_w_final", "cg_pg_base", "cg_pg_final", "oom_killed_w", "oom_killed_pg"), lambda o, c: all(isinstance(o[k], dict) and o[k].get("max") == 0 and o[k].get("oom") == 0 and o[k].get("oom_kill") == 0 for k in ("cg_w_base", "cg_w_held", "cg_w_final", "cg_pg_base", "cg_pg_final")) and o["oom_killed_w"] is False and o["oom_killed_pg"] is False),
    ("alone", ("alone_pre", "alone_base", "alone_post", "meminfo_base", "meminfo_held"), lambda o, c: alone_ok(o["alone_pre"], 0) and alone_ok(o["alone_base"], 2) and alone_ok(o["alone_post"], 2) and mem_ok(o["meminfo_base"], c["ROW_LIMIT_MIB"]) and mem_ok(o["meminfo_held"], c["ROW_LIMIT_MIB"])),
    ("alone_interval", (), lambda o, c: o.get("abort") is not None or interval_ok(o.get("alone_events"))),
    ("metrics_present", (), lambda o, c: not o.get("absent")),
]
# which clauses read a metrics-fed field (masked when that field is absent)


def usable(o, c):
    """Return the failing clause names in table order. A clause whose operands are missing is not evaluated: a missing read is reported once, as
    `metrics_present` (or `phases_complete` after an abort), never as a TypeError or a spurious stop."""
    fails = []
    absent = set(o.get("absent") or [])
    aborted = o.get("abort") is not None
    unstable = False
    for name, deps, fn in CLAUSES:
        if name == "phases_complete":
            if not fn(o, c): fails.append(name)
            continue
        if aborted and any(d not in o or o.get(d) is None for d in deps):
            continue                                    # the abort explains the missing input
        if name == "metrics_present":
            if not fn(o, c): fails.append(name)
            continue
        if set(deps) & absent:
            continue                                    # reported by metrics_present
        if unstable and name in CHARGE_DERIVED:
            continue                                    # a charge across a restart or half-filled set says nothing about the wasm
        if any(d not in o for d in deps):
            fails.append("phases_complete") if "phases_complete" not in fails else None
            continue
        try:
            ok = fn(o, c)
        except (TypeError, KeyError, ZeroDivisionError):
            ok = False if not aborted else True
        if not ok:
            fails.append(name)
            if name in STABILITY: unstable = True
    # a stability clause skipped under the absent rule also masks the charge-derived ones
    if any(set(d) & absent for n, d, _ in CLAUSES if n in STABILITY):
        fails = [f for f in fails if f not in CHARGE_DERIVED]
    return fails


def classify(o, reasons):
    if not reasons: return "usable"
    if o.get("abort"): return "stop" if o["abort"]["kind"] in STOP_ABORTS else "retry"
    return "stop" if any(r in STOP_CLAUSES for r in reasons) else "retry"


def load_records(rdir):
    p = os.path.join(rdir, "attempts.jsonl")
    return [json.loads(l) for l in open(p) if l.strip()] if os.path.exists(p) else []


def pending_attempts(records):
    """(inv, iter) of every attempt whose LAST record is `started`, or `cleanup_failed`: it may still own containers, and it has no outcome yet."""
    last = {}
    for r in records:
        last[(r["inv"], r["iter"])] = r
    return sorted(k for k, r in last.items() if r["state"] in ("started", "cleanup_failed"))


def disposition(records, campaign, cell):
    """One cell's next step: done | run | retry | stop: <why>. Every classified row is re-judged under THIS judge.py. A `cleanup_failed` attempt consumes
    its retry (class stop stays stop, anything else is `retry`, never usable) and an attempt still `started` is `stop: pending` until resolved."""
    mine = [r for r in records if r.get("cell") == cell]
    last = {}
    for r in mine:
        last[(r["inv"], r["iter"])] = r
    classified, rejudged, pend = [], [], []
    for r in last.values():
        if r["state"] == "started": pend.append(r); continue
        if r["state"] == "cleanup_failed":
            pend.append(r); classified.append((r, "stop" if r.get("class") == "stop" else "retry")); continue
        if r["state"] != "classified": continue
        cls = r["class"]
        if r.get("row") is not None:
            reasons = usable(r["row"], campaign)
            now = classify(r["row"], reasons)
            if now != cls: rejudged.append((cls, now)); cls = now
        classified.append((r, cls))
    if any(c == "usable" for _, c in classified) and not pend: return "done", rejudged
    if pend: return "stop: pending attempt %s (run --cleanup)" % pend[-1]["inv"], rejudged
    stops = [r for r, c in classified if c == "stop"]
    if stops: return "stop: " + ",".join(stops[-1].get("reasons") or [stops[-1].get("abort", {}).get("kind", "?")]), rejudged
    if len(classified) >= 2: return "stop: unusable twice", rejudged
    if classified: return "retry", rejudged
    return "run", rejudged


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "--decide":
        rdir = sys.argv[3]
        camp = json.load(open(os.path.join(rdir, "campaign.json")))
        d, rj = disposition(load_records(rdir), camp, sys.argv[2])
        for a, b in rj: print("REJUDGED recorded=%s now=%s" % (a, b), file=sys.stderr)
        print(d)
