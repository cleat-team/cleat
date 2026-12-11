#!/usr/bin/env python3
"""Step-throughput harness (cleat#4885): one WASM guest's durable-step loop through a stock cleat-worker on PostgreSQL 17.

    run.py --role headline --label H-fresh --n 5000 --runs 5      # ONE invocation in its own container
    run.py --suite                                                 # the fixed sequence of the doc, in ONE container
    run.py --self-test                                             # fixtures only, no Docker

Every invocation: a fresh database and worker, one discarded warm-up run, then --runs measured runs. A run is
classified `ok`, `unmeasured` or `failed` by the checks in classify(); the three are distinct because they send the
reader to different places. Exit: 0 every row ok, 1 a row failed (or a setup/usage failure), 2 a row unmeasured.

One PostgreSQL container of this script's own (name prefix cleat-st4885-pg-<suffix>-), removed with `docker rm -f -v`
on every exit path. One cleat-worker process at a time, started and stopped by pid; never pkill. Every wait is bounded.
The superuser password, the cleat_app password and the API key are scrubbed from everything printed or recorded.
"""
import argparse
import base64
import hashlib
import json
import math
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

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, "..", ".."))
TMP = os.path.join(os.environ.get("TMPDIR", "/tmp"), "st4885")
BIN = os.path.join(TMP, "bin")
WORKER = os.path.join(BIN, "cleat-worker")
CLEAT = os.path.join(BIN, "cleat")
RTT_HOST = os.path.join(BIN, "st-rtt")
RTT_LINUX = os.path.join(BIN, "st-rtt-linux")
TENANT = "00000000-0000-0000-0000-000000000000"


def pg_image_from(env):
    """The image under test. ST4885_PG_IMAGE overrides the default so the scheduled smoke pins a digest; the benchmark's own runs do not set it."""
    return env.get("ST4885_PG_IMAGE") or "postgres:17"


PG_IMAGE = pg_image_from(os.environ)
# Rows go to a scratch file by default, so a reader's re-run never merges into the committed rows (report.py groups by label).
# The committed rows were written with --out testdata/step-throughput/raw.jsonl.
DEFAULT_OUT = os.path.join(TMP, "raw.jsonl")
COMMITTED_OUT = os.path.join(HERE, "raw.jsonl")
HARNESS_PATHS = ["testdata/step-throughput/guest", "testdata/step-throughput/rtt", "testdata/step-throughput/run.py"]

# P4a: the worker log lines that say a run took a path other than the stock per-step flush, or that an event write failed.
# Each text is pasted from its source line (READ at the head the doc names); a line matches on the FULL text.
P4A_BATCH = "adaptive flusher entered batch mode"
P4A_BATCH_EXIT = "adaptive flusher exited batch mode"
P4A_WRITE = [
    "retrying event flush",
    "event write failed; suspending the run with a backoff",
    "event write failed and the failure could not be counted; the retry is not bounded for this run",
    "event writes failed on too many consecutive segments; failing the run",
    "recorded event could not be written; stopping the run at its next host call",
]
COMPACTION_LOG = ["compact completed", "compact skipped", "compaction error", "compaction: "]
CHECK_ORDER = ["P0", "P4a", "P4b", "P2", "P1", "P3a", "P3b", "P5", "P6"]
CAUSAL = ("P0", "P4a", "P4b")

REGISTRY = {"workers": [], "procs": [], "containers": []}
SECRETS = []


class Refuse(Exception):
    """A gate or precondition refused: UNMEASURED (exit 2)."""


class Fail(Exception):
    """The harness failed (exit 1)."""


def scrub(text):
    t = str(text)
    for s in SECRETS:
        if s:
            t = t.replace(s, "<redacted>")
    return t


def say(msg):
    print(scrub(msg), flush=True)


def now():
    return time.time()


def utc(t=None):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t if t is not None else now()))


def sh(cmd, timeout=60, env=None, inp=None):
    return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, env=env, input=inp)


# ------------------------------------------------------------------ pure parsers (self-tested)
def parse_ps_time(out):
    """`ps -o time=` : MM:SS.ss or H:MM:SS.ss -> seconds."""
    parts = out.strip().split(":")
    try:
        if len(parts) == 3:
            return int(parts[0]) * 3600 + int(parts[1]) * 60 + float(parts[2])
        if len(parts) == 2:
            return int(parts[0]) * 60 + float(parts[1])
    except ValueError:
        pass
    raise ValueError("unparseable ps time %r" % out)


def parse_cpu_stat(text):
    m = re.search(r"^usage_usec (\d+)", text, re.M)
    if not m:
        raise ValueError("no usage_usec in cpu.stat")
    return int(m.group(1)) / 1e6


def parse_loadavg(out):
    """`sysctl -n vm.loadavg` prints `{ 2.10 3.70 4.00 }`. Unreadable or non-positive is an error, never 0."""
    try:
        v = float(out.strip("{} \n").split()[0])
    except (ValueError, IndexError):
        raise ValueError("load unreadable: %r" % out)
    if v <= 0:
        raise ValueError("load unreadable: non-positive %r" % out)
    return v


def interp(series, t):
    """Linear interpolation of [(t, v), ...] at t; None if t is outside the sampled range."""
    if len(series) < 2 or t < series[0][0] or t > series[-1][0]:
        return None
    for (t0, v0), (t1, v1) in zip(series, series[1:]):
        if t0 <= t <= t1:
            return v0 if t1 == t0 else v0 + (v1 - v0) * (t - t0) / (t1 - t0)
    return None


def metric_sum(text, name):
    """('ok', sum over series) | ('absent', None) | ('unreadable', None) for text=None (a failed scrape)."""
    if text is None:
        return "unreadable", None
    total, seen = 0.0, False
    for line in text.splitlines():
        if line.startswith("#") or not line.startswith(name):
            continue
        rest = line[len(name):]
        if rest[:1] not in ("{", " "):
            continue
        try:
            total += float(line.split()[-1])
            seen = True
        except ValueError:
            pass
    return ("ok", total) if seen else ("absent", None)


def log_matches(line, text):
    """A JSON line matches when its msg EQUALS the text; a non-JSON line (the default slog text handler, which the
    adaptive flusher and the retry loop write through) matches on the full text as a substring."""
    try:
        rec = json.loads(line)
    except ValueError:
        return text in line
    if isinstance(rec, dict) and "msg" in rec:
        return rec["msg"] == text
    return text in line


def p4a_scan(lines):
    hits = {}
    for line in lines:
        for t in [P4A_BATCH] + P4A_WRITE:
            if log_matches(line, t):
                hits[t] = hits.get(t, 0) + 1
    return hits


def batch_open(lines):
    """True if the log, read in order, ends inside a batch-mode interval (an `entered` with no later `exited`)."""
    state = False
    for line in lines:
        if log_matches(line, P4A_BATCH):
            state = True
        elif log_matches(line, P4A_BATCH_EXIT):
            state = False
    return state


def settle_p5(read, clock, sleep, profile, steps, before, bound=15.0, interval=1.0):
    """Wait on the PREDICATE, not on two equal readings: the worker keeps committing (heartbeats, polls) while it lives.
    read() -> (xact_commit, tup_inserted). per_step: xact_commit delta >= steps (a weak lower bound: background commits
    help it pass). no_per_step: tup_inserted delta >= steps (lower bound), then from that same read xact delta < steps
    (an upper bound, strong: background commits only make it harder to pass)."""
    t0 = clock()
    readings = []
    while True:
        x, tup = read()
        dx, dt = x - before[0], tup - before[1]
        readings.append([round(clock() - t0, 2), x, tup])
        if profile == "per_step":
            if dx >= steps:
                return {"ok": True, "reason": None, "settle_s": round(clock() - t0, 2), "readings": readings}
        else:
            if dt >= steps:
                if dx < steps:
                    return {"ok": True, "reason": None, "settle_s": round(clock() - t0, 2), "readings": readings}
                return {"ok": False, "reason": "the flag did not take effect: xact_commit delta %d >= steps %d" % (dx, steps),
                        "settle_s": round(clock() - t0, 2), "readings": readings}
        if clock() - t0 >= bound:
            what = ("xact_commit delta %d < steps %d" % (dx, steps)) if profile == "per_step" else \
                   ("tup_inserted delta %d < steps %d" % (dt, steps))
            return {"ok": False, "reason": "%s after %ds" % (what, int(bound)), "settle_s": round(clock() - t0, 2),
                    "readings": readings}
        sleep(interval)


def classify(c):
    """Pure. c: settings_ok(bool), marker_ok(bool), p4a_hits(dict), batch_open_at_start(bool), compaction(before, after),
    after_scrape_failed(bool), run_outcome, result(dict|None), steps_expected, e2e_s, profile, p5(dict|None),
    load_before, load_after, max_load. Returns status, reason, reasons, checks, details. Order is fixed: causes (P0, P4a,
    P4b) before the consequences they explain (P2, P1, P3, P5)."""
    chk, why = {}, {}
    res = c.get("result")
    has_result = c["run_outcome"] == "done" and isinstance(res, dict)

    def put(k, ok, reason=None):
        chk[k] = "pass" if ok else "fail"
        if not ok:
            why[k] = reason

    put("P0", c["settings_ok"] and c["marker_ok"], "settings not verified or own-server marker missing")
    hits = c.get("p4a_hits") or {}
    if hits or c.get("batch_open_at_start"):
        parts = ["%s x%d" % (k, v) for k, v in sorted(hits.items())]
        if c.get("batch_open_at_start"):
            parts.append("batch mode was already open at run start")
        put("P4a", False, "worker log: " + "; ".join(parts))
    else:
        put("P4a", True)
    b, a = c["compaction"]
    if not has_result and c.get("after_scrape_failed"):
        chk["P4b"] = "n/a"
    elif b[0] != "ok" or a[0] != "ok":
        put("P4b", False, "compaction counter unreadable (before %s, after %s)" % (b[0], a[0]))
    else:
        put("P4b", b[1] == a[1], "cleat_compaction_events_deleted_total moved %s -> %s" % (b[1], a[1]))
    if not has_result:
        chk["P2"] = "n/a"
    else:
        put("P2", res.get("error") != "replayed", "the guest reported a replay: the loop measured the replay, not the steps")
    if not has_result:
        put("P1", False, "no result: %s" % c["run_outcome"])
    else:
        ok = all(k in res for k in ("steps", "first_ns", "last_ns")) and res.get("steps") == c["steps_expected"]
        put("P1", ok, "result steps %s != %s or timing fields absent (%s)" % (res.get("steps"), c["steps_expected"], res.get("error")))
    ok_t = has_result and "first_ns" in (res or {})
    if not ok_t:
        chk["P3a"] = chk["P3b"] = "n/a"
    else:
        w = (res["last_ns"] - res["first_ns"]) / 1e9
        put("P3a", 0 < w <= c["e2e_s"], "window %.3f s not in (0, e2e %.3f s]" % (w, c["e2e_s"]))
        if c["profile"] == "per_step":
            put("P3b", w >= 0.5 * c["e2e_s"], "window %.3f s < half of e2e %.3f s" % (w, c["e2e_s"]))
        else:
            chk["P3b"] = "n/a"
    p5 = c.get("p5")
    if p5 is None:
        chk["P5"] = "n/a"
    else:
        put("P5", p5["ok"], p5.get("reason"))
    try:
        lb, la = c["load_before"], c["load_after"]
        put("P6", lb <= c["max_load"] and la <= c["max_load"], "load %.2f -> %.2f exceeds max %.2f" % (lb, la, c["max_load"]))
    except (KeyError, TypeError):
        put("P6", False, "load unreadable")
    reasons = [k for k in CHECK_ORDER if chk.get(k) == "fail"]
    if not has_result and not any(k in reasons for k in CAUSAL):
        status = "failed"
    elif reasons:
        status = "unmeasured"
    else:
        status = "ok"
    reason = reasons[0] if reasons else None
    return {"status": status, "reason": reason, "reasons": reasons, "checks": chk,
            "reason_text": {k: why[k] for k in reasons}}


def quantile_ms(res, key):
    return res[key] / 1e6


# ------------------------------------------------------------------ http
def http(method, url, key=None, body=None, timeout=30, counter=None):
    h, data = {}, None
    if body is not None:
        data = json.dumps(body).encode()
        h["Content-Type"] = "application/json"
    if key:
        h["Authorization"] = "Bearer " + key
    req = urllib.request.Request(url, data=data, method=method, headers=h)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw, code = r.read(), r.status
    except urllib.error.HTTPError as e:
        raw, code = e.read(), e.code
    except Exception as e:  # noqa: BLE001
        return 0, str(e)
    if code == 429 and counter is not None:
        counter[0] += 1
    try:
        return code, json.loads(raw) if raw else None
    except ValueError:
        return code, raw.decode(errors="replace")


def metrics_text(api):
    c, body = http("GET", api + "/metrics", timeout=5)
    return body if c == 200 and isinstance(body, str) else None


# ------------------------------------------------------------------ provenance
def git(*a):
    p = sh(["git", "-C", REPO] + list(a))
    return p.stdout.strip()


def host_identity():
    out = {}
    for k in ("hw.model", "machdep.cpu.brand_string", "hw.ncpu", "hw.memsize"):
        out[k] = sh(["sysctl", "-n", k]).stdout.strip()
    out["macos"] = sh(["sw_vers", "-productVersion"]).stdout.strip()
    out["go_version"] = sh(["go", "version"]).stdout.strip()
    di = sh(["docker", "info", "--format", "{{.OperatingSystem}}|{{.Architecture}}|{{.NCPU}}|{{.MemTotal}}|{{.ServerVersion}}"]).stdout.strip().split("|")
    out["docker_runtime"] = dict(zip(("name", "architecture", "cpus", "memory_bytes", "server_version"), di))
    pins = open(os.path.join(REPO, "scripts", "wasmtime-archive.pins")).read()
    m = re.search(r"^version (\S+)", pins, re.M)
    out["wasmtime_version"] = m.group(1) if m else None
    out["wasmtime_version_source"] = "scripts/wasmtime-archive.pins"
    return out


