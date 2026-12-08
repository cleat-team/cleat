#!/usr/bin/env bash
#
# Fail a CI job whose tests skipped more than its budget allows.
#
# scripts/check-skips.sh guards the skips that are *written* in the tree. This
# guards the ones that actually *fire* when a job runs, which is a different
# question and the one that has repeatedly gone wrong here:
#
#   * The multi-DB job's postgres:16 service published no port. Every source
#     skip was legitimate and unchanged; what changed was that they all fired.
#     The job was green for its entire existence without connecting once.
#   * Every worker in the compose cluster was crash-looping while the job
#     reported success.
#
# A static scan cannot see either. Both show up here as "this job skipped far
# more tests than it is supposed to".
#
# Budgets are DERIVED, not stored. scripts/skip-ledger.tsv holds one line per
# reason a test may skip,
#
#     <job key><TAB><count><TAB><test-name regex><TAB><why>
#
# and a job's budget is the SUM of its lines. There is no total to edit, which
# is the point: two streams each adding a skipping test add two distinct lines
# rather than racing to edit one number. Each line is also checked on its own,
# so a line that matches nothing is a grant covering something that is not
# there.
#
# Git does NOT merge those two appends on its own, and this comment claimed it
# did until cleat#1333. Both land at end-of-file with no surrounding context to
# order them by, so every concurrent append conflicts -- measured twice in one
# hour on #1329, each time with this ledger as the ONLY conflicting file and
# each resolution purely additive. The second one evicted a green PR from the
# merge queue, which is the expensive part.
#
# What makes them merge LOCALLY is the `merge=union` attribute on this file in
# .gitattributes: git keeps the lines from both sides. Union is right for an
# append-only ledger of independent lines and has exactly one bad case -- two
# streams EDITING one line, which union turns into two lines rather than a
# conflict. That case is not hypothetical; the __UNATTRIBUTED__ line shrinks
# as tests get attributed. So it is checked for below rather than trusted
# away: a duplicated key inflates the budget silently, and silently is the one
# way a ceiling must not move.
#
# LOCALLY is load-bearing, and this comment omitted it until cleat#1395.
# GitHub's server-side mergeability does not consult .gitattributes, so a PR
# appending here still goes DIRTY when another one merges -- which is the
# friction the attribute was supposed to remove. The real fix is
# scripts/skip-ledger.d/: one file per declaration, nothing shared to conflict
# over. New declarations go there, and ledger_lines() reads both.
#
# A budget is a ceiling on a job that is expected to skip *nothing* once its
# services are up. Zero is the goal for any job that provisions everything its
# tests ask for.
#
# Usage:
#   scripts/check-skip-budget.sh <job-key> <test-report.json>
#   scripts/check-skip-budget.sh --subset <job-key> <test-report.json>
#
# The report is `go test -json` output, as already produced by the CI steps
# that tee to test-report.json.
#
# --subset is for a report that ran SOME of a job's tests, in that job's own
# environment. The example is a PR's added or changed engine tests run with
# only CLEAT_TEST_DB set (and -race), checked against `test-go/engine`, whose
# ledger keys are otherwise checked only by the scheduled run (cleat#4412).
#
#   * Every skip must be named by a SPECIFIC ledger line of that key.
#     __UNATTRIBUTED__ counts as 0 and broad lines (patterns without "Test")
#     are not consulted, because neither names a test and either would absorb
#     a new skip -- which is the escape this mode exists to refuse.
#   * A line that matches nothing is not an error: a subset cannot see the
#     tests it did not run. A line matched by MORE skips than it declares is
#     still an error.
#   * LIMIT: a line whose pattern is not end-anchored also matches a new test
#     whose name extends it. Up to that line's count, --subset cannot tell the
#     two apart, and only the full scheduled run catches it ("More than
#     declared"). Measured 2026-12-08: 23 `test-go/engine` lines have a pattern
#     that does not end in `$`. Re-derive (through `bash -c`) with:
#       python3 -c 'import glob;print(sum(1 for f in ["scripts/skip-ledger.tsv"]+glob.glob("scripts/skip-ledger.d/*.tsv") for l in open(f) if (p:=l.rstrip("\n").split("\t")) and len(p)==4 and p[0]=="test-go/engine" and p[2]!="__UNATTRIBUTED__" and not p[2].endswith("$")))'
#   * Never point it at a full run: there the inherited allowance's skips are
#     unnamed by design, and every one would be reported.
#   * The mode was added before any workflow called it (cleat#4412). Whether
#     one does now: grep -rn -- '--subset' .github/workflows/

set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LEDGER="$REPO_ROOT/scripts/skip-ledger.tsv"
LEDGER_D="$REPO_ROOT/scripts/skip-ledger.d"

