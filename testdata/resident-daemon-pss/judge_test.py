#!/usr/bin/env python3
# cleat#4426: known-positive cases for judge.py and drive.py's pure parsers. `python3 -I judge_test.py`; exit 1 on any FAIL.
# Each case breaks ONE input of a row that passes everything and asserts the exact failing clause list and class.
import copy, json, os, sys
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
             alone_events=dict(complete=True, stream_alive=True, marker_seen=True, end_marker_seen=True, blocked=False), alone_pre=dict(ALONE, own_excluded=0), alone_base=ALONE, alone_post=ALONE, meminfo_base=dict(MemAvailable_kb=2816 * 1024), meminfo_held=dict(MemAvailable_kb=2816 * 1024))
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
case("alone_interval_blocked", brk(alone_events=dict(complete=True, stream_alive=True, marker_seen=True, end_marker_seen=True, blocked=True)), ["alone_interval"], "retry")
case("alone_interval_stream_died", brk(alone_events=dict(complete=True, stream_alive=False, marker_seen=True, end_marker_seen=True, blocked=False)), ["alone_interval"], "retry")
case("alone_interval_no_marker", brk(alone_events=dict(complete=True, stream_alive=True, marker_seen=False, end_marker_seen=True, blocked=False)), ["alone_interval"], "retry")
case("alone_interval_no_end_marker", brk(alone_events=dict(complete=True, stream_alive=True, marker_seen=True, end_marker_seen=False, blocked=False)), ["alone_interval"], "retry")
case("alone_interval_absent_legacy_row", brk(alone_events=None), ["alone_interval"], "retry")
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

# the run-alone evidence over the whole window: a failed docker read is not 'nothing there'; a transient neighbour DB between snapshots is seen by the events
a = drive.alone_classify([], {}, {}, now, set(), reads_ok=False)
chk("alone: a failed docker read is incomplete and blocks, not an empty clean sample", a["blocked"] and not a["complete"])
a = drive.alone_classify(["o1", "o2"], ins, {"o1": 1.0, "o2": 1.0}, drive.docker_time("2026-12-15T05:00:00Z"), own, reads_ok=True)
chk("alone: the same sample with reads ok is clean", not a["blocked"] and a["complete"])
def ev(action, name, image): return json.dumps({"Type": "container", "Action": action, "Actor": {"ID": name, "Attributes": {"name": name, "image": image}}})
OWN = {"rdpss-x-1-w", "rdpss-x-1-pg"}
base = [ev("create", "rdpss-x-1-pg", "sha256:abc"), ev("start", "rdpss-x-1-pg", "sha256:abc"), ev("create", "rdpss-x-1-w", "sha256:def")]
e = drive.events_classify(base + [ev("start", "other", "myapp:1")], OWN, True)
chk("events: own events with the pg create marker and a non-database neighbour are clean", not e["blocked"] and e["marker_seen"] and e["complete"] and e["stream_alive"])
e = drive.events_classify(base + [ev("start", "tmp-db", "postgres:16"), ev("die", "tmp-db", "postgres:16")], OWN, True)
chk("events: a database that started and died between snapshots blocks", e["blocked"] and "neighbour_db_event" in e["reasons"])
chk("events: no pg create marker is not complete evidence", "no_marker" in drive.events_classify([ev("start", "x", "myapp")], OWN, True)["reasons"])
chk("events: a dead stream is recorded", not drive.events_classify(base, OWN, False)["stream_alive"])
chk("events: an unparseable line makes the evidence incomplete", not drive.events_classify(base + ["not json"], OWN, True)["complete"])
# the window: [the passing pre-row sample, the end marker]
def evt(action, name, image, t): return json.dumps({"Type": "container", "Action": action, "timeNano": t, "Actor": {"ID": name, "Attributes": {"name": name, "image": image}}})
TOK = "rdpss-end-9"; END = evt("exec_create: echo " + TOK, "rdpss-x-1-pg", "sha256:abc", 900)
wb = [evt("create", "rdpss-x-1-pg", "sha256:abc", 500), evt("create", "rdpss-x-1-w", "sha256:def", 600)]
e = drive.events_classify(wb + [END], OWN, True, 400, "echo " + TOK)
chk("events: both markers inside the window are clean evidence", e["marker_seen"] and e["end_marker_seen"] and not e["blocked"] and e["complete"])
e = drive.events_classify(wb, OWN, True, 400, "echo " + TOK)
chk("events: a live stream with no end marker is not evidence of delivery", not e["end_marker_seen"] and "no_end_marker" in e["reasons"])
e = drive.events_classify(wb + [evt("exec_create: echo other", "rdpss-x-1-pg", "sha256:abc", 900)], OWN, True, 400, "echo " + TOK)
chk("events: another exec is not the end marker", not e["end_marker_seen"])
e = drive.events_classify(wb + [evt("start", "tmp-db", "postgres:16", 450), END], OWN, True, 400, "echo " + TOK)
chk("events: a transient database that started inside the window blocks", e["blocked"])
e = drive.events_classify(wb + [evt("start", "tmp-db", "postgres:16", 300), evt("die", "tmp-db", "postgres:16", 350), END], OWN, True, 400, "echo " + TOK)
chk("events: a database that came and went BEFORE the passing sample (a waited-out window) does not block", not e["blocked"] and e["events_before_window"] == 2 and e["marker_seen"])
e = drive.events_classify(wb + [evt("start", "tmp-db", "postgres:16", 700), END], OWN, True, 400, None)
chk("events: no end token means no end marker", not e["end_marker_seen"])
e = drive.events_classify(wb + [json.dumps({"Action": "start", "Actor": {"Attributes": {"name": "n", "image": "postgres:16"}}}), END], OWN, True, 400, "echo " + TOK)
chk("events: an event with no timeNano in a windowed run is incomplete evidence", not e["complete"])
chk("docker_time: an offset is applied (daemon local time) and nanoseconds kept", drive.docker_time_ns("2026-12-15T01:42:38.128293889-05:00") == drive.docker_time_ns("2026-12-15T06:42:38.128293889Z") == 1797316958128293889 and drive.docker_time("2026-12-15T06:42:38Z") == 1797316958)
chk("docker_time: the zero time and garbage are None", drive.docker_time("0001-01-01T00:00:00Z") is None and drive.docker_time("x") is None)
chk("events: an exec_start action is not a lifecycle event", not drive.events_classify(base + [ev("exec_start: sh", "tmp-db", "postgres:16")], OWN, True)["blocked"])

