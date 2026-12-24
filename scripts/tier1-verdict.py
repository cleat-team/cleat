#!/usr/bin/env python3
"""The Tier 1 Gate's verdict: did every required shard succeed in this RUN?

cleat#4766. The umbrella job used to decide from `needs.*.result`, which is
per-attempt state: on a `gh run rerun --failed` attempt a job that was not
rerun has no conclusion *in that attempt*. This script answers from the run's
jobs instead (`GET /repos/{repo}/actions/runs/{run_id}/jobs?filter=latest`),
so the verdict does not rest on `needs` at all. `needs:` stays on the job only
to order it after the shards on a fresh run.

Measured 2026-12-11 on the incident (run 47231572624, attempt 2): the umbrella
step that aggregated `needs` had concluded `success` and the job was then
cancelled at its 5-minute cap, so empty `needs` was NOT what cancelled it and
this script does not fix that cancel. It removes a dependence the gate should
not have had.

Two row shapes, both measured (the jobs API reports the YAML `name:` byte for
byte for a matrix job that never expanded):

  * expanded legs: `Tier 1 Engine Shard 3/8`
  * one raw row:   `Tier 1 Engine Shard ${{ matrix.shard }}/8`, when the job
    was skipped at job level (every merge_group run, run 48699879267) or
    cancelled before the matrix expanded (run 48668927539).

The required set is derived from the workflow file at the run's own SHA (job
ids in the umbrella's `needs`, minus the edit gate), never hard-coded: the
shard names changed from /4 to /8 within a month. Adding a job to the
umbrella's `needs` turns --self-test case 23 red until this script is edited;
that is the loud, intended direction.

Exit status:
  0  pass
  1  a finding: a required job did not succeed (printed with the
     UNMEASURED rows, if any, beside it)
  2  UNMEASURED: the workflow or the API could not be read, or a required
     group has no usable row, and no FAIL was found. This is a failure of the
     check, not a finding about the tree. A row that is not final, or that
     GitHub has not created yet, is re-read up to --retries times first.
  --self-test exits 0 or 1 only.
"""
from __future__ import annotations

import argparse
import itertools
import json
import re
import subprocess
import sys
import time
from dataclasses import dataclass

MATRIX_REF = re.compile(r"\$\{\{\s*matrix\.([A-Za-z0-9_.-]+)\s*\}\}")
ANY_EXPR = re.compile(r"\$\{\{")


class Unmeasured(Exception):
    pass


@dataclass(frozen=True)
class Group:
    job_id: str
    raw_name: str      # the YAML `name:` as written
    legs: tuple        # expanded display names; (raw_name,) with no matrix
    is_matrix: bool


def required_groups(doc, umbrella="tier1", exclude=("edit-gate",)):
    """One Group per job id in the umbrella's `needs`, minus `exclude`."""
    jobs = (doc or {}).get("jobs") or {}
    if umbrella not in jobs:
        raise Unmeasured(f"umbrella job {umbrella!r} is not in the workflow")
    needs = jobs[umbrella].get("needs")
    if isinstance(needs, str):
        needs = [needs]
    if not isinstance(needs, list):
        raise Unmeasured(f"{umbrella}.needs is not a list or string")
    groups = []
    for jid in needs:
        if jid in exclude:
            continue
        job = jobs.get(jid)
        if not isinstance(job, dict):
            raise Unmeasured(f"needed job {jid!r} is not in the workflow")
        name = job.get("name")
        if not isinstance(name, str) or not name:
            raise Unmeasured(f"{jid}: no `name:` (GitHub would show the job id; not guessed)")
        matrix = (job.get("strategy") or {}).get("matrix")
        if matrix is None:
            if ANY_EXPR.search(name):
                raise Unmeasured(f"{jid}: name has an expression but there is no matrix")
            groups.append(Group(jid, name, (name,), False))
            continue
        if not isinstance(matrix, dict) or "include" in matrix or "exclude" in matrix:
            raise Unmeasured(f"{jid}: matrix uses include/exclude or is not a mapping; not modelled")
        if not MATRIX_REF.search(name):
            raise Unmeasured(f"{jid}: name does not reference matrix.* (GitHub would show `name (v1, v2)`); not modelled")
        axes = {}
        for k, v in matrix.items():
            if k == "fail-fast":
                continue
            if not isinstance(v, list) or any(ANY_EXPR.search(str(x)) for x in v):
                raise Unmeasured(f"{jid}: matrix axis {k!r} is not a literal list")
            axes[k] = v
        if not axes:
            raise Unmeasured(f"{jid}: matrix has no axes")
        keys = list(axes)
        legs = []
        for combo in itertools.product(*(axes[k] for k in keys)):
            vals = dict(zip(keys, combo))
            leg = MATRIX_REF.sub(lambda m: str(vals[m.group(1)]) if m.group(1) in vals else m.group(0), name)
            if ANY_EXPR.search(leg):
                raise Unmeasured(f"{jid}: leg name {leg!r} still has an expression")
            legs.append(leg)
        groups.append(Group(jid, name, tuple(legs), True))
    if not groups:
        raise Unmeasured("the umbrella requires no jobs; an empty required set is never a pass")
    return groups


