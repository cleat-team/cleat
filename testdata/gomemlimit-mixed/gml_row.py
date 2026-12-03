#!/usr/bin/env python3
"""One measurement row for cleat#4395: a fresh PostgreSQL + worker pair, one load, readings, one JSON line per reading appended to raw.jsonl.

    gml_row.py --load LOAD --limit unset|<N>MiB --label LABEL [--rep N] [--compile child|inproc] [--k K] [--out raw.jsonl]
    LOAD: kp-empty | kp-compile | mixed | bigheap | softcross

Exit: 0 the row ran (its own status says ok/failed/killed), 2 UNMEASURED (a precondition or safety gate refused; a row with status=unmeasured is
still appended). It never touches a container whose name does not start with NAME_PREFIX, and removes its own on every exit path.
GOMEMLIMIT is set only in the environment of the measured container, from --limit. Nothing here changes the worker, the chart or the Dockerfile.
"""
import argparse
import base64
import concurrent.futures as cf
import json
import os
import re
import secrets
import signal
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import gml_parse as gp  # noqa: E402

NAME_PREFIX = "cleat-cleat-4395-gomemlimit-mixed-load-measurement"
G = os.path.join(os.environ.get("TMPDIR", "/tmp"), "gml")
TENANT = "00000000-0000-0000-0000-000000000000"
MIB = 1 << 20


def sh(cmd, timeout=60, check=False, input_=None):
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, input=input_)
    if check and p.returncode != 0:
        raise RuntimeError("%s failed (%d): %s" % (cmd[:3], p.returncode, p.stderr.strip()[-300:]))
    return p


def now():
    return time.time()


def utc(t=None):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t if t is not None else now()))


class Refuse(Exception):
    """A gate refused: the row is UNMEASURED (exit 2)."""


# ------------------------------------------------------------------ host gates
def avail_gib():
    p = sh(["df", "-k", "/System/Volumes/Data"])
    return int(p.stdout.splitlines()[1].split()[3]) / 1048576.0


def host_readings():
    r = {"disk_free_gib": round(avail_gib(), 2)}
    vs = sh(["vm_stat"]).stdout
    m = re.search(r"page size of (\d+) bytes", vs)
    ps = int(m.group(1)) if m else 16384
    pg = {k: int(v) for k, v in re.findall(r"Pages ([a-z ]+):\s+(\d+)\.", vs)}
    avail = sum(pg.get(k, 0) for k in ("free", "inactive", "speculative", "purgeable")) * ps
    r["host_avail_mib"] = round(avail / MIB)
    lv = sh(["sysctl", "-n", "kern.memorystatus_vm_pressure_level"]).stdout.strip()
    r["host_pressure_level"] = int(lv) if lv.isdigit() else None
    sw = re.search(r"used = ([\d.]+)M", sh(["sysctl", "-n", "vm.swapusage"]).stdout)
    r["swap_used_mib"] = float(sw.group(1)) if sw else None
    r["load_avg_1m"] = float(sh(["sysctl", "-n", "vm.loadavg"]).stdout.strip("{} \n").split()[0])
    return r


def swap_baseline():
    f = os.path.join(G, "swap-baseline")
    if not os.path.exists(f):
        open(f, "w").write(str(host_readings()["swap_used_mib"]))
    return float(open(f).read())


def gate(reading, midrow=False):
    if reading["disk_free_gib"] < 55:
        raise Refuse("disk gate: %.1f GiB free, need 55" % reading["disk_free_gib"])
    if reading["host_avail_mib"] < 3 * 1024:
        raise Refuse("host available memory %d MiB < 3 GiB" % reading["host_avail_mib"])
    if reading["host_pressure_level"] is not None and reading["host_pressure_level"] >= (4 if midrow else 2):
        raise Refuse("kern.memorystatus_vm_pressure_level=%s" % reading["host_pressure_level"])
    if reading["swap_used_mib"] is not None and reading["swap_used_mib"] - swap_baseline() > 1024:
        raise Refuse("swap grew by more than 1 GiB over the phase-start reading")


def other_containers():
    names = sh(["docker", "ps", "--format", "{{.Names}}\t{{.Image}}"]).stdout.splitlines()
    own = [n for n in names if n.startswith(NAME_PREFIX)]
    other = [n for n in names if not n.startswith(NAME_PREFIX)]
    pg = [n for n in other if "\tpostgres" in n]
    return own, len(other), len(pg)


# ------------------------------------------------------------------ http
def http(method, url, key=None, body=None, timeout=30):
    data = None
    h = {}
    if body is not None:
        data = json.dumps(body).encode()
        h["Content-Type"] = "application/json"
    if key:
        h["Authorization"] = "Bearer " + key
    req = urllib.request.Request(url, data=data, method=method, headers=h)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read()
            code = r.status
    except urllib.error.HTTPError as e:
        raw, code = e.read(), e.code
    except Exception as e:  # noqa: BLE001
        return 0, str(e)
    try:
        return code, json.loads(raw) if raw else None
    except ValueError:
        return code, raw.decode(errors="replace")