# ledger_lines prints every declaration, from the single file and from the
# fragment directory, as one stream.
#
# THE DIRECTORY EXISTS BECAUSE A SHARED FILE IS A SHARED COUNTER.
#
# Two streams appending to one file conflict on every concurrent merge -- that
# is cleat#1333, and `merge=union` in .gitattributes fixes it for `git merge`
# and `git rebase`. It does NOT fix it on GitHub: server-side mergeability does
# not consult .gitattributes, so a PR that appends still goes DIRTY the moment
# another one merges. Measured on one pair of heads, all three cases
# (cleat#1395):
#
#	local merge, .gitattributes present     clean
#	local merge, .gitattributes removed     CONFLICT
#	GitHub, the same two heads              CONFLICTING / DIRTY
#
# Two streams writing DIFFERENT FILES have nothing to conflict over, anywhere.
# That removes the cause instead of the symptom, and is the same move #1333
# made for the shared total one level up: never edit a shared counter, derive
# it.
#
# The single file is still read, and deliberately not migrated. Each of its
# lines is a deliberated declaration; rewriting them wholesale is churn with a
# real chance of dropping one, and it would conflict with every open PR that
# touches the ledger -- causing the exact thing being fixed. New declarations
# go in fragments, so the conflict rate for new work is zero immediately.
ledger_lines() {
  # `awk 1` AND NOT `cat`, and this is the whole reason the function exists
  # rather than being a glob at the call site.
  #
  # cat concatenates BYTES. A fragment whose last line has no trailing newline
  # -- which plenty of editors produce, and which git happily commits -- is
  # joined to the first line of the next file, and the result matches no job:
  #
  #   cat a.tsv b.tsv    ->  1 line,  "…no trailing newlineb<TAB>2<TAB>…"
  #                          awk -F'\t' '$1=="b"'  ->  0 matches
  #   awk 1 a.tsv b.tsv  ->  2 lines, both jobs visible
  #
  # So a missing newline in one fragment does not corrupt that fragment -- it
  # DELETES THE NEXT ONE'S DECLARATION, silently, and the budget shrinks by a
  # grant nobody removed. That is the failure this whole script exists to stop,
  # arriving through its own reader. awk 1 prints every line and terminates
  # each file, so the two cases become identical.
  #
  # The missing file is tolerated on purpose: a repository with no fragments
  # yet is the normal state, and the single file makes an empty result
  # impossible anyway.
  awk 1 "$LEDGER" 2>/dev/null
  if [ -d "$LEDGER_D" ]; then
    find "$LEDGER_D" -maxdepth 1 -name '*.tsv' -type f -print0 |
      sort -z | xargs -0 -r awk 1
  fi
}

