#!/usr/bin/env bash
# cleat#4426 rule 6: break one guard at a time in a COPY of the harness, run the designated self-test, and check it goes red for the stated reason.
# Prints RED / SURVIVED / NOT APPLIED / BROKE per mutant (BROKE = the copy no longer parses or the run crashed, which proves nothing), exits non-zero unless
# every mutant is RED, then runs the tracked tests once, unmutated, to show the restore.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd); work=$(mktemp -d "${TMPDIR:-/tmp}/rdpss-mut.XXXXXX") || exit 2; trap 'rm -rf "$work"' EXIT
rc=0
# mutant <name> <file> <sed -E expression> <test: judge_test|fit> <grep for the red line>
mutant() {
  local name=$1 file=$2 expr=$3 test=$4 want=$5 out
  rm -rf "${work:?}/c"; mkdir "$work/c"; cp "$here"/*.py "$work/c/"
  sed -E "$expr" "$here/$file" >"$work/c/$file"
  if cmp -s "$here/$file" "$work/c/$file"; then echo "NOT APPLIED  $name"; rc=1; return; fi
  case $test in judge_test) out=$(python3 -I "$work/c/judge_test.py" 2>&1) ;; fit) out=$(python3 -I "$work/c/fit.py" --self-test 2>&1) ;; esac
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
echo "--- unmutated, after the mutants"
python3 -I "$here/judge_test.py" | tail -1; python3 -I "$here/fit.py" --self-test | tail -1
exit $rc
