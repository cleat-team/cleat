#!/usr/bin/env python3
"""CI path groups: the one table that says which per-PR heavy jobs a change can affect.

WHAT THIS IS FOR. The heavy per-PR jobs (multi-db shards, crash, fuzz, the
scenarios, documented examples, the setup-wasmtime e2e, the release dry run, and
the TypeScript suite on three dialects) run only when a change can affect them. They now each run a `Path classifier` step first and
gate every later step on its verdict. A gated job STILL RUNS AND REPORTS
SUCCESS with its steps skipped -- a required context must report on every PR and
merge_group, and a job-level skip reports `skipped`, which leaves a PR
un-mergeable (cleat#3958). The breadth moves to `.github/workflows/full-matrix.yml`,
which runs every 4 hours against develop and is generated from the same job
definitions by `--write`.

MODES
  classify   decide one job's group from the changed paths (runs in the job)
  shards     read the shard markers a summary downloaded (runs in a summary)
  --write    regenerate full-matrix.yml
  --check    drift (a), wiring (b), mirror coverage (c)   (runs in Lint)
  --self-test

EXIT STATUSES (CLAUDE.md: "I could not look" must not collide with "nothing
affected")
  classify:  0 classified (including "not affected")
             2 UNMEASURED -- could not tell; `run=true` is still written
             1 usage error
  shards:    0 read; 1 the shards disagree; 2 unreadable
  --check:   0 clean; 1 a finding; 2 UNMEASURED (a source is missing/unparsable)
  --self-test: 0 / 1

FAIL OPEN. Every consumer compares `steps.ci_paths.outputs.run != 'false'`, so an
unset output, a crashed classifier or a failed fetch RUNS the job. Only a
positive `false` skips.

TRUST (cleat#5254). The classifier a gated job runs is read from the BASE commit
(BASE_SHA: the pull_request base, or the merge_group base), never from the PR's own
merge commit, so a PR cannot choose its own verdict by editing it. An empty BASE_SHA
(schedule, workflow_dispatch, push) runs every step. The self-test executes the real
CLASSIFIER_RUN text against a throwaway origin to prove it.

Python 3.9 compatible (the runner image and the dev laptops differ). The stdlib
only, except `--write`, `--check` and `--self-test`, which import PyYAML lazily.
"""
from __future__ import annotations

import argparse
import copy
import json
import os
import re
import secrets
import subprocess
import sys
import tempfile
from typing import Dict, FrozenSet, Iterable, List, Optional, Set, Tuple

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
WF_DIR = os.path.join(REPO_ROOT, ".github", "workflows")
REQUIRED_CHECKS = os.path.join(REPO_ROOT, ".github", "required-checks.txt")
FULL_MATRIX = os.path.join(WF_DIR, "full-matrix.yml")
SELF = "scripts/ci-path-groups.py"

# ----------------------------------------------------------------------------
# The table. Everything a human edits is in this section.
# ----------------------------------------------------------------------------

GROUPS = ["multidb", "crash", "fuzz", "scenarios", "examples", "wasmtime_e2e", "release", "typescript"]
ALL: FrozenSet[str] = frozenset(GROUPS)
NONE: FrozenSet[str] = frozenset()

# The label that forces every gated job to run on the next synchronize/reopen.
# (`labeled` is not a trigger type of ci.yml, so it takes effect on the next push.)
FORCE_LABEL = "ci-full-matrix"

# How the pull_request diff is taken. The PR's changed paths are the merge
# commit's first-parent diff (what chaos.yml:78-101 does). PR_DEEPEN fetches that
# many more commits first; the shipped value is 0.
PR_DIFF_FROM = "{rev}^1"
PR_DEEPEN = 0

# group -> the jobs that classify (workflow file, job id).
GROUP_JOBS: Dict[str, List[Tuple[str, str]]] = {
    "multidb": [
        ("multi-db-ci.yml", "test-mysql"),
        ("multi-db-ci.yml", "test-mssql"),
        ("multi-db-ci.yml", "test-plugin-migrations"),
        ("multi-db-ci.yml", "contract-suite"),
    ],
    "crash": [
        ("ci.yml", "test-go-crash"),
        ("multi-db-ci.yml", "crash-shutdown-dialects"),
    ],
    "fuzz": [("ci.yml", "fuzz")],
    "scenarios": [
        ("ci.yml", "integration-hub-scenario"),
        ("ci.yml", "integration-hub-tenant-sandbox-scenario"),
        ("ci.yml", "order-lifecycle-dbos-pair-scenario"),
        ("ci.yml", "integration-hub-dbos-pair-scenario"),
        ("ci.yml", "b2b-saas-control-plane-dbos-pair-scenario"),
        ("ci.yml", "b2b-saas-control-plane-scenario"),
        ("ci.yml", "ai-agent-platform-scenario"),
    ],
    "examples": [("ci.yml", "build-documented-examples")],
    "wasmtime_e2e": [("ci.yml", "setup-wasmtime-e2e")],
    "release": [("ci.yml", "release-dryrun")],
    # The TypeScript suite on all three dialects (cleat#4181). Its three jobs are
    # DECLARED required contexts in tiers.yaml (declared 2026-12-18; the owner's
    # branch-protection change that makes them live is outstanding), so they have to
    # report on every pull request and merge-queue entry; a workflow-level `paths:`
    # filter made that impossible (why csharp-tier2.yml, which keeps its filter, is
    # still not required). The suite costs ~60 runner-min a PR, so relevance is
    # decided here instead.
    "typescript": [
        ("typescript-tier2.yml", "typescript-tier2"),
        ("typescript-tier2.yml", "typescript-tier2-mysql"),
        ("typescript-tier2.yml", "typescript-tier2-mssql"),
    ],
}

# summary (workflow, job) -> (shard job, marker kind). A summary does not
# classify: it follows what its shards decided, from the markers they upload.
SHARDED: Dict[Tuple[str, str], Tuple[str, str]] = {
    ("multi-db-ci.yml", "test-mysql-summary"): ("test-mysql", "mysql"),
    ("multi-db-ci.yml", "test-mssql-summary"): ("test-mssql", "mssql"),
    ("ci.yml", "test-go-crash-summary"): ("test-go-crash", "crash"),
}

# Never gated: they must gate every change, or they are the edit-gate itself.
KEEP_ALWAYS: Dict[str, List[str]] = {
    "ci.yml": [
        "edit-gate", "lint", "lint-go", "vulncheck", "build", "test-go",
        "test-go-commands", "test-go-commands-summary", "order-lifecycle-scenario",
        "test-python", "test-java", "test-web", "test-rust", "cluster-tests",
        "benchmarks",
    ],
    "multi-db-ci.yml": ["edit-gate"],
}

# Jobs mirrored into full-matrix.yml that are NOT gated per PR (their own
# workflows are still path-filtered at workflow level). typescript-tier2.yml's
# three jobs left this set on 2026-12-18 (cleat#4181): their pull_request
# `paths:` filter is gone and they are in GROUP_JOBS["typescript"] instead.
MIRROR_ONLY: List[Tuple[str, str]] = [
    ("csharp-tier2.yml", "csharp-tier2"),
    ("csharp-tier2.yml", "csharp-tier2-arm64"),
]
MIRROR_SOURCES = ["ci.yml", "multi-db-ci.yml", "typescript-tier2.yml", "csharp-tier2.yml"]
ALLOWED_ON_KEYS = {"schedule", "workflow_dispatch"}
MIRROR_PREFIX = "Full matrix: "

# Workflow files that something OUTSIDE .github/workflows (and outside the docs)
# reads: a Go test, a manifest, a packaging file. Editing one can change what a
# gated job runs, so each maps to ALL. Re-derive with the scan in the PR body:
#   git grep -hoE '\.github/workflows/[A-Za-z0-9_.-]+' -- ':!.github/workflows' ':!docs' ':!*.md'
READ_WORKFLOWS = [
    "branch-naming.yml", "chaos.yml", "closing-reference-check.yml", "coverage.yml",
    "csharp-tier2.yml", "develop-image.yml", "e2e-cross-language.yml", "engine-race.yml",
    "openapi-client.yml", "plugin-harness-ci.yml", "release-image-dryrun-arm64.yml",
    "release-smoke.yml", "release.yml", "soak.yml", "stream-trailer-check.yml",
    "tier1-gate.yml", "tier1-push-failure-notifier.yml", "tier2-gate.yml", "tla.yml",
]

DOC_PATTERNS = [
    "docs/**", "*.md", "changelog.d/**", "IMPROVEMENT-PLAN.d/**", "rfcs/**",
    "skills/**", "specs/**", "LICENSE*", "NOTICE", ".github/ISSUE_TEMPLATE/**",
    ".github/PULL_REQUEST_TEMPLATE.md", ".github/CODEOWNERS",
]

# (patterns, groups, why). First match wins. `*` is one segment, `**` any depth.
RULES: List[Tuple[List[str], FrozenSet[str], str]] = [
    ([".github/workflows/ci.yml", ".github/workflows/multi-db-ci.yml",
      "scripts/ci-path-groups.py", ".github/actions/**"], ALL,
     "these define the jobs"),
    ([".github/workflows/full-matrix.yml"], NONE,
     "generated; --check drift-checks it in Lint"),
    ([".github/workflows/typescript-tier2.yml"], frozenset({"typescript", "examples"}),
     "it is the TypeScript suite, and build-documented-examples.sh asserts its wiring"),
    # The example is what the suite's harness builds and runs. It fed the
    # `examples` group alone while the workflow was path-filtered; the other six
    # groups had no consumer of it (grep, 2026-12-18: the TS jobs' node harness,
    # build-documented-examples' wiring rows, the quick-start doc and
    # typescript_dialect_jobs_test.go, which runs in the TS jobs), so they are
    # pure cost on a change that only moves this example.
    (["examples/ts-workflow/**"], frozenset({"typescript", "examples"}),
     "the TypeScript suite's harness builds and runs this example; build-documented-examples asserts its wiring"),
    (["README.md", "LICENSE"], frozenset({"release"}),
     ".goreleaser.yml packages both; Release Dry Run is the only per-PR job that reads them"),
    ([".github/workflows/" + f for f in READ_WORKFLOWS], ALL,
     "a test or manifest outside .github/workflows reads this file"),
    ([".github/workflows/**"], NONE,
     "defines no job these groups run"),
    (["docs/tutorials/python-quick-start.md"], frozenset({"examples"}),
     "check-python-quick-start-outside-checkout.sh builds this page's hello.py in build-documented-examples"),
    (DOC_PATTERNS, NONE,
     "docs; engine and migration tests that read them also run ungated in Tier 1 / Tier 2"),
]
CATCH_ALL = "catch-all: not in the narrowing table"


