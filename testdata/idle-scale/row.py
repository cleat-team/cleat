#!/usr/bin/env python3
"""One measurement row for cleat#4554: N long-lived runs suspended in a long wait, an idle window, then a
trickle of updates whose p50/p99 time-to-settled-promise is measured from the database's own clock.

    row.py --lang go|python --n 1000 --label go-n1000 \
           --updates 200 --update-seconds 100 --idle-seconds 60 --wait-ms 3600000 \
           --out docs/benchmarks/idle-long-lived-runs/raw.jsonl [--gate-only]

One row = ONE PostgreSQL container (ephemeral host port, removed with `docker rm -f -v` on every exit
path) + ONE local cleat-worker process (started and stopped by pid; never pkill). No container whose name
does not start with NAME_PREFIX is ever touched, and the row refuses to run beside a second PostgreSQL
container it did not create.

Every API call carries `Authorization: Bearer <the key minted for this row>`: the worker defaults
--require-auth on (cmd/cleat-worker/config.go:199) and only /healthz, /livez, /readyz and /metrics answer
without a credential (auth/middleware.go), so a deploy, a start or an update without it is a 401.

Exit: 0 the row ran and its status is ok, 1 the row failed (an unexpected error or an interrupt), 2
UNMEASURED (a gate or precondition refused; the row is still appended). The three statuses are distinct
because a failed row and an unmeasured one send the reader to different places. The database password and
the API key are scrubbed from everything this driver prints or records.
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
import time
import urllib.error
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import parse as ip  # noqa: E402

NAME_PREFIX = "cleat-cleat-4554-scale-report"
I = os.path.join(os.environ.get("TMPDIR", "/tmp"), "idlescale")
WORKER = os.path.join(I, "bin", "cleat-worker")
TENANT = "00000000-0000-0000-0000-000000000000"
SETTLE_BOUND_S = 30  # the bound step 14 waits for promises to settle; a pending sample is censored at it


def sh(cmd, timeout=60, check=False):
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=timeout)
    if check and p.returncode != 0:
        raise RuntimeError("%s failed (%d): %s" % (cmd[:3], p.returncode, p.stderr.strip()[-300:]))
    return p


def now():
    return time.time()


def utc(t=None):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(t if t is not None else now()))


class Refuse(Exception):
    """A gate or a precondition refused: the row is UNMEASURED (exit 2)."""


# ------------------------------------------------------------------ host gates
def avail_gib():
    p = sh(["df", "-k", "/System/Volumes/Data"])
    return int(p.stdout.splitlines()[1].split()[3]) / 1048576.0


def swap_baseline():
    f = os.path.join(I, "swap-baseline")
    if not os.path.exists(f):
        m = re.search(r"used = ([\d.]+)M", sh(["sysctl", "-n", "vm.swapusage"]).stdout)
        open(f, "w").write(m.group(1) if m else "0")
    return float(open(f).read())


def host_readings():
    r = {"disk_free_gib": round(avail_gib(), 2)}
    vs = sh(["vm_stat"]).stdout
    m = re.search(r"page size of (\d+) bytes", vs)
    ps = int(m.group(1)) if m else 16384
    pg = {k: int(v) for k, v in re.findall(r"Pages ([a-z ]+):\s+(\d+)\.", vs)}
    avail = sum(pg.get(k, 0) for k in ("free", "inactive", "speculative", "purgeable")) * ps
    r["host_avail_mib"] = round(avail / (1 << 20))
    lv = sh(["sysctl", "-n", "kern.memorystatus_vm_pressure_level"]).stdout.strip()
    r["host_pressure_level"] = int(lv) if lv.isdigit() else None
    sw = re.search(r"used = ([\d.]+)M", sh(["sysctl", "-n", "vm.swapusage"]).stdout)
    r["swap_used_mib"] = float(sw.group(1)) if sw else None
    r["load_avg_1m"] = float(sh(["sysctl", "-n", "vm.loadavg"]).stdout.strip("{} \n").split()[0])
    return r


def gate(reading, midrow=False):
    """The disk floor is 55 GiB at row start and 50 GiB mid-row: CONTRACT.md says do not start below 55 and
    remove the container and stop if free disk falls below 50. A mid-row check uses the lower floor so a
    row already running is torn down only at the contract's stop line."""
    floor = 50 if midrow else 55
    if reading["disk_free_gib"] < floor:
        raise Refuse("disk gate: %.1f GiB free, need %d" % (reading["disk_free_gib"], floor))
    if reading["host_avail_mib"] < 3 * 1024:
        raise Refuse("host available memory %d MiB < 3 GiB" % reading["host_avail_mib"])
    if reading["host_pressure_level"] is not None and reading["host_pressure_level"] >= (4 if midrow else 2):
        raise Refuse("kern.memorystatus_vm_pressure_level=%s" % reading["host_pressure_level"])
    if reading["swap_used_mib"] is not None and reading["swap_used_mib"] - swap_baseline() > 1024:
        raise Refuse("swap grew by more than 1 GiB over the phase-start reading")