# --self-test runs the controls for the build-failure discriminator, the ledger
# reader, the overlap rule and --subset (the output lists them; no count is
# written here, since it grows), because "it passes on a green tree" is satisfied by every broken
# version of a guard. Same shape as scripts/check_dependabot_coverage.py.
#
# The fixtures are lines COPIED FROM A REAL `go test -json` RUN -- a two-package
# module where one package does not compile and the other has a skipping test.
# They freeze the shape of go's output, which is a Go contract rather than
# anything in this repo, so they cannot go stale against a change here. What
# they cannot do is notice go changing that format; the discriminator decodes
# the JSON rather than matching text, so a renamed field would surface as this
# self-test failing rather than as a silent pass.
if [ "${1:-}" = "--self-test" ]; then
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT

  # A package that did not build, ALONGSIDE a package whose tests ran. The
  # second half is what makes this the interesting case: the existing
  # "no test results at all" guard does not fire, because there ARE results.
  cat > "$tmp/mixed.json" <<'FIXTURE'
{"ImportPath":"mixed/bad [mixed/bad.test]","Action":"build-fail"}
{"Action":"fail","Package":"mixed/bad","Elapsed":0,"FailedBuild":"mixed/bad [mixed/bad.test]"}
{"Action":"run","Package":"mixed/good","Test":"TestGoodSkips"}
{"Action":"skip","Package":"mixed/good","Test":"TestGoodSkips","Elapsed":0}
{"Action":"run","Package":"mixed/good","Test":"TestGoodPasses"}
{"Action":"pass","Package":"mixed/good","Test":"TestGoodPasses","Elapsed":0}
FIXTURE

  # The same report with the build failure removed: a healthy run whose skips
  # do not match this job's ledger. The guard MUST still report that.
  cat > "$tmp/healthy.json" <<'FIXTURE'
{"Action":"run","Package":"mixed/good","Test":"TestGoodSkips"}
{"Action":"skip","Package":"mixed/good","Test":"TestGoodSkips","Elapsed":0}
{"Action":"run","Package":"mixed/good","Test":"TestGoodPasses"}
{"Action":"pass","Package":"mixed/good","Test":"TestGoodPasses","Elapsed":0}
FIXTURE

  st_fail=0
  st_total=0
  echo "self-test:"

  st_total=$((st_total + 1))
  out="$("$0" test-go/engine "$tmp/mixed.json" 2>&1 || true)"
  if ! grep -q "did not BUILD" <<< "$out"; then
    echo "  FAIL known-positive: a build failure was not reported as one" >&2
    st_fail=$((st_fail + 1))
  elif grep -q "stopped skipping, or was renamed" <<< "$out"; then
    echo "  FAIL known-positive: a build failure was ALSO blamed on the ledger" >&2
    st_fail=$((st_fail + 1))
  else
    echo "  ok  a build failure reports the build, and not the ledger"
  fi

  st_total=$((st_total + 1))
  out="$("$0" test-go/engine "$tmp/healthy.json" 2>&1 || true)"
  if grep -q "did not BUILD" <<< "$out"; then
    echo "  FAIL negative control: a healthy report was called a build failure" >&2
    st_fail=$((st_fail + 1))
  elif ! grep -q "stopped skipping, or was renamed" <<< "$out"; then
    echo "  FAIL negative control: a genuine ledger shortfall was NOT reported;" >&2
    echo "       the build-failure branch is swallowing the case this guard exists for" >&2
    st_fail=$((st_fail + 1))
  else
    echo "  ok  a healthy report still reports ledger shortfalls"
  fi

  # THE FRAGMENT DIRECTORY IS READ AT ALL.
  #
  # "the script still works" is satisfied by a version that silently reads no
  # fragments -- every existing declaration lives in the single file, so the
  # budget would be unchanged and every test would pass while the whole point
  # of cleat#1395 quietly did nothing. This asserts the lines actually arrive,
  # by putting a declaration somewhere only the directory read can find.
  frag_before="$(ledger_lines | grep -c . || true)"
  mkdir -p "$LEDGER_D"
  probe_frag="$LEDGER_D/zz-self-test-probe.tsv"
  printf 'self-test-job\t1\t^TestSelfTestProbe$\twritten and removed by --self-test\n' > "$probe_frag"
  st_total=$((st_total + 1))
  frag_after="$(ledger_lines | grep -c . || true)"
  rm -f "$probe_frag"
  if [ "$frag_after" -le "$frag_before" ]; then
    echo "  FAIL fragment read: a declaration in $LEDGER_D was not picked up" >&2
    echo "       ($frag_before lines before, $frag_after after -- expected one more)" >&2
    st_fail=$((st_fail + 1))
  else
    echo "  ok  declarations in skip-ledger.d are read alongside the single file"
  fi

  # A FRAGMENT WITHOUT A TRAILING NEWLINE MUST NOT EAT THE NEXT ONE.
  #
  # Under `cat` it does, and the damage lands on a DIFFERENT file than the one
  # with the defect -- so the symptom is a budget that silently lost a grant,
  # with nothing wrong in the file that lost it.
  mkdir -p "$LEDGER_D"
  nl_a="$LEDGER_D/zz-self-test-no-newline.tsv"
  nl_b="$LEDGER_D/zz-self-test-victim.tsv"
  printf 'self-test-job\t1\t^TestNoTrailingNewline$\tno trailing newline here' > "$nl_a"
  printf 'self-test-victim\t1\t^TestTheNextDeclaration$\tmust survive\n' > "$nl_b"
  st_total=$((st_total + 1))
  victim="$(ledger_lines | awk -F'\t' '$1=="self-test-victim"' | grep -c . || true)"
  rm -f "$nl_a" "$nl_b"
  if [ "$victim" -ne 1 ]; then
    echo "  FAIL newline safety: a fragment with no trailing newline swallowed the" >&2
    echo "       declaration in the next file (found $victim, expected 1)" >&2
    st_fail=$((st_fail + 1))
  else
    echo "  ok  a fragment with no trailing newline does not eat the next one"
  fi

  # A LINE WHOSE FIELDS ARE SHIFTED MUST BE REJECTED, NOT SILENTLY IGNORED
  # (cleat#2747). Reproduces cleat#2746's exact shape: a line-number prefix
  # ahead of a correct 4-field line, so every field is present and every
  # field is one column off. Run against a job the bogus line's own shifted
  # "job key" (a literal "1") cannot possibly equal, which is the point --
  # the malformed-line check has to fire regardless of which job asks,
  # because filtering by $JOB first can never reach a line whose $1 matches
  # no job at all.
  mkdir -p "$LEDGER_D"
  shifted_frag="$LEDGER_D/zz-self-test-shifted.tsv"
  printf '1\ttest-go/engine\t1\tTestSelfTestShifted$\tshifted by a line-number prefix\n' > "$shifted_frag"
  cat > "$tmp/trivial.json" <<'FIXTURE'
{"Action":"pass","Test":"TestSelfTestTrivial"}
FIXTURE
  st_total=$((st_total + 1))
  out="$("$0" self-test-unrelated-job "$tmp/trivial.json" 2>&1; echo "EXIT=$?")"
  rm -f "$shifted_frag"
  if ! grep -q "malformed line" <<< "$out"; then
    echo "  FAIL malformed-line detection: a shifted-field line was not reported" >&2
    st_fail=$((st_fail + 1))
  elif ! grep -q "EXIT=1" <<< "$out"; then
    echo "  FAIL malformed-line detection: reported the problem but did not exit 1" >&2
    st_fail=$((st_fail + 1))
  else
    echo "  ok  a ledger line with shifted fields is rejected, not silently ignored"
  fi

  # A SKIP MATCHED BY BOTH A BROAD AND A SPECIFIC LINE MUST COUNT ONCE, FOR
  # THE SPECIFIC ONE (cleat#2729). Reproduces cleat#2686/#2687's shape: a
  # broad suffix line (no test name in its pattern, matching any skip ending
  # in "/foo") and a specific line naming one test whose own skip also ends
  # in "/foo". Two real skips exist -- one only the broad line should see,
  # one both lines match -- and the ledger's declared counts (1 each) are
  # only satisfiable if the specific line claims its own skip first.
  overlap_frag="$LEDGER_D/zz-self-test-overlap.tsv"
  cat > "$overlap_frag" <<'FIXTURE'
self-test-overlap	1	/foo$	broad: matches any skip ending in /foo
self-test-overlap	1	^TestSelfTestOverlapBar/foo$	specific: this one test's own arm
FIXTURE
  cat > "$tmp/overlap.json" <<'FIXTURE'
{"Action":"pass","Test":"TestSelfTestTrivial"}
{"Action":"skip","Test":"TestSelfTestOverlapOldThing/foo"}
{"Action":"skip","Test":"TestSelfTestOverlapBar/foo"}
FIXTURE
  st_total=$((st_total + 1))
  out="$("$0" self-test-overlap "$tmp/overlap.json" 2>&1 || true)"
  if ! grep -q "^OK:" <<< "$out"; then
    echo "  FAIL overlap resolution: a skip matched by both a broad and a specific" >&2
    echo "       line was not resolved to the specific one -- got:" >&2
    printf '%s\n' "$out" | sed 's/^/       /' >&2
    st_fail=$((st_fail + 1))
  else
    # KNOWN-POSITIVE: delete the specific line and confirm the SAME report now
    # fails. If it did not, the "ok" above would be free -- satisfied by a
    # version of the fix that just stopped checking overlaps at all, rather
    # than one that resolves them correctly.
    cat > "$overlap_frag" <<'FIXTURE'