def _glob_to_re(pat: str) -> "re.Pattern[str]":
    out = []
    i = 0
    while i < len(pat):
        c = pat[i]
        if pat.startswith("**/", i):
            out.append("(?:.*/)?")
            i += 3
        elif pat.startswith("**", i):
            out.append(".*")
            i += 2
        elif c == "*":
            out.append("[^/]*")
            i += 1
        elif c == "?":
            out.append("[^/]")
            i += 1
        else:
            out.append(re.escape(c))
            i += 1
    return re.compile("^" + "".join(out) + "$")


_COMPILED = [([_glob_to_re(p) for p in pats], groups, why) for pats, groups, why in RULES]


def match_rule(path: str, compiled=None) -> Tuple[Optional[int], FrozenSet[str], str]:
    """(rule number, groups, why). No match -> (None, ALL, CATCH_ALL)."""
    for n, (res, groups, why) in enumerate(compiled or _COMPILED, 1):
        if any(r.match(path) for r in res):
            return n, groups, why
    return None, ALL, CATCH_ALL


# ----------------------------------------------------------------------------
# Output helpers
# ----------------------------------------------------------------------------

_CTRL = re.compile(r"[\x00-\x1f\x7f]")


def esc(s: str) -> str:
    """Make a string safe for a log line and for a GITHUB_OUTPUT value."""
    s = s.replace("\\", "\\\\")
    s = _CTRL.sub(lambda m: "\\x%02x" % ord(m.group(0)), s)
    return s


def write_output(path: Optional[str], verdict: str, run: bool) -> None:
    """verdict in the delimiter form, then run LAST (a later key wins)."""
    if not path:
        return
    v = esc(verdict)[:300]
    delim = "CI_PATHS_" + secrets.token_hex(16)
    assert delim not in v
    with open(path, "a", encoding="utf-8") as f:
        f.write("verdict<<%s\n%s\n%s\n" % (delim, v, delim))
        f.write("run=%s\n" % ("true" if run else "false"))


def parse_github_output(text: str) -> Dict[str, List[str]]:
    """A GitHub-style reader: `k=v` lines and the `k<<D` ... `D` form. Keys repeat."""
    res: Dict[str, List[str]] = {}
    lines = text.split("\n")
    i = 0
    while i < len(lines):
        ln = lines[i]
        m = re.match(r"^([^=<]+)<<(.+)$", ln)
        if m:
            key, d = m.group(1), m.group(2)
            j = i + 1
            val = []
            while j < len(lines) and lines[j] != d:
                val.append(lines[j])
                j += 1
            res.setdefault(key, []).append("\n".join(val))
            i = j + 1
            continue
        m = re.match(r"^([^=]+)=(.*)$", ln)
        if m:
            res.setdefault(m.group(1), []).append(m.group(2))
        i += 1
    return res


# ----------------------------------------------------------------------------
# classify
# ----------------------------------------------------------------------------

class Unmeasured(Exception):
    pass


def _git(repo: str, *args: str, check: bool = True) -> bytes:
    p = subprocess.run(["git", "-C", repo] + list(args), stdout=subprocess.PIPE,
                       stderr=subprocess.PIPE)
    if check and p.returncode != 0:
        raise Unmeasured("git %s failed: %s" % (" ".join(args[:2]),
                                               p.stderr.decode("utf-8", "replace").strip()[:120]))
    return p.stdout


def _split_z(b: bytes) -> List[str]:
    try:
        return [x.decode("utf-8") for x in b.split(b"\0") if x]
    except UnicodeDecodeError:
        raise Unmeasured("a changed path is not valid UTF-8")


def read_files_arg(path: str) -> List[str]:
    try:
        raw = open(path, "rb").read()
    except OSError as e:
        raise Unmeasured("cannot read --files %s: %s" % (path, e.strerror))
    try:
        txt = raw.decode("utf-8")
    except UnicodeDecodeError:
        raise Unmeasured("--files %s is not UTF-8" % path)
    if "\0" in txt:
        return [x for x in txt.split("\0") if x]
    return [x for x in txt.split("\n") if x]


def pr_changed_paths(repo: str, rev: str) -> List[str]:
    parents = _git(repo, "rev-list", "--parents", "-n1", rev).decode().split()
    if len(parents) != 3:
        raise Unmeasured("%s has %d parent(s), not the two of a pull_request merge ref"
                         % (rev[:12], max(len(parents) - 1, 0)))
    if PR_DEEPEN:
        _git(repo, "fetch", "--no-tags", "--deepen=%d" % PR_DEEPEN, "--filter=blob:none",
             "origin", rev, check=False)
    return _split_z(_git(repo, "diff", "-z", "--no-renames", "--name-only",
                         PR_DIFF_FROM.format(rev=rev), rev))


def merge_group_changed_paths(repo: str, rev: str, payload: dict) -> List[str]:
    base = (payload.get("merge_group") or {}).get("base_sha")
    if not base:
        raise Unmeasured("merge_group.base_sha is missing from the event payload")
    _git(repo, "fetch", "--no-tags", "--depth=1", "--filter=blob:none", "origin", base)
    return _split_z(_git(repo, "diff", "-z", "--no-renames", "--name-only", base, rev))


def ambiguous_entry(p: str) -> Optional[str]:
    if p.startswith("/"):
        return "absolute path"
    if ".." in p.split("/"):
        return "a '..' segment"
    if _CTRL.search(p):
        return "a control character"
    return None


def classify_paths(group: str, paths: List[str], compiled=None) -> Tuple[bool, str, List[str]]:
    """(run, verdict, per-path table rows)."""
    rows = []
    first_hit = None
    for p in paths:
        n, groups, why = match_rule(p, compiled)
        rule = "rule %d" % n if n else "catch-all"
        hit = group in groups
        rows.append("  %-3s %s <- %s (%s)" % ("RUN" if hit else "-", esc(p), rule, why))
        if hit and first_hit is None:
            first_hit = (p, rule, why)
    if first_hit:
        p, rule, why = first_hit
        if rule == "catch-all":
            return True, "%s: %s is not in the narrowing table -- runs" % (CATCH_ALL.split(":")[0], p), rows
        return True, "%s maps to group %s via %s -- runs" % (p, group, rule), rows
    sample = ", ".join(paths[:3]) + (" ..." if len(paths) > 3 else "")
    return False, "not affected: group %s, %d path(s) (%s) -- steps skipped" % (group, len(paths), sample), rows


def classify(args) -> int:
    group = os.environ.get("CI_PATH_GROUP", "")
    if group not in GROUPS:
        print("usage: CI_PATH_GROUP must be one of %s (got %r)" % (",".join(GROUPS), group), file=sys.stderr)
        return 1
    event = os.environ.get("GITHUB_EVENT_NAME") or ("pull_request" if args.files else "")
    out = args.github_output
    payload: dict = {}
    ep = os.environ.get("GITHUB_EVENT_PATH")
    if ep:
        try:
            payload = json.load(open(ep, encoding="utf-8"))
        except (OSError, ValueError):
            payload = {}
        if not isinstance(payload, dict):
            payload = {}

    def finish(run: bool, verdict: str, rc: int, rows: Iterable[str] = ()) -> int:
        for r in rows:
            print(r)
        print("verdict: " + esc(verdict))
        write_output(out, verdict, run)
        return rc

    if event not in ("pull_request", "merge_group"):
        return finish(True, "event %s: not path-gated -- runs" % (event or "unknown"), 0)
    labels = [l.get("name") for l in ((payload.get("pull_request") or {}).get("labels") or [])
              if isinstance(l, dict)]
    if FORCE_LABEL in labels:
        return finish(True, "label %s: forced -- runs" % FORCE_LABEL, 0)
    try:
        if args.files:
            paths = read_files_arg(args.files)
        else:
            rev = args.rev
            repo = args.repo
            if event == "pull_request":
                paths = pr_changed_paths(repo, rev)
            else:
                paths = merge_group_changed_paths(repo, rev, payload)
        if not paths:
            raise Unmeasured("the changed-path list is empty on %s" % event)
        for p in paths:
            why = ambiguous_entry(p)
            if why:
                raise Unmeasured("a changed path has %s: %s" % (why, esc(p)[:80]))
    except Unmeasured as e:
        return finish(True, "UNMEASURED: %s -- runs" % e, 2)
    run, verdict, rows = classify_paths(group, paths)
    return finish(run, verdict, 0, rows)


# ----------------------------------------------------------------------------
# shards: what a summary does with its shards' markers
# ----------------------------------------------------------------------------

