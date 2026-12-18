#!/usr/bin/env python3
"""cleat#3806: what compaction does to a long WaitForEvent's re-check history. One arm per invocation.

  run.py --arm L|C|Q --bin DIR --out FILE [--minutes M]     (DIR holds cleat and cleat-worker)
  run.py --arm C --compare baseline|candidate --revision REV --bin DIR --out FILE
  run.py --self-test                                          (no Docker; synthetic audit rows)

Arms (see README.md): L = 6 s re-check (a worker built with eventRecheckMaxMs=6000), default compaction, plus a publish probe against a
matched run that is never compacted; C = the shipped 300 s cap, --compaction-threshold 10; Q = a 12 s-cap build (so the run parks between
checks), --max-quota-events 60.
Exit: 0 measured, 1 a finding, 2 UNMEASURED (a precondition did not hold), 3 harness error, 64 usage.
"""
import argparse
import base64
import hashlib
import importlib.util
import json
import os
import re
import signal
import subprocess
import sys
import time
import uuid

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("step_throughput", os.path.join(HERE, "..", "step-throughput", "run.py"))
common = importlib.util.module_from_spec(spec)
spec.loader.exec_module(common)
Fail, Refuse, say = common.Fail, common.Refuse, common.say
RAMP_MS = [6000, 12000, 24000, 48000, 96000, 192000, 300000]
TERMINAL = ("done", "failed", "terminated", "cancelled")


# ------------------------------------------------------------------ pure analysis (self-tested)
def cycles_from_audit(rows, wid):
    """rows: dicts with id, xid, op, workflow_id, step, kind, ec, live. Returns (cycles, finalizes, unclassified) for one run.
    A cycle is an xid with >= 1 D row and exactly one P row for the run; a D-xid with no P is 'unclassified'."""
    by_xid = {}
    for r in rows:
        if r["workflow_id"] == wid and r["op"] in "DP":
            by_xid.setdefault(r["xid"], []).append(r)
    cycles, unclassified = [], []
    for xid, rs in sorted(by_xid.items(), key=lambda kv: min(r["id"] for r in kv[1])):
        d = [r for r in rs if r["op"] == "D"]
        p = [r for r in rs if r["op"] == "P"]
        if d and len(p) == 1:
            dk = {}
            for r in d:
                dk[r["kind"]] = dk.get(r["kind"], 0) + 1
            live = p[0]["live"]
            after = live["by_kind"]
            before = dict(after)
            for k, n in dk.items():
                before[k] = before.get(k, 0) + n
            cycles.append({"xid": xid, "at": p[0].get("at"), "deleted": len(d), "deleted_by_kind": dk, "before": before, "after": after,
                           "live_n": live["n"], "live_min_step": live["min_step"], "live_max_step": live["max_step"],
                           "max_deleted_step": max(r["step"] for r in d), "event_count": p[0]["ec"]})
        elif d:
            unclassified.append({"xid": xid, "rows": len(d)})
    return cycles, unclassified


def reconcile(cycles, loglines):
    """Pair audit cycles with this run's 'compact completed' lines in order and check them. Returns (rows, n_ok)."""
    out, ok = [], 0
    for i, c in enumerate(cycles):
        row = dict(c)
        line = loglines[i] if i < len(loglines) else None
        bad = None
        if line is None:
            bad = "no log line for this cycle"
        elif c["deleted"] != line["compacted"]:
            bad = "deleted != compacted (audit %d, log %d)" % (c["deleted"], line["compacted"])
        elif c["live_n"] < line["kept"]:
            bad = "live set smaller than the tail the worker kept (%d < %d)" % (c["live_n"], line["kept"])
        elif c["live_min_step"] != c["max_deleted_step"] + 1 or c["live_max_step"] - c["live_min_step"] + 1 != c["live_n"]:
            bad = "gap or overlap at the boundary"
        if line:
            row.update(log_events=line["events"], log_compacted=line["compacted"], log_kept=line["kept"], state_size=line.get("state_size"),
                       intervening=c["live_n"] - line["kept"])
        if bad:
            row["unmeasured"] = bad
        else:
            ok += 1
        out.append(row)
    if len(loglines) > len(cycles):
        out.append({"unmeasured": "%d log line(s) with no audit cycle" % (len(loglines) - len(cycles))})
    return out, ok


def gate_cycles(table, n_ok, unclassified, need=3):
    """Why the compaction evidence is not complete, or None. Every cycle must reconcile with its own log line, no log line may be unmatched,
    and no delete transaction may be unclassified: n_ok >= need alone passes three good cycles beside a fourth that did not pair."""
    bad = [r["unmeasured"] for r in table if r.get("unmeasured")]
    if unclassified:
        bad.append("%d delete transaction(s) with no compaction boundary row" % len(unclassified))
    if n_ok < need:
        bad.append("%d of %d reconciled cycles" % (n_ok, need))
    return "; ".join(bad) or None


