#!/usr/bin/env python3
# cleat#4426: drives one row (a real cleat-worker daemon + its database in two containers) and the ledger cleanup. See run.sh and the README.
import json, os, re, signal, subprocess, sys, tempfile, threading, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from judge import usable, classify, disposition, load_records, mem_ok, stored_input_ok, pending_attempts

L_MIB = 2304
SOFT_FRACTION = 0.80
SOFT_MIB = -(-int(L_MIB * SOFT_FRACTION * 1000) // 1000)  # ceil(0.80 * L) = 1844
PG_MIB = 512
ROW_LIMIT_MIB = L_MIB + PG_MIB
PREFLIGHT_MEM_MIB = ROW_LIMIT_MIB + SOFT_MIB


# ---------------------------------------------------------------- the recovery lock: identity, ownership, the launch gate (README, Recovery lock)
class LockLost(Exception): pass

GATE_SH = 'IFS= read -r g || exit 5; [ "$g" = go ] || exit 5; exec "$@" </dev/null'
ENTRY = re.compile(r"[0-9]+\|[A-Z][a-z]{2} [A-Z][a-z]{2} [ 0-9][0-9] [0-9]{2}:[0-9]{2}:[0-9]{2} [0-9]{4}")  # gate.sh's entry_ok, whole
LEGACY = re.compile(r"[0-9]+\|.+")  # ec913b40's records (ambient locale and TZ): only the pid is read
LOCK_FILES = ("pid", "kids", "clients", "observers", "token", "format")
LOCK_FORMAT = "rdpss-lock-utc-1"  # gate.sh's, one value (unit `gate: one LOCK_FORMAT`)
KEEP_HINT = ". Leave this lock; use a new RDPSS_DIR (README, Recovery lock, step 4)"


def _ps(pid):  # TZ and locale pinned as the shell's `lstart` (both change the text, MEASURED)
    return subprocess.run(["ps", "-o", "lstart=", "-p", str(pid)], capture_output=True, text=True, timeout=10, env={**os.environ, "LC_ALL": "C", "TZ": "UTC"})


def proc_id(pid, ps=None):
    """`pid|start time`; a failed, timed-out, empty or malformed `ps` is LockLost."""
    try: p = (ps or _ps)(pid)
    except (OSError, subprocess.TimeoutExpired) as e: raise LockLost("no identity for process %d: %s" % (pid, e))
    if p.returncode != 0 or not p.stdout.strip(): raise LockLost("no identity for process %d (ps rc=%s)" % (pid, p.returncode))
    e = "%d|%s" % (pid, p.stdout.strip())
    if not ENTRY.fullmatch(e): raise LockLost("unexpected ps lstart %r for process %d" % (p.stdout.strip(), pid))  # written only as read
    return e


def proc_state(entry, kill=None, ps=None):
    """dead ONLY on ProcessLookupError or a well-formed start time READ and different, of a well-formed record."""
    if not ENTRY.fullmatch(entry): return "unknown"  # a truncated record is never "a different start time"
    pid = int(entry.partition("|")[0])
    try: (kill or os.kill)(pid, 0)
    except ProcessLookupError: return "dead"
    except PermissionError: pass  # EPERM (e.g. a recycled root pid): the start time decides
    except (OSError, OverflowError): return "unknown"
    try: now = proc_id(pid, ps)
    except LockLost: return "unknown"
    return "live" if now == entry else "dead"


def read_records(path):
    """As the shell's `$(cat)` + here-string: bytes, trailing newlines dropped, split on \\n only; OSError propagates.
    Binary + errors="replace": a non-UTF-8 byte becomes U+FFFD, which ENTRY never matches, so it is a KEEP line, not a traceback."""
    with open(path, "rb") as f: return f.read().decode("utf-8", "replace").rstrip("\n").split("\n")


def assert_owner():
    """The lock exists, carries the launcher's token, and records THIS process; else LockLost."""
    d, tok = os.environ.get("RDPSS_LOCK_DIR"), os.environ.get("RDPSS_LOCK_TOKEN")
    if not d or not tok: raise LockLost("no lock in the environment")
    try: t = "\n".join(read_records(os.path.join(d, "token"))).strip(); kids = read_records(os.path.join(d, "kids"))
    except OSError as e: raise LockLost("lock unreadable: %s" % e)
    if t != tok: raise LockLost("the lock was replaced (token %s, ours %s)" % (t, tok))
    if proc_id(os.getpid()) not in kids: raise LockLost("this process is not recorded in the lock")


def owner_if_locked():
    """A ledger commit under a lock re-proves ownership; a bare `drive.py cleanup` has none."""
    if os.environ.get("RDPSS_LOCK_DIR"): assert_owner()


def lock_add(kind, pid):
    assert_owner(); line = proc_id(pid) + "\n"
    try:
        with open(os.path.join(os.environ["RDPSS_LOCK_DIR"], kind), "a") as f: f.write(line); f.flush(); os.fsync(f.fileno())
    except OSError as e: raise LockLost("cannot record %d in lock/%s: %s" % (pid, kind, e))


def recorded_live(files, skip=(), kill=None, ps=None):
    """Entries not confirmed dead, minus `skip`; no lock env: none; an unreadable file is NOT none."""
    d = os.environ.get("RDPSS_LOCK_DIR")
    if not d: return []
    out = []
    for f in files:
        try: lines = read_records(os.path.join(d, f))
        except OSError as e: out.append("<lock/%s unreadable: %s>" % (f, e)); continue
        out += [l for l in lines if l.strip() and l not in skip and (not ENTRY.fullmatch(l) or proc_state(l, kill, ps) != "dead")]  # U+FFFD never matches ENTRY: held
    return out


def lock_marked(L):
    try: return read_records(os.path.join(L, "format")) == [LOCK_FORMAT]
    except OSError: return False


def lock_verdict(rdir, kill=None, ps=None):
    """README step 3, read-only. Gated (six files, MARKED): gate.sh's rule. Anything else, an unmarked five-file lock included: gone ONLY on ProcessLookupError."""
    L = os.path.join(rdir, "lock")
    if not os.path.isdir(L): return 0, "NO LOCK in %s (no lock exists: nothing to remove)" % rdir
    gated = all(os.path.isfile(os.path.join(L, f)) for f in LOCK_FILES) and lock_marked(L); kind = "gated" if gated else "legacy or unidentified"
    ok = ENTRY if gated else LEGACY
    def gone(e):
        if gated: return proc_state(e, kill, ps) == "dead"
        try: (kill or os.kill)(int(e.partition("|")[0]), 0)
        except ProcessLookupError: return True
        except (ValueError, OSError, OverflowError): pass
        return False  # live, stopped, EPERM or unreadable
    if gated:  # as the shell's lock_read, which refuses an unreadable token
        try: read_records(os.path.join(L, "token"))
        except OSError: return 1, "KEEP: gated lock, lock/token unreadable%s" % KEEP_HINT
    try: rec = read_records(os.path.join(L, "pid"))
    except OSError: rec = []
    pid = "\n".join(rec)  # two records are not one
    if not ok.fullmatch(pid): return 1, "KEEP: %s lock, lock/pid unreadable (%r): its launcher's exit cannot be confirmed%s" % (kind, pid[:40], KEEP_HINT)
    if not gone(pid): return 1, "KEEP: %s lock, launcher %s not confirmed gone%s" % (kind, pid.split("|")[0], KEEP_HINT)
    for f in LOCK_FILES[1:4]:
        p = os.path.join(L, f)
        if gated or os.path.exists(p):
            try: bad = [l for l in read_records(p) if l and not (ok.fullmatch(l) and gone(l))]
            except OSError as e: bad = ["<unreadable: %s>" % e]
            if bad: return 1, "KEEP: %r in lock/%s not confirmed gone%s" % (bad[0][:60], f, KEEP_HINT)
    return 0, "REMOVABLE: %s lock; launcher %s and every entry confirmed gone" % (kind, pid.split("|")[0])


LIVE = []  # every gated child from Popen to reap; handlers act on LIVE, never a caller's local


def stop_live(bound):
    for q in list(LIVE):
        while True:
            try:
                if q.poll() is None: q.terminate(); q.wait(bound)
                break
            except subprocess.TimeoutExpired: q.kill(); q.wait(5); break
            except KeyboardInterrupt: continue
        if q.poll() is not None: LIVE.remove(q)
    return list(LIVE)


def release(p): p.stdin.write(b"go\n"); p.stdin.flush()


DEFER = {"on": False, "hit": False}  # while on, a TERM is recorded; run() raises it in its wait loop


def on_term(signum, frame):  # SIGTERM, SIGINT
    if DEFER["on"]: DEFER["hit"] = True; os.write(2, b"TERM deferred: a released docker client is waited for\n"); return  # not print(): reentrant
    raise KeyboardInterrupt()


def test_hold(point, pid=None):
    """Test-only: inert unless RDPSS_TEST_HOLD is "<point>:<existing dir>". Writes "<os.getpid()> <pid>" to <dir>/<point>.reached; waits <= 60 s for <dir>/<point>.release."""
    v = os.environ.get("RDPSS_TEST_HOLD", "")
    if v.partition(":")[0] != point: return
    d = v.partition(":")[2]
    if not os.path.isdir(d): return
    with open(os.path.join(d, point + ".reached"), "w") as f: f.write("%d %s\n" % (os.getpid(), pid))
    end = time.monotonic() + 60
    while not os.path.exists(os.path.join(d, point + ".release")) and time.monotonic() < end: time.sleep(0.1)


def test_crash(point):  # test-only: os._exit(97) iff RDPSS_TEST_CRASH == point
    if os.environ.get("RDPSS_TEST_CRASH") == point: os._exit(97)


def gated_popen(argv, point, kind, before_release=None, on_unreleased=None, defer=False, **kw):
    """Gate, record, re-check ownership, before_release, release. Failure before release: kill the wrapper, on_unreleased, re-raise; after,
    the child is recorded and never killed here. defer=True (run()'s clients): DEFER on from just before release until run()'s wait loop."""
    p = subprocess.Popen(["/bin/sh", "-c", GATE_SH, "rdpss-gate"] + argv, stdin=subprocess.PIPE, **kw); LIVE.append(p); released = False
    try:
        test_hold(point, p.pid)
        lock_add(kind, p.pid); assert_owner()
        if before_release: before_release()
        DEFER.update(on=defer, hit=False)
        released = True; release(p)  # flag first: the safe side
        test_hold(point + "-released", p.pid)  # test-only
        p.stdin.close(); p.stdin = None
    except BaseException:
        hit = DEFER["hit"]; DEFER.update(on=False, hit=False)
        if not released:
            try: p.stdin.close()
            except OSError: pass
            p.kill(); p.wait(); LIVE.remove(p)
            if on_unreleased: on_unreleased()
        if hit: raise KeyboardInterrupt()  # p stays in LIVE: cleanup refuses
        raise  # released: in LIVE for the caller's handler
    return p


NOT_SENT_RE = re.compile(r"^failed to connect to the docker API at unix://\S+; check if the path is correct and if the daemon is running: "
                         r"dial unix \S+: connect: no such file or directory$", re.M)


def settles(rc, err):
    """rc 0; the daemon's own reply; or the ONE dial failure that cannot follow a sent request: the socket path does not exist (MEASURED, create and run -d)."""
    return rc == 0 or "Error response from daemon" in err or (rc != 0 and bool(NOT_SENT_RE.search(err)))


def run(argv, timeout=30, stdin=None, gate=None, before_release=None, after_exit=None, env=None, deadline=None):
    if gate is None:
        p = subprocess.run(argv, input=stdin, capture_output=True, text=True, timeout=timeout, env=env); return p.returncode, p.stdout, p.stderr
    if stdin is not None: raise ValueError("a gated call takes no stdin")
    with tempfile.TemporaryFile() as fo, tempfile.TemporaryFile() as fe:  # files: p.wait() re-entrant
        end = time.monotonic() + timeout
        if deadline is not None: end = min(end, deadline)  # the caller's absolute deadline, not a duration sampled before a possible pause
        # the budget starts BEFORE registration, identity reads, the ledger fsync and the release, not after them
        def br():
            if before_release: before_release()
            if time.monotonic() >= end: raise subprocess.TimeoutExpired(argv, timeout)  # the last moment before `go`: a client is never released after its deadline
        p = gated_popen(argv, gate, "clients", br, (lambda: after_exit(None, "")) if after_exit else None, defer=True, stdout=fo, stderr=fe)
        intr = None; done = {}
        while not done:
            try:
                if DEFER["on"]:
                    DEFER["on"] = False
                    if DEFER["hit"]: DEFER["hit"] = False; raise KeyboardInterrupt()
                p.wait(max(0.0, end - time.monotonic()))
                reaped(p, fo, fe, after_exit, done)  # inside this try
            except subprocess.TimeoutExpired:
                p.kill(); p.wait(); LIVE.remove(p)  # unconfirmed: no after_exit
                if intr: raise intr
                raise
            except KeyboardInterrupt as e: intr = e  # wait for the client
        if DEFER["hit"]: DEFER["hit"] = False; intr = intr or KeyboardInterrupt()
        if intr: raise intr
        return done["res"]


def reaped(p, fo, fe, after_exit, done):
    """Once per client: read its output, settle it (after_exit), take it out of LIVE. From entry a TERM is recorded, not raised (DEFER), so the
    three steps are never split; run() raises it after. A TERM before entry is caught by run()'s try and re-enters here; `done` stops a repeat."""
    DEFER["on"] = True
    try:
        if done: return
        fo.seek(0); fe.seek(0); out, err = fo.read().decode(errors="replace"), fe.read().decode(errors="replace")
        if after_exit: after_exit(p.returncode, err)
        LIVE.remove(p); done["res"] = (p.returncode, out, err)
    finally: DEFER["on"] = False


# ---------------------------------------------------------------- ledger cleanup
LEDGER_FORMAT = "format gated-1"
INSPECT_OWNER = lambda n: ["docker", "inspect", "--type", "container", "-f", '{{index .Config.Labels "cleat.run"}}', n]  # site 1
INSPECT_PLAIN = lambda n: ["docker", "inspect", "--type", "container", n]  # site 2


def absent(rc, err, name):
    """True ONLY for the daemon's own not-found reply naming this container, judged on rc and stderr (MEASURED for BOTH argvs above, CLI and daemon
    29.8.2; site 2 also prints `[]` on stdout, unused). A dial failure, `Cannot connect`, the client-made 'no such object', any other text, or rc 0 is NOT absence."""
    return rc == 1 and ("Error response from daemon: No such container: " + name) in [l.strip() for l in err.splitlines()]


def fsync_dir(d):
    fd = os.open(d, os.O_RDONLY)
    try: os.fsync(fd)
    finally: os.close(fd)


def write_ledger(path, keep):
    """Atomic: the file holds either every old line or exactly `keep`, whatever kills this process and when."""
    d = os.path.dirname(path); tmp = None
    if keep:
        tmp = os.path.join(d, ".%s.tmp.%d" % (os.path.basename(path), os.getpid()))
        with open(tmp, "w") as f:
            test_crash("mid_write"); f.write("\n".join(keep) + "\n"); f.flush(); os.fsync(f.fileno())
    test_hold("recon-pre-replace", os.getpid())  # case 20
    try: owner_if_locked()  # LockLost commits nothing
    except LockLost:
        if tmp: os.remove(tmp)
        raise
    test_crash("pre_replace")
    if tmp: os.replace(tmp, path)
    else: os.remove(path)
    fsync_dir(d)


def ledger_add(rdir, inv, line):
    """Append + fsync. A NEW file is published whole with LEDGER_FORMAT as its first line (tmp, fsync, os.link fails if it exists), so a file holding an
    entry of this harness starts with the marker; one without it is ec913b40's, where "no `inflight`" proves nothing."""
    path = os.path.join(rdir, "ledger", inv)
    owner_if_locked()  # a writer the lock no longer names writes nothing (LockLost, rc 5)
    if not os.path.exists(path):
        tmp = os.path.join(os.path.dirname(path), ".%s.tmp.%d" % (inv, os.getpid()))
        with open(tmp, "w") as f: f.write(LEDGER_FORMAT + "\n" + line + "\n"); f.flush(); os.fsync(f.fileno())
        test_crash("first_entry")
        try: os.link(tmp, path); fsync_dir(os.path.dirname(path)); return
        except FileExistsError: pass
        finally: os.remove(tmp)
    with open(path, "a") as f: f.write(line + "\n"); f.flush(); os.fsync(f.fileno())


def ledger_lines(path):
    """(gated, meaningful lines without the marker). A torn append parses as nothing the cleanup knows: kept, failed."""
    lines = [l for l in open(path, errors="replace").read().splitlines() if l.strip()]
    gated = lines[:1] == [LEDGER_FORMAT]
    return gated, (lines[1:] if gated else lines)


def ledger_names(rdir):
    ldir = os.path.join(rdir, "ledger")
    return sorted(n for n in (os.listdir(ldir) if os.path.isdir(ldir) else []) if not n.startswith("."))


def cleanup(rdir, only_inv=None, entries=None):
    """Remove what ledgers recorded. 0 clean; 1 any failure (a transport error is never absence); 3 if only unresolved creates remain (released, never confirmed).
    A container is dropped only on the daemon's own not-found reply or after remove + that reply."""
    ldir = os.path.join(rdir, "ledger")
    live = recorded_live(("clients",))  # `observers` does not block row-local cleanup (a blocked-gate iteration proceeds)
    if live:
        print("LIVE CLIENT %s: a docker client that may create is not confirmed gone; nothing removed" % ", ".join(live), file=sys.stderr); return 1
    failed = unresolved = False
    for name in os.listdir(ldir) if os.path.isdir(ldir) else []:
        if name.startswith(".") and ".tmp." in name:
            try: os.remove(os.path.join(ldir, name))
            except OSError: pass
    for name in ledger_names(rdir):
        if only_inv and name != only_inv and not name.startswith(only_inv + "-"):
            continue
        path = os.path.join(ldir, name)
        gated, lines = ledger_lines(path)
        infl = {}; settled = set()
        for l in lines:
            k, _, rest = l.partition(" ")
            if k == "inflight": infl[rest.split(" ")[0]] = l
            elif k == "settled": settled.add(rest.split(" ")[0])
        pend = {n for n in infl if n not in settled}
        keep = []; dropped = set(); kept_names = set(); seen_container = set(); removed_dirs = []
        for line in sorted(lines, key=lambda l: l.partition(" ")[0] != "container"):  # containers FIRST: a delayed create that lands before the container's inspect recreates its bind sources, and the directory checks below must come after it
            kind, _, rest = line.partition(" ")
            if kind in ("inflight", "settled"): continue
            if entries and line not in entries:
                keep.append(line); kept_names.add(rest.partition(" ")[0]); continue
            if kind == "container":
                cname, _, inv = rest.partition(" "); seen_container.add(cname)
                rc, out, err = run(INSPECT_OWNER(cname), 20)
                if absent(rc, err, cname):
                    if gated and cname not in pend: dropped.add(cname); continue
                    why = ("a create released at %s was never confirmed" % (infl[cname].split(" ")[-1] if cname in infl else "?")) if gated else \
                          ("ledger %s predates the gated harness (no format line): whether its create was sent is unknown" % name)
                    print("cleanup: UNRESOLVED %s: %s; its container may still appear. Kept; never delete it by hand. --cleanup removes it if it appears; to run rows meanwhile, "
                          "use a new RDPSS_DIR (README, Recovery lock, step 4)" % (cname, why), file=sys.stderr)
                    keep.append(line); kept_names.add(cname); unresolved = True; continue
                if rc != 0 or out.strip() != inv:
                    print("cleanup: cannot confirm ownership of %s (%s)" % (cname, (out + err).strip()), file=sys.stderr); keep.append(line); kept_names.add(cname); failed = True; continue
                run(["docker", "rm", "-f", "-v", cname], 60)
                rc, out, err = run(INSPECT_PLAIN(cname), 20)
                if absent(rc, err, cname):
                    dropped.add(cname); continue  # resolved by presence: one request makes at most one container of that name, now gone
                print("cleanup: absence of %s not confirmed (%s)" % (cname, (out + err).strip()[:200]), file=sys.stderr); keep.append(line); kept_names.add(cname); failed = True
            elif kind == "dir":
                if re.search(r"/(src|bin\.tmp|fx|probe)\.[0-9]+-[0-9]+(-[0-9]+)?(\.a[0-9])?$", rest) and os.path.dirname(rest) == rdir.rstrip("/"):
                    subprocess.run(["rm", "-rf", rest])
                if os.path.exists(rest):
                    print("cleanup: %s still present" % rest, file=sys.stderr); keep.append(line); failed = True
                else: removed_dirs.append(line)  # dropped below unless a container of this ledger is still kept (see after the loop)
            else:
                keep.append(line); failed = True
        if seen_container & kept_names:
            # A kept container may still reach the daemon after this inspect, and `docker run -v` creates a missing bind source: the directory records stay
            # (removed again by every cleanup) until the container's absence is terminal, so a recreated directory is never left untracked.
            keep += removed_dirs
        for n in sorted(infl.keys() | settled):  # their inflight/settled lines follow the container line's fate
            if n in dropped: continue
            if n in kept_names or n in pend:
                if n in kept_names or n not in seen_container:
                    keep += [l for l in lines if l.partition(" ")[0] in ("inflight", "settled") and l.split(" ")[1] == n]
                    if n not in kept_names: print("cleanup: UNRESOLVED %s: an inflight record with no container line; kept" % n, file=sys.stderr); unresolved = True
        try:
            if keep: write_ledger(path, ([LEDGER_FORMAT] if gated else []) + keep)
            else: write_ledger(path, [])
        except LockLost as e:
            print("LOCK LOST: %s; the ledger was not rewritten" % e, file=sys.stderr); return 1
    return 1 if failed else (3 if unresolved else 0)


def campaign(rdir, sha, go_id, go_rd, pg_id, pg_rd, extra):
    def sha256(p):
        return subprocess.run(["shasum", "-a", "256", p], capture_output=True, text=True).stdout.split()[0]
    b = os.path.join(rdir, "bin")
    c = dict(built_sha=sha, worker_sha256=sha256(b + "/cleat-worker"), wasm_sha256=sha256(b + "/residentheld.wasm"),
             wasm_unpatched_sha256=sha256(b + "/residentheld.unpatched.wasm"), bin_extra=json.loads(extra),
             go_image_id=go_id, go_image_repodigest=go_rd, pg_image_id=pg_id, pg_image_repodigest=pg_rd,
             L_MIB=L_MIB, SOFT_FRACTION=SOFT_FRACTION, SOFT_MIB=SOFT_MIB, ROW_LIMIT_MIB=ROW_LIMIT_MIB, PREFLIGHT_MEM_MIB=PREFLIGHT_MEM_MIB,
             toolchain=open(b + "/TOOLCHAIN").read().strip(), utc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()))
    json.dump(c, open(os.path.join(rdir, "campaign.json"), "w"), indent=1)