def shards(args) -> int:
    d = args.dir
    if not os.path.isdir(d):
        print("::error::shards: %s is not a directory" % d)
        return 2
    ran, skipped, totals, verdicts = 0, 0, set(), []
    for root, _dirs, files in os.walk(d):
        for f in files:
            p = os.path.join(root, f)
            if f == "shard-id.txt":
                ran += 1
            elif f == "classifier-skip.txt":
                try:
                    lines = open(p, encoding="utf-8").read().split("\n")
                    kind, shard, total, word = lines[0].split()
                    assert word == "skipped"
                    totals.add(int(total))
                    verdicts.append("shard %s: %s" % (shard, lines[1] if len(lines) > 1 else ""))
                except (OSError, ValueError, AssertionError, IndexError):
                    print("::error::shards: unreadable marker %s" % p)
                    return 2
                skipped += 1
    if skipped == 0:
        _emit(args.github_output, "mode", "ran")
        print("shards: no classifier markers -- the shards ran (%d shard-id.txt)" % ran)
        return 0
    if ran or len(totals) != 1 or skipped != next(iter(totals)):
        print("::error::the shards disagree about the path verdict: %d ran, %d skipped "
              "(totals %s) -- Re-run all jobs (re-running only the failed jobs keeps the same shard markers)" % (ran, skipped, sorted(totals)))
        return 1
    _emit(args.github_output, "mode", "skipped")
    print("shards: every shard was skipped by the path classifier (%d of %d)" % (skipped, skipped))
    for v in sorted(verdicts):
        print("  " + esc(v))
    return 0


def _emit(path: Optional[str], k: str, v: str) -> None:
    if path:
        with open(path, "a", encoding="utf-8") as f:
            f.write("%s=%s\n" % (k, v))


# ----------------------------------------------------------------------------
# Canonical step text, shared by the rewrite, the generator and --check (b)
# ----------------------------------------------------------------------------

BASE_SHA_EXPR = "${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}"

# cleat#5254: THE SCRIPT COMES FROM THE BASE COMMIT, NEVER FROM THE PR. Until then this step
# fetched $GITHUB_SHA (the PR's own merge commit) and ran the classifier it found there, so a PR
# that edited the classifier chose its own verdict -- the `ALL` rule for an edit to the classifier
# lives inside the file that edit replaces. The changed paths are DATA and still come from
# $GITHUB_SHA (classify diffs it against its parent). On merge_group BASE_SHA is the queue's base
# commit, the field merge_group_changed_paths already reads; with entries ahead of it that is the
# commit that will be on the base branch before this entry lands, which is the same trust.
# There is deliberately NO fallback to $GITHUB_SHA when BASE_SHA is empty: that fallback is the hole.
CLASSIFIER_RUN = '''\
# cleat CI path gate (scripts/ci-path-groups.py). run=false skips every
# step below and the job still reports success; full-matrix.yml runs
# this job every 4 hours on develop. Nothing here can fail the job:
# any fault leaves run unset or true, and every step below compares
# with != 'false', so it RUNS (fail open). The classifier is read from
# BASE_SHA, the base branch, and never from the PR (cleat#5254); an edit
# to it takes effect after it merges, and its own PR runs everything.
if [ -z "${BASE_SHA:-}" ]; then
  case "$GITHUB_EVENT_NAME" in
    pull_request|merge_group) echo "::warning::no base commit in this $GITHUB_EVENT_NAME event -- every step below runs" ;;
    *) echo "event $GITHUB_EVENT_NAME has no base commit -- every step below runs" ;;
  esac
  exit 0
fi
d="$RUNNER_TEMP/ci-path-classifier"
git init -q "$d" \\
  && git -C "$d" remote add origin "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY" \\
  && git -C "$d" fetch -q --no-tags --depth=2 --filter=blob:none origin "$GITHUB_SHA" \\
  && git -C "$d" fetch -q --no-tags --depth=1 --filter=blob:none origin "$BASE_SHA" \\
  && git -C "$d" show "$BASE_SHA:scripts/ci-path-groups.py" > "$d.py" \\
  && python3 "$d.py" classify --repo "$d" --rev "$GITHUB_SHA" \\
       --github-output "$GITHUB_OUTPUT" \\
  || echo "::warning::path classifier exited $? -- every step below runs"
'''

# The text this step had before cleat#5254, kept ONLY as a self-test fixture: it is the known-positive
# that shows the executed fixtures below can see the hole. --check never accepts it.
_PRE_5254_RUN = '''\
# cleat CI path gate (scripts/ci-path-groups.py). run=false skips every
# step below and the job still reports success; full-matrix.yml runs
# this job every 4 hours on develop. Nothing here can fail the job:
# any fault leaves run unset or true, and every step below compares
# with != 'false', so it RUNS (fail open).
d="$RUNNER_TEMP/ci-path-classifier"
git init -q "$d" \\
  && git -C "$d" remote add origin "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY" \\
  && git -C "$d" fetch -q --no-tags --depth=2 --filter=blob:none origin "$GITHUB_SHA" \\
  && git -C "$d" show FETCH_HEAD:scripts/ci-path-groups.py > "$d.py" \\
  && python3 "$d.py" classify --repo "$d" --rev "$GITHUB_SHA" \\
       --github-output "$GITHUB_OUTPUT" \\
  || echo "::warning::path classifier exited $? -- every step below runs"
'''

# cleat#5254: the summary's shards verdict script comes from BASE_SHA, the base branch,
# never from the PR. Until then this step ran the PR's own scripts/ci-path-groups.py, and a
# PR copy that printed mode=skipped would skip every step below (the every-test-on-one-shard
# check, the Skip budget steps and the multi-db summary checks) while the job reported success.
# There is deliberately NO fallback to the PR copy when BASE_SHA is empty: an unset mode
# already reads as "not skipped", so the gated steps run (fail open).
SHARDS_RUN = '''\
# cleat#5254: the shards verdict script is read from BASE_SHA, the base branch, never
# from the PR; any fault leaves mode unset and the summary steps below run (fail open).
if [ -z "${BASE_SHA:-}" ]; then
  echo "::warning::no base commit in this $GITHUB_EVENT_NAME event -- the summary steps below run"
  exit 0
fi
d="$RUNNER_TEMP/ci-path-shards"
git init -q "$d" \\
  && git -C "$d" remote add origin "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY" \\
  && git -C "$d" fetch -q --no-tags --depth=1 --filter=blob:none origin "$BASE_SHA" \\
  && git -C "$d" show "$BASE_SHA:scripts/ci-path-groups.py" > "$d.py" \\
  && python3 "$d.py" shards shards --github-output "$GITHUB_OUTPUT" \\
  || echo "::warning::shards script exited $? -- the summary steps below run"
'''
EDIT_SKIP_TRUE = "needs.edit-gate.outputs.skip == 'true'"
EDIT_SKIP_NOT = "needs.edit-gate.outputs.skip != 'true'"
RUN_NOT_FALSE = "steps.ci_paths.outputs.run != 'false'"
MODE_NOT_SKIPPED = "steps.shard_paths.outputs.mode != 'skipped'"
MARKER_STEP = "Path classifier skip marker"
UPLOAD_STEP = "Upload this shard's report"
MARKER_PATH = "classifier-skip.txt"


def marker_run(kind: str) -> str:
    return ("printf '%s %s %s skipped\\n%s\\n' '" + kind +
            "' '${{ matrix.shard }}' '${{ strategy.job-total }}' \"$VERDICT\" > classifier-skip.txt")


def strip_expr(s: str) -> str:
    s = str(s).strip()
    m = re.match(r"^\$\{\{(.*)\}\}$", s, re.S)
    return m.group(1).strip() if m else s


# ----------------------------------------------------------------------------
# Loading workflows (PyYAML, lazily)
# ----------------------------------------------------------------------------

def _yaml():
    try:
        import yaml  # type: ignore
    except ImportError:
        raise Unmeasured("PyYAML is not installed")
    return yaml


def load_wf(name: str, root: Optional[str] = None) -> dict:
    yaml = _yaml()
    p = os.path.join(root or WF_DIR, name)
    try:
        with open(p, encoding="utf-8") as f:
            d = yaml.safe_load(f)
    except OSError as e:
        raise Unmeasured("cannot read %s: %s" % (p, e.strerror))
    except Exception as e:  # yaml.YAMLError
        raise Unmeasured("cannot parse %s: %s" % (p, str(e)[:100]))
    if not isinstance(d, dict) or "jobs" not in d:
        raise Unmeasured("%s has no jobs" % p)
    return d


def normalise(d: dict) -> dict:
    d = dict(d)
    if True in d:
        d["on"] = d.pop(True)
    return d


# ----------------------------------------------------------------------------
# The full-matrix generator
# ----------------------------------------------------------------------------

def mirrored_ids() -> List[Tuple[str, str]]:
    out: List[Tuple[str, str]] = []
    for g in GROUPS:
        out += GROUP_JOBS[g]
    out += list(SHARDED.keys())
    out += MIRROR_ONLY
    return out


def _replace_strings(o, fn):
    if isinstance(o, str):
        return fn(o)
    if isinstance(o, list):
        return [_replace_strings(x, fn) for x in o]
    if isinstance(o, dict):
        return {k: _replace_strings(v, fn) for k, v in o.items()}
    return o


def mirror_job(wf: dict, job_id: str) -> dict:
    job = copy.deepcopy(wf["jobs"][job_id])
    job["name"] = MIRROR_PREFIX + str(job.get("name", job_id))
    wf_env = wf.get("env")
    if wf_env:
        merged = dict(wf_env)
        merged.update(job.get("env") or {})
        job["env"] = merged
    needs = job.get("needs")
    if needs is not None:
        lst = [needs] if isinstance(needs, str) else list(needs)
        lst = [n for n in lst if n != "edit-gate"]
        if lst:
            job["needs"] = lst
        else:
            del job["needs"]
    if "if" in job:
        folded = fold_if(job["if"])
        if folded is None:
            del job["if"]
        else:
            job["if"] = folded
    kept = []
    for st in job.get("steps") or []:
        if "if" in st:
            folded = fold_if(st["if"])
            if folded == DROP_STEP:
                continue  # the edit-gate sentinel: it can never run here
            if folded is None:
                del st["if"]
            else:
                st["if"] = folded
        kept.append(st)
    if "steps" in job:
        job["steps"] = kept
    return _replace_strings(job, lambda s: s.replace("needs.edit-gate.outputs.skip", "'false'"))