# CONTRACT.md caps this task at ONE database container on a host that allows two database task containers.
# That budget is about DATABASE containers, not PostgreSQL ones: a mysql:8 or an mssql/server container is
# another task's database and counts against the same two. A postgres-only match (this used to be
# "\tpostgres") reads such a host as zero and lets this harness become the third.
DB_IMAGE_MARKERS = ("postgres", "mysql", "mariadb", "mssql", "sqlserver", "cockroach", "oracle",
                    "mongo", "redis", "cassandra", "clickhouse", "tidb")


def is_db_image(image):
    low = image.lower()
    return any(m in low for m in DB_IMAGE_MARKERS)


def other_containers():
    """(own, n_other, n_db): own = this task's containers, n_other = every other container on the host,
    n_db = the other DATABASE containers (any engine, not PostgreSQL only)."""
    own, other, db = [], [], []
    for line in sh(["docker", "ps", "--format", "{{.Names}} {{.Image}}"]).stdout.splitlines():
        # A space separates the fields, not \t: a template that rendered the escape literally would
        # leave the image empty, and an empty image makes every database container read as absent --
        # the exact under-count this gate exists to prevent. A name and an image reference contain no
        # whitespace, so one space is unambiguous.
        parts = line.split()
        if not parts:
            continue
        name, image = parts[0], (parts[1] if len(parts) > 1 else "")
        if name.startswith(NAME_PREFIX):
            own.append(name)
        else:
            other.append(name)
            if is_db_image(image):
                db.append(name)
    return own, len(other), len(db)


# ------------------------------------------------------------------ http / metrics
def http(method, url, key=None, body=None, timeout=30, raw_body=None):
    h = {}
    data = None
    if raw_body is not None:
        data = raw_body.encode() if isinstance(raw_body, str) else raw_body
        h["Content-Type"] = "application/json"
    elif body is not None:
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
    try:
        return code, json.loads(raw) if raw else None
    except ValueError:
        return code, raw.decode(errors="replace")


def resident_runs(addr):
    """(n, ok): a non-200, unreadable body or a foreign page is ok=False, never 0. A real metrics page with
    the series absent is 0 (cleat#4474: a worker with residency exports it from start-up)."""
    c, body = http("GET", addr + "/metrics", timeout=5)
    if c != 200 or not isinstance(body, str):
        return None, False
    real = False
    for line in body.splitlines():
        if not line or line.startswith("#"):
            continue
        if line.startswith("cleat_"):
            real = True
        if line.startswith("cleat_resident_runs"):
            f = line.split()
            if len(f) >= 2:
                try:
                    return float(f[-1]), True
                except ValueError:
                    return None, False
    return 0.0, real