# ---------------------------------------------------------------- parsers (pure)
def smaps(text):
    m = {}
    for l in text.splitlines():
        f = l.split()
        if len(f) >= 2 and f[0].endswith(":") and f[1].isdigit():
            m[f[0][:-1]] = int(f[1])
    miss = [k for k in ("Pss", "Rss", "Swap", "SwapPss") if k not in m]
    return dict(Pss_kb=m.get("Pss"), Rss_kb=m.get("Rss"), Swap_kb=m.get("Swap"), SwapPss_kb=m.get("SwapPss"), missing=miss)


METRIC_FAMILIES = {"runs": "cleat_resident_runs", "charged_bytes": "cleat_resident_memory_charged_bytes", "budget_bytes": "cleat_resident_memory_budget_bytes",
                   "refusals": "cleat_resident_refusals_total", "evictions": "cleat_resident_evictions_total", "pressure": "cleat_memory_pressure",
                   "mem_total_bytes": "cleat_memory_total_bytes", "mem_rss_bytes": "cleat_memory_rss_bytes"}


def metrics(text):
    """An absent family is None and listed in missing (never a silent 0); *_total families are summed over their labels."""
    vals, lines = {}, []
    for l in text.splitlines():
        if l.startswith("#") or not l.strip(): continue
        m = re.match(r'^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{[^}]*\})?\s+(\S+)', l)
        if not m: continue
        try: v = float(m.group(3))
        except ValueError: continue
        vals.setdefault(m.group(1), []).append(v)
        if m.group(1).startswith(("cleat_resident_", "cleat_memory_")): lines.append(l)
    out, missing = {}, []
    for k, fam in METRIC_FAMILIES.items():
        if fam in vals:
            v = sum(vals[fam]); out[k] = int(v) if v == int(v) else v
        else:
            out[k] = None; missing.append(k)
    out["missing"] = missing; out["lines"] = lines
    return out