def required_names(doc, umbrella="tier1"):
    """The job names an edit-gate must demand of an already-green head (cleat#5254): every leg
    of every job the umbrella needs, AND the umbrella's own name. `required_groups` leaves the
    umbrella out by construction, and it is the one required context this workflow reports -- a
    head whose shards all passed but whose umbrella never started would otherwise read as green."""
    names = set()
    for g in required_groups(doc, umbrella):
        names.update(g.legs)
    uname = ((doc or {}).get("jobs") or {}).get(umbrella, {}).get("name")
    if not isinstance(uname, str) or not uname:
        raise Unmeasured(f"umbrella job {umbrella!r} has no `name:`")
    names.add(uname)
    return sorted(names)


def print_required(paths):
    """--print-required: the sorted UNION of required_names over every file given, one per
    line. Two files are the edit-gate's use: the base commit's workflow and the PR's own, read
    as data, so a job the PR adds is required on its own edits and one it removes still is."""
    names = set()
    for path in paths:
        names.update(required_names(load_workflow(path)))
    for n in sorted(names):
        print(n)
    return 0


def fold(jobs):
    """name -> row with the greatest `id` (every filter=latest row carries the
    run's current run_attempt, so run_attempt cannot order rows)."""
    out, dups = {}, set()
    for j in jobs:
        n = j.get("name")
        if n in out:
            dups.add(n)
            if j["id"] < out[n]["id"]:
                continue
        out[n] = j
    return out, dups


def judge(row, label, event, unexpanded):
    st, c = row.get("status"), row.get("conclusion")
    if st != "completed":
        return "unmeasured", f"{label}: not final ({st})"
    if c == "skipped" and event == "merge_group":
        return "ok", f"{label}: skipped (merge_group)"
    if c == "success":
        if unexpanded:
            return "unmeasured", f"{label}: success on a matrix job that never expanded -- its legs cannot have run"
        return "ok", f"{label}: success"
    return "fail", f"{label}: {c}"


def verdict(groups, jobs, event):
    """Pure. Returns (rc, lines); the last line is the summary."""
    if not groups:
        return 2, ["UNMEASURED: no required groups", "Tier 1 Gate: UNMEASURED (0 of 0 required checks ok)"]
    rows, dups = fold(jobs)
    lines = [f"folded duplicate rows by greatest id: {n}" for n in sorted(dups)]
    ok = fail = unm = total = 0

    def add(kind, line, n=1):
        nonlocal ok, fail, unm, total
        total += n
        lines.append(line)
        if kind == "ok":
            ok += n
        elif kind == "fail":
            fail += n
        else:
            unm += n

    for g in groups:
        leg_rows = [rows[l] for l in g.legs if l in rows] if g.is_matrix else []
        raw = rows.get(g.raw_name) if g.is_matrix else None
        if raw is not None and (not leg_rows or raw["id"] > max(r["id"] for r in leg_rows)):
            if leg_rows:
                lines.append(f"{g.raw_name}: older expanded legs ignored (a newer row never expanded)")
            add(*judge(raw, f"{g.raw_name} (matrix not expanded)", event, True))
        elif g.is_matrix and leg_rows or (not g.is_matrix and g.legs[0] in rows):
            if raw is not None:
                lines.append(f"{g.raw_name}: older unexpanded row ignored (newer expanded legs decide)")
            for leg in g.legs:
                if leg in rows:
                    add(*judge(rows[leg], leg, event, False))
                else:
                    add("unmeasured", f"{leg}: no row in this run")
        else:
            add("unmeasured", f"{g.raw_name}: no row (neither expanded legs nor the unexpanded job)")
    rc = 1 if fail else (2 if unm else 0)
    word = {0: "PASS", 1: "FAIL", 2: "UNMEASURED"}[rc]
    lines.append(f"Tier 1 Gate: {word} ({ok} of {total} required checks ok; {fail} failed, {unm} unmeasured)")
    return rc, lines


def parse_stream(text):
    dec, vals, i, s = json.JSONDecoder(), [], 0, text.strip()
    while i < len(s):
        while i < len(s) and s[i] in " \t\r\n":
            i += 1
        if i >= len(s):
            break
        try:
            v, i = dec.raw_decode(s, i)
        except json.JSONDecodeError as e:
            raise Unmeasured(f"unparseable JSON: {e}")
        vals.append(v)
    rows = []
    for v in vals:
        if not isinstance(v, dict) or "jobs" not in v:
            raise Unmeasured("a page has no `jobs` key")
        rows += [{k: j.get(k) for k in ("id", "name", "status", "conclusion")} for j in v["jobs"]]
    return rows


def fetch_jobs(repo, run_id):
    args = ["gh", "api", "--paginate", f"repos/{repo}/actions/runs/{run_id}/jobs?filter=latest&per_page=100"]
    try:
        out = subprocess.run(args, capture_output=True, check=True, text=True)
    except FileNotFoundError:
        raise Unmeasured("gh is not installed")
    except subprocess.CalledProcessError as e:
        raise Unmeasured(f"gh api failed: {e.stderr.strip()[:400]}")
    return parse_stream(out.stdout)


def load_workflow(path):
    try:
        import yaml
    except ImportError:
        raise Unmeasured("PyYAML is not importable")
    try:
        with open(path) as f:
            return yaml.safe_load(f)
    except (OSError, yaml.YAMLError) as e:
        raise Unmeasured(f"cannot read {path}: {e}")


def unmeasured_exit(msg):
    print(f"UNMEASURED: {msg}")
    print("this is a failure of the check, not a finding about the tree")
    return 2