DROP_STEP = "<drop-step>"


def fold_if(val):
    """Constant-fold the edit-gate comparisons. There is no edit-gate in full-matrix.yml, so
    `skip != 'true'` is always true and `skip == 'true'` always false. actionlint rejects an `if`
    that is a constant expression, and a `true && X` is noise: fold it away.
    Returns the new `if` (str), None (no `if` needed), or DROP_STEP (the step can never run)."""
    if not isinstance(val, str):
        return val
    wrapped = val.strip().startswith("${{")
    e = strip_expr(val)
    if re.search(r"(?<![\w-])(?:true|false)(?![\w-])", re.sub(r"'[^']*'", "''", e)):
        raise Unmeasured("fold_if: a bare true/false literal in %r would be folded away" % e)
    e = e.replace("needs.edit-gate.outputs.skip != 'true'", "true")
    e = e.replace("needs.edit-gate.outputs.skip == 'true'", "false")
    prev = None
    while prev != e:
        prev = e
        e = re.sub(r"\(\s*(true|false)\s*\)", r"\1", e)
        e = re.sub(r"\btrue\s*&&\s*", "", e)
        e = re.sub(r"\s*&&\s*true\b", "", e)
        e = re.sub(r"\(\s*([^()&|]*?)\s*\)$", lambda m: m.group(1), e) if re.fullmatch(r"\(\s*[^()]*\)", e) else e
        e = e.strip()
    if e == "true":
        return None
    if e == "false":
        return DROP_STEP
    return "${{ %s }}" % e if wrapped else e


def generate_dict(root: Optional[str] = None) -> dict:
    wfs = {n: load_wf(n, root) for n in MIRROR_SOURCES}
    jobs: Dict[str, dict] = {}
    for wfname, jid in mirrored_ids():
        if wfname not in wfs or jid not in wfs[wfname]["jobs"]:
            raise Unmeasured("%s has no job %s" % (wfname, jid))
        if jid in jobs:
            raise Unmeasured("job id %s is mirrored from two workflows" % jid)
        jobs[jid] = mirror_job(wfs[wfname], jid)
    on: dict = {"schedule": [{"cron": "0 */4 * * *"}], "workflow_dispatch": {}}
    for extra in EXTRA_ON:
        on[extra] = EXTRA_ON[extra]
    return {
        "name": "Full Matrix",
        "on": on,
        "concurrency": {"group": "${{ github.workflow }}-${{ github.run_id }}",
                        "cancel-in-progress": False},
        "permissions": {"contents": "read", "actions": "read"},
        "jobs": jobs,
    }


# Scaffold hook (evidence branch only): extra `on:` triggers.
EXTRA_ON: Dict[str, object] = {}


def render(d: dict) -> str:
    yaml = _yaml()

    class Dumper(yaml.SafeDumper):
        pass

    def str_rep(dumper, data):
        if "\n" in data:
            return dumper.represent_scalar("tag:yaml.org,2002:str", data, style="|")
        return dumper.represent_scalar("tag:yaml.org,2002:str", data)

    Dumper.add_representer(str, str_rep)
    Dumper.ignore_aliases = lambda self, data: True  # type: ignore
    head = ["# GENERATED by scripts/ci-path-groups.py --write -- DO NOT EDIT.",
            "# Lint runs `scripts/ci-path-groups.py --check`, which fails if this file and its",
            "# sources diverge: edit the source job, then re-run --write.",
            "#",
            "# This runs every 4 hours against develop's head, and on workflow_dispatch.",
            "# NOT A REQUIRED CHECK: Full Matrix",
            "# It has no pull_request, push or merge_group trigger, and it is the breadth the",
            "# per-PR path classifier skips on a narrow change.",
            "#",
            "# Each job is a copy of a source job, with exactly these changes:",
            "#   1. its name is prefixed 'Full matrix: ';",
            "#   2. the source workflow's top-level env is merged under the job's env;",
            "#   3. permissions are this file's top level (contents/actions: read);",
            "#   4. `edit-gate` is dropped from needs; every `needs.edit-gate.outputs.skip`",
            "#      comparison is constant-folded (!= 'true' -> true, == 'true' -> false),",
            "#      so the edit-gate sentinel step, which can never run here, is dropped.",
            "#",
            "# job <- source:"]
    for wfname, jid in mirrored_ids():
        head.append("#   %s <- %s:jobs.%s" % (jid, wfname, jid))
    on_lines = ["on:", "  schedule:", '    - cron: "0 */4 * * *"', "  workflow_dispatch: {}"]
    for k, v in EXTRA_ON.items():
        on_lines.append("  %s: %s" % (k, json.dumps(v)))
    body = ["name: Full Matrix", ""] + on_lines + [""]
    body += yaml.dump({"concurrency": d["concurrency"], "permissions": d["permissions"]},
                      Dumper=Dumper, sort_keys=False, width=10 ** 9).rstrip("\n").split("\n")
    body += [""]
    body += yaml.dump({"jobs": d["jobs"]}, Dumper=Dumper, sort_keys=False,
                      width=10 ** 9).rstrip("\n").split("\n")
    return "\n".join(head + [""] + body) + "\n"


def write_full_matrix(root: Optional[str] = None, dest: Optional[str] = None) -> int:
    try:
        text = render(generate_dict(root))
    except Unmeasured as e:
        print("UNMEASURED: %s" % e, file=sys.stderr)
        return 2
    with open(dest or FULL_MATRIX, "w", encoding="utf-8") as f:
        f.write(text)
    print("wrote %s (%d jobs)" % (dest or FULL_MATRIX, len(mirrored_ids())))
    return 0


# ----------------------------------------------------------------------------
# --check
# ----------------------------------------------------------------------------

def _steps(job: dict) -> list:
    return job.get("steps") or []


def _if(step: dict) -> str:
    return strip_expr(step.get("if", "")) if "if" in step else ""


def _sname(step: dict) -> str:
    return str(step.get("name", step.get("uses", "?")))


def check_wiring(wfs: Dict[str, dict]) -> List[str]:
    f: List[str] = []
    for group, jobs in GROUP_JOBS.items():
        for wfname, jid in jobs:
            job = wfs[wfname]["jobs"].get(jid)
            if job is None:
                f.append("%s: job %s is in GROUP_JOBS but not in the file" % (wfname, jid))
                continue
            f += _check_gated_job(wfname, jid, job, group, jid in {s[0] for s in SHARDED.values()},
                                {v[0]: v[1] for v in SHARDED.values()}.get(jid))
    for (wfname, jid), (shard_job, kind) in SHARDED.items():
        job = wfs[wfname]["jobs"].get(jid)
        if job is None:
            f.append("%s: summary %s is in SHARDED but not in the file" % (wfname, jid))
            continue
        f += _check_summary(wfname, jid, job)
    # job sets
    gated = {(w, j) for js in GROUP_JOBS.values() for (w, j) in js}
    summaries = set(SHARDED.keys())
    for wfname in ("ci.yml", "multi-db-ci.yml"):
        ids = set(wfs[wfname]["jobs"])
        classified = {j for (w, j) in gated if w == wfname} | {j for (w, j) in summaries if w == wfname}
        keep = set(KEEP_ALWAYS.get(wfname, []))
        for jid in sorted(ids):
            n = (jid in classified) + (jid in keep)
            if n == 0:
                f.append("%s: job %s is in none of GROUP_JOBS, SHARDED, KEEP_ALWAYS" % (wfname, jid))
            elif n > 1:
                f.append("%s: job %s is in more than one of GROUP_JOBS/SHARDED/KEEP_ALWAYS" % (wfname, jid))
        for jid in sorted((classified | keep) - ids):
            f.append("%s: %s is named in the table but is not a job" % (wfname, jid))
        for jid in sorted(keep & ids):
            blob = json.dumps(wfs[wfname]["jobs"][jid])
            if "ci_paths" in blob or "shard_paths" in blob or "Path classifier" in blob:
                f.append("%s: kept-always job %s carries classifier wiring" % (wfname, jid))
    for pats, groups, _why in RULES:
        if not groups <= ALL:
            f.append("RULES: unknown group in %s" % sorted(groups - ALL))
    return f


