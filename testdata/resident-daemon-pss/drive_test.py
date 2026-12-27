#!/usr/bin/env python3
# cleat#4426: the row/scheduler paths that no real row exercised, through a SCRIPTED docker (`drive.run` and `drive.EventStream` replaced), no Docker needed.
# Each case drives `cmd_row` (or one `Row` call) end to end: the failing docker call, the evidence collection, cleanup by ledger, the attempt record, and
# `judge.disposition` (what `--decide` prints). Run: python3 -I drive_test.py
import json, os, subprocess, sys, tempfile, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import atexit, shutil
_dirs = []; _mk = tempfile.mkdtemp
def _mkdtemp(*a, **k): d = _mk(*a, **k); _dirs.append(d); return d
tempfile.mkdtemp = _mkdtemp   # every scratch directory this test makes is removed at exit
atexit.register(lambda: [shutil.rmtree(d, ignore_errors=True) for d in _dirs])
import drive, judge
REAL_ES = drive.EventStream; REAL_RUN = drive.run
import contextlib, io, re, signal, threading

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

    def __call__(self, argv, timeout=30, stdin=None, gate=None, before_release=None, after_exit=None, env=None, deadline=None):
        """Like drive.run: a gated call runs before_release first and after_exit last, as run() does."""
        self.calls.append(list(argv)); self.kws.append(dict(gate=gate, before_release=before_release, after_exit=after_exit, env=env, deadline=deadline))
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


# =================================================================== the gated harness (rounds 8-12): ownership, identity, liveness, the ledger, the gate
class P:  # a `ps` result
    def __init__(self, rc, out): self.returncode, self.stdout = rc, out
GOOD_T = "Mon Jan  1 00:00:00 2001"
def raises(fn, *a, **k):
    try: fn(*a, **k); return None
    except drive.LockLost as e: return str(e)
def cap(fn, *a, **k):
    e, o = io.StringIO(), io.StringIO()
    with contextlib.redirect_stderr(e), contextlib.redirect_stdout(o): r = fn(*a, **k)
    return r, o.getvalue(), e.getvalue()
def ledger_text(td, inv): return open(td + "/ledger/" + inv).read()

# ---- owner:
td, f = setup()
chk("owner: a valid lock passes", raises(drive.assert_owner) is None)
os.environ["RDPSS_LOCK_TOKEN"] = "other"; chk("owner: a replaced token is LockLost", "replaced" in (raises(drive.assert_owner) or "")); os.environ["RDPSS_LOCK_TOKEN"] = "t-1"
open(td + "/lock/kids", "w").write(""); chk("owner: a kids file without this process is LockLost", "not recorded" in (raises(drive.assert_owner) or ""))
own_lock(td); os.rename(td + "/lock", td + "/lock.x"); chk("owner: a missing directory is LockLost", "unreadable" in (raises(drive.assert_owner) or "")); os.rename(td + "/lock.x", td + "/lock")
del os.environ["RDPSS_LOCK_DIR"]; chk("owner: a missing environment is LockLost", "no lock" in (raises(drive.assert_owner) or "")); own_lock(td)
td, f = setup(); os.environ["RDPSS_LOCK_TOKEN"] = "swapped"
f.calls.clear(); rc, o, e = cap(drive.cmd_row, td, "idle", "4", "a", "9-9", [])
chk("owner: cmd_row: a replaced token gives rc 5 before any docker call", rc == 5 and f.calls == [] and "LOCK LOST" in e)
own_lock(td)

# ---- identity:
for rc_, out in ((1, ""), (1, "Tue Dec"), (0, ""), (0, "Tue Dec")):
    msg = raises(drive.proc_id, os.getpid(), lambda pid, rc_=rc_, out=out: P(rc_, out))
    chk("identity: proc_id with ps rc=%d %r is LockLost" % (rc_, out), msg is not None and ("no identity" in msg or "unexpected ps lstart" in msg))
td, f = setup(); os.remove(td + "/lock/clients"); os.mkdir(td + "/lock/clients")
chk("identity: lock_add into a directory is LockLost, nothing appended", raises(drive.lock_add, "clients", os.getpid()) is not None)
os.rmdir(td + "/lock/clients"); own_lock(td)
chk("identity: proc_id of this process is well formed and ps is read under TZ=UTC", drive.ENTRY.fullmatch(drive.proc_id(os.getpid())) is not None)

# ---- liveness:
OK_E = "%d|%s" % (os.getpid(), GOOD_T)
def kill_ok(p, s): return None
def kill_gone(p, s): raise ProcessLookupError()
def kill_perm(p, s): raise PermissionError()
def ps_t(t, rc=0): return lambda pid: P(rc, t + "\n")
st = drive.proc_state
chk("liveness: ProcessLookupError is dead", st(OK_E, kill_gone) == "dead")
chk("liveness: PermissionError + same start is live", st(OK_E, kill_perm, ps_t(GOOD_T)) == "live")
chk("liveness: PermissionError + different start is dead", st(OK_E, kill_perm, ps_t("Tue Dec 15 05:46:31 2026")) == "dead")
chk("liveness: PermissionError + ps rc 1 is unknown", st(OK_E, kill_perm, ps_t("", 1)) == "unknown")
chk("liveness: kill ok + ps rc 1 is unknown", st(OK_E, kill_ok, ps_t("", 1)) == "unknown")
def ps_to(pid): raise subprocess.TimeoutExpired("ps", 1)
chk("liveness: kill ok + ps timeout is unknown", st(OK_E, kill_ok, ps_to) == "unknown")
chk("liveness: kill ok + different time is dead", st(OK_E, kill_ok, ps_t("Tue Dec 15 05:46:31 2026")) == "dead")
chk("liveness: kill ok + same time is live", st(OK_E, kill_ok, ps_t(GOOD_T)) == "live")
chk("liveness: kill ok + a well-formed DIFFERENT time but ps rc 1 is unknown (M22)", st(OK_E, kill_ok, ps_t("Tue Dec 15 05:46:31 2026", 1)) == "unknown")
for bad in ("Tue Dec", "Tue Dec 15 05:46:31", "garbage", "Tue Dec 15 05:46:31 2026 x"):
    chk("liveness: ps rc 0 printing %r is unknown, for kill ok and EPERM" % bad, st(OK_E, kill_ok, ps_t(bad)) == "unknown" and st(OK_E, kill_perm, ps_t(bad)) == "unknown")