# Unmeasured reasons that can change on a re-read: a row that is not final yet,
# or a required row GitHub has not created yet (merge_group, run 48870423090: the
# skipped coverage row appeared 6 s after the run's other rows).
# Deliberately NOT here: "success on a matrix job that never expanded" (a final
# row) and "no required groups" (configuration). Re-reading cannot change those.
RETRYABLE = ("not final", ": no row")


def should_retry(rc, lines):
    """Pure. True only for an UNMEASURED verdict carrying a reason a re-read can change."""
    return rc == 2 and any(t in l for l in lines for t in RETRYABLE)


def run(args):
    try:
        groups = required_groups(load_workflow(args.workflow))
    except Unmeasured as e:
        return unmeasured_exit(e)
    src = args.jobs_json or args.run_id
    rc = 2
    for attempt in range(1, args.retries + 1):
        retry = False
        try:
            if args.jobs_json:
                with open(args.jobs_json) as f:
                    jobs = parse_stream(f.read())
            else:
                jobs = fetch_jobs(args.repo, args.run_id)
        except (Unmeasured, OSError) as e:
            print(f"[attempt={attempt}/{args.retries} event={args.event} run={src}] fetch failed: {e}")
            rc, retry = 2, True
        else:
            rc, lines = verdict(groups, jobs, args.event)
            print(f"[attempt={attempt}/{args.retries} event={args.event} rows={len(jobs)} groups={len(groups)} run={src}]")
            print("\n".join(lines))
            retry = should_retry(rc, lines)
        if not retry or attempt == args.retries or args.jobs_json:
            break
        time.sleep(args.retry_delay)
    if rc == 2:
        print("UNMEASURED: could not establish the run's shard results; "
              "this is a failure of the check, not a finding about the tree")
    return rc


# ---------------------------------------------------------------- self-test

FIXTURE_WF = """
jobs:
  edit-gate:
    name: PR edit gate
    runs-on: x
  tier1-coverage:
    name: Tier 1 Shard Coverage
    runs-on: x
  tier1-engine:
    name: Tier 1 Engine Shard ${{ matrix.shard }}/8
    strategy:
      matrix:
        shard: [1, 2, 3, 4]
  tier1-rest:
    name: Tier 1 Gate -- rest shard ${{ matrix.shard }}/8
    strategy:
      matrix:
        shard: [5, 6, 7, 8]
  tier1:
    name: Tier 1 Gate
    needs: [tier1-coverage, tier1-engine, tier1-rest, edit-gate]
"""


def tsv(text):
    rows = []
    for l in text.strip().splitlines():
        i, n, s, c = l.split("\t")
        rows.append({"id": int(i), "name": n, "status": s, "conclusion": None if c == "null" else c})
    return rows


# Verbatim from `gh api --paginate '.../runs/<id>/jobs?filter=latest&per_page=100' --jq '.jobs[]|[.id,.name,.status,.conclusion]|@tsv'`
ROWS_MG = tsv("""149696501126\tTier 1 Gate\tcompleted\tsuccess
149696501459\tPR edit gate\tcompleted\tskipped
149696501761\tTier 1 Engine Shard ${{ matrix.shard }}/8\tcompleted\tskipped
149696502735\tTier 1 Gate -- rest shard ${{ matrix.shard }}/8\tcompleted\tskipped
149696502783\tTier 1 Shard Coverage\tcompleted\tskipped
149696568986\tDevelop push was queued\tcompleted\tskipped""")  # run 48699879267 (merge_group)
ROWS_PRCANCEL = tsv("""149589739143\tTier 1 Shard Coverage\tcompleted\tcancelled
149589741212\tDevelop push was queued\tcompleted\tskipped
149589823904\tPR edit gate\tcompleted\tskipped
149590236171\tTier 1 Gate\tcompleted\tfailure
149590238339\tTier 1 Gate -- rest shard ${{ matrix.shard }}/8\tcompleted\tcancelled
149590238460\tTier 1 Engine Shard ${{ matrix.shard }}/8\tcompleted\tcancelled""")  # run 48668927539
ROWS_GREEN = tsv("""149712244836\tPR edit gate\tcompleted\tsuccess
149712246249\tDevelop push was queued\tcompleted\tskipped
149712297477\tTier 1 Shard Coverage\tcompleted\tsuccess
149713148944\tTier 1 Gate -- rest shard 5/8\tcompleted\tsuccess
149713148975\tTier 1 Engine Shard 2/8\tcompleted\tsuccess
149713148982\tTier 1 Gate -- rest shard 8/8\tcompleted\tsuccess
149713148983\tTier 1 Gate -- rest shard 6/8\tcompleted\tsuccess
149713148995\tTier 1 Engine Shard 1/8\tcompleted\tsuccess
149713149000\tTier 1 Gate -- rest shard 7/8\tcompleted\tsuccess
149713149025\tTier 1 Engine Shard 3/8\tcompleted\tsuccess
149713149205\tTier 1 Engine Shard 4/8\tcompleted\tsuccess
149727471426\tTier 1 Gate\tcompleted\tsuccess""")  # run 48704536949 (green pull_request)