self-test-overlap	1	/foo$	broad: matches any skip ending in /foo
FIXTURE
    out2="$("$0" self-test-overlap "$tmp/overlap.json" 2>&1 || true)"
    if grep -q "^OK:" <<< "$out2"; then
      echo "  FAIL overlap resolution: removing the specific line should leave the" >&2
      echo "       broad line over its declared count (this is the known-positive," >&2
      echo "       and it did not fire -- the check above may be passing vacuously)" >&2
      st_fail=$((st_fail + 1))
    else
      echo "  ok  a skip matched by both a broad and a specific line counts once, for the specific line"
    fi
  fi
  rm -f "$overlap_frag"

  # --subset (cleat#4412). Every control asserts on the STATUS AND THE TEXT: a
  # status alone is satisfied by a second, correct mechanism supplying the same
  # exit code. Two probe keys that no real ledger uses; the fragment is removed
  # by the trap as well as explicitly below.
  sub_frag="$LEDGER_D/zz-self-test-subset.tsv"
  trap 'rm -rf "$tmp"; rm -f "$sub_frag"' EXIT
  printf '%s\t%s\t%s\t%s\n' \
    self-test-subset 2 '^TestSelfTestSubsetLedgered/(mysql|mssql)$' 'probe: named per subtest' \
    self-test-subset 1 '^TestSelfTestSubsetOnce/' 'probe: count 1' \
    self-test-subset 5 __UNATTRIBUTED__ 'probe: an allowance --subset must NOT spend' \
    self-test-subset-broad 1 '/broadarm$' 'probe: a broad line --subset must NOT consult' \
    self-test-subset-broad 0 __UNATTRIBUTED__ 'probe: no allowance' > "$sub_frag"

  # sub_report <file> <skipped test name>... writes a go-test-json-shaped report
  # with one pass event plus the skips named.
  sub_report() {
    local f="$1"; shift
    printf '{"Action":"pass","Test":"TestSelfTestTrivial"}\n' > "$f"
    local t
    for t in "$@"; do
      printf '{"Action":"skip","Package":"p","Test":"%s"}\n' "$t" >> "$f"
    done
  }
  sub_report "$tmp/sub-red.json" TestSelfTestSubsetLedgered/mysql TestSelfTestSubsetLedgered/mssql TestSelfTestSubsetOnce/a TestSelfTestSubsetUnledgered/mysql
  sub_report "$tmp/sub-green.json" TestSelfTestSubsetLedgered/mysql TestSelfTestSubsetLedgered/mssql TestSelfTestSubsetOnce/a
  sub_report "$tmp/sub-partial.json" TestSelfTestSubsetLedgered/mysql
  sub_report "$tmp/sub-over.json" TestSelfTestSubsetOnce/a TestSelfTestSubsetOnce/b
  sub_report "$tmp/sub-zero.json"
  sub_report "$tmp/sub-broad.json" TestSelfTestSubsetBroadOnly/broadarm
  { sed -n '1,2p' "$tmp/mixed.json"; sed -n '2,$p' "$tmp/sub-red.json" | grep Unledgered; printf '{"Action":"pass","Test":"TestSelfTestTrivial"}\n'; } > "$tmp/sub-buildfail.json"

  # st_expect <label> <want rc> <must-match regex> <must-NOT-match regex or ""> <args...>
  st_expect() {
    local label="$1" want="$2" must="$3" mustnot="$4"; shift 4
    local rc
    st_total=$((st_total + 1))
    out="$("$0" "$@" 2>&1)"; rc=$?
    if [ "$rc" -ne "$want" ]; then
      echo "  FAIL $label: exit $rc, want $want. Output:" >&2
      printf '%s\n' "$out" | sed 's/^/       /' >&2
      st_fail=$((st_fail + 1))
    elif ! grep -qE -- "$must" <<< "$out"; then
      echo "  FAIL $label: output lacks /$must/. Output:" >&2
      printf '%s\n' "$out" | sed 's/^/       /' >&2
      st_fail=$((st_fail + 1))
    elif [ -n "$mustnot" ] && grep -qE -- "$mustnot" <<< "$out"; then
      echo "  FAIL $label: output has /$mustnot/. Output:" >&2
      printf '%s\n' "$out" | sed 's/^/       /' >&2
      st_fail=$((st_fail + 1))
    else
      echo "  ok  $label"
    fi
  }

  st_expect "--subset names a skip the allowance would have absorbed (S1)" 1 \
    'TestSelfTestSubsetUnledgered/mysql' 'TestSelfTestSubsetLedgered/mysql' \
    --subset self-test-subset "$tmp/sub-red.json"
  st_expect "the same report passes in full mode: the allowance hides it (S2)" 0 '^OK:' '' \
    self-test-subset "$tmp/sub-red.json"
  st_expect "--subset is green once every skip is named (S3)" 0 '^OK:' '' \
    --subset self-test-subset "$tmp/sub-green.json"
  st_expect "--subset tolerates lines the subset did not reach (S4)" 0 '^OK:' '' \
    --subset self-test-subset "$tmp/sub-partial.json"
  st_expect "full mode still reports the same partial run (S5)" 1 'Fewer than declared' '' \
    self-test-subset "$tmp/sub-partial.json"
  st_expect "--subset still fails a line over its count (S6)" 1 'More than declared' '' \
    --subset self-test-subset "$tmp/sub-over.json"
  st_expect "--subset with no skips passes (S7)" 0 '^OK:' '' \
    --subset self-test-subset "$tmp/sub-zero.json"
  st_expect "--subset does not consult a broad line (S8)" 1 'TestSelfTestSubsetBroadOnly/broadarm' '' \
    --subset self-test-subset-broad "$tmp/sub-broad.json"
  st_expect "the broad fixture is sound in full mode (S8c)" 0 '^OK:' '' \
    self-test-subset-broad "$tmp/sub-broad.json"
  st_expect "--subset reports a build failure, not a residual (S9)" 1 'did not BUILD' 'match no specific ledger line' \
    --subset self-test-subset "$tmp/sub-buildfail.json"
  rm -f "$sub_frag"

  if [ "$st_fail" -ne 0 ]; then
    echo "self-test: $st_fail of $st_total control(s) failed" >&2
    exit 1
  fi
  echo "self-test: $st_total controls passed"
  exit 0
