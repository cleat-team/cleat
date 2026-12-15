#!/usr/bin/env python3
# cleat#4426: known-positive cases for judge.py and drive.py's pure parsers. `python3 -I judge_test.py`; exit 1 on any FAIL.
# Each case breaks ONE input of a row that passes everything and asserts the exact failing clause list and class.
import copy, os, sys
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import judge, drive

MiB = 1 << 20
C = dict(worker_sha256="W", wasm_sha256="P", wasm_unpatched_sha256="U", L_MIB=2304, ROW_LIMIT_MIB=2816, PREFLIGHT_MEM_MIB=4660, WORKER_ARGS=drive.WORKER_ARGS)
OKCG = dict(max=0, oom=0, oom_kill=0, missing=[])
ALONE = dict(complete=True, blocked=False, own_excluded=2)


def inp(mb): return dict(status="x", input={"mb": mb, "ms": 120000, "__entry_point": "hold_then_sleep"})


def good(guest="live16", n=16):
    mb = 16 if guest == "live16" else 0; per = 21.5 if guest == "live16" else 4.75
    ch = int(per * MiB * n)
    o = dict(guest=guest, n=n, mb=mb, rep="a", control=False, absent=[], abort=None, phases_done=11, cmdline=list(drive.WORKER_ARGS), worker_sha256_row="W", wasm_sha256_row="P",
             inst_warmup=dict(status="done", input={"mb": 0, "ms": 120000, "__entry_point": "hold_then_sleep"}), inst_held=[inp(mb) for _ in range(n)],
             starttime_base="1", starttime_held="1", final_restart_count=0, final_running=True, final_started_at="t", started_at_create="t",
             runs_m0=0, runs_m2=0, runs_m3=n, runs_m4=n, charge_m3=ch, charge_m4=ch, budget_bytes=1 << 30, mem_total_bytes_m1=2304 * MiB, mem_total_bytes_m4=2304 * MiB,
             refusals_m1=0, refusals_m4=0, evictions_m1=0, evictions_m4=0, pressure_m1=0, pressure_m3=0, pressure_m4=0,
             pss_base_kb=100000, pss_held_kb=200000, smaps_missing_base=[], smaps_missing_held=[], ws_base_bytes=700 * MiB, ws_held_bytes=900 * MiB, ws_missing_base=[], ws_missing_held=[],
             swap_kb_base=0, swap_pss_kb_base=0, swap_kb_held=0, swap_pss_kb_held=0,
             cg_w_base=OKCG, cg_w_held=OKCG, cg_w_final=OKCG, cg_pg_base=OKCG, cg_pg_final=OKCG, oom_killed_w=False, oom_killed_pg=False,
             alone_pre=dict(ALONE, own_excluded=0), alone_base=ALONE, alone_post=ALONE, meminfo_base=dict(MemAvailable_kb=2816 * 1024), meminfo_held=dict(MemAvailable_kb=2816 * 1024))
    return o


fails = []
def case(name, o, want, cls=None):
    try:
        got = judge.usable(o, C); gc = judge.classify(o, got)
        ok = got == want and (cls is None or gc == cls)
        print("%s %s" % ("ok  " if ok else "FAIL", name) + ("" if ok else ": want %s/%s got %s/%s" % (want, cls, got, gc)))
        if not ok: fails.append(name)
    except Exception as e:
        print("FAIL %s: %s: %s" % (name, type(e).__name__, e)); fails.append(name)


def brk(guest="live16", n=16, **kw):
    o = good(guest, n); o.update(kw); return o


