#!/usr/bin/env bash
#
# Enforce tier 2 from tiers.yaml.
#
# Tier 2's contract is different from tier 1's, and the difference is the whole design:
#
#   tier 1   must pass. A skip is a failure. No known-failure list exists.
#   tier 2   must RUN. May fail, against `known_failures` -- a list that can only shrink.
#
# So this script does not ask "did everything pass". It asks three questions that tier 1
# never has to:
#
#   1. Did every declared PATTERN actually run a test? "Must run" is the only part of
#      tier 2's contract that is unconditional, and a suite that compiles and executes
#      nothing is the exact failure this repo keeps paying for. `go test` prints "ok" for
#      a package with zero tests, and "no test files" is not an error.
#
#      Deliberately per-pattern, not per-package. Measured 2026-08-07: ./examples/...
#      contains about a dozen packages that are stubs or generated specs and carry no
#      tests by design (fooddash/clients/*, fooddash/spec/*, onboarding, travel, ...).
#      Failing on those would make the gate permanently red for a condition nobody
#      intends to change, and a gate that is always red is a gate nobody reads. What
#      matters is that ./examples/... as a whole runs something -- that catches the real
#      failure, which is an entire suite disappearing behind a build tag or an env
#      switch.
#
#   2. Is every failure already known? A failure not in the list is a regression, and
#      fails the gate.
#
#   3. Does every known failure still fail? This is the half that makes "can only shrink"
#      true rather than aspirational. When a known failure starts passing, the entry is
#      a false statement in the manifest, and the gate fails until it is deleted. Without
#      this, the list only ever grows and tier 2 decays into "whatever is red today".
#
# Skips are allowed here -- tier2.rules.skips_allowed is true -- but they are counted and
# printed, because a tier-2 suite that skips everything satisfies "must run" only in the
# most literal sense.
#
# Usage:
#   scripts/tier2-gate.sh            enforce (exit non-zero on a new failure or a fixed one)
#   scripts/tier2-gate.sh --measure  report only, never fail -- use this to build the baseline
#
# Deliberately a separate script rather than a mode inside scripts/tier-gate.sh: that one
# is now the required `Tier 1 Gate` check, and refactoring it to serve two contracts would
# risk tier 1 in order to add tier 2.
#
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TIERS="$REPO_ROOT/tiers.yaml"
MEASURE=0
[ "${1:-}" = "--measure" ] && MEASURE=1

fail() { echo "tier2-gate: FAIL: $*" >&2; FAILED=1; }
note() { echo "tier2-gate: $*"; }
FAILED=0

# --- The go test timeout, and why a timed-out package must fail the gate (cleat#5423) ---
#
# Go's per-test-binary default is 10m, and tests/csharp is one binary. MEASURED 2027-01-01
# from the package `Elapsed` in each run's tier2-gate.json artifact: 6 of 7 recent
# `Tier 2 Gate` runs that concluded `success` had tests/csharp cut at 600.03-600.07 s,
# with 123-146 of its 160 top-level tests finished (the issue measured 483 s of work
# before #5421 added ~46 s of tests that run last; the missing tests' own timings put an
# uncut run at ~670-780 s). The one complete run passed all 160 at 599.80 s.
# The seven run ids and the `gh run download` command that re-derives each figure are in
# tiers.yaml, in the C# entry's `why` ("Where its tests live"). The ~670-780 s is DERIVED
# there too: per cut run, its package Elapsed plus the per-test Elapsed (taken from the
# complete run) of every test the cut run has no result for, 674-781 s over five runs.
#
# Why that read green: `go test -json` reports a timeout as an output event
# `panic: test timed out after <d>` (attributed to the test in flight) plus a
# package-level fail with no Test. The judge below records results that carry a Test, so
# the cut tests have NO result at all -- invisible to "must run" (per pattern, and the
# other tests satisfy it) and to known_failures. Nothing reads go test's exit status.
#
# Two halves, and the second is the one that matters:
#   1. HEADROOM: every go test below passes -timeout from TIER2_GO_TEST_TIMEOUT, 20m by
#      default: 1200 s is ~1.5x the worst estimate (~780 s), about nine more #5421-sized
#      (+46 s) additions. The flag is per test binary, not per invocation.
#      Named for tier 2 so tier 1's GO_TEST_TIMEOUT cannot leak in. It must fire BEFORE
#      the job's timeout-minutes (tier2-gate.yml, 40 = ~10 min of other work + 20 + slack;
#      it was 30, which 10 + 20 would exceed), or the workflow kills the run with no
#      message (scripts/tier-gate.sh has the same rule).
#   2. LOUD: a package that hits the timeout fails the gate, whatever the limit is.
#      A higher limit only moves the cliff. write_judge records `timed_out`; check_timeouts
#      refuses it. The anchor is the START of the output line, as
#      cmd/cleat/conformance_results.go does for the same message: a failing test that
#      merely quotes the sentence ("upstream said panic: ...") is not a timeout.
#
# The default is refused below the floor at run time (timeout_ok: `0` means no timeout
# to Go, `5m` would reopen the cliff), and `--self-test` refuses an edit that drops the
# flag, lowers the default, or stops calling these two functions.
TIER2_GO_TEST_TIMEOUT="${TIER2_GO_TEST_TIMEOUT:-20m}"
TIER2_TIMEOUT_FLOOR_S=1200

# timeout_ok <duration> [floor-seconds]: 0 only for a non-empty (Nh)(Nm)(Ns) that is at
# least the floor. Stricter than Go's own syntax on purpose (no "1.5h", no "ms").
timeout_ok() {
  python3 -c '
import re, sys
m = re.fullmatch(r"(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?", sys.argv[1])
if not sys.argv[1] or not m:
    sys.exit(1)
h, mi, sec = (int(x or 0) for x in m.groups())
sys.exit(0 if h * 3600 + mi * 60 + sec >= int(sys.argv[2]) else 1)' "${1:-}" "${2:-$TIER2_TIMEOUT_FLOOR_S}"
}

