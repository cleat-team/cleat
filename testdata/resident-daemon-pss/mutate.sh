#!/usr/bin/env bash
# shellcheck disable=SC2016   # the sed expressions are single-quoted on purpose; $ in them is a regex anchor or a literal
# cleat#4426 rule 6: break one guard at a time in a COPY of the harness, run the designated self-test, and check it goes red for the stated reason.
# Prints RED / SURVIVED / NOT APPLIED / BROKE per mutant (BROKE = the copy no longer parses or the run crashed, which proves nothing), exits non-zero unless
# every mutant is RED, then runs the tracked tests once, unmutated, to show the restore.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); work=$(mktemp -d "${TMPDIR:-/tmp}/rdpss-mut.XXXXXX") || exit 2; trap 'rm -rf "$work"' EXIT
rc=0
# mutant <name> <file> <sed -E expression> <test: judge_test|drive_test|fit|interrupt> <grep for the red line>
mutant() {
  local name=$1 file=$2 expr=$3 test=$4 want=$5 out
  rm -rf "${work:?}/c"; mkdir "$work/c"; cp "$here"/* "$work/c/"
  sed -E "$expr" "$here/$file" >"$work/c/$file"
  if cmp -s "$here/$file" "$work/c/$file"; then echo "NOT APPLIED  $name"; rc=1; return; fi
  case $test in judge_test) out=$(python3 -I "$work/c/judge_test.py" 2>&1) ;; drive_test) out=$(python3 -I "$work/c/drive_test.py" 2>&1) ;; fit) out=$(python3 -I "$work/c/fit.py" --self-test 2>&1) ;; interrupt) out=$(bash "$work/c/interrupt_test.sh" 2>&1) ;; esac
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
mutant "run.sh: the lock is released although cleanup failed" run.sh 's/rc=2; fi$/lock_release; rc=2; fi/' interrupt "FAIL stuck: the lock is KEPT"
mutant "drive: a scheduled child's ledger is not cleaned with its parent" drive.py 's/ and not name.startswith\(only_inv \+ "-"\):/:/' interrupt "FAIL (term|stuck)"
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
mutant "run.sh: the lock reads only the shell's pid" run.sh 's#for f in "\$RDPSS_DIR/lock/pid" "\$RDPSS_DIR/lock/kids"; do#for f in "$RDPSS_DIR/lock/pid"; do#' interrupt "FAIL kill: --(force-)?cleanup refuses"
echo "--- unmutated, after the mutants"
python3 -I "$here/judge_test.py" | tail -1; python3 -I "$here/drive_test.py" | tail -1; python3 -I "$here/fit.py" --self-test | tail -1; bash "$here/interrupt_test.sh" | tail -1
exit $rc