def _check_gated_job(wfname: str, jid: str, job: dict, group: str, is_shard: bool,
                     kind: Optional[str] = None) -> List[str]:
    f: List[str] = []
    where = "%s:%s" % (wfname, jid)
    if "container" in job:
        f.append("%s: has container: -- the classifier step needs python3 and git on the runner" % where)
    steps = _steps(job)
    if not steps:
        return ["%s: no steps" % where]
    k = 1 if EDIT_SKIP_TRUE in _if(steps[0]) else 0
    if len(steps) <= k:
        return f + ["%s: no steps after the sentinel" % where]
    c = steps[k]
    if k == 0 and any(EDIT_SKIP_TRUE in str(x.get("if", "")) for x in steps[1:]):
        return f + ["%s: the classifier must follow the edit-gate sentinel (step 0 is not it)" % where]
    if _sname(c) != "Path classifier" or c.get("id") != "ci_paths":
        if k == 0 and any(_sname(s) == "Path classifier" for s in steps):
            f.append("%s: the classifier must follow the edit-gate sentinel" % where)
        else:
            f.append("%s: step %d must be the 'Path classifier' (id ci_paths)" % (where, k))
        return f
    cenv = c.get("env") or {}
    if cenv.get("CI_PATH_GROUP") != group:
        f.append("%s: classifier CI_PATH_GROUP must be %s" % (where, group))
    # cleat#5254: BASE_SHA is the trusted ref the classifier script is read from. Absent, a
    # different expression (`github.sha` is the hole itself) or an extra key is each its own defect.
    if "BASE_SHA" not in cenv:
        f.append("%s: classifier env has no BASE_SHA -- the script would have no trusted ref" % where)
    elif cenv["BASE_SHA"] != BASE_SHA_EXPR:
        f.append("%s: classifier BASE_SHA must be exactly `%s`, not %r" % (where, BASE_SHA_EXPR, cenv["BASE_SHA"]))
    extra = sorted(set(cenv) - {"CI_PATH_GROUP", "BASE_SHA"})
    if extra:
        f.append("%s: classifier env carries unexpected key(s) %s (only CI_PATH_GROUP and BASE_SHA)" % (where, extra))
    if str(c.get("run", "")).rstrip("\n") != CLASSIFIER_RUN.rstrip("\n"):
        f.append("%s: classifier run text differs from the canonical text in %s" % (where, SELF))
    if k == 1 and _if(c) != EDIT_SKIP_NOT:
        f.append("%s: classifier needs `if: ${{ %s }}` in a required-shaped job" % (where, EDIT_SKIP_NOT))
    if k == 0 and "if" in c:
        f.append("%s: classifier must have no `if`" % where)
    for i, s in enumerate(steps):
        if i <= k:
            continue
        name = _sname(s)
        if is_shard and name == MARKER_STEP:
            if _if(s) != "steps.ci_paths.outputs.run == 'false'":
                f.append("%s: step %d (%s) must run exactly when run == 'false'" % (where, i, name))
            if kind is not None and str(s.get("run", "")).strip() != marker_run(kind).strip():
                f.append("%s: step %d (%s) must write the marker kind %r (SHARDED)" % (where, i, name, kind))
            continue
        if is_shard and name == UPLOAD_STEP:
            if _if(s) != "always()":
                f.append("%s: step %d (%s) must stay `if: always()`" % (where, i, name))
            if MARKER_PATH not in str((s.get("with") or {}).get("path", "")):
                f.append("%s: step %d (%s) must upload %s" % (where, i, name, MARKER_PATH))
            continue
        cond = _if(s)
        if RUN_NOT_FALSE not in cond:
            f.append("%s: step %d (%s) is not gated on `%s`" % (where, i, name, RUN_NOT_FALSE))
        if k == 1 and EDIT_SKIP_NOT not in cond:
            f.append("%s: step %d (%s) lost its edit-gate clause" % (where, i, name))
    if is_shard:
        names = [_sname(s) for s in steps]
        if MARKER_STEP not in names:
            f.append("%s: shard job has no '%s' step" % (where, MARKER_STEP))
        elif names.index(MARKER_STEP) + 1 != names.index(UPLOAD_STEP):
            f.append("%s: '%s' must immediately precede '%s'" % (where, MARKER_STEP, UPLOAD_STEP))
    return f


def _check_summary(wfname: str, jid: str, job: dict) -> List[str]:
    f: List[str] = []
    where = "%s:%s" % (wfname, jid)
    steps = _steps(job)
    names = [_sname(s) for s in steps]
    if "ci_paths" in json.dumps(job):
        f.append("%s: a summary must not classify (no ci_paths)" % where)
    if names.count("Shards' path verdict") != 1:
        return f + ["%s: needs exactly one 'Shards' path verdict' step" % where]
    i = names.index("Shards' path verdict")
    if i == 0 or names[i - 1] != "Every shard succeeded":
        f.append("%s: 'Shards' path verdict' must immediately follow 'Every shard succeeded'" % where)
        return f
    s = steps[i]
    if s.get("id") != "shard_paths" or str(s.get("run", "")).rstrip("\n") != SHARDS_RUN.rstrip("\n"):
        f.append("%s: 'Shards' path verdict' must be id shard_paths with the canonical run text" % where)
    senv = s.get("env") or {}
    if senv.get("BASE_SHA") != BASE_SHA_EXPR:
        f.append("%s: 'Shards' path verdict' env must carry BASE_SHA exactly `%s`" % (where, BASE_SHA_EXPR))
    extra = sorted(set(senv) - {"BASE_SHA"})
    if extra:
        f.append("%s: 'Shards' path verdict' env carries unexpected key(s) %s (only BASE_SHA)" % (where, extra))
    if _if(s) != _if(steps[i - 1]):
        f.append("%s: 'Shards' path verdict' must carry the same if as 'Every shard succeeded'" % where)
    for j, st in enumerate(steps):
        c = _if(st)
        if _sname(st) in ("Download the shards' reports", "Every shard succeeded"):
            if "shard_paths" in c:
                f.append("%s: step %d (%s) must always run (no shard_paths clause)" % (where, j, _sname(st)))
        elif j > i and MODE_NOT_SKIPPED not in c:
            f.append("%s: step %d (%s) is not gated on `%s`" % (where, j, _sname(st), MODE_NOT_SKIPPED))
    return f


def _name_regex(name: str) -> "re.Pattern[str]":
    parts = re.split(r"\$\{\{.*?\}\}", name)
    return re.compile("^" + ".+".join(re.escape(p) for p in parts) + "$")


def check_mirror(wfs: Dict[str, dict]) -> List[str]:
    f: List[str] = []
    fm = wfs["full-matrix.yml"]
    ids = {j for _, j in mirrored_ids()}
    if set(fm["jobs"]) != ids:
        f.append("full-matrix.yml: job ids differ from the table: missing %s, extra %s"
                 % (sorted(ids - set(fm["jobs"])), sorted(set(fm["jobs"]) - ids)))
    if len(ids) != len(mirrored_ids()):
        f.append("full-matrix.yml: a job id is mirrored from two workflows")
    for src in MIRROR_SOURCES:
        if src not in wfs:
            f.append("%s is not loaded" % src)
    required = []
    try:
        for ln in open(REQUIRED_CHECKS, encoding="utf-8"):
            ln = ln.strip()
            if ln and not ln.startswith("#"):
                required.append(ln)
    except OSError:
        raise Unmeasured("cannot read %s" % REQUIRED_CHECKS)
    for jid, job in fm["jobs"].items():
        name = str(job.get("name", ""))
        if not name.startswith(MIRROR_PREFIX):
            f.append("full-matrix.yml:%s: name must start with %r" % (jid, MIRROR_PREFIX))
        rx = _name_regex(name)
        for ctx in required:
            if rx.match(ctx):
                f.append("full-matrix.yml:%s: name can match required context %r" % (jid, ctx))
    if "edit-gate" in json.dumps(fm["jobs"]).replace("needs.edit-gate", ""):
        f.append("full-matrix.yml: the text 'edit-gate' appears under jobs")
    if "edit-gate" in json.dumps({k: v.get("needs") for k, v in fm["jobs"].items()}):
        f.append("full-matrix.yml: a job still needs edit-gate")
    on = set(normalise(fm).get("on", {}).keys())
    if on != ALLOWED_ON_KEYS:
        f.append("full-matrix.yml: `on` has keys %s, want exactly %s" % (sorted(on), sorted(ALLOWED_ON_KEYS)))
    return f


def check(root: Optional[str] = None) -> int:
    try:
        names = MIRROR_SOURCES + ["full-matrix.yml"]
        wfs = {n: load_wf(n, root) for n in names}
        findings: List[str] = []
        # (a) drift
        text = open(os.path.join(root or WF_DIR, "full-matrix.yml"), encoding="utf-8").read()
        if "GENERATED by scripts/ci-path-groups.py" not in text:
            findings.append("full-matrix.yml: the generated header is missing")
        want = normalise(generate_dict(root))
        got = normalise(wfs["full-matrix.yml"])
        if got != want:
            diff = sorted(j for j in set(want["jobs"]) | set(got["jobs"])
                          if want["jobs"].get(j) != got["jobs"].get(j))
            top = [k for k in want if k != "jobs" and want[k] != got.get(k)]
            findings.append("full-matrix.yml: DRIFT from its sources (jobs: %s; top-level: %s) -- run "
                            "`python3 %s --write`" % (diff or "none", top or "none", SELF))
        elif render(generate_dict(root)) != text:
            print("::warning::full-matrix.yml is parse-equal to its generation but differs in text "
                  "(a different PyYAML emitter?); not a failure")
        findings += check_wiring(wfs)
        findings += check_mirror(wfs)
    except Unmeasured as e:
        print("UNMEASURED: %s" % e)
        print("This is a failure of the check, not a finding about the tree.")
        return 2
    for x in findings:
        print("::error::" + x)
    if findings:
        print("ci-path-groups --check: %d finding(s)" % len(findings))
        return 1
    print("ci-path-groups --check: clean (%d gated jobs, %d summaries, %d mirrored)" %
          (sum(len(v) for v in GROUP_JOBS.values()), len(SHARDED), len(mirrored_ids())))
    return 0


# ----------------------------------------------------------------------------
# --self-test
# ----------------------------------------------------------------------------

_GIT_ENV = {
    "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_AUTHOR_NAME": "ci-path-groups self-test", "GIT_AUTHOR_EMAIL": "self-test@invalid",
    "GIT_COMMITTER_NAME": "ci-path-groups self-test", "GIT_COMMITTER_EMAIL": "self-test@invalid",
}


def _g(cwd: str, *a: str) -> str:
    env = dict(os.environ)
    env.update(_GIT_ENV)
    p = subprocess.run(["git", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null",
                        "-c", "init.defaultBranch=main", "-C", cwd] + list(a),
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env)
    if p.returncode != 0:
        raise RuntimeError("git %s: %s" % (" ".join(a), p.stderr.decode()))
    return p.stdout.decode().strip()


class _T:
    def __init__(self) -> None:
        self.failures: List[str] = []
        self.n = 0

    def ok(self, name: str, cond: bool, detail: str = "") -> None:
        self.n += 1
        print("  %s %s%s" % ("ok  " if cond else "FAIL", name, "" if cond else "  -- " + detail))
        if not cond:
            self.failures.append(name)