def provenance(base=True):
    """base=False omits base_sha: the smoke is not compared with a base, and in a shallow scheduled checkout origin/develop does not exist, so
    the field would record an empty string that looks like a value."""
    return {"measured_commit": git("rev-parse", "HEAD"),
            **({"base_sha": git("merge-base", "HEAD", "origin/develop")} if base else {}),
            "guest_tree": git("rev-parse", "HEAD:testdata/step-throughput/guest"),
            "rtt_tree": git("rev-parse", "HEAD:testdata/step-throughput/rtt"),
            "run_py_blob": git("rev-parse", "HEAD:testdata/step-throughput/run.py")}


def worker_binary_info(path=None):
    """Which cleat-worker binary was tested. run.py's own checkout commit (provenance) says nothing about it: the binary can be built from
    another tree. sha256 of the file plus the vcs stamp `go build` embeds (`go version -m`); modified=true means a dirty tree built it."""
    path = path or WORKER
    info = {"path": path, "sha256": None, "vcs_revision": None, "vcs_modified": None}
    try:
        with open(path, "rb") as f:
            info["sha256"] = hashlib.sha256(f.read()).hexdigest()
        out = sh(["go", "version", "-m", path], timeout=30).stdout
        info.update(parse_vcs_stamp(out))
    except Exception as e:  # noqa: BLE001
        info["error"] = str(e)
    return info


def parse_vcs_stamp(text):
    r = re.search(r"^\s+build\s+vcs\.revision=(\S+)", text, re.M)
    m = re.search(r"^\s+build\s+vcs\.modified=(\S+)", text, re.M)
    return {"vcs_revision": r.group(1) if r else None, "vcs_modified": m.group(1) if m else None}


def harness_dirty():
    return git("status", "--porcelain", "--", *HARNESS_PATHS)


# ------------------------------------------------------------------ the container
class Container:
    def __init__(self, suffix):
        self.suffix = suffix
        self.name = "cleat-st4885-pg-%s-%s" % (suffix, secrets.token_hex(4))
        self.pw = secrets.token_hex(16)
        SECRETS.append(self.pw)
        self.created = False
        self.marker = None
        self.port = None
        self.applied = []
        self.cid = None
        self.volumes = []

    def start(self):
        prefix = "cleat-st4885-pg-%s-" % self.suffix
        names = sh(["docker", "ps", "-a", "--format", "{{.Names}}"]).stdout.split()
        clash = [n for n in names if n.startswith(prefix)]
        if clash:
            raise Refuse("a container with prefix %s exists (%d); it may belong to a concurrent run of this script" % (prefix, len(clash)))
        env = dict(os.environ, POSTGRES_PASSWORD=self.pw)  # value via the subprocess env, never in argv
        # Registered BEFORE docker run: a signal that lands while the daemon is creating the container must still reach remove(),
        # and the name is known in advance. remove() treats "no such container" as already gone.
        self.created = True
        REGISTRY["containers"].append(self)
        p = sh(["docker", "run", "-d", "--name", self.name, "-e", "POSTGRES_PASSWORD", "-p", "127.0.0.1::5432", PG_IMAGE], timeout=300, env=env)
        if p.returncode != 0:
            raise Fail("docker run failed: " + scrub(p.stderr)[-300:])
        self.cid = p.stdout.strip()
        self.volumes = sh(["docker", "inspect", "--format", "{{range .Mounts}}{{.Name}} {{end}}", self.name]).stdout.split()
        self.wait_ready()
        self.marker = "st4885_marker_" + secrets.token_hex(4)
        self.sql("CREATE DATABASE " + self.marker)
        self.check_marker()

    def wait_ready(self, bound=60):
        # -h 127.0.0.1: the image entrypoint runs a socket-only bootstrap server first and then restarts; a socket pg_isready passes against it (measured 2026-12-11).
        t = now() + bound
        while now() < t:
            self.port = sh(["docker", "port", self.name, "5432"]).stdout.strip().splitlines()[0].rsplit(":", 1)[1] \
                if sh(["docker", "port", self.name, "5432"]).returncode == 0 else None
            if sh(["docker", "exec", self.name, "pg_isready", "-h", "127.0.0.1", "-U", "postgres"]).returncode == 0 and self.port:
                return
            time.sleep(1)
        tail = sh(["docker", "logs", "--tail", "50", self.name])
        raise Fail("postgres not ready after %d s: %s" % (bound, scrub(tail.stdout + tail.stderr)[-500:]))

    def marker_ok(self):
        """True if the port this script holds reaches this script's own container (the marker database is there)."""
        try:
            return bool(self.marker) and self.sql("SELECT 1 FROM pg_database WHERE datname = '%s'" % self.marker) == "1"
        except Fail:
            return False

    def check_marker(self):
        if self.marker and self.sql("SELECT 1 FROM pg_database WHERE datname = '%s'" % self.marker) != "1":
            raise Refuse("port %s does not reach this script's container (marker database absent)" % self.port)

    def sql(self, q, db="postgres", timeout=60):
        p = sh(["docker", "exec", "-i", self.name, "psql", "-U", "postgres", "-d", db, "-At", "-F", "|", "-v", "ON_ERROR_STOP=1", "-f", "-"],
               timeout=timeout, inp=q)
        if p.returncode != 0:
            raise Fail("psql failed: " + scrub(p.stderr)[-300:])
        return p.stdout.strip()

    def dsn(self, db, user="postgres", pw=None):
        return "postgres://%s:%s@127.0.0.1:%s/%s?sslmode=disable" % (user, pw if pw is not None else self.pw, self.port, db)

    def restart(self):
        old = self.port
        p = sh(["docker", "restart", self.name], timeout=90)
        if p.returncode != 0:
            raise Fail("docker restart failed: " + scrub(p.stderr)[-300:])
        self.wait_ready()
        self.check_marker()
        return old != self.port

    def apply_settings(self, pg_args):
        """ONE mechanism for every mode: reset everything ALTER SYSTEM set, set what was asked, restart if the set changed."""
        intended = sorted(pg_args)
        self.sql("ALTER SYSTEM RESET ALL")
        for kv in intended:
            k, v = kv.split("=", 1)
            self.sql("ALTER SYSTEM SET %s = '%s'" % (k, v.replace("'", "''")))
        changed = False
        if intended != self.applied:
            changed = self.restart()
            self.applied = intended
        else:
            self.sql("SELECT pg_reload_conf()")
        rows = self.sql("SELECT name || '=' || setting FROM pg_settings WHERE sourcefile LIKE '%postgresql.auto.conf'").splitlines()
        want = sorted(kv.split("=", 1)[0] + "=" + kv.split("=", 1)[1] for kv in intended)
        ok = sorted(rows) == want
        return {"ok": ok, "auto_conf_settings": sorted(rows), "pg_port_changed": changed,
                "show_synchronous_commit": self.sql("SHOW synchronous_commit"),
                "show_shared_preload_libraries": self.sql("SHOW shared_preload_libraries")}

    def remove(self):
        if self.created:
            p = sh(["docker", "rm", "-f", "-v", self.name], timeout=120)
            if p.returncode != 0 and "No such container" not in p.stderr:
                raise Fail("docker rm failed: " + scrub(p.stderr)[-200:])
            self.created = False
            say("removed " + self.name)


# ------------------------------------------------------------------ the worker
class Worker:
    def __init__(self, c, db, extra, logpath):
        self.c, self.db, self.extra, self.logpath = c, db, extra, logpath
        self.proc = None
        self.api = None
        self.key = None
        self.started = None

    def prepare(self):
        c = self.c
        c.sql("CREATE DATABASE " + self.db)
        mg = sh([WORKER, "--db", c.dsn(self.db), "--migrate-only"], timeout=180)
        if mg.returncode != 0:
            raise Fail("migrate-only failed: " + scrub(mg.stdout + mg.stderr)[-400:])
        self.app_pw = secrets.token_hex(12)
        SECRETS.append(self.app_pw)
        c.sql("ALTER ROLE cleat_app LOGIN PASSWORD '%s'" % self.app_pw, db=self.db)
        out = sh([WORKER, "--db", c.dsn(self.db), "--generate-api-key", TENANT], timeout=60)
        m = re.search(r"Key:\s+(\S+)", out.stdout)
        if not m:
            raise Fail("no api key minted: " + scrub(out.stdout + out.stderr)[-300:])
        self.key = m.group(1)
        SECRETS.append(self.key)

    def start(self):
        log = open(self.logpath, "w")
        dsn = self.c.dsn(self.db, "cleat_app", self.app_pw)
        self.proc = subprocess.Popen([WORKER, "--db", dsn, "--api-addr", "127.0.0.1:0"] + self.extra, stdout=log, stderr=subprocess.STDOUT)
        REGISTRY["workers"].append(self.proc)
        self.started = now()
        t, addr = now() + 90, None
        while now() < t and not addr:
            if self.proc.poll() is not None:
                raise Fail("worker exited at start: " + scrub(self.tail(15)))
            for line in open(self.logpath):
                try:
                    rec = json.loads(line)
                except ValueError:
                    continue
                if rec.get("msg") == "HTTP API listening" and rec.get("addr"):
                    addr = rec["addr"]
            if not addr:
                time.sleep(0.5)
        if not addr:
            raise Fail("no 'HTTP API listening' line within 90 s: " + scrub(self.tail(15)))
        self.api = "http://" + addr
        t = now() + 90
        while now() < t:
            if http("GET", self.api + "/readyz", timeout=3)[0] == 200:
                return
            if self.proc.poll() is not None:
                raise Fail("worker exited before /readyz: " + scrub(self.tail(15)))
            time.sleep(1)
        raise Fail("/readyz not up 90 s after the API bound")

    def tail(self, n=50):
        try:
            with open(self.logpath) as f:
                return "".join(f.readlines()[-n:])
        except OSError:
            return ""

    def stop(self):
        p = self.proc
        if p and p.poll() is None:
            p.send_signal(signal.SIGTERM)
            try:
                p.wait(timeout=25)
            except subprocess.TimeoutExpired:
                p.kill()  # this pid only
                p.wait(timeout=10)
        if p in REGISTRY["workers"]:
            REGISTRY["workers"].remove(p)

    def cpu(self):
        return parse_ps_time(sh(["ps", "-o", "time=", "-p", str(self.proc.pid)]).stdout)


# ------------------------------------------------------------------ one invocation
class Sampler(threading.Thread):
    def __init__(self, worker, container):
        threading.Thread.__init__(self, daemon=True)
        self.w, self.c = worker, container
        self.stop_flag = threading.Event()
        self.wk, self.pg = [], []
        self.execs = 0

    def run(self):
        while not self.stop_flag.is_set():
            try:
                t = now()
                self.wk.append((t, self.w.cpu()))
                p = sh(["docker", "exec", self.c.name, "cat", "/sys/fs/cgroup/cpu.stat"], timeout=10)
                self.pg.append((now(), parse_cpu_stat(p.stdout)))
                self.execs += 1
            except Exception:  # noqa: BLE001
                pass
            self.stop_flag.wait(1.0)


def load_now():
    return parse_loadavg(sh(["sysctl", "-n", "vm.loadavg"]).stdout)


def pg_stat(c, db):
    r = c.sql("SELECT xact_commit, tup_inserted FROM pg_stat_database WHERE datname = '%s'" % db).split("|")
    return int(r[0]), int(r[1])


def decode_result(x):
    r = x.get("result") if isinstance(x, dict) else None
    if isinstance(r, str):
        try:
            return json.loads(r)
        except ValueError:
            return None
    return r if isinstance(r, dict) else None