fi

MODE=full
if [ "${1:-}" = "--subset" ]; then
  MODE=subset
  shift
fi
if [ "$#" -ne 2 ]; then
  echo "usage: $0 [--subset] <job-key> <test-report.json>" >&2
  exit 2
fi

JOB="$1"
REPORT="$2"

if [ ! -f "$LEDGER" ]; then
  echo "ERROR: $LEDGER is missing." >&2
  exit 1
fi

# A LINE WHOSE FIELDS ARE SHIFTED PASSES THE EXISTING FILTER'S SHAPE TEST AND
# FAILS ITS IDENTITY TEST, SO IT GRANTS NOTHING WHILE REPORTING NOTHING
# (cleat#2747). The job-line selector below is `NF>=3 && $1==job`, which a
# shifted line satisfies on NF alone -- and its $1 is whatever field a `grep
# -n`/`cat -n` prefix or similar landed there, which is essentially never a
# real job key, so `$1==job` is false for the CURRENT job AND for every OTHER
# job that will ever ask. Filtering by $JOB first can never reach this line,
# which is why every line in the WHOLE ledger is validated here, unconditional
# on which job is being checked.
#
# Measured on cleat#2746: a line meant to read
#   test-go/engine<TAB>1<TAB>TestMSSQLRetention...$<TAB>dialect-gated: ...
# had a line-number prefix baked in ahead of it, so it read
#   1<TAB>test-go/engine<TAB>1<TAB>TestMSSQLRetention...$<TAB>dialect-gated: ...
# -- job key "1", count "test-go/engine", pattern "1", and a fifth field.
# NF was 5, comfortably >= 3, and "1" matched no job's $JOB, so the line
# granted nothing to test-go/engine (the job it was meant for) while never
# producing an error anywhere -- indistinguishable, from every job's point of
# view, from the line never having been written at all.
#
# THE CHECK: every declared line (comments and truly blank lines aside) must
# have EXACTLY 4 tab-separated fields, and field 2 (the count) must be a
# non-negative integer. NF==4 alone catches this specific shift, because the
# extra prefix field pushes NF to 5; the numeric check on $2 catches a shift
# that happens to preserve NF (swapped fields, say) where $2 would almost
# never land on a real count. Zero is a valid count -- multiple real lines
# declare "this job should see zero skips of this kind" -- so this is
# non-negative, not strictly positive as a first reading of cleat#2747
# suggested; grep -c confirms several `\t0\t__UNATTRIBUTED__\t` lines are
# real declarations, not placeholders.
#
# Job-key cross-validation against the set of keys CI actually invokes
# (cleat#2747's optional half) is deliberately left out: several workflow
# matrices build a job key by string interpolation
# (`test-go/${{ matrix.package.name }}`), which a static grep over the YAML
# cannot resolve without evaluating the matrix -- exactly the "a tool applied
# to a format it does not model" trap this repo's own CLAUDE.md warns about.
# A cross-check that cannot see a legitimate, matrix-built key would flag it
# as unknown, which is a worse failure mode than the one being fixed.
malformed="$(ledger_lines | awk -F'\t' '
  /^#/ { next }
  NF == 0 { next }
  NF != 4 { print "  " NF " field(s), want 4: " $0; next }
  $2 !~ /^[0-9]+$/ { print "  field 2 (" $2 ") is not a non-negative integer: " $0 }
')"
if [ -n "$malformed" ]; then
  echo "ERROR: scripts/skip-ledger.tsv or scripts/skip-ledger.d/*.tsv has a" >&2
  echo "malformed line -- every field present, but shifted, so it grants" >&2
  echo "nothing to any job and reports nothing until this check runs:" >&2
  echo "$malformed" >&2
  echo >&2
  echo "Expected exactly 4 tab-separated fields:" >&2
  echo "    <job key><TAB><count><TAB><test-name regex><TAB><why>" >&2
  echo >&2
  echo "Find the source file with:" >&2
  echo "    grep -rn -F '<the line above>' scripts/skip-ledger.tsv scripts/skip-ledger.d/" >&2
  exit 1
fi

# A missing or empty report is the failure mode this script exists to catch,
# not a reason to pass quietly. A job whose test step died before producing
# output has skipped *everything*, which is the most complete version of the
# bug. The CI steps run this with `if: always()`, so this branch is reachable
# and must be loud.
if [ ! -s "$REPORT" ]; then
  echo "ERROR: $REPORT is missing or empty for job '$JOB'." >&2
  echo "The test step produced no JSON output at all, so nothing ran. That is" >&2
  echo "a harder failure than any number of skips, not a pass." >&2
  exit 1
fi

# Count events with a "Test" field so that package-level skip events (a package
# with no test files) are not charged against a budget meant for tests.
count_action() {
  grep "\"Action\":\"$1\"" "$REPORT" | grep -c '"Test":"'
}

skipped="$(count_action skip)"
passed="$(count_action pass)"
failed="$(count_action fail)"

# Same reasoning as check-test-only-code.sh's zero-findings guard: a report
# containing no test outcomes whatsoever is a broken run, and reporting "0
# skips, within budget" would be a vacuous pass by the guard against vacuous
# passes.
if [ "$passed" -eq 0 ] && [ "$failed" -eq 0 ] && [ "$skipped" -eq 0 ]; then
  echo "ERROR: $REPORT contains no test results at all for job '$JOB'." >&2
  echo "Not a clean run -- a run that did not happen. First lines:" >&2
  head -5 "$REPORT" | sed 's/^/    /' >&2
  exit 1