chk("liveness: a malformed record and a truncated start are unknown", st("abc|x", kill_ok) == "unknown" and st("%d|Mon Jan  1 00:0" % os.getpid(), kill_ok) == "unknown")
chk("liveness: a 20-digit pid (a real os.kill: OverflowError) is unknown", st("99999999999999999999|" + GOOD_T) == "unknown")
# lock_verdict: REMOVABLE only for the known-free rows
dp = subprocess.Popen(["sleep", "30"]); dl = drive.proc_id(dp.pid); dp.kill(); dp.wait()
def lv(pid_b, kids_b=""):
    d = tempfile.mkdtemp(prefix="rdpss-lv."); L = d + "/lock"; os.mkdir(L)
    for n, b in (("pid", pid_b), ("kids", kids_b), ("clients", ""), ("observers", ""), ("token", "t\n"), ("format", drive.LOCK_FORMAT + "\n")): open(L + "/" + n, "wb").write(b.encode() if isinstance(b, str) else b)
    return drive.lock_verdict(d)[0]
sp = subprocess.Popen(["sleep", "30"]); sl = drive.proc_id(sp.pid)
chk("liveness: lock_verdict: a dead single record is REMOVABLE", lv(dl + "\n") == 0 and lv(dl) == 0)
chk("liveness: lock_verdict: empty, newline, garbage, two records, CR, trailing space, a live record are KEEP",
    all(lv(b) == 1 for b in ("", "\n", "garbage", dl + "\n" + dl, dl + "\r", " " + dl, dl + " ", sl, sl[:-4], b"\xff\xfe|x")) and lv(dl, sl) == 1 and lv(dl, dl) == 0)
sp.kill(); sp.wait()

# ---- cleanup:
L_ABS = lambda site, n: drive.absent_reply(site, n)
def iv(a):  # which inspect site
    return "owner" if "-f" in a else "plain"
td, f = setup(); ledger(td, "i", "container X i")
live = subprocess.Popen(["sleep", "30"]); open(td + "/lock/clients", "w").write(drive.proc_id(live.pid) + "\n")
real_ps = drive._ps; drive._ps = lambda pid: P(1, "")
before = ledger_text(td, "i"); f.calls.clear(); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: unknown client: rc 1, LIVE CLIENT, no docker call, ledger identical", rc == 1 and "LIVE CLIENT" in e and f.calls == [] and ledger_text(td, "i") == before)
drive._ps = real_ps; rc, o, e = cap(drive.cleanup, td)
chk("cleanup: live client: still rc 1 with a working ps", rc == 1 and "LIVE CLIENT" in e)
live.kill(); live.wait(); f.containers["X"] = "i"; rc, o, e = cap(drive.cleanup, td)
chk("cleanup: the client killed and reaped: proceeds, container removed", rc == 0 and "X" not in f.containers and not os.path.exists(td + "/ledger/i"))
td, f = setup(); ledger(td, "i", "container X i"); f.containers["X"] = "i"
ob = subprocess.Popen(["sleep", "30"]); open(td + "/lock/observers", "w").write(drive.proc_id(ob.pid) + "\n")
rc, o, e = cap(drive.cleanup, td); ob.kill(); ob.wait()
chk("cleanup: observer live: a live observer does not block row-local cleanup", rc == 0 and not os.path.exists(td + "/ledger/i"))
# unresolved
# ledger_add re-proves ownership: a writer under a REPLACED lock commits nothing
td, f = setup()
os.environ["RDPSS_LOCK_DIR"] = td + "/lock"; os.environ["RDPSS_LOCK_TOKEN"] = "someone-else"
try: drive.ledger_add(td, "i", "dir /x"); raised = False
except drive.LockLost: raised = True
finally: os.environ.pop("RDPSS_LOCK_DIR"); os.environ.pop("RDPSS_LOCK_TOKEN")
chk("ledger_add: under a lock that does not name this writer: LockLost and nothing written", raised and not os.path.exists(td + "/ledger/i"))
# build bind directories: an unresolved build container keeps its sibling directory records (a delayed `docker run -v` may recreate the directory); resolved, they go
td, f = setup(); sd = td + "/src.1-2.a1"; os.mkdir(sd); ledger(td, "i", "dir " + sd, "container X i", "inflight X i 100")
rc, o, e = cap(drive.cleanup, td)
chk("cleanup: unresolved build container: rc 3, the removed directory's record is KEPT", rc == 3 and not os.path.exists(sd) and "dir " + sd in ledger_text(td, "i"))
os.mkdir(sd)  # the delayed create recreated it
rc, o, e = cap(drive.cleanup, td)
chk("cleanup: second cleanup (delayed create recreated the directory): removed again, record still kept", rc == 3 and not os.path.exists(sd) and "dir " + sd in ledger_text(td, "i"))
f.containers["X"] = "i"; os.mkdir(sd); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: the container appears and is removed: rc 0, directory gone, ledger gone", rc == 0 and not os.path.exists(sd) and not os.path.exists(td + "/ledger/i"))
# a delayed create lands BETWEEN the directory records and the container's first inspect (the ledger lists the directory first): it recreates the bind source and the container
sd2 = None
landed = []
def land(a, f, t):
    if a[0] == "inspect" and not landed:
        landed.append(1); os.makedirs(sd2, exist_ok=True); f.containers["X"] = "i"