# Run 48870423090 (merge_group), the six rows the API returned after the run ended:
#   gh api 'repos/cleat-team/cleat/actions/runs/48870423090/jobs?filter=latest&per_page=100' \
#     --jq '.jobs[]|[.id,.name,.status,.conclusion]|@tsv'
# The coverage row was created at 20:35:42Z, 6 s after the other five (20:35:36Z).
ROWS_MG_48870423090 = tsv("""150285090000\tTier 1 Gate\tcompleted\tfailure
150285090416\tPR edit gate\tcompleted\tskipped
150285090968\tDevelop push was queued\tcompleted\tskipped
150285092337\tTier 1 Engine Shard ${{ matrix.shard }}/8\tcompleted\tskipped
150285092367\tTier 1 Gate -- rest shard ${{ matrix.shard }}/8\tcompleted\tskipped
150285150099\tTier 1 Shard Coverage\tcompleted\tskipped""")

RAW_E = "Tier 1 Engine Shard ${{ matrix.shard }}/8"
RAW_R = "Tier 1 Gate -- rest shard ${{ matrix.shard }}/8"


def mod(rows, **kw):
    """Copy of rows with name->(status, conclusion) overrides; value None drops the row."""
    out = []
    for r in rows:
        r = dict(r)
        if r["name"] in kw:
            if kw[r["name"]] is None:
                continue
            r["status"], r["conclusion"] = kw[r["name"]]
        out.append(r)
    return out


def selftest():
    import yaml  # noqa: F401  (ImportError -> traceback -> rc 1; the caller maps it)
    groups = required_groups(load_workflow_text(FIXTURE_WF))
    S, F, C = ("completed", "success"), ("completed", "failure"), ("completed", "cancelled")
    K = ("completed", "skipped")
    nxt = max(r["id"] for r in ROWS_GREEN) + 1
    results = []

    def case(n, desc, rc_want, texts, rows, event="pull_request", grp=None, absent=()):
        rc, lines = verdict(grp if grp is not None else groups, rows, event)
        out = "\n".join(lines)
        okc = rc == rc_want and all(t in out for t in texts) and not any(t in out for t in absent)
        results.append((n, okc))
        print(f"case {n:2} {'ok  ' if okc else 'FAIL'} {desc}")
        if not okc:
            print(f"   want rc={rc_want} text={texts} absent={list(absent)}\n   got  rc={rc}\n   " + out.replace("\n", "\n   "))

    case(1, "attempt 1, all success (verbatim)", 0, ["PASS (9 of 9"], ROWS_GREEN)
    # derived: rerun attempt -- shard rows carried from attempt 1 (lower ids), umbrella row new and in_progress
    rerun = mod(ROWS_GREEN, **{"Tier 1 Gate": ("in_progress", None)})
    for r in rerun:
        if r["name"] == "Tier 1 Gate":
            r["id"] = nxt
    case(2, "incident shape: rerun attempt, new in_progress umbrella row", 0, ["PASS (9 of 9"], rerun)
    case(3, "one engine leg failure", 1, ["FAIL", "Tier 1 Engine Shard 3/8: failure"], mod(ROWS_GREEN, **{"Tier 1 Engine Shard 3/8": F}))
    case(4, "one rest leg cancelled", 1, ["Tier 1 Gate -- rest shard 6/8: cancelled"], mod(ROWS_GREEN, **{"Tier 1 Gate -- rest shard 6/8": C}))
    case(5, "merge_group, verbatim", 0, [f"{RAW_E} (matrix not expanded): skipped (merge_group)", "PASS (3 of 3"], ROWS_MG, "merge_group")
    case(6, "merge_group rows on pull_request", 1, ["Tier 1 Shard Coverage: skipped", "FAIL"], ROWS_MG)
    case(7, "pre-expansion cancel, verbatim", 1, ["Tier 1 Shard Coverage: cancelled", "(matrix not expanded): cancelled"], ROWS_PRCANCEL)
    # derived: coverage failure beside raw skipped matrix rows
    c8 = mod(ROWS_PRCANCEL, **{"Tier 1 Shard Coverage": F, RAW_R: K, RAW_E: K})
    case(8, "coverage failure, matrix jobs raw skipped (derived)", 1, ["Tier 1 Shard Coverage: failure", "FAIL ("], c8, absent=["Tier 1 Gate: UNMEASURED"])
    case(9, "push, one leg skipped", 1, ["skipped"], mod(ROWS_GREEN, **{"Tier 1 Engine Shard 1/8": K}), "push")
    case(10, "one leg row missing", 2, ["UNMEASURED", "Tier 1 Engine Shard 2/8: no row"], mod(ROWS_GREEN, **{"Tier 1 Engine Shard 2/8": None}))
    case(11, "one leg in_progress", 2, ["not final"], mod(ROWS_GREEN, **{"Tier 1 Engine Shard 4/8": ("in_progress", None)}))
    case(12, "FAIL beats UNMEASURED", 1, ["failure", "no row", "FAIL ("],
         mod(ROWS_GREEN, **{"Tier 1 Engine Shard 1/8": F, "Tier 1 Engine Shard 2/8": None}))
    case(13, "name-prefix trap: umbrella row failure, shards success", 0, ["PASS"], mod(ROWS_GREEN, **{"Tier 1 Gate": F}),
         absent=["Tier 1 Gate: failure"])
    dup = ROWS_GREEN + [{"id": 1, "name": "Tier 1 Engine Shard 1/8", "status": "completed", "conclusion": "failure"}]
    case(14, "duplicate leg rows: lower id failure, higher id success", 0, ["success", "folded"], dup)
    case(15, "mixed, legs newer: older raw skipped row", 0, ["PASS", "ignored"],
         ROWS_GREEN + [{"id": 5, "name": RAW_E, "status": "completed", "conclusion": "skipped"}])
    case(16, "mixed, raw newer: raw skipped row after the legs", 1, ["(matrix not expanded): skipped"],
         ROWS_GREEN + [{"id": nxt + 5, "name": RAW_E, "status": "completed", "conclusion": "skipped"}])
    case(17, "a raw row reading success", 2, ["never expanded"], mod(ROWS_MG, **{RAW_E: S}), "merge_group")
    case(18, "a group with no row at all", 2, ["neither expanded legs nor the unexpanded job"],
         [r for r in ROWS_GREEN if "rest shard" not in r["name"]])
    # 19: empty groups
    try:
        required_groups(load_workflow_text("jobs:\n  tier1:\n    needs: [edit-gate]\n  edit-gate:\n    name: e\n"))
        okc = False
    except Unmeasured as e:
        okc = "never a pass" in str(e)
    results.append((19, okc))
    print(f"case 19 {'ok  ' if okc else 'FAIL'} empty required set raises Unmeasured")
    rc, lines = verdict([], ROWS_GREEN, "pull_request")
    results.append((19.1, rc == 2 and "UNMEASURED" in "\n".join(lines)))
    print(f"case 19b {'ok  ' if results[-1][1] else 'FAIL'} verdict([]) is rc 2")
    for n, desc, wf, want in [
        (20, "matrix with include", FIXTURE_WF.replace("shard: [1, 2, 3, 4]", "shard: [1]\n        include: []"), "include"),
        (21, "matrix job name without matrix ref", FIXTURE_WF.replace("Tier 1 Engine Shard ${{ matrix.shard }}/8", "Engine"), "does not reference matrix"),
    ]:
        try:
            required_groups(load_workflow_text(wf))
            okc = False
        except Unmeasured as e:
            okc = want in str(e)
        results.append((n, okc))
        print(f"case {n} {'ok  ' if okc else 'FAIL'} {desc}")
    page = lambda ids: json.dumps({"jobs": [{"id": i, "name": f"n{i}", "status": "completed", "conclusion": "success", "extra": 1} for i in ids]})
    try:
        got = parse_stream(page([1, 2]) + "\n" + page([3]))
        okc = [r["id"] for r in got] == [1, 2, 3]
    except Unmeasured:
        okc = False
    results.append((22, okc))
    print(f"case 22 {'ok  ' if okc else 'FAIL'} two concatenated pages parse to their rows")
    results.append((23, real_tree_case()))
    results.append((27, real_tree_typescript_case()))
    results.append((28, print_required_case()))
    selftest_retry(results, groups, S, F)
    bad = [n for n, o in results if not o]
    print(f"{len(results) - len(bad)}/{len(results)} self-test cases passed" + (f"; failing: {bad}" if bad else ""))
    return 1 if bad else 0


