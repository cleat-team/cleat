#!/usr/bin/env python3
"""Run a PostgreSQL 17 wake or residency cell using a stock worker and a WASM guest."""
import argparse
from contextlib import contextmanager
import base64
import hashlib
import importlib.util
from concurrent.futures import ThreadPoolExecutor
import json
import os
import random
from pathlib import Path
import re
from selectors import DefaultSelector, EVENT_READ
import shlex
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import uuid

HERE = Path(__file__).resolve().parent
SPEC = importlib.util.spec_from_file_location("step_throughput", HERE.parent / "step-throughput/run.py")
common = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(common)
Fail, Refuse = common.Fail, common.Refuse
LOSS_SPEC = importlib.util.spec_from_file_location("loss", HERE / "loss.py")
loss = importlib.util.module_from_spec(LOSS_SPEC)
LOSS_SPEC.loader.exec_module(loss)
CHARGE = 24 * 1024**2
TERMINAL = {"done", "failed", "terminated", "cancelled"}
WAKE = {
    f"{name}-{load}": (trigger, arm, wait, n, load)
    for load in ("idle", "busy")
    for name, trigger, arm, wait, n in (
        ("S-held", "signal", "held", 8000, 100),
        ("S-park", "signal", "parked", 12000, 100),
        ("T-held", "timer", "held", 1000, 100),
        ("T-park", "timer", "parked", 10500, 40),
        ("ST", "start", None, 0, 100),
    )
}
WAKE.update({
    "smoke": ("signal", "parked", 12000, 5, "idle"),
    "D-res-0": ("signal", "parked", 8000, 20, "idle"),
    "D-notify-off-signal": ("signal", "held", 8000, 20, "idle"),
    "D-notify-off-start": ("start", None, 0, 6, "idle"),
    "D-timer-late": ("timer", "parked", 10500, 10, "idle"),
})
CAPACITY = {
    "C-16": (16, None),
    "C-64": (64, None),
    "C-128": (128, None),
    "C-default-limit": (None, None),
    "C-count-32": (48, 32),
    "C-memory-512": (37, None),
    "C-signal-hold": (64, None),
}
# Arrival cells (cleat#4425): Poisson arrivals of one held wait each, offered to
# the residency set at a chosen load rho = lambda * hold / C. Fields: rho,
# budget MiB (None = the 20% default), hold ms, window floor s, warmup s,
# measured window s, probe hold ms.
ARRIVAL = {
    "A-512-75": (0.75, 512, 8000, None, 16, 300, 9000),
    "A-512-110": (1.1, 512, 8000, None, 16, 300, 9000),
    "A-default-90": (0.9, None, 32000, 40, 64, 240, 38000),
    "A-default-110": (1.1, None, 32000, 40, 64, 240, 38000),
}
PROBE_K = 10


def checked(cmd, **kwargs):
    result = common.sh(cmd, **kwargs)
    if result.returncode:
        raise Fail(common.scrub(result.stderr[-1000:]))
    return result.stdout.strip()


def until(read, seconds, reason, interval=0.04):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        value = read()
        if value is not None:
            return value
        time.sleep(interval)
    raise Refuse(reason)


def eventually(target):
    time.sleep(max(0, target - time.monotonic()))


def guard_host():
    free = shutil.disk_usage(HERE).free
    load = os.getloadavg()[0]
    if free < 55 * 1024**3 or load > 2 * (os.cpu_count() or 1):
        raise Refuse(f"host-gate free_bytes={free} load1={load}")
    return load


def epoch(column):
    return f"(extract(epoch FROM {column}) * 1000)::bigint"


def check_arm(reads, arm):
    if len(reads) != 3 or any(value[0] != arm for value in reads):
        raise Refuse(f"arm-flip expected={arm} reads={reads}")
    if len({tuple(value[:3]) for value in reads}) != 1:
        raise Refuse(f"arm-flip assignment changed reads={reads}")


def signal_reply(code):
    if code == 409:
        raise Refuse("run-terminal")
    if not 200 <= code < 300:
        raise Fail(f"signal HTTP {code}")


def result_stamp(result):
    if not isinstance(result, dict) or not isinstance(result.get("wake_ms"), int):
        raise Refuse("final-cycle-result")
    if result.get("replayed"):
        raise Refuse("current-cycle-replay")
    return result["wake_ms"]


def validate_cycle(record, observed, i, final):
    if not isinstance(record, dict) or record.get("i") != i:
        raise Refuse("final-cycle-result cycle sequence")
    wake = result_stamp(record) if final else record.get("wake_ms")
    if record.get("park_ms") != observed["park_ms"] or not isinstance(wake, int) or wake <= observed["park_ms"]:
        raise Refuse("marker-pair")
    if not final and wake != observed["live_wake_ms"]:
        raise Refuse("marker-pair live stamp differs from result")
    return wake


def bracket(wake, sent, returned, ceiling):
    # Whole-millisecond engine stamp, bounded by readings on the same host.
    if not sent <= returned or not 0 < wake - sent <= ceiling:
        raise Refuse(f"wake-bracket wake={wake} send={sent} return={returned}")
    return {"ms": wake - sent, "lower_ms": wake - returned,
            "bracket_ms": returned - sent}