def ps_time(pid):
    """Cumulative CPU seconds from `ps -o time=`: MM:SS.ss or H:MM:SS."""
    out = sh(["ps", "-o", "time=", "-p", str(pid)]).stdout.strip()
    if not out:
        raise RuntimeError("ps could not read pid %d (did the worker exit?)" % pid)
    parts = out.split(":")
    try:
        if len(parts) == 3:
            return int(parts[0]) * 3600 + int(parts[1]) * 60 + float(parts[2])
        if len(parts) == 2:
            return int(parts[0]) * 60 + float(parts[1])
    except ValueError:
        pass
    raise RuntimeError("unparseable ps time %r" % out)


class Row:
    def __init__(self, a):
        self.a = a
        self.rand = secrets.token_hex(3)
        self.pg = "%s-pg-%s" % (NAME_PREFIX, self.rand)
        self.pw = secrets.token_hex(12)
        self.key = None
        self.proc = None
        self.created = False  # True once THIS row's container exists, so down() can check its removal
        self.summary = {}
        self.t0 = now()
        self.started_at = None

    def scrub(self, text):
        t = str(text)
        for s in (self.pw, self.key):
            if s:
                t = t.replace(s, "***")
        return t

    def psql(self, q, timeout=30):
        p = sh(["docker", "exec", self.pg, "psql", "-U", "cleat", "-d", "cleat", "-At", "-F", "|", "-c", q], timeout=timeout)
        if p.returncode != 0:
            raise RuntimeError("psql failed: " + self.scrub(p.stderr)[-300:])
        return p.stdout.strip()

    # ---- container + worker
    def up(self):
        own, _, _ = other_containers()
        if own:
            raise Refuse("another container of this task is running (never two rows at once): %d" % len(own))
        sh(["docker", "run", "-d", "--name", self.pg, "--memory", "1g", "-e", "POSTGRES_USER=cleat",
            "-e", "POSTGRES_DB=cleat", "-e", "POSTGRES_PASSWORD=" + self.pw, "-p", "127.0.0.1::5432", "postgres:16"], check=True)
        self.created = True
        t = now() + 60
        while now() < t:
            if sh(["docker", "exec", self.pg, "pg_isready", "-h", "127.0.0.1", "-U", "cleat", "-d", "cleat"]).returncode == 0:
                break
            time.sleep(1)
        else:
            raise Refuse("postgres not ready after 60 s")
        self.port = sh(["docker", "port", self.pg, "5432/tcp"]).stdout.strip().rsplit(":", 1)[1]
        self.owner_dsn = "postgres://cleat:%s@127.0.0.1:%s/cleat?sslmode=disable" % (self.pw, self.port)
        self.app_dsn = "postgres://cleat_app:%s@127.0.0.1:%s/cleat?sslmode=disable" % (self.pw, self.port)
        mg = sh([WORKER, "--db", self.owner_dsn, "--migrate-only"], timeout=180)
        if mg.returncode != 0:
            raise RuntimeError("migrate-only failed: " + self.scrub(mg.stdout + mg.stderr)[-400:])
        self.psql("ALTER ROLE cleat_app LOGIN PASSWORD '%s'" % self.pw)
        out = sh([WORKER, "--db", self.owner_dsn, "--generate-api-key", TENANT], timeout=60)
        m = re.search(r"Key:\s+(\S+)", out.stdout)
        if not m:
            raise RuntimeError("no api key minted: " + self.scrub(out.stdout + out.stderr)[-300:])
        self.key = m.group(1)
        ins = sh(["docker", "image", "inspect", "-f", "{{.Id}}|{{range .RepoDigests}}{{.}} {{end}}", "postgres:16"]).stdout.strip()
        self.image_id, self.image_digest = (ins.split("|") + ["", ""])[:2]

    def start_worker(self):
        """A LOCAL process. --rate-limit 0 or the 1,000-run burst is 429'd; --api-addr 127.0.0.1:0 because a
        fixed port would collide; the bound port is read back from the worker's own JSON log on STDERR."""
        self.log = open(os.path.join(I, "worker-%s.log" % self.rand), "w+")
        self.proc = subprocess.Popen(
            [WORKER, "--db", self.app_dsn, "--api-addr", "127.0.0.1:0", "--rate-limit", "0"],
            stdout=self.log, stderr=subprocess.STDOUT, text=True)
        t = now() + 90
        addr = None
        while now() < t:
            if self.proc.poll() is not None:
                raise RuntimeError("worker exited at start: " + self.scrub(self.tail(15)))
            self.log.flush()
            with open(self.log.name) as f:
                for line in f:
                    try:
                        rec = json.loads(line)
                    except ValueError:
                        continue
                    if rec.get("msg") == "HTTP API listening" and rec.get("addr"):
                        addr = rec["addr"]
                        break
            if addr:
                break
            time.sleep(0.5)
        if not addr:
            raise RuntimeError("no 'HTTP API listening' line within 90 s: " + self.scrub(self.tail(15)))
        self.api = "http://" + addr
        t = now() + 90
        while now() < t:
            c, _ = http("GET", self.api + "/metrics", timeout=3)
            if c == 200:
                return
            if self.proc.poll() is not None:
                raise RuntimeError("worker exited before /metrics: " + self.scrub(self.tail(15)))
            time.sleep(1)
        raise RuntimeError("/metrics not up 90 s after the API bound")

    def tail(self, n=15):
        try:
            self.log.flush()
            with open(self.log.name) as f:
                return "".join(f.readlines()[-n:])
        except OSError:
            return ""

    def down(self):
        if self.proc and self.proc.poll() is None:
            self.proc.send_signal(signal.SIGTERM)
            try:
                self.proc.wait(timeout=20)
            except subprocess.TimeoutExpired:
                self.proc.kill()  # only this pid, never a pattern
                self.proc.wait(timeout=10)
        # check=True: a removal that FAILED must be recorded as failed, not as the "cleanup: ok" the
        # committed row would otherwise carry. Only a container this row created is removed, so a row
        # refused before `docker run` does not turn a missing container into a spurious failure.
        if self.created:
            sh(["docker", "rm", "-f", "-v", self.pg], check=True)

    # ---- readings
    def deploy(self, name, path):
        b = open(path, "rb").read()
        c, body = http("POST", self.api + "/api/definitions", self.key,
                       {"name": name, "wasm_bytes_base64": base64.b64encode(b).decode()}, timeout=180)
        if c not in (200, 201):
            raise RuntimeError("deploy %s answered %s: %s" % (name, c, str(body)[:200]))

    def start_run(self, name, inp, entry):
        for attempt in range(6):
            c, r = http("POST", "%s/api/workflows/%s/start" % (self.api, name), self.key,
                        {"input": inp, "entry_point": entry}, timeout=60)
            if c in (200, 201) and isinstance(r, dict) and r.get("id"):
                return r["id"]
            if c == 429 or c >= 500:
                time.sleep(min(2 ** attempt, 8))
                continue
            raise RuntimeError("start answered %s: %s" % (c, str(r)[:200]))
        raise RuntimeError("start still failing after 6 attempts")

    def start_batch(self, name, inp, entry, count):
        ids, errors, last = [], 0, None
        with cf.ThreadPoolExecutor(8) as ex:
            futs = [ex.submit(self.start_run, name, inp, entry) for _ in range(count)]
            for f in futs:
                try:
                    ids.append(f.result())
                except Exception as e:  # noqa: BLE001
                    errors += 1
                    last = str(e)[:200]
        return ids, errors, last

    def lease_sql(self, defname):
        return ("SELECT count(*) FILTER (WHERE l.status = 'ready' AND l.next_wake_at > now() + interval '30 minutes' "
                "AND l.next_wake_at < now() + interval '80 minutes') AS settled, "
                "count(*) FILTER (WHERE l.status <> 'ready') AS not_ready, count(*) AS total, "
                "min(extract(epoch FROM l.next_wake_at - now())) AS wake_min_s, "
                "max(extract(epoch FROM l.next_wake_at - now())) AS wake_max_s "
                "FROM workflow_leases l JOIN workflow_payloads p ON p.id = l.id WHERE p.def_name = '%s'" % defname)

    def lease_snapshot(self, defname):
        o = self.psql(self.lease_sql(defname))
        f = o.split("|")
        if len(f) != 5:
            raise RuntimeError("lease snapshot unreadable: %r" % o)
        return {"settled": int(f[0]), "not_ready": int(f[1]), "total": int(f[2]),
                "wake_min_s": float(f[3]) if f[3] else None, "wake_max_s": float(f[4]) if f[4] else None}

    def one_lease(self, run_id):
        o = self.psql("SELECT l.status, (l.next_wake_at > now() + interval '30 minutes') AS waiting, "
                      "extract(epoch FROM l.next_wake_at - now()) FROM workflow_leases l WHERE l.id = '%s'" % run_id)
        if not o:
            return None
        f = o.split("|")
        return {"status": f[0], "waiting": f[1] == "t", "wake_in_s": float(f[2]) if f[2] else None}