def selftest_retry(results, groups, S, F):
    """Cases 24-26: the retry decision. Each case appends a result rather than
    raising, so one failing case does not hide the cases after it."""
    import contextlib
    import io
    import argparse as ap

    def show(n, label, okc, detail=""):
        results.append((label, okc))  # keyed by label so the failing list reads like the output
        head, _, rest = detail.partition("\n")
        print(f"case {label:3} {'ok  ' if okc else 'FAIL'} {head}")
        if not okc and rest:
            print("   " + rest.replace("\n", "\n   "))

    # 24: should_retry over shapes verdict() really produces.
    # rows5 is DERIVED: the six measured rows minus the coverage row, which the
    # gate's read could not see (the pre-creation list itself cannot be fetched now).
    rows5 = [r for r in ROWS_MG_48870423090 if r["name"] != "Tier 1 Shard Coverage"]
    cases24 = [
        (24.1, "24a", "no row for a whole group (case 18 shape)", True, "pull_request",
         [r for r in ROWS_GREEN if "rest shard" not in r["name"]], 2, None),
        (24.2, "24b", "no row for one leg (case 10 shape)", True, "pull_request",
         mod(ROWS_GREEN, **{"Tier 1 Engine Shard 2/8": None}), 2, None),
        (24.3, "24c", "a leg not final (case 11 shape)", True, "pull_request",
         mod(ROWS_GREEN, **{"Tier 1 Engine Shard 4/8": ("in_progress", None)}), 2, None),
        (24.4, "24d", "a failure is not retried (case 3 shape)", False, "pull_request",
         mod(ROWS_GREEN, **{"Tier 1 Engine Shard 3/8": F}), 1, None),
        (24.5, "24e", "a failure beside a missing row is not retried (case 12 shape)", False, "pull_request",
         mod(ROWS_GREEN, **{"Tier 1 Engine Shard 1/8": F, "Tier 1 Engine Shard 2/8": None}), 1, "no row"),
        (24.6, "24f", "a pass is not retried", False, "pull_request", ROWS_GREEN, 0, None),
        (24.7, "24g", "success on a never-expanded matrix is final (case 17 shape)", False, "merge_group",
         mod(ROWS_MG, **{RAW_E: S}), 2, None),
    ]
    for key, label, desc, want, event, rows, rc_want, must_have in cases24:
        rc, lines = verdict(groups, rows, event)
        okc = rc == rc_want and should_retry(rc, lines) == want and (must_have is None or must_have in "\n".join(lines))
        show(key, label, okc, f"should_retry is {want}: {desc}\nwant rc={rc_want} retry={want}; got rc={rc} retry={should_retry(rc, lines)}\n" + "\n".join(lines))
    rc, lines = verdict([], ROWS_GREEN, "pull_request")
    okc = rc == 2 and not should_retry(rc, lines)
    show(24.8, "24h", okc, "should_retry is False: no required groups is configuration, not a lag\n" + "\n".join(lines))

    # 25: the real merge_group shape of run 48870423090.
    rc, lines = verdict(groups, rows5, "merge_group")
    out = "\n".join(lines)
    okc = (rc == 2 and should_retry(rc, lines)
           and "Tier 1 Shard Coverage: no row (neither expanded legs nor the unexpanded job)" in out
           and "2 of 3 required checks ok; 0 failed, 1 unmeasured" in out)
    # the fixture workflow names the coverage job as the real one does; the real
    # tree is pinned by case 23, so this shape depends on it only through names.
    show(25.1, "25a", okc, "run 48870423090 before the coverage row: rc 2, the CI log's summary, retried\n" + out)
    rc, lines = verdict(groups, ROWS_MG_48870423090, "merge_group")
    out = "\n".join(lines)
    okc = rc == 0 and "PASS (3 of 3" in out and not should_retry(rc, lines)
    show(25.2, "25b", okc, "the same run with the coverage row: PASS, not retried\n" + out)

    # 26: the loop itself. Globals are patched and restored in finally.
    def drive(queue, event, jobs_json=None):
        q, sleeps = list(queue), []

        def fake_fetch(repo, run_id):
            return q.pop(0) if len(q) > 1 else q[0]

        saved = (globals()["fetch_jobs"], globals()["load_workflow"], time.sleep)
        globals()["fetch_jobs"] = fake_fetch
        globals()["load_workflow"] = lambda path: load_workflow_text(FIXTURE_WF)
        time.sleep = lambda d: sleeps.append(d)
        buf = io.StringIO()
        try:
            args = ap.Namespace(workflow="<fixture>", jobs_json=jobs_json, repo="o/r", run_id="1",
                                event=event, retries=3, retry_delay=0)
            with contextlib.redirect_stdout(buf):
                rc = run(args)
        finally:
            globals()["fetch_jobs"], globals()["load_workflow"], time.sleep = saved
        text = buf.getvalue()
        return rc, text, text.count("[attempt="), len(sleeps)

    trailer = "UNMEASURED: could not establish the run's shard results"
    try:
        rc, text, heads, sleeps = drive([rows5, ROWS_MG_48870423090], "merge_group")
        okc = (rc == 0 and heads == 2 and "attempt=2/3" in text and "PASS (3 of 3" in text
               and trailer not in text and sleeps == 1)
    except Exception as e:
        okc, rc, text, heads, sleeps = False, None, f"{type(e).__name__}: {e}", None, None
    show(26.1, "26a", okc, f"row appears late: 2 attempts, PASS, one sleep\nrc={rc} attempts={heads} sleeps={sleeps}\n{text}")
    try:
        rc, text, heads, sleeps = drive([rows5], "merge_group")
        okc = rc == 2 and heads == 3 and trailer in text and sleeps == 2
    except Exception as e:
        okc, rc, text, heads, sleeps = False, None, f"{type(e).__name__}: {e}", None, None
    show(26.2, "26b", okc, f"row never appears: 3 attempts, still UNMEASURED\nrc={rc} attempts={heads} sleeps={sleeps}\n{text}")
    try:
        rc, text, heads, sleeps = drive([mod(ROWS_GREEN, **{"Tier 1 Engine Shard 3/8": F})], "pull_request")
        okc = rc == 1 and heads == 1 and sleeps == 0
    except Exception as e:
        okc, rc, text, heads, sleeps = False, None, f"{type(e).__name__}: {e}", None, None
    show(26.3, "26c", okc, f"a failure is not retried or slept on\nrc={rc} attempts={heads} sleeps={sleeps}\n{text}")
    # --jobs-json reads a file, so it never retries: the 5-row exercise relies on it.
    import os
    import tempfile
    fd, path = tempfile.mkstemp(suffix=".json")
    try:
        with os.fdopen(fd, "w") as f:
            json.dump({"jobs": rows5}, f)
        rc, text, heads, sleeps = drive([rows5], "merge_group", jobs_json=path)
        okc = rc == 2 and heads == 1 and sleeps == 0
    except Exception as e:
        okc, rc, text, heads, sleeps = False, None, f"{type(e).__name__}: {e}", None, None
    finally:
        os.unlink(path)
    show(26.4, "26d", okc, f"--jobs-json never retries\nrc={rc} attempts={heads} sleeps={sleeps}\n{text}")