class HistoryReader:
    """Reuse a local psql connection while polling live history and leases."""

    def __init__(self, worker):
        self.worker = worker

    def __enter__(self):
        self.proc = subprocess.Popen(
            ["docker", "exec", "-i", self.worker.c.name, "psql", "-X", "-qAt",
             "-U", "postgres", "-d", self.worker.db, "-F", "|", "-v", "ON_ERROR_STOP=1"],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        )
        return self

    def __exit__(self, *_):
        self.proc.stdin.close()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.wait(timeout=5)
        finally:
            self.proc.stdout.close()

    def query(self, sql):
        boundary = uuid.uuid4().hex.encode()
        self.proc.stdin.write(sql.encode() + b";\n\\echo " + boundary + b"\n")
        self.proc.stdin.flush()
        result = bytearray()
        deadline = time.monotonic() + 10
        with DefaultSelector() as ready:
            ready.register(self.proc.stdout, EVENT_READ)
            while ready.select(max(0, deadline - time.monotonic())):
                chunk = os.read(self.proc.stdout.fileno(), 4096)
                if not chunk:
                    raise Fail("history query: psql closed its output")
                result.extend(chunk)
                if result.endswith(boundary + b"\n"):
                    return result[:-len(boundary) - 1].decode().strip()
                if time.monotonic() >= deadline:
                    break
        raise Refuse("history-query timeout")


class Bench:
    def __init__(self, worker, history=None):
        self.worker = worker
        self.history = history

    def request(self, method, path, body=None):
        return common.http(method, self.worker.api + path, self.worker.key, body, timeout=15)

    def sql(self, query):
        if self.history:
            return self.history.query(query)
        return self.worker.c.sql(query, db=self.worker.db, timeout=10)

    def start(self, entry, args):
        sent = time.time_ns() / 1e6
        for _ in range(60):
            code, reply = self.request("POST", "/api/workflows/wakebench/start",
                                       {"entry_point": entry, "input": args})
            if code != 429:  # the API rate-limits bursts: back off and ask again
                break
            time.sleep(0.5)
        returned = time.time_ns() / 1e6
        if code not in (200, 201) or not isinstance(reply, dict) or not reply.get("id"):
            raise Fail(f"start {entry} HTTP {code}: {str(reply)[:200]}")
        return str(uuid.UUID(reply["id"])), sent, returned

    def state(self, rid):
        code, value = self.request("GET", f"/api/workflows/{rid}")
        if code != 200 or not isinstance(value, dict):
            raise Fail(f"get workflow HTTP {code}")
        return value

    def done(self, rid, timeout=60):
        def read():
            value = self.state(rid)
            if value.get("status") == "done":
                return value
            if value.get("status") in TERMINAL:
                raise Refuse(f"run-terminal state={value.get('status')}")
            return None
        value = until(read, timeout, "final-cycle-result timeout")
        try:
            return json.loads(value["result"])
        except (TypeError, KeyError, ValueError) as exc:
            raise Refuse("final-cycle-result decode") from exc

    def marker(self, rid, label, timeout):
        def read():
            result = self.sql(f"SELECT {epoch('created_at')} FROM event_history "
                              f"WHERE workflow_id='{rid}' AND payload->>'side_effect_result'='{label}'")
            return int(result) if result else None
        return until(read, timeout, f"marker-pair missing={label}")

    def lease(self, rid):
        raw = self.sql(f"SELECT status, coalesce(assigned_to,''), generation, "
                       f"{epoch('next_wake_at')} FROM workflow_leases WHERE id='{rid}'")
        if not raw:
            return ("missing", "", -1, None)
        status, owner, generation, due = raw.split("|")
        due = int(due) if due else None
        arm = status
        if status == "running" and owner:
            arm = "held"
        if status == "ready" and not owner and due and due > time.time_ns() / 1e6:
            arm = "parked"
        return arm, owner, int(generation), due

    def residency(self):
        metrics = common.metrics_text(self.worker.api)
        runs = common.metric_sum(metrics, "cleat_resident_runs")[1]
        charge = common.metric_sum(metrics, "cleat_resident_memory_charged_bytes")[1]
        if runs is None or charge is None:
            raise Refuse("residency-metrics")
        refusals = {}
        for line in metrics.splitlines():
            if line.startswith("cleat_resident_refusals_total{"):
                reason = re.search(r'reason="([^"]+)"', line)[1]
                refusals[reason] = refusals.get(reason, 0) + int(float(line.split()[-1]))
        rechecks = common.metric_sum(metrics, "cleat_resident_rechecks_total")[1]
        parks = evictions = 0
        for line in metrics.splitlines():
            if line.startswith("cleat_resident_parks_total{"):
                parks += int(float(line.split()[-1]))
            elif line.startswith("cleat_resident_evictions_total"):
                evictions += int(float(line.split()[-1]))
        budget = common.metric_sum(metrics, "cleat_resident_memory_budget_bytes")[1]
        return {"held": int(runs), "charged_bytes": int(charge), "refusals": refusals,
                "rechecks": int(rechecks) if rechecks is not None else None,
                "parks": parks, "evictions": evictions,
                "budget_bytes": int(budget) if budget is not None else None}


def run_starts(b, cell, n, samples):
    for i in range(1, n + 1):
        guard_host()
        if cell == "D-notify-off-start":
            # Each successful claim resets the idle ladder. Re-enter the 30 s
            # interval, then let the remaining interval vary across starts.
            time.sleep(18 + (i % 3) * 2)
        rid, sent, returned = b.start("StartOnce", {})
        wake = result_stamp(b.done(rid))
        samples.append(dict(i=i, wake_ms=wake, sent_ms=sent, returned_ms=returned,
                            **bracket(wake, sent, returned, 40000)))