# check_timeouts <verdict-file>: fail for every package whose go test binary timed out.
# A verdict with no timed_out key is UNMEASURED -- a failure of the check, not a finding.
check_timeouts() {
  local rows row pkg running
  if ! rows=$(python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
if "timed_out" not in d:
    sys.exit(3)
run = d.get("timed_out_running", {})
for p in d["timed_out"]:
    print(p + "\t" + run.get(p, ""))' "$1" 2>&1); then
    fail "UNMEASURED: the verdict has no timed_out key, so the timeout check could not
       look. This is a failure of the check, not a finding about the tree."
    return 1
  fi
  [ -n "$rows" ] || return 0
  while IFS= read -r row; do
    [ -n "$row" ] || continue
    pkg="${row%%$'\t'*}"; running="${row#*$'\t'}"
    fail "$pkg hit go test's -timeout ($TIER2_GO_TEST_TIMEOUT); in flight: ${running:-none attributed}.
       Go killed the test binary there: every test after it has NO result, so it is
       invisible to 'must run' and to known_failures, and the package would read green.
       Raise TIER2_GO_TEST_TIMEOUT (and the job's timeout-minutes) only with a
       measurement; do not add known_failures entries for tests that never ran."
  done <<< "$rows"
  return 1
}

#
# The judge is written to a file rather than piped straight in, so that
# --self-test drives THIS code rather than a second copy of it. A self-test
# against a reimplementation tests the reimplementation; CLAUDE.md's
# duplicates_of in check-migration-versions.sh is the same move.
write_judge() {
  cat > "$1" <<'PY'

import json, sys, collections

path = sys.argv[1]
# Declared patterns, e.g. "./examples/..." -> prefix "examples/". A pattern that names a
# single package ("./migration") maps to that exact path.
patterns = [p.strip() for p in sys.argv[2].splitlines() if p.strip()]
MOD = "github.com/cleat-team/cleat/"

def prefix_of(pat):
    s = pat.lstrip("./")
    return s[:-3].rstrip("/") if s.endswith("...") else s

results = {}          # (pkg, test) -> action
outputs = collections.defaultdict(list)   # (pkg, test) -> its own output lines
pkg_tests = collections.defaultdict(int)
pkg_seen = set()
malformed = 0
# cleat#5423: packages whose go test binary hit -timeout, and the test in flight when it did
# (the Test field of the panic line: "" when Go attributed it to the package, a "Parent/sub"
# name when it was a subtest).
timed_out = set()
timed_out_running = {}

# Keep this many lines per failing test, split head/tail when it overflows.
# Head because a Fatalf prints where it fires -- which for the case that
# prompted this (cleat#1428) is a compiler message at the very top -- and tail
# because an assertion failure is usually the last thing a chatty test says.
# Nothing is dropped silently: the marker says how many lines went.
KEEP_HEAD, KEEP_TAIL = 30, 30

with open(path) as fh:
    for line in fh:
        line = line.strip()
        if not line or not line.startswith("{"):
            continue
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            malformed += 1
            continue
        pkg = (ev.get("Package") or "").replace(MOD, "")
        act = ev.get("Action")
        test = ev.get("Test")
        if pkg:
            pkg_seen.add(pkg)
        # Output is attributed to the test that produced it when the test
        # produced it, and carries no Test field when the PACKAGE produced it
        # (a build failure outside any test). Measured on the cleat#1428
        # reproduction: 7 events with a Test field, 2 without, and the compiler
        # message in the former, because workerFlagSet shells out to `go build`
        # from inside the test body.
        # Read BEFORE the top-level-only filter below: the panic line can carry a subtest
        # name or no Test at all, and both are timeouts. START of line only -- a test whose
        # failure text quotes the sentence is not one (cmd/cleat/conformance_results.go
        # anchors the same message the same way).
        if act == "output" and (ev.get("Output") or "").startswith("panic: test timed out after"):
            timed_out.add(pkg)
            timed_out_running[pkg] = test or ""
        if act == "output" and test and "/" not in test:
            outputs[(pkg, test)].append(ev.get("Output", ""))
        if test and act in ("pass", "fail", "skip"):
            # Subtests report separately; count only the top-level test for identity, but
            # let a failing subtest fail its parent (go test already does this).
            if "/" in test:
                continue
            results[(pkg, test)] = act
            pkg_tests[pkg] += 1

# "Must run", evaluated per declared pattern rather than per package -- see the header.
# A pattern that ran nothing means the whole suite is absent, which is the failure worth
# catching; a stub package inside a live suite is not.
empty_patterns = []
for pat in patterns:
    pre = prefix_of(pat)
    ran = sum(n for p, n in pkg_tests.items() if p == pre or p.startswith(pre + "/"))
    if ran == 0:
        empty_patterns.append(pat)

def excerpt(key):
    lines = "".join(outputs.get(key, [])).rstrip("\n").split("\n")
    # The === RUN and --- FAIL framing is already in the name we print beside
    # this, so it is noise here.
    lines = [l for l in lines
             if not l.startswith("=== RUN") and not l.lstrip().startswith("--- FAIL")]
    lines = [l for l in lines if l.strip()]
    if len(lines) <= KEEP_HEAD + KEEP_TAIL:
        return lines
    dropped = len(lines) - KEEP_HEAD - KEEP_TAIL
    return (lines[:KEEP_HEAD]
            + [f"... {dropped} line(s) elided from the middle of this test's output ..."]
            + lines[-KEEP_TAIL:])

out = {
    "failed_output": {f"{p}::{t}": excerpt((p, t))
                      for (p, t), a in results.items() if a == "fail"},
    "malformed": malformed,
    "packages_seen": sorted(pkg_seen),
    "empty_patterns": empty_patterns,
    "timed_out": sorted(timed_out),
    "timed_out_running": timed_out_running,
    "failed": sorted(f"{p}::{t}" for (p, t), a in results.items() if a == "fail"),
    "passed": sorted(f"{p}::{t}" for (p, t), a in results.items() if a == "pass"),
    "skipped": sorted(f"{p}::{t}" for (p, t), a in results.items() if a == "skip"),
    "counts": {
        "tests": len(results),
        "pass": sum(1 for a in results.values() if a == "pass"),
        "fail": sum(1 for a in results.values() if a == "fail"),
        "skip": sum(1 for a in results.values() if a == "skip"),
    },
}
print(json.dumps(out))
PY
}

# --- 0. --self-test --------------------------------------------------------------------
#
# Drives write_judge's REAL code on a synthetic go test -json stream. The case that
# matters is a known-positive: a new failure whose NAME does not describe what broke.
#
# A negative control alone would not do here. "the gate passes a clean tree" is
# satisfied by a reporter that prints nothing ever, which is exactly the bug
# cleat#1428 is about -- the gate was green-or-red correctly for months while
# discarding the one line a reader needed.
if [ "${1:-}" = "--self-test" ]; then
  command -v python3 >/dev/null || { echo "tier2-gate: python3 required" >&2; exit 2; }
  # Same portability rule as the JUDGE temp file below -- and note this line had
  # the same bug, so the self-test could not have caught it: it shared the defect.
  TD="$(mktemp -d "${TMPDIR:-/tmp}/tier2selftest.XXXXXX")"
  # Guarded, and the guard is not paranoia -- it is the one case measured.
  #
  # With the old `mktemp -d -t tier2selftest`, GNU mktemp fails, TD is EMPTY,
  # and "$TD/judge.py" resolves to "/judge.py" -- which a root container can
  # write. So the self-test wrote the judge to the filesystem root, ran it, and
  # reported "5 cases pass, rc=0" ON THE BROKEN TREE, with mktemp's complaint
  # on stderr where nothing reads it. A self-test that shares the defect it is
  # meant to catch cannot catch it; this makes the empty path loud instead.
  if [ -z "$TD" ] || [ ! -d "$TD" ]; then
    echo "tier2-gate: SELF-TEST: could not create a temp dir -- not a pass" >&2
    exit 2
  fi
  trap 'rm -rf "$TD"' EXIT
  J="$TD/judge.py"; write_judge "$J"

  # A failing test whose output is a COMPILER error from another package, which is
  # the cleat#1428 shape: tests/manifests shells out to `go build ./cmd/cleat-worker`.
  cat > "$TD/in.json" <<'JSON'
{"Action":"run","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestDeploymentManifestsUseFlagsTheWorkerAccepts"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestDeploymentManifestsUseFlagsTheWorkerAccepts","Output":"=== RUN   TestDeploymentManifestsUseFlagsTheWorkerAccepts\n"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestDeploymentManifestsUseFlagsTheWorkerAccepts","Output":"    manifests_test.go:118: building cleat-worker: exit status 1\n"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestDeploymentManifestsUseFlagsTheWorkerAccepts","Output":"        cmd/cleat-worker/main.go:518:26: not enough arguments in call to dsnWithSchema\n"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestDeploymentManifestsUseFlagsTheWorkerAccepts","Output":"--- FAIL: TestDeploymentManifestsUseFlagsTheWorkerAccepts (0.61s)\n"}
{"Action":"fail","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestDeploymentManifestsUseFlagsTheWorkerAccepts"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestSomethingThatPasses","Output":"ok\n"}
{"Action":"pass","Package":"github.com/cleat-team/cleat/tests/manifests","Test":"TestSomethingThatPasses"}
JSON

  python3 "$J" "$TD/in.json" "./tests/..." > "$TD/verdict.json" 2>&1 || {
    echo "SELF-TEST FAIL: the judge errored:" >&2; cat "$TD/verdict.json" >&2; exit 1; }

  # st counts EVERY call, and every case calls it exactly once, so the final line reports a
  # computed number rather than a census someone has to remember to update.
  st_fails=0; st_n=0
  st() { # <label> <expr-result 0|1>
    st_n=$((st_n + 1))
    [ "$2" = "0" ] || { echo "SELF-TEST FAIL: $1" >&2; st_fails=$((st_fails + 1)); }
  }
  has() { python3 -c "
import json,sys
d=json.load(open(sys.argv[1]))
ex=d.get('failed_output',{}).get('tests/manifests::TestDeploymentManifestsUseFlagsTheWorkerAccepts')
sys.exit(0 if ex is not None and any(sys.argv[2] in l for l in ex) else 1)" "$TD/verdict.json" "$1"; }

  # KNOWN-POSITIVE: the compiler message must survive into the verdict.
  has "not enough arguments in call to dsnWithSchema"; st "the compiler message is dropped -- this is cleat#1428 itself" "$?"
  has "building cleat-worker"; st "the Fatalf line is dropped" "$?"

  # The framing lines are noise beside a name we print anyway.
  ! has "=== RUN"; st "=== RUN leaked into the excerpt" "$?"
  ! has "--- FAIL"; st "--- FAIL leaked into the excerpt" "$?"

  # VACUITY: an excerpt keyed on a PASSING test would mean the map is keyed wrong.
  python3 -c "
import json,sys
d=json.load(open(sys.argv[1]))
fo=d.get('failed_output')
if fo is None: print('no failed_output key at all'); sys.exit(1)
if 'tests/manifests::TestSomethingThatPasses' in fo: print('a passing test has an excerpt'); sys.exit(1)
if len(fo)!=1: print('expected exactly one excerpt, got', len(fo)); sys.exit(1)
" "$TD/verdict.json"; st "failed_output is keyed wrong or absent" "$?"

  # --- cleat#5423: a package that hit go test's -timeout must fail the gate -----------------
  #
  # Assertions read the TEXT as well as the status (CLAUDE.md, "could this check have
  # disagreed?"): a check can exit 1 for a different reason than the one it is named for.
  expect() { # <label> <want-rc> <got-rc> <output> [needle...]
    local label=$1 want=$2 got=$3 out=$4 n ok=0; shift 4
    [ "$got" = "$want" ] || ok=1
    for n in "$@"; do case "$out" in *"$n"*) ;; *) ok=1 ;; esac; done
    [ "$ok" = 0 ] || echo "  (rc=$got, output: $out)" >&2
    st "$label [want rc=$want; output must contain: $*]" "$ok"
  }
  vchk() { python3 -c "
import json,sys
d=json.load(open(sys.argv[1]))
sys.exit(0 if eval(sys.argv[2]) else 1)" "$1" "$2"; }

  # The go1.27 shape, MEASURED on a three-test module with -timeout 2s: the panic line is an
  # OUTPUT event attributed to the test in flight, no pass/fail/skip event exists for that
  # test, and the package gets one fail event with no Test. Three packages, three places the
  # panic line can land: a top-level test, a SUBTEST, and no test at all.
  cat > "$TD/to.json" <<'JSON'
{"Action":"run","Package":"github.com/cleat-team/cleat/tests/tA","Test":"TestA1"}
{"Action":"pass","Package":"github.com/cleat-team/cleat/tests/tA","Test":"TestA1"}
{"Action":"run","Package":"github.com/cleat-team/cleat/tests/tA","Test":"TestA2"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/tA","Test":"TestA2","Output":"panic: test timed out after 2s\n"}
{"Action":"fail","Package":"github.com/cleat-team/cleat/tests/tA","Elapsed":2.01}
{"Action":"pass","Package":"github.com/cleat-team/cleat/tests/tB","Test":"TestB1"}
{"Action":"run","Package":"github.com/cleat-team/cleat/tests/tB","Test":"TestB2/sub"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/tB","Test":"TestB2/sub","Output":"panic: test timed out after 2s\n"}
{"Action":"fail","Package":"github.com/cleat-team/cleat/tests/tB","Elapsed":2.01}
{"Action":"pass","Package":"github.com/cleat-team/cleat/tests/tC","Test":"TestC1"}
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/tC","Output":"panic: test timed out after 2s\n"}
{"Action":"fail","Package":"github.com/cleat-team/cleat/tests/tC","Elapsed":2.01}
JSON
  # SENTENCE-NOT-THING: a genuinely failing test whose own output quotes the message.
  cat > "$TD/quote.json" <<'JSON'
{"Action":"output","Package":"github.com/cleat-team/cleat/tests/tD","Test":"TestD","Output":"    x_test.go:9: upstream said panic: test timed out after 1s\n"}
{"Action":"fail","Package":"github.com/cleat-team/cleat/tests/tD","Test":"TestD"}
JSON
  python3 "$J" "$TD/to.json" "./tests/..." > "$TD/v_to.json" 2>&1 || { echo "SELF-TEST FAIL: judge errored on to.json" >&2; cat "$TD/v_to.json" >&2; exit 1; }
  python3 "$J" "$TD/quote.json" "./tests/..." > "$TD/v_quote.json" 2>&1 || { echo "SELF-TEST FAIL: judge errored on quote.json" >&2; cat "$TD/v_quote.json" >&2; exit 1; }
  python3 -c "
import json,sys
d=json.load(open(sys.argv[1])); del d['timed_out']; json.dump(d,open(sys.argv[2],'w'))" "$TD/verdict.json" "$TD/v_nokey.json"

  vchk "$TD/v_to.json" "d['timed_out']==['tests/tA','tests/tB','tests/tC'] and d['timed_out_running']=={'tests/tA':'TestA2','tests/tB':'TestB2/sub','tests/tC':''}"
  st "T1 known-positive: timeouts on a top-level test, a subtest and no test must all be recorded, with the test in flight" "$?"
  vchk "$TD/verdict.json" "d['timed_out']==[] and d['timed_out_running']=={}"
  st "T2 vacuity: a run with no timeout must report timed_out present and empty" "$?"
  vchk "$TD/v_quote.json" "d['timed_out']==[] and d['failed']==['tests/tD::TestD']"
  st "T3 sentence-not-thing: a failing test that quotes the message is not a timeout" "$?"

  out=$(check_timeouts "$TD/v_to.json" 2>&1); rc=$?
  expect "T4 check_timeouts must refuse a timed-out package and name it" 1 "$rc" "$out" "hit go test's -timeout" "tests/tA" "tests/tB" "tests/tC" "TestA2"
  out=$(check_timeouts "$TD/verdict.json" 2>&1); rc=$?
  [ -z "$out" ] || rc=9
  expect "T5 check_timeouts must be silent and 0 on a run with no timeout" 0 "$rc" "$out"
  out=$(check_timeouts "$TD/v_nokey.json" 2>&1); rc=$?
  expect "T5b check_timeouts on a verdict with no timed_out key is UNMEASURED, not a pass" 1 "$rc" "$out" "UNMEASURED:"

  # The static check. It reads the script ITSELF, so the fixtures below are DERIVED from the
  # real script at run time rather than written here as text: a literal in this block would
  # be scanned by T6 and is also counted by the derivation. Every needle below is built from
  # two adjacent quoted pieces, so this file never contains the text it searches for.
  cat > "$TD/static.py" <<'PYCHK'
import re, sys
lines = open(sys.argv[1]).read().split("\n")
# Join continuations, then ask questions about commands: drop comment lines after joining.
joined, buf = [], ""
for ln in lines:
    if ln.endswith("\\"):
        buf += ln[:-1] + " "
        continue
    joined.append(buf + ln)
    buf = ""
code = [l for l in joined if not l.lstrip().startswith("#")]
NEEDLE = '-time' + 'out "$TIER2_GO_TEST_TIMEOUT"'
GOTEST = re.compile(r"(^|[;&|(])\s*go test\b")
cmds = [l for l in code if GOTEST.search(l)]
if not cmds:
    print("FINDING: found no go test invocation -- not a pass")
for l in cmds:
    if NEEDLE not in l:
        print("FINDING: a go test invocation has no timeout flag: " + l.strip())
d_rx = re.compile(r'^\s*TIER2_GO_TEST_TIMEOUT="\$\{TIER2_GO_TEST_TIMEOUT:-(.*)\}"\s*$')
f_rx = re.compile(r'^TIER2_TIMEOUT_FLOOR_S=([0-9]+)\s*$')
d = [m.group(1) for m in (d_rx.match(l) for l in code) if m]
f = [m.group(1) for m in (f_rx.match(l) for l in code) if m]
if len(d) == 1:
    print("DEFAULT=" + d[0])
else:
    print("FINDING: expected exactly one default-timeout line, found %d" % len(d))
if len(f) == 1:
    print("FLOOR=" + f[0])
else:
    print("FINDING: expected exactly one floor line, found %d" % len(f))
# Call sites count only in the MAIN flow: after the block that handles the self-test flag.
st_marks = [i for i, l in enumerate(lines) if '= "--self-' + 'test" ]' in l]
main_start = None
if len(st_marks) == 1:
    for i in range(st_marks[0] + 1, len(lines)):
        if lines[i] == "fi":
            main_start = i + 1
            break
if main_start is None:
    print("UNMEASURED: could not find where the main flow starts")
    sys.exit(2)
main = [(i, l) for i, l in enumerate(lines[main_start:], main_start) if not l.lstrip().startswith("#")]
def at(rx):
    return [i for i, l in main if re.match(rx, l)]
first_run = min([i for i, l in main if GOTEST.search(l)] or [10**9])
t = at(r'\s*timeout_ok "\$TIER2_GO_TEST_TIMEOUT" \|\|')
if len(t) != 1 or t[0] > first_run:
    print("FINDING: timeout_ok is not called exactly once before the go test invocations")
c = at(r'\s*check_timeouts "\$VERDICT"(\s|$)')
v = at(r'VERDICT=')
if len(c) != 1 or not v or c[0] < v[0]:
    print("FINDING: check_timeouts is not called exactly once after VERDICT=")
PYCHK
  static_check() { # <file>: findings on stdout. rc 0 clean, 1 findings, 2 could not look
    local o rc d f bad=0
    o=$(python3 "$TD/static.py" "$1" 2>&1); rc=$?
    if [ "$rc" != 0 ]; then echo "UNMEASURED: the static check errored: $o"; return 2; fi
    d=$(sed -n 's/^DEFAULT=//p' <<< "$o"); f=$(sed -n 's/^FLOOR=//p' <<< "$o")
    grep '^FINDING' <<< "$o" && bad=1
    if [ -n "$d" ] && [ -n "$f" ] && ! timeout_ok "$d" "$f"; then
      echo "FINDING: default timeout '$d' is below the recorded floor (${f}s) or not a duration"; bad=1
    fi
    return $bad
  }
  derive() { # <name> <old> <new>: $TD/<name>.sh = the real script with ONE occurrence changed
    python3 - "$REPO_ROOT/scripts/tier2-gate.sh" "$TD/$1.sh" "$2" "$3" <<'PYDERIVE'
import sys
src, dst, old, new = open(sys.argv[1]).read(), sys.argv[2], sys.argv[3], sys.argv[4]
n = src.count(old)
if n != 1 or old == new:
    print("fixture not derived -- the known-positive would be vacuous: %r occurs %d time(s)" % (old, n))
    sys.exit(1)
open(dst, "w").write(src.replace(old, new, 1))
PYDERIVE
  }

  out=$(static_check "$REPO_ROOT/scripts/tier2-gate.sh" 2>&1); rc=$?
  expect "T6 the real script: every go test has the flag, the default is at the floor, both functions are called" 0 "$rc" "$out"
  # shellcheck disable=SC2016  # single quotes on purpose: these are literal text to search for
  O7='-time''out "$TIER2_GO_TEST_TIMEOUT" $ROOT_PKGS'
  # shellcheck disable=SC2016
  out=$(derive F7 "$O7" '$ROOT_PKGS' && static_check "$TD/F7.sh" 2>&1); rc=$?
  expect "T7 dropping the flag from the root invocation must be refused" 1 "$rc" "$out" "has no timeout flag"
  # shellcheck disable=SC2016
  O8=':-2''0m}'
  out=$(derive F8 "$O8" ':-10m}' && static_check "$TD/F8.sh" 2>&1); rc=$?
  expect "T8 lowering the default below the floor must be refused" 1 "$rc" "$out" "below the recorded floor"
  # shellcheck disable=SC2016
  O9='check_time''outs "$VERDICT"'
  out=$(derive F9 "$O9" 'true' && static_check "$TD/F9.sh" 2>&1); rc=$?
  expect "T9 a judge that is never asked about timeouts must be refused" 1 "$rc" "$out" "check_timeouts is not called"
  # shellcheck disable=SC2016
  O10='timeout_''ok "$TIER2_GO_TEST_TIMEOUT" ||'
  out=$(derive F10 "$O10" 'true ||' && static_check "$TD/F10.sh" 2>&1); rc=$?
  expect "T10 an override floor that is never enforced must be refused" 1 "$rc" "$out" "timeout_ok is not called"

  ok=0
  for v in 20m 1h 1200s 1h30m 19m60s; do timeout_ok "$v" || { echo "  timeout_ok refused '$v'" >&2; ok=1; }; done
  for v in 0 5m 1.5h "" 19m59s 20 1200 abc 20m-1; do
    ! timeout_ok "$v" || { echo "  timeout_ok accepted '$v'" >&2; ok=1; }
  done
  st "T11 timeout_ok accepts a duration of at least the floor and refuses 0, short, fractional, empty and malformed" "$ok"

  if [ "$st_fails" -gt 0 ]; then
    echo "tier2-gate: SELF-TEST: $st_fails of $st_n case(s) failed" >&2; exit 1
  fi
  echo "tier2-gate: SELF-TEST: $st_n cases pass"
  exit 0
fi

[ -f "$TIERS" ] || { echo "tier2-gate: $TIERS not found" >&2; exit 2; }
command -v python3 >/dev/null || { echo "tier2-gate: python3 is required to read go test -json" >&2; exit 2; }

# --- 1. CGO must be on --------------------------------------------------------------
# Same reason as tier 1, and it applies here too: CGO_ENABLED=0 removes
# NewWasmtimeBackend (//go:build cgo) from the build entirely, leaving NO WASM backend
# at all -- the //go:build !cgo stub returns ErrWasmtimeCGOUnavailable and cleat-worker
# exits 1. This comment said "silently runs everything on wazero" until 2026-09-13; that
# stopped being true when the wazero BACKEND was deleted in #459, and it is the opposite
# of what happens now. engine.Runtime is still a wazero runtime and still executes guest
# code for the CLI and dev tooling, so "wazero is gone" would be wrong too -- see
# CLAUDE.md, "One WASM backend, and a wazero runtime that is not it".
if [ "${CGO_ENABLED:-1}" = "0" ]; then
  fail "CGO_ENABLED=0 -- this removes the wasmtime backend entirely and silently
       substitutes wazero. Unset it or set it to 1."
fi

# --- 2. Read the manifest -----------------------------------------------------------
# Same awk shape as tier-gate.sh, including the load-bearing `next`: sub() rewrites $0,
# so without it the stripped line no longer matches /^    - / and the following rule's
# exit fires after the first entry. That bug shipped once in the tier-1 gate and made it
# test 1 of 11 packages while reporting healthily.
PKGS=$(awk '/^tier2:/{t=1} t&&/^  packages:/{p=1;next} p&&/^    - /{sub(/^    - /,"");print;next} p&&/^ *#/{next} p&&/^$/{next} p{exit}' "$TIERS")
[ -n "$PKGS" ] || { echo "tier2-gate: could not read tier2.packages from $TIERS" >&2; exit 2; }

NPKG=$(echo "$PKGS" | grep -c .)
NDECL=$(awk '/^tier2:/{t=1} t&&/^  packages:/{p=1;next} p&&/^    - /{n++;next} p&&/^ *#/{next} p&&/^$/{next} p{exit} END{print n+0}' "$TIERS")
if [ "$NPKG" != "$NDECL" ]; then
  echo "tier2-gate: extracted $NPKG package pattern(s) but tiers.yaml declares $NDECL" >&2
  exit 2
fi
note "tier2.packages: $(echo "$PKGS" | tr '\n' ' ')"

# known_failures entries are flat strings, "importpathsuffix::TestName", so that this
# gate can read them with awk and a reviewer can read them without a parser. The nested
# form (package: / tests: [...]) needs a real YAML library, and pyyaml is not installed
# on this repo's runners -- a gate that cannot parse its own manifest is worse than one
# whose manifest is slightly repetitive.
KNOWN=$(awk '/^tier2:/{t=1} t&&/^  known_failures:/{p=1;next} p&&/^    - /{sub(/^    - /,"");sub(/ *#.*$/,"");gsub(/"/,"");print;next} p&&/^ *#/{next} p&&/^$/{next} p{exit}' "$TIERS")
NKNOWN=$(printf '%s\n' "$KNOWN" | grep -c . || true)
note "tier2.known_failures: $NKNOWN entr(ies)"

# --- 2b. tier2.gated_by must still describe real jobs --------------------------------
# Some tier-2 suites are gated by a dedicated workflow rather than by this script,
# because that workflow enforces something stricter (a skip budget of 0). The mapping
# lives in tiers.yaml so the coverage is auditable, and the risk of any such mapping is
# that it rots: rename the job and the manifest goes on claiming coverage while the
# required status check it names is never reported, which blocks every pull request and
# looks exactly like a check that is merely slow.
#
# So assert the job name still exists in the workflow file the manifest names. This
# cannot verify the job is still *required* -- that is branch-protection state, not in
# the tree -- and saying so is the point rather than implying a stronger check.
GATED=$(awk '/^tier2:/{t=1} t&&/^  gated_by:/{p=1;next}
             p&&/^    - suite: /{s=$0; sub(/^    - suite: /,"",s); next}
             p&&/^      job: /{j=$0; sub(/^      job: /,"",j); gsub(/"/,"",j); next}
             p&&/^      workflow: /{w=$0; sub(/^      workflow: /,"",w); print j "\t" w; next}
             p&&/^  [a-z_]+:/{exit} p{next}' "$TIERS")

if [ -n "$GATED" ]; then
  NG=$(printf '%s\n' "$GATED" | grep -c . || true)
  note "tier2.gated_by: $NG suite(s) gated by a dedicated job"
  while IFS=$'\t' read -r job wf; do
    [ -n "$job" ] || continue
    if [ ! -f "$REPO_ROOT/$wf" ]; then
      fail "tier2.gated_by names workflow '$wf', which does not exist"
    elif ! grep -qF "$job" "$REPO_ROOT/$wf"; then
      fail "tier2.gated_by claims '$job' gates a suite, but no job by that name exists in
       $wf. Either the job was renamed and the manifest was not, or the coverage is
       gone. A required status check nobody reports blocks every pull request."
    else
      note "  gated by '$job' ($wf)"
    fi
  done <<< "$GATED"
fi

if [ "$FAILED" = "1" ] && [ "$MEASURE" = "0" ]; then
  echo "tier2-gate: refusing to run -- tier2.gated_by is not describing this tree." >&2
  exit 1
fi

# --- 2c. Report unset DSNs, but do not fail on them -----------------------------------
# Tier 1 asserts its dialects connect and refuses to run otherwise. Tier 2 cannot: it
# permits skips by contract, so an absent DSN is a legitimate reason for a test not to
# run and turning that into a failure would misread the tier.
#
# But the asymmetry CLAUDE.md opens with still applies here, just more quietly. Measured
# 2026-08-07 on the same tree, same command: with all DSNs set this gate reports
# skip=7; with none set it reports skip=33 and still exits 0. Both print "tier 2 green".
# So name what is unset, next to the skip count, rather than letting a reader infer that
# a green run exercised three dialects when it exercised one.
UNSET_DSNS=""
for v in CLEAT_TEST_POSTGRES CLEAT_TEST_DB CLEAT_TEST_MYSQL CLEAT_TEST_MSSQL; do
  [ -z "$(eval "echo \"\${$v:-}\"")" ] && UNSET_DSNS="$UNSET_DSNS $v"
done
if [ -n "$UNSET_DSNS" ]; then
  note "NOTE: unset DSN(s):$UNSET_DSNS"
  note "      Tier 2 permits skips, so this will not fail -- but tests keyed on those"
  note "      dialects will skip and the run will still say green. Compare the skip"
  note "      count below against a run with them set before trusting it."
fi

# --- 3. Run ---------------------------------------------------------------------------
# Refuse an override that reopens the cliff BEFORE spending the run on it (`0` is "no
# timeout" to Go, and a short value cuts tests/csharp silently -- see the top of this file).
timeout_ok "$TIER2_GO_TEST_TIMEOUT" || {
  echo "tier2-gate: TIER2_GO_TEST_TIMEOUT='$TIER2_GO_TEST_TIMEOUT' is not a duration of at least ${TIER2_TIMEOUT_FLOOR_S}s (Nh/Nm/Ns form)" >&2
  exit 2
}
LOG="${TIER2_GATE_LOG:-$REPO_ROOT/tier2-gate.log}"
JSON="${TIER2_GATE_JSON:-$REPO_ROOT/tier2-gate.json}"
: > "$LOG"; : > "$JSON"

# -p 1 for the same reason tier 1 needs it: engine/testutil's CleanupPostgresTestData is
# an unqualified DELETE FROM across eleven tables, so packages run concurrently against
# one database delete each other's fixtures mid-test.
#
# -json rather than -v: attributing a test to its package from -v output means tracking
# interleaved state across lines, and gets it wrong for parallel subtests. -json carries
# Package and Test on every event.
#
# MODDIRS is read here, before the root run, so the root run can exclude any declared
# pattern that is actually a separate module (e.g. "./examples/..." once examples/ got
# its own go.mod). `go test ./examples/...` from the root does not silently match zero
# packages -- it fails outright: "directory prefix examples does not contain main module
# or its selected dependencies", reported as a synthetic failing "package" with no Test
# field. go test still runs every OTHER pattern in the same invocation (verified: the
# other five run and report normally), so this does not starve them, but there is no
# reason to invite the noise when the module is about to be tested for real, on its own,
# below. That loop writes into the same $JSON, so the "must run" check after this section
# still finds real results under the excluded pattern's prefix -- it reads combined JSON
# by package-path prefix, not by which command produced a given line.
MODDIRS=$(awk '/^tier2:/{t=1} t&&/^  modules:/{p=1;next} p&&/^    - dir: /{sub(/^    - dir: /,"");print;next} p&&/^      /{next} p&&/^ *#/{next} p&&/^$/{next} p{exit}' "$TIERS")

ROOT_PKGS=""
for p in $PKGS; do
  pre="$(echo "$p" | sed 's|^\./||; s|/\.\.\.$||')"
  in_moddir=0
  for md in $MODDIRS; do
    case "$pre" in
      "$md" | "$md"/*) in_moddir=1 ;;
    esac
  done
  [ "$in_moddir" = 1 ] || ROOT_PKGS="$ROOT_PKGS
$p"
done

note "running: go test -json -count=1 -p 1 -timeout $TIER2_GO_TEST_TIMEOUT (per test binary) ..."
if [ -n "$(printf '%s' "$ROOT_PKGS" | tr -d '[:space:]')" ]; then
  # shellcheck disable=SC2086
  (cd "$REPO_ROOT" && go test -json -count=1 -p 1 -timeout "$TIER2_GO_TEST_TIMEOUT" $ROOT_PKGS) >> "$JSON" 2>>"$LOG"
else
  note "no root-module patterns left after excluding declared tier2.modules dirs"
fi

for md in $MODDIRS; do
  [ -f "$REPO_ROOT/$md/go.mod" ] || { fail "tiers.yaml names tier-2 module '$md' but $md/go.mod does not exist"; continue; }
  note "running module: $md"
  (cd "$REPO_ROOT/$md" && go test -json -count=1 -p 1 -timeout "$TIER2_GO_TEST_TIMEOUT" ./...) >> "$JSON" 2>>"$LOG"
done

# --- 4. Judge --------------------------------------------------------------------------

# `mktemp "$dir/name.XXXXXX"`, NOT `mktemp -t name`. BSD mktemp appends the
# random suffix for you; GNU mktemp refuses -- "too few X's in template" -- and
# this script runs `set -uo pipefail` WITHOUT -e, so the failure does not abort.
# JUDGE is then empty, `python3 ""` writes an error into the verdict, and the
# gate reports "could not parse the run" with a stderr dump of the go output
# that has nothing to do with the cause. Measured 2026-09-13:
#
#   macOS (BSD)   mktemp -t tier2judge   ->  /var/folders/.../tier2judge.Y9rQGHBKHu
#   ubuntu:24.04  mktemp -t tier2judge   ->  too few X's in template, exit 1
#
# Local self-test green, CI red, on the same script.
JUDGE="$(mktemp "${TMPDIR:-/tmp}/tier2judge.XXXXXX")"
trap 'rm -f "$JUDGE"' EXIT
if [ -z "$JUDGE" ] || [ ! -f "$JUDGE" ]; then
  echo "tier2-gate: could not create a temp file for the judge" >&2
  exit 2
fi
write_judge "$JUDGE"
if [ ! -s "$JUDGE" ]; then
  echo "tier2-gate: the judge was written empty -- refusing to run it" >&2
  exit 2
fi
python3 "$JUDGE" "$JSON" "$PKGS" > "$REPO_ROOT/.tier2-verdict" 2>&1

VERDICT="$REPO_ROOT/.tier2-verdict"
python3 -c "import json,sys; json.load(open(sys.argv[1]))" "$VERDICT" 2>/dev/null || {
  echo "tier2-gate: could not parse the run. First 40 lines of stderr:" >&2
  head -40 "$LOG" >&2
  exit 2
}

read_field() { python3 -c "
import json,sys
d=json.load(open('$VERDICT'))
v=d
for k in sys.argv[1].split('.'): v=v[k]
print('\n'.join(v) if isinstance(v,list) else v)" "$1"; }

TESTS=$(read_field counts.tests)
PASSN=$(read_field counts.pass)
FAILN=$(read_field counts.fail)
SKIPN=$(read_field counts.skip)
MALFORMED=$(read_field malformed)

echo
note "ran=$TESTS pass=$PASSN fail=$FAILN skip=$SKIPN   (json: $JSON)"
[ "$MALFORMED" = "0" ] || note "warning: $MALFORMED unparseable line(s) in the json stream"

# 4a. "Must run" -- a declared pattern under which nothing at all executed.
EMPTY=$(read_field empty_patterns)
if [ -n "$EMPTY" ]; then
  note "declared patterns that ran ZERO tests:"
  printf '%s\n' "$EMPTY" | while IFS= read -r p; do [ -n "$p" ] && note "    $p"; done
  fail "tier 2's contract is 'must run'. Nothing at all executed under the pattern(s)
       above, which go test reports as ok. Either the suite has no tests, or a build tag
       or env switch excluded all of them -- both are the failure this gate exists to
       catch. Do not silence this by deleting the entry from tier2.packages: a component
       nobody runs is a tier-3 component, and moving it there is the honest fix."
fi

if [ "$TESTS" = "0" ]; then
  fail "tier 2 ran zero tests in total. That is not a pass."
fi

# 4a2. A package whose go test binary timed out is a failure, not a partial result.
check_timeouts "$VERDICT"

# 4b. Every failure must be known.
FAILED_LIST=$(read_field failed)
NEWFAIL=""
if [ -n "$FAILED_LIST" ]; then
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    if grep -qxF "$f" <<< "$KNOWN"; then
      note "known failure (allowed): $f"
    else
      NEWFAIL="$NEWFAIL$f"$'\n'
    fi
  done <<< "$FAILED_LIST"
fi

if [ -n "$NEWFAIL" ]; then
  echo
  note "NEW failures, not in tier2.known_failures:"
  # WHY THE OUTPUT AND NOT JUST THE NAME. cleat#1428. A name alone is not always
  # a description of what broke, and the worst case is not a rare one:
  # tests/manifests' workerFlagSet shells out to `go build ./cmd/cleat-worker`
  # to enumerate real flags, so ANY compile error anywhere in that package lands
  # on TestDeploymentManifestsUseFlagsTheWorkerAccepts -- a name about
  # deployment manifests.
  #
  # A reader meeting that with no detail has a plausible story ("the manifests
  # test is flaky in the queue") and a SANCTIONED mechanism for acting on it:
  # tier 2's contract invites adding a new failure to known_failures with a
  # justification. Taking it would bury a compile error behind a ledger entry --
  # CLAUDE.md's "a documented failure mode absorbs every instance of its
  # symptom", with the known-failures list as the absorber.
  #
  # The gate already had the answer. The verdict builder parses every event and
  # discarded Action == "output". Measured on the reproduction: the compiler
  # message is present, and attributed to the test rather than the package,
  # because the build runs inside the test body.
  #
  # KNOWN failures stay quiet, deliberately. They are expected, there can be
  # dozens, and printing their output would bury the new one -- which is this
  # item's own failure mode, one level up.
  printf '%s' "$NEWFAIL" | while IFS= read -r f; do
    [ -n "$f" ] || continue
    note "    $f"
    python3 -c "
import json,sys
d=json.load(open('$VERDICT'))
for line in d.get('failed_output', {}).get(sys.argv[1], []):
    print('        ' + line)" "$f" | while IFS= read -r l; do note "$l"; done
  done
  fail "the failures above are regressions. Fix them, or add them to
       tier2.known_failures with an item reference and an owner and say in the PR why
       the list is growing -- tier2.contract requires a written justification for that.
       Read the output printed under each name first: a failure here is not always
       about the thing the test is named after (cleat#1428)."
fi

# 4c. Every known failure must still fail. This is what makes "can only shrink" real.
#
# THE MEMBERSHIP TESTS BELOW USE A HERE-STRING, NOT `printf ... | grep -q`, AND THAT
# IS NOT A STYLE CHOICE.
#
# They read `if printf '%s\n' "$PASSED_LIST" | grep -qxF "$k"` until 2026-08-08, and
# that construct reports the OPPOSITE of the truth under this script's own `set -o
# pipefail` (line 47), whenever the match is near the front of a large list:
#
#   * printf writes $PASSED_LIST -- 74 KB, 1565 lines -- in one write() into the pipe;
#   * grep -q finds the match early and closes its read end while most of it is still
#     unwritten;
#   * printf dies of SIGPIPE (141);
#   * pipefail takes the pipeline's status from the non-zero member, so a SUCCESSFUL
#     match reports failure.
#
# So a known failure that had been FIXED fell through to the `else` and was reported as
# "did not run at all -- renamed, deleted, or filtered out", sending the reader after a
# filtering bug that does not exist. Observed on the six examples/dag entries the moment
# they were fixed: they sort to lines 14-26 of 1565, which is exactly the shape that
# triggers it.
#
# Three things make this hard to catch, all of them worth knowing before "simplifying"
# this back:
#
#   * It is data-dependent, not flaky. A short list does not trigger it (printf finishes
#     first) and a match on the LAST line does not either (grep must read everything).
#     Only "large list, early match" does -- and it is then 100% reproducible.
#   * zsh does not reproduce it. An interactive check pasted into a zsh prompt reports
#     `pipestatus=(0 0)` and looks fine; the script runs under bash, where it is (141 0).
#   * The gate still FAILED, correctly -- only its explanation was wrong. Which is why it
#     survived: nobody re-reads the reason a red build is red.
#
# A here-string has no producer process, so there is nothing for pipefail to misread.
# Line 295 has the identical shape and got the same fix; $KNOWN is small enough today
# that it was not yet triggering, which is not a reason to leave it.
PASSED_LIST=$(read_field passed)
SKIPPED_LIST=$(read_field skipped)
FIXED=""
if [ -n "$KNOWN" ]; then
  while IFS= read -r k; do
    [ -n "$k" ] || continue
    if grep -qxF "$k" <<< "$PASSED_LIST"; then
      FIXED="$FIXED$k (now passes)"$'\n'
    elif ! grep -qxF "$k" <<< "$FAILED_LIST"; then
      if grep -qxF "$k" <<< "$SKIPPED_LIST"; then
        FIXED="$FIXED$k (now skips -- a skip is not a failure, so this entry is wrong)"$'\n'
      else
        FIXED="$FIXED$k (did not run at all -- renamed, deleted, or filtered out)"$'\n'
      fi
    fi
  done <<< "$KNOWN"
fi

if [ -n "$FIXED" ]; then
  echo
  note "stale tier2.known_failures entries:"
  printf '%s' "$FIXED" | while IFS= read -r f; do [ -n "$f" ] && note "    $f"; done
  fail "the entries above no longer describe this tree. tier2.contract says the list may
       only shrink; an entry that does not fail is a false statement in the manifest and
       hides the next regression in the same test. Delete them."
fi

echo
if [ "$FAILED" = "1" ]; then
  if [ "$MEASURE" = "1" ]; then
    note "--measure: reporting only, not failing the build"
    note "baseline candidates for tier2.known_failures:"
    printf '%s\n' "$FAILED_LIST" | while IFS= read -r f; do [ -n "$f" ] && echo "    - \"$f\""; done
    exit 0
  fi
  exit 1
fi

note "tier 2 green: $PASSN passed, $FAILN failed (all known), $SKIPN skipped, 0 regressions"