case("good live16", good(), [], "usable")
case("good idle", good("idle", 4), [], "usable")
case("held_count", brk(runs_m3=15, runs_m4=15), ["held_count"], "retry")
case("charge_stable", brk(charge_m4=1), ["charge_stable"], "retry")
case("swap", brk(swap_pss_kb_held=4), ["swap"], "retry")
case("cgroup_max", brk(cg_w_held=dict(max=1, oom=0, oom_kill=0, missing=[])), ["cgroup_max"], "retry")
case("cgroup_max_final_missing", brk(cg_pg_final=None), ["cgroup_max"], "retry")
case("alone", brk(alone_post=dict(complete=True, blocked=True, own_excluded=2)), ["alone"], "retry")
case("alone_pre_with_own_excluded", brk(alone_pre=ALONE), ["alone"], "retry")
case("alone_base_blocked", brk(alone_base=dict(complete=True, blocked=True, own_excluded=2)), ["alone"], "retry")
case("alone_own_not_excluded", brk(alone_post=dict(complete=True, blocked=False, own_excluded=0)), ["alone"], "retry")
case("alone_mem_boundary_low", brk(meminfo_held=dict(MemAvailable_kb=2816 * 1024 - 1)), ["alone"], "retry")
case("pss_missing_held", brk(pss_held_kb=None), ["pss_present"], "retry")
case("ws_missing_base", brk(ws_base_bytes=None, ws_missing_base=["inactive_file"]), ["ws_present"], "retry")
case("pressure_m4", brk(pressure_m4=0.1), ["under_soft_limit"], "retry")
case("evicted_mid_row", brk(evictions_m4=1), ["no_refusals"], "retry")
case("restart_final_only", brk(final_restart_count=1), ["worker_restart"], "retry")
case("charge_fallback_live16", brk(charge_m3=16 * 24 * MiB, charge_m4=16 * 24 * MiB), ["charge_measured"], "stop")
case("charge_fallback_idle", brk("idle", 4, charge_m3=4 * 24 * MiB, charge_m4=4 * 24 * MiB), ["guest_effective", "charge_measured"], "stop")
case("charge_band_pass", brk(charge_m3=int((21.5 + 2.9) * MiB * 16), charge_m4=int((21.5 + 2.9) * MiB * 16)), [], "usable")
case("charge_band_fail", brk(charge_m3=int((21.5 + 3.1) * MiB * 16), charge_m4=int((21.5 + 3.1) * MiB * 16)), ["charge_measured"], "stop")
case("monitor_total_vm", brk(mem_total_bytes_m1=12016 * MiB, mem_total_bytes_m4=12016 * MiB), ["monitor_total"], "stop")
case("budget_wrong", brk(budget_bytes=512 * MiB), ["budget_fixed"], "stop")
case("cmdline_wrong", brk(cmdline=[a.replace("cap=5m", "cap=4m") for a in drive.WORKER_ARGS]), ["identity_config"], "stop")
case("binary_hash_differs", brk(worker_sha256_row="X"), ["identity_config"], "stop")
case("wasm_is_unpatched", brk(wasm_sha256_row="U"), ["identity_config"], "stop")
case("stored_input_wrong", brk(inst_held=[inp(0)] * 16), ["guest_requested"], "stop")
case("entry_point_missing", brk(inst_warmup=dict(status="done", input={"mb": 0, "ms": 120000})), ["guest_requested"], "stop")
case("restart_masks_charge", brk(runs_m3=0, runs_m4=0, charge_m3=0, charge_m4=0, starttime_held="2", final_restart_count=1), ["worker_restart", "held_count", "charge_stable"], "retry")
case("absent_charge_family", brk(absent=["charge_m3", "charge_m4"], charge_m3=None, charge_m4=None), ["metrics_present"], "retry")
case("abort_masks_held_inputs", brk(abort=dict(kind="worker_exited", phase="held"), inst_held=None, pss_held_kb=None, runs_m3=None, runs_m4=None, charge_m3=None), ["phases_complete"], "retry")
case("abort_deploy_refused_is_stop", brk(abort=dict(kind="deploy_refused", phase="deploy")), ["phases_complete"], "stop")

# parsers
def chk(name, cond):
    print("%s %s" % ("ok  " if cond else "FAIL", name))
    if not cond: fails.append(name)