def run_cycles(b, cell, trigger, arm, wait, n, row):
    rid, _, _ = b.start("WakeLoop", {"mode": trigger, "cycles": n, "wait_ms": wait})
    observations = row["observations"] = []
    samples = row["samples"]
    for i in range(1, n + 1):
        guard_host()
        final = i == n
        park = b.marker(rid, f"p:{i}", 45)
        item = {"i": i, "park_ms": park}
        observations.append(item)
        # The marker precedes suspension. Wait for the arm to become visible
        # before starting the settle window, with a bound well inside the wait.
        first = await_arm(b, rid, arm, min(2.0, wait / 4000), item)
        opening = time.monotonic()
        lead = 0.8 if trigger == "signal" else min(0.8, wait / 1000 * 0.6)
        eventually(opening + lead / 2)
        second = b.lease(rid)
        eventually(opening + lead)
        third = b.lease(rid)
        reads = [first, second, third]
        item["leases"] = reads
        check_arm(reads, arm)
        if trigger == "signal":
            sent = time.time_ns() / 1e6
            code, _ = b.request("POST", f"/api/workflows/{rid}/signal",
                                {"signal_name": "wake", "payload": ""})
            returned = time.time_ns() / 1e6
            item.update(sent_ms=sent, returned_ms=returned, signal_status=code)
            signal_reply(code)
        else:
            due = park + wait
            settled = time.time_ns() / 1e6
            item["timer_settled_ms"] = settled
            if settled >= due:
                raise Refuse(f"timer-settle cycle={i} lease read ended after due")
            if cell == "D-timer-late":
                b.sql(f"UPDATE workflow_leases SET next_wake_at=next_wake_at+interval '2 seconds' WHERE id='{rid}'")
                due += 2000
            # The stamp is recorded by the worker. Sampling for it throughout
            # a multi-second sleep only adds load to the measured host.
            time.sleep(max(0, (due - time.time_ns() / 1e6 - 50) / 1000))
        if not final:
            item["live_wake_ms"] = b.marker(rid, f"w:{i}", wait / 1000 + 35)
            # The next wait can already have parked by the time we read.
            # Generation survives that suspension and proves a new claim.
            after = b.lease(rid)
            item["post_lease"] = after
            if arm == "held" and after[:3] != third[:3] or arm == "parked" and after[2] <= third[2]:
                raise Refuse(f"post-wake-arm cycle={i} lease={after}")
    result = b.done(rid, wait / 1000 + 40)
    results = result.get("cycles") if isinstance(result, dict) else None
    row["guest_result"] = result
    if not isinstance(results, list) or len(results) != n:
        raise Refuse("final-cycle-result cycle count")
    for i, (record, item) in enumerate(zip(results, observations), 1):
        wake = validate_cycle(record, item, i, i == n)
        if trigger == "timer":
            due = item["park_ms"] + wait
            if record.get("due_ms") != due:
                raise Refuse("timer-due guest arithmetic")
            if arm == "parked" and abs(item["leases"][-1][3] - due) > 1:
                raise Refuse(f"timer-due lease={item['leases'][-1][3]} guest={due}")
            if record.get("after_sleep_ms", 0) < due or wake < due:
                raise Refuse("timer-due premature wake")
            reading = {"ms": wake - due}
        else:
            reading = bracket(wake, item["sent_ms"], item["returned_ms"], wait)
        samples.append(dict(i=i, wake_ms=wake, **reading))


def await_arm(b, rid, arm, timeout, item):
    if arm != "parked":
        return b.lease(rid)

    def read():
        lease = b.lease(rid)
        item["opening_lease"] = lease
        return lease if lease[0] == arm else None

    return until(read, timeout, "arm-flip parked lease never settled")


class BusyPool:
    def __init__(self, bench, row):
        self.b, self.row = bench, row
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self.refill)
        self.started = []
        self.error = None

    def __enter__(self):
        iters = 100_000_000
        timings = []
        for _ in range(2):
            rid, sent, _ = self.b.start("Busy", {"iters": iters})
            self.b.done(rid, 35)
            timings.append(time.time_ns() / 1e6 - sent)
        self.iters = max(iters, round(iters * 2200 / timings[-1]))
        rid, sent, _ = self.b.start("Busy", {"iters": self.iters})
        self.b.done(rid, 35)
        solo_ms = time.time_ns() / 1e6 - sent
        self.row["busy"] = {"iterations": self.iters, "calibration_ms": timings,
                            "solo_ms": solo_ms, "slots_target": 9}
        if not 1000 <= solo_ms <= 5000:
            raise Refuse(f"busy-calibration solo_ms={solo_ms}")
        self.ids = [self.launch() for _ in range(9)]
        self.thread.start()
        return self

    def launch(self):
        rid, sent, _ = self.b.start("Busy", {"iters": self.iters})
        self.started.append(sent)
        return rid, time.monotonic()

    def refill(self):
        try:
            with HistoryReader(self.b.worker) as history:
                while not self.stop.is_set():
                    ids = ",".join(f"'{rid}'" for rid, _ in self.ids)
                    rows = history.query(f"SELECT id, status FROM workflow_leases WHERE id IN ({ids})")
                    states = dict(line.split("|") for line in rows.splitlines())
                    for i, (rid, started) in enumerate(self.ids):
                        if self.stop.is_set():
                            return
                        state = states.get(rid)
                        if state == "done":
                            self.ids[i] = self.launch()
                        elif state is None or state in TERMINAL or time.monotonic() - started > 35:
                            raise Refuse(f"busy-pool-thinned state={state}")
                    self.stop.wait(0.08)
        except (Fail, Refuse, OSError) as exc:
            self.error = str(exc)

    def __exit__(self, exc_type, *_):
        self.stop.set()
        self.thread.join(timeout=20)
        self.row["busy"]["starts_ms"] = self.started[:]
        if exc_type is None and (self.error or self.thread.is_alive()):
            raise Refuse(self.error or "busy-pool-thinned refill shutdown")


def worker_memory(worker):
    pid = str(worker.proc.pid)
    ps = checked(["ps", "-o", "pid=,rss=,%cpu=", "-p", pid])
    rss = int(ps.split()[1])
    if rss > 4 * 1024**2:
        raise Refuse(f"worker-rss-gate rss_kib={rss} ps={ps}")
    return pid, ps, rss


