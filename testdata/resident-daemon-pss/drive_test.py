#!/usr/bin/env python3
# cleat#4426: the row/scheduler paths that no real row exercised, through a SCRIPTED docker (`drive.run` and `drive.EventStream` replaced), no Docker needed.
# Each case drives `cmd_row` (or one `Row` call) end to end: the failing docker call, the evidence collection, cleanup by ledger, the attempt record, and
# `judge.disposition` (what `--decide` prints). Run: python3 -I drive_test.py
import json, os, subprocess, sys, tempfile, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import drive, judge

fails = []
def chk(name, cond):
    print(("ok   " if cond else "FAIL ") + name)
    if not cond: fails.append(name)

CAMP = {"built_sha": "s", "worker_sha256": "w", "wasm_sha256": "p", "wasm_unpatched_sha256": "u", "go_image_id": "sha256:g", "go_image_repodigest": "g", "pg_image_id": "sha256:p",
        "pg_image_repodigest": "p", "L_MIB": 2304, "SOFT_MIB": 1844, "ROW_LIMIT_MIB": 2816, "PREFLIGHT_MEM_MIB": 4660, "toolchain": "t", "bin_extra": []}


class FakeStream:
    def __init__(self, clock=None, sleep=None): self.lines = []
    def start(self, since_s): pass
    def alive(self): return True
    def saw(self, t): return False
    def await_token(self, t, until): return False
    def lines_until(self, until): return []
    def stop(self): return True


def own_lock(td, token="t-1"):
    """A lock directory in `td` that records THIS process, and the environment that names it (every case calls this)."""
    L = td + "/lock"; os.makedirs(L, exist_ok=True)
    open(L + "/token", "w").write(token + "\n"); open(L + "/kids", "w").write(drive.proc_id(os.getpid()) + "\n")
    for f in ("clients", "observers", "pid"): open(L + "/" + f, "w").write("")
    os.environ.update(RDPSS_LOCK_DIR=L, RDPSS_LOCK_TOKEN=token)
    return L


def ledger(td, inv, *lines, legacy=False):
    """A ledger file; `format gated-1` first unless `legacy` (an ec913b40 ledger)."""
    os.makedirs(td + "/ledger", exist_ok=True)
    open(td + "/ledger/" + inv, "w").write("\n".join(([] if legacy else [drive.LEDGER_FORMAT]) + list(lines)) + "\n")


class Fake:
    """A scripted docker. `script(argv, fake)` may return (rc, out, err) or None for the default behaviour, or raise TimeoutExpired."""
    def __init__(self, script=None):
        self.script = script; self.containers = {}; self.calls = []; self.kws = []; self.started_at = "2026-12-15T05:00:00.000000000Z"

    def __call__(self, argv, timeout=30, stdin=None, gate=None, before_release=None, after_exit=None, env=None):
        """Like drive.run: a gated call runs before_release first and after_exit last, as run() does."""
        self.calls.append(list(argv)); self.kws.append(dict(gate=gate, before_release=before_release, after_exit=after_exit, env=env))
        if before_release: before_release()
        r = self._do(argv, timeout, stdin)
        if after_exit: after_exit(r[0], r[2])
        return r

    def _do(self, argv, timeout, stdin):
        a = argv[1:]
        if self.script:
            r = self.script(a, self, timeout)
            if r is not None: return r
        if a[:2] == ["system", "info"]: return 0, "2026-12-15T05:00:00.000000000Z\n", ""
        if a[0] in ("ps", "stats"): return 0, "", ""
        if a[0] == "create":
            name = a[a.index("--name") + 1]; run = [x for x in a if x.startswith("cleat.run=")][0][len("cleat.run="):]
            self.containers[name] = run; return 0, "id-" + name + "\n", ""
        if a[0] == "start": return 0, "", ""
        if a[0] == "rm": [self.containers.pop(x, None) for x in a]; return 0, "", ""
        if a[0] == "inspect":
            n = a[-1]
            if n not in self.containers: return 1, "", "Error response from daemon: No such container: " + n + "\n"
            if "cleat.run" in " ".join(a): return 0, self.containers[n] + "\n", ""
            if "CgroupnsMode" in " ".join(a): return 0, "private\n", ""
            return 0, "true|0|false|0|%s\n" % self.started_at, ""
        if a[0] == "exec":
            cmd = a[2:]
            if cmd[:2] == ["pg_isready", "-h"]: return 0, "", ""
            if cmd == ["cat", "/proc/meminfo"]: return 0, "MemTotal: 16000000 kB\nMemAvailable: 9000000 kB\n", ""
            return 1, "", "scripted: unhandled exec"
        if a[0] == "logs": return 0, "", ""
        return 1, "", "scripted: unhandled " + " ".join(a)


def setup(script=None, wait_s="600"):
    td = tempfile.mkdtemp(prefix="rdpss-dt.")
    os.makedirs(td + "/ledger"); json.dump(CAMP, open(td + "/campaign.json", "w"))
    f = Fake(script); own_lock(td)
    drive.run = f; drive.EventStream = FakeStream
    os.environ.update(RDPSS_START_CUTOFF_EPOCH=str(int(time.time()) + 3600), RDPSS_WAIT_S=wait_s, RDPSS_SESSION="t", RDPSS_ROW_S="4", RDPSS_DISK_LOW_FLAG=td + "/none")
    return td, f


def last_attempt(td):
    return judge.load_records(td)[-1]