def comparison_identity(side, timeouts):
    if timeouts[:7] != RAMP_MS or len(timeouts) < 8:
        return False
    if side == "baseline":
        return all(ms == RAMP_MS[-1] for ms in timeouts[7:])
    # Allow the time spent claiming and persisting the seven ramp slices.
    return len(timeouts) == 8 and 6_490_000 <= timeouts[-1] <= 6_522_000


def comparison_window(side, samples, wid):
    pts = [(s["t_s"], next((r for r in s["runs"] if r["id"] == wid), {})) for s in samples]
    if (not pts or pts[0][0] > 20 or pts[-1][0] < 1500
            or any(b - a > 20 for (a, _), (b, _) in zip(pts, pts[1:]))
            or any(not r or r["status"] in TERMINAL for _, r in pts)):
        return "main run or observation window missing"
    late = [r for ts, r in pts if ts >= 720]
    if not late or any(not r.get("event_count") for r in late):
        return "no persisted quota in the late window"
    if not any(r.get("status") == "ready" and r.get("wake_in_s", 0) > 0 for r in late):
        return "main run was never observed parked"
    counts = [r["event_count"] for r in late]
    if side == "baseline":
        if counts[0] != 16 or counts[-1] < counts[0] + 4:
            return "baseline did not advance at least two cap ticks"
    elif (set(counts) != {16}
          or len({(r["compaction_step"], r["state_bytes"]) for r in late}) != 1):
        return "candidate quota or compaction checkpoint grew after the ramp"
    return None


def parked_for_probe(row):
    return row["status"] == "ready" and (row["wake_in_s"] or 0) >= 30


def timely_publish(probe):
    reply = probe["reply"]
    return (probe["http"] in (200, 201) and isinstance(reply, dict) and reply.get("status") == "published"
            and probe["status"] == "done" and probe["nonce_in_result"]
            and probe["publish_to_terminal_s"] <= 10)


# The engine's own text: engine/wait_for_event.go, "wait_for_event: no event for <plugin>/<fn> within <N>ms". A generic "timeout" match is not accepted.
TIMEOUT_RE = re.compile(r"wait_for_event: no event for \S+ within \d+ms")


def post_deadline_progress(samples, wid, deadline_s):
    """True when a sample taken after deadline_s shows new await activity for wid: more await_signals
    rows than the previous sample that saw the run, or a positive count when the run is first seen
    after the deadline. A historical await row that does not grow in any post-deadline sample is not
    progress."""
    prev = None
    for s in sorted(samples, key=lambda x: x["t_s"]):
        r = next((x for x in s["runs"] if x["id"] == wid), None)
        if r is None:
            continue
        n = (r.get("rows_by_kind") or {}).get("await_signals") or 0
        if s["t_s"] > deadline_s and n > 0 and (prev is None or n > prev):
            return True
        prev = n
    return False


def classify_q(chain, n_quota, last_sample_s, timeout_ms, head_text, head_done_s=None, await_progress=None, margin_s=60):
    """Arm Q's verdict -> (exit code, message). 0 only for a chain whose head ended in a wait timeout after the ORIGINAL deadline.
    chain: one dict per run (id, status, continued_from, event_count, rows_by_kind); head_text: {run id: workflow_payloads.error_msg};
    last_sample_s: the time of the last sample, measured from the start; head_done_s: {run id: elapsed seconds at
    workflow_payloads.completed_at}; await_progress: run ids with new await activity in a post-deadline sample."""
    succ = [r for r in chain if r["continued_from"]]
    if not n_quota and not succ:
        return 2, "UNMEASURED: the run never reached the cap (no auto-ContinueAsNew line, no successor)"
    if n_quota and not succ:
        return 1, "FINDING: reached the cap without continuing"
    parents = {x["continued_from"] for x in succ}
    heads = [r for r in chain if r["id"] not in parents]
    deadline = timeout_ms / 1000.0 + margin_s
    live = [h for h in heads if h["status"] in ("ready", "running")]
    if live:
        if last_sample_s <= deadline:
            return 2, "UNMEASURED: the chain head is still waiting at %.0f s, before the original deadline plus margin (%.0f s); run longer" % (last_sample_s, deadline)
        if not any(h["id"] in (await_progress or ()) for h in live):
            return 2, "UNMEASURED: the chain head is live past the original deadline but shows no new await_signals row in a post-deadline sample, so it is not evidently still waiting"
        return 1, "FINDING: the window restarts: the chain head was still waiting at %.0f s, past the original %.0f s deadline plus margin" % (last_sample_s, deadline)
    for h in heads:
        if h["status"] == "done":
            # Nothing is published in arm Q, so a done head is an unexpected completion, or a continue-as-new whose successor the last sample had not yet seen.
            return 1, "FINDING: the chain head ended done, which a wait timeout does not produce (or its successor was not yet registered: re-sample before believing this)"
        if h["status"] != "failed" or not TIMEOUT_RE.search(head_text.get(h["id"], "")):
            return 1, "FINDING: the chain head ended %s without the wait-timeout error" % h["status"]
    done_times = [(head_done_s or {}).get(h["id"]) for h in heads]
    if not done_times or any(t is None for t in done_times):
        return 2, "UNMEASURED: the chain ended without a recorded workflow_payloads.completed_at, so whether it ended after the original deadline is unknown"
    ended_s = max(done_times)
    if ended_s <= deadline:
        return 2, "UNMEASURED: the chain ended at %.0f s (workflow_payloads.completed_at), before the original deadline (%.0f s)" % (ended_s, deadline)
    return 0, "the chain ended in a wait timeout after the original deadline (completed_at at %.0f s)" % ended_s