def capacity_reading(b, pprof):
    load = guard_host()
    pid, ps, rss = worker_memory(b.worker)
    code, dump = common.http("GET", pprof + "/debug/pprof/goroutine?debug=1", timeout=10)
    match = re.search(r"goroutine profile: total (\d+)", str(dump))
    if code != 200 or not match:
        raise Refuse("goroutine-profile")
    return dict(**b.residency(), load1=load, ps=ps, rss_kib=rss,
                threads=len(checked(["ps", "-M", "-p", pid]).splitlines()) - 1,
                goroutines=int(match[1]), goroutine_header=match[0],
                pg_activity=b.sql("SELECT state, count(*) FROM pg_stat_activity "
                                  "WHERE datname=current_database() AND usename='cleat_app' GROUP BY state ORDER BY state"))


def check_capacity(samples, expected, refusal, deltas):
    held = [sample["held"] for sample in samples]
    if not held or max(held) != expected or statistics.median(held) < expected - max(1, expected // 20):
        raise Refuse(f"holds-refused held={held} expected={expected}")
    if refusal and deltas.get(refusal, 0) <= 0:
        raise Refuse(f"holds-refused missing reason={refusal}")
    if any(value > 0 for reason, value in deltas.items() if reason != refusal):
        raise Refuse(f"holds-refused unexpected reasons={deltas}")


def startup_fields(line, message):
    _, _, fields = line.partition(f"INFO {message} ")
    try:
        tokens = shlex.split(fields)
    except ValueError:
        return {}
    return dict(field.split("=", 1) for field in tokens if "=" in field)


def log_record(worker, message):
    with open(worker.logpath) as log:
        for line in log:
            try:
                record = json.loads(line)
            except ValueError:
                # Residency is configured before the worker installs its JSON
                # logger, so this startup message uses slog's text format.
                fields = startup_fields(line, message)
                if fields:
                    return fields
                continue
            if record.get("msg") == message:
                return record
    return None


def run_capacity(b, cell, row, requested):
    count, limit = CAPACITY[cell]
    budget = log_record(b.worker, "residency memory budget")
    if not budget:
        raise Refuse("missing memory budget log")
    budget_bytes = int(budget["bytes"])
    derived = budget_bytes // CHARGE
    count = requested if requested is not None else (count if count is not None else derived + 16)
    count_limit = limit if limit is not None else 1024
    expected = min(count, count_limit, derived)
    if count > expected:
        refusal = "count" if count_limit <= derived else "memory"
    else:
        refusal = None
    pprof = "http://" + until(lambda: log_record(b.worker, "pprof listening"), 10, "pprof listener")["addr"]
    row.update(asked=count, expected_held=expected, expected_refusal=refusal,
               budget_bytes=budget_bytes, budget_source=budget["source"], go_charge_bytes=CHARGE)
    before = b.residency()["refusals"]
    entry = "HoldSignalLoop" if cell == "C-signal-hold" else "HoldLoop"
    ids = []
    ramp = row["ramp"] = []
    for _ in range(count):
        ids.append(b.start(entry, {})[0])
        if len(ids) % 16 == 0 or len(ids) == count:
            ramp.append(dict(**b.residency(), started=len(ids), load1=guard_host(),
                             rss_kib=worker_memory(b.worker)[2]))

    def plateau():
        reading = dict(**b.residency(), started=count, load1=guard_host(),
                       rss_kib=worker_memory(b.worker)[2])
        ramp.append(reading)
        return reading if reading["held"] >= expected else None

    until(plateau, 25, "holds-refused plateau not reached", interval=0.5)
    duration = 60 if cell in {"C-default-limit", "C-memory-512", "C-signal-hold"} else 20
    start = time.monotonic()
    x0 = common.pg_stat(b.worker.c, b.worker.db)[0]
    while True:
        sample = capacity_reading(b, pprof)
        sample["elapsed_s"] = time.monotonic() - start
        row["samples"].append(sample)
        if sample["elapsed_s"] >= duration:
            break
        time.sleep(2)
    x1 = common.pg_stat(b.worker.c, b.worker.db)[0]
    after = b.residency()["refusals"]
    delta = {reason: value - before.get(reason, 0) for reason, value in after.items()}
    row.update(refusal_deltas={reason: value for reason, value in delta.items() if value},
               postgres_commits=x1 - x0, observation_s=time.monotonic() - start)
    check_capacity(row["samples"], expected, refusal, delta)
    probe, sent, _ = b.start("Quick", {})
    until(lambda: True if b.state(probe).get("status") == "done" else None, 15, "probe not served")
    row["probe_ms"] = time.time_ns() / 1e6 - sent
    for rid in ids:
        code, _ = b.request("POST", f"/api/workflows/{rid}/cancel", {"reason": "benchmark complete", "preemptive": True})
        if not 200 <= code < 300:
            raise Fail(f"cancel HTTP {code}")
    until(lambda: True if b.residency()["held"] == 0 else None, 45, "holds did not drain")
    row["drained"] = True


def decided(sample):
    """Admission decisions so far: parks + held + every refusal. A scrape is
    not one instant, so this is an estimate that can be torn by a few."""
    return sample["parks"] + sample["held"] + sum(sample["refusals"].values())


def arrival_window(samples, warmup_s, window_s, c, hold_ms, rho_asked):
    """The measured window [warmup, warmup + window]: refused fraction per wait
    attempt, with the tear allowance, the achieved load and the model's
    prediction there. Pure, so the self-test can feed it synthetic series."""
    inside = [x for x in samples if warmup_s <= x["t"] <= warmup_s + window_s]
    if len(inside) < 3:
        raise Refuse("window-samples")
    a, z = inside[0], inside[-1]
    span = z["t"] - a["t"]
    attempts = decided(z) - decided(a)
    refused = z["refusals"].get("memory", 0) - a["refusals"].get("memory", 0)
    if attempts <= 0 or span <= 0:
        raise Refuse("window-no-attempts")
    drop = max([0] + [decided(q) - decided(p) for p, q in zip(samples[1:], samples)])
    k = max(3, 2 * drop)
    lam = attempts / span
    held_mean = sum(x["held"] for x in inside) / len(inside)
    p_hat = refused / attempts
    hold_little = held_mean / (lam * (1 - p_hat)) * 1000 if p_hat < 1 else None
    a_set = lam * hold_ms / 1000
    out = {"window_attempts": attempts, "window_memory_refusals": refused, "window_span_s": span,
           "p_hat": p_hat, "p_lo": refused / (attempts + 2 * k),
           "p_hi": refused / (attempts - 2 * k) if attempts > 2 * k else None,
           "skew_k": k, "lambda_set": lam, "held_mean": held_mean, "hold_little_ms": hold_little,
           "rho_asked": rho_asked, "rho_set": a_set / c, "erlang_b_set": loss.erlang_b(a_set, c),
           "charged_max": max(x["charged_bytes"] for x in inside), "held_max": max(x["held"] for x in inside)}
    out["load_missed"] = a_set / c < 0.9 * rho_asked
    out["hold_consistent"] = hold_little is not None and 0.9 * hold_ms <= hold_little <= 1.05 * hold_ms
    return out


def probe_verdict(s1, s2, c, k, parked):
    """s1: set full, before the K extra waits. s2: after them. `parked` is how
    many of the K the database lease shows as parked, which does not depend on
    the counters under test. Returns "pass"; Refuse = the probe did not
    establish its precondition; Fail = an eligible wait at a full set was not
    counted as a memory refusal."""
    if s2["held"] != c or s2["parks"] != s1["parks"]:
        raise Refuse("probe-occupancy")
    others = {r: s2["refusals"].get(r, 0) - s1["refusals"].get(r, 0)
              for r in set(s1["refusals"]) | set(s2["refusals"]) if r != "memory"}
    if any(others.values()) or s2["evictions"] != s1["evictions"]:
        raise Refuse(f"probe-other-reason {others} evictions={s2['evictions'] - s1['evictions']}")
    if parked != k:
        raise Refuse(f"probe-undecided parked={parked} of {k}")
    delta = s2["refusals"].get("memory", 0) - s1["refusals"].get("memory", 0)
    if delta != k:
        raise Fail(f"probe-counter {k} eligible waits at a full set, {delta} memory refusals counted")
    return "pass"


def saturation_probe(b, c, budget, hold_ms):
    """Fill the set to exactly C, offer K more eligible waits while it is full,
    and require K memory refusals. The known-positive for a zero window."""
    with ThreadPoolExecutor(32) as pool:
        ids = [f.result()[0] for f in [pool.submit(b.start, "HoldOnce", {"wait_ms": hold_ms}) for _ in range(c)]]
    t0 = time.monotonic()
    until(lambda: True if b.residency()["held"] == c else None, 0.6 * hold_ms / 1000, "probe-fill", 0.2)

    def full(r):
        return r["charged_bytes"] == c * CHARGE <= budget < r["charged_bytes"] + CHARGE

    s1 = b.residency()
    if not full(s1):
        s1 = b.residency()  # one scrape is not one instant: look once more
        if not full(s1):
            raise Refuse(f"probe-fill charged={s1['charged_bytes']} budget={budget}")
    extra = [b.start("HoldOnce", {"wait_ms": hold_ms})[0] for _ in range(PROBE_K)]

    def parked():
        n = sum(1 for rid in extra if b.lease(rid)[0] == "parked")
        return n if n == PROBE_K else None

    try:
        n = until(parked, max(1.0, 0.8 * hold_ms / 1000 - (time.monotonic() - t0)), "probe-undecided", 0.3)
    except Refuse:
        n = sum(1 for rid in extra if b.lease(rid)[0] == "parked")
    s2 = b.residency()
    try:
        return {"status": probe_verdict(s1, s2, c, PROBE_K, n), "s1": s1, "s2": s2,
                "fill_s": time.monotonic() - t0}, ids + extra
    except (Fail, Refuse) as exc:
        exc.probe = {"s1": s1, "s2": s2, "parked": n}
        exc.ids = ids + extra
        raise


def cancel_all(b, ids):
    def one(rid):
        code, _ = b.request("POST", f"/api/workflows/{rid}/cancel", {"reason": "benchmark complete", "preemptive": True})
        return code

    with ThreadPoolExecutor(16) as pool:
        codes = list(pool.map(one, ids))
    if any(not 200 <= code < 300 for code in codes):
        raise Fail(f"cancel HTTP {sorted(set(codes))}")
    until(lambda: True if b.residency()["held"] == 0 else None, 60, "holds did not drain", 0.5)


def check_arrival(row):
    """Aggregate identities after the cohort drained. They are consistency
    checks, not proof of one decision per run; a failure means a mechanism
    outside the loss model ran (UNMEASURED), not that the counter is wrong."""
    if row["decided_final"] != row["n_posted"]:
        raise Refuse(f"I1 decided={row['decided_final']} posted={row['n_posted']} "
                     f"db_offset_ms_interval={row.get('db_offset_ms_interval')}")
    if row["refusals_final"].get("memory", 0) != row["n_suspended"]:
        raise Refuse(f"I2 memory_refusals={row['refusals_final'].get('memory', 0)} suspended={row['n_suspended']}")
    other = {r: v for r, v in row["refusals_final"].items() if r != "memory" and v}
    if other or row["evictions_final"]:
        raise Refuse(f"I3 other_refusals={other} evictions={row['evictions_final']}")
    if row["held_max"] > row["c"]:
        raise Fail(f"ceiling held_max={row['held_max']} c={row['c']}")


def run_arrival(b, cell, row):
    rho, _, hold_ms, _, warmup, window, probe_hold = ARRIVAL[cell]
    budget = log_record(b.worker, "residency memory budget")
    if not budget:
        raise Refuse("missing memory budget log")
    base = b.residency()
    if base["budget_bytes"] != int(budget["bytes"]):
        raise Refuse(f"budget-two-derivations log={budget['bytes']} gauge={base['budget_bytes']}")
    if base["held"] or base["parks"] or any(base["refusals"].values()):
        raise Refuse("counter-baseline")
    budget_bytes = int(budget["bytes"])
    c = budget_bytes // CHARGE
    lam = rho * c / (hold_ms / 1000)
    seed = int(hashlib.sha256(cell.encode()).hexdigest()[:8], 16)
    rng = random.Random(seed)
    when, t = [], 0.0
    while True:
        t += rng.expovariate(lam)
        if t > warmup + window:
            break
        when.append(t)
    row.update(c=c, budget_bytes=budget_bytes, budget_source=budget["source"], go_charge_bytes=CHARGE,
               hold_ms=hold_ms, lambda_asked=lam, rho_asked=rho, seed=seed, warmup_s=warmup,
               window_s=window, n_scheduled=len(when))
    t0 = time.monotonic()
    posted, lags, stop = [], [], threading.Event()

    def sampler():
        while not stop.is_set():
            try:
                r = b.residency()
                r["t"] = time.monotonic() - t0
                row["samples"].append(r)
            except (Refuse, Fail, OSError) as exc:
                row["samples"].append({"t": time.monotonic() - t0, "error": str(exc)[:80]})
            stop.wait(1.0)

    def post(at):
        eventually(t0 + at)
        sent = time.monotonic()
        posted.append(b.start("HoldOnce", {"wait_ms": hold_ms})[0])
        lags.append(sent - (t0 + at))

    thread = threading.Thread(target=sampler, daemon=True)
    thread.start()
    try:
        with ThreadPoolExecutor(48) as pool:
            for f in [pool.submit(post, at) for at in when]:
                f.result()

        def settled():
            r = b.residency()
            return r if r["held"] == 0 and decided(r) >= len(posted) else None

        until(settled, hold_ms / 1000 + 90, "drain", 0.5)
    finally:
        stop.set()
        thread.join()
    samples = [x for x in row["samples"] if "error" not in x]
    lags.sort()
    row.update(n_posted=len(posted), post_lag_p95_s=lags[int(0.95 * (len(lags) - 1))], post_lag_max_s=lags[-1])
    final = b.residency()
    row.update(decided_final=decided(final), refusals_final=final["refusals"], evictions_final=final["evictions"],
               held_max=max(x["held"] for x in samples))

    def result(rid):
        for _ in range(240):
            try:
                st = b.state(rid)
            except Fail as exc:
                if "HTTP 429" not in str(exc):  # the API rate-limits reads: back off, never skip a run
                    raise
                time.sleep(0.5)
                continue
            if st.get("status") == "done":
                return json.loads(st["result"])["same_execution"]
            if st.get("status") in TERMINAL:
                raise Refuse(f"run-terminal state={st.get('status')}")
            time.sleep(1)
        raise Refuse("final-cycle-result timeout")

    with ThreadPoolExecutor(6) as pool:
        row["n_suspended"] = sum(1 for same in pool.map(result, posted) if not same)
    row.update(arrival_window(samples, warmup, window, c, hold_ms, rho))
    row["p_cohort"] = final["refusals"].get("memory", 0) / max(1, decided(final))
    row["band"] = loss.band(row["lambda_set"], hold_ms / 1000, c, window, warmup)
    row["band_asked"] = loss.band(lam, hold_ms / 1000, c, window, warmup)
    row["erlang_b_asked"] = loss.erlang_b(rho * c, c)
    if row["post_lag_p95_s"] > 2.0:
        raise Refuse(f"post-lag p95={row['post_lag_p95_s']:.2f}s")
    check_arrival(row)
    try:
        row["probe"], ids = saturation_probe(b, c, budget_bytes, probe_hold)
        cancel_all(b, ids)
    except (Fail, Refuse) as exc:
        row["probe"] = {"status": "fail" if isinstance(exc, Fail) else "unmeasured", "reason": str(exc),
                        **getattr(exc, "probe", {})}
        if getattr(exc, "ids", None):
            cancel_all(b, exc.ids)
        if isinstance(exc, Fail) or row["window_memory_refusals"] == 0:
            raise


def run_cell(args):
    cell = args.cell
    is_capacity = cell in CAPACITY
    is_arrival = cell in ARRIVAL
    row = {"cell": cell, "kind": "capacity" if is_capacity else "arrival" if is_arrival else "wake",
           "ts": common.utc(), "samples": [], "reasons": []}
    suffix = os.environ.get("CLEW_SESSION", "local")
    if not re.fullmatch(r"[A-Za-z0-9_.-]+", suffix):
        raise Fail("invalid CLEW_SESSION")
    c = common.Container("wake-" + suffix)
    db_suffix = re.sub(r"[^A-Za-z0-9_]", "_", suffix)[:24].lower()
    flags = []
    if is_capacity:
        flags += ["--pprof-addr", "127.0.0.1:0"]
    if cell == "C-count-32":
        flags += ["--resident-max-runs", "32"]
    if cell == "C-memory-512":
        flags += ["--resident-memory-budget-mb", "512"]
    if is_arrival:
        _, budget_mb, _, floor, _, _, _ = ARRIVAL[cell]
        if budget_mb:
            flags += ["--resident-memory-budget-mb", str(budget_mb)]
        if floor:
            flags += ["--resident-window-floor", f"{floor}s"]
    if cell == "D-res-0":
        flags += ["--resident-max-runs", "0"]
    if cell.startswith("D-notify-off"):
        flags += ["--notify-channel", ""]
    row["worker_args"] = flags
    if not is_capacity and not is_arrival:
        trigger, arm, wait, n, load = WAKE[cell]
        n = args.cycles or n
        row.update(trigger=trigger, arm=arm, load_arm=load, cycles_requested=n, wait_ms=wait)
    worker = None
    try:
        row["load_before"] = guard_host()
        common.WORKER = str(args.bin / "cleat-worker")
        common.HARNESS_PATHS = ["testdata/wake-latency/run.py", "testdata/wake-latency/guest",
                                "testdata/wake-latency/loss.py", "testdata/step-throughput/run.py"]
        wasm = args.wasm.read_bytes()
        row.update(machine=common.host_identity(), measured_commit=common.git("rev-parse", "HEAD"),
                   base_sha=common.git("merge-base", "HEAD", "origin/develop"),
                   harness_dirty=common.harness_dirty(), worker=common.worker_binary_info(),
                   driver_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                   guest_sha256=hashlib.sha256(wasm).hexdigest())
        row["worker"].pop("path", None)
        row["worker"].pop("error", None)
        if args.role == "headline" and row["harness_dirty"]:
            raise Refuse("harness-not-committed")
        c.start()
        row["image"] = checked(["docker", "image", "inspect", common.PG_IMAGE,
                                "--format", "{{json .RepoDigests}}"])
        with tempfile.TemporaryDirectory(prefix="wake4885-") as scratch:
            database = f"wake_{uuid.uuid4().hex[:10]}_{db_suffix}"
            worker = common.Worker(c, database, flags, str(Path(scratch) / "worker.log"))
            try:
                worker.prepare()
                worker.start()
                b = Bench(worker)
                row["pg_settings"] = b.sql("SELECT name, setting FROM pg_settings WHERE name IN "
                                           "('server_version','max_connections','shared_buffers',"
                                           "'synchronous_commit','fsync','full_page_writes') ORDER BY name")
                sent = time.time_ns() / 1e6
                db = int(b.sql(f"SELECT {epoch('clock_timestamp()')}"))
                returned = time.time_ns() / 1e6
                row["db_offset_ms_interval"] = [db - returned, db - sent]
                code, _ = b.request("POST", "/api/definitions",
                                    {"name": "wakebench", "wasm_bytes_base64": base64.b64encode(wasm).decode()})
                if code not in (200, 201):
                    raise Fail(f"deploy HTTP {code}")
                if is_arrival:
                    run_arrival(b, cell, row)
                elif is_capacity:
                    with cpu_window(worker, c, row):
                        run_capacity(b, cell, row, args.requested)
                elif load == "busy":
                    with BusyPool(b, row):
                        time.sleep(0.3)
                        with cpu_window(worker, c, row):
                            run_wake(b, cell, trigger, arm, wait, n, row)
                else:
                    if not cell.startswith("D-notify-off"):
                        time.sleep(8)
                    with cpu_window(worker, c, row):
                        run_wake(b, cell, trigger, arm, wait, n, row)
                row["load_after"] = guard_host()
            except (Fail, Refuse):
                # Logs are private scratch. Embed a small scrubbed tail only in
                # diagnostic console output, where failures can be investigated.
                for line in worker.tail(5).splitlines():
                    common.say(line)
                raise
            finally:
                worker.stop()
        row["status"] = "ok"
    except (Fail, Refuse, OSError, ValueError, subprocess.TimeoutExpired) as exc:
        row["status"] = "unmeasured" if isinstance(exc, Refuse) else "failed"
        row["reasons"].append(str(exc))
    finally:
        try:
            c.remove()
            if c.name in checked(["docker", "ps", "-a", "--format", "{{.Names}}"]).splitlines():
                raise Fail("cleanup container remains")
        except (Fail, OSError, subprocess.TimeoutExpired) as exc:
            row["status"] = "failed"
            row["reasons"].append(str(exc))
    if not is_capacity and not is_arrival:
        row["cycles_ok"] = len(row["samples"])
    with args.out.open("a") as out:
        print(common.scrub(json.dumps(row, sort_keys=True)), file=out)
    common.say(f"{cell} {row['status']} [{', '.join(row['reasons']) or 'preconditions met'}]")
    return 3 if "harness-not-committed" in row["reasons"] else {"ok": 0, "failed": 1, "unmeasured": 2}[row["status"]]


@contextmanager
def cpu_window(worker, container, row):
    p0 = worker.cpu()
    pg0 = pg_cpu(container)
    t0 = time.monotonic()
    yield
    row.update(worker_cpu_s=worker.cpu() - p0, postgres_cpu_s=pg_cpu(container) - pg0,
               wall_s=time.monotonic() - t0)


def pg_cpu(c):
    text = checked(["docker", "exec", c.name, "cat", "/sys/fs/cgroup/cpu.stat"])
    return common.parse_cpu_stat(text)


def run_wake(b, cell, trigger, arm, wait, n, row):
    if trigger == "start":
        run_starts(b, cell, n, row["samples"])
    else:
        with HistoryReader(b.worker) as history:
            run_cycles(Bench(b.worker, history), cell, trigger, arm, wait, n, row)
    readings = [s["ms"] for s in row["samples"]]
    if cell == "D-notify-off-start" and statistics.median(readings) < 2000:
        raise Refuse("control notify-off starts did not reach ladder scale")
    if cell == "D-notify-off-signal" and not 50 <= statistics.median(readings) <= 550:
        raise Refuse("control notify-off signals did not reach poll scale")
    if cell == "D-timer-late" and min(readings) < 2000:
        raise Refuse("control timer did not gain two seconds")


def expect_refusal(reason, function, *args):
    try:
        function(*args)
    except Refuse as exc:
        assert str(exc).startswith(reason), str(exc)
    else:
        raise AssertionError(f"expected {reason}")


def self_test():
    budget = startup_fields('time INFO residency memory budget bytes=5153960755 of_bytes=25769803776 source="physical memory"',
                            "residency memory budget")
    assert budget["bytes"] == "5153960755" and budget["source"] == "physical memory", "startup budget fields"
    assert startup_fields('time INFO residency memory budget source="incomplete',
                          "residency memory budget") == {}, "malformed startup budget line"
    held = ("held", "worker", 1, None)
    parked = ("parked", "", 1, 100)
    check_arm([held, held, held], "held")
    check_arm([parked, parked, parked], "parked")
    expect_refusal("arm-flip", check_arm, [held, parked, held], "held")
    expect_refusal("arm-flip", check_arm, [parked, parked, parked], "held")
    expect_refusal("run-terminal", signal_reply, 409)
    expect_refusal("final-cycle-result", result_stamp, None)
    expect_refusal("current-cycle-replay", result_stamp, {"wake_ms": 20, "replayed": True})
    record = {"i": 1, "park_ms": 10, "wake_ms": 20, "replayed": False}
    item = {"park_ms": 10, "live_wake_ms": 20}
    assert validate_cycle(record, item, 1, False) == 20
    assert validate_cycle(record, item, 1, True) == 20
    expect_refusal("marker-pair", validate_cycle, record, dict(item, live_wake_ms=21), 1, False)
    expect_refusal("wake-bracket", bracket, 10, 12, 11, 100)
    assert bracket(20, 15, 23, 100) == {"ms": 5, "lower_ms": -3, "bracket_ms": 8}
    check_capacity([{"held": 32}], 32, "count", {"count": 16})
    expect_refusal("holds-refused", check_capacity, [{"held": 30}], 32, "count", {"count": 18})
    expect_refusal("holds-refused", check_capacity, [{"held": 32}], 32, "count", {"window": 16})
    # arrival cells: window arithmetic, the saturation probe, the identities
    def smp(t, parks, held, mem, other=0):
        return {"t": t, "parks": parks, "held": held, "refusals": {"memory": mem, "code": other},
                "charged_bytes": held * CHARGE, "evictions": 0}
    series = [smp(t, 0, 10, 10 * t // 10) for t in range(0, 101, 5)]
    w = arrival_window(series, 20, 60, 21, 8000, 1.1)
    assert w["window_memory_refusals"] == 60 and w["window_attempts"] > 0 and w["p_lo"] < w["p_hat"] < w["p_hi"], w
    assert arrival_window(series, 20, 60, 21, 8000, 3.0)["load_missed"], "rho_set far below asked"
    expect_refusal("window-no-attempts", arrival_window, [smp(t, 0, 5, 0) for t in range(0, 100, 5)], 10, 50, 21, 8000, 1.1)
    torn = series[:10] + [dict(series[10], refusals={"memory": 0, "code": 0})] + series[11:]
    assert arrival_window(torn, 20, 60, 21, 8000, 1.1)["skew_k"] >= 6, "a drop in decided widens the allowance"
    full = smp(1, 5, 21, 40)
    probe_verdict(full, dict(full, refusals={"memory": 50, "code": 0}), 21, 10, 10)
    for case, why in (
        (lambda: probe_verdict(full, dict(full, refusals={"memory": 49, "code": 0}), 21, 10, 10), "probe-counter"),
        (lambda: probe_verdict(full, dict(full, parks=6, refusals={"memory": 49, "code": 0}), 21, 10, 10), "probe-occupancy"),
        (lambda: probe_verdict(full, dict(full, refusals={"memory": 49, "code": 1}), 21, 10, 10), "probe-other-reason"),
        (lambda: probe_verdict(full, dict(full, refusals={"memory": 40, "code": 0}), 21, 10, 8), "probe-undecided"),
    ):
        try:
            case()
        except (Fail, Refuse) as exc:
            assert str(exc).startswith(why), (why, str(exc))
        else:
            raise AssertionError(why)
    ok = {"decided_final": 90, "n_posted": 90, "refusals_final": {"memory": 7}, "n_suspended": 7,
          "evictions_final": 0, "held_max": 21, "c": 21}
    check_arrival(ok)
    expect_refusal("I1", check_arrival, dict(ok, decided_final=88))
    expect_refusal("I2", check_arrival, dict(ok, n_suspended=6))
    expect_refusal("I3", check_arrival, dict(ok, refusals_final={"memory": 7, "code": 1}))
    print("wake driver self-test passed")


def interrupt(*_):
    raise KeyboardInterrupt


class UsageParser(argparse.ArgumentParser):
    def error(self, message):
        self.print_usage(sys.stderr)
        self.exit(3, f"{self.prog}: error: {message}\n")


def main():
    parser = UsageParser(description=__doc__)
    parser.add_argument("--cell", choices=sorted(WAKE.keys() | CAPACITY.keys() | ARRIVAL.keys()))
    parser.add_argument("--role", choices=("headline", "diagnostic", "check"), default="headline")
    parser.add_argument("--bin", type=Path, default=Path(tempfile.gettempdir()) / "wake4885")
    parser.add_argument("--wasm", type=Path)
    parser.add_argument("--out", type=Path, default=Path(tempfile.gettempdir()) / "wake4885-results.jsonl")
    parser.add_argument("--cycles", type=int)
    parser.add_argument("--requested", type=int)
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args()
    if args.self_test:
        self_test()
        return 0
    if (not args.cell or args.cycles is not None and (args.cycles < 1 or args.cell not in WAKE)
            or args.requested is not None and (not 1 <= args.requested <= 1024 or args.cell not in CAPACITY)
            or args.role == "headline" and (args.cycles is not None or args.requested is not None)):
        parser.print_usage()
        return 3
    if args.wasm is None:
        args.wasm = args.bin / "wasm/main.wasm"
    args.bin = args.bin.resolve()
    signal.signal(signal.SIGTERM, interrupt)
    try:
        return run_cell(args)
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    raise SystemExit(main())