fi

# A PACKAGE THAT DID NOT BUILD IS NOT A LEDGER VIOLATION, AND SAYING SO IS THIS
# CHECK'S JOB RATHER THAN THE READER'S.
#
# A package that fails to build produces no skips of any kind, so EVERY ledger
# line for the job reads `got 0` at once and the loop below reports each one as
# "the test stopped skipping, or was renamed" -- naming tests that are fine, and
# sending the reader to scripts/skip-ledger.tsv to fix a file that is correct.
# The repair that suggests itself there is deleting a ledger line that is doing
# its job. Measured on `Test Go (engine) on 1.26`, run 34718764482, where the
# real cause was a TLS handshake timeout fetching a module, eleven lines earlier
# in a different step (cleat#1388).
#
# The zero-results guard above does not catch it: `go test ./engine/...` builds
# several packages, so one failing to build still leaves the others' passes and
# skips in the report, and `passed` is not 0.
#
# DECODED RATHER THAN GREPPED, deliberately. `grep '"Action":"build-fail"'`
# would also match a test that PRINTS that text -- and this repo has tests about
# parsing `go test -json` output, so that is not hypothetical. A decoder asks
# whether the EVENT has that action, which is the actual question.
build_failures="$(python3 - "$REPORT" <<'PYEOF'
import json, sys

# Two shapes mean "did not build", and both are emitted for one failure:
#   {"ImportPath":"...","Action":"build-fail"}
#   {"Action":"fail","Package":"...","FailedBuild":"..."}
# Either alone is enough; reporting the union de-duplicated keeps the message
# short when both appear.
seen = []
for line in open(sys.argv[1], encoding="utf-8", errors="replace"):
    line = line.strip()
    if not line.startswith("{"):
        continue
    try:
        ev = json.loads(line)
    except ValueError:
        continue
    if not isinstance(ev, dict):
        continue
    if ev.get("Action") == "build-fail":
        what = ev.get("ImportPath") or ev.get("Package") or "(unnamed)"
    elif ev.get("Action") == "fail" and ev.get("FailedBuild"):
        what = "%s (failed to build %s)" % (ev.get("Package", "?"), ev["FailedBuild"])
    else:
        continue
    if what not in seen:
        seen.append(what)
for w in seen:
    print(w)
PYEOF
)"

if [ -n "$build_failures" ]; then
  echo "ERROR: '$JOB' did not BUILD, so it produced no skips to check." >&2
  echo "" >&2
  while IFS= read -r pkg; do
    printf '    %s\n' "$pkg" >&2
  done <<< "$build_failures"
  echo "" >&2
  echo "This is NOT a skip-ledger problem and $LEDGER is not the file to edit." >&2
  echo "A package that does not compile emits no skip events, so every ledger" >&2
  echo "line would read 'got 0' and each would be reported as a test that" >&2
  echo "stopped skipping. Fix the build -- for a module download, that is often" >&2
  echo "a network failure in the test step and not a code change at all" >&2
  echo "(cleat#1388)." >&2
  exit 1
fi

# The budget is the SUM of this job's ledger lines, not a number anyone edits.
# See the header of scripts/skip-ledger.tsv for why the single number had to go.
lines="$(ledger_lines | awk -F'\t' -v job="$JOB" '!/^#/ && NF>=3 && $1==job')"
if [ -z "$lines" ]; then
  echo "ERROR: no skip ledger lines for job '$JOB' in $LEDGER." >&2
  echo "Add '<job key><TAB><count><TAB><test regex><TAB><why>'. A job with no" >&2
  echo "ledger is one whose skips can grow without anyone seeing it." >&2
  exit 1
fi
# A duplicated (job key, test regex) is what `merge=union` produces when two
# streams edit the SAME ledger line instead of adding different ones. Both
# copies survive, the budget SUM silently gains the extra count, and the
# ceiling this script exists to hold moves without anyone deciding to move it.
# The __UNATTRIBUTED__ line makes it worse than a doubled grant: line 140 reads
# the FIRST match while the sum reads every one, so the two would disagree.
dupes="$(echo "$lines" | awk -F'\t' '{print $1 "\t" $3}' | sort | uniq -d)"
if [ -n "$dupes" ]; then
  echo "ERROR: $LEDGER has more than one line for the same job and test regex:" >&2
  while IFS= read -r dupe; do
    printf '    %s\n' "$dupe" >&2
  done <<< "$dupes"
  echo "" >&2
  echo "This is what a union merge leaves behind when two branches EDIT one" >&2
  echo "ledger line rather than each adding their own (cleat#1333). Both copies" >&2
  echo "are counted, so the budget is higher than either branch intended." >&2
  echo "Keep the line whose count and justification are current; delete the other." >&2
  exit 1
fi

budget="$(echo "$lines" | awk -F'\t' '{n+=$2} END{print n+0}')"