def run_measured(inv, w, phase, n, k, base):
    """K runs started together, polled to the end. Returns one row per run."""
    c = inv["container"]
    api, key = w.api, w.key
    c429 = [0]
    lb = load_now()
    m_before = metrics_text(api)
    x0, t0_ins = pg_stat(c, inv["db"])
    log_off = os.path.getsize(w.logpath)
    sampler = Sampler(w, c)
    # A baseline reading BEFORE the start POST, taken synchronously: the periodic samples begin up to one docker exec after the POST, and a guest
    # window that opens before the first periodic sample would otherwise be impossible to bracket.
    sampler.wk.append((now(), w.cpu()))
    sampler.pg.append((now(), parse_cpu_stat(sh(["docker", "exec", c.name, "cat", "/sys/fs/cgroup/cpu.stat"], timeout=10).stdout)))
    sampler.start()
    t_start = now()
    ids = []
    for _ in range(k):
        for attempt in range(5):
            code, r = http("POST", "%s/api/workflows/stepthroughput/start" % api, key,
                           {"input": {"n": n}, "entry_point": "StepLoop"}, timeout=60, counter=c429)
            if code in (200, 201) and isinstance(r, dict) and r.get("id"):
                ids.append(r["id"])
                break
            if code == 429:
                time.sleep(0.2 * (attempt + 1))
                continue
            raise Fail("start answered %s: %s" % (code, scrub(str(r))[:200]))
        else:
            raise Fail("start still refused after 5 attempts")
    spacing = 0.1 * math.ceil(k / 3.0)
    done, outcome, results, e2e = {}, {}, {}, {}
    deadline = t_start + inv["run_timeout"]
    while len(done) < len(ids) and now() < deadline:
        for rid in ids:
            if rid in done:
                continue
            code, x = http("GET", "%s/api/workflows/%s" % (api, rid), key, timeout=15, counter=c429)
            st = x.get("status") if isinstance(x, dict) else None
            if st == "done":
                done[rid], outcome[rid], results[rid], e2e[rid] = True, "done", decode_result(x), now() - t_start
            elif st in ("failed", "terminated", "cancelled"):
                done[rid], outcome[rid], results[rid], e2e[rid] = True, "failed", None, now() - t_start
        if w.proc.poll() is not None:
            for rid in ids:
                if rid not in done:
                    done[rid], outcome[rid], results[rid], e2e[rid] = True, "worker_died", None, now() - t_start
            break
        time.sleep(spacing)
    t_end = now()
    sampler.stop_flag.set()
    sampler.join(timeout=15)
    try:  # one closing sample, so a guest window that ends after the last periodic sample is still bracketed
        sampler.wk.append((now(), w.cpu()))
        sampler.pg.append((now(), parse_cpu_stat(sh(["docker", "exec", c.name, "cat", "/sys/fs/cgroup/cpu.stat"], timeout=10).stdout)))
    except Exception:  # noqa: BLE001
        pass
    for rid in ids:
        if rid not in done:
            outcome[rid], results[rid], e2e[rid] = "timeout", None, t_end - t_start
    m_after = metrics_text(api) if w.proc.poll() is None else None
    with open(w.logpath) as f:
        f.seek(0)
        text = f.read()
    pre = text.encode()[:log_off].decode(errors="ignore").splitlines()
    run_lines = text.encode()[log_off:].decode(errors="ignore").splitlines()
    hits = p4a_scan(run_lines)
    open_start = batch_open(pre)
    comp_lines = {t: sum(1 for l in run_lines if t in l) for t in COMPACTION_LOG}
    good = [r for r in results.values() if isinstance(r, dict) and "first_ns" in r]
    steps_total = n * k
    p5 = None
    if any(o == "done" for o in outcome.values()):
        p5 = settle_p5(lambda: pg_stat(c, inv["db"]), now, time.sleep, inv["profile"], steps_total, (x0, t0_ins))
    la = load_now()
    row = dict(base)
    row.update({"kind": "run", "phase": phase, "n": n, "concurrent": k, "poll_interval_s": spacing, "http_429": c429[0],
                "e2e_s": round(max(e2e.values()), 3), "load_before": lb, "load_after": la, "worker_uptime_s": round(now() - w.started, 1),
                "p4a_hits": hits, "compaction_log_lines": comp_lines, "xact_commit_before": x0, "tup_inserted_before": t0_ins,
                "p5_readings": p5["readings"] if p5 else None, "p5_settle_s": p5["settle_s"] if p5 else None,
                "metrics": {"compaction_before": metric_sum(m_before, "cleat_compaction_events_deleted_total"),
                            "compaction_after": metric_sum(m_after, "cleat_compaction_events_deleted_total"),
                            "replay_steps_total_before": metric_sum(m_before, "cleat_replay_steps_total"),
                            "replay_steps_total_after": metric_sum(m_after, "cleat_replay_steps_total"),
                            "replay_step_count_before": metric_sum(m_before, "cleat_replay_step_count"),
                            "replay_step_count_after": metric_sum(m_after, "cleat_replay_step_count")}})
    not_done = sorted(o for o in set(outcome.values()) if o != "done")
    run_outcome = not_done[0] if not_done else "done"
    row["run_outcome"] = run_outcome
    row["per_run"] = [{"id": rid, "outcome": outcome[rid], "result": results[rid]} for rid in ids]
    res_for_classify = None
    if run_outcome == "done":
        if k == 1:
            res_for_classify = results[ids[0]]
        else:
            bad = [r for r in results.values() if not isinstance(r, dict) or r.get("error")]
            if bad:
                res_for_classify = bad[0] if isinstance(bad[0], dict) else None
                if res_for_classify is None:
                    res_for_classify = {"error": "unreadable result"}
            else:
                res_for_classify = {"steps": steps_total, "first_ns": min(r["first_ns"] for r in good),
                                    "last_ns": max(r["last_ns"] for r in good)}
    ctx = {"settings_ok": inv["settings"]["ok"], "marker_ok": inv["container"].marker_ok(), "p4a_hits": hits, "batch_open_at_start": open_start,
           "compaction": (metric_sum(m_before, "cleat_compaction_events_deleted_total"), metric_sum(m_after, "cleat_compaction_events_deleted_total")),
           "after_scrape_failed": m_after is None, "run_outcome": run_outcome, "result": res_for_classify,
           "steps_expected": steps_total if k > 1 else n, "e2e_s": row["e2e_s"], "profile": inv["profile"], "p5": p5,
           "load_before": lb, "load_after": la, "max_load": inv["max_load"]}
    if k > 1 and res_for_classify and "steps" in res_for_classify:
        ctx["steps_expected"] = steps_total
    cl = classify(ctx)
    row.update(cl)
    if res_for_classify and "first_ns" in res_for_classify:
        r = res_for_classify
        fns, lns = r["first_ns"], r["last_ns"]
        win = (lns - fns) / 1e9
        row["window_s"] = round(win, 4)
        row["guest_start_offset_s"] = round(fns / 1e9 - t_start, 3)  # where the guest window opens, relative to the start POST
        if k == 1:
            row["steps_per_s"] = round((n - 1) / win, 2) if win > 0 else None
            for key_ in ("p50_ns", "p90_ns", "p99_ns", "max_ns"):
                row[key_.replace("_ns", "_ms")] = quantile_ms(r, key_)
        else:
            row["union_window_s"] = round(win, 4)
            row["agg_steps_per_s"] = round(sum(x["steps"] - 1 for x in good) / win, 2) if win > 0 else None
            row["agg_label"] = "aggregate, K concurrent runs; not the headline formula, not comparable to it"
            row["per_run_steps_per_s"] = [round((x["steps"] - 1) / ((x["last_ns"] - x["first_ns"]) / 1e9), 2) for x in good]
        # CPU over the guest window, interpolated; the PG figure also carries the sampler's own docker exec cost.
        wk = [interp(sampler.wk, fns / 1e9), interp(sampler.wk, lns / 1e9)]
        pg = [interp(sampler.pg, fns / 1e9), interp(sampler.pg, lns / 1e9)]
        if None not in wk and win > 0:
            row["worker_cpu_s"] = round(wk[1] - wk[0], 3)
            row["worker_cores"] = round((wk[1] - wk[0]) / win, 3)
        if None not in pg and win > 0:
            row["pg_cpu_s"] = round(pg[1] - pg[0], 3)
            row["pg_cores"] = round((pg[1] - pg[0]) / win, 3)
            execs = sum(1 for t, _ in sampler.pg if fns / 1e9 <= t <= lns / 1e9)
            row["pg_sampler_execs"] = execs
            cost = inv.get("pg_sampler_cost_usec")
            if cost is not None:
                row["pg_cpu_s_net"] = round(row["pg_cpu_s"] - cost * execs / 1e6, 3)
                row["pg_cores_net"] = round(row["pg_cpu_s_net"] / win, 3)
    if row["status"] == "failed":
        row["worker_log_tail"] = scrub(w.tail(50))
    return row


def sampler_cost(c):
    """10 back-to-back sampler execs on the idle container: an UPPER bound on one exec's cost (idle background work is included)."""
    vals = []
    for _ in range(10):
        vals.append(parse_cpu_stat(sh(["docker", "exec", c.name, "cat", "/sys/fs/cgroup/cpu.stat"], timeout=10).stdout))
    return (vals[-1] - vals[0]) / 9 * 1e6


ENGINE_FLUSH_ROUND_TRIPS = 8  # READ: flushEventUngated's quota path over lib/pq: BEGIN 1 + set_config($1) 2 + SELECT($1) 2 + INSERT($..) 2 + COMMIT 1


def rtt_problem(row):
    """None if a probe row measured what it claims, else the reason. The probe MEASURES round trips per iteration (socket writes) and
    declares what it expects; this refuses a row where a loop made a different number than it declared, or where step_shape is not
    the engine flush's count. A step_shape that collapsed to one round trip would otherwise report ok and move the missing round trips
    into the residual (t - S_host), which flatters the engine."""
    for name in ("select1", "select_param", "step_shape"):
        l = row.get(name)
        if not isinstance(l, dict) or "round_trips_per_iter" not in l or "expected_round_trips" not in l:
            return "%s: no measured round-trip count (a probe from before the count was measured?)" % name
        if abs(l["round_trips_per_iter"] - l["expected_round_trips"]) > 0.01:
            return "%s made %.2f round trips per iteration, declared %d" % (name, l["round_trips_per_iter"], l["expected_round_trips"])
    s = row["step_shape"]
    if round(s["round_trips_per_iter"]) != ENGINE_FLUSH_ROUND_TRIPS:
        return "step_shape made %.2f round trips per iteration, the engine's flush makes %d" % (s["round_trips_per_iter"], ENGINE_FLUSH_ROUND_TRIPS)
    return None


def run_rtt(inv, c, base, out_rows, n):
    """The same Go probe from three places: host through the forwarded port, in the container over TCP, in the container over a socket."""
    db = "st_rtt_" + secrets.token_hex(3)
    c.sql("CREATE DATABASE " + db)
    paths = []
    cp = sh(["docker", "cp", RTT_LINUX, "%s:/tmp/st-rtt" % c.name], timeout=60)
    cenv = dict(os.environ, PGPASSWORD=c.pw)
    paths.append(("host_forward", [RTT_HOST, "--dsn", c.dsn(db), "--n", str(n), "--tag", inv["label"]], None))
    if cp.returncode == 0:
        paths.append(("container_tcp", ["docker", "exec", "-e", "PGPASSWORD", c.name, "/tmp/st-rtt", "--dsn",
                                         "host=127.0.0.1 port=5432 user=postgres dbname=%s sslmode=disable" % db, "--n", str(n),
                                         "--tag", inv["label"]], cenv))
        paths.append(("container_unix", ["docker", "exec", "-e", "PGPASSWORD", c.name, "/tmp/st-rtt", "--dsn",
                                          "host=/var/run/postgresql user=postgres dbname=%s sslmode=disable" % db, "--n", str(n),
                                          "--tag", inv["label"]], cenv))
    for path, cmd, env in paths:
        row = dict(base)
        row.update({"kind": "rtt", "path": path, "rtt_n": n})
        try:
            p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=env)
            REGISTRY["procs"].append(p)
            try:
                o, e = p.communicate(timeout=120)
            except subprocess.TimeoutExpired:
                p.kill()
                o, e = p.communicate()
                row.update({"status": "failed", "error": "timeout 120 s"})
                out_rows.append(row)
                continue
            finally:
                if p in REGISTRY["procs"]:
                    REGISTRY["procs"].remove(p)
            if p.returncode != 0:
                row.update({"status": "failed", "error": scrub(e)[-300:]})
            else:
                row.update(json.loads(o))
                prob = rtt_problem(row)
                row["status"] = "unmeasured" if prob else "ok"
                if prob:
                    row["error"] = prob
        except Exception as ex:  # noqa: BLE001
            row.update({"status": "failed", "error": scrub(str(ex))[-300:]})
        out_rows.append(row)
    if cp.returncode != 0:
        for path in ("container_tcp", "container_unix"):
            r = dict(base)
            r.update({"kind": "rtt", "path": path, "status": "unmeasured", "error": "docker cp failed: " + scrub(cp.stderr)[-200:]})
            out_rows.append(r)
    c.sql("DROP DATABASE %s WITH (FORCE)" % db)


def run_invocation(c, spec, ctx, writer):
    """spec: label, role, n, runs, warmup_n, concurrent, pg_args, worker_args, run_timeout, rtt, d1, expected."""
    inv = {"container": c, "label": spec["label"], "run_timeout": spec["run_timeout"], "max_load": ctx["max_load"]}
    inv["profile"] = "no_per_step" if "--no-per-step-flush" in spec["worker_args"] else "per_step"
    inv_id = "%s-%s" % (spec["label"], secrets.token_hex(3))
    inv["db"] = "st_" + secrets.token_hex(4)
    settings = c.apply_settings(spec["pg_args"])
    inv["settings"] = settings
    odir = os.path.join(TMP, inv_id)
    os.makedirs(odir, exist_ok=True)
    base = dict(ctx["base"])
    base.update({"ts": utc(), "label": spec["label"], "invocation_id": inv_id, "role": spec["role"], "profile": inv["profile"],
                 "pg_args": spec["pg_args"], "worker_args": spec["worker_args"], "auto_conf_settings": settings["auto_conf_settings"],
                 "show_synchronous_commit": settings["show_synchronous_commit"],
                 "show_shared_preload_libraries": settings["show_shared_preload_libraries"], "pg_port": c.port,
                 "pg_port_changed": settings["pg_port_changed"], "idle_load_L0": ctx["L0"], "max_load": ctx["max_load"],
                 "max_load_rule": ctx["max_load_rule"], "other_containers_running": ctx["other_containers"]})
    w = Worker(c, inv["db"], spec["worker_args"], os.path.join(odir, "worker.log"))
    rows, inv_row = [], dict(base)
    inv_row.update({"kind": "invocation", "expected": spec["expected"], "settings_ok": settings["ok"]})
    exit_code = 0
    try:
        w.prepare()
        w.start()
        code, r = http("POST", w.api + "/api/definitions", w.key,
                       {"name": "stepthroughput", "wasm_bytes_base64": base64.b64encode(open(ctx["wasm"], "rb").read()).decode()}, timeout=180)
        if code not in (200, 201):
            raise Fail("deploy answered %s: %s" % (code, scrub(str(r))[:200]))
        inv["pg_sampler_cost_usec"] = sampler_cost(c)
        inv_row["pg_sampler_cost_usec"] = round(inv["pg_sampler_cost_usec"], 1)
        x_inv0 = pg_stat(c, inv["db"])
        if spec.get("d1"):
            c.sql("CREATE EXTENSION IF NOT EXISTS pg_stat_statements", db=inv["db"])
        warm = run_measured(inv, w, "warmup", spec["warmup_n"], 1, base)
        rows.append(warm)
        say("[%s] warmup n=%d: %s (%s) e2e %.1fs" % (spec["label"], spec["warmup_n"], warm["status"], warm.get("reason"), warm["e2e_s"]))
        if warm["status"] == "failed":
            raise Fail("warm-up run failed: %s" % warm["run_outcome"])
        for i in range(spec["runs"]):
            if spec.get("d1"):
                c.sql("SELECT pg_stat_statements_reset()", db=inv["db"])
            row = run_measured(inv, w, "measured", spec["n"], spec["concurrent"], base)
            rows.append(row)
            say("[%s] run %d: %s %s n=%d window=%s steps/s=%s agg=%s e2e=%.1fs p50=%s max=%s worker_cores=%s pg_cores=%s"
                % (spec["label"], i + 1, row["status"], row.get("reasons"), spec["n"], row.get("window_s"), row.get("steps_per_s"),
                   row.get("agg_steps_per_s"), row["e2e_s"], row.get("p50_ms"), row.get("max_ms"), row.get("worker_cores"), row.get("pg_cores")))
            if spec.get("d1"):
                inv_row["pg_stat_statements_top10"] = pgss_top(c, inv["db"])
        inv_row["worker_log_p4a_hits_total"] = p4a_scan(open(w.logpath).read().splitlines())
        w.stop()
        x_inv1 = pg_stat(c, inv["db"])
        steps_all = sum(r["n"] * r["concurrent"] for r in rows if r["run_outcome"] == "done")
        inv_row["p5_inv"] = {"xact_commit_delta": x_inv1[0] - x_inv0[0], "tup_inserted_delta": x_inv1[1] - x_inv0[1], "steps_done": steps_all,
                             "note": "recorded, not gated: stats from other backends reach pg_stat_database with a delay"}
        if spec.get("rtt"):
            run_rtt(inv, c, base, rows, ctx["rtt_n"])
    except (Fail, Refuse) as e:
        inv_row["invocation_error"] = scrub(str(e))
        exit_code = 1 if isinstance(e, Fail) else 2
        say("[%s] invocation error: %s" % (spec["label"], scrub(str(e))))
    finally:
        w.stop()
        try:
            c.sql("DROP DATABASE IF EXISTS %s WITH (FORCE)" % inv["db"], timeout=60)
        except Exception as e:  # noqa: BLE001
            say("drop database failed: " + scrub(e))
    runs = [r for r in rows if r.get("kind") == "run" and r.get("phase") == "measured"]
    counts = {s: sum(1 for r in runs if r["status"] == s) for s in ("ok", "unmeasured", "failed")}
    inv_row["counts"] = counts
    rows.append(inv_row)
    for r in rows:
        writer(r)
    if exit_code == 0:
        exit_code = 1 if counts["failed"] else (2 if counts["unmeasured"] else 0)
    return exit_code, counts, rows