td, f = setup(land); sd2 = td + "/src.1-3.a1"; os.mkdir(sd2); ledger(td, "i", "dir " + sd2, "container X i", "inflight X i 100")
rc, o, e = cap(drive.cleanup, td)
chk("cleanup: a delayed create lands before the container's first inspect: container removed, bind source removed AFTER it, rc 0, ledger gone",
    rc == 0 and "X" not in f.containers and not os.path.exists(sd2) and not os.path.exists(td + "/ledger/i"))
td, f = setup(); ledger(td, "i", "container X i", "inflight X i 100"); b = ledger_text(td, "i")
rc, o, e = cap(drive.cleanup, td)
chk("cleanup: unresolved (a): rc 3, UNRESOLVED, never by hand, a new RDPSS_DIR, byte-identical", rc == 3 and "UNRESOLVED X" in e and "never delete it by hand" in e and "a new RDPSS_DIR" in e and ledger_text(td, "i") == b)
f.containers["X"] = "i"; rc, o, e = cap(drive.cleanup, td)
chk("cleanup: unresolved (b): present and owned: removed, rc 0", rc == 0 and "X" not in f.containers and not os.path.exists(td + "/ledger/i"))
td, f = setup(); ledger(td, "i", "container X i", "inflight X i 100", "settled X i"); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: unresolved (c): settled and absent: dropped, rc 0", rc == 0 and not os.path.exists(td + "/ledger/i"))
td, f = setup(); ledger(td, "i", "container X i", "inflight X i 100"); rc, o, e = cap(drive.cleanup, td, None, ["container X i"])
chk("cleanup: unresolved (d): selected by entries: rc 3, kept", rc == 3 and os.path.exists(td + "/ledger/i"))
td, f = setup(); ledger(td, "i", "container X i"); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: marked, no inflight: never sent: dropped, rc 0 (the control of the legacy case)", rc == 0 and not os.path.exists(td + "/ledger/i"))
# legacy ledger
td, f = setup(); ledger(td, "i", "container X i", legacy=True); b = ledger_text(td, "i"); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: legacy ledger (a): absent: rc 3, UNRESOLVED, predates the gated harness, no rm, byte-identical", rc == 3 and "predates the gated harness" in e and not any(c[1] == "rm" for c in f.calls) and ledger_text(td, "i") == b)
f.containers["X"] = "i"; rc, o, e = cap(drive.cleanup, td)
chk("cleanup: legacy ledger (b): then present with the label: removed, rc 0", rc == 0 and "X" not in f.containers and not os.path.exists(td + "/ledger/i"))
td, f = setup(); ledger(td, "i", "container X i", legacy=True); f.containers["X"] = "other"; f.calls.clear(); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: legacy ledger (c): another label: rc 1, cannot confirm ownership, no rm, kept", rc == 1 and "cannot confirm ownership" in e and not any(c[1] == "rm" for c in f.calls) and os.path.exists(td + "/ledger/i"))
td, f = setup(); drive.ledger_add(td, "n1", "container Y n1")
t1 = ledger_text(td, "n1").splitlines(); chk("cleanup: legacy ledger (e): ledger_add to a new inv writes the marker first", t1[0] == drive.LEDGER_FORMAT and t1[1] == "container Y n1")
td, f = setup(); open(td + "/ledger/m", "w").write(drive.LEDGER_FORMAT + "\n"); chk("cleanup: a marker-only file is not pending and is deleted by cleanup", drive.ledger_pending(td, "") == [] and cap(drive.cleanup, td)[0] == 0 and not os.path.exists(td + "/ledger/m"))
td, f = setup()
os.environ["RDPSS_TEST_CRASH"] = "first_entry"
r = subprocess.run([sys.executable, "-I", os.path.join(os.path.dirname(os.path.abspath(__file__)), "drive.py"), "ledger-add", td, "crash", "container Z crash"], capture_output=True, env={k: v for k, v in os.environ.items() if not k.startswith("RDPSS_LOCK")})
del os.environ["RDPSS_TEST_CRASH"]
chk("cleanup: legacy ledger (e): a crash at first_entry leaves no <inv> file (rc 97)", r.returncode == 97 and not os.path.exists(td + "/ledger/crash"))
# dot files
td, f = setup(); open(td + "/ledger/.i.tmp.123", "w").write("x\n")
chk("ledger: dot files: ledger_pending ignores .i.tmp.123 and cleanup deletes it (rc 0)", drive.ledger_pending(td, "") == [] and cap(drive.cleanup, td)[0] == 0 and not os.path.exists(td + "/ledger/.i.tmp.123"))
# earlier destroy, later pending create: no events are consulted
td, f = setup(); ledger(td, "i", "container X i", "inflight X i 200"); b = ledger_text(td, "i"); f.calls.clear(); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: earlier destroy, later pending create: rc 3, UNRESOLVED, no `events` call, byte-identical", rc == 3 and not any("events" in c for c in f.calls) and ledger_text(td, "i") == b)
# lock lost before commit
def lose(a, f, t):
    if a[0] == "rm": open(os.environ["RDPSS_LOCK_DIR"] + "/token", "w").write("someone-else\n")