# The skipped test NAMES, which is what lets each line be checked on its own
# rather than only in aggregate.
names="$(grep '"Action":"skip"' "$REPORT" | grep -o '"Test":"[^"]*"' | sed 's/"Test":"//; s/"$//' | LC_ALL=C sort)"

# A SKIP MATCHED BY TWO LINES IS COUNTED BY BOTH, WHICH MAKES "GIVE IT ITS OWN
# LINE" UNSATISFIABLE (cleat#2729). cleat#2686's four suffix lines --
# /postgres$, /mssql$, /mysql$ -- match ANY skip in the job ending in that
# arm, by design; a later, per-test line for a newly dialect-parameterised
# test matches the SAME skip name. Checking each line against the full
# `$names` list, as before, means the suffix line's own `got` rises by one
# the moment the named line is added -- the named line satisfies nothing,
# because the suffix line was never looking at a reduced set to begin with.
#
# FIX: EACH SKIP IS ATTRIBUTED TO AT MOST ONE LINE, MOST SPECIFIC FIRST. A
# specific line names one or a few tests; a broad line does not name any --
# it matches by dialect/arm suffix alone. The discriminator is whether the
# pattern contains "Test": every per-test line's pattern is built from a Go
# test function name, which always starts with "Test" by the language's own
# convention, and grep -F over the whole ledger confirms the four suffix
# lines are the ONLY ones that do not. A specific line's matches are removed
# from the pool before any broad line gets a turn, so a name already claimed
# by its own line is invisible to a suffix line checking what is left --
# which is exactly the count that line's author measured before the new
# test existed.
specific_lines="$(echo "$lines" | awk -F'\t' '$3 == "__UNATTRIBUTED__" { next } $3 ~ /Test/')"
broad_lines="$(echo "$lines" | awk -F'\t' '$3 == "__UNATTRIBUTED__" { next } $3 !~ /Test/')"

pool="$names"
fail=0
attributed=0

check_ledger_line() {
  local count="$1" pattern="$2" why="$3"
  [ -z "$pattern" ] && return
  got="$(printf '%s\n' "$pool" | grep -cE "$pattern" || true)"
  attributed=$((attributed + got))
  # A subset run cannot see the tests it did not run, so "fewer than declared"
  # is an error only for a full run. "More than declared" is one in both.
  local bad=0
  if [ "$got" -gt "$count" ]; then
    bad=1
  elif [ "$got" -lt "$count" ] && [ "$MODE" = full ]; then
    bad=1
  fi
  if [ "$bad" -eq 1 ]; then
    echo "ERROR: ledger line for '$JOB' expects $count skip(s) matching /$pattern/, got $got." >&2
    if [ "$got" -lt "$count" ]; then
      echo "  Fewer than declared: the test stopped skipping, or was renamed. A line" >&2
      echo "  that matches nothing is a grant covering something that is not there." >&2
      echo >&2
      echo "  RUNNING THIS LOCALLY? A ledger line describes the CI environment, and" >&2
      echo "  a laptop is not one. A toolchain-gated line reads 'got 0' wherever the" >&2
      echo "  toolchain IS installed -- TestRustAllHostCallsCompiles expects a skip" >&2
      echo "  for absent cargo and runs on a machine that has it. Same for a" >&2
      echo "  dialect-gated line when your DSNs differ from the job's." >&2
      echo >&2
      echo "  So a local run can confirm a line you just ADDED does not error; it" >&2
      echo "  cannot vouch for the file. Check the failing line against your own" >&2
      echo "  environment before changing it -- the file is CI's answer, not yours." >&2
    else
      echo "  More than declared: something new is skipping under a reason written" >&2
      echo "  for something else. Give it its own line." >&2
    fi
    if [[ "$pattern" != *Test* ]]; then
      echo >&2
      echo "  This line's pattern has no \"Test\" in it, so this checker treats it as" >&2
      echo "  BROAD -- it is checked against every skip no specific line already" >&2
      echo "  claimed, rather than against one test by name." >&2
      if [ "$got" -gt "$count" ]; then
        echo "  DO NOT bump this count for a newly-skipping test. Add a new line for" >&2
        echo "  just that test instead, in its own skip-ledger.d fragment, under this" >&2
        echo "  same job key: a specific line's matches are removed from the pool" >&2
        echo "  before any broad line is checked (cleat#2729), so the new line" >&2
        echo "  satisfies this error without editing this one -- and without" >&2
        echo "  conflicting with any other concurrent PR doing the same thing." >&2
        echo "  (Three PRs bumped this exact line instead and didn't need to:" >&2
        echo "  cleat#2908.)" >&2
      else
        echo "  If a new test's own named line didn't fix this, that line's pattern" >&2
        echo "  is missing \"Test\" too (a typo, or a name that isn't a Go test" >&2
        echo "  identifier) and is being treated as broad when it was meant to be" >&2
        echo "  specific." >&2
      fi
    fi
    echo "  reason on file: $why" >&2
    fail=1
  fi
  # Remove this line's matches from the pool so a line processed after it --
  # necessarily broader, since specific_lines run first -- does not see them.
  pool="$(printf '%s\n' "$pool" | grep -vE "$pattern" || true)"
}

while IFS=$'\t' read -r _job count pattern why; do
  check_ledger_line "$count" "$pattern" "$why"
done <<EOF
$specific_lines
EOF

# --subset does not consult broad lines: a broad line names no test, so it
# would absorb a new skip in a partial run. Whatever it would have matched
# stays in the pool and is reported as residual below.
if [ "$MODE" = full ]; then
  while IFS=$'\t' read -r _job count pattern why; do
    check_ledger_line "$count" "$pattern" "$why"
  done <<EOF
$broad_lines
EOF
fi

if [ "$MODE" = subset ]; then
  # `pool` now holds every skip name no specific line claimed.
  residual="$(printf '%s\n' "$pool" | grep -v '^$' || true)"
  if [ -n "$residual" ]; then
    echo "ERROR: --subset '$JOB': $(printf '%s\n' "$residual" | grep -c .) skip(s) match no specific ledger line for this key:" >&2
    while IFS= read -r name; do
      printf '    %s\n' "$name" >&2
    done <<< "$residual"
    echo >&2
    echo "Add one fragment per test, scripts/skip-ledger.d/<test-name>.tsv:" >&2
    echo "    $JOB<TAB><count><TAB>^<TestName>(/<subtest>)?\$<TAB><why>" >&2
    echo "A new test needs only its fragment. For a skip the __UNATTRIBUTED__" >&2
    echo "allowance used to cover, ALSO lower __UNATTRIBUTED__ for '$JOB' by the" >&2
    echo "same count in the same change, as the ledger's history does: a line left" >&2
    echo "unlowered is slack that absorbs the next unledgered skip in a full run." >&2
    fail=1
  fi
  if [ "$fail" -ne 0 ]; then
    exit 1
  fi
  echo "job=$JOB mode=subset skipped=$skipped (passed=$passed failed=$failed)"
  if [ "$failed" -gt 0 ]; then
    echo >&2
    echo "WARNING: this report contains $failed failing test(s):" >&2
    grep '"Action":"fail"' "$REPORT" |
      grep '"Test":"' |
      sed -E 's/.*"Package":"([^"]*)".*"Test":"([^"]*)".*/  \1\t\2/' |
      LC_ALL=C sort -u >&2
  fi
  echo "OK: every skip in this partial run of '$JOB' is named by a specific ledger line."
  exit 0
fi

# Whatever matched no pattern lands against the inherited remainder, which may
# only shrink. A new skip that nobody attributed pushes this over and fails --
# that is the forcing function, not a side effect.
legacy="$(echo "$lines" | awk -F'\t' '$3=="__UNATTRIBUTED__" {print $2+0; exit}')"
legacy="${legacy:-0}"
unattributed=$((skipped - attributed))
if [ "$unattributed" -gt "$legacy" ]; then
  echo "ERROR: '$JOB' has $unattributed skip(s) matching no ledger line; the" >&2
  echo "inherited allowance is $legacy and may only shrink." >&2
  echo >&2
  echo "Add a line naming the new skip and why, rather than raising a total:" >&2
  echo "    $JOB<TAB><count><TAB><test regex><TAB><why>" >&2
  echo >&2
  echo "Attribute by NAME, not by delta -- a registeredBackends test costs two" >&2
  echo "skips in a PostgreSQL-only job and a dialect-gated one costs one:" >&2
  echo "    go test ./<pkg>/ -run <Name> -json | grep '\"Action\":\"skip\"'" >&2
  fail=1
fi
if [ "$fail" -ne 0 ]; then
  exit 1
fi

echo "job=$JOB skipped=$skipped budget=$budget (passed=$passed failed=$failed)"

# A skip count read off a failing run is not a measurement of anything: a test
# that dies early never reaches the subtests that would have skipped, so the
# number is low by an unknown amount. Whoever writes it into the ledger then
# records a ceiling nobody can reach, and this file's own history says that is
# how the guard stops being able to fail.
#
# Not fatal -- the test step that produced this report has already failed the
# job -- but loud, because the number printed above is about to be copied into
# a comment claiming it was measured.
if [ "$failed" -gt 0 ]; then
  echo >&2
  echo "WARNING: this report contains $failed failing test(s), so the skip count" >&2
  echo "above is not a usable measurement -- do not write it into" >&2
  echo "scripts/skip-ledger.tsv. Fix the failures and re-measure." >&2
  echo >&2
  # NAME them. Every workflow step that produces one of these reports redirects
  # the test output into it -- `go test -json ... > test-report.json 2>&1` --
  # and no workflow uploads the file. So on a job whose tests fail, the failing
  # test names exist nowhere a reader can reach: not in the step log, which got
  # only the shell's exit code, and not in an artifact, because there is none.
  #
  # Measured 2026-09-04 on PR #672: `Layer 3 -- Multi-DB` reported
  # `passed=0 failed=4` and the four names were unavailable. The job could be
  # seen to have failed and not what failed, which is the same distance from a
  # usable result as a green run that measured nothing.
  #
  # This block is the cheapest place to fix it: this script already parses the
  # report for the skip list below, already runs in every job that writes one,
  # and already knows the count it is refusing to act on.
  echo "Failing tests:" >&2
  # Same filter discipline as the skip list: keep only test-level events before
  # rewriting, because sed passes a non-matching line through verbatim and a
  # package-level fail event would otherwise print as raw JSON.
  grep '"Action":"fail"' "$REPORT" |
    grep '"Test":"' |
    sed -E 's/.*"Package":"([^"]*)".*"Test":"([^"]*)".*/  \1\t\2/' |
    LC_ALL=C sort -u >&2
  echo >&2
  echo "If you are running locally: './engine/...' matches two database-backed" >&2
  echo "packages, and without '-p 1' they run concurrently against one database" >&2
  echo "and delete each other's fixtures. See the header of skip-ledger.tsv." >&2
  echo >&2
fi

if [ "$skipped" -gt "$budget" ]; then
  echo >&2
  echo "ERROR: '$JOB' skipped $skipped tests, budget is $budget." >&2
  echo >&2
  echo "Skipped tests:" >&2
  # Filter to test events before rewriting: sed passes a non-matching line
  # through verbatim, so a package-level skip event would otherwise be printed
  # as raw JSON in the middle of the list.
  grep '"Action":"skip"' "$REPORT" |
    grep '"Test":"' |
    sed -E 's/.*"Package":"([^"]*)".*"Test":"([^"]*)".*/  \1\t\2/' |
    LC_ALL=C sort -u >&2
  echo >&2
  echo "This usually means a service or toolchain the job provisions did not" >&2
  echo "come up, and the tests that needed it evaporated rather than failed." >&2
  echo "Check the service is reachable from where the tests run -- a service" >&2
  echo "container with no published 'ports:' is unreachable from a job that" >&2
  echo "runs on the runner rather than inside a container, and 127.0.0.1 is" >&2
  echo "not interchangeable with localhost on GitHub runners." >&2
  exit 1
fi

if [ "$skipped" -lt "$budget" ]; then
  echo "NOTE: under budget by $((budget - skipped)). Lower the __UNATTRIBUTED__ line"
  echo "      for '$JOB' in $LEDGER to lock it in -- that line is a ratchet and this"
  echo "      is the direction it is allowed to move."
fi

echo "OK: '$JOB' skips are within budget."