def run_rtt_only(c, spec, ctx, writer):
    """The probe alone, from the three places, against this container: no worker, no guest. For re-measuring the probe after it changes."""
    settings = c.apply_settings(spec["pg_args"])
    inv_id = "%s-%s" % (spec["label"], secrets.token_hex(3))
    base = dict(ctx["base"])
    base.update({"ts": utc(), "label": spec["label"], "invocation_id": inv_id, "role": spec["role"], "profile": "rtt_only",
                 "pg_args": spec["pg_args"], "worker_args": [], "auto_conf_settings": settings["auto_conf_settings"],
                 "show_synchronous_commit": settings["show_synchronous_commit"],
                 "show_shared_preload_libraries": settings["show_shared_preload_libraries"], "pg_port": c.port,
                 "pg_port_changed": settings["pg_port_changed"], "idle_load_L0": ctx["L0"], "other_containers_running": ctx["other_containers"]})
    rows, exit_code = [], 0
    inv_row = dict(base)
    inv_row.update({"kind": "invocation", "expected": spec["expected"], "settings_ok": settings["ok"]})
    try:
        run_rtt({"label": spec["label"]}, c, base, rows, ctx["rtt_n"])
    except (Fail, Refuse) as e:
        inv_row["invocation_error"] = scrub(str(e))
        exit_code = 1 if isinstance(e, Fail) else 2
    counts = {st: sum(1 for r in rows if r.get("status") == st) for st in ("ok", "unmeasured", "failed")}
    inv_row["counts"] = counts
    rows.append(inv_row)
    for r in rows:
        writer(r)
    if exit_code == 0:
        exit_code = 1 if counts["failed"] else (2 if counts["unmeasured"] else 0)
    return exit_code, counts, rows


def pgss_top(c, db):
    q = ("SELECT calls, round(total_exec_time::numeric, 1), round(mean_exec_time::numeric, 4), "
         "left(regexp_replace(query, '\\s+', ' ', 'g'), 120) FROM pg_stat_statements "
         "WHERE dbid = (SELECT oid FROM pg_database WHERE datname = '%s') ORDER BY total_exec_time DESC LIMIT 10" % db)
    out = []
    for line in c.sql(q, db=db).splitlines():
        f = line.split("|", 3)
        out.append({"calls": int(f[0]), "total_ms": float(f[1]), "mean_ms": float(f[2]), "query": f[3]})
    return out


# ------------------------------------------------------------------ driver
def build_artifacts():
    os.makedirs(BIN, exist_ok=True)
    wdir = os.path.join(TMP, "wasm")
    if os.path.isdir(wdir):
        sh(["rm", "-rf", wdir])
    p = subprocess.run([CLEAT, "build", "--target", "go", "-o", wdir, "./testdata/step-throughput/guest"], cwd=REPO, capture_output=True, text=True, timeout=300)
    if p.returncode != 0:
        raise Fail("cleat build failed: " + (p.stdout + p.stderr)[-500:])
    wasm = os.path.join(wdir, "main.wasm")
    import hashlib
    h = hashlib.sha256(open(wasm, "rb").read()).hexdigest()
    arch = sh(["docker", "info", "--format", "{{.Architecture}}"]).stdout.strip()
    goarch = {"aarch64": "arm64", "x86_64": "amd64"}.get(arch)
    if not goarch:
        raise Fail("unknown docker architecture %r" % arch)
    for out, env in ((RTT_HOST, {}), (RTT_LINUX, {"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": goarch})):
        p = subprocess.run(["go", "build", "-o", out, "./testdata/step-throughput/rtt"], cwd=REPO, capture_output=True, text=True,
                           env=dict(os.environ, **env), timeout=300)
        if p.returncode != 0:
            raise Fail("go build rtt failed: " + p.stderr[-300:])
    return wasm, h, os.path.getsize(wasm)


def suite_spec(skip_optional):
    def spec(label, role="headline", **kw):
        d = {"label": label, "role": role, "n": 5000, "runs": 5, "warmup_n": 2000, "concurrent": 1, "pg_args": [], "worker_args": [],
             "run_timeout": 300, "rtt": True, "d1": False, "expected": "measure"}
        d.update(kw)
        return d
    # D5 (the batch-mode known-positive) is LAST. Its three concurrent runs spin on retries until the 90 s bound and raise the 1-minute load
    # average to about 5, so any measured invocation after it fails the load check (P6) and the suite exits 2 by construction. The
    # committed rows were recorded with D5 third; see the doc, section 4.4.
    seq = [spec("H1"), spec("H2"),
           spec("D1", "diagnostic", runs=1, pg_args=["shared_preload_libraries=pg_stat_statements"], d1=True)]
    if not skip_optional:
        seq += [spec("D2", "diagnostic", runs=2, pg_args=["synchronous_commit=off"]),
                spec("D3", "diagnostic", runs=2, worker_args=["--no-per-step-flush"], rtt=False)]
    seq.append(spec("D5", "diagnostic", concurrent=3, n=3000, runs=1, warmup_n=2000, run_timeout=90, rtt=False, expected="probe"))
    return seq


# ------------------------------------------------------------------ the batch-mode smoke (cleat#4919)
# One stock worker as cleat_app with --batch-flush-enter-rate 1 (which forces batch mode within the first second, at any workload speed) and
# ONE N=3000 SideEffect run. It is a regression test, not a measurement: it adds audit triggers to its own scratch database, so its timings mean
# nothing. It exists because the benchmark's D5 run entered batch mode, had every flush refused for a missing tenant, and failed three runs
# (cleat#4919), and nothing in CI ran that path.
SMOKE_N = 3000
# Why 180 s: a timed batch flush waits at most DefaultBatchFlushMaxWait = 8 ms (engine/adaptive_flush.go:97) and carries up to 200 events, so
# 3000 * 8 ms = 24 s is a WORST CASE for the flush waits alone (a full batch flushes at once), not a floor. The one green run measured
# e2e_s=19.906 (2026-12-11, macOS host). 180 s is about 9x that; it only has to separate "slow" from "hung".
SMOKE_RUN_TIMEOUT = 180
SMOKE_OUT = os.path.join(TMP, "smoke.jsonl")
# The statements that write a BATCH of events contain one of these texts, and no direct-path statement does. READ at the head the PR names:
# engine/adaptive_flush.go (the batch INSERT and its retry; `grep -n jsonb_populate_recordset engine/adaptive_flush.go`) contain jsonb_populate_recordset; migrations/postgres/003_procedures.sql
# defines batch_flush_events(jsonb), which holds the same INSERT, so a flush routed through that function shows up as a call to it and not as the
# body. If a rewrite of the batch path carries neither text, A7 goes RED (batch_steps == 0), never silently green; update this list then.
SMOKE_BATCH_MARKERS = ["jsonb_populate_recordset", "batch_flush_events"]
# The refusal #4919 is about. Its source is the RAISE EXCEPTION in migrations/postgres/001_schema.sql (cleat.assert_tenant_set). It sits inside
# the retry line's prevErr= attribute, so it is matched as a substring of the raw line, not as a msg.
SMOKE_TENANT = "cleat.tenant_id is not set"
# P4A_WRITE plus the ErrorContext at engine/lifecycle.go ("adaptive flush failed"), which is what a batch write refusal logs on the way to
# stopAfterFailedEventWrite. Smoke-local: P4A_WRITE is the benchmark's list and is not edited.
SMOKE_WRITE = P4A_WRITE + ["adaptive flush failed"]
# Events the guest records beyond one per step. Measured by the first green run (event_count == n, 2026-12-11), not assumed.
SMOKE_EXTRA_EVENTS = 0
RUN_ID_RE = re.compile(r"^[A-Za-z0-9_-]+$")


def smoke_audit_sql():
    """Triggers in the smoke's OWN scratch database that record how and when each event_history row was first inserted, and which transactions
    are finalize transactions. finalize_workflow_status deletes a finished run's event_history (migrations/postgres/016_...sql), so the rows
    cannot be counted afterwards; and on a `done` run it re-inserts the whole segment in the same transaction (engine/store_lifecycle.go
    finalizeWorkflowSegmentInner -> appendEventsInTx, defined in engine/store_event_write.go), so a bare row count passes on a tree where no per-step write succeeded. xid8 identifies the transaction.

    current_query() is the top-level statement the client sent (under lib/pq's extended protocol: the text with $n placeholders).
    SECURITY DEFINER with postgres as owner means cleat_app needs no grant on the audit tables, which have no RLS."""
    via = " OR ".join("position('%s' in coalesce(current_query(), '')) > 0" % m for m in SMOKE_BATCH_MARKERS)
    return """
CREATE TABLE st_smoke_ins (workflow_id text NOT NULL, step int NOT NULL, via_batch boolean NOT NULL, qmd5 text NOT NULL,
                           xid xid8 NOT NULL DEFAULT pg_current_xact_id());
CREATE TABLE st_smoke_fin (workflow_id text NOT NULL, kind text NOT NULL, xid xid8 NOT NULL DEFAULT pg_current_xact_id());
CREATE FUNCTION st_smoke_ins_f() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN
  INSERT INTO st_smoke_ins (workflow_id, step, via_batch, qmd5)
  VALUES (NEW.workflow_id, NEW.step, (%s), md5(coalesce(current_query(), '')));
  RETURN NULL;
END $$;
-- Two functions, not one with a CASE on TG_OP: PL/pgSQL plans OLD.workflow_id against the firing table's row type, and workflow_payloads has no
-- workflow_id column (its key is id).
CREATE FUNCTION st_smoke_del_f() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN INSERT INTO st_smoke_fin (workflow_id, kind) VALUES (OLD.workflow_id, 'event_history:DELETE'); RETURN NULL; END $$;
CREATE FUNCTION st_smoke_fin_f() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN INSERT INTO st_smoke_fin (workflow_id, kind) VALUES (NEW.id, 'workflow_payloads:UPDATE'); RETURN NULL; END $$;
CREATE TRIGGER st_smoke_ins_t AFTER INSERT ON event_history     FOR EACH ROW EXECUTE FUNCTION st_smoke_ins_f();
CREATE TRIGGER st_smoke_del_t AFTER DELETE ON event_history     FOR EACH ROW EXECUTE FUNCTION st_smoke_del_f();
CREATE TRIGGER st_smoke_fin_t AFTER UPDATE ON workflow_payloads FOR EACH ROW EXECUTE FUNCTION st_smoke_fin_f();
""" % via


def smoke_log_facts(text, off):
    """`text` is the log as bytes (a str is encoded). Counts from the part of the worker log written after byte offset `off` (the start POST), so a background query before the run cannot
    colour it. Returns the counts and the first three lines of each kind, verbatim (the caller scrubs them)."""
    raw = text if isinstance(text, bytes) else text.encode()
    lines = raw[off:].decode(errors="replace").splitlines()
    ev = {"batch_entered": [], "batch_exited": [], "tenant": []}
    write = {t: [] for t in SMOKE_WRITE}
    for line in lines:
        if log_matches(line, P4A_BATCH):
            ev["batch_entered"].append(line)
        if log_matches(line, P4A_BATCH_EXIT):
            ev["batch_exited"].append(line)
        if SMOKE_TENANT in line:
            ev["tenant"].append(line)
        for t in SMOKE_WRITE:
            if log_matches(line, t):
                write[t].append(line)
    facts = {"batch_entered": len(ev["batch_entered"]), "batch_exited": len(ev["batch_exited"]), "tenant_lines": len(ev["tenant"]),
             "write_hits": {t: len(v) for t, v in write.items()}}
    evidence = {k: v[:3] for k, v in ev.items()}
    evidence.update({"write:" + t: v[:3] for t, v in write.items() if v})
    return facts, evidence