def _run_classify(tmp: str, group: str, event: str, files: Optional[List[str]] = None,
                  raw_files: Optional[bytes] = None, files_path: Optional[str] = None,
                  payload: Optional[dict] = None, repo: Optional[str] = None,
                  rev: str = "HEAD", rules=None) -> Tuple[int, Dict[str, List[str]], str]:
    out = os.path.join(tmp, "gh-out-%s" % secrets.token_hex(4))
    open(out, "w").close()
    env = {"CI_PATH_GROUP": group, "GITHUB_EVENT_NAME": event}
    if group == "":
        env.pop("CI_PATH_GROUP")
    if payload is not None:
        pp = os.path.join(tmp, "payload-%s.json" % secrets.token_hex(4))
        json.dump(payload, open(pp, "w"))
        env["GITHUB_EVENT_PATH"] = pp
    argv = [sys.executable, os.path.abspath(__file__), "classify", "--github-output", out]
    if files is not None or raw_files is not None:
        fp = os.path.join(tmp, "files-%s" % secrets.token_hex(4))
        with open(fp, "wb") as fh:
            fh.write(raw_files if raw_files is not None else "\n".join(files or []).encode())
        argv += ["--files", fp]
    if files_path:
        argv += ["--files", files_path]
    if repo:
        argv += ["--repo", repo, "--rev", rev]
    full = dict(os.environ)
    full.pop("CI_PATH_GROUP", None)
    full.pop("GITHUB_EVENT_PATH", None)
    full.update(_GIT_ENV)
    full.update(env)
    p = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=full)
    return p.returncode, parse_github_output(open(out).read()), p.stdout.decode()


def self_test() -> int:
    with tempfile.TemporaryDirectory(prefix="ci-path-groups-selftest-") as tmp:
        return _self_test(tmp)


def _self_test(tmp: str) -> int:
    t = _T()

    def one(name, group, files, want_run, want_rc=0, text=None, event="pull_request", **kw):
        rc, o, so = _run_classify(tmp, group, event, files, **kw)
        run = (o.get("run") or [None])[-1]
        verdict = (o.get("verdict") or [""])[-1]
        good = rc == want_rc and run == ("true" if want_run else "false") and len(o.get("run", [])) == 1
        if text:
            for tx in ([text] if isinstance(text, str) else text):
                good = good and tx in verdict
        t.ok(name, good, "rc=%s run=%s verdict=%r" % (rc, o.get("run"), verdict))
        return rc, o, so

    print("classifier fixtures")
    one("docs/x.md -> not affected", "multidb", ["docs/x.md"], False, text=["not affected", "docs/x.md"])
    for p in ["engine/a.go", "wasm/a.go", "migrations/postgres/001.sql", "cmd/cleat-worker/main.go",
              "tests/crash/a_test.go", "web/src/x.ts"]:
        one("%s -> runs (catch-all)" % p, "multidb", [p], True, text=p)
    one("engine/imports.go for fuzz -> runs", "fuzz", ["engine/imports.go"], True, text="engine/imports.go")
    one("nested examples/x/README.md is not docs", "multidb", ["examples/x/README.md"], True)
    for p in ["README.md", "LICENSE"]:
        one("%s -> release runs" % p, "release", [p], True)
        one("%s -> multidb skips" % p, "multidb", [p], False)
    one("python quick start -> examples runs", "examples", ["docs/tutorials/python-quick-start.md"], True)
    one("python quick start -> multidb skips", "multidb", ["docs/tutorials/python-quick-start.md"], False)
    one("another docs page -> examples skips", "examples", ["docs/tutorials/other.md"], False)
    one("ci.yml -> runs", "crash", [".github/workflows/ci.yml"], True)
    one("typescript-tier2.yml -> examples runs", "examples", [".github/workflows/typescript-tier2.yml"], True)
    one("typescript-tier2.yml -> multidb skips", "multidb", [".github/workflows/typescript-tier2.yml"], False)
    one("typescript-tier2.yml -> typescript runs", "typescript", [".github/workflows/typescript-tier2.yml"], True)
    one("docs/x.md -> typescript skips", "typescript", ["docs/x.md"], False)
    one("engine/a.go -> typescript runs (catch-all)", "typescript", ["engine/a.go"], True)
    one("examples/ts-workflow/workflow.test.ts -> typescript runs", "typescript",
        ["examples/ts-workflow/workflow.test.ts"], True)
    one("examples/ts-workflow/workflow.test.ts -> examples still runs", "examples",
        ["examples/ts-workflow/workflow.test.ts"], True)
    one("examples/ts-workflow/workflow.test.ts -> multidb skips", "multidb",
        ["examples/ts-workflow/workflow.test.ts"], False)
    one("examples/other/README.md is not narrowed -> typescript runs (catch-all)", "typescript",
        ["examples/other/README.md"], True)
    one("tier1-gate.yml (read by a test) -> runs", "multidb", [".github/workflows/tier1-gate.yml"], True)
    for p in [".github/workflows/full-matrix.yml", "CHANGELOG.md", "changelog.d/1-x.md",
              ".github/workflows/stale.yml"]:
        one("%s -> skips" % p, "multidb", [p], False)
    one("UNKNOWN path zzz/new-thing.bin -> runs, named", "multidb", ["zzz/new-thing.bin"], True,
        text="zzz/new-thing.bin")
    rc, o, so = one("UNREADABLE input (--files /nonexistent) -> rc 2, runs", "multidb", None, True, 2,
                    text="UNMEASURED:", files_path=os.path.join(tmp, "nonexistent"))
    one("empty --files on pull_request -> rc 2", "multidb", [], True, 2, text="UNMEASURED:", raw_files=b"")
    one("non-UTF-8 --files -> rc 2", "multidb", None, True, 2, text="UNMEASURED:", raw_files=b"docs/\xff\xfe.md")
    one("entry ../etc/passwd -> rc 2", "multidb", ["../etc/passwd"], True, 2, text="UNMEASURED:")
    one("absolute entry -> rc 2", "multidb", ["/etc/passwd"], True, 2, text="UNMEASURED:")
    rc, o, so = one("INJECTION: NUL file docs/x.md + 'engine/x\\nrun=false' -> rc 2, one run=true",
                    "multidb", None, True, 2, raw_files=b"docs/x.md\0engine/x\nrun=false\0")
    t.ok("  the verdict has no newline", "\n" not in (o.get("verdict") or [""])[-1])
    one("INJECTION docs-only twin 'docs/y\\nrun=false' -> rc 2, one run=true", "multidb", None, True, 2,
        raw_files=b"docs/x.md\0docs/y\nrun=false\0")
    one("a '::error::' path never starts a stdout line", "multidb", ["::error::x/engine.go"], True)
    _, _, so = _run_classify(tmp, "multidb", "pull_request", ["::error::boom"])
    t.ok("stdout rows are prefixed (no workflow command at column 0)",
         not any(l.startswith("::") for l in so.split("\n")), so)
    one("event schedule -> runs", "multidb", ["docs/x.md"], True, event="schedule", text="not path-gated")
    one("merge_group docs/x.md -> skips", "multidb", ["docs/x.md"], False, event="merge_group")
    one("label %s forces a run" % FORCE_LABEL, "multidb", ["docs/x.md"], True, text="forced",
        payload={"pull_request": {"labels": [{"name": FORCE_LABEL}]}})
    rc, _, _ = _run_classify(tmp, "", "pull_request", ["docs/x.md"])
    t.ok("CI_PATH_GROUP unset -> rc 1", rc == 1, str(rc))
    rc, _, _ = _run_classify(tmp, "nope", "pull_request", ["docs/x.md"])
    t.ok("CI_PATH_GROUP=nope -> rc 1", rc == 1, str(rc))
    one("mixed docs + engine -> runs", "multidb", ["docs/x.md", "engine/a.go"], True)
    # mutation: the docs row mapped to ALL must make docs run
    mut = [(p, g if "docs/**" not in p else ALL, w) for p, g, w in RULES]
    mc = [([_glob_to_re(x) for x in p], g, w) for p, g, w in mut]
    run, _, _ = classify_paths("multidb", ["docs/x.md"], mc)
    t.ok("MUTATION: the docs row mapped to ALL makes docs/x.md run (the row decides)", run is True)

    print("git fixtures")
    _git_fixtures(t, tmp, one)

    print("executed classifier step (cleat#5254)")
    try:
        _exec_fixtures(t, tmp)
    except (Unmeasured, RuntimeError, OSError) as e:
        t.ok("executed classifier fixtures could run", False, str(e))

    print("shards fixtures")
    def shard_case(name, ran, skipped, total, want_rc, want_mode, text=None):
        d = tempfile.mkdtemp(dir=tmp)
        for i in range(ran):
            os.makedirs(os.path.join(d, "a%d" % i))
            open(os.path.join(d, "a%d" % i, "shard-id.txt"), "w").write("mysql %d 3 1\n" % (i + 1))
        for i in range(skipped):
            os.makedirs(os.path.join(d, "s%d" % i))
            open(os.path.join(d, "s%d" % i, "classifier-skip.txt"), "w").write(
                "mysql %d %d skipped\nnot affected: docs/x.md\n" % (i + 1, total))
        out = os.path.join(d, "..", "o-%s" % secrets.token_hex(3))
        p = subprocess.run([sys.executable, os.path.abspath(__file__), "shards", d,
                            "--github-output", out], stdout=subprocess.PIPE)
        mode = None
        if os.path.exists(out):
            mode = parse_github_output(open(out).read()).get("mode", [None])[-1]
        so = p.stdout.decode()
        good = p.returncode == want_rc and mode == want_mode and (text is None or text in so)
        t.ok(name, good, "rc=%s mode=%s out=%r" % (p.returncode, mode, so[:200]))
    shard_case("three markers (total 3) -> mode=skipped", 0, 3, 3, 0, "skipped", "not affected")
    shard_case("three shard-id.txt -> mode=ran", 3, 0, 3, 0, "ran")
    shard_case("two markers + one shard-id.txt -> rc 1 'disagree', no mode", 1, 2, 3, 1, None, "disagree")
    shard_case("two markers, total 3 -> rc 1", 0, 2, 3, 1, None, "disagree")
    shard_case("an empty dir -> mode=ran", 0, 0, 3, 0, "ran")

    print("wiring and generator fixtures")
    try:
        _wiring_fixtures(t, tmp)
    except Unmeasured as e:
        t.ok("wiring fixtures could run", False, str(e))

    print("self-test: %d checks, %d failed" % (t.n, len(t.failures)))
    return 1 if t.failures else 0