class Row:
    def __init__(self, a):
        self.a = a
        self.rand = secrets.token_hex(3)
        self.net = "%s-net-%s" % (NAME_PREFIX, self.rand)
        self.pg = "%s-pg-%s" % (NAME_PREFIX, self.rand)
        self.wk = "%s-wk-%s" % (NAME_PREFIX, self.rand)
        self.pw = secrets.token_hex(12)
        self.image = open(os.path.join(G, "image-tag")).read().strip()
        self.rows = []          # lines for raw.jsonl
        self.samples = []       # sampler readings
        self.stop = threading.Event()
        self.abort = None
        self.summ = {}
        self.t0 = now()
        self.key = None

    # ---- identity
    def ident(self, phase):
        a = self.a
        lim = None if a.limit == "unset" else int(a.limit.replace("MiB", ""))
        return {"utc": utc(), "base_sha": self.sha, "image_id": self.image_id, "image_digest": self.image_digest, "row": a.label, "load": a.load,
                "limit_label": a.limit_label or a.limit, "gomemlimit_mib": lim, "rep": a.rep, "compile_mode": a.compile, "concurrency": 10,
                "extra_flags": self.extra, "phase": phase}

    def emit(self, phase, **kw):
        d = self.ident(phase)
        d.update(kw)
        self.rows.append(d)
        return d

    # ---- containers
    def up(self):
        own, _, _ = other_containers()
        if own:
            raise Refuse("another container of this task is running (never two runs at once): %d" % len(own))
        sh(["docker", "network", "create", self.net], check=True)
        sh(["docker", "run", "-d", "--name", self.pg, "--network", self.net, "--memory", "1g", "-e", "POSTGRES_USER=cleat", "-e", "POSTGRES_DB=cleat",
            "-e", "POSTGRES_PASSWORD=" + self.pw, "-p", "127.0.0.1::5432", "postgres:16"], check=True)
        t = now() + 60
        while now() < t:
            if sh(["docker", "exec", self.pg, "pg_isready", "-h", "127.0.0.1", "-U", "cleat", "-d", "cleat"]).returncode == 0:
                break
            time.sleep(1)
        else:
            raise Refuse("postgres not ready after 60 s")
        self.dsn = "postgres://cleat:%s@%s:5432/cleat?sslmode=disable" % (self.pw, self.pg)
        mg = sh(["docker", "run", "--rm", "--network", self.net, self.image, "--migrate-only", "--db", self.dsn], timeout=180)
        if mg.returncode != 0:
            raise RuntimeError("migrate-only failed: " + (mg.stdout + mg.stderr)[-300:].replace(self.pw, "***"))
        self.psql("ALTER ROLE cleat_app LOGIN PASSWORD '%s'" % self.pw)
        out = sh(["docker", "run", "--rm", "--network", self.net, self.image, "--db", self.dsn, "--generate-api-key", TENANT], timeout=60)
        m = re.search(r"Key:\s+(\S+)", out.stdout)
        if not m:
            raise RuntimeError("no api key minted: " + (out.stdout + out.stderr)[-200:].replace(self.pw, "***"))
        self.key = m.group(1)
        self.app_dsn = "postgres://cleat_app:%s@%s:5432/cleat?sslmode=disable" % (self.pw, self.pg)
        env = ["-e", "GODEBUG=gctrace=1"]
        if self.a.limit != "unset":
            env += ["-e", "GOMEMLIMIT=" + self.a.limit]
        extra = ["--rate-limit", "0"]
        if self.a.compile == "inproc":
            extra += ["--component-precompile=false"]
        if self.a.load == "softcross":
            extra += ["--resident-window-floor", "280s"]
        self.extra = " ".join(extra[2:]) or None
        sh(["docker", "run", "-d", "--name", self.wk, "--network", self.net, "--memory", "2g", "--memory-swap", "2g", "--platform", "linux/arm64",
            "-p", "127.0.0.1::8080", "-p", "127.0.0.1::6060"] + env + [self.image, "--db", self.app_dsn, "--api-addr", ":8080", "--pprof-addr", ":6060"]
           + extra, check=True)
        self.api = "http://127.0.0.1:" + self.port("8080")
        self.pprof = "http://127.0.0.1:" + self.port("6060")
        t = now() + 90
        while now() < t:
            c, _ = http("GET", self.api + "/metrics", timeout=3)
            if c == 200:
                break
            if sh(["docker", "inspect", "-f", "{{.State.Running}}", self.wk]).stdout.strip() != "true":
                raise RuntimeError("worker exited at start: " + sh(["docker", "logs", "--tail", "15", self.wk]).stderr[-600:])
            time.sleep(1)
        else:
            raise RuntimeError("worker /metrics not up after 90 s")
        ins = sh(["docker", "inspect", "-f", "{{.State.StartedAt}}|{{.Image}}", self.wk]).stdout.strip()
        started, _ = ins.split("|")
        self.proc_start = time.mktime(time.strptime(started[:19], "%Y-%m-%dT%H:%M:%S")) - time.timezone
        self.proc_start = self.proc_start + 0.0  # container start; gctrace '@Ts' is seconds from process start (within ~0.1 s)

    def port(self, p):
        o = sh(["docker", "port", self.wk, p + "/tcp"]).stdout.split()
        if not o:
            lg = sh(["docker", "logs", "--tail", "12", self.wk])
            raise RuntimeError("worker has no port %s (exited?): %s" % (p, (lg.stdout + lg.stderr)[-500:].replace(self.pw, "***")))
        return o[0].rsplit(":", 1)[1]

    def down(self):
        for n in (self.wk, self.pg):
            sh(["docker", "rm", "-f", "-v", n])
        sh(["docker", "network", "rm", self.net])

    # ---- readings
    def read(self):
        cmd = ("cat /proc/1/status; echo =MC; cat /sys/fs/cgroup/memory.current; echo =MP; cat /sys/fs/cgroup/memory.peak; echo =MM; "
               "cat /sys/fs/cgroup/memory.max; echo =ME; cat /sys/fs/cgroup/memory.events; echo =MS; cat /sys/fs/cgroup/memory.stat; echo =CS; "
               "cat /sys/fs/cgroup/cpu.stat")
        p = sh(["docker", "exec", self.wk, "sh", "-c", cmd], timeout=20)
        if p.returncode != 0:
            raise RuntimeError("docker exec failed: " + p.stderr[-200:])
        parts = re.split(r"\n=(?:MC|MP|MM|ME|MS|CS)\n", p.stdout)
        st = gp.parse_status(parts[0])
        ev = gp.parse_kv(parts[4])
        ms = gp.parse_kv(parts[5])
        cs = gp.parse_kv(parts[6])
        cur = int(parts[1].strip())
        mx = int(parts[3].strip()) if parts[3].strip().isdigit() else None
        r = dict(st)
        r.update({"t": now(), "cg_current": cur, "cg_peak": int(parts[2].strip()), "cg_max": mx, "oom": ev.get("oom"), "oom_kill": ev.get("oom_kill"),
                  "cg_anon": ms.get("anon"), "cg_file": ms.get("file"), "cg_inactive_file": ms.get("inactive_file"), "cg_kernel": ms.get("kernel"),
                  "cg_sock": ms.get("sock"), "cg_shmem": ms.get("shmem"), "cpu_usec": cs.get("usage_usec")})
        r["cg_ws"] = cur - (ms.get("inactive_file") or 0)
        r["ws_ratio"] = r["cg_ws"] / mx if mx else None
        r["other_anon_kib"] = (ms.get("anon", 0) // 1024) - st["rss_anon_kib"]
        c, body = http("GET", self.pprof + "/debug/pprof/heap?debug=1", timeout=15)
        if c == 200 and isinstance(body, str):
            h = gp.parse_heap_trailer(body)
            r.update({"heap_sys": h["HeapSys"], "heap_inuse": h["HeapInuse"], "heap_released": h["HeapReleased"], "heap_alloc": h.get("Alloc"),
                      "stack_inuse": h.get("StackInuse"), "stack_sys": h["StackSys"], "sys": h["Sys"], "num_gc": h["NumGC"]})
            r.update(gp.split(st["rss_anon_kib"], h))
        c, mt = http("GET", self.api + "/metrics", timeout=10)
        if c == 200 and isinstance(mt, str):
            m = gp.parse_metrics(mt)
            r["resident_runs"] = gp.metric_sum(m, "cleat_resident_runs")
            r["charged_mib"] = (gp.metric_sum(m, "cleat_resident_memory_charged_bytes") or 0) / MIB if gp.metric_sum(m, "cleat_resident_memory_charged_bytes") is not None else None
            b = gp.metric_sum(m, "cleat_resident_memory_budget_bytes")
            r["budget_mib"] = b / MIB if b is not None else None
            r["pressure"] = gp.metric_sum(m, "cleat_memory_pressure")
            r["conc_limit"] = gp.metric_sum(m, "cleat_concurrency_limit")
            r["refusals"] = {re.search(r'reason="([^"]*)"', k).group(1): v for k, v in m.items() if k.startswith("cleat_resident_refusals_total{") and 'reason="' in k}
            r["refusals_pressure"] = r["refusals"].get("pressure", 0.0)
            r["compile_refused"] = sum(v for k, v in m.items() if k.startswith("cleat_workflow_releases_total") and "component_compile_refused" in k)
            r["precompile_fallbacks"] = gp.metric_sum(m, "cleat_component_precompile_fallbacks_total")
        r["raw_heap"] = body if (c == 200 and isinstance(body, str) and False) else None
        return r

    def sampler(self):
        last_host = 0
        while not self.stop.is_set():
            try:
                s = self.read()
                self.samples.append(s)
                if now() - last_host > 10:
                    last_host = now()
                    hr = host_readings()
                    if hr["disk_free_gib"] < 50:
                        self.abort = "disk below 50 GiB"
                    try:
                        gate(hr, midrow=True)  # a row already running tears down only at level 4 (critical); starting needs level < 2
                    except Refuse as e:
                        self.abort = str(e)
            except Exception as e:  # noqa: BLE001
                self.samples.append({"t": now(), "error": str(e)[:200]})
            self.stop.wait(2.0)

    def last_sample(self, wait=6.0):
        t = now()
        while now() - t < wait:
            for s in reversed(self.samples):
                if "error" not in s and s["t"] > t:
                    return s
            time.sleep(0.3)
        return self.read()

    def spot(self, phase, **kw):
        r = self.read()
        d = self.emit(phase, **{k: v for k, v in r.items() if k != "raw_heap"})
        d.update(kw)
        return r

    # ---- api
    def deploy(self, name, path):
        b = open(path, "rb").read()
        c, body = http("POST", self.api + "/api/definitions", self.key, {"name": name, "wasm_bytes_base64": base64.b64encode(b).decode()}, timeout=120)
        if c not in (200, 201):
            raise RuntimeError("deploy %s answered %s: %s" % (name, c, str(body)[:200]))

    def start(self, name, inp, entry=None):
        body = {"input": inp}
        if entry:
            body["entry_point"] = entry
        for _ in range(5):
            c, r = http("POST", "%s/api/workflows/%s/start" % (self.api, name), self.key, body, timeout=60)
            if c == 429:
                time.sleep(1)
                continue
            break
        if c not in (200, 201) or not isinstance(r, dict) or not r.get("id"):
            raise RuntimeError("start %s answered %s: %s" % (name, c, str(r)[:200]))
        return r["id"]

    def psql(self, q):
        p = sh(["docker", "exec", self.pg, "psql", "-U", "cleat", "-d", "cleat", "-At", "-F", "|", "-c", q], timeout=30)
        return p.stdout.strip()

    def done_count(self, defname):
        o = self.psql("SELECT count(*) FROM workflow_payloads WHERE def_name='%s' AND completed_at IS NOT NULL" % defname)
        return int(o) if o.isdigit() else -1

    def wait_for(self, what, pred, bound):
        t = now() + bound
        while now() < t:
            if self.abort:
                raise Refuse(self.abort)
            v = pred()
            if v:
                return v
            time.sleep(1)
        print("TIMEOUT after %ds waiting for: %s" % (bound, what), flush=True)
        return None

    def completed_times(self, defname):
        o = self.psql("SELECT extract(epoch FROM completed_at) FROM workflow_payloads WHERE def_name='%s' AND completed_at IS NOT NULL" % defname)
        return [float(x) for x in o.splitlines() if x]

    def failed_count(self, defname):
        o = self.psql("SELECT count(*) FROM workflow_payloads WHERE def_name='%s' AND error_msg IS NOT NULL AND error_msg <> ''" % defname)
        return int(o) if o.isdigit() else -1

    # ---- aggregation
    def window(self, t0, t1):
        return [s for s in self.samples if "error" not in s and t0 <= s["t"] <= t1]

    def during(self, t0, t1, phase="during"):
        w = self.window(t0, t1)
        if not w:
            return {}
        gi = max(w, key=lambda s: s.get("go_inuse_mib", 0))
        gh = max(w, key=lambda s: s.get("go_held_mib", 0))
        ra = max(w, key=lambda s: s["rss_anon_kib"])
        d = {"n_samples": len(w), "max_go_inuse_mib": gi.get("go_inuse_mib"), "max_go_inuse_rss_anon_mib": gi["rss_anon_kib"] / 1024, "max_go_inuse_ws_mib": gi["cg_ws"] / MIB,
             "max_go_held_mib": gh.get("go_held_mib"), "max_go_held_rss_anon_mib": gh["rss_anon_kib"] / 1024,
             "max_rss_anon_mib": ra["rss_anon_kib"] / 1024, "max_rss_anon_go_inuse_mib": ra.get("go_inuse_mib"), "max_rss_anon_go_held_mib": ra.get("go_held_mib"),
             "max_rss_anon_nongo_low_mib": ra.get("nongo_low_mib"), "max_rss_anon_nongo_high_mib": ra.get("nongo_high_mib"),
             "max_cg_anon_mib": max((s["cg_anon"] or 0) for s in w) / MIB, "max_other_anon_mib": max(s["other_anon_kib"] for s in w) / 1024,
             "max_ws_ratio": max((s["ws_ratio"] or 0) for s in w), "max_pressure": max((s.get("pressure") or 0) for s in w),
             "min_conc_limit": min((s["conc_limit"] for s in w if s.get("conc_limit") is not None), default=None),
             "share_ws_ge_080": sum(1 for s in w if (s["ws_ratio"] or 0) >= 0.80) / len(w),
             "refusals_pressure_delta": (w[-1].get("refusals_pressure") or 0) - (w[0].get("refusals_pressure") or 0),
             "max_held_runs": max((s.get("resident_runs") or 0) for s in w)}
        self.emit(phase, **d)
        return d

    def gc(self, t0, t1):
        logs = sh(["docker", "logs", self.wk], timeout=60)
        lines = (logs.stdout + "\n" + logs.stderr).splitlines()
        ev = gp.parse_gctrace(lines)
        P = next((e["P"] for e in reversed(ev) if e["P"]), None)
        return gp.gc_window(ev, t0 - self.proc_start, t1 - self.proc_start, P), ev, lines

    # ---- loads
    def run_load(self):
        a = self.a
        self.emit("empty-note")  # identity only
        self.rows.pop()
        empties = []
        for i in range(3):
            empties.append(self.spot("empty"))
            time.sleep(3)
        threading.Thread(target=self.sampler, daemon=True).start()
        getattr(self, "load_" + a.load.replace("-", "_"))()

    def loaded_readings(self, n=3, gap=20):
        out = []
        for i in range(n):
            out.append(self.spot("loaded-%d" % (i + 1)))
            if i < n - 1:
                time.sleep(gap)
        return out

    def idle_minute(self):
        t0 = now()
        time.sleep(60)
        t1 = now()
        r = self.spot("idle-end")
        try:
            w, _, _ = self.gc(t0, t1)
            self.summ["gc_cycles_idle_min"] = w["gc_cycles_window"]
            self.summ["gc_cpu_share_idle"] = w["gc_cpu_share"]
        except gp.Unmeasured as e:
            self.summ["gc_cycles_idle_min"] = None
            self.summ["gc_note"] = str(e)
        return r

    def load_kp_empty(self):
        time.sleep(6)
        self.loaded_readings(3, 5)
        e = [r for r in self.rows if r["phase"] == "empty"][-1]
        cur = e["cg_current"]
        rhs = (e["cg_anon"] or 0) + (e["cg_file"] or 0) + (e["cg_kernel"] or 0) + (e["cg_sock"] or 0)
        tol = max(5 * MIB, 0.05 * cur)
        self.summ.update({"cg_current_mib": cur / MIB, "cg_sum_anon_file_kernel_sock_mib": rhs / MIB, "cg_agreement_tol_mib": tol / MIB,
                          "cg_agrees": abs(cur - rhs) <= tol, "rss_anon_mib": e["rss_anon_kib"] / 1024, "cg_anon_mib": (e["cg_anon"] or 0) / MIB})

    def load_kp_compile(self):
        self.deploy("heldpy", os.path.join(G, "py/out/heldpy.wasm"))
        self.spot("after-deploy")
        base = [r for r in self.rows if r["phase"] == "empty"][0]  # read before the deploy: the 19 MB upload inflates RssAnon
        t0 = now()
        self.start("heldpy", {"hold": False}, "heldpy")
        ok = self.wait_for("the heldpy run to complete (the Python compile)", lambda: self.done_count("heldpy") >= 1, 300)
        t1 = now()
        self.summ["compile_window_s"] = t1 - t0
        d = self.during(t0, t1)
        self.loaded_readings(3, 10)
        self.summ.update({"baseline_rss_anon_mib": base["rss_anon_kib"] / 1024, "peak_delta_rss_anon_mib": d.get("max_rss_anon_mib", 0) - base["rss_anon_kib"] / 1024,
                          "runs_completed": self.done_count("heldpy"), "runs_failed": self.failed_count("heldpy")})
        if not ok:
            self.summ["status"], self.summ["reason"] = "failed", "heldpy run did not complete in 300 s"

    def load_mixed(self):
        self.deploy("idleheld", os.path.join(G, "wasm/idleheld/main.wasm"))
        self.deploy("heldpy", os.path.join(G, "py/out/heldpy.wasm"))
        self.deploy("gmlhello", os.path.join(G, "wasm/hello/hello.wasm"))
        self.spot("empty-post-deploy")
        t0 = now()
        self.summ["t_first_req"] = t0
        ids = []
        for i in range(10):
            ids.append(self.start("heldpy", {"hold": True}, "heldpy"))
        ids.append(self.start("heldpy", {"hold": False}, "heldpy"))
        for i in range(12):
            ids.append(self.start("idleheld", {"hold_mib": 0, "wait_s": 8}, "idle_held"))
        with cf.ThreadPoolExecutor(16) as ex:
            list(ex.map(lambda i: self.start("gmlhello", {"name": "w%d" % i}, "greet"), range(1000)))
        t_last = now()
        self.summ["t_last_req"], self.summ["issue_s"] = t_last, t_last - t0
        got = self.wait_for("1000 gmlhello runs to complete", lambda: self.done_count("gmlhello") >= 1000, 300)
        t1 = now()
        self.summ["burst_done"], self.summ["burst_total"], self.summ["burst_s"] = self.done_count("gmlhello"), 1000, t1 - t0
        try:
            self.summ["burst_core_s"] = gp.burst_core(self.completed_times("gmlhello"))
            self.summ["driver_bound"] = gp.driver_bound(self.summ["issue_s"], self.summ["burst_core_s"])
        except gp.Unmeasured as e:
            self.summ["burst_core_s"], self.summ["reason"] = None, str(e)
        pc = self.completed_times("heldpy")
        self.summ["compile_window_s"] = (min(pc) - t0) if pc else None
        d = self.during(t0, t1)
        try:
            w, _, _ = self.gc(t0, t1)
            self.summ.update({"gc_cycles_during": w["gc_cycles_window"], "gc_cpu_share_during": w["gc_cpu_share"], "gc_cpu_share_with_idle_during": w["gc_cpu_share_with_idle"]})
        except gp.Unmeasured as e:
            self.summ["gc_note"] = str(e)
        lr = self.loaded_readings(3, 20)
        held = [(gp.solve_held(r.get("resident_runs"), r.get("charged_mib"))) for r in lr]
        self.summ["held_go_max"] = max((h["held_go"] for h in held if isinstance(h["held_go"], int)), default=None)
        self.summ["held_py_max"] = max((h["held_py"] for h in held if isinstance(h["held_py"], int)), default=None)
        self.summ["held_solves"] = held
        self.summ["runs_completed"] = self.done_count("gmlhello") + self.done_count("heldpy") + self.done_count("idleheld")
        self.summ["runs_failed"] = self.failed_count("gmlhello") + self.failed_count("heldpy") + self.failed_count("idleheld")
        if not got:
            self.summ["status"], self.summ["reason"] = "failed", "burst did not complete 1000 in 300 s (done=%s)" % self.summ["burst_done"]
        self.idle_minute()

    def load_bigheap(self):
        k = self.a.k
        self.deploy("longhist", os.path.join(G, "wasm/longhist/main.wasm"))
        self.spot("empty-post-deploy")
        ids = [self.start("longhist", {"k": k, "kib": int(os.environ.get("GML_KIB", "1024"))}, "long_hist") for _ in range(10)]

        def suspended():
            # A suspended run is a lease with status 'ready', no worker assigned and a wake time well in the future (the 10 min signal wait).
            o = self.psql("SELECT count(*) FROM workflow_leases l JOIN workflow_payloads p ON p.id = l.id WHERE p.def_name='longhist' AND l.status='ready' "
                          "AND l.assigned_to IS NULL AND l.next_wake_at > now() + interval '1 minute'")
            n = int(o) if o.isdigit() else -1
            self.summ["suspended_seen"] = n
            self.summ["statuses_seen"] = {"suspended_by_lease": n}
            return n == len(ids)
        _errq = lambda: self.psql("SELECT right(error_msg,260) FROM workflow_payloads WHERE def_name='longhist' AND error_msg IS NOT NULL LIMIT 1")
        if not self.wait_for("10 longhist runs to be suspended", suspended, int(os.environ.get("GML_SUSPEND_BOUND", "300"))):
            self.summ["status"], self.summ["reason"] = "failed", "not all 10 suspended in 300 s (statuses %s) first error: %s" % (self.summ.get("statuses_seen"), _errq())
            return
        pre = self.spot("loaded-pre-signal")
        t0 = now()
        for i in ids:
            http("POST", "%s/api/workflows/%s/signal" % (self.api, i), self.key, {"signal_name": "go", "payload": ""}, timeout=30)
        done = self.wait_for("10 longhist runs to complete after the signal", lambda: self.done_count("longhist") >= 10, 300)
        t1 = now()
        self.summ["resume_s"] = t1 - t0
        ct = self.completed_times("longhist")
        self.summ["resume_core_s"] = (max(ct) - min(ct)) if len(ct) >= 2 else None
        self.summ["step_timeout"] = not done
        self.during(t0, t1)
        try:
            w, _, _ = self.gc(t0, t1)
            self.summ.update({"gc_cycles_during": w["gc_cycles_window"], "gc_cpu_share_during": w["gc_cpu_share"], "gc_cpu_share_with_idle_during": w["gc_cpu_share_with_idle"]})
        except gp.Unmeasured as e:
            self.summ["gc_note"] = str(e)
        self.loaded_readings(3, 10)
        self.summ["runs_completed"], self.summ["runs_failed"] = self.done_count("longhist"), self.failed_count("longhist")
        self.summ["k"] = k
        if not done:
            self.summ["status"], self.summ["reason"] = "failed", "%d of 10 completed in 300 s" % self.summ["runs_completed"]
        # the sample with the largest HeapInuse, saved for pprof attribution
        c, body = http("GET", self.pprof + "/debug/pprof/heap", timeout=30)

    def load_softcross(self):
        self.deploy("idleheld", os.path.join(G, "wasm/idleheld/main.wasm"))
        self.deploy("gmlhello", os.path.join(G, "wasm/hello/hello.wasm"))
        self.spot("empty-post-deploy")
        t0 = now()
        self.summ["t_first_req"] = t0
        started = held = 0
        sizes = []
        reason = None
        while started < 17:
            s = self.last_sample()
            ratio = s["ws_ratio"]
            if ratio >= 0.82:
                reason = "ratio %.3f >= 0.82" % ratio
                break
            if ratio >= 0.90:
                reason = "ratio >= 0.90 hard stop"
                break
            mx = s["cg_max"] / MIB
            gap = (0.84 * mx - s["cg_ws"] / MIB)
            step = max(32, min(200, int(-(-gap // (17 - started)))))
            step = min(step, int(0.93 * mx - s["cg_ws"] / MIB))
            if step < 16:
                reason = "no room for a step below 0.93"
                break
            r0, f0 = s.get("resident_runs") or 0, s.get("refusals") or {}
            self.start("idleheld", {"hold_mib": step, "wait_s": 270}, "idle_held")
            started += 1
            sizes.append(step)
            ok = self.wait_for("the run to be held or refused", lambda: ((lambda x: (x.get("resident_runs") or 0) > r0 or sum((x.get("refusals") or {}).values()) > sum(f0.values()))(self.last_sample(3))), 30)
            s2 = self.last_sample(3)
            if (s2.get("resident_runs") or 0) > r0:
                held += 1
            else:
                reason = "first refusal or no hold: refusals=%s" % s2.get("refusals")
                break
        self.summ.update({"runs_started": started, "runs_held": held, "step_mib": sizes, "stop_reason": reason, "wait_deadline_utc": utc(t0 + 270)})
        tb = now()
        with cf.ThreadPoolExecutor(16) as ex:
            list(ex.map(lambda i: self.start("gmlhello", {"name": "w%d" % i}, "greet"), range(1000)))
        self.summ["t_last_req"] = now()
        self.summ["issue_s"] = self.summ["t_last_req"] - tb
        got = self.wait_for("1000 gmlhello runs to complete", lambda: self.done_count("gmlhello") >= 1000, 120)
        t1 = now()
        self.summ["burst_done"], self.summ["burst_total"], self.summ["burst_s"] = self.done_count("gmlhello"), 1000, t1 - tb
        try:
            self.summ["burst_core_s"] = gp.burst_core(self.completed_times("gmlhello"))
        except gp.Unmeasured:
            self.summ["burst_core_s"] = None
        self.during(tb, t1, "during")
        self.summ["window_ok_before_255s"] = (now() - t0) < 255
        self.loaded_readings(3, 15)
        self.summ["window_ok"] = (now() - t0) < 255
        self.summ["runs_completed"], self.summ["runs_failed"] = self.done_count("gmlhello"), self.failed_count("gmlhello")
        if not got:
            self.summ["status"], self.summ["reason"] = "failed", "burst did not complete in 120 s"

    # ---- finish
    def finish(self, status, reason):
        a = self.a
        self.stop.set()
        time.sleep(0.5)
        S = self.summ
        w = [s for s in self.samples if "error" not in s]
        loaded = [r for r in self.rows if r["phase"].startswith("loaded-") and "rss_anon_kib" in r]
        last = w[-1] if w else {}
        summ = {"load": a.load}
        if loaded:
            def mm(k, f=lambda x: x):
                v = [f(r[k]) for r in loaded if r.get(k) is not None]
                return (min(v), max(v)) if v else (None, None)
            for k, nm, f in (("rss_anon_kib", "rss_anon_loaded_mib", lambda x: x / 1024), ("go_inuse_mib", "go_inuse_loaded_mib", lambda x: x),
                             ("go_held_mib", "go_held_loaded_mib", lambda x: x), ("nongo_low_mib", "nongo_low_loaded_mib", lambda x: x),
                             ("nongo_high_mib", "nongo_high_loaded_mib", lambda x: x), ("cg_current", "cg_current_loaded_mib", lambda x: x / MIB)):
                lo, hi = mm(k, f)
                summ[nm + "_min"], summ[nm] = lo, hi
        d = [r for r in self.rows if r["phase"] == "during"]
        if d:
            for k in ("max_rss_anon_mib", "max_go_inuse_mib", "max_go_held_mib", "max_ws_ratio", "max_pressure", "min_conc_limit", "share_ws_ge_080",
                      "refusals_pressure_delta", "max_other_anon_mib", "max_cg_anon_mib"):
                summ[k] = d[-1].get(k)
        if w:
            summ["cg_peak_mib"] = max(s["cg_peak"] for s in w) / MIB
            summ["oom_kill"] = last.get("oom_kill")
            summ["oom"] = last.get("oom")
            summ["threads_max"] = max(s["threads"] for s in w)
            summ["max_ws_ratio_all"] = max((s["ws_ratio"] or 0) for s in w)
            summ["soft_crossed"] = summ["max_ws_ratio_all"] >= 0.80
            summ["hard_crossed"] = summ["max_ws_ratio_all"] >= 0.95
            summ["pressure_seen"] = max((s.get("pressure") or 0) for s in w) > 0
            summ["worker_cpu_s"] = ((last.get("cpu_usec") or 0) - (w[0].get("cpu_usec") or 0)) / 1e6
            summ["budget_mib"] = next((s.get("budget_mib") for s in w if s.get("budget_mib")), None)
            summ["refusals"] = last.get("refusals")
        logs = sh(["docker", "logs", self.wk], timeout=60)
        text = logs.stdout + "\n" + logs.stderr
        summ["log_floor"] = "concurrency to its floor of 1" in text
        summ["log_hard"] = "memory pressure at the hard limit" in text
        cl = [gp.parse_compile_line(l) for l in text.splitlines() if "child_max_rss_kib" in l]
        summ["compiles_seen"] = len(cl)
        if cl:
            summ.update(cl[0])
        gl = gp.parse_gctrace(text.splitlines())
        summ["gctrace_pct_cumulative"] = gl[-1]["pct"] if gl else None
        summ["gc_cycles_total"] = gl[-1]["n"] if gl else 0
        insp = sh(["docker", "inspect", "-f", "{{.State.OOMKilled}}|{{.State.Running}}|{{.State.ExitCode}}", self.wk]).stdout.strip()
        summ["container_state"] = insp
        if insp.startswith("true") or (summ.get("oom_kill") or 0) > 0:
            status, reason = "killed", (reason or "") + " oom_kill=%s docker_oom=%s" % (summ.get("oom_kill"), insp)
        if S.get("status") and status == "ok":
            status, reason = S["status"], S.get("reason")
        summ.update({k: v for k, v in S.items() if k not in ("status", "reason")})
        summ.update({"status": status, "reason": reason, "row_wall_s": now() - self.t0, "samples": len(w), "sample_errors": len(self.samples) - len(w)})
        self.emit("summary", **summ)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--load", required=True, choices=["kp-empty", "kp-compile", "mixed", "bigheap", "softcross"])
    ap.add_argument("--limit", default="unset")
    ap.add_argument("--label", required=True)
    ap.add_argument("--limit-label", default=None)
    ap.add_argument("--rep", type=int, default=1)
    ap.add_argument("--compile", default="child", choices=["child", "inproc"])
    ap.add_argument("--k", type=int, default=0)
    ap.add_argument("--out", required=True)
    ap.add_argument("--gate-only", action="store_true", help="read the host gates and exit 0 (open) or 2 (closed, reason printed); writes nothing")
    a = ap.parse_args()
    if a.gate_only:
        try:
            hr = host_readings()
            own, n_other, n_pg = other_containers()
            gate(hr)
            if own or n_pg > 1:
                raise Refuse("own containers=%d other postgres=%d" % (len(own), n_pg))
            print("gate open", json.dumps(hr))
            return 0
        except Refuse as e:
            print("gate closed: %s" % e)
            return 2
    os.makedirs(G, exist_ok=True)
    row = Row(a)
    row.sha = sh(["git", "rev-parse", "HEAD"]).stdout.strip()
    insp = sh(["docker", "image", "inspect", "-f", "{{.Id}}|{{index .RepoDigests 0}}", "ghcr.io/cleat-team/cleat-worker:develop-" + row.sha]).stdout.strip()
    row.image_id, row.image_digest = (insp.split("|") + ["", ""])[:2]
    row.extra = None
    status, reason, rc = "ok", None, 0

    def bye(*_):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, bye)
    try:
        hr = host_readings()
        own, n_other, n_pg = other_containers()
        gate(hr)
        if n_pg > 1:
            raise Refuse("more than one other PostgreSQL container (%d): wait" % n_pg)
        hr.update({"other_containers_n": n_other, "other_pg_n": n_pg})
        row.host = hr
        row.up()
        row.emit("host", **hr)
        row.run_load()
    except Refuse as e:
        status, reason, rc = "unmeasured", "UNMEASURED: " + str(e), 2
        row.stop.set()
    except KeyboardInterrupt:
        status, reason, rc = "failed", "interrupted", 2
        row.stop.set()
    except Exception as e:  # noqa: BLE001
        import traceback
        status, reason = "failed", "%s: %s @%s" % (type(e).__name__, str(e)[:300], traceback.format_exc().splitlines()[-3].strip())
        row.stop.set()
    try:
        if row.key and rc == 0 or status == "failed":
            row.finish(status, reason)
        else:
            row.emit("summary", status=status, reason=reason, **getattr(row, "host", {}))
    except Exception as e:  # noqa: BLE001
        row.emit("summary", status="failed", reason="finish: %s: %s (earlier: %s %s)" % (type(e).__name__, e, status, reason))
    finally:
        row.down()
    with open(a.out, "a") as f:
        for r in row.rows:
            f.write(json.dumps(r, sort_keys=True, default=str) + "\n")
    s = row.rows[-1]
    print("row %s: status=%s reason=%s wall=%.0fs" % (a.label, s.get("status"), s.get("reason"), now() - row.t0))
    return rc


if __name__ == "__main__":
    sys.exit(main())