def smoke_parse_ins(text):
    """psql -At -F '|' output of SELECT step, via_batch, xid -> [(int, bool, str)].
    psql prints a boolean as 't' / 'f', so via_batch = (col == 't'). Any other value raises ValueError: never bool(col) (bool('f') is True)
    and never col == 'true' (always False)."""
    out = []
    for line in text.splitlines():
        if not line.strip():
            continue
        parts = line.split("|")
        if len(parts) != 3 or parts[1] not in ("t", "f"):
            raise ValueError("unparseable st_smoke_ins row: %r" % line)
        out.append((int(parts[0]), parts[1] == "t", parts[2]))
    return out


def smoke_parse_fin(text):
    """SELECT DISTINCT xid, kind -> [(str, str)]; a line without exactly 2 fields raises ValueError."""
    out = []
    for line in text.splitlines():
        if not line.strip():
            continue
        parts = line.split("|")
        if len(parts) != 2:
            raise ValueError("unparseable st_smoke_fin row: %r" % line)
        out.append((parts[0], parts[1]))
    return out


def smoke_classify(ins_rows, fin_rows):
    """ins_rows: [(step:int, via_batch:bool, xid:str)] from st_smoke_ins; fin_rows: [(xid:str, kind:str)] from st_smoke_fin, one workflow.
    A FINALIZE transaction is any xid carrying a workflow_payloads:UPDATE: a done finalize (UPDATE + the done-only event_history DELETE), or a
    non-done one (UPDATE without the DELETE). Returns, all step counts being DISTINCT steps:
      audit_steps
      pre_final_steps, batch_steps, direct_steps   (all three exclude finalize xids)
      fin_both_xids     xids with both kinds: the done-finalize marker that gates fin_ok
      fin_non_done_xids xids with UPDATE and no DELETE that also inserted >= 1 row
      rescued_by_done, rescued_by_non_done_finalize   steps whose ONLY inserts are in a finalize xid of that kind
    'non_done' means ANY payload-UPDATE xid without the done DELETE. The ready finalize (engine/store_lifecycle.go finalizeWorkflowSegmentInner
    calls appendEventsInTx for both final statuses; only the DELETE is done-only) is the measured case; the defer-phase failure path
    (engine/store_defer_phase_failure.go: appendEventsInTx, then UPDATE workflow_payloads in one transaction) lands here too.
    THE INVARIANT: no per-step event flush shares a transaction with a workflow_payloads UPDATE. Re-read the UPDATE sites with
    `git grep -n 'UPDATE workflow_payloads' -- engine migrations/postgres ':!*_test.go'`. The split between done and non-done is diagnostic only:
    A6 uses the total. A DELETE-only xid is NOT finalize."""
    kinds = {}
    for xid, kind in fin_rows:
        kinds.setdefault(xid, set()).add(kind)
    upd, dele = "workflow_payloads:UPDATE", "event_history:DELETE"
    fin = {x for x, k in kinds.items() if upd in k}
    done_x = {x for x in fin if dele in kinds[x]}
    steps_by_xid = {}
    for step, _vb, xid in ins_rows:
        steps_by_xid.setdefault(xid, set()).add(step)
    all_steps = {st for st, _, _ in ins_rows}
    pre = {st for st, _, x in ins_rows if x not in fin}
    batch = {st for st, vb, x in ins_rows if vb and x not in fin}
    direct = {st for st, vb, x in ins_rows if not vb and x not in fin}
    rescued = all_steps - pre
    in_done = {st for x in done_x for st in steps_by_xid.get(x, ())}
    in_nd = {st for x in fin - done_x for st in steps_by_xid.get(x, ())}
    return {"audit_steps": len(all_steps), "pre_final_steps": len(pre), "batch_steps": len(batch), "direct_steps": len(direct),
            "fin_both_xids": len(done_x), "fin_non_done_xids": len([x for x in fin - done_x if x in steps_by_xid]),
            "rescued_by_done": len(rescued & in_done - in_nd),
            "rescued_by_non_done_finalize": len(rescued & in_nd - in_done)}


def smoke_sql_facts(c, db, rid, outcome):
    """The audit read, as the superuser. A failed read gives sql_ok False and the error, which becomes UNMEASURED and never 0.
    The rows are read raw and classified in Python (smoke_classify), so the classification is testable without SQL. Keys kept as before:
    history_left, event_count, fin_kinds (per-kind row counts), qmd5_by_class, outcome_read_at."""
    if not RUN_ID_RE.match(str(rid or "")):
        return {"sql_ok": False, "sql_error": "run id %r is not a plain identifier; not put into SQL" % (rid,)}
    try:
        ins = smoke_parse_ins(c.sql("SELECT step, via_batch, xid FROM st_smoke_ins WHERE workflow_id = '%s'" % rid, db=db))
        fin = smoke_parse_fin(c.sql("SELECT DISTINCT xid, kind FROM st_smoke_fin WHERE workflow_id = '%s'" % rid, db=db))
        kinds = {}
        for line in c.sql("SELECT kind, count(*) FROM st_smoke_fin WHERE workflow_id = '%s' GROUP BY kind" % rid, db=db).splitlines():
            k, v = line.split("|")
            kinds[k] = int(v)
        by_class = c.sql("SELECT via_batch, xid IN (SELECT xid FROM st_smoke_fin WHERE workflow_id = '%s' AND kind = 'workflow_payloads:UPDATE'), "
                         "qmd5, count(*) FROM st_smoke_ins WHERE workflow_id = '%s' GROUP BY 1, 2, 3 ORDER BY 1, 2, 3" % (rid, rid), db=db).splitlines()
        ec = c.sql("SELECT event_count FROM workflow_instances WHERE id = '%s'" % rid, db=db)
        left = int(c.sql("SELECT count(*) FROM event_history WHERE workflow_id = '%s'" % rid, db=db))
        facts = smoke_classify(ins, fin)
        facts.update({"sql_ok": True, "fin_kinds": kinds, "qmd5_by_class": by_class, "event_count": int(ec) if ec != "" else None,
                      "history_left": left, "outcome_read_at": outcome})
        return facts
    except (Fail, ValueError) as e:
        return {"sql_ok": False, "sql_error": scrub(str(e))[:300]}


# Note: A8 proves that the worker's single --db DSN is cleat_app. It would not see a second worker DSN; if one were ever added it would need an
# application_name tag to be told apart in pg_stat_activity.
def smoke_role_facts(c, db):
    """Which role the worker's connections ran as. RLS is what #4919's class is about and a superuser (or BYPASSRLS) bypasses it, so a green
    from such a role measures nothing. Worker.start hardcodes cleat_app; this reads what Postgres says rather than trusting that. Read while
    the worker is still connected."""
    try:
        r = c.sql("SELECT (SELECT count(*) FROM pg_stat_activity WHERE datname = '%s' AND usename = 'cleat_app'), "
                  "(SELECT rolsuper::text || ',' || rolbypassrls::text FROM pg_roles WHERE rolname = 'cleat_app')" % db, db=db).split("|")
        sup, byp = r[1].split(",")
        return {"role_ok": True, "worker_conns_as_app": int(r[0]), "app_rolsuper": sup == "true", "app_bypassrls": byp == "true"}
    except (Fail, ValueError, IndexError) as e:
        return {"role_ok": False, "role_error": scrub(e)}


def smoke_verdicts(f, n, expected_events):
    """Eight assertions over the facts, as rows (id, name, PASS|FAIL|UNMEASURED, detail, preconditions). Pure.

    WHY A5 IS NOT ENOUGH, and why A6 and A7 must not be dropped as redundant. On a run that reaches `done`, finalize re-inserts the whole segment
    (engine/store_lifecycle.go finalizeWorkflowSegmentInner -> appendEventsInTx) and sets event_count to the highest step + 1, then deletes the history. So audit_steps ==
    event_count == n holds even on a tree where NO per-step write succeeded. A5 proves only what finalize guarantees anyway. A6 proves every
    step was written BY THE PER-STEP PATHS, before finalize. A7 proves the BATCH path was one of them. A2 proves only that the flusher said it
    entered batch mode; A7 is what catches a change that logs "entered" and routes the writes elsewhere. A7 counts steps and not rows per
    transaction, because a single run yields one event per batch.

    The finalize marker is "a transaction that carries a workflow_payloads UPDATE" (see smoke_classify). A done finalize also deletes the
    history; a ready (suspend) finalize appends events and updates the payload but does not delete, so it is a rescue too. A flush transaction
    updates neither table, so a flush is never classed as finalize; if something ever did, pre_final_steps could only fall, which is a loud A6
    FAIL and never a false pass.

    THE INVARIANT A6 RESTS ON: no per-step event flush shares a transaction with a workflow_payloads UPDATE. A future engine change that
    co-locates a batch commit with one would turn A6 red on a healthy engine; the fix then is this classifier, not the assertion."""
    out = f.get("outcome")
    res = f.get("result") if isinstance(f.get("result"), dict) else None
    log_ok = f.get("log_ok", True)
    sql_ok = f.get("sql_ok", False)
    done = out == "done"
    fin_ok = (not done) or f.get("fin_both_xids", 0) >= 1
    pre = "[outcome=%s fin_both_xids=%s fin_non_done_xids=%s audit_rows=%s]" % (out, f.get("fin_both_xids"), f.get("fin_non_done_xids"), f.get("audit_steps"))
    rows = []

    def row(i, name, status, detail, pre_=pre):
        rows.append((i, name, status, detail, pre_))
    if done and res and res.get("steps") == n and not res.get("error"):
        row("A1", "the run completed", "PASS", "steps=%s" % res.get("steps"), "[outcome=%s]" % out)
    else:
        row("A1", "the run completed", "FAIL", "outcome=%s result=%s" % (out, json.dumps(res)[:160] if res else None), "[outcome=%s]" % out)
    lg = "[log_ok=%s]" % log_ok
    if not log_ok:
        for i, name in (("A2", "batch mode was entered"), ("A3", "no tenant refusal"), ("A4", "no flush retry, no event-write failure")):
            row(i, name, "UNMEASURED", "the worker log was unreadable", lg)
    else:
        be = f.get("batch_entered", 0)
        row("A2", "batch mode was entered", "PASS" if be > 0 else "FAIL", "entered=%d exited=%d" % (be, f.get("batch_exited", 0)), lg)
        tl = f.get("tenant_lines", 0)
        row("A3", "no tenant refusal", "PASS" if tl == 0 else "FAIL", "lines containing %r: %d" % (SMOKE_TENANT, tl), lg)
        wh = {t: k for t, k in (f.get("write_hits") or {}).items() if k}
        row("A4", "no flush retry, no event-write failure", "PASS" if not wh else "FAIL", "hits=%s" % (json.dumps(wh) if wh else "none"), lg)
    if not sql_ok:
        for i, name in (("A5", "row count: every step reached event_history"), ("A6", "every step written during the run, none rescued by finalize"),
                        ("A7", "the batch path itself committed rows")):
            row(i, name, "UNMEASURED", "the audit read failed: %s" % f.get("sql_error"), pre)
    elif not fin_ok:
        for i, name in (("A5", "row count: every step reached event_history"), ("A6", "every step written during the run, none rescued by finalize"),
                        ("A7", "the batch path itself committed rows")):
            row(i, name, "UNMEASURED", "outcome is done but no transaction carries both finalize markers (the audit trigger did not fire), so "
                "finalize's writes cannot be told from the run's", pre)
    else:
        a, ec = f["audit_steps"], f.get("event_count")
        ok5 = a == ec and ec == expected_events
        row("A5", "row count: every step reached event_history", "PASS" if ok5 else "FAIL",
            "audit_steps=%s event_count=%s expected=%s" % (a, ec, expected_events), pre)
        pf = f["pre_final_steps"]
        row("A6", "every step written during the run, none rescued by finalize", "PASS" if pf == expected_events else "FAIL",
            "pre_final_steps=%s expected=%s rescued=%s (done=%s non_done_finalize=%s)"
            % (pf, expected_events, a - pf, f.get("rescued_by_done"), f.get("rescued_by_non_done_finalize")), pre)
        bs = f["batch_steps"]
        row("A7", "the batch path itself committed rows", "PASS" if bs >= 1 else "FAIL",
            "batch_steps=%s direct_steps=%s" % (bs, f.get("direct_steps")), pre)
    nm = "A8", "the worker ran as a non-superuser without BYPASSRLS"
    if not f.get("role_ok", False):
        row(nm[0], nm[1], "UNMEASURED", "the role read failed: %s" % f.get("role_error"), "[role_ok=False]")
    else:
        conns = f.get("worker_conns_as_app", 0)
        bad = [k for k in ("app_rolsuper", "app_bypassrls") if f.get(k)]
        verdict = "FAIL" if bad else ("PASS" if conns > 0 else "UNMEASURED")  # no visible session establishes nothing about the role used
        row(nm[0], nm[1], verdict,
            "worker connections as cleat_app=%s rolsuper=%s rolbypassrls=%s" % (conns, f.get("app_rolsuper"), f.get("app_bypassrls")),
            "[role_ok=True worker_conns_as_app=%s]" % conns)
    return rows


def smoke_exit(rows):
    st = [r[2] for r in rows]
    return 1 if "FAIL" in st else (2 if "UNMEASURED" in st else 0)


