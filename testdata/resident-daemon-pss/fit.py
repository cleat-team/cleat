#!/usr/bin/env python3
# cleat#4426: slopes, T1/T2 and the baselines over the usable rows. `fit.py <RDPSS_DIR>`, `fit.py <RDPSS_DIR> --export raw.jsonl`, `fit.py --self-test`.
# Written fresh (the engine-process harness has no fit.py at the pinned head). Exit 0 all pass, 1 a T1/T2 fail, 2 UNMEASURED.
import json, os, re, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import judge

GUESTS = ("idle", "live16")
SCHED = {4: ("a", "b"), 16: ("c", "d")}
T2_MIB = 4.0
BASELINE_FINDING_MIB = 16.0


def unmeasured(msg):
    raise SystemExit_("UNMEASURED: " + msg)


class SystemExit_(Exception):
    pass


def select(rows):
    """One usable row per scheduled rep (first in file order); reps x, y, z and controls are in no schedule."""
    sel, unused = {}, []
    for g in GUESTS:
        for n, reps in sorted(SCHED.items()):
            for rep in reps:
                cand = [r for r in rows if r["guest"] == g and r["n"] == n and r["rep"] == rep and not r.get("control") and not r.get("dry_run")]
                if not cand: unmeasured("no usable %s n=%d rep %s" % (g, n, rep))
                sel[(g, n, rep)] = cand[0]; unused.extend(cand[1:])
    return sel, unused


def row_values(r):
    for k in ("swap_kb_base", "swap_pss_kb_base", "swap_kb_held", "swap_pss_kb_held"):
        if r.get(k) != 0: unmeasured("%s=%r in %s-%s-%s" % (k, r.get(k), r["guest"], r["n"], r["rep"]))
    for k in ("pss_base_kb", "pss_held_kb", "ws_base_bytes", "ws_held_bytes"):
        if not judge.pos_int(r.get(k)): unmeasured("%s not a positive integer in %s-%s-%s" % (k, r["guest"], r["n"], r["rep"]))
    return dict(dpss=(r["pss_held_kb"] - r["pss_base_kb"]) / 1024.0, abs=r["pss_held_kb"] / 1024.0, base=r["pss_base_kb"] / 1024.0,
                charge=r["charge_m3"] / 2.0**20, size=r["charge_m3"] / 2.0**20 - r["n"], ws_held=r["ws_held_bytes"] / 2.0**20, ws_base=r["ws_base_bytes"] / 2.0**20)


def analyse(sel, soft_mib=1844):
    out, rc = [], 0
    mean = lambda xs: sum(xs) / float(len(xs))
    for g in GUESTS:
        v = {(n, rep): row_values(sel[(g, n, rep)]) for n, reps in SCHED.items() for rep in reps}
        sl = {k: [] for k in ("dpss", "abs", "charge", "size")}; ints = {"abs": [], "dpss": []}
        for a in SCHED[4]:
            for c in SCHED[16]:
                for k in sl:
                    s = (v[(16, c)][k] - v[(4, a)][k]) / 12.0; sl[k].append(s)
                    if k in ints: ints[k].append(v[(4, a)][k] - 4 * s)
        t1 = min(sl["charge"]) >= max(sl["dpss"])
        gap = mean(sl["charge"]) - mean(sl["dpss"])
        t2 = gap <= T2_MIB
        gap_abs = mean(sl["charge"]) - mean(sl["abs"])
        out.append("T1 %s %s  (min s_charge %.3f vs max s_pss %.3f MiB/run)" % (g, "PASS" if t1 else "FAIL", min(sl["charge"]), max(sl["dpss"])))
        out.append("T2 %s %s gap %.2f MiB  (mean s_charge %.3f - mean s_pss %.3f)" % (g, "PASS" if t2 else "FAIL", gap, mean(sl["charge"]), mean(sl["dpss"])))
        out.append("  %s slopes (MiB/run, pairings ac ad bc bd): dPss %s  charge %s  size %s" % (g, " ".join("%.3f" % x for x in sl["dpss"]), " ".join("%.3f" % x for x in sl["charge"]), " ".join("%.3f" % x for x in sl["size"])))
        out.append("  %s abs-basis T2: gap %.2f MiB; mean abs slope %.3f" % (g, gap_abs, mean(sl["abs"])))
        out.append("  %s worker fixed baseline (abs intercept) %.1f MiB; dPss intercept %.1f; mean pss_base %.1f" % (g, mean(ints["abs"]), mean(ints["dpss"]), mean([x["base"] for x in v.values()])))
        if mean(ints["abs"]) > BASELINE_FINDING_MIB: out.append("FINDING worker fixed baseline %.1f MiB > %d" % (mean(ints["abs"]), BASELINE_FINDING_MIB))
        if not t2: out.append("FINDING T2 %s: charge exceeds the worker's Pss slope by %.2f MiB > %.1f" % (g, gap, T2_MIB))
        per = mean([x["charge"] / n for (n, _), x in v.items()])
        out.append("  %s charge per run %.2f MiB (engine-process rows: %.2f)" % (g, per, judge.ENGINE_PER_RUN_MIB[g]))
        mx = max(x["ws_held"] for x in v.values())
        out.append("  %s soft-limit margin: held working set %.1f MiB of %d MiB (factor %.2f); B_w mean %.1f MiB" % (g, mx, soft_mib, soft_mib / mx, mean([x["ws_base"] for x in v.values()])))
        if not t1 or not t2: rc = 1
    return out, rc