# ---- one docker call: what a TimeoutExpired becomes
r = drive.Row("/nonexistent", CAMP, "idle", 4, "a", "1-1", [], "t")
def raising(argv, timeout=30, stdin=None, **kw): raise subprocess.TimeoutExpired(argv, timeout)
drive.run = raising
r.pre_deadline = time.monotonic() + 5
try: r.docker(["stats", "--no-stream"], 60); got = None
except drive.Abort as e: got = (e.kind, e.cls)
except Exception as e: got = (type(e).__name__, None)
chk("docker: a call clipped by the preflight deadline that times out is preflight_expired (not a harness_exception)", got == ("preflight_expired", "none"))
r.pre_deadline = time.monotonic() + 500
try: r.docker(["stats", "--no-stream"], 60); got = None
except drive.Abort as e: got = (e.kind, e.cls)
except Exception as e: got = (type(e).__name__, None)
chk("docker: an ordinary timeout inside the preflight window is a retryable exec_timeout", got == ("exec_timeout", "retry"))
r.deadline = time.monotonic() + 5
try: r.docker(["inspect", "x"], 60); got = None
except drive.Abort as e: got = (e.kind, e.cls)
except Exception as e: got = (type(e).__name__, None)
chk("docker: a call clipped by the row deadline that times out is row_deadline, retryable", got == ("row_deadline", "retry"))
r.deadline = time.monotonic() - 1
try: r.docker(["inspect", "x"], 60); got = None
except drive.Abort as e: got = (e.kind, e.cls)
except Exception as e: got = (type(e).__name__, None)
chk("docker: a call after the row deadline never starts", got == ("row_deadline", "retry"))

# ---- preflight expiry through cmd_row: the last sample of the window is clipped by the deadline
def slow_stats(a, f, t):
    if a[:2] == ["system", "info"] and getattr(f, "n_info", 0) >= 1: raise subprocess.TimeoutExpired(a, t)
    if a[:2] == ["system", "info"]: f.n_info = getattr(f, "n_info", 0) + 1
    return None
td, f = setup(slow_stats, wait_s="3")
rc = drive.cmd_row(td, "idle", "4", "a", "1-1", [])
rec = last_attempt(td)
chk("preflight expiry through cmd_row: exit 4, recorded preflight_expired, no try consumed", rc == 4 and rec["state"] == "preflight_expired")
chk("preflight expiry: --decide still says run (retryable, not a stop)", judge.disposition(judge.load_records(td), CAMP, "idle-4-a")[0] == "run")
chk("preflight expiry: nothing is left in the ledger", drive.ledger_pending(td, "") == [] and f.containers == {})

# ---- a worker that exits in the health phase; the log read then times out, or names a refusal
def worker_script(logs):
    def s(a, f, t):
        if a[0] == "exec" and a[1].endswith("-w"):
            return 1, "", "Error response from daemon: container is not running"
        if a[0] == "inspect" and a[-1].endswith("-w") and "StartedAt" in " ".join(a):
            f.n_w = getattr(f, "n_w", 0) + 1
            return (0, "true|0|false|0|A\n", "") if f.n_w == 1 else (0, "false|%s|false|0|A\n" % logs["exit"], "")
        if a[0] == "logs":
            if logs.get("timeout"): raise subprocess.TimeoutExpired(a, t)
            return 0, logs["text"], ""
        return None
    return s
for label, logs, want_kind, want_cls, want_disp in [
        ("exit with the log read timing out", dict(exit=1, timeout=True), "worker_exited", "retry", "retry"),
        ("exit with an unrelated log", dict(exit=1, text="connection refused\n"), "worker_exited", "retry", "retry"),
        ("exit with a log that names a refused flag", dict(exit=2, text="flag provided but not defined: -x\n"), "boot_refused", "stop", "stop")]:
    td, f = setup(worker_script(logs))
    rc = drive.cmd_row(td, "idle", "4", "a", "2-2", [])
    rec = last_attempt(td); ab = rec.get("abort") or {}
    chk("health-phase worker exit, %s: recorded %s/%s" % (label, want_kind, want_cls), rec["state"] == "classified" and ab.get("kind") == want_kind and rec["class"] == want_cls)
    chk("health-phase worker exit, %s: cleanup verified, ledger and containers empty" % label, f.containers == {} and drive.ledger_pending(td, "") == [] and rc == 1)
    d = judge.disposition(judge.load_records(td), CAMP, "idle-4-a")[0]
    chk("health-phase worker exit, %s: --decide says %s" % (label, want_disp), d == want_disp or (want_disp == "stop" and d.startswith("stop")))
    chk("health-phase worker exit, %s: the exit is recorded even when the log is unavailable" % label, "worker_logs" in rec["row"]["evidence_unavailable"] or rec["row"].get("worker_logs_tail") is not None)

# ---- an exec that times out while the worker is still running is a retry, not a harness exception
def hang_exec(a, f, t):
    if a[0] == "exec" and a[1].endswith("-w"): raise subprocess.TimeoutExpired(a, t)
    return None
td, f = setup(hang_exec)
rc = drive.cmd_row(td, "idle", "4", "a", "3-3", [])
rec = last_attempt(td)
chk("an exec timeout with the worker running is a retryable exec_timeout / health_timeout, never harness_exception", (rec.get("abort") or {}).get("kind") != "harness_exception" and rec["class"] == "retry")

print("drive_test:", "FAIL " + ", ".join(fails) if fails else "all passed")
sys.exit(1 if fails else 0)