def main():
    # gate() creates $TMPDIR/idlescale/swap-baseline on its first call, so the directory must exist before
    # --gate-only too; without this the cheap pre-flight raises FileNotFoundError and exits 1 with a
    # traceback instead of printing "gate closed: ..." and exiting 2.
    os.makedirs(I, exist_ok=True)
    if "--gate-only" in sys.argv[1:]:
        try:
            hr = host_readings()
            own, n_other, n_db = other_containers()
            gate(hr)
            if own or n_db > 1:
                raise Refuse("own containers=%d other database containers=%d" % (len(own), n_db))
            print("gate open", json.dumps(hr))
            return 0
        except Refuse as e:
            print("gate closed: %s" % e)
            return 2
    ap = argparse.ArgumentParser()
    ap.add_argument("--lang", required=True, choices=["go", "python"])
    ap.add_argument("--n", type=int, required=True)
    ap.add_argument("--label", required=True)
    ap.add_argument("--updates", type=int, default=200)
    ap.add_argument("--update-seconds", type=float, default=100.0)
    ap.add_argument("--idle-seconds", type=float, default=60.0)
    ap.add_argument("--wait-ms", type=int, default=3600000)
    ap.add_argument("--out", required=True)
    a = ap.parse_args()
    defname = "idlescale_" + a.lang
    entry = "update_in_a_long_wait" if a.lang == "go" else "idle_updates"
    wasm = os.path.join(I, "wasm", "go", "main.wasm") if a.lang == "go" else os.path.join(I, "wasm", "py", "idle_updates.wasm")
    base = {"phase": "row", "utc": utc(), "row": a.label, "lang": a.lang, "n": a.n, "wait_ms": a.wait_ms,
            "update_rate_per_s": a.updates / a.update_seconds, "update_seconds": a.update_seconds,
            "updates_requested": a.updates, "concurrency": 10, "resident_max_runs": 1024,
            "resident_window_cap": "5m0s", "idle_pass_period": "30s", "pg_image": "postgres:16",
            # Paths are recorded relative to the harness's own $TMPDIR/idlescale, never as a session path.
            "worker_binary": "$TMPDIR/idlescale/" + os.path.relpath(WORKER, I),
            "wasm_path": "$TMPDIR/idlescale/" + os.path.relpath(wasm, I), "entry": entry}
    if os.path.exists(wasm):
        b = open(wasm, "rb").read()
        import hashlib
        base.update({"wasm_bytes": len(b), "wasm_sha256": hashlib.sha256(b).hexdigest()})
    else:
        base.update({"wasm_bytes": None, "wasm_sha256": None})
    base["base_sha"] = sh(["git", "rev-parse", "HEAD"]).stdout.strip()
    base.update({k: v for k, v in host_readings().items()})
    base["container"] = None
    row = {"status": "ok", "reason": None, "precondition": {}, "idle": {}, "trickle": {}, "cleanup": None}
    R = Row(a)
    status, reason, rc = "ok", None, 0

    def bye(*_):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, bye)
    try:
        hr = host_readings()
        own, n_other, n_db = other_containers()
        # N = 10,000 is a quiet-host measurement (the report's §6 rule): on a busy host the row is bounded
        # out and recorded UNMEASURED rather than run, so the rule is enforced here and not only in prose.
        if a.n >= 10000 and hr["load_avg_1m"] > 3:
            raise Refuse("N=%d needs a quiet host: 1-minute load %.2f > 3" % (a.n, hr["load_avg_1m"]))
        gate(hr)
        if n_db > 1:
            raise Refuse("more than one other database container (%d): wait, do not stop one" % n_db)
        base.update({"other_containers_n": n_other, "other_db_n": n_db})
        R.up()
        base.update({"container": R.pg, "pg_image_id": R.image_id, "pg_image_digest": R.image_digest})
        R.start_worker()
        base["worker_pid"] = R.proc.pid
        # Empty-worker CPU baseline AFTER start-up: sample at +20 s and +40 s and take the 20 s delta, so the
        # start-up work is not charged to the baseline (it would inflate it and bias the per-N figure down).
        time.sleep(20)
        c0, rss = ps_time(R.proc.pid), int(sh(["ps", "-o", "rss=", "-p", str(R.proc.pid)]).stdout.strip() or 0)
        time.sleep(20)
        c1 = ps_time(R.proc.pid)
        base["idle"] = {"baseline_cpu_s": c1 - c0, "baseline_window_s": 20.0,
                        "baseline_cpu_pct": (c1 - c0) / 20.0 * 100.0, "rss_mib": rss / 1024.0}
        R.deploy(defname, wasm)
        # Step 9: the first run alone, waiting for its lease to prove it reached the wait. For Python this is
        # also what forces the component compile; python_compile_s is the ELAPSED TIME OF THIS POLL, not a log line.
        t0 = now()
        first_id = R.start_run(defname, {"wait_ms": a.wait_ms}, entry)
        bound = 300 if a.lang == "python" else 60
        t = now() + bound
        last = None
        while now() < t:
            last = R.one_lease(first_id)
            if last and last["status"] == "ready" and last["waiting"]:
                break
            time.sleep(1)
        else:
            raise RuntimeError("the first run did not reach its wait within %d s (last lease %r): %s" % (bound, last, R.scrub(R.tail(15))))
        compile_s = now() - t0
        # Step 10: the remaining N-1, 8 parallel starters. 200/201 = started; 429/5xx retried; anything else fails.
        ids, errors, last_err = R.start_batch(defname, {"wait_ms": a.wait_ms}, entry, a.n - 1)
        ids = [first_id] + ids
        base["start_201"] = len(ids)
        base["start_errors"] = errors
        if errors or len(ids) != a.n:
            raise RuntimeError("only %d of %d runs started (%d errors, last: %s); a burst that half-fails is not measured"
                               % (len(ids), a.n, errors, last_err))
        # Step 11: every run suspended in the long wait. Bound 15 min, printed when it expires.
        t = now() + 900
        snap, rr, readable = None, None, False
        while now() < t:
            snap = R.lease_snapshot(defname)
            rr, readable = resident_runs(R.api)
            pre = ip.idle_precondition(dict(snap, resident_runs=rr, resident_runs_readable=readable), a.n)
            if pre["ok"]:
                break
            time.sleep(2)
        else:
            pre = ip.idle_precondition(dict(snap or {}, resident_runs=rr, resident_runs_readable=readable), a.n)
            raise Refuse("runs not all suspended in the long wait after 900 s: %s (last snapshot %r, resident_runs=%r readable=%s)"
                         % (pre["reason"], snap, rr, readable))
        snap = R.lease_snapshot(defname)
        rr, readable = resident_runs(R.api)
        pre = ip.idle_precondition(dict(snap, resident_runs=rr, resident_runs_readable=readable), a.n)
        row["precondition"] = dict(snap, resident_runs=rr, resident_runs_readable=readable,
                                   python_compile_s=compile_s if a.lang == "python" else None,
                                   first_run_wait_s=compile_s, settle_s=now() - t0, precondition=pre)
        if not pre["ok"]:
            raise Refuse("idle precondition failed: " + pre["reason"])
        # Step 12: the idle window.
        load0 = float(sh(["sysctl", "-n", "vm.loadavg"]).stdout.strip("{} \n").split()[0])
        c0 = ps_time(R.proc.pid)
        rss_peak = 0.0
        gauges = []
        t = now() + a.idle_seconds
        while now() < t:
            # Mid-row disk/memory guard (50 GiB floor): a row that writes while other tasks write is
            # exactly the case CONTRACT.md's stop line is for, and this loop is where a four-minute row
            # spends its first 60 s. It raises Refuse, which the finally below tears down like any other.
            gate(host_readings(), midrow=True)
            n, ok = resident_runs(R.api)
            gauges.append(n if ok else None)
            rss_peak = max(rss_peak, int(sh(["ps", "-o", "rss=", "-p", str(R.proc.pid)]).stdout.strip() or 0) / 1024.0)
            time.sleep(5)
        c1 = ps_time(R.proc.pid)
        load1 = float(sh(["sysctl", "-n", "vm.loadavg"]).stdout.strip("{} \n").split()[0])
        cpu = c1 - c0
        base["idle"].update({"seconds": a.idle_seconds, "cpu_s": cpu, "cpu_pct": cpu / a.idle_seconds * 100.0,
                             "cpu_pct_baseline": base["idle"]["baseline_cpu_pct"],
                             "peak_rss_mib": rss_peak, "load_1m_start": load0, "load_1m_end": load1,
                             "resident_runs_samples": gauges})
        # Step 13: the trickle. Round-robin over DISTINCT runs; do not poll promises during it.
        issued, ok202, errors, promise_ids = 0, 0, 0, []
        gap = a.update_seconds / a.updates
        t0 = now()
        last_gate = t0
        for k in range(a.updates):
            # The trickle is the writing phase; the same 50 GiB mid-row floor applies here. The update pace
            # is ~0.5 s, so the host reading runs every ~5 s rather than on every request.
            if now() - last_gate >= 5:
                gate(host_readings(), midrow=True)
                last_gate = now()
            target = ids[k % len(ids)]
            c, r = http("POST", "%s/api/workflows/%s/update/bump" % (R.api, target), R.key,
                        raw_body=json.dumps({"i": k}), timeout=30)
            issued += 1
            if c == 202 and isinstance(r, dict) and r.get("promise_id"):
                ok202 += 1
                promise_ids.append(r["promise_id"])
            else:
                errors += 1
            wait_until = t0 + (k + 1) * gap
            if wait_until > now():
                time.sleep(wait_until - now())
        # Step 14: wait <= 30 s for settlement (bounded), then ONE join read from the database's own clock.
        def pending_count():
            o = R.psql("SELECT count(*) FROM workflow_promises WHERE promise_id = ANY('{%s}') AND status = 'pending'"
                       % ",".join(promise_ids)) if promise_ids else "0"
            return int(o) if o.isdigit() else -1
        t_last = now()
        t = t_last + SETTLE_BOUND_S
        settle_s = None
        while now() < t:
            if pending_count() == 0:
                settle_s = now() - t_last
                break
            time.sleep(1)
        q = ("SELECT p.status, extract(epoch FROM p.resolved_at) - extract(epoch FROM r.created_at) AS secs, "
             "p.result::text FROM workflow_promises p JOIN workflow_update_requests r ON r.promise_id = p.promise_id "
             "WHERE p.promise_id = ANY('{%s}')" % ",".join(promise_ids)) if promise_ids else None
        records = []
        if q:
            for line in R.psql(q).splitlines():
                f = line.split("|")
                secs = float(f[1]) if len(f) > 1 and f[1] else None
                records.append({"status": f[0], "secs": secs, "result": f[2] if len(f) > 2 else None})
        try:
            trickle = ip.summarise_trickle(issued, records, SETTLE_BOUND_S * 1000)
        except ip.Unmeasured as e:
            raise Refuse(str(e))
        trickle.update({"http_202": ok202, "errors": errors, "settle_s": settle_s,
                        "settle_bound_ms": SETTLE_BOUND_S * 1000})
        # The known positive: a labelled few promises must carry the handler's own JSON, not just "resolved".
        checked, bad = 0, []
        for rec in records:
            if checked >= 5:
                break
            if rec["status"] != "resolved" or not rec["result"]:
                continue
            try:
                v = json.loads(rec["result"])
            except ValueError:
                bad.append(rec["result"])
                checked += 1
                continue
            checked += 1
            if not isinstance(v, dict) or "n" not in v or v["n"] < 1:
                bad.append(rec["result"])
        trickle["handler_results_checked"] = checked
        trickle["handler_results_bad"] = bad
        base["trickle"] = trickle
        if trickle["unaccounted"]:
            row["reason"] = "%d of %d update requests have no promise row (CreatePromise is warn-only)" % (trickle["unaccounted"], issued)
        if bad or checked == 0:
            status, rc = "unmeasured", 2
            row["reason"] = "the handler's own JSON was not found in the promises' results: checked=%d bad=%r" % (checked, bad)
        if trickle["censored_ms"] is not None:
            row.setdefault("notes", []).append(
                "p99 is censored: %d of %d promises still pending at the %d s settle bound; report p99 >= %d ms beside the settled p99"
                % (trickle["pending"], issued, SETTLE_BOUND_S, trickle["censored_ms"]))
    except Refuse as e:
        status, reason, rc = "unmeasured", "UNMEASURED: " + str(e), 2
    except KeyboardInterrupt:
        # A failed row exits 1, like any other failure, not 2: 2 is reserved for UNMEASURED. A re-run
        # driver using `||` must not read an interrupted row as the same thing as a refused one.
        status, reason, rc = "failed", "interrupted", 1
    except Exception as e:  # noqa: BLE001
        import traceback
        status, reason, rc = "failed", "%s: %s @%s" % (type(e).__name__, str(e)[:300], traceback.format_exc().splitlines()[-3].strip()), 1
    finally:
        try:
            R.down()
            row["cleanup"] = "ok"
        except Exception as e:  # noqa: BLE001
            row["cleanup"] = "failed: %s" % R.scrub(e)
        base["cleanup"] = row["cleanup"]
    row["status"] = status
    row["reason"] = row.get("reason") or reason
    row["wall_s"] = now() - R.t0
    for k in ("precondition", "idle", "trickle"):
        base[k] = row.get(k) or base.get(k) or {}
    base.update({"status": row["status"], "reason": row["reason"], "cleanup": row["cleanup"], "wall_s": row["wall_s"]})
    if row.get("notes"):
        base["notes"] = row["notes"]
    out = R.scrub(json.dumps(base, sort_keys=True, default=str))
    with open(a.out, "a") as f:
        f.write(out + "\n")
    s = json.loads(out)
    print("row %s: status=%s reason=%s wall=%.0fs" % (a.label, s.get("status"), s.get("reason"), s.get("wall_s")))
    return rc


if __name__ == "__main__":
    sys.exit(main())