_STUB_CLASSIFIER = (b"import sys\nprint('HEAD-COPY-RAN')\n"
                    b"o = sys.argv[sys.argv.index('--github-output') + 1]\n"
                    b"open(o, 'a').write('run=false\\nverdict=stub\\n')\n")


def _exec_fixtures(t: _T, tmp: str) -> None:
    """Run the REAL CLASSIFIER_RUN text (bash -e -c) against a throwaway origin, and read what the
    step did rather than what its text says (cleat#5254). The PR head carries a classifier that
    prints HEAD-COPY-RAN and writes run=false; the base carries this file's own bytes. If the
    step runs the head's copy, the marker appears."""
    ex = os.path.join(tmp, "exec")
    os.makedirs(ex)
    work = os.path.join(ex, "work")
    os.makedirs(work)
    _g(work, "init", "-q")
    me = open(os.path.abspath(__file__), "rb").read()

    def commit(files: Dict[str, bytes], msg: str) -> str:
        for pth, c in files.items():
            os.makedirs(os.path.dirname(os.path.join(work, pth)) or work, exist_ok=True)
            with open(os.path.join(work, pth), "wb") as fh:
                fh.write(c)
        _g(work, "add", "-A")
        _g(work, "commit", "-q", "-m", msg)
        return _g(work, "rev-parse", "HEAD")

    b0 = commit({"scripts/ci-path-groups.py": me, "docs/a.md": b"a"}, "base 0")
    b1 = commit({"unrelated/x.txt": b"x"}, "base moves")
    _g(work, "checkout", "-q", "-b", "pr-evil", b0)
    commit({"scripts/ci-path-groups.py": _STUB_CLASSIFIER}, "PR edits the classifier")
    _g(work, "checkout", "-q", "-b", "pr-docs", b0)
    commit({"docs/b.md": b"b"}, "PR edits docs only")
    _g(work, "checkout", "-q", "-b", "m-evil", b1)
    _g(work, "merge", "-q", "--no-ff", "-m", "merge ref (evil)", "pr-evil")
    m_evil = _g(work, "rev-parse", "HEAD")
    _g(work, "checkout", "-q", "-b", "m-docs", b1)
    _g(work, "merge", "-q", "--no-ff", "-m", "merge ref (docs)", "pr-docs")
    m_docs = _g(work, "rev-parse", "HEAD")
    _g(work, "checkout", "-q", "-b", "q-evil", b1)
    q_evil = commit({"scripts/ci-path-groups.py": _STUB_CLASSIFIER}, "queue head edits the classifier")
    _g(work, "checkout", "-q", "-b", "q-docs", b1)
    q_docs = commit({"docs/a.md": b"a2"}, "queue head edits docs only")
    _g(work, "checkout", "-q", "--orphan", "bare-root")
    _g(work, "rm", "-rf", "-q", ".")
    root = commit({"README.txt": b"no scripts here"}, "a commit with no scripts/")
    origin = os.path.join(ex, "exec-origin.git")
    _g(ex, "init", "-q", "--bare", origin)
    _g(origin, "config", "uploadpack.allowAnySHA1InWant", "true")
    _g(origin, "config", "uploadpack.allowFilter", "true")
    for br in ("m-evil", "m-docs", "q-evil", "q-docs", "bare-root", "pr-evil", "pr-docs"):
        _g(work, "push", "-q", origin, "%s:refs/heads/%s" % (br, br))
    t.ok("exec fixture: BASE_SHA == M^1 is the shape under test (the common production one)",
         _g(work, "rev-parse", m_evil + "^1") == b1)
    bindir = os.path.join(ex, "bin")
    os.makedirs(bindir)
    os.symlink(sys.executable, os.path.join(bindir, "python3"))

    def step(run_text: str, sha: str, base: str, event: str, payload: Optional[dict] = None
             ) -> Tuple[int, Optional[str], str]:
        rt = tempfile.mkdtemp(dir=ex)  # a fresh RUNNER_TEMP per row: `git remote add` fails on a reused dir
        gh_out = os.path.join(rt, "gh-output")
        open(gh_out, "w").close()
        pp = os.path.join(rt, "event.json")
        json.dump(payload or {}, open(pp, "w"))
        env = dict(os.environ)
        env.update(_GIT_ENV)
        env.update({"PATH": bindir + os.pathsep + env.get("PATH", ""), "RUNNER_TEMP": rt,
                    "GITHUB_OUTPUT": gh_out, "GITHUB_SHA": sha, "BASE_SHA": base,
                    "GITHUB_EVENT_NAME": event, "GITHUB_EVENT_PATH": pp,
                    "GITHUB_SERVER_URL": "file://" + ex, "GITHUB_REPOSITORY": "exec-origin.git",
                    "CI_PATH_GROUP": "multidb"})
        p = subprocess.run(["bash", "-e", "-c", run_text], env=env, stdout=subprocess.PIPE,
                           stderr=subprocess.STDOUT, cwd=ex)
        run = (parse_github_output(open(gh_out).read()).get("run") or [None])[-1]
        return p.returncode, run, p.stdout.decode()

    def row(name: str, got: Tuple[int, Optional[str], str], want_run: Optional[str],
            has: Iterable[str] = (), lacks: Iterable[str] = ()) -> None:
        rc, run, out = got
        good = rc == 0 and run == want_run and all(x in out for x in has) and not any(x in out for x in lacks)
        t.ok(name, good, "rc=%s run=%s out=%r" % (rc, run, out[-400:]))

    mg_evil = {"merge_group": {"base_sha": b1}}
    HEAD = "HEAD-COPY-RAN"
    row("E1 exec: a PR that edits the classifier still RUNS, and its copy never executes",
        step(CLASSIFIER_RUN, m_evil, b1, "pull_request"), "true", ["scripts/ci-path-groups.py"], [HEAD])
    row("E1b exec: same with BASE_SHA an older base commit, not M^1",
        step(CLASSIFIER_RUN, m_evil, b0, "pull_request"), "true", ["scripts/ci-path-groups.py"], [HEAD])
    row("E2 exec KNOWN-POSITIVE: the pre-#5254 text runs the PR's copy and skips (the hole, visible)",
        step(_PRE_5254_RUN, m_evil, b1, "pull_request"), "false", [HEAD])
    row("E3 exec: an empty BASE_SHA on pull_request runs everything and says why",
        step(CLASSIFIER_RUN, m_evil, "", "pull_request"), None,
        ["::warning::no base commit in this pull_request event"], [HEAD, "path classifier exited"])
    row("E4 exec: a BASE_SHA the origin does not have fails open",
        step(CLASSIFIER_RUN, m_evil, "0" * 40, "pull_request"), None, ["path classifier exited"], [HEAD])
    row("E5 exec: a base commit with no scripts/ fails open",
        step(CLASSIFIER_RUN, m_evil, root, "pull_request"), None, ["path classifier exited"], [HEAD])
    row("E6 exec NEGATIVE CONTROL: a docs-only PR is still skipped by the base copy (M^1 base)",
        step(CLASSIFIER_RUN, m_docs, b1, "pull_request"), "false", ["not affected"])
    row("E6b exec: a docs-only PR is still skipped (an older base commit)",
        step(CLASSIFIER_RUN, m_docs, b0, "pull_request"), "false", ["not affected"])
    row("E7 exec: a merge_group queue head that edits the classifier RUNS",
        step(CLASSIFIER_RUN, q_evil, b1, "merge_group", mg_evil), "true", ["scripts/ci-path-groups.py"], [HEAD])
    row("E8 exec: a docs-only merge_group queue head is skipped",
        step(CLASSIFIER_RUN, q_docs, b1, "merge_group", mg_evil), "false", ["not affected"])
    row("E9 exec: a schedule run has no base commit, runs everything, and raises no warning",
        step(CLASSIFIER_RUN, m_evil, "", "schedule"), None, ["has no base commit"], [HEAD, "::warning::"])