def load_workflow_text(text):
    import yaml
    return yaml.safe_load(text)


def real_tree_case():
    """Structure only, so a routine shard rename does not break the self-test."""
    import os
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".github", "workflows", "tier1-gate.yml")
    try:
        doc = load_workflow(path)
        g = required_groups(doc)
    except Unmeasured as e:
        print(f"case 23 FAIL UNMEASURED: real-tree case could not read the workflow: {e}")
        return False
    ids = [x.job_id for x in g]
    probs = []
    if ids != ["tier1-coverage", "tier1-engine", "tier1-rest",
               "tier1-typescript-postgres", "tier1-typescript-mysql", "tier1-typescript-mssql"]:
        probs.append(f"job ids are {ids}; edit scripts/tier1-verdict.py and this case together")
    for x in g:
        if x.is_matrix and "${{ matrix." not in x.raw_name:
            probs.append(f"{x.job_id}: raw name lacks the matrix reference")
        for leg in x.legs:
            if "${{" in leg or leg in ("Tier 1 Gate", "PR edit gate"):
                probs.append(f"{x.job_id}: bad leg {leg!r}")
    # The property the task is about: the verdict must not rest on needs.*.result.
    steps = ((doc.get("jobs") or {}).get("tier1") or {}).get("steps") or []
    agg = [s for s in steps if s.get("name") == "Aggregate shard results"]
    if len(agg) != 1:
        probs.append("expected exactly one 'Aggregate shard results' step")
    else:
        s = agg[0]
        run_text = s.get("run") or ""
        if "needs." in run_text or "needs." in (s.get("if") or "").replace("needs.edit-gate.outputs.skip", ""):
            probs.append("needs.* is referenced outside env: in the aggregate step")
        for ln in run_text.splitlines():
            if "$NEEDS_" in ln and not ln.lstrip().startswith("echo"):
                probs.append(f"$NEEDS_* used outside an echo line: {ln.strip()!r}")
        if "tier1-verdict.py" not in run_text:
            probs.append("the aggregate step does not run tier1-verdict.py")
    print(f"case 23 {'FAIL' if probs else 'ok  '} real tree: groups {ids}, needs.* diagnostic-only" + "".join(f"\n   {p}" for p in probs))
    return not probs