td, f = setup(lose); ledger(td, "i", "container X i"); f.containers["X"] = "i"; b = ledger_text(td, "i"); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: lock lost before commit: rc 1, LOCK LOST, ledger byte-identical", rc == 1 and "LOCK LOST" in e and ledger_text(td, "i") == b)
# transport errors are not absence
ABS_NOSOCK = drive.absent_reply("owner_nosock", "X")[2]
def nosock(a, f, t):
    if a[0] == "inspect": return 1, "", ABS_NOSOCK
td, f = setup(nosock); ledger(td, "i", "container X i"); b = ledger_text(td, "i"); f.calls.clear(); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: transport error (a): rc 1, cannot confirm ownership, no rm, byte-identical", rc == 1 and "cannot confirm ownership" in e and not any(c[1] == "rm" for c in f.calls) and ledger_text(td, "i") == b)
n_ins = {"n": 0}
def second_nosock(a, f, t):
    if a[0] == "inspect" and "-f" not in a: return 1, "", ABS_NOSOCK
td, f = setup(second_nosock); ledger(td, "i", "container X i"); f.containers["X"] = "i"; rc, o, e = cap(drive.cleanup, td)
chk("cleanup: transport error (b): the post-rm inspect says nosock: rc 1, absence not confirmed, kept", rc == 1 and "absence of X not confirmed" in e and os.path.exists(td + "/ledger/i"))
td, f = setup(nosock); ledger(td, "i", "container X i", "inflight X i 1"); rc, o, e = cap(drive.cleanup, td)
chk("cleanup: transport error (c): with an inflight it is still rc 1, not 3", rc == 1)
chk("cleanup: transport error (d): absent() is false for the client-made text, a dial failure, another name, rc 0; true for the daemon's reply",
    not drive.absent(1, "Error: No such object: X", "X") and not drive.absent(1, drive.absent_reply("owner_nolistener", "X")[2], "X") and not drive.absent(1, drive.absent_reply("owner", "Y")[2], "X")
    and not drive.absent(0, drive.absent_reply("owner", "X")[2], "X") and drive.absent(1, drive.absent_reply("owner", "X")[2], "X"))
# absent: captured replies
fx = json.load(open(drive.FIXTURE)); nm = fx["name"]
chk("absent: captured replies: the fixture argvs equal INSPECT_OWNER/INSPECT_PLAIN (else re-run capture-absent)", fx["sites"]["owner"]["argv"] == drive.INSPECT_OWNER(nm) and fx["sites"]["plain"]["argv"] == drive.INSPECT_PLAIN(nm))
chk("absent: captured replies: absent() true for both, false for a name changed by one character, the dial failures, rc 0",
    all(drive.absent(fx["sites"][k]["rc"], fx["sites"][k]["stderr"], nm) for k in ("owner", "plain")) and not drive.absent(1, fx["sites"]["owner"]["stderr"], nm[:-1] + "x")
    and not drive.absent(1, fx["sites"]["owner_nosock"]["stderr"], nm) and not drive.absent(1, fx["sites"]["owner_nolistener"]["stderr"], nm) and not drive.absent(0, fx["sites"]["owner"]["stderr"], nm))
chk("absent: no host path in the committed fixture", "/var/folders" not in json.dumps(fx) and os.path.expanduser("~") not in json.dumps(fx))
# absent-probe
def replay(mod=lambda site, rc, o, e: (rc, o, e)):
    def r(argv, timeout=30, stdin=None, **kw):
        site = "owner" if "-f" in argv else "plain"; rc, o, e = drive.absent_reply(site, argv[-1]); return mod(site, rc, o, e)
    return r
drive.run = replay(); chk("absent-probe: the captured replies pass (None)", drive.absent_probe() is None)
for label, mod in (("a suffix", lambda s, rc, o, e: (rc, o, e.strip() + " (x)\n")), ("lower-cased", lambda s, rc, o, e: (rc, o, e.lower())), ("rc 0", lambda s, rc, o, e: (0, o, e))):
    drive.run = replay(mod)
    try: drive.absent_probe(); got = None
    except drive.AbsentDrift as ex: got = str(ex)
    except Exception as ex: got = type(ex).__name__
    chk("absent-probe: %s is AbsentDrift naming the argv and reply" % label, got is not None and "ABSENCE TEXT DRIFT" in got and "docker inspect" in got)
for site in ("owner_nosock", "owner_nolistener"):
    drive.run = replay(lambda s, rc, o, e, site=site: drive.absent_reply(site, "n"))
    try: drive.absent_probe(); got = None
    except drive.DaemonDown as ex: got = str(ex)
    except Exception as ex: got = type(ex).__name__
    chk("absent-probe: %s is DaemonDown, not TEXT DRIFT" % site, got is not None and "DOCKER NOT ANSWERING" in got and "TEXT DRIFT" not in got)