def _git_fixtures(t: _T, tmp: str, one) -> None:
    def mk(name: str) -> str:
        d = os.path.join(tmp, name)
        os.makedirs(d)
        _g(d, "init", "-q")
        return d

    def commit(d: str, files: Dict[str, str], msg: str) -> str:
        for p, c in files.items():
            os.makedirs(os.path.dirname(os.path.join(d, p)) or d, exist_ok=True)
            with open(os.path.join(d, p), "w") as f:
                f.write(c)
        _g(d, "add", "-A")
        _g(d, "commit", "-q", "-m", msg)
        return _g(d, "rev-parse", "HEAD")

    def merge_fixture(name: str, f1: Dict[str, str], f2: Dict[str, str]) -> str:
        d = mk(name)
        commit(d, {"README.txt": "x"}, "base")
        _g(d, "checkout", "-q", "-b", "feat")
        commit(d, f1, "f1")
        commit(d, f2, "f2")
        _g(d, "checkout", "-q", "main")
        commit(d, {"other.txt": "y"}, "main moves")
        _g(d, "merge", "-q", "--no-ff", "-m", "merge ref", "feat")
        return d

    d = merge_fixture("merge-docs", {"docs/a.md": "1"}, {"docs/b.md": "2"})
    one("git: a two-parent merge touching only docs -> skips", "multidb", None, False, repo=d, rev="HEAD")
    d = merge_fixture("merge-engine", {"docs/a.md": "1"}, {"engine/b.go": "2"})
    one("git: a two-parent merge touching engine/ -> runs", "multidb", None, True, repo=d, rev="HEAD")
    d = mk("one-parent")
    commit(d, {"docs/a.md": "1"}, "a")
    commit(d, {"docs/b.md": "1"}, "b")
    one("git: a one-parent HEAD on pull_request -> rc 2", "multidb", None, True, 2, repo=d, rev="HEAD",
        text="parent")
    d = merge_fixture("merge-newline", {"docs/a.md": "1"}, {"engine/x\nrun=false": "2"})
    one("git: a merge adding 'engine/x\\nrun=false' -> rc 2, one run=true", "multidb", None, True, 2,
        repo=d, rev="HEAD") if os.path.exists(os.path.join(d, "engine/x\nrun=false")) else \
        print("  SKIP-FIXTURE: fs refused newline")
    # merge_group, offline: a local bare origin, a shallow clone, a base_sha payload.
    work = mk("mg-work")
    base = commit(work, {"README.txt": "x", "docs/a.md": "1"}, "base")
    q_docs = commit(work, {"docs/a.md": "2"}, "queue head (docs)")
    _g(work, "checkout", "-q", "-b", "other", base)
    q_eng = commit(work, {"engine/a.go": "package a"}, "queue head (engine)")
    bare = os.path.join(tmp, "mg-origin.git")
    _g(tmp, "clone", "-q", "--bare", work, bare)
    _g(bare, "config", "uploadpack.allowAnySHA1InWant", "true")
    for label, sha, want in (("docs-only", q_docs, False), ("engine", q_eng, True)):
        cl = mk("mg-clone-" + label)
        _g(cl, "remote", "add", "origin", "file://" + bare)
        _g(cl, "fetch", "-q", "--no-tags", "--depth=1", "origin", sha)
        one("git: merge_group %s queue head, base_sha fetched, rev by full sha -> run=%s" % (label, want),
            "multidb", None, want, repo=cl, rev=sha, event="merge_group",
            payload={"merge_group": {"base_sha": base}})
    cl = mk("mg-clone-nobase")
    _g(cl, "remote", "add", "origin", "file://" + bare)
    _g(cl, "fetch", "-q", "--no-tags", "--depth=1", "origin", q_docs)
    one("git: merge_group with no base_sha in the payload -> rc 2", "multidb", None, True, 2, repo=cl,
        rev=q_docs, event="merge_group", payload={"merge_group": {}}, text="base_sha")


def _wiring_fixtures(t: _T, tmp: str) -> None:
    yaml = _yaml()
    root = os.path.join(tmp, "wf")
    shutil_copy_tree(WF_DIR, root)
    rc = write_full_matrix(dest=os.path.join(root, "full-matrix.yml"))
    t.ok("generator: --write to a temp copy succeeds", rc == 0)
    t.ok("generator round trip: --check against the temp copy is clean (pins on/True and chomping)",
         _quiet(check, root) == 0)

    def mutated(name: str, edit, want_text: str, want_rc: int = 1) -> None:
        r2 = os.path.join(tmp, "wf-" + secrets.token_hex(3))
        shutil_copy_tree(root, r2)
        edit(r2)
        out = _capture(check, r2)
        t.ok(name, out[0] == want_rc and want_text in out[1], "rc=%s out=%r" % (out[0], out[1][-300:]))

    def edit_wf(fname: str, fn) -> "callable":
        def go(r: str) -> None:
            p = os.path.join(r, fname)
            d = yaml.safe_load(open(p))
            fn(d)
            yaml.safe_dump(d, open(p, "w"), sort_keys=False, width=10 ** 9)
        return go

    def drop_gate(d):
        s = d["jobs"]["test-mssql"]["steps"]
        for st in s:
            if _sname(st) == "Run the migrations and the engine suite" or "if" in st and RUN_NOT_FALSE in st["if"]:
                st["if"] = st["if"].replace(RUN_NOT_FALSE, "github.run_id != ''")
                break
    mutated("wiring: a gated step lacking its gate is named", edit_wf("multi-db-ci.yml", drop_gate), "is not gated")

    def classifier_first(d):
        s = d["jobs"]["fuzz"]["steps"]
        s.insert(0, s.pop(1))
    mutated("wiring: the classifier above the edit-gate sentinel", edit_wf("ci.yml", classifier_first),
            "must follow the edit-gate sentinel")

    def gate_always_on_mode(d):
        for st in d["jobs"]["test-mysql-summary"]["steps"]:
            if _sname(st) == "Every shard succeeded":
                st["if"] = "always() && steps.shard_paths.outputs.mode != 'skipped'"
    mutated("wiring: 'Every shard succeeded' gated on shard_paths", edit_wf("multi-db-ci.yml", gate_always_on_mode),
            "must always run")

    def drop_mode(d):
        s = d["jobs"]["test-mysql-summary"]["steps"]
        s[-1]["if"] = "always()"
    mutated("wiring: a summary step after shard_paths without the mode clause",
            edit_wf("multi-db-ci.yml", drop_mode), "is not gated on `steps.shard_paths")

    def shards_pr_copy(d):
        for st in d["jobs"]["test-mysql-summary"]["steps"]:
            if _sname(st) == "Shards' path verdict":
                st["run"] = 'python3 scripts/ci-path-groups.py shards shards --github-output "$GITHUB_OUTPUT"'
    mutated("wiring (cleat#5254): the shards verdict runs the PR's own script",
            edit_wf("multi-db-ci.yml", shards_pr_copy), "canonical run text")

    def shards_env_dropped(d):
        for st in d["jobs"]["test-mysql-summary"]["steps"]:
            if _sname(st) == "Shards' path verdict":
                st.pop("env", None)
    mutated("wiring (cleat#5254): the shards verdict step has no BASE_SHA env",
            edit_wf("multi-db-ci.yml", shards_env_dropped), "BASE_SHA")

    def shards_env_github_sha(d):
        for st in d["jobs"]["test-mysql-summary"]["steps"]:
            if _sname(st) == "Shards' path verdict":
                st["env"] = {"BASE_SHA": "${{ github.sha }}"}
    mutated("wiring (cleat#5254): the shards verdict BASE_SHA set to github.sha",
            edit_wf("multi-db-ci.yml", shards_env_github_sha), "BASE_SHA")

    def add_job(d):
        d["jobs"]["zz-new"] = {"runs-on": "ubuntu-latest", "steps": [{"run": "true"}]}
    mutated("wiring: a new job in none of the sets", edit_wf("multi-db-ci.yml", add_job),
            "in none of GROUP_JOBS, SHARDED, KEEP_ALWAYS")

    def drift(d):
        d["jobs"]["fuzz"]["timeout-minutes"] = 99
    mutated("drift: a source job edited without --write", edit_wf("ci.yml", drift), "DRIFT")

    def rm(r):
        os.remove(os.path.join(r, "full-matrix.yml"))
    mutated("a missing full-matrix.yml is UNMEASURED (rc 2)", rm, "UNMEASURED", 2)

    def revert_run(d):
        for st in d["jobs"]["fuzz"]["steps"]:
            if _sname(st) == "Path classifier":
                st["run"] = _PRE_5254_RUN
    mutated("wiring (cleat#5254): the run text reverted to FETCH_HEAD", edit_wf("ci.yml", revert_run),
            "classifier run text differs")

    def drop_base(d):
        for st in d["jobs"]["fuzz"]["steps"]:
            if _sname(st) == "Path classifier":
                st["env"].pop("BASE_SHA")
    mutated("wiring (cleat#5254): BASE_SHA env removed", edit_wf("ci.yml", drop_base), "no BASE_SHA")

    def sha_is_head(d):
        for st in d["jobs"]["fuzz"]["steps"]:
            if _sname(st) == "Path classifier":
                st["env"]["BASE_SHA"] = "${{ github.sha }}"
    mutated("wiring (cleat#5254): BASE_SHA set to github.sha (the hole itself)", edit_wf("ci.yml", sha_is_head),
            "BASE_SHA must be exactly")

    def extra_key(d):
        for st in d["jobs"]["fuzz"]["steps"]:
            if _sname(st) == "Path classifier":
                st["env"]["EXTRA"] = "1"
    mutated("wiring (cleat#5254): an extra env key on the classifier step", edit_wf("ci.yml", extra_key),
            "unexpected key")

    def extra_on(d):
        d["on" if "on" in d else True]["push"] = {"branches": ["x"]}
    mutated("full-matrix `on` with a push trigger is refused", edit_wf("full-matrix.yml", extra_on), "`on` has keys")


def shutil_copy_tree(src: str, dst: str) -> None:
    import shutil
    shutil.copytree(src, dst)


def _quiet(fn, *a) -> int:
    return _capture(fn, *a)[0]


def _capture(fn, *a) -> Tuple[int, str]:
    import io
    from contextlib import redirect_stdout
    buf = io.StringIO()
    with redirect_stdout(buf):
        rc = fn(*a)
    return rc, buf.getvalue()


# ----------------------------------------------------------------------------

def main(argv: List[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--self-test", action="store_true")
    ap.add_argument("--write", action="store_true")
    ap.add_argument("--check", action="store_true")
    sub = ap.add_subparsers(dest="cmd")
    c = sub.add_parser("classify")
    c.add_argument("--repo", default=".")
    c.add_argument("--rev", default="HEAD")
    c.add_argument("--files")
    c.add_argument("--github-output")
    s = sub.add_parser("shards")
    s.add_argument("dir")
    s.add_argument("--github-output")
    a = ap.parse_args(argv)
    try:
        if a.self_test:
            return self_test()
        if a.write:
            return write_full_matrix()
        if a.check:
            return check()
        if a.cmd == "classify":
            return classify(a)
        if a.cmd == "shards":
            return shards(a)
    except Unmeasured as e:
        print("UNMEASURED: %s" % e, file=sys.stderr)
        return 2
    ap.print_usage(sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