def validate_smoke_args(a):
    """Usage refusals and the per-mode defaults. Returns an error line, or None."""
    if a.suite or a.rtt_only:
        return "usage: --smoke runs alone; it takes no --suite or --rtt-only"
    if a.n is None:
        a.n = SMOKE_N
    if a.run_timeout is None:
        a.run_timeout = SMOKE_RUN_TIMEOUT
    if a.out == DEFAULT_OUT:
        a.out = SMOKE_OUT
    if os.path.realpath(a.out) == os.path.realpath(COMMITTED_OUT):  # realpath: a relative or symlinked spelling of the committed file is the same file
        return "usage: --smoke refuses the committed raw.jsonl as --out"
    return None


def write_scrubbed(src, dst):
    """A copy of a log with every registered secret replaced. The workflow uploads only this copy, never the raw log: this script promises that no
    credential is recorded, and the raw worker log is not covered by that promise."""
    try:
        with open(src, errors="replace") as f:
            text = f.read()
    except OSError:
        return False
    with open(dst, "w") as f:
        f.write(scrub(text))
    return True


def smoke_batch(a):
    """Exit: 0 every assertion PASS, 1 a FAIL (or the harness failed), 2 an assertion UNMEASURED or a gate refused."""
    suffix = os.environ.get("CLEW_SESSION") or "local"
    c, w, exit_code, facts, rows, evidence = None, None, 1, {}, [], {}
    wbin = None
    t_begin = now()

    def on_signal(signum, frame):
        raise SystemExit(128 + signum)
    signal.signal(signal.SIGTERM, on_signal)
    signal.signal(signal.SIGINT, on_signal)
    os.makedirs(TMP, exist_ok=True)
    odir = os.path.join(TMP, "smoke-" + secrets.token_hex(4))
    os.makedirs(odir, exist_ok=True)
    logpath = os.path.join(odir, "worker.log")
    db = "st_" + secrets.token_hex(4)
    expected = a.n + SMOKE_EXTRA_EVENTS
    try:
        hdirty = harness_dirty()
    except Exception as e:  # noqa: BLE001
        hdirty = "unreadable: %s" % scrub(e)
    try:
        wasm, wsha, wbytes = build_artifacts()
        wbin = worker_binary_info()
        facts["worker_binary"] = wbin
        say("worker binary: sha256=%s vcs.revision=%s vcs.modified=%s" % (wbin.get("sha256"), wbin.get("vcs_revision"), wbin.get("vcs_modified")))
        c = Container(suffix)
        c.start()
        digest = sh(["docker", "image", "inspect", "--format", "{{index .RepoDigests 0}}", PG_IMAGE]).stdout.strip()
        say("container %s (%s), image %s, port %s" % (c.name, c.cid[:12], digest or PG_IMAGE, c.port))
        facts["pg_image_digest"] = digest
        wargs = ["--batch-flush-enter-rate", "1"] + a.worker_arg
        w = Worker(c, db, wargs, logpath)
        w.prepare()
        schema = c.sql("SELECT string_agg(DISTINCT n.nspname, ',') FROM pg_class cl JOIN pg_namespace n ON n.oid = cl.relnamespace "
                       "WHERE cl.relname IN ('event_history', 'workflow_payloads', 'workflow_instances') AND cl.relkind IN ('r', 'p')", db=db)
        if schema != "public":
            raise Refuse("event_history/workflow_payloads/workflow_instances are in schema(s) %r, not public; the audit triggers assume public" % schema)
        c.sql(smoke_audit_sql(), db=db)
        w.start()
        code, r = http("POST", w.api + "/api/definitions", w.key,
                       {"name": "stepthroughput", "wasm_bytes_base64": base64.b64encode(open(wasm, "rb").read()).decode()}, timeout=180)
        if code not in (200, 201):
            raise Fail("deploy answered %s: %s" % (code, scrub(str(r))[:200]))
        # Everything the A2-A4 scan reads is written after this offset, so nothing the worker did before the run can colour them.
        log_off = os.path.getsize(logpath)
        t0 = now()
        rid = None
        for attempt in range(5):
            code, r = http("POST", "%s/api/workflows/stepthroughput/start" % w.api, w.key, {"input": {"n": a.n}, "entry_point": "StepLoop"}, timeout=60)
            if code in (200, 201) and isinstance(r, dict) and r.get("id"):
                rid = r["id"]
                break
            if code == 429:
                time.sleep(0.2 * (attempt + 1))
                continue
            raise Fail("start answered %s: %s" % (code, scrub(str(r))[:200]))
        if rid is None:
            raise Fail("start still refused after 5 attempts")
        outcome, result = "timeout", None
        deadline = t0 + a.run_timeout
        while now() < deadline:
            code, x = http("GET", "%s/api/workflows/%s" % (w.api, rid), w.key, timeout=15)
            st = x.get("status") if isinstance(x, dict) else None
            if st == "done":
                outcome, result = "done", decode_result(x)
                break
            if st in ("failed", "terminated", "cancelled"):
                outcome = st
                break
            if w.proc.poll() is not None:
                outcome = "worker_died"
                break
            time.sleep(0.25)
        e2e = now() - t0
        facts.update({"outcome": outcome, "result": result, "run_id": rid, "e2e_s": round(e2e, 3), "n": a.n, "expected_events": expected})
        try:
            with open(logpath, "rb") as f:  # bytes: the offset is a byte offset, and one stray non-UTF-8 byte must not abort the run
                data = f.read()
            lf, evidence = smoke_log_facts(data, log_off)
            facts.update(lf)
            facts["log_ok"] = True
            run_lines = data[log_off:].decode(errors="replace").splitlines()
            facts["compaction_log_lines"] = {t: sum(1 for l in run_lines if t in l) for t in COMPACTION_LOG}
        except OSError as e:
            facts["log_ok"] = False
            facts["log_error"] = str(e)
        facts.update(smoke_sql_facts(c, db, rid, outcome))
        facts.update(smoke_role_facts(c, db))
        try:
            facts["show_synchronous_commit"] = c.sql("SHOW synchronous_commit")
            facts["show_shared_preload_libraries"] = c.sql("SHOW shared_preload_libraries")
        except Fail as e:
            facts["show_error"] = scrub(str(e))[:200]
        w.stop()
        rows = smoke_verdicts(facts, a.n, expected)
        exit_code = smoke_exit(rows)
    except Refuse as e:
        say("UNMEASURED: " + str(e))
        exit_code = 2
    except Fail as e:
        say("FAILED: " + str(e))
        exit_code = 1
    finally:
        if w is not None:
            w.stop()
        for p in list(REGISTRY["workers"]):
            try:
                p.send_signal(signal.SIGTERM)
                p.wait(timeout=25)
            except Exception:  # noqa: BLE001
                p.kill()
        if c is not None:
            try:
                c.sql("DROP DATABASE IF EXISTS %s WITH (FORCE)" % db, timeout=60)
            except Exception as e:  # noqa: BLE001
                say("drop database failed: " + scrub(e))
            try:
                c.remove()
            except Exception as e:  # noqa: BLE001
                say("CONTAINER REMOVAL FAILED: %s" % e)
                exit_code = 1
        write_scrubbed(logpath, os.path.join(odir, "worker.scrubbed.log"))
    say("")
    for i, name, st, detail, pre in rows:
        say("%s %-62s %s %s  %s" % (i, name, pre, st, detail))
    if facts:
        say("facts: " + json.dumps({k: v for k, v in facts.items() if k not in ("result", "qmd5_by_class")}, sort_keys=True))
        say("result: " + json.dumps(facts.get("result")))
        say("qmd5 by class (via_batch, finalize_txn, md5, rows): " + json.dumps(facts.get("qmd5_by_class")))
    if exit_code != 0:
        for k, v in evidence.items():
            for line in v:
                say("evidence %s: %s" % (k, line[:400]))
        if w is not None:
            say("last 50 worker-log lines:\n" + scrub(w.tail(50)))
    row = {"kind": "smoke", "ts": utc(), "args": {"n": a.n, "run_timeout": a.run_timeout, "worker_arg": a.worker_arg}, "worker_args": ["--batch-flush-enter-rate", "1"] + a.worker_arg,
           "facts": facts, "verdicts": [list(r) for r in rows], "exit": exit_code, "wall_s": round(now() - t_begin, 1), "scrubbed_log": os.path.join(odir, "worker.scrubbed.log")}
    try:
        prov = provenance(base=False)
        row.update(prov)
        row["harness_dirty"] = hdirty  # read before the run; non-empty: the committed run_py_blob above is not the file that ran
        with open(a.out, "a") as o:
            o.write(scrub(json.dumps(row, sort_keys=True)) + "\n")
    except Exception as e:  # noqa: BLE001
        say("could not write the smoke row: %s" % scrub(e))
    say("exit=%d" % exit_code)
    return exit_code


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--suite", action="store_true")
    ap.add_argument("--skip-optional", action="store_true")
    ap.add_argument("--label", default="adhoc")
    ap.add_argument("--role", choices=["headline", "diagnostic", "check"], default="headline")
    ap.add_argument("--smoke", choices=["batch"], help="the batch-mode regression smoke (cleat#4919): one worker, forced batch mode, one run; no measurement")
    ap.add_argument("--n", type=int, default=None, help="steps per run (default 5000; 3000 with --smoke)")
    ap.add_argument("--runs", type=int, default=5)
    ap.add_argument("--warmup-n", type=int, default=2000)
    ap.add_argument("--concurrent", type=int, default=1)
    ap.add_argument("--pg-arg", action="append", default=[])
    ap.add_argument("--worker-arg", action="append", default=[])
    ap.add_argument("--run-timeout", type=float, default=None, help="seconds (default 300; 180 with --smoke)")
    ap.add_argument("--max-load", default="auto")
    ap.add_argument("--rtt-n", type=int, default=1000)
    ap.add_argument("--no-rtt", action="store_true")
    ap.add_argument("--rtt-only", action="store_true", help="run only the round-trip probe (no worker, no guest) against a fresh container")
    ap.add_argument("--out", default=DEFAULT_OUT)
    ap.add_argument("--self-test", action="store_true")
    a = ap.parse_args()
    if a.self_test:
        return self_test()
    if a.smoke:
        # Before everything below: a smoke records no benchmark row, so it needs neither the idle-load reading (a macOS sysctl), nor the
        # harness-committed gate, nor --role.
        err = validate_smoke_args(a)
        if err:
            print(err, file=sys.stderr)
            return 1
        return smoke_batch(a)
    if a.n is None:
        a.n = 5000
    if a.run_timeout is None:
        a.run_timeout = 300
    if a.role == "headline" and (a.pg_arg or a.worker_arg or a.concurrent > 1) and not a.suite:
        print("usage: --role headline takes no --pg-arg, --worker-arg or --concurrent > 1; use --role diagnostic", file=sys.stderr)
        return 1
    if a.role == "check" and os.path.abspath(a.out) == COMMITTED_OUT:
        print("usage: --role check refuses the committed raw.jsonl as --out", file=sys.stderr)
        return 1
    if a.suite:
        a.role = "headline"
    if a.role in ("headline", "diagnostic") and harness_dirty():
        print("UNMEASURED: harness not committed (git status --porcelain over %s is non-empty); commit it first" % " ".join(HARNESS_PATHS))
        return 2
    suffix = os.environ.get("CLEW_SESSION") or "local"
    exit_code = 1
    c = None

    def on_signal(signum, frame):
        raise SystemExit(128 + signum)
    signal.signal(signal.SIGTERM, on_signal)
    signal.signal(signal.SIGINT, on_signal)
    os.makedirs(TMP, exist_ok=True)
    out = open(a.out, "a")

    def writer(row):
        out.write(scrub(json.dumps(row, sort_keys=True)) + "\n")
        out.flush()
    try:
        L0 = load_now()
        if a.max_load == "auto":
            max_load, rule = max(2.0, 2 * L0), "auto: max(2.0, 2*L0)"
        else:
            max_load, rule = float(a.max_load), "explicit"
        wasm, wsha, wbytes = build_artifacts()
        hid = host_identity()
        prov = provenance()
        c = Container(suffix)
        c.start()
        digest = sh(["docker", "image", "inspect", "--format", "{{index .RepoDigests 0}}", PG_IMAGE]).stdout.strip()
        ver = c.sql("SELECT version()")
        others = len([n for n in sh(["docker", "ps", "--format", "{{.Names}}"]).stdout.split() if n != c.name])
        base = dict(hid)
        base.update(prov)
        base.update({"wasm_sha256": wsha, "wasm_bytes": wbytes, "pg_image": PG_IMAGE, "pg_image_digest": digest, "pg_version": ver})
        ctx = {"wasm": wasm, "L0": L0, "max_load": max_load, "max_load_rule": rule, "base": base, "rtt_n": a.rtt_n,
               "other_containers": others}
        say("container %s (%s), volumes %s, port %s" % (c.name, c.cid[:12], c.volumes, c.port))
        if a.suite:
            specs = suite_spec(a.skip_optional)
        else:
            specs = [{"rtt_only": a.rtt_only, "label": a.label, "role": a.role, "n": a.n, "runs": a.runs, "warmup_n": a.warmup_n, "concurrent": a.concurrent,
                      "pg_args": a.pg_arg, "worker_args": a.worker_arg, "run_timeout": a.run_timeout, "rtt": not a.no_rtt,
                      "d1": any(p.startswith("shared_preload_libraries=pg_stat_statements") for p in a.pg_arg), "expected": "measure"}]
        codes, all_rows = {}, []
        h3 = None
        for i, spec in enumerate(specs):
            ec, counts, rows = (run_rtt_only if spec.get("rtt_only") else run_invocation)(c, spec, ctx, writer)
            codes[spec["label"]] = (ec, counts, spec["expected"])
            all_rows += rows
            writer({"kind": "suite_invocation", "label": spec["label"], "exit": ec, "counts": counts, "expected": spec["expected"]})
            if a.suite and spec["label"] == "H2":
                med = {}
                for lab in ("H1", "H2"):
                    v = sorted(r["steps_per_s"] for r in all_rows if r.get("kind") == "run" and r["label"] == lab and r["phase"] == "measured"
                               and r["status"] == "ok" and r.get("steps_per_s"))
                    med[lab] = v[len(v) // 2] if v else None
                if None not in med.values() and abs(med["H1"] - med["H2"]) > 0.10 * (med["H1"] + med["H2"]) / 2:
                    h3 = {"added": True, "medians": med}
                    specs.insert(i + 1, dict(spec, label="H3"))
                else:
                    h3 = {"added": False, "medians": med}
        verdicts = {}
        if a.suite:
            d5 = [r for r in all_rows if r.get("kind") == "run" and r["label"] == "D5"]
            verdicts["d5_p4a_fired"] = any("P4a" in r.get("reasons", []) for r in d5)
            verdicts["d5_batch_mode"] = any(r.get("p4a_hits", {}).get(P4A_BATCH, 0) > 0 for r in d5)
            verdicts["d5_write_failures"] = any(r.get("p4a_hits", {}).get(t, 0) > 0 for r in d5 for t in P4A_WRITE)
            verdicts["h3"] = h3
        writer({"kind": "suite" if a.suite else "single", "container": c.name, "container_id": c.cid, "volumes": c.volumes, "pg_image_digest": digest,
                "L0": L0, "max_load": max_load, "max_load_rule": rule, "verdicts": verdicts, "stopped": utc(),
                "invocations": {k: {"exit": v[0], "counts": v[1], "expected": v[2]} for k, v in codes.items()}})
        measure = [v[0] for v in codes.values() if v[2] == "measure"]
        probes = [v for v in codes.values() if v[2] == "probe"]
        # a probe's run statuses never change the exit; only an invocation-level failure that happened before any run did
        probe_fail = any(v[0] == 1 and sum(v[1].values()) == 0 for v in probes)
        exit_code = 1 if (1 in measure or probe_fail) else (2 if 2 in measure else 0)
    except Refuse as e:
        say("UNMEASURED: " + str(e))
        exit_code = 2
    except Fail as e:
        say("FAILED: " + str(e))
        exit_code = 1
    finally:
        for p in list(REGISTRY["workers"]):
            try:
                p.send_signal(signal.SIGTERM)
                p.wait(timeout=25)
            except Exception:  # noqa: BLE001
                p.kill()
        for p in list(REGISTRY["procs"]):
            p.kill()
        if c is not None:
            try:
                c.remove()
            except Exception as e:  # noqa: BLE001
                say("CONTAINER REMOVAL FAILED: %s" % e)
                exit_code = 1
        out.close()
    return exit_code


# ------------------------------------------------------------------ self-test
def self_test():
    bad = []

    def eq(name, got, want):
        if got != want:
            bad.append("%s: got %r want %r" % (name, got, want))

    eq("ps mm:ss", parse_ps_time("0:01.23"), 1.23)
    eq("ps h:mm:ss", parse_ps_time("1:02:03.04"), 3723.04)
    eq("cpu.stat", parse_cpu_stat("usage_usec 1500000\nuser_usec 1\n"), 1.5)
    eq("loadavg", parse_loadavg("{ 2.10 3.70 4.00 }\n"), 2.10)
    for junk in ("{ }", "garbage", "{ 0.00 0 0 }"):
        try:
            parse_loadavg(junk)
            bad.append("loadavg %r did not raise" % junk)
        except ValueError as e:
            if "load unreadable" not in str(e):
                bad.append("loadavg %r wrong text %s" % (junk, e))
    eq("interp mid", interp([(0, 0.0), (10, 10.0)], 5), 5.0)
    eq("interp outside", interp([(0, 0.0), (10, 10.0)], 11), None)
    m = 'cleat_compaction_events_deleted_total{a="1"} 2\ncleat_compaction_events_deleted_total{a="2"} 3\n# x\n'
    eq("metric two series", metric_sum(m, "cleat_compaction_events_deleted_total"), ("ok", 5.0))
    eq("metric absent", metric_sum("cleat_other 1\n", "cleat_compaction_events_deleted_total"), ("absent", None))
    eq("metric failed scrape", metric_sum(None, "x"), ("unreadable", None))
    eq("metric prefix collision", metric_sum("cleat_replay_steps_total_x 1\n", "cleat_replay_steps_total"), ("absent", None))
    SECRETS[:] = ["pw1", "pw2", "key1"]
    s = scrub('{"msg":"dsn pw1 and key1 and \\"pw2\\""}')
    if any(x in s for x in ("pw1", "pw2", "key1")):
        bad.append("scrub left a secret: " + s)
    SECRETS[:] = []

    # P4a: the six texts as the worker emits them (JSON for the worker's own logger; Go's default text handler for the
    # package-level slog calls in engine/adaptive_flush.go and engine/flush_retry.go), plus three negatives.
    j = lambda m: json.dumps({"time": "2026-12-10T13:04:05Z", "level": "WARN", "msg": m, "consecutive": 3})
    t = lambda lvl, m: "2026/12/10 13:04:05 %s %s rate=555.1" % (lvl, m)
    pos = [t("INFO", P4A_BATCH), t("WARN", P4A_WRITE[0]), j(P4A_WRITE[1]), j(P4A_WRITE[2]), j(P4A_WRITE[3]), j(P4A_WRITE[4]),
           j(P4A_BATCH), j(P4A_WRITE[0])]
    for line in pos:
        if not p4a_scan([line]):
            bad.append("P4a missed " + line[:80])
    for line in (t("INFO", P4A_BATCH_EXIT), j("loaded compaction state"), j("event write failed")):
        if p4a_scan([line]):
            bad.append("P4a matched a negative: " + line[:80])
    eq("batch open", batch_open([t("INFO", P4A_BATCH), j("x")]), True)
    eq("batch closed", batch_open([t("INFO", P4A_BATCH), t("INFO", P4A_BATCH_EXIT)]), False)

    # P5 settle with a fake clock
    def fake(reads, step=1.0):
        st = {"t": 0.0, "i": 0}

        def read():
            r = reads[min(st["i"], len(reads) - 1)]
            st["i"] += 1
            return r

        def sleep(d):
            st["t"] += d
        return read, (lambda: st["t"]), sleep
    r, cl, sl = fake([(10 + 3 * i, 0) for i in range(10)])
    o = settle_p5(r, cl, sl, "per_step", 6, (10, 0))
    eq("p5 (a) moving counter passes at the 3rd read", (o["ok"], o["settle_s"]), (True, 2.0))
    r, cl, sl = fake([(10, 0)])
    o = settle_p5(r, cl, sl, "per_step", 100, (10, 0))
    eq("p5 (b) fails at the bound", o["ok"], False)
    if "xact_commit delta 0 < steps 100 after 15s" not in (o["reason"] or ""):
        bad.append("p5 (b) reason text: %s" % o["reason"])
    r, cl, sl = fake([(50, 6000)])
    o = settle_p5(r, cl, sl, "no_per_step", 6000, (10, 0))
    eq("p5 (c) no_per_step passes", o["ok"], True)
    r, cl, sl = fake([(6010, 6000)])
    o = settle_p5(r, cl, sl, "no_per_step", 6000, (10, 0))
    eq("p5 (d) flag did not take effect", (o["ok"], "the flag did not take effect" in (o["reason"] or "")), (False, True))

    # classifier
    def ctx(**kw):
        d = {"settings_ok": True, "marker_ok": True, "p4a_hits": {}, "batch_open_at_start": False,
             "compaction": (("ok", 0.0), ("ok", 0.0)), "after_scrape_failed": False, "run_outcome": "done",
             "result": {"steps": 100, "first_ns": 0, "last_ns": 4 * 10 ** 9}, "steps_expected": 100, "e2e_s": 5.0, "profile": "per_step",
             "p5": {"ok": True}, "load_before": 1.0, "load_after": 1.0, "max_load": 2.0}
        d.update(kw)
        return d

    def case(name, want_status, want_reason, want_in=(), text=None, **kw):
        o = classify(ctx(**kw))
        eq(name + " status", o["status"], want_status)
        eq(name + " reason", o["reason"], want_reason)
        for r in want_in:
            if r not in o["reasons"]:
                bad.append("%s: %s not in reasons %s" % (name, r, o["reasons"]))
        if text and text not in " ".join(o["reason_text"].values()):
            bad.append("%s: reason text %r not found in %r" % (name, text, o["reason_text"]))
    case("pass", "ok", None)
    case("P0", "unmeasured", "P0", settings_ok=False, text="settings not verified")
    case("P4a batch", "unmeasured", "P4a", p4a_hits={P4A_BATCH: 1}, text="adaptive flusher entered batch mode x1")
    case("P4a write", "unmeasured", "P4a", p4a_hits={P4A_WRITE[1]: 2}, text="suspending the run with a backoff x2")
    case("P4a open at start", "unmeasured", "P4a", batch_open_at_start=True, text="already open at run start")
    case("P4b", "unmeasured", "P4b", compaction=(("ok", 0.0), ("ok", 4.0)), text="moved 0.0 -> 4.0")
    case("P4b absent", "unmeasured", "P4b", compaction=(("absent", None), ("absent", None)), text="unreadable")
    case("P2 replayed", "unmeasured", "P2", result={"error": "replayed", "steps": 100, "stamped": 99}, text="replay")
    case("P1 steps", "unmeasured", "P1", result={"steps": 99, "first_ns": 0, "last_ns": 4 * 10 ** 9})
    case("P3a", "unmeasured", "P3a", e2e_s=3.0, text="not in (0")
    case("P3b", "unmeasured", "P3b", e2e_s=9.0, text="half of e2e")
    case("P3b not for no_per_step", "ok", None, profile="no_per_step", e2e_s=40.0)
    case("P5", "unmeasured", "P5", p5={"ok": False, "reason": "xact_commit delta 1 < steps 100 after 15s"}, text="xact_commit delta 1")
    case("P6", "unmeasured", "P6", load_before=3.0, text="exceeds max 2.00")
    case("P6 unreadable", "unmeasured", "P6", load_before=None, text="load unreadable")
    case("order: P4a before P6", "unmeasured", "P4a", want_in=("P4a", "P6"), p4a_hits={P4A_BATCH: 1}, load_after=9.0)
    case("replayed reports P2 not P1/P3", "unmeasured", "P2", result={"error": "replayed", "steps": 100, "stamped": 99})
    case("D5-shaped timeout is unmeasured P4a", "unmeasured", "P4a", want_in=("P4a", "P1"), run_outcome="timeout", result=None,
         p4a_hits={P4A_WRITE[1]: 3}, p5=None, after_scrape_failed=False, text="backoff")
    case("plain timeout is failed", "failed", "P1", run_outcome="timeout", result=None, p5=None)
    case("failed with the bound line", "unmeasured", "P4a", run_outcome="failed", result=None, p4a_hits={P4A_WRITE[3]: 1}, p5=None)
    case("worker died, scrape failed: P4b n/a and failed", "failed", "P1", run_outcome="worker_died", result=None, p5=None,
         after_scrape_failed=True, compaction=(("ok", 0.0), ("unreadable", None)))
    case("K1-shaped: replayed and compaction moved", "unmeasured", "P4b", want_in=("P4b", "P2"),
         result={"error": "replayed", "steps": 100, "stamped": 50}, compaction=(("ok", 0.0), ("ok", 7.0)))
    o = classify(ctx(run_outcome="worker_died", result=None, p5=None, after_scrape_failed=True, compaction=(("ok", 0.0), ("unreadable", None))))
    eq("P4b n/a on died + failed scrape", o["checks"]["P4b"], "n/a")
    # order fixed
    eq("order", CHECK_ORDER, ["P0", "P4a", "P4b", "P2", "P1", "P3a", "P3b", "P5", "P6"])
    # the round-trip probe's row guard: a loop that made fewer round trips than declared, or a step_shape that is not the engine's count
    def lp(m, e):
        return {"round_trips_per_iter": m, "expected_round_trips": e}

    def rttrow(**kw):
        d = {"select1": lp(1.0, 1), "select_param": lp(2.0, 2), "step_shape": lp(8.0, 8)}
        d.update(kw)
        return d
    eq("rtt good row", rtt_problem(rttrow()), None)
    eq("rtt collapsed step_shape", "made 1.00 round trips per iteration, declared 8" in (rtt_problem(rttrow(step_shape=lp(1.0, 8))) or ""), True)
    eq("rtt step_shape declared 5, measured 5", "the engine's flush makes 8" in (rtt_problem(rttrow(step_shape=lp(5.0, 5))) or ""), True)
    eq("rtt select_param measured 1", "select_param made 1.00" in (rtt_problem(rttrow(select_param=lp(1.0, 2))) or ""), True)
    eq("rtt row from before the count", "no measured round-trip count" in (rtt_problem({"select1": {}, "select_param": {}, "step_shape": {}}) or ""), True)
    # the suite runs the batch-mode known-positive LAST: three runs spinning on retries raise the load average, and every measured
    # invocation after it fails the load check (P6)
    eq("suite: D5 is last", suite_spec(False)[-1]["label"], "D5")
    eq("suite: D5 is last (skip-optional)", suite_spec(True)[-1]["label"], "D5")
    # role separation and names
    c = Container("local")
    eq("name prefix", c.name.startswith("cleat-st4885-pg-local-"), True)
    # ---- the batch-mode smoke (cleat#4919): smoke_verdicts over fixture facts, no Docker
    N = SMOKE_N

    def sf(**kw):
        d = {"outcome": "done", "result": {"steps": N, "first_ns": 1, "last_ns": 2}, "log_ok": True, "batch_entered": 4, "batch_exited": 3,
             "tenant_lines": 0, "write_hits": {t: 0 for t in SMOKE_WRITE}, "sql_ok": True, "audit_steps": N, "pre_final_steps": N,
             "batch_steps": 1400, "direct_steps": N - 1400, "event_count": N, "fin_kinds": {"event_history:DELETE": N, "workflow_payloads:UPDATE": 1},
             "fin_both_xids": 1, "role_ok": True, "worker_conns_as_app": 4, "app_rolsuper": False, "app_bypassrls": False}
        d.update(kw)
        return d

    def sv(name, facts, want_exit, want):
        rows = smoke_verdicts(facts, N, N)
        got = {r[0]: r[2] for r in rows}
        eq("smoke %s exit" % name, smoke_exit(rows), want_exit)
        for k, v in want.items():
            eq("smoke %s %s" % (name, k), got.get(k), v)
        eq("smoke %s has eight rows" % name, [r[0] for r in rows], ["A%d" % i for i in range(1, 9)])
    sv("all pass", sf(), 0, {"A%d" % i: "PASS" for i in range(1, 9)})
    sv("A8 superuser", sf(app_rolsuper=True), 1, {"A8": "FAIL", "A3": "PASS"})
    sv("A8 bypassrls", sf(app_bypassrls=True), 1, {"A8": "FAIL"})
    sv("A8 no visible worker session is UNMEASURED, not FAIL", sf(worker_conns_as_app=0), 2, {"A8": "UNMEASURED"})
    sv("A8 role read failed", sf(role_ok=False, role_error="psql failed"), 2, {"A8": "UNMEASURED", "A1": "PASS"})
    sv("A1 timeout", sf(outcome="timeout", result=None, fin_both_xids=0), 1, {"A1": "FAIL"})
    sv("A1 replayed", sf(result={"error": "replayed", "steps": N}), 1, {"A1": "FAIL"})
    sv("A1 short result", sf(result={"steps": N - 1}), 1, {"A1": "FAIL"})
    sv("A2 never entered", sf(batch_entered=0), 1, {"A2": "FAIL", "A7": "PASS"})
    sv("A3 tenant line", sf(tenant_lines=1), 1, {"A3": "FAIL"})
    sv("A4 20 retries (the red run's count)", sf(write_hits=dict({t: 0 for t in SMOKE_WRITE}, **{P4A_WRITE[0]: 20})), 1, {"A4": "FAIL"})
    sv("A4 adaptive flush failed", sf(write_hits=dict({t: 0 for t in SMOKE_WRITE}, **{"adaptive flush failed": 1})), 1, {"A4": "FAIL"})
    sv("A5 one step short", sf(audit_steps=N - 1), 1, {"A5": "FAIL"})
    sv("A5 event_count too high", sf(event_count=N + 1), 1, {"A5": "FAIL"})
    sv("A6 one step rescued", sf(pre_final_steps=N - 1), 1, {"A6": "FAIL", "A5": "PASS"})
    sv("A7 no batch step", sf(batch_steps=0, direct_steps=N), 1, {"A7": "FAIL"})
    # A ready-finalize wrote 500 rows in one multi-row transaction: those rows are finalize's, not the run's, so they must not count as a flush.
    sv("ready finalize rescued 500", sf(pre_final_steps=N - 500, batch_steps=0, direct_steps=N - 500), 1, {"A6": "FAIL", "A7": "FAIL"})
    # The engine-mutant shape: finalize alone supplied every row, so A5 passes and only A6 and A7 can say the per-step paths wrote nothing.
    sv("engine mutant: finalize wrote everything", sf(pre_final_steps=1500, batch_steps=0, direct_steps=1500), 1,
       {"A1": "PASS", "A5": "PASS", "A6": "FAIL", "A7": "FAIL"})
    sv("audit read failed", sf(sql_ok=False, sql_error="psql failed"), 2, {"A5": "UNMEASURED", "A6": "UNMEASURED", "A7": "UNMEASURED", "A1": "PASS"})
    sv("finalize marker did not fire", sf(fin_both_xids=0, fin_kinds={}), 2, {"A5": "UNMEASURED", "A6": "UNMEASURED", "A7": "UNMEASURED"})
    sv("only one finalize kind is not a finalize xid", sf(fin_both_xids=0, fin_kinds={"event_history:DELETE": N}), 2, {"A6": "UNMEASURED"})
    sv("log unreadable", sf(log_ok=False), 2, {"A2": "UNMEASURED", "A3": "UNMEASURED", "A4": "UNMEASURED", "A5": "PASS"})
    sv("FAIL dominates UNMEASURED", sf(batch_entered=0, sql_ok=False, sql_error="x"), 1, {"A2": "FAIL", "A6": "UNMEASURED"})
    sv("a failed run needs no finalize marker", sf(outcome="failed", result=None, fin_both_xids=0, fin_kinds={}, audit_steps=3, pre_final_steps=3,
                                                   batch_steps=0, direct_steps=3, event_count=3), 1, {"A1": "FAIL", "A5": "FAIL", "A6": "FAIL", "A7": "FAIL"})
    # The log scan counts the lines #4919's red run printed (pasted from it), and only the part after the offset.
    red = ('2026/12/10 17:09:11 WARN retrying event flush op="batch flush (1 events)" attempt=1 '
           'prevErr="pq: cleat.tenant_id is not set -- tenant context required for RLS-scoped query (P0001)"')
    before = "2026/12/10 17:09:00 WARN retrying event flush op=\"x\" prevErr=\"pq: cleat.tenant_id is not set\"\n"
    body = before + "2026/12/10 17:09:10 INFO " + P4A_BATCH + " rate=555.1\n" + red + "\n" + json.dumps({"msg": "adaptive flush failed"}) + "\n"
    lf, ev = smoke_log_facts(body, len(before.encode()))
    eq("smoke log: entered", lf["batch_entered"], 1)
    eq("smoke log: tenant lines", lf["tenant_lines"], 1)
    eq("smoke log: retry hit", lf["write_hits"][SMOKE_WRITE[0]], 1)
    eq("smoke log: adaptive flush failed hit", lf["write_hits"]["adaptive flush failed"], 1)
    eq("smoke log: the line before the offset is not counted", smoke_log_facts(body, 0)[0]["tenant_lines"], 2)
    eq("smoke log: evidence is verbatim", ev["tenant"], [red])
    # The audit SQL carries every batch marker, and the markers name the two statements the batch path can use.
    sql = smoke_audit_sql()
    for mk in SMOKE_BATCH_MARKERS:
        eq("audit sql has marker %s" % mk, ("position('%s' in " % mk) in sql, True)
    eq("markers", SMOKE_BATCH_MARKERS, ["jsonb_populate_recordset", "batch_flush_events"])
    # The worker binary's vcs stamp, as `go version -m` prints it.
    stamp = "\tbuild\tvcs=git\n\tbuild\tvcs.revision=60da2ee724e2bd7f4acb83faad0e855ea2c796be\n\tbuild\tvcs.modified=false\n"
    eq("vcs stamp", parse_vcs_stamp(stamp), {"vcs_revision": "60da2ee724e2bd7f4acb83faad0e855ea2c796be", "vcs_modified": "false"})
    eq("vcs stamp absent", parse_vcs_stamp("path\tx\n"), {"vcs_revision": None, "vcs_modified": None})
    eq("a non-UTF-8 byte before the offset does not raise", smoke_log_facts(b"\xff\xfe junk\n" + body.encode(), len(b"\xff\xfe junk\n") + len(before.encode()))[0]["tenant_lines"], 1)
    # The run id is put in SQL only when it is a plain identifier.
    eq("run id uuid", bool(RUN_ID_RE.match("0b9f3c1e-5d2a-4f61-8a77-1c2d3e4f5a6b")), True)
    eq("run id injection", bool(RUN_ID_RE.match("x'; DROP TABLE t; --")), False)
    eq("run id empty", bool(RUN_ID_RE.match("")), False)
    class _NoSQL:  # a container that must not be asked anything
        def sql(self, *a, **k):
            raise AssertionError("sql reached with a bad run id")
    class _Rec:  # records every statement; answers the raw-row reads with fixture rows
        def __init__(self):
            self.q = []

        def sql(self, q, **k):
            self.q.append(q)
            if q.startswith("SELECT step, via_batch, xid"):
                return "1|f|10\n2|t|11\n3|t|12\n"
            if q.startswith("SELECT DISTINCT xid, kind"):
                return "12|workflow_payloads:UPDATE\n12|event_history:DELETE\n"
            if "GROUP BY kind" in q:
                return "workflow_payloads:UPDATE|1\nevent_history:DELETE|2\n"
            return "" if "GROUP BY 1, 2, 3" in q else "0"
    rec = _Rec()
    got = smoke_sql_facts(rec, "db", "0b9f3c1e-5d2a-4f61-8a77-1c2d3e4f5a6b", "done")
    eq("sql facts success path", (got["sql_ok"], got["audit_steps"], got["pre_final_steps"], got["batch_steps"], got["direct_steps"],
                                  got["rescued_by_done"], got["fin_both_xids"]), (True, 3, 2, 1, 1, 1, 1))
    eq("sql facts keep fin_kinds counts", got["fin_kinds"], {"workflow_payloads:UPDATE": 1, "event_history:DELETE": 2})
    eq("sql facts keep history_left", got["history_left"], 0)
    # smoke_classify fixtures
    U, D = "workflow_payloads:UPDATE", "event_history:DELETE"
    cl = smoke_classify([(i, False, "520") for i in range(2347)] + [(i, True, "3da") for i in range(2347, N)], [("9", U), ("9", D)])
    eq("classify (a) healthy green", (cl["pre_final_steps"], cl["batch_steps"], cl["direct_steps"], cl["fin_both_xids"], cl["rescued_by_done"],
                                      cl["rescued_by_non_done_finalize"]), (N, 653, 2347, 1, 0, 0))
    cl = smoke_classify([(i, False, "520") for i in range(139)] + [(i, False, "420") for i in range(139, 145)], [("420", U)])
    eq("classify (b) red shape", (cl["pre_final_steps"], cl["rescued_by_non_done_finalize"], cl["rescued_by_done"], cl["fin_non_done_xids"]), (139, 6, 0, 1))
    cl = smoke_classify([(i, False, "9") for i in range(N)], [("9", U), ("9", D)])
    eq("classify (c) engine mutant", (cl["pre_final_steps"], cl["rescued_by_done"], cl["fin_both_xids"]), (0, N, 1))
    cl = smoke_classify([(i, False, "5") for i in range(5)], [("5", D)])
    eq("classify (d) DELETE-only is not finalize", (cl["pre_final_steps"], cl["direct_steps"], cl["fin_non_done_xids"], cl["fin_both_xids"]), (5, 5, 0, 0))
    cl = smoke_classify([(1, False, "5"), (1, False, "9"), (2, False, "9")], [("9", U), ("9", D)])
    eq("classify (e) written directly and again in finalize", (cl["audit_steps"], cl["pre_final_steps"], cl["direct_steps"], cl["rescued_by_done"]), (2, 1, 1, 1))
    # row parsers: the t/f conversion is tested where it happens
    cl = smoke_classify(smoke_parse_ins("1|t|100\n2|f|101\n"), [])
    eq("parse p1 f is direct", (cl["batch_steps"], cl["direct_steps"]), (1, 1))
    for badrow in ("1|true|100", "1|t"):
        try:
            smoke_parse_ins(badrow)
            raised = False
        except ValueError:
            raised = True
        eq("parse p2 %r raises" % badrow, raised, True)
    eq("parse p3 fin", smoke_parse_fin("100|workflow_payloads:UPDATE\n"), [("100", "workflow_payloads:UPDATE")])
    eq("bad run id makes every SQL fact UNMEASURED", smoke_sql_facts(_NoSQL(), "db", "x'; --", "done")["sql_ok"], False)
    # The image: a pure function, so it holds however the shell is set up.
    eq("image default", pg_image_from({}), "postgres:17")
    eq("image override", pg_image_from({"ST4885_PG_IMAGE": "x@sha256:1"}), "x@sha256:1")
    # Per-mode defaults: `--smoke batch` alone is 3000 / 180; an explicit --n wins; no smoke leaves the parser's None for main() to resolve to 5000 / 300.
    def ns(**kw):
        d = dict(suite=False, rtt_only=False, n=None, run_timeout=None, out=DEFAULT_OUT)
        d.update(kw)
        return argparse.Namespace(**d)
    x = ns()
    eq("smoke defaults err", validate_smoke_args(x), None)
    eq("smoke defaults", (x.n, x.run_timeout, x.out), (3000, 180, SMOKE_OUT))
    x = ns(n=5000)
    validate_smoke_args(x)
    eq("smoke explicit n", x.n, 5000)
    eq("smoke refuses --suite", validate_smoke_args(ns(suite=True)) is not None, True)
    eq("smoke refuses --rtt-only", validate_smoke_args(ns(rtt_only=True)) is not None, True)
    eq("smoke refuses the committed rows file", validate_smoke_args(ns(out=COMMITTED_OUT)) is not None, True)
    # The log the workflow uploads is the scrubbed copy: every registered secret is gone from it.
    import tempfile
    with tempfile.TemporaryDirectory() as td:
        src, dst = os.path.join(td, "worker.log"), os.path.join(td, "worker.scrubbed.log")
        SECRETS[:] = ["sup3rsecret", "appPW123", "apikey-xyz"]
        open(src, "w").write("a sup3rsecret b\nappPW123\nBearer apikey-xyz\nplain line\n")
        eq("scrubbed copy written", write_scrubbed(src, dst), True)
        got = open(dst).read()
        SECRETS[:] = []
        for sec in ("sup3rsecret", "appPW123", "apikey-xyz"):
            if sec in got:
                bad.append("scrubbed log still holds a registered secret: " + sec)
        eq("scrubbed copy keeps the rest", "plain line" in got, True)
        eq("scrubbed copy of a missing file", write_scrubbed(os.path.join(td, "nope"), dst), False)
    if bad:
        print("SELF-TEST FAILED:")
        for b in bad:
            print("  " + b)
        return 1
    print("self-test ok")
    return 0


if __name__ == "__main__":
    sys.exit(main())