def memevents(text):
    d = {}
    for l in text.splitlines():
        f = l.split()
        if len(f) == 2 and f[1].isdigit(): d[f[0]] = int(f[1])
    miss = [k for k in ("max", "oom", "oom_kill") if k not in d]
    return dict(max=d.get("max"), oom=d.get("oom"), oom_kill=d.get("oom_kill"), missing=miss)


def cgroup_ws(text):
    """`cat memory.current memory.stat`: working set = memory.current - inactive_file; None with the cause in missing on any miss."""
    lines = text.splitlines(); miss = []
    cur = int(lines[0]) if lines and lines[0].strip().isdigit() else None
    if cur is None: miss.append("memory.current")
    ina = None
    for l in lines[1:]:
        f = l.split()
        if len(f) == 2 and f[0] == "inactive_file" and f[1].isdigit(): ina = int(f[1])
    if ina is None: miss.append("inactive_file")
    ws = cur - ina if cur is not None and ina is not None else None
    if ws is not None and ws <= 0: ws = None; miss.append("ws<=0")
    return dict(current_bytes=cur, inactive_file_bytes=ina, ws_bytes=ws, missing=miss)


def meminfo(text):
    d = {}
    for l in text.splitlines():
        f = l.split()
        if len(f) >= 2 and f[0] in ("MemTotal:", "MemAvailable:") and f[1].isdigit(): d[f[0][:-1] + "_kb"] = int(f[1])
    return d


def proc_stat_start(text):
    return text[text.rindex(")") + 2:].split()[19]          # field 22, counted after the LAST ")"


DB_RE = re.compile(r"postgres|mysql|mariadb|mssql|sqlserver|redis|mongo|cockroach|clickhouse|cassandra|etcd|elasticsearch", re.I)


def docker_time_ns(s):
    """A docker RFC3339 time as UTC nanoseconds. `docker info` prints the daemon's LOCAL time with an offset (`...-05:00`), `inspect` prints `...Z`: the offset is applied."""
    import calendar
    m = re.match(r"^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)?$", (s or "").strip())
    if not m or s.startswith("0001-01-01"): return None
    sec = calendar.timegm(tuple(int(x) for x in m.groups()[:6]) + (0, 0, 0))
    tz = m.group(8) or "Z"
    off = 0 if tz == "Z" else (1 if tz[0] == "+" else -1) * (int(tz[1:3]) * 3600 + int(tz[4:6]) * 60)
    return (sec - off) * 10**9 + int((m.group(7) or "0").ljust(9, "0")[:9])


def docker_time(s):
    ns = docker_time_ns(s)
    return None if ns is None else ns // 10**9


def alone_classify(ps_ids, inspects, stats, now_s, own_ids, reads_ok=True):
    """Pure. ps_ids: full IDs running; inspects: id -> (started_at, image); stats: id -> cpu%. Own containers (full IDs) are excluded; other sessions' long-lived
    DB containers (>24h) are allowed; a transient DB (<24h), an unclassifiable image or summed CPU >= 100% blocks. Recorded as counts, age buckets, repositories."""
    nb = [i for i in ps_ids if i not in own_ids]
    excl = len([i for i in ps_ids if i in own_ids])
    blocked, reasons, buckets, repos, dbs = False, [], {}, {}, 0
    if not reads_ok: blocked = True; reasons.append("incomplete")      # a failed `ps`, `info` or `stats` call: nothing was seen, which is not 'nothing there'
    for i in nb:
        if i not in inspects: blocked = True; reasons.append("incomplete"); continue
        started, image = inspects[i]
        t = docker_time(started); age = (now_s - t) if t else None
        b = "?" if age is None else "<1h" if age < 3600 else "1-24h" if age < 86400 else "1-7d" if age < 7 * 86400 else ">7d"
        buckets[b] = buckets.get(b, 0) + 1
        repo = re.sub(r"[:@].*$", "", image); repos[repo] = repos.get(repo, 0) + 1
        if re.fullmatch(r"(sha256:)?[0-9a-f]{12,64}", image): blocked = True; reasons.append("unknown"); continue
        if DB_RE.search(image):
            dbs += 1
            if age is None or age < 86400: blocked = True; reasons.append("transient_db")
    cpu = sum(v for i, v in stats.items() if i not in own_ids)
    if cpu >= 100.0: blocked = True; reasons.append("cpu")
    if any(i not in stats for i in nb): blocked = True; reasons.append("incomplete")
    return dict(complete="incomplete" not in reasons, blocked=blocked, reasons=sorted(set(reasons)), own_excluded=excl, neighbours=len(nb), db_neighbours=dbs,
                age_buckets=buckets, repositories=repos, cpu_percent=round(cpu, 1), now_s=now_s)