m = drive.metrics('cleat_resident_runs{worker_id="a"} 3\ncleat_resident_evictions_total{reason="pressure",worker_id="a"} 1\ncleat_resident_evictions_total{reason="code",worker_id="a"} 2\n')
chk("metrics: labelled totals are summed, an absent family is None and listed", m["evictions"] == 3 and m["runs"] == 3 and m["charged_bytes"] is None and "charged_bytes" in m["missing"])
chk("smaps: no Pss line is listed missing", "Pss" in drive.smaps("Rss: 5 kB\nSwap: 0 kB\n")["missing"])
chk("cgroup_ws: current - inactive_file", drive.cgroup_ws("1000\nanon 5\ninactive_file 300\n")["ws_bytes"] == 700)
chk("cgroup_ws: no inactive_file line is None with the cause", drive.cgroup_ws("1000\nanon 5\n")["ws_bytes"] is None and "inactive_file" in drive.cgroup_ws("1000\nanon 5\n")["missing"])
chk("cgroup_ws: memory.current 'max' is None", drive.cgroup_ws("max\ninactive_file 3\n")["ws_bytes"] is None)
chk("proc_stat: field 22 counted after the LAST paren", drive.proc_stat_start("1 (a) b) S " + " ".join(str(i) for i in range(4, 60))) == "22")
chk("start_body: byte-exact envelope", drive.start_body(16) == '{"entry_point":"hold_then_sleep","input":{"mb":16,"ms":120000}}')
chk("stored_input_ok: jsonb-rendered string input passes", judge.stored_input_ok(dict(input='{"mb": 16, "ms": 120000, "__entry_point": "hold_then_sleep"}'), 16))
chk("stored_input_ok: mb as a string fails", not judge.stored_input_ok(dict(input={"mb": "16", "ms": 120000, "__entry_point": "hold_then_sleep"}), 16))
chk("stored_input_ok: ms 50 fails", not judge.stored_input_ok(dict(input={"mb": 16, "ms": 50, "__entry_point": "hold_then_sleep"}), 16))
chk("decode_result: doubly-encoded string decodes", drive.decode_result('"{\\"p0\\":1}"')[0] == {"p0": 1})
chk("decode_result: junk and None never raise", drive.decode_result("not json")[0] is None and drive.decode_result(None)[0] is None)
now = 1_800_000_000
long_ago = "2026-12-10T00:00:00Z"
own = {"o1", "o2"}
ins = {"o1": ("2026-12-15T00:00:00Z", "postgres:16"), "o2": ("2026-12-15T00:00:00Z", "sha256:abc"), "s1": (long_ago, "postgres:17"), "s2": (long_ago, "postgres:17")}
a = drive.alone_classify(["o1", "o2", "s1", "s2"], ins, {"o1": 80.0, "o2": 90.0, "s1": 1.0, "s2": 2.0}, drive.docker_time("2026-12-15T05:00:00Z"), own)
chk("alone: own busy containers and standing old postgres are not neighbours that block", not a["blocked"] and a["own_excluded"] == 2 and a["cpu_percent"] == 3.0)
ins["t1"] = ("2026-12-15T04:55:00Z", "postgres:16")
a = drive.alone_classify(["o1", "o2", "s1", "t1"], ins, {"t1": 1.0, "s1": 1.0}, drive.docker_time("2026-12-15T05:00:00Z"), own)
chk("alone: a 5-minute-old postgres blocks (transient_db)", a["blocked"] and "transient_db" in a["reasons"])
a = drive.alone_classify(["o1", "o2", "s1"], ins, {"s1": 1.0}, drive.docker_time("2026-12-15T05:00:00Z"), set())
chk("alone: own ids empty -> own containers count as neighbours (blocked)", a["blocked"])

# disposition: one record -> retry, two -> stop, usable -> done, a stop on the first
def rec(cell, inv, cls, row=None, **kw): return dict(state="classified", cell=cell, inv=inv, iter=0, **{"class": cls}, reasons=kw.get("reasons", []), row=row, abort=kw.get("abort"))
bad = brk(held_count=None); bad = brk(runs_m3=15, runs_m4=15)
d, _ = judge.disposition([rec("c", "1", "retry", bad)], C, "c"); chk("disposition: one unusable -> retry", d == "retry")
d, _ = judge.disposition([rec("c", "1", "retry", bad), rec("c", "2", "retry", bad)], C, "c"); chk("disposition: two unusable -> stop", d == "stop: unusable twice")
d, _ = judge.disposition([rec("c", "1", "retry", bad), rec("c", "2", "usable", good())], C, "c"); chk("disposition: a usable later row -> done", d == "done")
d, rj = judge.disposition([rec("c", "1", "usable", brk(runs_m4=15))], C, "c"); chk("disposition: a recorded usable row that fails now is re-judged, not done", d == "retry" and rj)
d, _ = judge.disposition([], C, "c"); chk("disposition: nothing -> run", d == "run")
print("judge_test:", "FAIL " + ", ".join(fails) if fails else "all passed")
sys.exit(1 if fails else 0)