def slope_per_hour(pts):
    """Least squares of (t_s, event_count) -> events per hour; None below 3 points."""
    if len(pts) < 3:
        return None
    n = len(pts)
    mt = sum(t for t, _ in pts) / n
    me = sum(e for _, e in pts) / n
    den = sum((t - mt) ** 2 for t, _ in pts)
    return None if den == 0 else 3600 * sum((t - mt) * (e - me) for t, e in pts) / den


def parse_log(line):
    """A worker log line is either JSON or slog text: '2026/12/14 05:59:33 INFO compact completed workflow_id=x events=12 ...'."""
    try:
        r = json.loads(line)
        return r if isinstance(r, dict) else {}
    except ValueError:
        pass
    m = re.match(r"\S+ \S+ (?:INFO|WARN|ERROR|DEBUG) (.*?)((?: [A-Za-z_]+=\S+)*)$", line.strip())
    if not m:
        return {}
    r = {"msg": m.group(1)}
    for kv in m.group(2).split():
        k, _, v = kv.partition("=")
        r[k] = int(v) if v.lstrip("-").isdigit() else v
    return r


# ------------------------------------------------------------------ the run
class Arm:
    def __init__(self, a):
        self.a = a
        self.pre = {}
        self.samples = []
        self.t0 = None
        self.tag = a.arm
        if a.compare:
            self.tag += "-" + a.compare + "-" + re.sub(r"[^a-zA-Z0-9]", "_", os.environ["CLEW_SESSION"])

    def log(self, obj):
        obj = dict(obj, utc=common.utc())
        with open(self.a.out, "a") as f:
            print(common.scrub(json.dumps(obj, sort_keys=True, default=str)), file=f)

    def sql(self, q, timeout=30):
        return self.w.c.sql(q, db=self.w.db, timeout=timeout)

    def req(self, method, path, body=None):
        return common.http(method, self.w.api + path, self.w.key, body, timeout=20)

    def jsql(self, q):
        out = self.sql("SELECT coalesce(json_agg(t), '[]') FROM (" + q + ") t")
        return json.loads(out)

    def deploy(self, name, wasm, extra=None):
        body = {"name": name, "wasm_bytes_base64": base64.b64encode(wasm).decode()}
        body.update(extra or {})
        code, r = self.req("POST", "/api/definitions", body)
        if code not in (200, 201):
            raise Fail("deploy %s HTTP %s %s" % (name, code, str(r)[:200]))

    def start_run(self, name, event_type, timeout_ms):
        code, r = self.req("POST", "/api/workflows/%s/start" % name,
                           {"entry_point": "WaitLong", "input": {"event_type": event_type, "timeout_ms": timeout_ms}})
        if code not in (200, 201) or not isinstance(r, dict) or not r.get("id"):
            raise Fail("start %s HTTP %s %s" % (name, code, str(r)[:200]))
        return str(uuid.UUID(r["id"]))

    def sample(self, ids):
        q = ("SELECT l.id, l.status, l.continued_from, l.next_wake_at, coalesce(extract(epoch FROM l.next_wake_at - clock_timestamp()), 0) AS wake_in_s, i.event_count, p.compaction_step, "
             "octet_length(p.compaction_state::text) AS state_bytes, "
             "(SELECT json_object_agg(event_type, c) FROM (SELECT event_type, count(*) c FROM event_history e WHERE e.workflow_id = l.id GROUP BY 1) k) AS rows_by_kind, "
             "(SELECT count(*) FROM event_awaiters) AS awaiters "
             "FROM workflow_leases l LEFT JOIN workflow_instances i ON i.id = l.id LEFT JOIN workflow_payloads p ON p.id = l.id")
        rows = self.jsql(q)
        s = {"t_s": round(time.time() - self.t0, 1), "load1": os.getloadavg()[0], "runs": rows}
        self.samples.append(s)
        self.log({"kind": "sample", **s})
        return rows

    def loglines(self, msg, wid=None):
        out = []
        for line in open(self.w.logpath, errors="replace"):
            r = parse_log(line)
            if r.get("msg") == msg and (wid is None or r.get("workflow_id") == wid):
                out.append(r)
        return out

    def awaits_timeouts(self, wid):
        return sorted({int(x["timeout_ms"]) for x in self.jsql(
            "SELECT DISTINCT timeout_ms FROM wec_audit WHERE op='I' AND kind='await_signals' AND workflow_id='%s'" % wid)})

    def publish(self, wid, et, bound=60):
        nonce = uuid.uuid4().hex
        t = time.time()
        code, r = self.req("POST", "/api/events/publish", {"id": str(uuid.uuid4()), "event_type": et, "data": {"nonce": nonce}})
        res = {"http": code, "reply": r, "nonce": nonce}
        end = time.time() + bound
        while time.time() < end:
            rows = self.jsql("SELECT l.status, p.result FROM workflow_leases l LEFT JOIN workflow_payloads p ON p.id = l.id WHERE l.id = '%s'" % wid)
            if rows and rows[0]["status"] in TERMINAL:
                res.update(status=rows[0]["status"], nonce_in_result=nonce in str(rows[0]["result"]), publish_to_terminal_s=round(time.time() - t, 2))
                return res
            time.sleep(1)
        res.update(status="not-terminal-in-%ds" % bound, nonce_in_result=False)
        return res

    def run(self):
        a = self.a
        common.WORKER = os.path.join(a.bin, "cleat-worker")
        common.CLEAT = os.path.join(a.bin, "cleat")
        flags = {"L": [], "C": ["--compaction-threshold", "10"], "Q": ["--max-quota-events", "60"]}[a.arm]
        wasm_dir = os.path.join(os.environ.get("TMPDIR", "/tmp"), "wec3806-wasm-" + self.tag)
        p = subprocess.run([common.CLEAT, "build", "--target", "go", "-o", wasm_dir, "./testdata/wait-event-compaction/guest"],
                           cwd=common.REPO, capture_output=True, text=True, timeout=300)
        if p.returncode:
            raise Fail("cleat build failed: " + (p.stdout + p.stderr)[-400:])
        wasm = self.wasm_for()
        if a.compare:
            self.pre.update(side=a.compare, revision=a.revision, guest_sha256=hashlib.sha256(wasm).hexdigest(),
                            timeout_ms=7200000, threshold=10, window_s=1500, sample_s=10)
        self.pre["worker_sha256"] = hashlib.sha256(open(common.WORKER, "rb").read()).hexdigest()
        c = common.Container("wec" + self.tag)
        try:
            c.start()
            db = "wec_" + self.tag.lower().replace("-", "_") + "_" + uuid.uuid4().hex[:8]
            logpath = os.path.join(os.environ.get("TMPDIR", "/tmp"), "wec3806-%s-worker.log" % self.tag)
            self.w = common.Worker(c, db, flags, logpath)
            self.w.prepare()
            c.sql(open(os.path.join(HERE, "audit.sql")).read(), db=self.w.db)
            self.w.start()
            return self.measure()
        finally:
            try:
                if getattr(self, "w", None):
                    self.w.stop()
            finally:
                c.remove()

    def measure(self):
        a = self.a
        self.deploy("wec3806", None or self.wasm_for())
        names = {"L": [("main", "wec3806", "wec3806-L"), ("matched", "wec3806m", "wec3806-L-m")],
                 "C": [("main", "wec3806", "wec3806-C")], "Q": [("main", "wec3806", "wec3806-Q")]}[a.arm]
        timeout_ms = {"L": 7200000, "C": 7200000, "Q": 900000}[a.arm]
        if a.arm == "L":
            # The deploy request's max_history_length is not applied by this build (workflow_defs kept 0, measured), so set the column.
            self.deploy("wec3806m", self.wasm_for())
            self.sql("UPDATE workflow_defs SET max_history_length = 1000000 WHERE name = 'wec3806m'")
            if self.sql("SELECT max_history_length FROM workflow_defs WHERE name = 'wec3806m'") != "1000000":
                raise Fail("matched definition's max_history_length was not set")
        self.t0 = time.time()
        ids = {}
        for role, defn, et in names:
            ids[role] = (self.start_run(defn, et, timeout_ms), et)
        self.log({"kind": "start", "arm": a.arm, "ids": {k: v[0] for k, v in ids.items()}, "pre": self.pre})
        say("started %s: %s" % (a.arm, {k: v[0] for k, v in ids.items()}))
        main_id, main_et = ids["main"]
        limit = a.minutes * 60
        findings, in_wait = [], False
        identified = False
        while time.time() - self.t0 < limit:
            time.sleep(10)
            rows = self.sample(ids)
            byid = {r["id"]: r for r in rows}
            m = byid.get(main_id, {})
            if not in_wait and (m.get("rows_by_kind") or {}).get("await_signals"):
                in_wait = True
            if not in_wait and time.time() - self.t0 > 120:
                self.log({"kind": "verdict", "status": "UNMEASURED: the run never entered the wait loop within 2 min"})
                return 2
            if a.compare and not identified and self.samples[-1]["t_s"] >= 690:
                durations = self.comparison_timeouts(main_id)
                if len(durations) >= 8 or self.samples[-1]["t_s"] >= 720:
                    if not comparison_identity(a.compare, durations):
                        return self.comparison_verdict("wrong build or incomplete ramp: %s" % durations)
                    identified = True
            if a.arm in ("L", "C"):
                if m.get("status") in TERMINAL:
                    findings.append("main run left the wait loop: lease %s" % m["status"])
                    break
                if not a.compare:
                    cyc, _ = cycles_from_audit(self.audit_rows(), main_id)
                    if len(cyc) >= 3 and time.time() - self.t0 > 60:
                        break
        return self.report(ids, findings, in_wait)

    def wasm_for(self):
        if not hasattr(self, "_wasm"):
            wasm_dir = os.path.join(os.environ.get("TMPDIR", "/tmp"), "wec3806-wasm-" + self.tag)
            self._wasm = open(os.path.join(wasm_dir, "main.wasm"), "rb").read()
        return self._wasm

    def audit_rows(self):
        return self.jsql("SELECT id, xid, op, workflow_id, step, kind, timeout_ms, ec, live, at FROM wec_audit ORDER BY id")

    def comparison_timeouts(self, wid):
        return [r["timeout_ms"] for r in self.jsql(
            "SELECT step, max(timeout_ms) AS timeout_ms FROM wec_audit "
            "WHERE op='I' AND kind='await_signals' AND workflow_id='%s' GROUP BY step ORDER BY step" % wid)]

    def comparison_verdict(self, why):
        status = "UNMEASURED" if why else "MEASURED"
        self.log({"kind": "verdict", "status": status, "reason": why})
        say(status + (": " + why if why else ""))
        return 2 if why else 0

    def report_comparison(self, wid, et, table, n_ok, uncl):
        why = gate_cycles(table, n_ok, uncl, need=1) or comparison_window(self.a.compare, self.samples, wid)
        if why:
            return self.comparison_verdict(why)
        if not comparison_identity(self.a.compare, self.comparison_timeouts(wid)):
            return self.comparison_verdict("wrong await durations at end of window")
        # The baseline may need to cross another 300 s tick to find a parked lease.
        end = time.monotonic() + 330
        while time.monotonic() < end:
            rows = self.jsql("SELECT status, extract(epoch FROM next_wake_at - clock_timestamp()) AS wake_in_s "
                             "FROM workflow_leases WHERE id = '%s'" % wid)
            if rows and parked_for_probe(rows[0]):
                self.log({"kind": "parked_before_publish", **rows[0]})
                probe = self.publish(wid, et, bound=10)
                self.log({"kind": "publish_probe", **probe})
                return self.comparison_verdict(None if timely_publish(probe) else "timely nonce delivery unobserved")
            time.sleep(1)
        return self.comparison_verdict("no parked lease with at least 30 s until its wake")

    def report(self, ids, findings, in_wait):
        a = self.a
        main_id, main_et = ids["main"]
        audit = self.audit_rows()
        self.log({"kind": "audit", "rows": audit})
        status = 0
        tmo = self.awaits_timeouts(main_id)
        cycles, uncl = cycles_from_audit(audit, main_id)
        table, n_ok = reconcile(cycles, self.loglines("compact completed", main_id))
        pts = [(s["t_s"], r["event_count"]) for s in self.samples for r in s["runs"] if r["id"] == main_id and r["event_count"] is not None]
        rate = slope_per_hour(pts[len(pts) // 3:] if a.arm == "C" else pts[len(pts) // 4:])
        loglines = self.loglines("compact completed", main_id)
        self.log({"kind": "compact_log_lines", "lines": loglines})
        self.log({"kind": "cycles", "cycles": table, "unclassified": uncl, "await_signals_timeouts": tmo, "slope_events_per_h": rate})
        say("[arm=%s in_wait=%s await_timeouts=%s worker_sha256=%s cycles=%d/%d reconciled]" % (a.arm, in_wait, tmo, self.pre["worker_sha256"][:12], n_ok, len(cycles)))
        for r in table:
            say("  cycle " + json.dumps({k: v for k, v in r.items() if k not in ("xid", "at")}, sort_keys=True))
        say("  unclassified deletes: %s; slope=%s events/h (n=%d)" % (uncl, None if rate is None else round(rate, 1), len(pts)))
        if a.compare:
            return self.report_comparison(main_id, main_et, table, n_ok, uncl)
        if a.arm == "L" and (not tmo or max(tmo) > 6000):
            say("UNMEASURED: wrong build (await_signals timeouts %s, expected <= 6000)" % tmo)
            return 2
        if a.arm == "C" and 300000 not in tmo:
            say("UNMEASURED: wrong build (await_signals timeouts %s, expected 300000 in the set)" % tmo)
            return 2
        if a.arm == "Q":
            return self.report_q(ids, audit)
        if a.arm == "L" and not findings:
            status = max(status, self.probe(ids, audit))
        for f in findings:
            say("FINDING: " + f)
        if findings:
            return 1
        why = gate_cycles(table, n_ok, uncl)
        if why:
            say("UNMEASURED: compaction evidence incomplete: " + why)
            return 2
        return status

    def probe(self, ids, audit):
        (mid, met), (xid_, xet) = ids["matched"], ids["main"]
        matched_compacted = len([r for r in audit if r["workflow_id"] == mid and r["op"] == "P"])
        res_m = self.publish(mid, met)
        res_main = self.publish(xid_, xet)
        self.log({"kind": "probe", "matched": res_m, "main": res_main, "matched_compaction_rows": matched_compacted})
        ok_m = res_m["status"] == "done" and res_m["nonce_in_result"]
        ok_main = res_main["status"] == "done" and res_main["nonce_in_result"]
        say("probe: matched(uncompacted, P rows=%d) done+nonce=%s; main(compacted) done+nonce=%s" % (matched_compacted, ok_m, ok_main))
        if matched_compacted:
            say("UNMEASURED: matched run was compacted")
            return 2
        if not ok_m:
            say("FINDING: observed failure, cause unresolved: the publish path failed on the uncompacted run: %s" % json.dumps(res_m, default=str)[:300])
            return 1
        if not ok_main:
            say("FINDING (n=1): the compacted run failed where its matched uncompacted run passed: %s" % json.dumps(res_main, default=str)[:300])
            return 1
        return 0

    def report_q(self, ids, audit):
        last_sample = self.samples[-1]
        chain = [r for r in last_sample["runs"]]
        max_ec = max([r["event_count"] or 0 for r in chain] + [0])
        succ = [r for r in chain if r["continued_from"]]
        say("Q: runs=%d successors=%d max event_count seen in last sample=%d" % (len(chain), len(succ), max_ec))
        for r in chain:
            say("  run " + json.dumps({k: r[k] for k in ("status", "continued_from", "event_count", "rows_by_kind")}, default=str))
        max_ec_audit = max([r["ec"] or 0 for r in audit if r["op"] == "P"] + [0])
        quota = self.loglines("auto-ContinueAsNew triggered")
        say("Q: auto-ContinueAsNew log lines=%d: %s" % (len(quota), [(q.get("event_count"), q.get("max")) for q in quota][:5]))
        timeout_ms, margin_s = 900000, 60
        deadline = timeout_ms / 1000.0 + margin_s
        ids_sql = ",".join("'%s'" % r["id"] for r in chain)
        rows = self.jsql("SELECT id, coalesce(error_msg, '') AS err, extract(epoch from completed_at) AS done_s "
                         "FROM workflow_payloads WHERE id IN (%s)" % ids_sql)
        byid = {x["id"]: x for x in rows}
        text = {r["id"]: (byid.get(r["id"]) or {}).get("err") or "" for r in chain}
        done_s = {r["id"]: byid[r["id"]]["done_s"] - self.t0 for r in chain
                  if r["id"] in byid and byid[r["id"]]["done_s"] is not None}
        progress = {h["id"] for h in chain if post_deadline_progress(self.samples, h["id"], deadline)}
        self.log({"kind": "q_heads", "error_msgs": text, "completed_s": done_s, "post_deadline_await": sorted(progress)})
        code, msg = classify_q(chain, len(quota), last_sample["t_s"], timeout_ms, text, done_s, progress, margin_s)
        say("Q: " + msg)
        return code


def self_test():
    def row(i, xid, op, wid="w", step=None, kind=None, ec=None, live=None):
        return {"id": i, "xid": xid, "op": op, "workflow_id": wid, "step": step, "kind": kind, "ec": ec, "live": live}

    def cyc(x, base, lo_del, hi_del, kept, drop=None):
        rows = [row(base + k, x, "D", step=s, kind="await_signals" if s % 2 else "plugin_call") for k, s in enumerate(range(lo_del, hi_del + 1)) if s != drop]
        live = {"by_kind": {"plugin_call": kept // 2, "await_signals": kept - kept // 2}, "n": kept, "min_step": hi_del + 1, "max_step": hi_del + kept}
        return rows + [row(base + 500, x, "P", ec=hi_del + kept, live=live)]

    log = lambda comp, kept: {"events": comp + kept, "compacted": comp, "kept": kept, "state_size": 99}
    fails = []

    def case(name, ok, text=""):
        say("self-test case %s: %s %s" % (name, "ok" if ok else "FAIL", text))
        if not ok:
            fails.append(name)

    pl = parse_log("2026/12/14 05:59:33 INFO compact completed workflow_id=0cfd events=12 compacted=7 kept=5 state_size=886")
    case("g slog text line parses", pl.get("msg") == "compact completed" and pl["compacted"] == 7 and pl["workflow_id"] == "0cfd", str(pl))
    case("h JSON line parses", parse_log('{"msg":"x","kept":3}') == {"msg": "x", "kept": 3})
    rows = cyc(10, 1000, 1, 50, 50) + cyc(11, 2000, 51, 100, 50) + cyc(12, 3000, 101, 150, 52)
    c, u = cycles_from_audit(rows, "w")
    t, n = reconcile(c, [log(50, 50), log(50, 50), log(50, 50)])
    case("a good cycles reconcile, intervening 0,0,2", n == 3 and [x["intervening"] for x in t] == [0, 0, 2], str([x["intervening"] for x in t]))
    case("a before = after + deleted by kind", t[0]["before"] == {"plugin_call": 50, "await_signals": 50}, str(t[0]["before"]))
    rows = cyc(10, 1000, 1, 50, 50) + cyc(11, 2000, 51, 100, 50, drop=51) + cyc(12, 3000, 101, 150, 50)
    c, u = cycles_from_audit(rows, "w")
    t, n = reconcile(c, [log(50, 50)] * 3)
    case("b one missing D row is UNMEASURED, 2/3", n == 2 and "deleted != compacted" in t[1].get("unmeasured", ""), str(t[1].get("unmeasured")))
    rows = cyc(10, 1000, 1, 50, 50) + [row(5000, 77, "D", step=1, kind="call")]
    c, u = cycles_from_audit(rows, "w")
    case("c a D-xid with no P is unclassified, not a cycle", len(c) == 1 and u == [{"xid": 77, "rows": 1}], str(u))
    t, n = reconcile(c, [log(50, 50), log(3, 3)])
    case("d a log line with no audit cycle is UNMEASURED", n == 1 and "no audit cycle" in t[-1].get("unmeasured", ""))
    case("e slope of 24 events/h", abs(slope_per_hour([(0, 0), (1800, 12), (3600, 24)]) - 24) < 1e-6)
    case("f slope below 3 points is None", slope_per_hour([(0, 0), (1, 1)]) is None)
    t, n = reconcile(*(lambda c, u: (c, [log(50, 50)] * 4))(*cycles_from_audit(cyc(10, 1000, 1, 50, 50) + cyc(11, 2000, 51, 100, 50) + cyc(12, 3000, 101, 150, 50), "w")))
    case("i three good cycles plus an unmatched log line do not pass the gate", n == 3 and "no audit cycle" in (gate_cycles(t, n, []) or ""), str(gate_cycles(t, n, [])))
    case("j three good cycles plus an unclassified delete do not pass", "no compaction boundary" in (gate_cycles(t, 3, [{"xid": 9, "rows": 2}]) or ""))
    case("k three clean cycles pass the gate", gate_cycles(t[:3], 3, []) is None)
    mk = lambda i, st, cf=None, k=None: {"id": i, "status": st, "continued_from": cf, "event_count": 0, "rows_by_kind": k}
    chain = [mk("a", "done"), mk("b", "done", "a"), mk("c", "running", "b", {"await_signals": 2})]
    deadline_c = 900000 / 1000.0 + 60
    smp = lambda t, n: {"t_s": t, "runs": [{"id": "c", "rows_by_kind": {"await_signals": n}}]}
    wt = "wait_for_event: no event for event-triggers/await_event within 900000ms"
    case("t live head past the deadline with only a pre-deadline await row is UNMEASURED",
         classify_q(chain, 2, 1000, 900000, {}, {}, set())[0] == 2)
    case("u no rise in await rows after the deadline is not progress",
         post_deadline_progress([smp(900, 2), smp(1000, 2), smp(1010, 2)], "c", deadline_c) is False)
    case("u a rise in await rows after the deadline is progress",
         post_deadline_progress([smp(900, 2), smp(1000, 2), smp(1010, 3)], "c", deadline_c) is True)
    case("u a run first seen after the deadline with an await row is progress",
         post_deadline_progress([smp(1000, 1), smp(1010, 1)], "c", deadline_c) is True)
    case("u a rise before the deadline is not post-deadline progress",
         post_deadline_progress([smp(500, 1), smp(900, 2)], "c", deadline_c) is False)
    case("l live head before the original deadline is UNMEASURED, not a finding", classify_q(chain, 2, 600, 900000, {}, {}, {"c"})[0] == 2)
    case("m live head after the deadline plus margin with post-deadline await progress is the finding", classify_q(chain, 2, 1000, 900000, {}, {}, {"c"})[0] == 1)
    case("n live head with no await row is UNMEASURED", classify_q([mk("a", "done"), mk("b", "running", "a", {})], 1, 1000, 900000, {}, {}, set())[0] == 2)
    ended = [mk("a", "done"), mk("b", "failed", "a")]
    case("o a failed head with no timeout text is a finding", classify_q(ended, 1, 1000, 900000, {"b": "boom"}, {"b": 1000})[0] == 1)
    case("p a head that ended in a wait timeout after the deadline is success", classify_q(ended, 1, 1000, 900000, {"b": wt}, {"b": 1000})[0] == 0)
    case("v an early terminal result reported late is UNMEASURED (completed_at before the deadline)", classify_q(ended, 1, 1320, 900000, {"b": wt}, {"b": 500})[0] == 2)
    case("w a terminal head with no recorded completed_at is UNMEASURED", classify_q(ended, 1, 1000, 900000, {"b": wt}, {})[0] == 2)
    case("r a done head is a finding even after the deadline", classify_q([mk("a", "done"), mk("b", "done", "a")], 1, 1000, 900000, {}, {}, set())[0] == 1)
    case("s a generic timeout word is not the wait timeout", classify_q(ended, 1, 1000, 900000, {"b": "context deadline exceeded"}, {"b": 1000})[0] == 1)
    case("q the same ending before the deadline is UNMEASURED", classify_q(ended, 1, 500, 900000, {"b": wt}, {"b": 500})[0] == 2)
    capped = RAMP_MS + [300000] * 3
    tail = RAMP_MS + [6520000]
    case("comparison distinguishes builds", comparison_identity("baseline", capped) and comparison_identity("candidate", tail))
    case("comparison rejects wrong baseline build", not comparison_identity("baseline", tail))
    case("comparison rejects wrong candidate build", not comparison_identity("candidate", capped))
    case("comparison rejects restarted tail budget", not comparison_identity("candidate", RAMP_MS + [7200000]))
    case("comparison accepts one reconciled cycle", gate_cycles(t[:1], 1, [], need=1) is None)
    case("comparison requires audit evidence", gate_cycles([], 0, [], need=1) is not None)

    def comparison_samples(later_count=16, checkpoint_growth=False, ready=True):
        return [{"t_s": ts, "runs": [{"id": "w", "status": "ready" if ready else "running", "wake_in_s": 60,
                                      "event_count": later_count if ts >= 1280 else 16,
                                      "compaction_step": 7, "state_bytes": 1001 + int(checkpoint_growth and ts >= 1280)}]}
                for ts in range(10, 1501, 10)]

    case("comparison accepts baseline growth", comparison_window("baseline", comparison_samples(20), "w") is None)
    case("comparison requires baseline growth", comparison_window("baseline", comparison_samples(), "w") is not None)
    case("comparison accepts candidate plateau", comparison_window("candidate", comparison_samples(), "w") is None)
    case("comparison rejects candidate quota growth", comparison_window("candidate", comparison_samples(18), "w") is not None)
    over_budget = comparison_samples()
    for sample in over_budget:
        sample["runs"][0]["event_count"] = 18
    case("comparison rejects a plateau above 16", comparison_window("candidate", over_budget, "w") is not None)
    case("comparison rejects candidate checkpoint growth",
         comparison_window("candidate", comparison_samples(checkpoint_growth=True), "w") is not None)
    case("comparison requires a parked observation", comparison_window("candidate", comparison_samples(ready=False), "w") is not None)
    case("comparison requires the complete window", comparison_window("candidate", comparison_samples()[:-1], "w") is not None)
    case("comparison requires continuous sampling", comparison_window("candidate", comparison_samples()[:40] + comparison_samples()[50:], "w") is not None)

    parked = {"status": "ready", "wake_in_s": 30}
    case("comparison accepts a parked probe", parked_for_probe(parked))
    case("comparison rejects a short probe margin", not parked_for_probe(dict(parked, wake_in_s=29)))
    case("comparison rejects a held probe", not parked_for_probe(dict(parked, status="running")))
    probe = {"http": 200, "reply": {"status": "published"}, "status": "done",
             "nonce_in_result": True, "publish_to_terminal_s": 1.2}
    case("comparison accepts timely nonce delivery", timely_publish(probe))
    case("comparison requires the nonce", not timely_publish(dict(probe, nonce_in_result=False)))
    case("comparison requires timely completion", not timely_publish(dict(probe, publish_to_terminal_s=11)))
    case("comparison requires a successful publish", not timely_publish(dict(probe, http=500)))
    case("comparison requires a terminal success", not timely_publish(dict(probe, status="failed")))
    print("self-test:", "FAILED " + ",".join(fails) if fails else "all cases passed")
    return 1 if fails else 0


def main():
    class P(argparse.ArgumentParser):
        def error(self, m):
            print("usage error: " + m, file=sys.stderr)
            sys.exit(64)
    ap = P()
    ap.add_argument("--arm", choices="LCQ")
    ap.add_argument("--bin")
    ap.add_argument("--out")
    ap.add_argument("--compare", choices=("baseline", "candidate"))
    ap.add_argument("--revision", help="source revision of the worker build")
    ap.add_argument("--minutes", type=int)
    ap.add_argument("--self-test", action="store_true")
    a = ap.parse_args()
    if a.self_test:
        return self_test()
    if not (a.arm and a.bin and a.out):
        ap.error("--arm, --bin and --out are required")
    if a.compare:
        if a.arm != "C" or a.minutes not in (None, 25) or not a.revision or not os.environ.get("CLEW_SESSION"):
            ap.error("--compare requires arm C, a 25-minute window, --revision and CLEW_SESSION")
        a.minutes = 25
    a.minutes = a.minutes or {"L": 40, "C": 50, "Q": 22}[a.arm]
    arm = Arm(a)
    signal.signal(signal.SIGTERM, lambda *_: (_ for _ in ()).throw(KeyboardInterrupt()))
    try:
        rc = arm.run()
    except Refuse as e:
        say("UNMEASURED: %s" % e)
        return 2
    except (Fail, OSError, subprocess.TimeoutExpired, ValueError) as e:
        say("harness error: %s" % common.scrub(str(e)))
        return 3
    say("exit=%d" % rc)
    return rc


if __name__ == "__main__":
    sys.exit(main())