def start_body(mb):
    return json.dumps({"entry_point": "hold_then_sleep", "input": {"mb": mb, "ms": 120000}}, separators=(",", ":"))


def decode_result(v):
    """The wire `result` is a string; decode it once, again if that gave a string. Never raises; recorded, never gated."""
    try:
        x = json.loads(v) if isinstance(v, str) else v
        if isinstance(x, str): x = json.loads(x)
        return (x if isinstance(x, dict) else None), (None if isinstance(x, dict) else "not an object")
    except Exception as e:
        return None, str(e)


LIFECYCLE = ("create", "start", "die", "destroy")


def events_classify(lines, own_names, alive, since_ns=None, end_token=None):
    """Pure. `lines`: the raw `docker events --format '{{json .}}'` lines read until the end marker, `own_names`: this row's container names, `alive`: the stream
    process was still running when it was stopped, `since_ns`: the daemon-clock time of the passing pre-row sample (events before it belong to a window that
    was waited out and are not this row's), `end_token`: the command text of the `exec` the row ran in its own pg AFTER its last snapshot. The marker pair is
    this row's own pg `create` (the stream delivered what it was meant to) and that `exec_create` (every event up to the last snapshot had reached the reader:
    the stream is ordered). A lifecycle event (create/start/die/destroy) of a database or unclassifiable image other than the row's own, inside
    [since_ns, end marker], blocks the row; other neighbours' events are counted and left to the CPU sample. An unparseable line, or an event with no
    timeNano while `since_ns` is given, makes the evidence incomplete."""
    bad = 0; marker = False; end = False; own_seen = {}; nb = {}; before = 0; blocked = False; reasons = []
    for l in lines:
        if not l.strip(): continue
        try:
            e = json.loads(l); act = e["Action"]; at = e["Actor"]["Attributes"]; name = at.get("name", "")
        except Exception:
            bad += 1; continue
        if end_token and name in own_names and act == "exec_create: " + end_token: end = True
        if act not in LIFECYCLE: continue
        if since_ns is not None:
            t = e.get("timeNano")
            if not isinstance(t, int) or isinstance(t, bool): bad += 1; continue
            if t < since_ns: before += 1; continue
        if name in own_names:
            own_seen[act] = own_seen.get(act, 0) + 1
            if act == "create" and name.endswith("-pg"): marker = True
            continue
        nb[act] = nb.get(act, 0) + 1
        image = at.get("image", "")
        if DB_RE.search(image) or re.fullmatch(r"(sha256:)?[0-9a-f]{12,64}", image) or not image:
            blocked = True; reasons.append("neighbour_db_event")
    if bad: reasons.append("unparseable")
    if not alive: reasons.append("stream_died")
    if not marker: reasons.append("no_marker")
    if not end: reasons.append("no_end_marker")
    return dict(complete=not bad, stream_alive=bool(alive), marker_seen=marker, end_marker_seen=end, blocked=blocked, reasons=sorted(set(reasons)), own_events=own_seen,
                neighbour_events=nb, events_before_window=before, since_ns=since_ns, lines=len(lines))


