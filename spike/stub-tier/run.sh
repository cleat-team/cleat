#!/usr/bin/env bash
# The one command for the stub-tier spike (cleat#5003): build the stub worker, run
# the unmodified contract suite against it, check what passed and what was
# reported unmeasured, then fetch the served capabilities over HTTP.
#
#   spike/stub-tier/run.sh        (from the repository root)
#
# Exit 0: complete. 1: a finding or failure (INCOMPLETE). 2: UNMEASURED, meaning
# the evidence could not be read; that is a failure of this runner, not a finding.
set -uo pipefail

# Step 0: credentials out of the environment, first. contract/validate reads
# CLEAT_API_KEY_FILE in preference to CLEAT_API_KEY, so unsetting one is not enough.
unset CLEAT_API_KEY CLEAT_API_KEY_FILE
# Step 2 (early, so nothing below can reach a database): no DSN.
unset CLEAT_TEST_POSTGRES CLEAT_TEST_MYSQL CLEAT_TEST_MSSQL CLEAT_TEST_DB

cd "$(git rev-parse --show-toplevel)" || exit 2
out=$(mktemp -d "${TMPDIR:-/tmp}/stub-tier-XXXXXX") || exit 2
stubpid=""
# main runs in a pipeline subshell, so a variable it sets is invisible here; the
# worker's pid goes through a file, and the trap stops it and waits for it to exit
# before the scratch directory it writes to is deleted.
# shellcheck disable=SC2329  # invoked by the EXIT trap below
cleanup() {
  if [ -s "$out/stub.pid" ]; then
    local p; p=$(cat "$out/stub.pid")
    kill "$p" 2>/dev/null
    for _ in $(seq 1 50); do kill -0 "$p" 2>/dev/null || break; sleep 0.1; done
    kill -9 "$p" 2>/dev/null
  fi
  rm -rf "$out"
}
trap cleanup EXIT