# ---- create: inflight wiring / not sent settles
td, f = setup(); r = drive.Row(td, CAMP, "idle", 4, "a", "i", [], "t"); r.pre_deadline = time.monotonic() + 100
r.create("pg", "rdpss-t-i-pg", ["img"])
cr = [k for c, k in zip(f.calls, f.kws) if c[1] == "create"][0]; stt = [k for c, k in zip(f.calls, f.kws) if c[1] == "start"][0]
chk("create: inflight wiring: create carries before_release and after_exit; start carries neither", cr["gate"] == "create" and cr["before_release"] and cr["after_exit"] and stt["gate"] == "create" and not stt["before_release"] and not stt["after_exit"])
for rc_, err_, want_s in ((0, "", True), (125, "Error response from daemon: x", True), (None, "", True), (137, "", False)):
    ledger(td, "w", "container N w", "inflight N w 1"); r2 = drive.Row(td, CAMP, "idle", 4, "a", "w", [], "t"); r2.settle("N")(rc_, err_)
    chk("create: inflight wiring: after_exit(%r, %r) %s settled" % (rc_, err_[:20], "appends" if want_s else "does not append"), ("settled N w" in ledger_text(td, "w")) == want_s)
ledger(td, "w", "container N w", "inflight N w 1"); r2 = drive.Row(td, CAMP, "idle", 4, "a", "w", [], "t")
for label, err_, want_s in (("create_nosock", drive.absent_reply("create_nosock", "N")[2], True), ("owner_nolistener", drive.absent_reply("owner_nolistener", "N")[2], False),
                            ("a reset", 'error during connect: Post "http://x/create": EOF', False), ("create_nosock + suffix", drive.absent_reply("create_nosock", "N")[2].rstrip() + " and more\n", False)):
    ledger(td, "w", "container N w", "inflight N w 1"); r2.settle("N")(1, err_)
    chk("create: not sent settles: %s %s" % (label, "settles" if want_s else "stays unresolved"), ("settled N w" in ledger_text(td, "w")) == want_s)
ef = td + "/err"; open(ef, "w").write(drive.absent_reply("create_nosock", "N")[2]); rcs = drive.main(["drive.py", "settles", "1", ef])
open(ef, "w").write(drive.absent_reply("owner_nolistener", "N")[2]); rcs2 = drive.main(["drive.py", "settles", "1", ef])
chk("create: not sent settles: `drive.py settles` exits 0 for create_nosock, 1 for owner_nolistener", rcs == 0 and rcs2 == 1)

# ---- gated: (real processes)
drive.run = run_real = None
import importlib; importlib.reload(drive); REAL_ES = drive.EventStream
def fresh():
    td = tempfile.mkdtemp(prefix="rdpss-g."); own_lock(td); drive.LIVE.clear(); return td
td = fresh(); orig_add = drive.lock_add; seen = {}
def slow_add(kind, pid):
    orig_add(kind, pid); time.sleep(1.5); seen["early"] = os.path.exists(td + "/started")
drive.lock_add = slow_add
p = drive.gated_popen(["sh", "-c", "touch %s/started; sleep 0.2" % td], "t", "clients"); p.wait(); drive.LIVE.remove(p); drive.lock_add = orig_add
chk("gated: recorded before release: the command wrote nothing until its pid was in the lock", seen.get("early") is False and os.path.exists(td + "/started") and ("%d|" % p.pid) in open(td + "/lock/clients").read())
td = fresh(); calls = []
def br(): calls.append("br"); raise KeyboardInterrupt()
try: drive.gated_popen(["sh", "-c", "touch %s/ran" % td], "t", "clients", before_release=br, on_unreleased=lambda: calls.append("unreleased")); got = None
except KeyboardInterrupt: got = "KI"
chk("gated: unreleased settles: on_unreleased once, the command never ran, the exception propagates", got == "KI" and calls == ["br", "unreleased"] and not os.path.exists(td + "/ran") and drive.LIVE == [])
td = fresh(); open(td + "/lock/token", "w").write("replaced\n")
chk("gated: lock lost: the command never runs", raises(drive.gated_popen, ["touch", td + "/f"], "t", "kids") is not None and not os.path.exists(td + "/f"))
td = fresh(); drive.DEFER.update(on=False, hit=False)
signal.signal(signal.SIGTERM, drive.on_term); hold = tempfile.mkdtemp(prefix="rdpss-h."); os.environ["RDPSS_TEST_HOLD"] = "t-released:" + hold; rec = []
def killer():
    for _ in range(100):
        if os.path.exists(hold + "/t-released.reached"): break
        time.sleep(0.1)
    os.kill(os.getpid(), signal.SIGTERM)
    for _ in range(100):
        if drive.DEFER["hit"]: break
        time.sleep(0.05)
    open(hold + "/t-released.release", "w").close()
th = threading.Thread(target=killer); th.start()
try: drive.run(["sh", "-c", "sleep 1; touch %s/f" % td], 10, gate="t", after_exit=lambda rc, err: rec.append((rc, err))); got = None
except KeyboardInterrupt: got = "KI"
th.join(10); del os.environ["RDPSS_TEST_HOLD"]
chk("gated: TERM after release: KeyboardInterrupt after the client exits, f exists, after_exit once with (0, ''), LIVE empty, DEFER cleared",
    got == "KI" and os.path.exists(td + "/f") and rec == [(0, "")] and drive.LIVE == [] and drive.DEFER == {"on": False, "hit": False})
td = fresh(); n_e = []
def ae(rc, err):
    n_e.append(1)
    if len(n_e) == 1: os.kill(os.getpid(), signal.SIGTERM); time.sleep(0.1)
    rec2.append((rc, err))