class EventStream:
    """`docker events` for container lifecycle, read on a thread for the whole row. Started with `--since` a daemon-clock time read BEFORE the first preflight
    sample, so the daemon replays anything between that time and the subscription (the asynchronous start cannot lose an event). Stopped by `finish()`: teardown
    is cleanup, never part of the end-marker wait. The reader is recorded in the lock's `observers` file (it creates nothing)."""
    def __init__(self, clock=time.monotonic, sleep=time.sleep):
        self.lines = []; self.at = []; self.proc = None; self.t = None; self.clock = clock; self.sleep = sleep

    def start(self, since_s):
        self.proc = subprocess.Popen(["docker", "events", "--since", str(int(since_s)), "--filter", "type=container", "--format", "{{json .}}"], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
        try: lock_add("observers", self.proc.pid)
        except LockLost: self.stop(); raise
        self.t = threading.Thread(target=self._read, daemon=True); self.t.start()

    def _read(self):
        for l in self.proc.stdout: self.at.append(self.clock()); self.lines.append(l)  # stamp first

    def alive(self): return self.proc is not None and self.proc.poll() is None

    def lines_until(self, until): return [l for l, t in zip(list(self.lines), list(self.at)) if t <= until]

    def saw(self, token):
        return any(token in l for l in list(self.lines))

    def await_token(self, token, until):
        """True iff a line containing token ARRIVED by `until` (absolute monotonic). Each sleep is capped at the time left; a later line is never counted."""
        while self.clock() < until:
            if any(token in l for l in self.lines_until(until)): return True
            if not self.alive(): break
            self.sleep(min(0.2, max(0.0, until - self.clock())))
        return any(token in l for l in self.lines_until(until))

    def stop(self):
        alive = self.alive()
        if self.proc is not None:
            if alive:
                self.proc.terminate()
                try: self.proc.wait(3)
                except subprocess.TimeoutExpired: self.proc.kill(); self.proc.wait(3)
            if self.t: self.t.join(2)
        return alive


REFUSAL_RE = re.compile(r"flag provided but not defined|unknown flag|invalid value|wasmtime is the only WASM backend|unknown driver|unsupported driver", re.I)


def boot_refusal(state, logs):
    """Pure. A worker that exited before it ever answered /healthz, exit code 1 or 2, not OOM-killed, whose own log names a refusal of its configuration: permanent
    (re-running the same command cannot help). Any other early exit stays a retryable `worker_exited`."""
    return bool(state) and not state.get("OOMKilled") and state.get("ExitCode") in (1, 2) and bool(REFUSAL_RE.search(logs or ""))


SUPPORTED = {("idle", 4), ("idle", 16), ("live16", 4), ("live16", 16)}
SCHEDULE = [("live16", 16, "c"), ("idle", 4, "a"), ("idle", 16, "c"), ("live16", 4, "a"), ("idle", 4, "b"), ("idle", 16, "d"), ("live16", 4, "b"), ("live16", 16, "d")]


def validate_row_args(guest, n, rep, flags):
    """Pure. Reject before anything is created or recorded: an unsupported guest/count (the shared VM bounds a row to 16 held runs), an unknown flag, and any
    mode/rep/count combination that is not one of three: a scheduled cell (a-d, a (guest, N, rep) of SCHEDULE, no flag), the control (rep x,
    --control-unpatched) or the dry run (rep y, --dry-run), the last two at any supported guest and N. A control or dry run under a scheduled rep would share that cell's disposition history."""
    try: n = int(n)
    except (TypeError, ValueError): return "N is not an integer: %r" % (n,)
    if (guest, n) not in SUPPORTED: return "unsupported guest/N %s/%s (supported: idle|live16 x 4|16)" % (guest, n)
    unknown = [f for f in flags if f not in ("--dry-run", "--control-unpatched")]
    if unknown: return "unknown flag %s" % unknown
    if "--dry-run" in flags and "--control-unpatched" in flags: return "--dry-run and --control-unpatched are exclusive"
    if rep in ("a", "b", "c", "d"):
        if flags: return "rep %s is a scheduled cell and takes no mode flag (control is rep x, dry run is rep y)" % rep
        if (guest, n, rep) not in SCHEDULE: return "%s-%d-%s is not a scheduled cell" % (guest, n, rep)
    elif rep == "x":
        if list(flags) != ["--control-unpatched"]: return "rep x is the control and needs exactly --control-unpatched"
    elif rep == "y":
        if list(flags) != ["--dry-run"]: return "rep y is the dry run and needs exactly --dry-run"
    else: return "unsupported rep %r" % (rep,)
    return None


# ---------------------------------------------------------------- the row
class Abort(Exception):
    def __init__(self, kind, cls, msg=""):
        super().__init__("%s: %s" % (kind, msg)); self.kind, self.cls = kind, cls


def append_record(rdir, rec):
    line = (json.dumps(rec, separators=(",", ":")) + "\n").encode()
    fd = os.open(os.path.join(rdir, "attempts.jsonl"), os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o644)
    try: os.write(fd, line); os.fsync(fd)
    finally: os.close(fd)


WORKER_ARGS = ["/b/cleat-worker", "--driver=postgres", "--db=postgres://postgres@127.0.0.1:5432/cleat?sslmode=disable", "--migrate-on-start", "--api-addr=127.0.0.1:8080",
               "--require-auth=false", "--resident-memory-budget-mb=1024", "--resident-window-floor=5m", "--resident-window-cap=5m"]


class Row:
    def __init__(self, rdir, camp, guest, n, rep, inv, flags, session):
        self.rdir, self.c, self.guest, self.n, self.rep, self.inv, self.session = rdir, camp, guest, n, rep, inv, session
        self.mb = 16 if guest == "live16" else 0
        self.dry = "--dry-run" in flags; self.control = "--control-unpatched" in flags
        self.t0 = time.monotonic()
        self.o = dict(guest=guest, n=n, mb=self.mb, rep=rep, dry_run=self.dry, control=self.control, absent=[], abort=None, evidence_unavailable=[], phases=[], phases_done=0)
        self.w_name = "rdpss-%s-%s-w" % (session, inv); self.pg_name = "rdpss-%s-%s-pg" % (session, inv)
        self.w_id = self.pg_id = None; self.window_ns = None; self.worker_exited = False; self.healthy_seen = False; self.stream = None
        self.pre_deadline = None; self.deadline = None; self.deadline_active = True; self.clock = time.monotonic; self.sleep = time.sleep
        self.events = EventStream(clock=self.clock, sleep=self.sleep)

    def _expired(self):
        return Abort("row_deadline", "retry", "the row deadline passed") if self.deadline is not None else Abort("preflight_expired", "none", "deadline")

    def bound(self, timeout):
        """One monotonic deadline for every docker call: the preflight deadline until the memory gate passes, the row deadline after. Raises when it has passed."""
        d = self.deadline if self.deadline is not None else self.pre_deadline
        if d is None or not self.deadline_active: return timeout
        rem = d - time.monotonic()
        if rem <= 0: raise self._expired()
        return min(timeout, rem)

    # ---- docker plumbing; the only raw `docker exec` is here
    def phase(self, name):
        self.o["phases"].append(name); self.o["phases_done"] = len(self.o["phases"])

    def settle(self, name):
        """after_exit of a released create: `settled` only when the client never ran (rc None) or `settles(rc, err)`; else the entry stays unresolved."""
        def f(rc, err):
            if rc is None or settles(rc, err): ledger_add(self.rdir, self.inv, "settled %s %s" % (name, self.inv))
        return f

    def docker(self, argv, timeout=30, stdin=None, gate_name=None, creates=False):
        """Every docker call of a row. A call that timed out because the deadline clipped it IS the deadline passing (preflight_expired or row_deadline); an ordinary
        timeout is `exec_timeout`, retryable. Neither reaches `finish` as a bare TimeoutExpired (which would be a permanent `harness_exception`)."""
        t = self.bound(timeout)
        kw = {}
        if gate_name:
            kw["gate"] = "create"
            if creates:
                kw["before_release"] = lambda: ledger_add(self.rdir, self.inv, "inflight %s %s %d" % (gate_name, self.inv, int(time.time())))
                kw["after_exit"] = self.settle(gate_name)
        d = self.deadline if self.deadline is not None else self.pre_deadline
        if gate_name and self.deadline_active and d is not None: kw["deadline"] = d
        try:
            return run(["docker"] + argv, t, stdin, **kw)
        except LockLost as e:
            raise Abort("lock_lost", "retry", str(e))
        except subprocess.TimeoutExpired:
            if t < timeout: raise self._expired()
            raise Abort("exec_timeout", "retry", "docker %s timed out after %ss" % (" ".join(argv[:2]), int(t)))

    def wexec(self, evidence, args, timeout=30, stdin=None):
        if self.worker_exited:
            self.o["evidence_unavailable"].append(evidence); return None
        argv = ["exec"] + (["-i"] if stdin is not None else []) + [self.w_name] + args
        try:
            rc, out, err = self.docker(argv, timeout, stdin)
            if rc == 0: return out
            exc = Abort("exec_failed", "retry", "%s rc=%s %s" % (evidence, rc, err.strip()[:200]))
        except Abort as e:
            if e.kind != "exec_timeout": raise                # a passed deadline is not a worker failure
            exc = Abort("exec_timeout", "retry", evidence)
        try: st = self.worker_state()
        except Exception: st = None                      # evidence collection must not replace the original failure `exc`
        if st and (not st["Running"] or st["RestartCount"] > 0 or st["StartedAt"] != self.o.get("started_at_create")):
            # record the exit FIRST, as the retryable runtime exit; optional evidence (the log) may then only upgrade it, never replace or lose it
            self.worker_exited = True
            self.o["evidence_unavailable"].append(evidence)
            self.set_abort("worker_exited", "retry", "w not running (exit %s oom %s)" % (st.get("ExitCode"), st.get("OOMKilled")))
            try:
                logs = self.docker(["logs", "--tail", "30", self.w_name], 20)
                self.o["worker_logs_tail"] = (logs[1] + logs[2])[-1500:]
            except Exception:
                self.o["worker_logs_tail"] = None; self.o["evidence_unavailable"].append("worker_logs")
            ab = self.o["abort"]
            if ab["kind"] == "worker_exited" and not self.healthy_seen and boot_refusal(st, self.o["worker_logs_tail"]):
                ab.update(kind="boot_refused", msg=("w refused its configuration (exit %s)" % st.get("ExitCode"))[:300], **{"class": "stop"})
            return None
        raise exc

    def pexec(self, args, timeout=30):
        rc, out, err = self.docker(["exec", self.pg_name] + args, timeout)
        if rc != 0: raise Abort("exec_failed", "retry", "pg exec rc=%s %s" % (rc, err.strip()[:200]))
        return out

    def set_abort(self, kind, cls, msg=""):
        if self.o["abort"] is None: self.o["abort"] = dict(kind=kind, **{"class": cls}, msg=msg[:300], phase=(self.o["phases"][-1] if self.o["phases"] else "start"))
        else: self.o.setdefault("later_errors", []).append(kind)

    def worker_state(self):
        rc, out, err = self.docker(["inspect", "-f", "{{.State.Running}}|{{.State.ExitCode}}|{{.State.OOMKilled}}|{{.RestartCount}}|{{.State.StartedAt}}", self.w_name], 15)
        if rc != 0: return None
        try:
            a = out.strip().split("|")
            return dict(Running=a[0] == "true", ExitCode=int(a[1]), OOMKilled=a[2] == "true", RestartCount=int(a[3]), StartedAt=a[4])
        except (IndexError, ValueError): return None

    def own_ids(self): return {self.w_id, self.pg_id} - {None}

    # ---- run-alone
    def alone_sample(self):
        own = self.own_ids()
        reads_ok = True
        rc, out, _ = self.docker(["system", "info", "--format", "{{.SystemTime}}"], 20); t_ns = docker_time_ns(out.strip()); reads_ok &= rc == 0 and t_ns is not None
        now = t_ns // 10**9 if t_ns is not None else int(time.time())
        rc, out, _ = self.docker(["ps", "--no-trunc", "-q"], 20); ids = out.split(); reads_ok &= rc == 0
        ins = {}
        for i in ids:
            if i in own: continue
            rc, o2, _ = self.docker(["inspect", "-f", "{{.State.StartedAt}}\t{{.Config.Image}}", i], 15)
            if rc == 0 and "\t" in o2: s, im = o2.strip().split("\t", 1); ins[i] = (s, im)
        rc, out, _ = self.docker(["stats", "--no-stream", "--no-trunc", "--format", "{{.ID}}\t{{.CPUPerc}}"], 60)
        reads_ok &= rc == 0
        st = {}
        for l in out.splitlines():
            if "\t" in l:
                i, p = l.split("\t", 1)
                try: st[i] = float(p.strip().rstrip("%"))
                except ValueError: pass
        a = alone_classify(ids, ins, st, now, own, reads_ok); a["t_ns"] = t_ns
        return a

    def create(self, kind, name, argv):
        try: assert_owner()
        except LockLost as e: raise Abort("lock_lost", "retry", str(e))
        ledger_add(self.rdir, self.inv, "container %s %s" % (name, self.inv))                       # BEFORE the create
        rc, out, err = self.docker(["create", "--name", name, "--platform", "linux/arm64", "--label", "cleat.task=resident-daemon-pss", "--label", "cleat.session=" + self.session,
                                    "--label", "cleat.run=" + self.inv, "--cgroupns=private"] + argv, 60, gate_name=name, creates=True)
        if rc != 0: raise Abort("setup_failed", "retry", "create %s: %s" % (kind, err.strip()[:200]))
        cid = out.strip()
        rc, out, err = self.docker(["start", name], 60, gate_name=name)
        if rc != 0: raise Abort("setup_failed", "retry", "start %s: %s" % (kind, err.strip()[:200]))
        return cid

    def http(self, evidence, method, path, body=None, timeout=30):
        args = ["curl", "-sS", "-X", method, "-o", "/dev/stdout", "-w", "\n%{http_code}", "-H", "Content-Type: application/json"] + (["--data-binary", "@-"] if body is not None else []) + ["http://127.0.0.1:8080" + path]
        out = self.wexec(evidence, args, timeout, stdin=body)
        if out is None: return None, None
        text, _, code = out.rpartition("\n")
        return int(code) if code.isdigit() else 0, text

    def get_metrics(self, tag):
        out = self.wexec("metrics_" + tag, ["curl", "-sS", "http://127.0.0.1:8080/metrics"])
        if out is None: return None
        m = metrics(out)
        names = {"charged_bytes": "charge", "budget_bytes": "budget_bytes"}
        for k, v in m.items():
            if k in ("missing", "lines"): continue
            key = "%s_%s" % (names.get(k, k), tag)
            self.o[key] = v
            if v is None: self.o["absent"] = sorted(set(self.o["absent"]) | {key} | ({"budget_bytes"} if k == "budget_bytes" else set()))
            if k == "budget_bytes" and tag == "m3": self.o["budget_bytes"] = v
        self.last_metric_lines = m["lines"]
        return m

    def read_smaps(self, tag):
        out = self.wexec("smaps_" + tag, ["cat", "/proc/1/smaps_rollup"])
        if out is None: return
        s = smaps(out)
        self.o.update({"pss_%s_kb" % tag: s["Pss_kb"], "rss_%s_kb" % tag: s["Rss_kb"], "swap_kb_%s" % tag: s["Swap_kb"], "swap_pss_kb_%s" % tag: s["SwapPss_kb"], "smaps_missing_%s" % tag: s["missing"]})

    def read_cgroup(self, tag):
        for who, ex in (("w", lambda a, e: self.wexec(e, a)), ("pg", lambda a, e: self.pexec(a))):
            if who == "w" and self.worker_exited: continue
            ev = ex(["cat", "/sys/fs/cgroup/memory.events"], "memevents_%s_%s" % (who, tag))
            if ev is not None: self.o["cg_%s_%s" % (who, tag)] = memevents(ev)
        if tag in ("base", "held"):
            ws = self.wexec("cgroup_ws_" + tag, ["sh", "-c", "cat /sys/fs/cgroup/memory.current /sys/fs/cgroup/memory.stat"])
            if ws is not None:
                d = cgroup_ws(ws); self.o["ws_%s_bytes" % tag] = d["ws_bytes"]; self.o["ws_missing_%s" % tag] = d["missing"]
            mi = self.pexec(["cat", "/proc/meminfo"]); self.o["meminfo_" + tag] = meminfo(mi)

    def poll(self, fn, secs, step=0.2):
        end = time.monotonic() + secs
        while True:
            v = fn()
            if v: return v
            if self.worker_exited or time.monotonic() > end: return None
            self.bound(0)                                # raises once the row's deadline has passed
            time.sleep(step)

    # ---- phases
    def preflight(self):
        """Waits for a usable window until `pre_deadline` (one deadline for the whole gate, never reset) and never past the start cutoff."""
        while True:
            self.check_start()
            if os.path.exists(os.environ.get("RDPSS_DISK_LOW_FLAG", "/nonexistent")): raise Abort("preflight_expired", "none", "disk_low")
            a = self.alone_sample()
            self.check_start()                       # a slow sample that returns after the deadline or the cutoff proves nothing about a window that has closed
            if a["blocked"] or not a["complete"]:
                self.o["alone_waited_s"] = self.o.get("alone_waited_s", 0) + 30; self.o.setdefault("alone_wait_reasons", []).append(a["reasons"]); self.nap(30); continue
            return a

    def check_start(self):
        if time.monotonic() >= self.pre_deadline: raise Abort("preflight_expired", "none", "no usable window")
        if time.time() >= float(os.environ["RDPSS_START_CUTOFF_EPOCH"]): raise Abort("preflight_expired", "none", "start cutoff passed")

    def nap(self, secs):
        time.sleep(max(0.0, min(secs, self.pre_deadline - time.monotonic())))

    def execute(self):
        o, c = self.o, self.c
        o["frozen"] = os.environ.get("RDPSS_FROZEN", "")
        append_record(self.rdir, dict(state="started", cell="%s-%d-%s" % (self.guest, self.n, self.rep), inv=self.inv, iter=0, utc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())))
        o["alone_pre"] = None
        cutoff = float(os.environ["RDPSS_START_CUTOFF_EPOCH"]) - time.time()
        self.pre_deadline = self.t0 + max(0.0, min(int(os.environ.get("RDPSS_WAIT_S", "600")), cutoff))
        rc, out, _ = self.docker(["system", "info", "--format", "{{.SystemTime}}"], 20); t0 = docker_time_ns(out.strip())
        if rc != 0 or t0 is None: raise Abort("setup_failed", "retry", "docker time unreadable before the event stream")
        o["events_since_s"] = t0 // 10**9 - 1                # the replay start: before the first preflight sample, so the attach delay loses nothing
        try: self.events.start(o["events_since_s"])
        except OSError as e: raise Abort("setup_failed", "retry", "docker events: %s" % e)
        # preflight with pg created (its meminfo is the VM's): wait until MemAvailable clears the gate
        while True:
            self.o["alone_pre"] = self.preflight(); self.window_ns = self.o["alone_pre"]["t_ns"]     # the row's window opens at the PASSING sample, not at the stream start
            self.pg_id = self.create("pg", self.pg_name, ["--network", "none", "--memory=%dm" % PG_MIB, "--memory-swap=%dm" % PG_MIB, "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-e", "POSTGRES_DB=cleat", self.c["pg_image_id"],
                                                          "postgres", "-c", "listen_addresses=127.0.0.1", "-c", "max_connections=200"])
            if not self.poll(lambda: self.docker(["exec", self.pg_name, "pg_isready", "-h", "127.0.0.1"], 10)[0] == 0, 60, 1): raise Abort("pg_not_ready", "retry")
            mi = meminfo(self.pexec(["cat", "/proc/meminfo"]))
            if mem_ok(mi, c["PREFLIGHT_MEM_MIB"]): break
            o.setdefault("blocked_mem", []).append(mi.get("MemAvailable_kb"))
            if run_cleanup(self.rdir, self.inv) != 0: raise Abort("cleanup_failed", "stop", "pg of a blocked memory gate could not be removed")   # never record a terminal expiry over live resources
            self.pg_id = None
            self.check_start()
            self.nap(30)
        self.deadline = time.monotonic() + int(os.environ.get("RDPSS_ROW_S", "480"))
        # 1. create_w
        self.w_id = self.create("w", self.w_name, ["--network", "container:" + self.pg_id, "--memory=%dm" % L_MIB, "--memory-swap=%dm" % L_MIB, "-v", self.rdir + "/bin:/b:ro", "--entrypoint", WORKER_ARGS[0], self.c["go_image_id"]] + WORKER_ARGS[1:])
        st = self.worker_state(); o["started_at_create"] = st and st["StartedAt"]
        for k, v in (("cgroupns_w", "w"), ("cgroupns_pg", "pg")):
            o[k] = self.docker(["inspect", "-f", "{{.HostConfig.CgroupnsMode}}", self.w_name if v == "w" else self.pg_name], 15)[1].strip()
        # the worker may still be booting: poll /healthz
        def healthy():
            try: return self.worker_exited or self.wexec("health", ["curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "http://127.0.0.1:8080/healthz"], 10) == "200"
            except Abort as e:                               # w still Running and not answering yet: booting; a passed deadline is not that
                if e.kind in ("row_deadline", "preflight_expired"): raise
                return False
        if not self.poll(healthy, 90, 0.5) and not self.worker_exited:
            raise Abort("health_timeout", "retry")
        if self.worker_exited: return
        self.healthy_seen = True
        cmd = self.wexec("cmdline", ["cat", "/proc/1/cmdline"]) or ""
        o["cmdline"] = cmd.split("\0")[:-1] if cmd.endswith("\0") else cmd.split("\0")
        sha = (self.wexec("exe_sha", ["sha256sum", "/proc/1/exe"]) or "").split()
        o["worker_sha256_row"] = sha[0] if sha else None
        o["uname_m"] = (self.wexec("uname", ["uname", "-m"]) or "").strip()
        if self.worker_exited: return                    # the worker went between the health poll and these reads: the abort is recorded, nothing here is evidence
        self.phase("create_w")
        self.phase("health")
        # 3. deploy
        import base64, hashlib
        wb = open(self.rdir + "/bin/" + ("residentheld.unpatched.wasm" if self.control else "residentheld.wasm"), "rb").read()
        o["wasm_sha256_row"] = hashlib.sha256(wb).hexdigest()
        code, text = self.http("deploy", "POST", "/api/definitions", json.dumps({"name": "residentheld-rdpss", "wasm_bytes_base64": base64.b64encode(wb).decode()}))
        if code is None: return
        o["deploy_status"] = code
        if code not in (200, 201): raise Abort("deploy_refused" if 400 <= code < 500 else "setup_failed", "stop" if 400 <= code < 500 else "retry", "%s %s" % (code, (text or "")[:200]))
        self.phase("deploy")
        # 4. warm-up: mb 0, holds 120 s, then completes
        wid = self.start_one(0)
        if wid is None: return
        t = time.monotonic(); inst = self.wait_status(wid, "done", int(os.environ.get("RDPSS_WARMUP_S", "180")))
        if inst is None and self.worker_exited: return
        o["warmup_s"] = round(time.monotonic() - t, 1)
        if inst is None: raise Abort("setup_failed", "retry", "warm-up did not complete")
        if inst.get("status") == "failed": raise Abort("warmup_failed", "stop", str(inst)[:200])
        o["inst_warmup"] = dict(status=inst.get("status"), input=inst.get("input")); o["result_raw"] = inst.get("result")
        o["warmup_report"], o["decode_error"] = decode_result(inst.get("result"))
        if not stored_input_ok(o["inst_warmup"], 0): raise Abort("warmup_failed", "stop", "warm-up stored input is not the requested envelope")
        self.phase("warmup")
        # 5. baseline
        self.poll(lambda: (self.get_metrics("m0") or {}).get("runs") == 0, 10)
        if self.worker_exited: return
        time.sleep(0.7)
        self.get_metrics("m1"); self.read_smaps("base"); self.get_metrics("m2"); self.read_cgroup("base")
        stt = self.wexec("stat_base", ["cat", "/proc/1/stat"]); o["starttime_base"] = proc_stat_start(stt) if stt else None
        o["alone_base"] = self.alone_sample() if not self.worker_exited else None
        self.phase("baseline")
        # 6. start N
        ids = []
        for _ in range(self.n):
            i = self.start_one(self.mb)
            if i is None: return
            ids.append(i)
        self.phase("start")
        # 7. held_wait
        got = self.poll(lambda: (self.get_metrics("m3") or {}).get("runs") == self.n, 60)
        if self.worker_exited: return
        if not got: self.get_metrics("m3"); raise Abort("held_timeout", "retry", "held count never reached N")
        self.phase("held_wait")
        # 8. held reading
        time.sleep(0.7)
        self.get_metrics("m3"); self.read_smaps("held"); self.get_metrics("m4"); self.read_cgroup("held")
        stt = self.wexec("stat_held", ["cat", "/proc/1/stat"]); o["starttime_held"] = proc_stat_start(stt) if stt else None
        if self.dry: o["metric_lines"] = getattr(self, "last_metric_lines", [])
        o["inst_held"] = []
        for i in ids:
            code, text = self.http("inst_held", "GET", "/api/workflows/" + i)
            if code is None: break
            try: j = json.loads(text); o["inst_held"].append(dict(status=j.get("status"), input=j.get("input")))
            except Exception: o["inst_held"].append(dict(status="unreadable", input=None))
        self.phase("held")
        # 9. alone_post
        o["alone_post"] = self.alone_sample(); self.phase("alone_post")
        # the end marker: an exec in this row's own pg, AFTER the last snapshot. Its event reaching the reader means every earlier event did (the stream is ordered);
        # a live process alone proves nothing about what it has delivered
        token = "rdpss-end-" + self.inv
        self.pexec(["echo", token])
        until, alive = self.await_end_marker(token)
        o["alone_events"] = events_classify(self.events.lines_until(until), {self.w_name, self.pg_name}, alive, self.window_ns, "echo " + token)
        self.phase("marker")
        # 11. final
        if not self.worker_exited:
            ev = self.wexec("memevents_w_final", ["cat", "/sys/fs/cgroup/memory.events"])
            if ev is not None: o["cg_w_final"] = memevents(ev)
        o["cg_pg_final"] = memevents(self.pexec(["cat", "/sys/fs/cgroup/memory.events"]))
        st = self.worker_state()
        if st: o.update(final_running=st["Running"], final_restart_count=st["RestartCount"], final_started_at=st["StartedAt"], oom_killed_w=st["OOMKilled"])
        rc, out, _ = self.docker(["inspect", "-f", "{{.State.OOMKilled}}", self.pg_name], 15); o["oom_killed_pg"] = out.strip() == "true"
        self.phase("final")

    def await_end_marker(self, token):
        """The marker wait shares the row deadline (20 s cap). Stream teardown is NOT here: it is cleanup, in finish()."""
        until = min(self.deadline, self.clock() + 20.0)
        seen = self.events.await_token("exec_create: echo " + token, until)
        if not seen and self.clock() >= self.deadline: raise self._expired()  # row_deadline, retry
        return until, self.events.alive()

    def start_one(self, mb):
        code, text = self.http("start", "POST", "/api/workflows/residentheld-rdpss/start", start_body(mb))
        if code is None: return None
        if not (200 <= code < 300):
            raise Abort("start_rejected" if 400 <= code < 500 else "setup_failed", "stop" if 400 <= code < 500 else "retry", "%s %s" % (code, (text or "")[:200]))
        try: return json.loads(text)["id"]
        except Exception: raise Abort("setup_failed", "retry", "start answered without an id: %s" % (text or "")[:120])

    def wait_status(self, wid, want, secs):
        res = {}
        def f():
            code, text = self.http("poll", "GET", "/api/workflows/" + wid)
            if code is None: return True
            try: j = json.loads(text)
            except Exception: return False
            res.update(j); return j.get("status") in (want, "failed")
        if not self.poll(f, secs, 1): return None
        return dict(res) if res else None

    def finish(self, exc):
        o = self.o
        if exc is not None:
            if isinstance(exc, Abort): kind, cls = exc.kind, exc.cls
            elif isinstance(exc, KeyboardInterrupt): kind, cls = "interrupted", "retry"
            else: kind, cls = "harness_exception", "stop"
            self.set_abort(kind, cls, str(exc))
        self.deadline_active = False
        try: self.events.stop()                            # evidence collection below is not bound by the row deadline, and may not raise
        except Exception: pass
        o["utc"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
        o.update({k: self.c[k] for k in ("built_sha", "worker_sha256", "wasm_sha256", "wasm_unpatched_sha256", "go_image_id", "go_image_repodigest", "pg_image_id", "L_MIB", "SOFT_MIB", "ROW_LIMIT_MIB", "toolchain")})
        o["WORKER_ARGS_hash"] = None
        o["harness_commit"] = harness_commit()
        reasons = usable(o, self.c)
        cls = classify(o, reasons)
        if not o.get("worker_logs_tail") and cls != "usable" and self.w_id:
            try: o["worker_logs_tail"] = self.docker(["logs", "--tail", "15", self.w_name], 20)[1][-800:]
            except Exception: o["worker_logs_tail"] = None
        return reasons, cls


def harness_commit():
    """Provenance only (read by no judge clause): HEAD, `-dirty` if the harness directory has changes, `unknown` on failure."""
    try:
        here = os.path.dirname(os.path.abspath(__file__))
        h = subprocess.run(["git", "-C", here, "rev-parse", "HEAD"], capture_output=True, text=True, timeout=10).stdout.strip()
        st = subprocess.run(["git", "-C", here, "status", "--porcelain", "--", here], capture_output=True, text=True, timeout=10).stdout.strip()
        return (h + ("-dirty" if st else "")) if h else "unknown"
    except Exception: return "unknown"


def run_cleanup(rdir, inv):
    return cleanup(rdir, inv)


def ledger_pending(rdir, own_inv):
    """Ledger files other than `own_inv`'s that still name something: a container or directory an earlier invocation may have left alive."""
    return sorted(n for n in ledger_names(rdir) if n != own_inv and ledger_lines(os.path.join(rdir, "ledger", n))[1])


def may_dispatch(rdir, inv):
    """None when a row may start; else why not. Pending cleanup and unresolved attempts block EVERY cell, not only their own."""
    lp = ledger_pending(rdir, inv)
    if lp: return "ledger entries remain (%s): run --cleanup" % ",".join(lp)
    pa = pending_attempts(load_records(rdir))
    if pa: return "unresolved attempt(s) %s: run --cleanup" % ",".join("%s/%s" % k for k in pa)
    return None


def resolve(rdir):
    """After a verified-clean ledger: give every attempt left `started` or `cleanup_failed` an outcome that is never usable and still counts as a try."""
    if ledger_pending(rdir, ""): print("resolve: ledger not clean", file=sys.stderr); return 2
    recs = load_records(rdir); last = {}
    for r in recs: last[(r["inv"], r["iter"])] = r
    for (inv, it), r in sorted(last.items()):
        if r["state"] not in ("started", "cleanup_failed"): continue
        cls = "stop" if r.get("class") == "stop" else "retry"
        append_record(rdir, dict(cell=r["cell"], inv=inv, iter=it, state="classified", **{"class": cls}, reasons=list(r.get("reasons") or []) + ["resolved_after_" + r["state"]], abort=r.get("abort"), row=None))
        print("resolved %s %s -> %s" % (inv, r["cell"], cls))
    return 0


def cmd_row(rdir, guest, n, rep, inv, flags):
    why = validate_row_args(guest, n, rep, flags)
    if why: print("REFUSED:", why, file=sys.stderr); return 64
    try: assert_owner()
    except LockLost as e: print("LOCK LOST: %s" % e, file=sys.stderr); return 5
    n = int(n)
    camp = json.load(open(os.path.join(rdir, "campaign.json")))
    camp["WORKER_ARGS"] = WORKER_ARGS
    session = os.environ.get("RDPSS_SESSION", "x"); cell = "%s-%d-%s" % (guest, n, rep)
    d, rj = disposition(load_records(rdir), camp, cell)
    if d == "done": print("ALREADY DONE", cell); return 0
    if d.startswith("stop"): print("NOT DISPATCHED %s: %s" % (cell, d)); return 3
    blocked = may_dispatch(rdir, inv)
    if blocked: print("NOT DISPATCHED %s: %s" % (cell, blocked)); return 5
    signal.signal(signal.SIGTERM, on_term); signal.signal(signal.SIGINT, on_term)
    r = Row(rdir, camp, guest, n, rep, inv, flags, session)
    exc = None
    try: r.execute()
    except BaseException as e: exc = e
    reasons, cls = r.finish(exc)
    crc = run_cleanup(rdir, inv)
    rec = dict(cell=cell, inv=inv, iter=0)
    if r.o["abort"] and r.o["abort"]["kind"] == "preflight_expired" and crc == 0:
        append_record(rdir, dict(rec, state="preflight_expired", reason=r.o["abort"]["msg"])); print("PREFLIGHT EXPIRED", r.o["abort"]["msg"]); return 4
    append_record(rdir, dict(rec, state="classified" if crc == 0 else "cleanup_failed", **{"class": cls}, reasons=reasons, abort=r.o["abort"], row=r.o))
    print("ROW %s class=%s reasons=%s abort=%s cleanup=%s" % (cell, cls, reasons, (r.o["abort"] or {}).get("kind"), "verified" if crc == 0 else "FAILED"))
    if crc: return 2
    return 0 if cls == "usable" else 1


def interrupted(rdir, inv):
    """A TERM reached the scheduler: stop what it launched (LIVE, never a caller's local), refuse cleanup while any recorded descendant that can dispatch or
    create is live or indeterminate, else clean up and say so."""
    left = stop_live(int(os.environ.get("RDPSS_TERM_WAIT_S", "240")))
    try: me = proc_id(os.getpid())
    except LockLost as e: me = None; left = left or ["<%s>" % e]
    bad = left + recorded_live(("kids", "clients"), skip=(me,) if me else ())
    if bad:
        print("LIVE DESCENDANT %s: no cleanup; the lock is kept" % ", ".join(str(b) for b in bad), file=sys.stderr); return 2
    crc = cleanup(rdir, inv)
    print("INTERRUPTED: cleanup %s" % ("verified" if crc == 0 else "FAILED"))
    return 143 if crc == 0 else 2


def cmd_rows(rdir, inv):
    camp = json.load(open(os.path.join(rdir, "campaign.json"))); camp["WORKER_ARGS"] = WORKER_ARGS
    here = os.path.dirname(os.path.abspath(__file__))
    signal.signal(signal.SIGTERM, on_term); signal.signal(signal.SIGINT, on_term)
    size = lambda: os.path.getsize(os.path.join(rdir, "attempts.jsonl")) if os.path.exists(os.path.join(rdir, "attempts.jsonl")) else 0
    seq = 0  # scheduler-local: an attempt id never repeats, however fast two attempts follow (a whole-second clock reuses a key; judge.py counts attempts by it)
    for g, n, rep in SCHEDULE:
        cell = "%s-%d-%s" % (g, n, rep)
        while True:
            d, _ = disposition(load_records(rdir), camp, cell)
            if d == "done": print("SKIP %s: done" % cell); break
            if d.startswith("stop"): print("STOP %s: %s" % (cell, d)); return 3
            if time.time() >= float(os.environ["RDPSS_START_CUTOFF_EPOCH"]): print("CUTOFF: %s not started" % cell); return 3
            blocked = may_dispatch(rdir, inv)
            if blocked: print("STOP %s: %s" % (cell, blocked)); return 3
            n0 = size()
            print("DISPATCH %s after %s" % (cell, d), flush=True)
            seq += 1; ninv = "%s-%d" % (inv, seq)
            try:
                assert_owner()
                p = gated_popen(["python3", "-I", os.path.join(here, "drive.py"), "row", g, str(n), rep, ninv], "dispatch", "kids")
                rc = p.wait(); LIVE.remove(p)
            except LockLost as e:
                print("LOCK LOST: %s" % e, file=sys.stderr); return 5
            except KeyboardInterrupt:                    # the shell forwarded TERM: LIVE holds the row from fork on, whatever the local handle was
                rc = interrupted(rdir, inv)
                print("INTERRUPTED in %s" % cell); return rc
            if rc == 4: print("PREFLIGHT EXPIRED in %s: no more rows are scheduled" % cell); return 3
            if size() == n0: print("NO PROGRESS %s: child rc=%s" % (cell, rc)); return 3
            if rc in (2, 5, 64): print("CHILD rc=%s in %s: stop" % (rc, cell)); return 3
    return 0


class DaemonDown(Exception): pass
class AbsentDrift(Exception): pass


def absent_probe():
    """Before any dispatch, ledger write or create: the daemon's not-found reply for a fresh name must still be the text `absent()` accepts, for both argvs."""
    n = "rdpss-absent-%d-%d" % (os.getpid(), int(time.time()))
    for argv in (INSPECT_OWNER(n), INSPECT_PLAIN(n)):
        rc, out, err = run(argv, 20)
        if absent(rc, err, n): continue
        if rc != 0 and (NOT_SENT_RE.search(err) or "Cannot connect" in err): raise DaemonDown("DOCKER NOT ANSWERING: %s: %s" % (" ".join(argv), err.strip()))
        raise AbsentDrift("ABSENCE TEXT DRIFT: %s replied rc=%s %s" % (" ".join(argv), rc, err.strip()))


FIXTURE = os.path.join(os.path.dirname(os.path.abspath(__file__)), "inspect-absent.json")


def absent_reply(site, name, fixture=None):
    """The captured daemon/CLI reply of `site` for `name`: (rc, stdout, stderr)."""
    fx = json.load(open(fixture or FIXTURE)); r = fx["sites"][site]
    return r["rc"], r["stdout"].replace(fx["name"], name), r["stderr"].replace(fx["name"], name)


def capture_absent(out):
    """Measure, read-only, what the daemon and the CLI say for a missing container, and write it (no host path) as the fixture. Creates nothing: the one
    `create` is aimed at a socket that does not exist."""
    import socket
    n = "rdpss-absent-%d-%d" % (os.getpid(), int(time.time())); T = tempfile.mkdtemp(prefix="rdpss-cap.", dir="/tmp"); cfg = tempfile.mkdtemp(prefix="rdpss-capcfg.")
    sites = {}
    def refuse(why): print("CAPTURE REFUSED: %s" % why, file=sys.stderr); return 2
    def call(site, argv, env=None):
        rc, o, e = run(argv, 30, env=env)
        sites[site] = dict(argv=argv, env_docker_keys=sorted(k for k in (env or {}) if k.startswith("DOCKER_")), rc=rc, stdout=o, stderr=e)
    def checks(sites, n):
        a = sites
        if not (a["owner"]["rc"] == 1 and absent(a["owner"]["rc"], a["owner"]["stderr"], n)): return "owner %s %s" % (a["owner"]["rc"], a["owner"]["stderr"])
        if not (a["plain"]["rc"] == 1 and absent(a["plain"]["rc"], a["plain"]["stderr"], n)): return "plain %s %s" % (a["plain"]["rc"], a["plain"]["stderr"])
        for k in ("owner_nosock", "create_nosock"):
            if not (a[k]["rc"] != 0 and NOT_SENT_RE.search(a[k]["stderr"])): return "%s %s %s" % (k, a[k]["rc"], a[k]["stderr"])
        if not (a["owner_nolistener"]["rc"] != 0 and re.match(r"^Cannot connect to the Docker daemon at unix://", a["owner_nolistener"]["stderr"])):
            return "owner_nolistener %s %s" % (a["owner_nolistener"]["rc"], a["owner_nolistener"]["stderr"])
        return None
    ls = None
    try:
        call("owner", INSPECT_OWNER(n)); call("plain", INSPECT_PLAIN(n))
        FE = {k: v for k, v in os.environ.items() if not k.startswith("DOCKER_")}; FE["DOCKER_CONFIG"] = cfg
        dead = "unix://" + T + "/absent.sock"
        call("owner_nosock", ["docker", "-H", dead] + INSPECT_OWNER(n)[1:], FE)
        o = sites["owner_nosock"]
        if not (o["rc"] != 0 and NOT_SENT_RE.search(o["stderr"])): return refuse("owner_nosock %s %s (the target check: no create was attempted)" % (o["rc"], o["stderr"]))
        call("create_nosock", ["docker", "-H", dead, "create", "--pull", "never", "--label", "cleat.task=resident-daemon-pss", "--label", "cleat.run=capture-%d" % os.getpid(), "--name", n, "rdpss-no-such-image:absent"], FE)
        sk = socket.socket(socket.AF_UNIX); sk.bind(T + "/nolisten.sock")  # bound, never listen()ed
        try: call("owner_nolistener", ["docker", "-H", "unix://" + T + "/nolisten.sock"] + INSPECT_OWNER(n)[1:], FE)
        finally: sk.close()
        bad = checks(sites, n)
        if bad: return refuse(bad)
        rc, o2, e2 = run(INSPECT_PLAIN(n), 20)
        if not absent(rc, e2, n):
            ls = run(["docker", "ps", "-a", "--filter", "label=cleat.task=resident-daemon-pss", "--format", "{{.Names}}"], 20)[1]
            return refuse("final inspect not absent: %s %s; labelled listing: %s" % (rc, e2, ls.split()))
        ver = run(["docker", "version", "--format", "{{.Client.Version}} / {{.Server.Version}}"], 20)[1].strip()
        fx = dict(utc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), docker_version=ver, name=n, sites=sites)
        txt = json.dumps(fx, indent=1).replace(T, "/tmp/rdpss-capture")  # no host path in a committed file
        fx = json.loads(txt)
        bad = checks(fx["sites"], n)
        if bad: return refuse("after normalisation: " + bad)
        rest = txt.replace("/tmp/rdpss-capture", "")
        for p in {T, tempfile.gettempdir(), os.path.realpath(tempfile.gettempdir()), os.path.expanduser("~"), os.path.realpath(T)} - {"/tmp", "/", ""}:
            if p in rest: return refuse("host path %s" % p)
        with open(out, "w") as f: f.write(txt + "\n")
        print("captured %s: %s" % (out, ", ".join("%s rc=%s" % (k, v["rc"]) for k, v in sites.items())))
        return 0
    finally:
        subprocess.run(["rm", "-rf", T, cfg])


def main(argv):
    cmd = argv[1]
    if cmd in ("row", "rows"):
        try: assert_owner(); absent_probe()
        except (DaemonDown, AbsentDrift) as e: print(e, file=sys.stderr); return 2
    if cmd == "cleanup":
        return cleanup(argv[2], argv[3] if len(argv) > 3 else None, argv[4:] or None)
    if cmd == "campaign":
        campaign(*argv[2:9]); return 0
    if cmd == "resolve":
        return resolve(argv[2])
    if cmd == "row":
        return cmd_row(os.environ["RDPSS_DIR"], argv[2], argv[3], argv[4], argv[5], argv[6:])
    if cmd == "rows":
        return cmd_rows(os.environ["RDPSS_DIR"], argv[2])
    if cmd == "ledger-add":
        ledger_add(argv[2], argv[3], argv[4]); return 0
    if cmd == "settles":
        return 0 if settles(int(argv[2]), open(argv[3], errors="replace").read()) else 1
    if cmd == "lock-verdict":
        rc, msg = lock_verdict(argv[2]); print(msg); return rc
    if cmd == "capture-absent":
        return capture_absent(argv[2])
    if cmd == "absent-reply":
        rc, o, e = absent_reply(argv[2], argv[3]); sys.stdout.write(o); sys.stderr.write(e); return rc
    print("usage: drive.py row|rows|cleanup|campaign|resolve|ledger-add|settles|lock-verdict|capture-absent|absent-reply", file=sys.stderr); return 64


if __name__ == "__main__":
    try: sys.exit(main(sys.argv))
    except LockLost as e: print("LOCK LOST: %s" % e, file=sys.stderr); sys.exit(5)
