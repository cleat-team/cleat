#!/usr/bin/env python3
# cleat#4426: drives one row (a real cleat-worker daemon + its database in two containers) and the ledger cleanup. See run.sh and the README.
import json, os, re, subprocess, sys, time
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from judge import usable, classify, disposition, load_records, mem_ok, stored_input_ok

L_MIB = 2304
SOFT_FRACTION = 0.80
SOFT_MIB = -(-int(L_MIB * SOFT_FRACTION * 1000) // 1000)  # ceil(0.80 * L) = 1844
PG_MIB = 512
ROW_LIMIT_MIB = L_MIB + PG_MIB
PREFLIGHT_MEM_MIB = ROW_LIMIT_MIB + SOFT_MIB


def run(argv, timeout=30, stdin=None):
    p = subprocess.run(argv, input=stdin, capture_output=True, text=True, timeout=timeout)
    return p.returncode, p.stdout, p.stderr


# ---------------------------------------------------------------- ledger cleanup
def cleanup(rdir, only_inv=None, entries=None):
    """Remove what ledgers recorded; drop an entry only when docker says 'No such' (containers) or the path is gone. 0 when nothing selected remains."""
    ldir = os.path.join(rdir, "ledger")
    failed = False
    for name in sorted(os.listdir(ldir)) if os.path.isdir(ldir) else []:
        if only_inv and name != only_inv:
            continue
        path = os.path.join(ldir, name)
        keep = []
        for line in open(path).read().splitlines():
            if not line.strip():
                continue
            if entries and line not in entries:
                keep.append(line); continue
            kind, _, rest = line.partition(" ")
            if kind == "container":
                cname, _, inv = rest.partition(" ")
                rc, out, err = run(["docker", "inspect", "-f", '{{index .Config.Labels "cleat.run"}}', cname], 20)
                if rc != 0 and "no such" in (out + err).lower():
                    continue
                if rc != 0 or out.strip() != inv:
                    print("cleanup: cannot confirm ownership of %s (%s)" % (cname, (out + err).strip()), file=sys.stderr); keep.append(line); failed = True; continue
                run(["docker", "rm", "-f", "-v", cname], 60)
                rc, out, err = run(["docker", "inspect", cname], 20)
                if rc != 0 and "no such" in (out + err).lower():
                    continue
                print("cleanup: %s still present" % cname, file=sys.stderr); keep.append(line); failed = True
            elif kind == "dir":
                if re.search(r"/(src|bin\.tmp|fx|probe)\.[0-9]+-[0-9]+(\.a[0-9])?$", rest) and os.path.dirname(rest) == rdir.rstrip("/"):
                    subprocess.run(["rm", "-rf", rest])
                if os.path.exists(rest):
                    print("cleanup: %s still present" % rest, file=sys.stderr); keep.append(line); failed = True
            else:
                keep.append(line); failed = True
        if keep:
            open(path, "w").write("\n".join(keep) + "\n")
        else:
            os.remove(path)
    return 1 if failed else 0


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


def docker_time(s):
    if s.startswith("0001-01-01"): return None
    m = re.match(r"(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)", s)
    import calendar
    return calendar.timegm(tuple(int(x) for x in m.groups()) + (0, 0, 0)) if m else None


def alone_classify(ps_ids, inspects, stats, now_s, own_ids):
    """Pure. ps_ids: full IDs running; inspects: id -> (started_at, image); stats: id -> cpu%. Own containers (full IDs) are excluded; other sessions' long-lived
    DB containers (>24h) are allowed; a transient DB (<24h), an unclassifiable image or summed CPU >= 100% blocks. Recorded as counts, age buckets, repositories."""
    nb = [i for i in ps_ids if i not in own_ids]
    excl = len([i for i in ps_ids if i in own_ids])
    blocked, reasons, buckets, repos, dbs = False, [], {}, {}, 0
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


# ---------------------------------------------------------------- the row
class Abort(Exception):
    def __init__(self, kind, cls, msg=""):
        super().__init__("%s: %s" % (kind, msg)); self.kind, self.cls = kind, cls


def append_record(rdir, rec):
    line = (json.dumps(rec, separators=(",", ":")) + "\n").encode()
    fd = os.open(os.path.join(rdir, "attempts.jsonl"), os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o644)
    try: os.write(fd, line); os.fsync(fd)
    finally: os.close(fd)


def ledger_add(rdir, inv, line):
    with open(os.path.join(rdir, "ledger", inv), "a") as f: f.write(line + "\n"); f.flush(); os.fsync(f.fileno())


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
        self.w_id = self.pg_id = None; self.worker_exited = False; self.healthy_seen = False; self.stream = None

    # ---- docker plumbing; the only raw `docker exec` is here
    def phase(self, name):
        self.o["phases"].append(name); self.o["phases_done"] = len(self.o["phases"])

    def docker(self, argv, timeout=30, stdin=None):
        rc, out, err = run(["docker"] + argv, timeout, stdin)
        return rc, out, err

    def wexec(self, evidence, args, timeout=30, stdin=None):
        if self.worker_exited:
            self.o["evidence_unavailable"].append(evidence); return None
        argv = ["exec"] + (["-i"] if stdin is not None else []) + [self.w_name] + args
        try:
            rc, out, err = self.docker(argv, timeout, stdin)
            if rc == 0: return out
            exc = Abort("exec_failed", "retry", "%s rc=%s %s" % (evidence, rc, err.strip()[:200]))
        except subprocess.TimeoutExpired:
            exc = Abort("exec_timeout", "retry", evidence)
        st = self.worker_state()
        if st and (not st["Running"] or st["RestartCount"] > 0 or st["StartedAt"] != self.o.get("started_at_create")):
            self.worker_exited = True
            self.o["evidence_unavailable"].append(evidence)
            kind = "worker_exited"
            self.set_abort(kind, "retry", "w not running (exit %s oom %s)" % (st.get("ExitCode"), st.get("OOMKilled")))
            self.o["worker_logs_tail"] = self.docker(["logs", "--tail", "30", self.w_name], 20)[1:][0][-1500:] if True else ""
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
        a = out.strip().split("|")
        return dict(Running=a[0] == "true", ExitCode=int(a[1]), OOMKilled=a[2] == "true", RestartCount=int(a[3]), StartedAt=a[4])

    def own_ids(self): return {self.w_id, self.pg_id} - {None}

    # ---- run-alone
    def alone_sample(self):
        own = self.own_ids()
        rc, out, _ = self.docker(["system", "info", "--format", "{{.SystemTime}}"], 20); now = docker_time(out.strip()) or int(time.time())
        rc, out, _ = self.docker(["ps", "--no-trunc", "-q"], 20); ids = out.split()
        ins = {}
        for i in ids:
            if i in own: continue
            rc, o2, _ = self.docker(["inspect", "-f", "{{.State.StartedAt}}\t{{.Config.Image}}", i], 15)
            if rc == 0 and "\t" in o2: s, im = o2.strip().split("\t", 1); ins[i] = (s, im)
        rc, out, _ = self.docker(["stats", "--no-stream", "--no-trunc", "--format", "{{.ID}}\t{{.CPUPerc}}"], 60)
        st = {}
        for l in out.splitlines():
            if "\t" in l:
                i, p = l.split("\t", 1)
                try: st[i] = float(p.strip().rstrip("%"))
                except ValueError: pass
        return alone_classify(ids, ins, st, now, own)

    def create(self, kind, name, argv):
        ledger_add(self.rdir, self.inv, "container %s %s" % (name, self.inv))                       # BEFORE the create
        rc, out, err = self.docker(["create", "--name", name, "--platform", "linux/arm64", "--label", "cleat.task=resident-daemon-pss", "--label", "cleat.session=" + self.session,
                                    "--label", "cleat.run=" + self.inv, "--cgroupns=private"] + argv, 60)
        if rc != 0: raise Abort("setup_failed", "retry", "create %s: %s" % (kind, err.strip()[:200]))
        cid = out.strip()
        rc, out, err = self.docker(["start", name], 60)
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
            time.sleep(step)

    # ---- phases
    def preflight(self, wait_s, cutoff_s):
        end = time.monotonic() + min(wait_s, cutoff_s); waited = 0
        while True:
            if time.monotonic() > end: raise Abort("preflight_expired", "none", "no usable window")
            if os.path.exists(os.environ.get("RDPSS_DISK_LOW_FLAG", "/nonexistent")): raise Abort("preflight_expired", "none", "disk_low")
            a = self.alone_sample()
            if a["blocked"] or not a["complete"]:
                self.o["alone_waited_s"] = self.o.get("alone_waited_s", 0) + 30; self.o.setdefault("alone_wait_reasons", []).append(a["reasons"]); time.sleep(30); continue
            return a

    def execute(self):
        o, c = self.o, self.c
        o["frozen"] = os.environ.get("RDPSS_FROZEN", "")
        append_record(self.rdir, dict(state="started", cell="%s-%d-%s" % (self.guest, self.n, self.rep), inv=self.inv, iter=0, utc=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())))
        o["alone_pre"] = None
        cutoff = float(os.environ["RDPSS_START_CUTOFF_EPOCH"]) - time.time()
        # preflight with pg created (its meminfo is the VM's): wait until MemAvailable clears the gate
        while True:
            self.o["alone_pre"] = self.preflight(int(os.environ.get("RDPSS_WAIT_S", "600")), cutoff)
            self.pg_id = self.create("pg", self.pg_name, ["--network", "none", "--memory=%dm" % PG_MIB, "--memory-swap=%dm" % PG_MIB, "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "-e", "POSTGRES_DB=cleat", self.c["pg_image_id"],
                                                          "postgres", "-c", "listen_addresses=127.0.0.1", "-c", "max_connections=200"])
            if not self.poll(lambda: self.docker(["exec", self.pg_name, "pg_isready", "-h", "127.0.0.1"], 10)[0] == 0, 60, 1): raise Abort("pg_not_ready", "retry")
            mi = meminfo(self.pexec(["cat", "/proc/meminfo"]))
            if mem_ok(mi, c["PREFLIGHT_MEM_MIB"]): break
            o.setdefault("blocked_mem", []).append(mi.get("MemAvailable_kb"))
            run_cleanup(self.rdir, self.inv); self.pg_id = None
            if time.monotonic() - self.t0 > min(int(os.environ.get("RDPSS_WAIT_S", "600")), cutoff): raise Abort("preflight_expired", "none", "mem gate")
            time.sleep(30)
        self.deadline = time.monotonic() + int(os.environ.get("RDPSS_ROW_S", "480"))
        # 1. create_w
        self.w_id = self.create("w", self.w_name, ["--network", "container:" + self.pg_id, "--memory=%dm" % L_MIB, "--memory-swap=%dm" % L_MIB, "-v", self.rdir + "/bin:/b:ro", "--entrypoint", WORKER_ARGS[0], self.c["go_image_id"]] + WORKER_ARGS[1:])
        st = self.worker_state(); o["started_at_create"] = st and st["StartedAt"]
        for k, v in (("cgroupns_w", "w"), ("cgroupns_pg", "pg")):
            o[k] = self.docker(["inspect", "-f", "{{.HostConfig.CgroupnsMode}}", self.w_name if v == "w" else self.pg_name], 15)[1].strip()
        # the worker may still be booting: poll /healthz
        def healthy():
            try: return self.worker_exited or self.wexec("health", ["curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "http://127.0.0.1:8080/healthz"], 10) == "200"
            except Abort: return False                       # w still Running and not answering yet: booting
        if not self.poll(healthy, 90, 0.5) and not self.worker_exited:
            raise Abort("health_timeout", "retry")
        if self.worker_exited: return
        self.healthy_seen = True
        cmd = self.wexec("cmdline", ["cat", "/proc/1/cmdline"]) or ""
        o["cmdline"] = cmd.split("\0")[:-1] if cmd.endswith("\0") else cmd.split("\0")
        o["worker_sha256_row"] = (self.wexec("exe_sha", ["sha256sum", "/proc/1/exe"]) or " ").split()[0]
        o["uname_m"] = (self.wexec("uname", ["uname", "-m"]) or "").strip()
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
        self.phase("marker")   # no event stream in this harness (a Deviation): the post check above is the only neighbour re-check
        # 11. final
        if not self.worker_exited:
            ev = self.wexec("memevents_w_final", ["cat", "/sys/fs/cgroup/memory.events"])
            if ev is not None: o["cg_w_final"] = memevents(ev)
        o["cg_pg_final"] = memevents(self.pexec(["cat", "/sys/fs/cgroup/memory.events"]))
        st = self.worker_state()
        if st: o.update(final_running=st["Running"], final_restart_count=st["RestartCount"], final_started_at=st["StartedAt"], oom_killed_w=st["OOMKilled"])
        rc, out, _ = self.docker(["inspect", "-f", "{{.State.OOMKilled}}", self.pg_name], 15); o["oom_killed_pg"] = out.strip() == "true"
        self.phase("final")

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
            kind = exc.kind if isinstance(exc, Abort) else "harness_exception"
            self.set_abort(kind, exc.cls if isinstance(exc, Abort) else "stop", str(exc))
        o["utc"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
        o.update({k: self.c[k] for k in ("built_sha", "worker_sha256", "wasm_sha256", "wasm_unpatched_sha256", "go_image_id", "go_image_repodigest", "pg_image_id", "L_MIB", "SOFT_MIB", "ROW_LIMIT_MIB", "toolchain")})
        o["WORKER_ARGS_hash"] = None
        reasons = usable(o, self.c) if (o["abort"] is None or True) else []
        cls = classify(o, reasons)
        o["worker_logs_tail"] = o.get("worker_logs_tail") or (self.docker(["logs", "--tail", "15", self.w_name], 20)[1][-800:] if (cls != "usable" and self.w_id) else None)
        return reasons, cls


def run_cleanup(rdir, inv):
    return cleanup(rdir, inv)


def cmd_row(rdir, guest, n, rep, inv, flags):
    n = int(n)
    camp = json.load(open(os.path.join(rdir, "campaign.json")))
    camp["WORKER_ARGS"] = WORKER_ARGS
    session = os.environ.get("RDPSS_SESSION", "x"); cell = "%s-%d-%s" % (guest, n, rep)
    d, rj = disposition(load_records(rdir), camp, cell)
    if d == "done": print("ALREADY DONE", cell); return 0
    if d.startswith("stop"): print("NOT DISPATCHED %s: %s" % (cell, d)); return 3
    r = Row(rdir, camp, guest, int(n), rep, inv, flags, session)
    exc = None
    try: r.execute()
    except BaseException as e: exc = e
    reasons, cls = r.finish(exc if not isinstance(exc, KeyboardInterrupt) else exc)
    r.stop_ok = True
    crc = run_cleanup(rdir, inv)
    rec = dict(cell=cell, inv=inv, iter=0)
    if r.o["abort"] and r.o["abort"]["kind"] == "preflight_expired":
        append_record(rdir, dict(rec, state="preflight_expired", reason=r.o["abort"]["msg"])); print("PREFLIGHT EXPIRED", r.o["abort"]["msg"]); return 4
    append_record(rdir, dict(rec, state="classified" if crc == 0 else "cleanup_failed", **{"class": cls}, reasons=reasons, abort=r.o["abort"], row=r.o))
    print("ROW %s class=%s reasons=%s abort=%s cleanup=%s" % (cell, cls, reasons, (r.o["abort"] or {}).get("kind"), "verified" if crc == 0 else "FAILED"))
    if crc: return 2
    return 0 if cls == "usable" else 1


SCHEDULE = [("live16", 16, "c"), ("idle", 4, "a"), ("idle", 16, "c"), ("live16", 4, "a"), ("idle", 4, "b"), ("idle", 16, "d"), ("live16", 4, "b"), ("live16", 16, "d")]


def cmd_rows(rdir, inv):
    camp = json.load(open(os.path.join(rdir, "campaign.json"))); camp["WORKER_ARGS"] = WORKER_ARGS
    here = os.path.dirname(os.path.abspath(__file__))
    for g, n, rep in SCHEDULE:
        cell = "%s-%d-%s" % (g, n, rep)
        while True:
            d, _ = disposition(load_records(rdir), camp, cell)
            if d == "done": print("SKIP %s: done" % cell); break
            if d.startswith("stop"): print("STOP %s: %s" % (cell, d)); return 3
            if time.time() >= float(os.environ["RDPSS_START_CUTOFF_EPOCH"]): print("CUTOFF: %s not started" % cell); return 3
            n0 = os.path.getsize(os.path.join(rdir, "attempts.jsonl")) if os.path.exists(os.path.join(rdir, "attempts.jsonl")) else 0
            print("DISPATCH %s after %s" % (cell, d), flush=True)
            ninv = "%s-%d" % (inv, int(time.time()))
            rc = subprocess.run(["python3", "-I", os.path.join(here, "drive.py"), "row", g, str(n), rep, ninv]).returncode
            n1 = os.path.getsize(os.path.join(rdir, "attempts.jsonl")) if os.path.exists(os.path.join(rdir, "attempts.jsonl")) else 0
            if n1 == n0: print("NO PROGRESS %s: child rc=%s" % (cell, rc)); return 3
            if rc == 2: print("CLEANUP FAILED in %s: stop" % cell); return 3
    return 0


if __name__ == "__main__":
    cmd = sys.argv[1]
    if cmd == "cleanup":
        sys.exit(cleanup(sys.argv[2], sys.argv[3] if len(sys.argv) > 3 else None, sys.argv[4:] or None))
    if cmd == "campaign":
        campaign(*sys.argv[2:9]); sys.exit(0)
    if cmd == "row":
        sys.exit(cmd_row(os.environ["RDPSS_DIR"], sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5], sys.argv[6:]))
    if cmd == "rows":
        sys.exit(cmd_rows(os.environ["RDPSS_DIR"], sys.argv[2]))