rec2 = []
try: drive.run(["sh", "-c", "exit 0"], 10, gate="t", after_exit=ae); got = None
except KeyboardInterrupt: got = "KI"
chk("gated: TERM during settle: one after_exit entry, one record, LIVE empty, DEFER cleared", got == "KI" and len(n_e) == 1 and len(rec2) == 1 and drive.LIVE == [] and drive.DEFER == {"on": False, "hit": False})
td = fresh(); tm = threading.Timer(0.2, os.kill, (os.getpid(), signal.SIGTERM)); t0 = time.monotonic(); tm.start()
try: drive.run(["sh", "-c", "sleep 1; touch %s/f" % td], 10, gate="t"); got = None
except KeyboardInterrupt: got = "KI"
chk("gated: TERM waits for the client: KeyboardInterrupt only after the client exits (>= 0.9 s, f exists)", got == "KI" and time.monotonic() - t0 >= 0.9 and os.path.exists(td + "/f"))
td = fresh(); rec3 = []
try: drive.run(["sleep", "5"], 0.3, gate="t", after_exit=lambda rc, err: rec3.append(rc)); got = None
except subprocess.TimeoutExpired: got = "TO"
chk("gated: timeout leaves it unresolved: TimeoutExpired, after_exit never called", got == "TO" and rec3 == [])
here_ = os.path.dirname(os.path.abspath(__file__)); gsrc = open(here_ + "/gate.sh").read()
chk("gate: one GATE_SH: drive.GATE_SH equals gate.sh's", ("GATE_SH='%s'" % drive.GATE_SH) in gsrc)
chk("gate: one LOCK_FORMAT: drive.LOCK_FORMAT equals gate.sh's", re.search(r"^LOCK_FORMAT=(\S+)", gsrc, re.M).group(1) == drive.LOCK_FORMAT)

# ---- rows: descendant guard / blocked gate: observer live
td = fresh(); sl2 = subprocess.Popen(["sleep", "30"]); open(td + "/lock/kids", "a").write(drive.proc_id(sl2.pid) + "\n"); calls = []
orig_cleanup = drive.cleanup; drive.cleanup = lambda *a, **k: calls.append(a) or 0
rc, o, e = cap(drive.interrupted, td, "i")
chk("rows: descendant guard (a): a live kid: rc 2, LIVE DESCENDANT, cleanup not called", rc == 2 and "LIVE DESCENDANT" in e and calls == [])
sl2.kill(); sl2.wait(); rc, o, e = cap(drive.interrupted, td, "i")
chk("rows: descendant guard (b): killed and reaped: cleanup called once, rc 143", rc == 143 and len(calls) == 1)
sl3 = subprocess.Popen(["sleep", "30"]); drive.LIVE[:] = [sl3]; open(td + "/lock/kids", "a").write(drive.proc_id(sl3.pid) + "\n"); os.environ["RDPSS_TERM_WAIT_S"] = "2"; calls.clear()
rc, o, e = cap(drive.interrupted, td, "i"); del os.environ["RDPSS_TERM_WAIT_S"]
chk("rows: descendant guard (c): a LIVE child is terminated and reaped, then cleanup runs", rc == 143 and drive.LIVE == [] and sl3.poll() is not None and len(calls) == 1)
drive.cleanup = orig_cleanup
# the blocked memory gate with the events reader live: intermediate cleanup succeeds and the disposition is preserved
class ObsStream(FakeStream):
    def start(self, since_s):
        self.p = subprocess.Popen(["sleep", "30"]); drive.lock_add("observers", self.p.pid)
    def stop(self): self.p.kill(); self.p.wait(); return True
td, f = setup(None)
def blocked(a, f, t):
    if a[0] == "exec" and a[2:4] == ["cat", "/proc/meminfo"]: return 0, "MemTotal: 16000000 kB\nMemAvailable: 1024 kB\n", ""
drive.run = None
td, f = setup(blocked); drive.EventStream = ObsStream
inters = []; orig_rc = drive.run_cleanup
drive.run_cleanup = lambda rdir, inv: inters.append(orig_rc(rdir, inv)) or inters[-1]
def nap_cutoff(self, secs): os.environ["RDPSS_START_CUTOFF_EPOCH"] = str(int(time.time()) - 5)
orig_nap = drive.Row.nap; drive.Row.nap = nap_cutoff
rc, o, e = cap(drive.cmd_row, td, "idle", "4", "a", "5-5", [])
drive.Row.nap = orig_nap; drive.run_cleanup = orig_rc
rec = last_attempt(td)
chk("blocked gate: observer live: intermediate cleanup 0 with the reader live, one blocked_mem, rc 4, preflight_expired not cleanup_failed", inters[:1] == [0] and rc == 4 and rec["state"] == "preflight_expired")
drive.EventStream = FakeStream

# gated run(): registration that consumes the whole budget raises TimeoutExpired BEFORE release; the client is never released after its deadline
def slow_gate(argv, point, kind, before_release=None, on_unreleased=None, **kw):
    time.sleep(0.3)
    try: before_release()
    except BaseException:
        if on_unreleased: on_unreleased()
        raise
    released.append(1); return None
released = []; unreleased_ = []; saved_gp = drive.gated_popen; drive.gated_popen = slow_gate; hit = []
try: REAL_RUN(["docker", "create"], 0.1, gate="create", before_release=lambda: hit.append("inflight"), after_exit=lambda rc, err: unreleased_.append(rc))
except subprocess.TimeoutExpired: hit.append("timeout")
except BaseException as e: hit.append("other:%r" % e)
finally: drive.gated_popen = saved_gp
chk("run(): a gated create whose registration eats the budget: TimeoutExpired before release, never released, settled as never-run", hit == ["inflight", "timeout"] and not released and unreleased_ == [None])