def load(rdir):
    camp = json.load(open(os.path.join(rdir, "campaign.json")))
    from drive import WORKER_ARGS
    camp["WORKER_ARGS"] = WORKER_ARGS
    recs = judge.load_records(rdir)
    rows, allrows, lines = [], [], []
    last = {}
    for r in recs: last[(r["inv"], r["iter"])] = r
    cells = {}
    for r in recs: cells.setdefault(r.get("cell"), []).append(r)
    for r in last.values():
        if r["state"] != "classified" or r.get("row") is None: continue
        reasons = judge.usable(r["row"], camp); cls = judge.classify(r["row"], reasons)
        if cls != r["class"]:
            # a scheduled rep (a-d) whose class moved under this judge.py is UNMEASURED; a dry run or control (x, y, z) is in no schedule and is only reported
            lines.append(("REJUDGED " if r["cell"][-1] in "abcd" else "NOTE rejudged (not scheduled) ") + "%s: recorded=%s now=%s" % (r["cell"], r["class"], cls))
        allrows.append((r, cls, reasons))
        if cls == "usable":
            o = r["row"]
            for k in ("built_sha", "worker_sha256", "wasm_sha256", "go_image_id"):
                if o.get(k) != camp.get(k): unmeasured("provenance differs from campaign.json: %s in %s" % (k, r["cell"]))
            rows.append(o)
    return camp, rows, allrows, lines


def main(argv):
    rdir = argv[0]
    try:
        camp, rows, allrows, lines = load(rdir)
        if lines: print("\n".join(lines))
        if any(l.startswith("REJUDGED") for l in lines):
            unmeasured("a recorded row's class changed under this judge.py")
        sel, unused = select([r for r in rows if not r.get("dry_run")])
        for g in GUESTS:
            for n, reps in sorted(SCHED.items()): print("selected %s n=%d: %s" % (g, n, " ".join(reps)))
        out, rc = analyse(sel, camp["SOFT_MIB"])
        print("\n".join(out))
        if unused: print("unused usable rows:", ", ".join("%s-%s-%s" % (r["guest"], r["n"], r["rep"]) for r in unused))
        if len(argv) > 2 and argv[1] == "--export":
            export(argv[2], allrows, sel)
        return rc
    except SystemExit_ as e:
        print(e); return 2


def judge_db(name):
    from drive import DB_RE
    return bool(DB_RE.search(name))


def export(path, allrows, sel):
    chosen = {id(v) for v in sel.values()}
    with open(path, "w") as f:
        for r, cls, reasons in allrows:
            o = dict(r["row"]); o.pop("worker_logs_tail", None)
            for k in ("alone_pre", "alone_base", "alone_post"):          # a neighbour's image name is another party's: only database repositories keep their name
                if isinstance(o.get(k), dict) and isinstance(o[k].get("repositories"), dict):
                    reps = {}
                    for name, n in o[k]["repositories"].items():
                        key = name if judge_db(name) else "other"; reps[key] = reps.get(key, 0) + n
                    o[k] = dict(o[k], repositories=reps)
            rec = dict(cell=r["cell"], usable=cls == "usable", **{"class": cls}, reasons=reasons, selected=any(r["row"] is v for v in sel.values()), abort=(r["row"].get("abort") or {}).get("kind"), row=o)
            line = json.dumps(rec, sort_keys=True)
            if re.search(r"rdpss-|/Users/|/home/|clew", line, re.I): raise SystemExit("export would carry a host or session string: " + re.search(r".{0,30}(rdpss-|/Users/|/home/|clew).{0,30}", line, re.I).group(0))
            f.write(line + "\n")


def synth(guest, n, rep, dpss_per, abs_base, abs_per, charge_per, wsb=700, wsh=900):
    mb = 16 if guest == "live16" else 0
    return dict(guest=guest, n=n, rep=rep, mb=mb, control=False, pss_base_kb=int((abs_base - 2) * 1024), pss_held_kb=int((abs_base + dpss_per * n) * 1024),
                swap_kb_base=0, swap_pss_kb_base=0, swap_kb_held=0, swap_pss_kb_held=0, charge_m3=int(charge_per * n * 2**20),
                ws_base_bytes=wsb << 20, ws_held_bytes=wsh << 20)