def print_required_case():
    """Case 28 (cleat#5254, S2): what the Tier 1 edit-gate demands of an already-green head.
    T1 the real tree's set covers every leg of every needed job AND the umbrella; T2 the union
    keeps a job only the PR's copy has; T3 keeps one only the base copy has; T4 an unreadable
    file is UNMEASURED; T5 end to end -- with the set, a head that never ran a TypeScript job is
    NOT skipped, and with no set it is (the hole, pinned); T6 the edit-gate row on merge_group
    is neither required nor able to change the verdict."""
    import contextlib
    import importlib.util
    import io
    import os
    import tempfile
    here = os.path.dirname(os.path.abspath(__file__))
    path = os.path.join(here, "..", ".github", "workflows", "tier1-gate.yml")
    probs = []

    def printed(*paths):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            rc = main(["--print-required", *paths])
        return rc, buf.getvalue()

    try:
        doc = load_workflow(path)
        groups = required_groups(doc)
    except Unmeasured as e:
        print(f"case 28 FAIL UNMEASURED: could not read the workflow: {e}")
        return False
    rc, out = printed(path)
    got = set(out.split("\n")) - {""}
    want = {leg for g in groups for leg in g.legs} | {doc["jobs"]["tier1"]["name"]}
    if rc != 0 or got != want:
        probs.append(f"T1 real tree: rc={rc} missing={sorted(want - got)} extra={sorted(got - want)}")
    for needed in ("Tier 1 Gate -- TypeScript (PostgreSQL)", "Tier 1 Gate -- TypeScript (MySQL)",
                   "Tier 1 Gate -- TypeScript (SQL Server)", "Tier 1 Gate"):
        if needed not in got:
            probs.append(f"T1 {needed!r} is not required")
    if "PR edit gate" in got:
        probs.append("T6 the edit-gate's own name is required")
    with tempfile.TemporaryDirectory() as tmp:
        def write(name, text):
            fp = os.path.join(tmp, name)
            open(fp, "w").write(text)
            return fp
        base = write("base.yml", FIXTURE_WF)
        head = write("head.yml", FIXTURE_WF.replace("  tier1:\n", "  tier1-new:\n    name: Tier 1 New Job\n    runs-on: x\n  tier1:\n")
                     .replace("[tier1-coverage, tier1-engine, tier1-rest, edit-gate]",
                              "[tier1-coverage, tier1-engine, tier1-rest, tier1-new, edit-gate]"))
        dropped = write("dropped.yml", FIXTURE_WF.replace("tier1-rest, ", ""))
        rc, out = printed(base, head)
        if rc != 0 or "Tier 1 New Job" not in out.split("\n") or "Tier 1 Shard Coverage" not in out.split("\n"):
            probs.append(f"T2 union: rc={rc} out={out!r}")
        rc, out = printed(base, dropped)
        if rc != 0 or "Tier 1 Gate -- rest shard 5/8" not in out.split("\n"):
            probs.append(f"T3 a job only the base copy has is dropped: rc={rc} out={out!r}")
        rc, out = printed(base, os.path.join(tmp, "missing.yml"))
        if rc != 2 or "UNMEASURED" not in out:
            probs.append(f"T4 a missing second file: rc={rc} out={out!r}")
        rc, out = printed(write("bad.yml", "jobs: [unterminated"), base)
        if rc != 2 or "UNMEASURED" not in out:
            probs.append(f"T4 an unparseable first file: rc={rc} out={out!r}")
        rc, out = printed(write("nojobs.yml", "name: x\n"))
        if rc != 2:
            probs.append(f"T4 a workflow with no umbrella: rc={rc} out={out!r}")
    spec = importlib.util.spec_from_file_location("pr_edit_already_green", os.path.join(here, "pr-edit-already-green.py"))
    gate = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(gate)
    ts = "Tier 1 Gate -- TypeScript (PostgreSQL)"
    legs = sorted(got - {ts})
    runs = [{"id": 1, "status": "completed", "conclusion": "success", "created_at": "a",
             "jobs": [{"name": n, "conclusion": "success"} for n in legs]}]
    skip, why = gate.verdict(runs, set(), sorted(got))
    if skip or ts not in why:
        probs.append(f"T5 with the required set a head that never ran {ts} must not skip: skip={skip} why={why}")
    skip, why = gate.verdict(runs, set(), ())
    if not skip:
        probs.append("T5 control: with NO required set the same head skips (the pinned hole) -- it did not")
    umb = [{"id": 1, "status": "completed", "conclusion": "success", "created_at": "a",
            "jobs": [{"name": n, "conclusion": "skipped" if n == "Tier 1 Gate" else "success"} for n in sorted(got)]}]
    skip, why = gate.verdict(umb, set(), sorted(got))
    if skip or "Tier 1 Gate" not in why:
        probs.append(f"T5 an umbrella whose only conclusion is skipped must not let the head skip: skip={skip} why={why}")
    mg = [{"id": i, "name": n, "status": "completed", "conclusion": "skipped" if n == "PR edit gate" else "success"}
          for i, n in enumerate(sorted(got | {"PR edit gate"}), 1)]
    rcv, lines = verdict(groups, mg, "merge_group")
    if rcv != 0:
        probs.append(f"T6 a skipped edit-gate row on merge_group changed the verdict: rc={rcv} {lines}")
    print(f"case 28 {'FAIL' if probs else 'ok  '} edit-gate required set: real tree, union, UNMEASURED, S2 end to end" + "".join(f"\n   {p}" for p in probs))
    return not probs