# an absolute deadline already past when run() is entered (the row paused between computing its budget and calling run()): never released
released = []; unreleased_ = []; drive.gated_popen = slow_gate; hit = []
try: REAL_RUN(["docker", "create"], 60, gate="create", before_release=lambda: hit.append("inflight"), after_exit=lambda rc, err: unreleased_.append(rc), deadline=time.monotonic() - 1)
except subprocess.TimeoutExpired: hit.append("timeout")
except BaseException as e: hit.append("other:%r" % e)
finally: drive.gated_popen = saved_gp
chk("run(): the caller's absolute deadline already passed (a pause after the budget was computed): TimeoutExpired before release, never released", hit == ["inflight", "timeout"] and not released and unreleased_ == [None])

# ---- end marker (FakeClock): the wait shares the row deadline
class FakeClock:
    def __init__(self, t0=100.0, oversleep=0.0, stream=None, schedule=()):
        self.t = t0; self.oversleep = oversleep; self.s = stream; self.schedule = sorted(schedule); self.sleeps = []; self.n = 0
    def now(self): return self.t
    def sleep(self, x):
        self.n += 1
        if self.n > 10000: raise RuntimeError("fake sleep runaway")
        self.sleeps.append(x); self.t += x + self.oversleep
        while self.schedule and self.schedule[0][0] <= self.t:
            at, line = self.schedule.pop(0); self.s.lines.append(line); self.s.at.append(at)
def marker_case(name, schedule, oversleep, deadline_t=100.5, start=100.0):
    res = {}
    def body():
        r = drive.Row("/nonexistent", CAMP, "idle", 4, "a", "i", [], "t"); s = REAL_ES(); fc = FakeClock(start, oversleep, s, schedule)
        s.clock, s.sleep = fc.now, fc.sleep; r.events = s; r.clock = fc.now; r.sleep = fc.sleep; r.deadline = deadline_t; s.alive = lambda: True
        try: r.await_end_marker("tok"); res["abort"] = None
        except drive.Abort as e: res["abort"] = (e.kind, e.cls)
        res["fc"] = fc; res["s"] = s
    th = threading.Thread(target=body, daemon=True); th.start(); th.join(10)
    if th.is_alive(): chk("end marker: %s: hung" % name, False); return None
    return res
LINE = "exec_create: echo tok"
r_ = marker_case("on time", [(100.4, LINE)], 0.0)
chk("end marker: on time: no abort, returns at the first scan after arrival, slept at least once", r_ and r_["abort"] is None and 100.4 <= r_["fc"].t <= 100.6 and len(r_["fc"].sleeps) >= 1)
r_ = marker_case("late, capped", [(100.6, LINE)], 0.0)
chk("end marker: late, capped: row_deadline/retry and the clock never passes the deadline", r_ and r_["abort"] == ("row_deadline", "retry") and r_["fc"].t <= 100.5 + 1e-9)
r_ = marker_case("late, oversleep", [(100.55, LINE)], 0.15)
chk("end marker: late, oversleep: control: the marker IS in the stream at return; the wait still aborts and lines_until excludes it",
    r_ and any("tok" in l for l in r_["s"].lines) and r_["abort"] == ("row_deadline", "retry") and not any("tok" in l for l in r_["s"].lines_until(100.5)))
r_ = marker_case("deadline passed", [], 0.0, start=101.5)
chk("end marker: deadline passed: row_deadline/retry and sleep is never called", r_ and r_["abort"] == ("row_deadline", "retry") and r_["fc"].sleeps == [])
r_ = marker_case("sleep capped", [], 0.0)
chk("end marker: sleep capped: every sleep <= 0.2 and the clock <= the deadline", r_ and r_["fc"].sleeps and all(x <= 0.2 + 1e-9 for x in r_["fc"].sleeps) and r_["fc"].t <= 100.5 + 1e-9)


# ---- capture-absent: the fault probes are aimed at sockets that cannot reach a real daemon, and the written fixture carries no host path
def cap_runner(calls, daemon_answers_nosock=False):
    def r(argv, timeout=30, stdin=None, env=None, **kw):
        calls.append((list(argv), env)); a = argv
        if a[:2] == ["docker", "version"]: return 0, "29.8.2 / 29.8.2\n", ""
        if a[:2] == ["docker", "ps"]: return 0, "", ""
        if "-H" in a:
            sock = a[a.index("-H") + 1]
            if "create" in a: n = a[a.index("--name") + 1]; site = "create_nosock"
            else: n = a[-1]; site = "owner_nolistener" if "nolisten" in sock else "owner_nosock"
            if daemon_answers_nosock and site == "owner_nosock": return drive.absent_reply("owner", n)
            rc, o, e = drive.absent_reply(site, n); return rc, o, e.replace("/tmp/rdpss-capture", sock.rsplit("/", 1)[0][len("unix://"):])
        site = "owner" if "-f" in a else "plain"; return drive.absent_reply(site, a[-1])
    return r
