#!/usr/bin/env bash
# shellcheck disable=SC2016   # the sed expressions are single-quoted on purpose; $ in them is a regex anchor or a literal
# cleat#4426 rule 6: break one guard at a time in a COPY of the harness, run the designated self-test, and check it goes red for the stated reason.
# Prints RED / SURVIVED / NOT APPLIED / BROKE per mutant (BROKE = the copy no longer parses or the run crashed, which proves nothing), exits non-zero unless
# every mutant is RED, then runs the tracked tests once, unmutated, to show the restore.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); work=$(mktemp -d "${TMPDIR:-/tmp}/rdpss-mut.XXXXXX") || exit 2; trap 'rm -rf "$work"' EXIT
rc=0
# parses <file>: a mutant that does not parse is BROKE before any test runs, so a syntax error can never score RED by printing the designated case name
parses() { case $1 in *.sh) bash -n "$1" 2>/dev/null ;; *.py) python3 -I -c 'import sys; compile(open(sys.argv[1]).read(), sys.argv[1], "exec")' "$1" 2>/dev/null ;; *) true ;; esac; }
# mutant <name> <file> <sed -E expression> <test: judge_test|drive_test|fit|interrupt> <grep for the red line> [RDPSS_CASES for `interrupt`]
mutant() {
  local name=$1 file=$2 expr=$3 test=$4 want=$5 cases=${6:-} out
  [ -z "${MUT_ONLY:-}" ] || [[ $name =~ $MUT_ONLY ]] || return 0   # MUT_ONLY=<regex>: run only the mutants whose name matches
  rm -rf "${work:?}/c"; mkdir "$work/c"; cp "$here"/* "$work/c/"
  sed -E "$expr" "$here/$file" >"$work/c/$file"
  if cmp -s "$here/$file" "$work/c/$file"; then echo "NOT APPLIED  $name"; rc=1; return; fi
  parses "$work/c/$file" || { echo "BROKE        $name  (the mutated $file does not parse)"; rc=1; return; }
  case $test in judge_test) out=$(python3 -I "$work/c/judge_test.py" 2>&1) ;; drive_test) out=$(python3 -I "$work/c/drive_test.py" 2>&1) ;; fit) out=$(python3 -I "$work/c/fit.py" --self-test 2>&1) ;; interrupt) out=$(RDPSS_CASES="$cases" bash "$work/c/interrupt_test.sh" 2>&1) ;; esac
  if grep -Eq 'Traceback|SyntaxError' <<<"$out" && ! grep -Eq "$want" <<<"$out"; then echo "BROKE        $name"; rc=1
  elif grep -Eq "$want" <<<"$out"; then echo "RED          $name  ($(grep -Em1 "$want" <<<"$out" | cut -c1-110))"
  else echo "SURVIVED     $name"; rc=1; fi
}
clause() { # a clause's predicate forced true
  mutant "clause $1 off" judge.py 's/^([[:space:]]*\("'"$1"'", \([^)]*\), lambda o, c: )/\1True or /' judge_test "FAIL $2"
}
clause held_count held_count
clause charge_stable charge_stable
clause budget_fixed budget_wrong
clause charge_measured charge_fallback_live16
clause guest_effective charge_fallback_idle
clause swap swap
clause cgroup_max cgroup_max
clause alone alone
clause ws_present ws_missing_base
clause pss_present pss_missing_held
clause identity_config binary_hash_differs
clause guest_requested stored_input_wrong
clause monitor_total monitor_total_vm
clause no_refusals evicted_mid_row
clause under_soft_limit pressure_m4
clause worker_restart restart_final_only
mutant "own containers not excluded from neighbours" drive.py 's/if i not in own_ids\]/if True]/' judge_test "FAIL alone"
mutant "alone: transient DB window 24h -> 0" drive.py 's/age < 86400: blocked = True/age < 0: blocked = True/' judge_test "FAIL alone: a 5-minute"
mutant "start envelope loses entry_point" drive.py 's/"entry_point": "hold_then_sleep", //' judge_test "FAIL start_body"
mutant "start envelope flat (no nested input)" drive.py 's/"input": \{"mb": mb, "ms": 120000\}/"mb": mb, "ms": 120000/' judge_test "FAIL start_body"
mutant "fit: T1 comparison off" fit.py 's/t1 = min\(sl\["charge"\]\) >= max/t1 = True or min(sl["charge"]) >= max/' fit "FAIL 2"
mutant "fit: T2 bound 4 -> 99" fit.py 's/^T2_MIB = 4.0/T2_MIB = 99.0/' fit "FAIL 3"
mutant "fit: slope divisor 12 -> 11" fit.py 's/\/ 12\.0/\/ 11.0/g' fit "FAIL 1"
mutant "fit: rep not distinct (first row of any rep)" fit.py 's/ and r\["rep"\] == rep//' fit "FAIL 5"
mutant "fit: swap field unchecked" fit.py 's/if r.get\(k\) != 0: unmeasured/if False: unmeasured/' fit "FAIL 8"
mutant "judge: disposition trusts the recorded class" judge.py 's/; cls = now$/; pass/' judge_test "FAIL disposition: a recorded usable"
# the review-round-1 additions
mutant "judge: stability mask off (a restart no longer masks the charge clauses)" judge.py 's/if unstable and name in CHARGE_DERIVED:/if False and name in CHARGE_DERIVED:/' judge_test "FAIL restart_masks_charge"
mutant "judge: dependency mask off (an abort no longer masks missing inputs)" judge.py 's/if aborted and any\(d not in o or o.get\(d\) is None for d in deps\):/if False and any(d not in o or o.get(d) is None for d in deps):/' judge_test "FAIL abort_masks_held_inputs"
clause alone_interval alone_interval_blocked
mutant "judge: a pending attempt no longer stops the cell" judge.py 's/    if pend: return "stop: pending/    if False: return "stop: pending/' judge_test "FAIL disposition: a started attempt"
mutant "drive: row guard off (any N accepted)" drive.py 's/if \(guest, n\) not in SUPPORTED:/if False:/' judge_test "FAIL row args: N=160"
mutant "drive: a failed docker read counts as an empty sample" drive.py 's/if not reads_ok: blocked = True/if False: blocked = True/' judge_test "FAIL alone: a failed docker read"
mutant "drive: a neighbour database event does not block" drive.py 's/blocked = True; reasons.append\("neighbour_db_event"\)/pass/' judge_test "FAIL events: a database that started"
mutant "drive: boot refusal needs no evidence" drive.py 's/ and bool\(REFUSAL_RE.search\(logs or ""\)\)//' judge_test "FAIL boot_refusal: exit 1 with an unrelated log"
mutant "drive: dispatch ignores other invocations' ledger entries" drive.py 's/    if lp: return "ledger entries remain/    if False: return "ledger entries remain/' judge_test "FAIL may_dispatch: a ledger entry"
mutant "drive: dispatch ignores unresolved attempts" drive.py 's/    if pa: return "unresolved attempt/    if False: return "unresolved attempt/' judge_test "FAIL may_dispatch: an unresolved"
mutant "run.sh: the lock is released although cleanup failed" run.sh 's/rc=2; fi$/lock_release; rc=2; fi/' interrupt "FAIL stuck: the lock is KEPT" stuck
mutant "drive: a scheduled child's ledger is not cleaned with its parent" drive.py 's/ and not name.startswith\(only_inv \+ "-"\):/:/' interrupt "FAIL (term|stuck)" "term stuck"
# the review-round-2 additions
mutant "drive: a deadline-clipped docker timeout is not the deadline" drive.py 's/if t < timeout: raise self._expired\(\)/if False: raise self._expired()/' drive_test "FAIL docker: a call clipped by the preflight"
mutant "drive: a failed log read replaces the recorded worker exit" drive.py 's/self.o\["worker_logs_tail"\] = None; self.o\["evidence_unavailable"\].append\("worker_logs"\)/raise/' drive_test "FAIL health-phase worker exit, exit with the log read timing out"
mutant "drive: a worker exit is never upgraded to a boot refusal" drive.py 's/if ab\["kind"\] == "worker_exited" and not self.healthy_seen and boot_refusal/if False and boot_refusal/' drive_test "FAIL health-phase worker exit, exit with a log that names a refused flag"
mutant "drive: an ordinary docker timeout is not translated (a bare TimeoutExpired)" drive.py 's/raise Abort\("exec_timeout", "retry", "docker %s timed out after %ss" % \(" "\.join\(argv\[:2\]\), int\(t\)\)\)/raise/' drive_test "FAIL (docker: an ordinary timeout|an exec timeout)"
mutant "drive: events before the passing sample count" drive.py 's/if t < since_ns: before \+= 1; continue/if False: continue/' judge_test "FAIL events: a database that came and went BEFORE"
mutant "judge: the end marker is not required" judge.py 's/ and bool\(e.get\("end_marker_seen"\)\)//' judge_test "FAIL alone_interval_no_end_marker"
mutant "drive: the end marker is never matched" drive.py 's/act == "exec_create: " \+ end_token: end = True/act == "exec_create: " + end_token + "x": end = True/' judge_test "FAIL events: both markers"
mutant "drive: a daemon-local offset is ignored" drive.py 's/\(sec - off\) \* 10\*\*9/sec * 10**9/' judge_test "FAIL docker_time"
mutant "drive: a scheduled rep accepts a mode flag" drive.py 's/        if flags: return "rep %s is a scheduled cell/        if False: return "rep %s is a scheduled cell/' judge_test "FAIL row args: a control or a dry run under a scheduled rep"
mutant "fit: a dry run is selected for scoring" fit.py 's/ and not r.get\("dry_run"\)\]$/]/' fit "FAIL 13"

# lit <name> <file> <test> <red-line regex> <RDPSS_CASES|-> <old> <new> [<old> <new>...]: literal replacements (each `old` must occur exactly once), for the gated harness
lit() {
  local name=$1 file=$2 test=$3 want=$4 cases=$5 out; shift 5
  [ -z "${MUT_ONLY:-}" ] || [[ $name =~ $MUT_ONLY ]] || return 0   # MUT_ONLY=<regex>: run only the mutants whose name matches
  rm -rf "${work:?}/c"; mkdir "$work/c"; cp "$here"/* "$work/c/"
  if ! python3 -I - "$work/c/$file" "$@" <<'PY'
import sys
p, args = sys.argv[1], sys.argv[2:]
s = open(p).read()
for old, new in zip(args[0::2], args[1::2]):
    if s.count(old) != 1: print("NOT APPLIED: %d occurrences of %r" % (s.count(old), old[:70])); sys.exit(1)
    s = s.replace(old, new)
open(p, "w").write(s)
PY
  then echo "NOT APPLIED  $name"; rc=1; return; fi
  parses "$work/c/$file" || { echo "BROKE        $name  (the mutated $file does not parse)"; rc=1; return; }
  [ "$cases" = - ] && cases=""
  case $test in drive_test) out=$(python3 -I "$work/c/drive_test.py" 2>&1) ;; interrupt) out=$(RDPSS_CASES="$cases" bash "$work/c/interrupt_test.sh" 2>&1) ;; esac
  if grep -Eq "$want" <<<"$out"; then echo "RED          $name  ($(grep -Em1 "$want" <<<"$out" | cut -c1-110))"
  elif grep -Eq 'Traceback|SyntaxError|syntax error' <<<"$out"; then echo "BROKE        $name"; rc=1
  else echo "SURVIVED     $name"; rc=1; fi
}
# the contract's bound guards and the round 8-12 findings: each one broken in a copy, and the named case must go red
lit "M1 no launch gate (kids)" gate.sh interrupt "FAIL launch-shell" launch-shell '  else /bin/sh -c "$GATE_SH" rdpss-gate "$@" <&5 4>&- 5<&- & child=$!; fi' '  else "$@" <&5 4>&- 5<&- & child=$!; fi'
lit "M2 dispatch ungated" drive.py interrupt "FAIL launch-sched" launch-sched '"row", g, str(n), rep, ninv], "dispatch", "kids")' '"row", g, str(n), rep, ninv]) if False else subprocess.Popen(["python3", "-I", os.path.join(here, "drive.py"), "row", g, str(n), rep, ninv])'
lit "M3 release before record" drive.py drive_test "FAIL gated: recorded before release" - '        test_hold(point, p.pid)
        lock_add(kind, p.pid); assert_owner()' '        released = True; release(p)
        test_hold(point, p.pid)
        lock_add(kind, p.pid); assert_owner()' 'released = True; release(p)  # flag first: the safe side' 'pass  # flag first'
lit "M4 create ungated" drive.py interrupt "FAIL create-hang" create-hang 'gate_name=name, creates=True)' 'gate_name=None, creates=False)'
lit "M5 lock read once" gate.sh interrupt "FAIL kids-reread" kids-reread '[ -z "$unk" ] && [ "$P" = "$lk_pid" ]' '[ -z "$unk" ] && return 1 && [ "$P" = "$lk_pid" ]'
lit "M7 TERM abandons the client" drive.py drive_test "FAIL gated: TERM waits for the client" - 'except KeyboardInterrupt as e: intr = e  # wait for the client' 'except KeyboardInterrupt as e: raise  # wait for the client'
lit "M8 marker wait fixed at 20 s" drive.py drive_test "FAIL end marker: late, capped" - 'until = min(self.deadline, self.clock() + 20.0)' 'until = self.clock() + 20.0'
lit "M9 late lines counted" drive.py drive_test "FAIL end marker: late, oversleep" - 'if t <= until]' 'if True]'
lit "M10 fwd keeps the gate writer" gate.sh interrupt "FAIL term-gate-clients" term-gate-clients '  exec 4>&-  # fwd: close the gate writer first' '  :  # fwd'
lit "M11 unknown read as dead (shell)" gate.sh interrupt "FAIL ps-fails-live" ps-fails-live 'unknown) unk=${l%%|*} ;;' 'unknown) ;;'
lit "M12 incomplete snapshot read" gate.sh interrupt "FAIL lock-file-missing" lock-file-missing '&& lk_clients=$(cat "$d/clients" 2>/dev/null)' '&& lk_clients=$(cat "$d/clients" 2>/dev/null; :)'
lit "M13 unknown read as dead (Python)" drive.py drive_test "FAIL liveness:" - '    except LockLost: return "unknown"
    return "live" if now == entry else "dead"' '    except LockLost: return "dead"
    return "live" if now == entry else "dead"'
lit "M14 no inflight record" drive.py interrupt "FAIL late-create" late-create 'kw["before_release"] = lambda: ledger_add(' 'kw["before_release"] = lambda: None and ledger_add('
lit "M15 unresolved create dropped" drive.py drive_test "FAIL cleanup: unresolved" - 'if gated and cname not in pend: dropped.add(cname); continue' 'if True: dropped.add(cname); continue'
lit "M16 no inflight before go (shell)" gate.sh interrupt "FAIL gate-inflight" gate-inflight '{ [ -z "$gate_name" ] || ledger_sh "inflight' '{ [ -z "$gate_name" ] || true "inflight'
lit "M17 handler ignores LIVE" drive.py interrupt "FAIL term-after-go" term-after-go '    for q in list(LIVE):
        while True:' '    for q in []:
        while True:'
lit "M18 shell launcher guard off" run.sh interrupt "FAIL kill-sched-after-go" kill-sched-after-go 'if d=$(descendants_live kids clients); then' 'if false; then'
lit "M19 scheduler guard off" drive.py drive_test "FAIL rows: descendant guard" - 'bad = left + recorded_live(' 'bad = left + 0 * recorded_live('
lit "M20 ledger rewritten in place" drive.py interrupt "FAIL ledger-crash" ledger-crash 'tmp = os.path.join(d, ".%s.tmp.%d" % (os.path.basename(path), os.getpid()))' 'tmp = path'
lit "M21 row cleanup counts observers" drive.py drive_test "FAIL (cleanup: observer live|blocked gate: observer live)" - 'live = recorded_live(("clients",))  #' 'live = recorded_live(("clients", "observers"))  #'
lit "M22 ps status ignored" gate.sh interrupt "FAIL ps-fails-live \(d\)" ps-fails-live '2>/dev/null 4>&-) || return 1' '2>/dev/null 4>&-); :'
lit "M23 observer not recorded" drive.py interrupt "FAIL observer-left" observer-left 'try: lock_add("observers", self.proc.pid)' 'try: pass  # lock_add("observers", self.proc.pid)'
lit "M24 reconciliation ungated" gate.sh interrupt "FAIL recon-orphan" recon-orphan 'py_sh() { gated kids python3 -I' 'py_sh() { python3 -I'
lit "M25 absence by substring" drive.py drive_test "FAIL cleanup: transport error" - '    return rc == 1 and ("Error response from daemon: No such container: " + name) in [l.strip() for l in err.splitlines()]' '    return rc != 0 and "no such" in err.lower()'
lit "M26 TERM not deferred" drive.py drive_test "FAIL gated: TERM after release" - 'if DEFER["on"]: DEFER["hit"] = True; os.write' 'if False: DEFER["hit"] = True; os.write'
lit "M27 launcher not findable" run.sh interrupt "FAIL launch-shell: the launcher is found" launch-shell 'exec -a "rdpss-launcher[$RDPSS_DIR]"' 'exec -a "rdpss-x[$RDPSS_DIR]"' 'case $c in "rdpss-launcher[$RDPSS_DIR]"*)' 'case $c in "rdpss-x[$RDPSS_DIR]"*)'
lit "M28 no drift probe" drive.py drive_test "FAIL absent-probe" - '        raise AbsentDrift("ABSENCE TEXT DRIFT' '        return  # AbsentDrift("ABSENCE TEXT DRIFT'
lit "M29 directory not canonical" run.sh interrupt "FAIL launch-shell: the launcher is found" launch-shell 'RDPSS_DIR=$(cd "$RDPSS_DIR" && pwd -P) || die' 'true || die'
lit "M31 pre-gate ledger read as gated" drive.py drive_test "FAIL cleanup: legacy ledger" - 'gated = lines[:1] == [LEDGER_FORMAT]' 'gated = True'
lit "M32 unreadable pid removable" drive.py interrupt "FAIL legacy-paused" legacy-paused 'return 1, "KEEP: %s lock, lock/pid unreadable' 'return 0, "REMOVABLE: %s lock, lock/pid unreadable'
lit "M33 lock/pid not required" gate.sh interrupt "FAIL pid-parity" pid-parity 'entry_ok "$P" || {' 'true || {'
lit "M34 truncated record recycled" gate.sh interrupt "FAIL pid-parity" pid-parity 'case ${1#*|} in $LSG) return 0 ;; esac; return 1; }' 'return 0; }'
lit "M35 malformed fresh identity" gate.sh interrupt "FAIL ps-fails-live \(c\)" ps-fails-live 's=$(lstart "$1") && entry_ok "$1|$s" || return 1;' 's=$(lstart "$1") || return 1;'
lit "M36 shell identity unpinned" gate.sh interrupt "FAIL identity-agrees" identity-agrees 's=$(TZ=UTC LC_ALL=C ps' 's=$(LC_ALL=C ps'
lit "M37 Python identity unpinned" drive.py interrupt "FAIL identity-agrees" identity-agrees '"LC_ALL": "C", "TZ": "UTC"}' '"LC_ALL": "C"}'
lit "M38 shell marker ignored" gate.sh interrupt "FAIL identity-agrees \(c\) z3" identity-agrees 'lock_marked || {' 'true || {'
lit "M39 Python marker ignored" drive.py interrupt "FAIL identity-agrees \(c\) z3" identity-agrees 'for f in LOCK_FILES) and lock_marked(L)' 'for f in LOCK_FILES[:5])'
lit "M30 fault probes unpinned (capture-absent)" drive.py drive_test "FAIL capture-absent: \(a\)" - 'FE = {k: v for k, v in os.environ.items() if not k.startswith("DOCKER_")}; FE["DOCKER_CONFIG"] = cfg' 'FE = dict(os.environ); FE["DOCKER_CONFIG"] = cfg'
# optional mutants (run after the must-be-RED set)
lit "O13 marker sleep not the injected one" drive.py drive_test "FAIL end marker: on time" - 'self.sleep(min(0.2, max(0.0, until - self.clock())))' 'time.sleep(min(0.2, max(0.0, until - self.clock())))'
lit "O14 EPERM read as unknown (shell)" gate.sh interrupt "FAIL eperm-recycled" eperm-recycled "*'Operation not permitted'*) ;; *) echo unknown; return ;; esac" "*'Operation not permitted'*) echo unknown; return ;; *) echo unknown; return ;; esac"
lit "O15 EPERM read as unknown (Python)" drive.py drive_test "FAIL liveness: PermissionError \+ same start is live" - 'except PermissionError: pass  # EPERM (e.g. a recycled root pid): the start time decides' 'except PermissionError: return "unknown"  # EPERM'
lit "O16 not-sent matches any Cannot connect" drive.py drive_test "FAIL create: not sent settles" - '(rc != 0 and bool(NOT_SENT_RE.search(err)))' '(rc != 0 and "onnect" in err)'
lit "O18 commit does not re-prove the lock" drive.py drive_test "FAIL cleanup: lock lost before commit" - '    if os.environ.get("RDPSS_LOCK_DIR"): assert_owner()' '    pass'
lit "O20 settle step not deferred" drive.py drive_test "FAIL gated: TERM during settle" - '    DEFER["on"] = True
    try:
        if done: return' '    try:
        if done: return'
lit "O21 capture-absent: no target check" drive.py drive_test "FAIL capture-absent: \(b\)" - 'if not (o["rc"] != 0 and NOT_SENT_RE.search(o["stderr"])): return refuse(' 'if False: return refuse('
lit "O22 launcher name not enforced" run.sh interrupt "FAIL launch-shell \(b\)" launch-shell '*) die "LAUNCHER NAME NOT SET' '*) : "LAUNCHER NAME NOT SET'
lit "O23 capture-absent: host path kept" drive.py drive_test "FAIL capture-absent" - 'txt = json.dumps(fx, indent=1).replace(T, "/tmp/rdpss-capture")' 'txt = json.dumps(fx, indent=1)'
lit "O25 malformed record read as dead (Python)" drive.py drive_test "FAIL liveness:" - 'if not ENTRY.fullmatch(entry): return "unknown"' 'if not ENTRY.fullmatch(entry): return "dead"'
lit "O26 malformed ps text accepted (Python)" drive.py drive_test "FAIL identity:" - 'if not ENTRY.fullmatch(e): raise LockLost(' 'if False: raise LockLost('
lit "O27 read_records in text mode" drive.py interrupt "FAIL pid-parity" pid-parity '    with open(path, "rb") as f: return f.read().decode("utf-8", "replace").rstrip("\n").split("\n")' '    with open(path, newline="") as f: return f.read().rstrip("\n").split("\n")'
lit "O28 verdict ignores an unreadable token" drive.py interrupt "FAIL pid-parity \(c\)" pid-parity '    if gated:  # as the shell'"'"'s lock_read, which refuses an unreadable token' '    if False:  # as the shell'"'"'s lock_read'
lit "O29 scheduler attempt id from a whole-second clock" drive.py drive_test "FAIL scheduler: two fast failures" - 'seq += 1; ninv = "%s-%d" % (inv, seq)' 'seq += 1; ninv = "%s-%d" % (inv, int(time.time()))'
lit "O30 build directory records dropped beside an unresolved container" drive.py drive_test "FAIL cleanup: unresolved build container" - '        if seen_container & kept_names:' '        if False:'
lit "O31 ledger writer does not re-prove ownership" drive.py drive_test "FAIL ledger_add: under a lock" - '    owner_if_locked()  # a writer the lock no longer names writes nothing (LockLost, rc 5)' '    pass'
lit "O32 ledger writer not recorded before go" gate.sh interrupt "FAIL ledger-writer \(a\)" ledger-writer 'printf '"'"'%s\n'"'"' "$id" >>"$RDPSS_DIR/lock/kids" && lock_is_ours; then printf '"'"'go\n'"'"' >&6' 'lock_is_ours; then printf '"'"'go\n'"'"' >&6'
lit "O33 client released after its deadline" drive.py drive_test "FAIL run\(\): a gated create" - '            if time.monotonic() >= end: raise subprocess.TimeoutExpired(argv, timeout)  # the last moment' '            if False: raise subprocess.TimeoutExpired(argv, timeout)  # the last moment'
lit "O34 directory records checked before the containers" drive.py drive_test "FAIL cleanup: a delayed create lands before" - 'for line in sorted(lines, key=lambda l: l.partition(" ")[0] != "container"):' 'for line in lines:'
lit "O35 gate ignores the caller's absolute deadline" drive.py drive_test "FAIL run\(\): the caller's absolute deadline" - 'if deadline is not None: end = min(end, deadline)' 'if False: end = min(end, deadline)'
lit "O36 a gated create does not forward the row's deadline" drive.py drive_test "FAIL deadline: a gated create before the gate" - 'if gate_name and self.deadline_active and d is not None: kw["deadline"] = d' 'if gate_name and self.deadline_active and d is not None: pass'
echo "--- unmutated, after the mutants"
for b in 'python3 -I "$here/judge_test.py"' 'python3 -I "$here/drive_test.py"' 'python3 -I "$here/fit.py" --self-test' 'bash "$here/interrupt_test.sh"'; do
  bo=$(eval "$b"); brc=$?; printf '%s\n' "$bo" | tail -1
  [ "$brc" -eq 0 ] || { echo "BASELINE RED (rc=$brc): $b"; rc=1; }
done
cd "$here" && git diff --quiet -- . && echo "restore: working tree identical to the index" || echo "restore: working tree differs from the index (uncommitted edits, or a mutant leaked)"
exit $rc