def selftest():
    def mk(idle=(1.5, 4.75), live=(18.0, 21.5), drop=None):
        rows = []
        for g, (ps, ch) in (("idle", idle), ("live16", live)):
            for n, reps in SCHED.items():
                for rep in reps:
                    if (g, n, rep) == drop: continue
                    rows.append(synth(g, n, rep, ps, 100.0, ps, ch))
        return rows
    def run(rows):
        try:
            sel, _ = select(rows); out, rc = analyse(sel); return "\n".join(out), rc
        except SystemExit_ as e: return str(e), 2
    fails = []
    def check(name, cond):
        print(("ok   " if cond else "FAIL ") + name)
        if not cond: fails.append(name)
    t, rc = run(mk())                                   # 1: both pass, known gaps 3.25 and 3.50
    check("1 both pass, gaps 3.25/3.50, baseline 100.0, exit 0", rc == 0 and "T1 idle PASS" in t and "T2 idle PASS gap 3.25 MiB" in t and "T1 live16 PASS" in t and "T2 live16 PASS gap 3.50 MiB" in t and "fixed baseline (abs intercept) 100.0 MiB" in t)
    t, rc = run(mk(idle=(5.0, 4.75)))                   # 2: under-charge: T1 FAIL, T2 gap negative
    check("2 under-charge: T1 idle FAIL, T2 idle PASS gap -0.25, exit 1", rc == 1 and "T1 idle FAIL" in t and "T2 idle PASS gap -0.25 MiB" in t and "T1 live16 PASS" in t)
    t, rc = run(mk(idle=(1.0, 6.0)))                    # 3: over-charge by 5 MiB: T2 FAIL, T1 PASS
    check("3 over-charge: T2 idle FAIL gap 5.00, T1 idle PASS, live16 PASS, exit 1", rc == 1 and "T2 idle FAIL gap 5.00 MiB" in t and "T1 idle PASS" in t and "T2 live16 PASS" in t)
    t, rc = run(mk(drop=("idle", 16, "d")))             # 4: a missing rep is UNMEASURED
    check("4 missing rep: UNMEASURED, exit 2", rc == 2 and "no usable idle n=16 rep d" in t)
    rows = mk(); rows = [synth("idle", 4, "b", 2.5, 100.0, 2.5, 4.75) if (r["guest"], r["n"], r["rep"]) == ("idle", 4, "b") else r for r in rows]
    t, rc = run(rows); check("5b distinct reps: slopes pair a and b with c and d separately", "dPss 1.500 1.500 1.167 1.167" in t)
    rows = mk(); flip = synth("idle", 4, "a", 5.0, 100.0, 5.0, 4.75); rows.insert(1, flip)     # 5: the first usable row per rep is selected; a later duplicate cannot flip T2
    t, rc = run(rows); check("5 duplicate rep: first row used, exit 0", rc == 0 and "T2 idle PASS gap 3.25" in t)
    rows = mk(); rows += [synth("idle", 4, "y", 9, 100, 9, 4.75), synth("live16", 16, "z", 9, 100, 9, 21.5)]
    t, rc = run(rows); check("11 reps y/z are in no schedule", rc == 0)
    rows = mk()
    for r in rows:
        if r["guest"] == "idle" and r["n"] == 4 and r["rep"] == "a": r["swap_pss_kb_held"] = 4
    t, rc = run(rows); check("8 a non-zero SwapPss is UNMEASURED, exit 2", rc == 2 and "swap_pss_kb_held" in t)
    rows = mk()
    for r in rows:
        if r["guest"] == "idle": r["pss_base_kb"] = 20 * 1024 - 0; r["pss_held_kb"] = r["pss_base_kb"]  # placeholder, replaced below
    rows = [synth("idle", n, rep, 1.5, 20.0, 1.5, 4.75) if (g == "idle") else synth(g, n, rep, 18.0, 100.0, 18.0, 21.5) for g in GUESTS for n, reps in SCHED.items() for rep in reps]
    t, rc = run(rows); check("6 baseline 20.0 MiB is a FINDING", "FINDING worker fixed baseline 20.0 MiB > 16" in t)
    rows = [synth("idle", n, rep, 1.5, 10.0, 1.5, 4.75) if (g == "idle") else synth(g, n, rep, 18.0, 10.0, 18.0, 21.5) for g in GUESTS for n, reps in SCHED.items() for rep in reps]
    t, rc = run(rows); check("6c baseline 10.0 MiB: no finding", "FINDING worker fixed baseline" not in t)
    rows = mk()
    for r in rows:
        if r["guest"] == "idle" and r["n"] == 4 and r["rep"] == "a": r["pss_held_kb"] = None
    t, rc = run(rows); check("12 a None Pss is UNMEASURED, no TypeError", rc == 2)
    rows = mk(); flip = dict(synth("idle", 4, "a", 5.0, 100.0, 5.0, 4.75), dry_run=True); rows.insert(0, flip)     # a dry run entered under a scheduled rep is never scored
    sel, _ = select(rows)
    check("13 a dry-run row under a scheduled rep is not selected", not sel[("idle", 4, "a")].get("dry_run") and run(rows)[1] == 0)
    t, rc = run(mk(live=(18.0, 21.5)))
    check("slope divisor: a /11 mutation would change 3.50", "gap 3.50 MiB" in t)
    print("self-test:", "FAIL " + ",".join(fails) if fails else "all passed")
    return 1 if fails else 0


if __name__ == "__main__":
    if sys.argv[1:] == ["--self-test"]: sys.exit(selftest())
    sys.exit(main(sys.argv[1:]))