saved_env = dict(os.environ); os.environ.update(DOCKER_CONTEXT="live", DOCKER_HOST="unix:///live")
calls = []; drive.run = cap_runner(calls); out = tempfile.mkdtemp(prefix="rdpss-ca.") + "/fx.json"
rc = cap(drive.capture_absent, out)[0]
faults = [(a, e) for a, e in calls if "-H" in a]; reads = [(a, e) for a, e in calls if "-H" not in a and a[1] == "inspect"]
chk("capture-absent: (a) the file is written (rc 0)", rc == 0 and os.path.exists(out))
chk("capture-absent: (a) the real-daemon calls are exactly INSPECT_OWNER/INSPECT_PLAIN (twice for plain)", [a[:-1] for a, e in reads][:2] == [drive.INSPECT_OWNER("x")[:-1], drive.INSPECT_PLAIN("x")[:-1]])
chk("capture-absent: (a) each fault call has `-H unix://` at argv 1-2 and only DOCKER_CONFIG among DOCKER_* (a context or host cannot redirect it)",
    len(faults) == 3 and all(a[1] == "-H" and a[2].startswith("unix://") and sorted(k for k in e if k.startswith("DOCKER_")) == ["DOCKER_CONFIG"] for a, e in faults))
cr = [a for a, e in faults if "create" in a][0]
chk("capture-absent: (a) the create carries both labels, --pull never and a missing image", cr.count("--label") == 2 and "--pull" in cr and cr[cr.index("--pull") + 1] == "never" and cr[-1] == "rdpss-no-such-image:absent")
txt = open(out).read()
chk("capture-absent: (e) the file holds /tmp/rdpss-capture and none of the temp root, its realpath, or $HOME", "/tmp/rdpss-capture" in txt and tempfile.gettempdir() not in txt.replace("/tmp/rdpss-capture", "") and os.path.expanduser("~") not in txt)
calls = []; drive.run = cap_runner(calls, daemon_answers_nosock=True); out2 = os.path.dirname(out) + "/fx2.json"; rc = cap(drive.capture_absent, out2)[0]
chk("capture-absent: (b) a daemon that answers the dead-socket target check: rc 2, no create attempted, no file", rc == 2 and not any("create" in a for a, e in calls) and not os.path.exists(out2))
os.environ.clear(); os.environ.update(saved_env)

# ---- scheduler: two fast failures inside ONE wall-clock second are two attempts (judge.py keys an attempt by (inv, iter)); exactly two dispatches, never a third
def sched_case():
    td = tempfile.mkdtemp(prefix="rdpss-sch."); json.dump(CAMP, open(td + "/campaign.json", "w")); dispatched = []
    class FP:
        def wait(self, *a): return 1
    def fake_popen(argv, point, kind, *a, **k):
        if len(dispatched) >= 5: raise RuntimeError("runaway scheduler")  # a runaway scheduler fails the case instead of hanging it
        dispatched.append(argv[-1]); drive.append_record(td, dict(cell="%s-%s-%s" % tuple(argv[4:7]), inv=argv[-1], iter=0, state="classified", **{"class": "unusable"}, reasons=["x"], abort=None, row=None))
        p = FP(); drive.LIVE.append(p); return p
    saved = (drive.gated_popen, drive.may_dispatch, drive.assert_owner, drive.SCHEDULE, time.time, os.environ.get("RDPSS_START_CUTOFF_EPOCH"))
    drive.gated_popen = fake_popen; drive.may_dispatch = lambda r, i: None; drive.assert_owner = lambda: None; drive.SCHEDULE = [("idle", 4, "a")]
    time.time = lambda: 1000.0; os.environ["RDPSS_START_CUTOFF_EPOCH"] = "2000"
    try:
        with contextlib.redirect_stdout(io.StringIO()):
            try: rc = drive.cmd_rows(td, "L-1")
            except BaseException: rc = -1
    finally:
        drive.gated_popen, drive.may_dispatch, drive.assert_owner, drive.SCHEDULE, time.time = saved[:5]
        if saved[5] is None: os.environ.pop("RDPSS_START_CUTOFF_EPOCH", None)
        else: os.environ["RDPSS_START_CUTOFF_EPOCH"] = saved[5]
    return rc, dispatched
rc_, disp_ = sched_case()
chk("scheduler: two fast failures in one clock second: exactly two dispatches with distinct attempt ids, then stop (rc 3)", rc_ == 3 and len(disp_) == 2 and len(set(disp_)) == 2)

# ---- a gated create carries the deadline run() clips the client's release to (cleat#5063): the preflight deadline until the memory gate passes, the row deadline after, none once the row's evidence phase starts
td, f = setup(); r = drive.Row(td, CAMP, "idle", 4, "a", "dl", [], "t"); pre = time.monotonic() + 100; r.pre_deadline = pre
r.create("pg", "rdpss-t-dl-pg", ["img"])
dl_pre = [k for c, k in zip(f.calls, f.kws) if c[1] == "create"][-1]["deadline"]
chk("deadline: a gated create before the gate passes carries the preflight deadline", dl_pre == pre)
row_dl = time.monotonic() + 200; r.deadline = row_dl
r.create("w", "rdpss-t-dl-w", ["img"])
dl_row = [k for c, k in zip(f.calls, f.kws) if c[1] == "create"][-1]["deadline"]
chk("deadline: a gated create after the gate passes carries the row deadline, not the preflight one", dl_row == row_dl and dl_row != pre)
r.docker(["ps"])
chk("deadline: an ungated call carries no deadline (run() already bounds it by its own timeout)", f.kws[-1]["deadline"] is None)
r.deadline_active = False
r.create("x", "rdpss-t-dl-x", ["img"])
dl_off = [k for c, k in zip(f.calls, f.kws) if c[1] == "create"][-1]["deadline"]
chk("deadline: once deadline_active is false (the evidence phase) a gated create carries none", dl_off is None)

print("drive_test:", "FAIL " + ", ".join(fails) if fails else "all passed")
sys.exit(1 if fails else 0)