main() {
  echo "[CLEAT_API_KEY=unset CLEAT_API_KEY_FILE=unset CLEAT_TEST_*=unset tree=$(git rev-parse --short HEAD)]"
  make wasmtime-archive >"$out/archive.log" 2>&1 || { echo "UNMEASURED: make wasmtime-archive failed"; tail -5 "$out/archive.log"; echo 2 >"$out/rc"; return; }
  go build -tags stubtier -o "$out/stub-worker" ./spike/stub-tier || { echo "UNMEASURED: stub build failed"; echo 2 >"$out/rc"; return; }
  go build -o "$out/cleat" ./cmd/cleat || { echo "UNMEASURED: cleat build failed"; echo 2 >"$out/rc"; return; }

  # Step 5: the unmodified suite.
  STUB_TIER_TRACE="$out/trace.jsonl" CLEAT_CONTRACT_STUB_WORKER="$out/stub-worker" \
    go test -count=1 -p 1 -timeout=900s -json -v ./tests/contractsuite >"$out/t.json" 2>"$out/t.err"
  echo "$?" >"$out/suite_rc"

  cat >"$out/analyse.py" <<'PYEOF'
import json, re, sys
t_json, trace, rc = sys.argv[1], sys.argv[2], int(sys.argv[3])
IN = ["TestStartWorkflowAndReadItsResult", "TestASignalWakesASuspendedWorkflow", "TestADurableTimerFires",
      "TestAReadOfAnotherTenantsRunIsRefused", "TestAnIdempotentRestartReturnsTheSameRun"]
OUT = {
 "TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere": "needs two workers sharing one store and a reclaim of a held run; the stub has one worker loop and no leases",
 "TestARedeployOfANewVersionWhileARunIsInFlight": "needs an in-flight run pinned to its version across a redeploy; the stub does not implement version pinning",
 "TestAChildWorkflowCompletes": "needs the child-workflow host calls; the stub implements none",
 "TestAStepErrorSurfacesInTheRunsResult": "needs service calls through the bench service URL; the stub makes no outbound calls",
 "TestACancelledRunReportsCancelled": "needs the cancel route and cancellation; the stub implements neither",
 "TestTheSuitesRoutesAreDocumented": "needs an OpenAPI document; serving one would claim routes the stub does not serve",
}
ev = []
for l in open(t_json):
    try: ev.append(json.loads(l))
    except ValueError: pass
def redact(s):
    s = re.sub(r"(Key:\s*)\S+", r"\1<ephemeral-key>", s)
    return re.sub(r"(Bearer )\S+", r"\1<ephemeral-key>", s)
print("=== suite output (verbatim, go test -v; ephemeral keys replaced by <ephemeral-key>) ===")
for e in ev:
    if e.get("Action") != "output": continue
    sys.stdout.write(redact(e["Output"]))
print("=== end suite output ===")
act = {}; out = {}
for e in ev:
    t = e.get("Test")
    if t and e.get("Action") in ("pass", "fail", "skip"): act[t] = e["Action"]
    if t and e.get("Action") == "output": out[t] = out.get(t, "") + e["Output"]
testfail = sum(1 for e in ev if e.get("Action") == "fail" and "Test" in e)
pkgfail = sum(1 for e in ev if e.get("Action") == "fail" and "Test" not in e)
raw = open(t_json).read()
bad = []
def chk(name, ok, detail):
    print(("PASS" if ok else "FAIL"), name, detail)
    if not ok: bad.append(name)
chk("C1", rc == 0, "[suite_rc=%d]" % rc)
chk("C2", testfail == 0 and pkgfail == 0, "[test-level fail=%d package-level fail=%d build-failed=%d timeout=%s]" % (
    testfail, pkgfail, raw.count("build failed"), "yes" if "panic: test timed out" in raw else "no"))
ok3 = True
for n in IN:
    a = act.get(n + "/stub", "never ran")
    print("   C3", n + "/stub", a)
    ok3 &= a == "pass"
chk("C3", ok3, "[five named scenarios must each pass]")
ok4 = True
for n, why in OUT.items():
    a = act.get(n + "/stub", "never ran")
    msg = "stub: UNMEASURED on the stub tier: " + why
    good = a == "skip" and msg in out.get(n + "/stub", "")
    print("   C4", n + "/stub", a, "reason-ok" if good else "REASON MISSING OR DIFFERENT")
    if good: print("      " + msg)
    ok4 &= good
extra = [t for t, a in act.items() if t.endswith("/stub") and a == "skip" and t[:-5] not in OUT]
for t in extra: print("   C4 extra skip outside the six:", t)
chk("C4", ok4 and not extra, "[six named skips with reasons, none outside them]")
rows = []
try:
    rows = [json.loads(l) for l in open(trace) if l.strip()]
except OSError:
    pass
if not rows:
    print("UNMEASURED C5: no trace"); sys.exit(2)
ok5 = True
for prefix in ("contracttimer-", "contractsignal-"):
    mine = [r for r in rows if r["def"].startswith(prefix)]
    by = {}
    for r in mine: by.setdefault(r["run"], []).append(r)
    good = any(len(v) >= 2 and v[0]["outcome"] == "suspended" and v[-1]["outcome"] == "done" for v in by.values())
    print("   C5", prefix, [(r["attempt"], r["outcome"], r["replayed_events"]) for v in by.values() for r in v])
    ok5 &= good
chk("C5", ok5, "[each of the timer and signal runs: >=2 attempts, first suspended, last done; replayed_events shows the history re-read]")
recovered = [r for r in rows if r["attempt"] >= 2 and r["replayed_events"] == 0]
print("   (runs recovered after a SIGKILLed worker, attempt>=2 with no history:", len(recovered), ")")
sys.exit(1 if bad else 0)
PYEOF
  python3 -I "$out/analyse.py" "$out/t.json" "$out/trace.jsonl" "$(cat "$out/suite_rc")"
  local arc=$?
  [ "$arc" = 2 ] && { echo 2 >"$out/rc"; return; }
  local failed=""
  [ "$arc" != 0 ] && failed="C1-C5"

  # Step 8: the capabilities route, over HTTP.
  local dd="$out/serve-data"; mkdir -p "$dd"
  "$out/stub-worker" --driver=stub --db="$dd" --migrate-only || { echo "UNMEASURED: migrate-only failed"; echo 2 >"$out/rc"; return; }
  "$out/stub-worker" --driver=stub --db="$dd" --generate-api-key=00000000-0000-0000-0000-000000000000 \
    | sed -n 's/^Key:[[:space:]]*//p' >"$out/key"
  chmod 600 "$out/key"
  [ -s "$out/key" ] || { echo "UNMEASURED: no key minted"; echo 2 >"$out/rc"; return; }
  printf 'Authorization: Bearer %s\n' "$(cat "$out/key")" >"$out/auth.hdr"; chmod 600 "$out/auth.hdr"
  "$out/stub-worker" --driver=stub --db="$dd" --api-addr=127.0.0.1:0 2>"$out/stub.log" &
  stubpid=$!
  echo "$stubpid" >"$out/stub.pid"
  local addr=""
  for _ in $(seq 1 100); do
    addr=$(python3 -I -c '
import json,sys
for l in open(sys.argv[1]):
    try: r=json.loads(l)
    except ValueError: continue
    if r.get("msg")=="HTTP API listening": print(r["addr"]); break' "$out/stub.log")
    [ -n "$addr" ] && break; sleep 0.1
  done
  [ -n "$addr" ] || { echo "UNMEASURED: the stub did not report an address"; echo 2 >"$out/rc"; return; }
  echo "=== GET /api/admin/capabilities (served form, verbatim) ==="
  curl -fsS -H @"$out/auth.hdr" "http://$addr/api/admin/capabilities" >"$out/caps.json" || { echo "FAIL C6: route did not answer 200"; failed="$failed C6"; }
  cat "$out/caps.json"; echo
  python3 -I - "$out/caps.json" spike/stub-tier/capabilities.yaml <<'PYEOF' || failed="$failed C6"
import json, re, sys
d = json.load(open(sys.argv[1]))
ids = set(d["capabilities"]) | {e["id"] for e in d["disabled"]} | {e["id"] for e in d["unavailable"]}
file_ids = set(re.findall(r"^\s+- ([a-z][\w.\-]+)\s*$", open(sys.argv[2]).read(), re.M))
ok = d["deployment_tier"] == "stub" and ids == file_ids and \
     not (set(d["capabilities"]) & {e["id"] for e in d["disabled"]}) and \
     not (set(d["capabilities"]) & {e["id"] for e in d["unavailable"]})
print("PASS" if ok else "FAIL", "served-form check [tier=%s served=%d file-form ids=%d R4(ii) union equal=%s]" % (
    d["deployment_tier"], len(d["capabilities"]), len(file_ids), ids == file_ids))
sys.exit(0 if ok else 1)
PYEOF
  echo "=== R2 non-conforming record (verbatim) ==="
  grep '"capabilities: non-conforming' "$out/stub.log" | head -1

  # C6a, the known-positive for step 0: CLEAT_API_KEY_FILE takes precedence, so
  # a wrong key in a file must produce a 401 even with the right key in the env.
  # The file is ours, holds nothing secret, and no existing credential file is named.
  echo "not-a-key" >"$out/wrong-key"; chmod 600 "$out/wrong-key"
  mkdir -p "$out/guests"
  for g in contractbasic contracttimer contractsignal; do
    go run ./cmd/cleat build --target go --version 1 -o "$out/guests/$g" "./tests/contractsuite/testdata/$g" >/dev/null 2>&1 \
      || { echo "UNMEASURED: building $g failed"; echo 2 >"$out/rc"; return; }
  done
  local basic; basic=$(find "$out/guests/contractbasic" -name "*.wasm" | head -1)
  local n401a n401b
  n401a=$(grep -c '"http 401"' "$out/stub.log")
  (export CLEAT_API_KEY; CLEAT_API_KEY="$(cat "$out/key")"; CLEAT_API_KEY_FILE="$out/wrong-key" "$out/cleat" capability-check --worker-url "http://$addr" "$basic" >/dev/null 2>&1)
  n401b=$(grep -c '"http 401"' "$out/stub.log")
  if [ "$n401b" -gt "$n401a" ]; then
    echo "PASS C6a [a wrong key in CLEAT_API_KEY_FILE beats the right key in CLEAT_API_KEY: 401s $n401a -> $n401b]"
  else
    echo "UNMEASURED C6a: could not show the file variable takes precedence"; echo 2 >"$out/rc"; return
  fi
  for g in contractbasic contracttimer contractsignal; do
    local w; w=$(find "$out/guests/$g" -name "*.wasm" | head -1)
    echo "=== capability-check $g [CLEAT_API_KEY=unset CLEAT_API_KEY_FILE=<scratch file holding the ephemeral key>] ==="
    CLEAT_API_KEY_FILE="$out/key" "$out/cleat" capability-check --worker-url "http://$addr" "$w" 2>&1
    local crc=$?
    echo "exit status: $crc"
    if [ "$crc" = 2 ]; then echo "UNMEASURED: capability-check could not measure $g"; echo 2 >"$out/rc"; return; fi
  done
  case " $failed " in *" C6 "*) ;; *) echo "PASS C6 [route answered 200; no capability-check exited 2; exit 1 is a finding about the stub, recorded in the findings document]" ;; esac
  kill "$stubpid" 2>/dev/null; stubpid=""; rm -f "$out/stub.pid"
  if [ -n "$failed" ]; then echo "RESULT: INCOMPLETE - $failed" >"$out/result"; echo 1 >"$out/rc"; else echo "RESULT: COMPLETE" >"$out/result"; echo 0 >"$out/rc"; fi
}

# The output is redacted as it is printed. The check on it comes after: the
# runner exits 2 if the ephemeral key appears anywhere in what was printed. There
# is no known-positive probe for the redaction before the run; that is recorded in
# the findings document as not done.
main 2>&1 | python3 -I -c '
import re,sys
for l in sys.stdin:
    sys.stdout.write(re.sub(r"(Bearer )\S+", r"\1<ephemeral-key>", l)); sys.stdout.flush()' | tee "$out/printed.txt"
rc=$(cat "$out/rc" 2>/dev/null || echo 2)
if [ -s "$out/key" ] && grep -qF -- "$(cat "$out/key")" "$out/printed.txt"; then
  echo "UNMEASURED: redaction failed (the ephemeral key appears in the printed output)"; exit 2
fi
[ -s "$out/result" ] && cat "$out/result"
[ "$rc" = 2 ] && echo "UNMEASURED: see above; this is a failure of the runner, not a finding about the stub"
exit "$rc"