def real_tree_typescript_case():
    """Case 27 (cleat#4185): the real workflow's three literal TypeScript jobs, which are non-matrix
    rows with parentheses in their names. They must be required (a failure fails the verdict), a
    job-level skip must read as a pass on merge_group only, and a missing row must be UNMEASURED."""
    import os
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".github", "workflows", "tier1-gate.yml")
    try:
        groups = required_groups(load_workflow(path))
    except Unmeasured as e:
        print(f"case 27 FAIL UNMEASURED: could not read the workflow: {e}")
        return False
    ts = [g for g in groups if g.job_id.startswith("tier1-typescript-")]
    probs = []
    if sorted(g.job_id for g in ts) != ["tier1-typescript-mssql", "tier1-typescript-mysql", "tier1-typescript-postgres"]:
        probs.append(f"the TypeScript groups are {[g.job_id for g in ts]}")
    for g in ts:
        if g.is_matrix or len(g.legs) != 1 or "${{" in g.legs[0]:
            probs.append(f"{g.job_id}: expected one literal non-matrix row, got {g.legs}")
    if probs:
        print("case 27 FAIL real tree:" + "".join(f"\n   {p}" for p in probs))
        return False

    def rows_for(conclusion, drop=None, only=None):
        rows, i = [], 1
        for g in groups:
            for leg in g.legs:
                if (only and g.job_id not in only) or g.job_id == drop:
                    continue
                rows.append({"id": i, "name": leg, "status": "completed", "conclusion": conclusion})
                i += 1
        return rows

    def expect(label, rc_want, rows, event, text):
        rc, lines = verdict(groups, rows, event)
        out = "\n".join(lines)
        if rc != rc_want or text not in out:
            probs.append(f"{label}: want rc={rc_want} with [{text}], got rc={rc}: {out}")

    expect("all success", 0, rows_for("success"), "pull_request", "PASS")
    ts_ids = {g.job_id for g in ts}
    broken = rows_for("success")
    for r in broken:
        if r["name"] == ts[0].legs[0]:
            r["conclusion"] = "failure"
    expect("one TypeScript job failed", 1, broken, "pull_request", ts[0].legs[0] + ": failure")
    expect("TypeScript jobs skipped on a pull_request", 1, rows_for("skipped", only=ts_ids), "pull_request", "skipped")
    merged = [dict(r, conclusion="skipped") if r["name"] in {g.legs[0] for g in ts} else r for r in rows_for("success")]
    expect("TypeScript jobs skipped on merge_group", 0, merged, "merge_group", "PASS")
    expect("a TypeScript job with no row", 2, rows_for("success", drop=ts[0].job_id), "pull_request", "no row")
    print(f"case 27 {'FAIL' if probs else 'ok  '} real tree: the three TypeScript jobs are required, literal, and judged like the others" + "".join(f"\n   {p}" for p in probs))
    return not probs


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--self-test", action="store_true")
    ap.add_argument("--print-required", nargs="+", metavar="WORKFLOW",
                    help="print the job names an edit-gate must require, the union over every file given (cleat#5254)")
    ap.add_argument("--workflow", default=".github/workflows/tier1-gate.yml")
    ap.add_argument("--event")
    ap.add_argument("--repo")
    ap.add_argument("--run-id")
    ap.add_argument("--jobs-json")
    ap.add_argument("--retries", type=int, default=3)
    ap.add_argument("--retry-delay", type=float, default=5)
    a = ap.parse_args(argv)
    if a.self_test:
        try:
            return selftest()
        except Exception as e:  # a case that cannot establish its input is a failing case
            print(f"FAIL: self-test could not run: {type(e).__name__}: {e}")
            return 1
    if a.print_required:
        try:
            return print_required(a.print_required)
        except Unmeasured as e:
            return unmeasured_exit(str(e))
    if not a.event or not (a.jobs_json or (a.repo and a.run_id)):
        return unmeasured_exit("--event and (--repo and --run-id, or --jobs-json) are required")
    return run(a)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