# boot refusal: permanent only when evidenced
chk("boot_refusal: exit 2 and a flag-refusal log is permanent", drive.boot_refusal(dict(ExitCode=2, OOMKilled=False), "flag provided but not defined: -x"))
chk("boot_refusal: exit 1 with an unrelated log is retryable", not drive.boot_refusal(dict(ExitCode=1, OOMKilled=False), "connection refused"))
chk("boot_refusal: an OOM kill is never a refusal", not drive.boot_refusal(dict(ExitCode=2, OOMKilled=True), "invalid value"))
o = brk(abort=dict(kind="boot_refused", phase="start")); chk("classify: boot_refused is a stop", judge.classify(o, judge.usable(o, C)) == "stop")
o = brk(abort=dict(kind="worker_exited", phase="start")); chk("classify: worker_exited is a retry", judge.classify(o, judge.usable(o, C)) == "retry")

# the public --row arguments
V = drive.validate_row_args
chk("row args: supported combinations pass", all(V(g, n, r, f) is None for g, n, r, f in [("idle", 4, "a", []), ("live16", "16", "d", []), ("live16", 4, "y", ["--dry-run"]), ("idle", 16, "y", ["--dry-run"]), ("live16", 4, "x", ["--control-unpatched"])]))
chk("row args: a control or a dry run under a scheduled rep, both modes, or a scheduled rep with a flag is refused",
    all(V(*a) is not None for a in [("idle", 4, "a", ["--control-unpatched"]), ("idle", 4, "c", ["--dry-run"]), ("idle", 4, "x", ["--dry-run"]), ("idle", 4, "y", ["--control-unpatched"]),
                                     ("idle", 4, "x", ["--dry-run", "--control-unpatched"]), ("idle", 4, "x", []), ("idle", 4, "y", []), ("idle", 4, "z", ["--dry-run"]),
                                     ("idle", 4, "c", []), ("live16", 16, "a", [])]))
chk("row args: N=160 is refused before anything is created", V("live16", "160", "y", ["--dry-run"]) is not None and V("live16", "160", "a", []) is not None)
chk("row args: N=0, N=8, a non-integer, an unknown guest, rep and flag are refused", all(V(*a) is not None for a in [("idle", 0, "y", ["--dry-run"]), ("idle", 8, "y", ["--dry-run"]), ("idle", "x", "y", ["--dry-run"]), ("big", 4, "y", ["--dry-run"]), ("idle", 4, "q", []), ("idle", 4, "y", ["--dry-run", "--force"])]))

# dispatch: a pending attempt or a failed cleanup blocks, and the failed attempt still counts as a try
def st(state, inv, cell="c", **kw): return dict(state=state, cell=cell, inv=inv, iter=0, **kw)
d, _ = judge.disposition([st("started", "1")], C, "c"); chk("disposition: a started attempt with no outcome is a stop, not a free run", d.startswith("stop: pending"))
d, _ = judge.disposition([st("cleanup_failed", "1", **{"class": "retry"}, row=good())], C, "c"); chk("disposition: a cleanup_failed attempt blocks even over a usable-looking row", d.startswith("stop: pending"))
chk("pending_attempts: started and cleanup_failed are listed, classified is not", judge.pending_attempts([st("started", "1"), st("cleanup_failed", "2"), st("classified", "3"), st("started", "4"), st("classified", "4")]) == [("1", 0), ("2", 0)])
d, _ = judge.disposition([rec("c", "1", "retry", bad), st("classified", "2", **{"class": "retry"}, reasons=["resolved_after_started"], row=None)], C, "c"); chk("disposition: a resolved attempt consumes the retry", d == "stop: unusable twice")
import tempfile
with tempfile.TemporaryDirectory() as td:
    os.makedirs(td + "/ledger"); open(td + "/ledger/9-1", "w").write("container x 9-1\n")
    chk("may_dispatch: a ledger entry of another invocation blocks", drive.may_dispatch(td, "other") is not None and drive.may_dispatch(td, "9-1") is None)
    open(td + "/ledger/9-1", "w").write("")
    drive.append_record(td, st("started", "5")); chk("may_dispatch: an unresolved started attempt blocks every cell", drive.may_dispatch(td, "z") is not None)
    chk("resolve: refuses nothing here and gives the attempt a non-usable outcome", drive.resolve(td) == 0 and drive.may_dispatch(td, "z") is None)
    chk("resolve: the outcome counts as a try", judge.disposition(judge.load_records(td), C, "c")[0] == "retry")
print("judge_test:", "FAIL " + ", ".join(fails) if fails else "all passed")
sys.exit(1 if fails else 0)
