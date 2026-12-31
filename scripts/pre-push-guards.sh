#!/usr/bin/env bash
#
# Run the repo's EXISTING scripts/check-* guards that the changed paths trigger,
# before the first push (cleat#5344).
#
#   scripts/pre-push-guards.sh                 # select by changed path, run, summarise
#   scripts/pre-push-guards.sh --list          # the whole mapping; runs nothing
#   scripts/pre-push-guards.sh --dry-run       # select for the current diff; runs nothing
#   scripts/pre-push-guards.sh --slow          # also run the opt-in guards (dead-exports)
#   scripts/pre-push-guards.sh --base REF      # diff against merge-base(REF, HEAD)
#   scripts/pre-push-guards.sh --self-test
#
# WHY IT EXISTS. `make lint` and .githooks/pre-push run no scripts/check-*
# guard, and CI's Lint job runs about fifty of them, so a first push could be
# CI-red on a guard nobody had run. This adds no rule: every guard named below is
# an existing script that a CI step runs (the table in rules() is the mapping).
#
# WHAT IS COMPARED. The merge base of origin/develop and HEAD, against the working
# tree: committed, staged, unstaged and untracked paths. A two-dot diff would
# count develop's later commits as yours. There is no fetch; the base is "as of
# your last `git fetch`", and both shas are printed.
#
# EXIT STATUS (CLAUDE.md, "give 'I could not look' its own exit status"):
#   0  every guard that was triggered and runnable ran and passed, or none was
#      triggered. Opt-in and CI-only guards are listed, and do not change it.
#   1  at least one guard failed; the last line names each.
#   2  nothing failed but something could not be established: no base, a missing
#      tool or wasmtime archive, a `go test -list` that does not return the named
#      tests, a guard that itself exited 2, or a bad flag. Printed as UNMEASURED.
#      This is a failure of the check, not a finding about the tree. 1 wins over 2.
#
# NOT RUN HERE, and printed whenever triggered: guards that need a live database,
# a CI job's report or the network (CI-only), and check-dead-exports.sh, which
# took more than ten minutes where it was timed (opt-in: --slow).
#
# Bash 3.2 compatible (macOS /usr/bin/env bash): no associative arrays, no
# mapfile. Each guard is an argv array, never a string that gets word-split.
#
# set -e is off on purpose: the runner has to see a guard's non-zero status
# rather than die on it.

set -uo pipefail

ROOT=$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel 2>/dev/null) || ROOT=""

DIALECT_RE='registeredBackends|forEachBackend|DialectPostgres|t\.Skip'
TRACE_RE='http\.NewRequest(WithContext)?\('
WASMTIME_MARK=${PPG_WASMTIME_MARK:-$ROOT/.wasmtime/wasmtime-go/go.mod}

WF_IDS="wf-test-cmd wf-test-plugin wf-test-engine wf-concurrency wf-pr-triggers wf-package-coverage wf-invoked-executables wf-guards wf-job-timeouts"
HOSTABI_IDS="doc-consistency sdk-coverage sdk-coverage-executed hostfunc-budget parity-tests"
GO_IDS="reattach dead-exports"
SKIP_IDS="skips skip-budget-selftest ci-skip-budget-report"
MIGRATION_IDS="migration-versions pg-migration-citations migration-numbers ci-migration-rerun"

# Canonical run order, and the set of ids that exist.
ALL_IDS="$MIGRATION_IDS $WF_IDS go-work-floor $HOSTABI_IDS $GO_IDS $SKIP_IDS trace-test ci-ports-compile"

# rules: <kind> TAB <glob> TAB <ids>. One source for --list and for selection.
#   path          the changed path matches the glob
#   test-content  a *_test.go whose content (working tree or merge base) matches DIALECT_RE
#   added-line    a non-test .go with an ADDED line matching TRACE_RE
rules() {
  printf '%s\t%s\t%s\n' \
    path 'migrations/*' "$MIGRATION_IDS" \
    path '.github/workflows/*' "$WF_IDS" \
    path 'go.work' "$WF_IDS go-work-floor" \
    path 'ABI.md' "$HOSTABI_IDS" \
    path 'engine/imports.go' "$HOSTABI_IDS" \
    path 'engine/wasmtime_hostfuncs*' "$HOSTABI_IDS" \
    path 'engine/wasmtime_wasi.go' "$HOSTABI_IDS" \
    path '*.go' "$GO_IDS" \
    path 'cleat/*' 'ci-ports-compile' \
    path 'go.mod' 'ci-ports-compile' \
    path 'go.sum' 'ci-ports-compile' \
    test-content '*_test.go' "$SKIP_IDS" \
    added-line '*.go' 'trace-test'
}

# guard_kind ID -> run | optin | ci
guard_kind() {
  case "$1" in
    dead-exports) echo optin ;;
    ci-*) echo ci ;;
    *) echo run ;;
  esac
}

# guard_note ID -> why it is not run here (optin and ci only)
guard_note() {
  case "$1" in
    dead-exports) echo "check-dead-exports.sh: more than 600 s where timed (2026-12-30), did not finish" ;;
    ci-migration-rerun) echo "the migration re-run check is a live SQL Server/MySQL test (database)" ;;
    ci-skip-budget-report) echo "check-skip-budget.sh <job> <report> needs a CI job's test report" ;;
    ci-ports-compile) echo "check-ports-compile.sh clones cleat-ports (network); 'make check-ports'" ;;
    *) echo "" ;;
  esac
}

# guard_cmds ID: sets PRE (an optional self-test argv run first), ARGV, and for a
# go-test guard GOTEST_PKG / GOTEST_NAMES. Every `go test` carries -count=1: these
# tests read workflow files through `..`, outside their package directory, and go
# test's cache cannot see an edit to one (CLAUDE.md, "go test caches on files
# opened INSIDE the package directory").
guard_cmds() {
  PRE=()
  ARGV=()
  GOTEST_PKG=""
  GOTEST_NAMES=""
  case "$1" in
    skips) PRE=(scripts/check-skips.sh --self-test); ARGV=(scripts/check-skips.sh) ;;
    skip-budget-selftest) ARGV=(scripts/check-skip-budget.sh --self-test) ;;
    reattach) PRE=(python3 scripts/check-doc-comment-reattachment.py --self-test)
      ARGV=(python3 scripts/check-doc-comment-reattachment.py "${MB:-<merge-base>}" HEAD) ;;
    dead-exports) ARGV=(scripts/check-dead-exports.sh) ;;
    migration-versions) PRE=(scripts/check-migration-versions.sh --self-test); ARGV=(scripts/check-migration-versions.sh) ;;
    pg-migration-citations) PRE=(scripts/check-postgres-migration-citations.py --self-test); ARGV=(scripts/check-postgres-migration-citations.py) ;;
    migration-numbers) PRE=(python3 scripts/check_migration_numbers.py --self-test); ARGV=(python3 scripts/check_migration_numbers.py) ;;
    wf-concurrency) PRE=(scripts/check-workflow-concurrency.sh --self-test); ARGV=(scripts/check-workflow-concurrency.sh) ;;
    wf-pr-triggers) ARGV=(scripts/check-workflow-pr-triggers.sh) ;;
    wf-package-coverage) ARGV=(scripts/check-ci-package-coverage.sh) ;;
    wf-invoked-executables) PRE=(scripts/check-workflow-invoked-executables.py --self-test); ARGV=(scripts/check-workflow-invoked-executables.py) ;;
    wf-guards) PRE=(scripts/check-workflow-guards.py --self-test); ARGV=(scripts/check-workflow-guards.py) ;;
    wf-job-timeouts) PRE=(scripts/check-workflow-job-timeouts.py --self-test); ARGV=(scripts/check-workflow-job-timeouts.py) ;;
    go-work-floor) PRE=(scripts/check-go-work-floor.sh --self-test); ARGV=(scripts/check-go-work-floor.sh) ;;
    doc-consistency) ARGV=(scripts/check-doc-consistency.sh) ;;
    sdk-coverage) PRE=(scripts/sdk-host-call-coverage.py --self-test); ARGV=(scripts/sdk-host-call-coverage.py --check) ;;
    sdk-coverage-executed) ARGV=(scripts/sdk-host-call-coverage.py --check-executed) ;;
    hostfunc-budget) ARGV=(scripts/check-hostfunc-budget.sh) ;;
    wf-test-cmd)
      GOTEST_PKG=./cmd/cleat
      GOTEST_NAMES="TestWorkflowClaimsAboutRequiredChecksAreTrue TestAConditionalJobStatesWhatItCannotSee TestAHungChaosSampleLeavesSomethingToRead TestTheChaosSampleDiagnosisGuardNamesEachWayOfLosingIt" ;;
    wf-test-plugin)
      GOTEST_PKG=./plugin
      GOTEST_NAMES="TestEveryMultiBackendTestIsSelectedByTheMultiDialectJob TestTheDetectionFollowsAHelper" ;;
    wf-test-engine)
      GOTEST_PKG=./engine
      GOTEST_NAMES="TestEveryToolchainBuildingTestInAnyTier1PackageIsExcludedAndRunByAJobThatProvidesIt TestTheToolchainPresenceCheckNamesAPackageWhoseLastTestForALanguageIsGone TestEveryToolchainBuildingTestIsExcludedFromTier1AndRunByTheE2EJob" ;;
    parity-tests)
      GOTEST_PKG=./engine
      GOTEST_NAMES="TestParityCoversEveryRegisteredHostFunction TestNeitherRuntimeHasHostFunctionsTheOtherLacks TestWasmtimeSatisfiesEveryWazeroHostImport" ;;
    trace-test)
      GOTEST_PKG=./plugin
      GOTEST_NAMES="TestEveryOutboundCallJoinsTheTrace" ;;
    ci-*) ARGV=() ;;
    *) return 1 ;;
  esac
  if [ -n "$GOTEST_PKG" ]; then
    local re="" n
    for n in $GOTEST_NAMES; do re="${re:+$re|}$n"; done
    ARGV=(go test "$GOTEST_PKG" -count=1 -run "^($re)\$")
  fi
  return 0
}

# argv_ok ARGV...: sets REASON and fails when a `go test` lacks -count=1.
argv_ok() {
  local a
  if [ "${1:-}" = go ] && [ "${2:-}" = test ]; then
    for a in "$@"; do
      [ "$a" = "-count=1" ] && return 0
    done
    REASON="go test argv lacks -count=1, so a cached pass could stand for an edited workflow file"
    return 1
  fi
  return 0
}

have_tool() { command -v "$1" >/dev/null 2>&1; }

# argv_script ARGV...: the repo script an argv runs (empty for `go test`).
argv_script() {
  case "${1:-}" in
    go) ;;
    python3) echo "${2:-}" ;;
    scripts/*) echo "$1" ;;
  esac
}

# tools_ok ARGV...: the interpreter and the script exist; sets REASON.
tools_ok() {
  local script
  case "$1" in
    go)
      have_tool go || { REASON="go is not installed"; return 1; }
      [ -f "$WASMTIME_MARK" ] || { REASON="no prepared wasmtime library ($WASMTIME_MARK): run 'make wasmtime-archive' once per checkout"; return 1; } ;;
    python3)
      have_tool python3 || { REASON="python3 is not installed"; return 1; } ;;
  esac
  script=$(argv_script "$@")
  if [ -n "$script" ]; then
    [ -f "$ROOT/$script" ] || { REASON="$script does not exist"; return 1; }
    case "$script" in
      *.py) have_tool python3 || { REASON="python3 is not installed (needed by $script)"; return 1; } ;;
    esac
    case "$1" in
      python3) ;;
      *) [ -x "$ROOT/$script" ] || { REASON="$script is not executable"; return 1; } ;;
    esac
  fi
  return 0
}

# guard_precheck ID: 0 ready; 1 a failure (a build failure shows up as the -list
# failing: printed unfiltered, since it is the user's own breakage); 2 could not
# establish (REASON set).
guard_precheck() {
  REASON=""
  guard_cmds "$1" || { REASON="unknown guard id"; return 2; }
  [ "${#ARGV[@]}" -gt 0 ] || return 0
  tools_ok "${ARGV[@]}" || return 2
  if [ "${#PRE[@]}" -gt 0 ]; then tools_ok "${PRE[@]}" || return 2; fi
  if [ -n "$GOTEST_PKG" ]; then
    local re="" n out err rc=0 got missing="" extra=""
    for n in $GOTEST_NAMES; do re="${re:+$re|}$n"; done
    err=$(mktemp "${TMPDIR:-/tmp}/ppg-list.XXXXXX") || { REASON="mktemp failed"; return 2; }
    out=$(go test "$GOTEST_PKG" -count=1 -list "^($re)\$" 2>"$err") || rc=$?
    if [ "$rc" -ne 0 ]; then
      echo "go test $GOTEST_PKG -list failed (rc=$rc); the package may not build:" >&2
      printf '%s\n' "$out" >&2
      cat "$err" >&2
      rm -f "$err"
      return 1
    fi
    rm -f "$err"
    got=$(printf '%s\n' "$out" | grep -E '^Test' || true)
    for n in $GOTEST_NAMES; do
      grep -qx -- "$n" <<<"$got" || missing="$missing $n"
    done
    while IFS= read -r n; do
      [ -n "$n" ] || continue
      case " $GOTEST_NAMES " in *" $n "*) ;; *) extra="$extra $n" ;; esac
    done <<<"$got"
    if [ -n "$missing" ] || [ -n "$extra" ]; then
      REASON="go test -list did not return exactly the named tests; missing:${missing:- none}; unexpected:${extra:- none}"
      return 2
    fi
  fi
  return 0
}

# guard_run ID: run PRE then ARGV from the repo root, output unfiltered.
guard_run() {
  guard_cmds "$1" || return 2
  local rc=0
  if [ "${#PRE[@]}" -gt 0 ]; then
    (cd "$ROOT" && "${PRE[@]}") || return $?
  fi
  (cd "$ROOT" && "${ARGV[@]}") || rc=$?
  return "$rc"
}

# ---- selection ---------------------------------------------------------------

SEL_ID=()
SEL_TRIG=()
SEL_MORE=()
UNTR=()

emit() { # ID PATH
  local id=$1 path=$2 i=0
  while [ "$i" -lt "${#SEL_ID[@]}" ]; do
    if [ "${SEL_ID[$i]}" = "$id" ]; then
      SEL_MORE[i]=$(( SEL_MORE[i] + 1 ))
      return 0
    fi
    i=$(( i + 1 ))
  done
  SEL_ID[${#SEL_ID[@]}]=$id
  SEL_TRIG[${#SEL_TRIG[@]}]=$path
  SEL_MORE[${#SEL_MORE[@]}]=0
}

# NUL-separated. --no-renames lists both sides of a rename, so a migration moved
# out of migrations/ still triggers; deleted paths stay listed.
changed_paths() { # BASE
  git diff --name-only --no-renames -z "$1" -- || return 1
  git ls-files -z -o --exclude-standard
}

# Content at the working tree OR at the base, so a deleted file and a removed
# t.Skip both still count as touching a dialect-gated test. No pipe into
# `grep -q`: with pipefail that is a SIGPIPE false negative.
test_content_matches() { # PATH BASE
  local p=$1 base=$2 old
  if [ -f "$p" ] && grep -Eq -- "$DIALECT_RE" "$p"; then return 0; fi
  if git cat-file -e "$base:$p" 2>/dev/null; then
    old=$(git show "$base:$p" 2>/dev/null) || old=""
    grep -Eq -- "$DIALECT_RE" <<<"$old" && return 0
  fi
  return 1
}

# Lines this change adds to PATH; the whole file when it is untracked.
added_lines() { # PATH BASE
  local p=$1 base=$2
  if git ls-files --error-unmatch -- "$p" >/dev/null 2>&1; then
    git diff -U0 --no-renames "$base" -- "$p" | awk '/^\+\+\+/ {next} /^\+/ {print}'
  elif [ -f "$p" ]; then
    cat -- "$p"
  fi
}

is_tracked() { git ls-files --error-unmatch -- "$1" >/dev/null 2>&1; }

# Several guards read `git ls-files` (check-migration-versions.sh,
# check_migration_numbers.py, the outbound-call trace test, ...), so a NEW file git
# does not know yet is invisible to them: measured 2026-12-30, a second migration
# at an existing version passed all three migration guards while untracked and
# failed two of them after `git add -N`. A pass over it is not a pass.
note_untracked() { # PATH: an untracked path that triggered a guard
  local x
  if [ "${#UNTR[@]}" -gt 0 ]; then
    for x in "${UNTR[@]}"; do [ "$x" = "$1" ] && return 0; done
  fi
  UNTR[${#UNTR[@]}]=$1
}

untracked_warning() {
  local x
  [ "${#UNTR[@]}" -gt 0 ] || return 0
  echo "WARNING: ${#UNTR[@]} untracked file(s) triggered guards, and guards that read 'git ls-files'"
  echo "  cannot see them, so a pass over them proves less than it says. Run 'git add -N <file>'"
  echo "  (intent-to-add) or 'git add' first:"
  for x in "${UNTR[@]}"; do echo "    $x"; done
}

select_guards() { # BASE
  local base=$1 p kind glob ids id rules_text add
  rules_text=$(rules)
  while IFS= read -r -d '' p; do
    while IFS=$'\t' read -r kind glob ids; do
      # shellcheck disable=SC2254  # the glob is data, matched as a pattern on purpose
      case "$p" in
        $glob) ;;
        *) continue ;;
      esac
      case "$kind" in
        path) ;;
        test-content)
          test_content_matches "$p" "$base" || continue ;;
        added-line)
          case "$p" in *_test.go) continue ;; esac
          add=$(added_lines "$p" "$base")
          grep -Eq -- "$TRACE_RE" <<<"$add" || continue ;;
      esac
      # Only a file that is on disk can be an UNTRACKED one. A path git rm'd, or
      # the old side of a git mv, is absent from the index and from the tree, and
      # `git add -N` would fail on it: it is a deletion, not a file to add.
      if ! is_tracked "$p" && { [ -e "$p" ] || [ -L "$p" ]; }; then note_untracked "$p"; fi
      for id in $ids; do emit "$id" "$p"; done
    done <<<"$rules_text"
  done < <(changed_paths "$base")
}

sel_index() { # ID -> index in SEL_ID, or ""
  local i=0
  while [ "$i" -lt "${#SEL_ID[@]}" ]; do
    [ "${SEL_ID[$i]}" = "$1" ] && { echo "$i"; return 0; }
    i=$(( i + 1 ))
  done
  return 1
}

# ---- running -----------------------------------------------------------------

FAILED=()
UNMEAS=()
NOTRUN=()
CIONLY=()
PASSED=0

trig_text() { # index
  local t=${SEL_TRIG[$1]} m=${SEL_MORE[$1]}
  if [ "$m" -gt 0 ]; then printf '%s +%s more' "$t" "$m"; else printf '%s' "$t"; fi
}

run_one() { # ID INDEX
  local id=$1 idx=$2 rc=0 start=$SECONDS pre=""
  guard_cmds "$id" || { echo "== $id: no such guard"; UNMEAS[${#UNMEAS[@]}]="$id (no such guard id)"; return; }
  if [ "${#PRE[@]}" -gt 0 ]; then pre="$(printf '%s ' "${PRE[@]}")&& "; fi
  printf '== %s: %s%s (triggered by %s)\n' "$id" "$pre" "$(printf '%s ' "${ARGV[@]}")" "$(trig_text "$idx")"
  if ! argv_ok "${ARGV[@]}"; then
    echo "UNMEASURED $id: $REASON"
    UNMEAS[${#UNMEAS[@]}]="$id ($REASON)"
    return
  fi
  REASON=""
  guard_precheck "$id" || rc=$?
  if [ "$rc" -eq 1 ]; then
    echo "FAIL $id: could not even list its tests ($(( SECONDS - start ))s)"
    FAILED[${#FAILED[@]}]="$id (go test -list failed; see above)"
    return
  elif [ "$rc" -ne 0 ]; then
    echo "UNMEASURED $id: $REASON"
    UNMEAS[${#UNMEAS[@]}]="$id ($REASON)"
    return
  fi
  rc=0
  guard_run "$id" || rc=$?
  if [ "$rc" -eq 0 ]; then
    echo "PASS $id ($(( SECONDS - start ))s)"
    PASSED=$(( PASSED + 1 ))
  elif [ "$rc" -eq 2 ]; then
    echo "UNMEASURED $id: the guard itself exited 2 ($(( SECONDS - start ))s)"
    UNMEAS[${#UNMEAS[@]}]="$id (the guard itself exited 2)"
  else
    echo "FAIL $id rc=$rc ($(( SECONDS - start ))s)"
    FAILED[${#FAILED[@]}]="$id (rc=$rc)"
  fi
}

join_by_comma() { local out="" x; for x in "$@"; do out="${out:+$out, }$x"; done; printf '%s' "$out"; }

run_selected() { # SLOW
  local slow=$1 id idx kind
  for id in $ALL_IDS; do
    idx=$(sel_index "$id") || continue
    kind=$(guard_kind "$id")
    case "$kind" in
      ci) CIONLY[${#CIONLY[@]}]="$id: $(guard_note "$id") [triggered by $(trig_text "$idx")]"; continue ;;
      optin)
        if [ "$slow" -ne 1 ]; then
          NOTRUN[${#NOTRUN[@]}]="$id: $(guard_note "$id") [triggered by $(trig_text "$idx")]"
          continue
        fi ;;
    esac
    run_one "$id" "$idx"
  done
}

summary() { # returns the exit status
  local x rc=0 parts=""
  echo
  echo "---- summary ----"
  echo "passed: $PASSED"
  untracked_warning
  if [ "${#FAILED[@]}" -gt 0 ]; then
    for x in "${FAILED[@]}"; do echo "FAIL: $x"; done
  fi
  if [ "${#UNMEAS[@]}" -gt 0 ]; then
    for x in "${UNMEAS[@]}"; do echo "UNMEASURED: $x"; done
    echo "  (UNMEASURED is a failure of the check, not a finding about the tree)"
  fi
  if [ "${#NOTRUN[@]}" -gt 0 ]; then
    echo "NOT RUN (opt-in, rerun with --slow):"
    for x in "${NOTRUN[@]}"; do echo "  $x"; done
  fi
  if [ "${#CIONLY[@]}" -gt 0 ]; then
    echo "CI-only (not run here):"
    for x in "${CIONLY[@]}"; do echo "  $x"; done
  fi
  if [ "${#FAILED[@]}" -gt 0 ]; then
    parts="FAILED $(join_by_comma "${FAILED[@]}")"
    rc=1
  fi
  if [ "${#UNMEAS[@]}" -gt 0 ]; then
    parts="${parts:+$parts; }UNMEASURED $(join_by_comma "${UNMEAS[@]}")"
    [ "$rc" -eq 0 ] && rc=2
  fi
  local counts="fail=${#FAILED[@]} unmeasured=${#UNMEAS[@]} not-run=${#NOTRUN[@]} ci-only=${#CIONLY[@]}"
  if [ -z "$parts" ]; then parts="ok"; fi
  echo "pre-push-guards: $parts ($counts)"
  return "$rc"
}

reminders() {
  if sel_index skips >/dev/null; then
    echo "REMINDER: a dialect-gated test changed. Run it once per dialect with ONLY that"
    echo "  dialect's DSN set, read the skip NAMES (not the count), and add a"
    echo "  scripts/skip-ledger.d/ fragment for any test that can skip (CLAUDE.md rule 1)."
  fi
  untracked_warning
  if sel_index reattach >/dev/null && [ "$DIRTY" -eq 1 ]; then
    echo "NOTE: uncommitted changes present. check-doc-comment-reattachment.py compares"
    echo "  $MB..HEAD, so it cannot see them: commit first for it to cover them."
  fi
}

usage() {
  cat <<'EOF'
usage: scripts/pre-push-guards.sh [--list | --dry-run | --self-test] [--slow] [--base REF]
  (no flag)    select guards for the changed paths, run them, summarise
  --list       print the whole mapping and each guard's command; run nothing
  --dry-run    print the guards the current diff selects; run nothing
  --slow       also run opt-in guards (check-dead-exports.sh: >10 minutes)
  --base REF   compare against merge-base(REF, HEAD) (default origin/develop)
  --self-test  prove the mapping and the exit statuses on a throwaway repo
exit: 0 pass | 1 a guard failed (named) | 2 UNMEASURED (the check could not look)
EOF
}

list_mapping() {
  local kind glob ids id
  MB="<merge-base>"
  echo "mapping (changed path -> guards); merge-base(origin/develop, HEAD) vs working tree:"
  while IFS=$'\t' read -r kind glob ids; do
    case "$kind" in
      path) printf '  path %s\n' "$glob" ;;
      test-content) printf '  %s whose content (working tree or base) matches /%s/\n' "$glob" "$DIALECT_RE" ;;
      added-line) printf '  non-test %s with an ADDED line matching /%s/\n' "$glob" "$TRACE_RE" ;;
    esac
    printf '      -> %s\n' "$ids"
  done < <(rules)
  echo
  echo "guards (id [kind]: command):"
  for id in $ALL_IDS; do
    guard_cmds "$id" || continue
    case "$(guard_kind "$id")" in
      run) printf '  %s [run]:' "$id" ;;
      optin) printf '  %s [opt-in --slow]:' "$id" ;;
      ci) printf '  %s [CI-only]:' "$id" ;;
    esac
    if [ "${#ARGV[@]}" -gt 0 ]; then
      [ "${#PRE[@]}" -gt 0 ] && printf ' %s &&' "${PRE[*]}"
      printf ' %s\n' "${ARGV[*]}"
    else
      printf ' (not run) %s\n' "$(guard_note "$id")"
    fi
    case "$(guard_kind "$id")" in
      optin) printf '      %s\n' "$(guard_note "$id")" ;;
    esac
  done
  echo
  echo "anything else triggers no guard. Not wired: guards that need a live database, a"
  echo "CI job's report or the network (the [CI-only] ids), and the guards that read a PR"
  echo "body or the GitHub API."
}

# ---- main --------------------------------------------------------------------

DIRTY=0
MB=""
SELFTEST_TMP=""

run_main() {
  local mode=run slow=0 baseref=origin/develop
  while [ $# -gt 0 ]; do
    case "$1" in
      --list) mode=list ;;
      --dry-run) mode=dry ;;
      --slow) slow=1 ;;
      --base)
        [ $# -ge 2 ] || { echo "--base needs a REF" >&2; usage >&2; return 2; }
        baseref=$2; shift ;;
      -h|--help) usage; return 0 ;;
      *) echo "unknown argument: $1" >&2; usage >&2; return 2 ;;
    esac
    shift
  done
  if [ "$mode" = list ]; then list_mapping; return 0; fi

  if ! git rev-parse --verify --quiet "$baseref^{commit}" >/dev/null; then
    echo "UNMEASURED: base '$baseref' does not resolve here (git fetch origin develop, or pass --base REF)."
    echo "  This is a failure of the check, not a finding about the tree. No guard was run."
    echo "pre-push-guards: UNMEASURED base (fail=0 unmeasured=1 not-run=0 ci-only=0)"
    return 2
  fi
  if ! MB=$(git merge-base "$baseref" HEAD 2>/dev/null) || [ -z "$MB" ]; then
    echo "UNMEASURED: no merge base between '$baseref' and HEAD (a shallow clone?)."
    echo "  This is a failure of the check, not a finding about the tree. No guard was run."
    echo "pre-push-guards: UNMEASURED merge-base (fail=0 unmeasured=1 not-run=0 ci-only=0)"
    return 2
  fi
  echo "base: $baseref = $(git rev-parse "$baseref^{commit}") (as of your last git fetch); merge-base $MB; HEAD $(git rev-parse HEAD)"
  echo "changed = committed + staged + unstaged + untracked, against the merge base"

  if ! git diff --quiet HEAD -- || [ -n "$(git ls-files -o --exclude-standard)" ]; then
    DIRTY=1
  fi

  select_guards "$MB"
  if [ "${#SEL_ID[@]}" -eq 0 ]; then
    echo "no guards triggered"
    echo "pre-push-guards: ok (fail=0 unmeasured=0 not-run=0 ci-only=0)"
    return 0
  fi
  reminders
  if [ "$mode" = dry ]; then
    local id idx
    for id in $ALL_IDS; do
      idx=$(sel_index "$id") || continue
      printf 'would select %s [%s] (triggered by %s)\n' "$id" "$(guard_kind "$id")" "$(trig_text "$idx")"
    done
    return 0
  fi
  run_selected "$slow"
  summary
}

# ---- self-test ---------------------------------------------------------------

# A throwaway repo stands in for the checkout, so the REAL changed_paths,
# test_content_matches, added_lines and select_guards run on known edits. The
# runner is stubbed (no real guard runs), but the real argv table is checked too.
# Every case asserts on the TEXT as well as the status: a status alone can be
# supplied by a different mechanism than the one the case is named for.
#
# shellcheck disable=SC2016  # conditions are strings handed to expect/eval on purpose
self_test() {
  local T FX n=0 bad=0 rc=0 id missing n2 r1 r2 script bad_table OUT="" GOT="" WANT=""
  T=$(mktemp -d "${TMPDIR:-/tmp}/ppg.XXXXXX") || { echo "UNMEASURED: mktemp failed" >&2; return 2; }
  FX=$T/repo
  SELFTEST_TMP=$T
  trap 'rm -rf "$SELFTEST_TMP"' EXIT
  # Isolate git from the machine, as scripts/ci-path-groups.py does: no identity,
  # hook or signing configuration is borrowed, so CI (no user.name) behaves as here.
  export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
  export GIT_AUTHOR_NAME="pre-push-guards self-test" GIT_AUTHOR_EMAIL="self-test@invalid"
  export GIT_COMMITTER_NAME="pre-push-guards self-test" GIT_COMMITTER_EMAIL="self-test@invalid"
  fgit() { git -c commit.gpgsign=false -c core.hooksPath=/dev/null -c init.defaultBranch=main "$@"; }

  mkdir -p "$FX/engine" "$FX/migrations/postgres" "$FX/docs" "$FX/plugins/x" "$FX/.github/workflows"
  fgit init -q "$FX" || { echo "UNMEASURED: git init failed" >&2; return 2; }
  (
    cd "$FX" || exit 1
    printf 'package engine\nfunc a(t T) { t.Skip("x") }\n' > engine/s_test.go
    printf 'package engine\nfunc b() {}\n' > engine/p_test.go
    printf 'select 1;\n' > migrations/postgres/x.sql
    printf 'select 2;\n' > migrations/postgres/y.sql
    printf 'name: ci\n' > .github/workflows/ci.yml
    printf 'x\n' > ABI.md
    printf 'go 1.25\n' > go.work
    printf 'package engine\n' > engine/imports.go
    printf 'a\n' > "docs/a b.txt"
    fgit add -A && fgit commit -q -m base
  ) || { echo "UNMEASURED: could not build the fixture" >&2; return 2; }

  expect() { # NAME CONDITION: CONDITION is a shell snippet over $rc and $OUT
    n=$(( n + 1 ))
    if eval "$2"; then
      echo "ok   $1"
    else
      echo "FAIL $1"
      echo "       rc=$rc condition: $2"
      [ -z "$GOT$WANT" ] || echo "       got [$GOT] want [$WANT]"
      printf '%s\n' "$OUT" | tail -6 | sed 's/^/       | /'
      bad=$(( bad + 1 ))
    fi
    GOT=""; WANT=""
  }
  has() { grep -Fq -- "$1" <<<"$OUT"; }
  last_matches() { tail -1 <<<"$OUT" | grep -Eq -- "$1"; }
  want_set() { tr ' ' '\n' <<<"$1" | grep . | sort | tr '\n' ' ' | sed 's/ $//'; }
  set_is() { # NAME "ids": the dry-run selection is exactly these ids
    GOT=$(printf '%s\n' "$OUT" | sed -n 's/^would select \([^ ]*\) .*/\1/p' | sort | tr '\n' ' ' | sed 's/ $//')
    WANT=$(want_set "$2")
    expect "$1" '[ "$GOT" = "$WANT" ]'
  }
  edit() { # SNIPPET: restore the fixture, then edit it
    (cd "$FX" && git reset -q --hard HEAD && git clean -qfd && mkdir -p plugins/x && eval "$1")
  }
  # runcase ARGS...: run_main in the fixture, runner stubbed. STUB_FAIL and
  # STUB_UNMEAS are space-separated id lists.
  runcase() {
    (
      cd "$FX" || exit 99
      [ "$(git rev-parse --show-toplevel)" = "$(pwd -P)" ] || { echo "fixture escape"; exit 99; }
      guard_run() {
        echo "STUB RAN $1"
        case " ${STUB_FAIL:-} " in *" $1 "*) return 1 ;; esac
        case " ${STUB_UNMEAS:-} " in *" $1 "*) return 2 ;; esac
        return 0
      }
      guard_precheck() { return 0; }
      run_main "$@"
    ) >"$T/out" 2>&1
    rc=$?
    OUT=$(cat "$T/out")
  }

  # 1 migrations; 16 a deleted path and a rename out of migrations/
  edit 'echo "select 3;" >> migrations/postgres/x.sql'; runcase --base HEAD --dry-run
  set_is "1 a migration edit selects exactly the migration set" "$MIGRATION_IDS"
  edit 'git rm -q migrations/postgres/y.sql'; runcase --base HEAD --dry-run
  set_is "16a a deleted migration still selects the migration set" "$MIGRATION_IDS"
  edit 'git mv migrations/postgres/x.sql docs/x.sql'; runcase --base HEAD --dry-run
  set_is "16b a migration renamed out of migrations/ still selects the set (--no-renames)" "$MIGRATION_IDS"
  # 2 workflows, 3 go.work
  edit 'echo "# c" >> .github/workflows/ci.yml'; runcase --base HEAD --dry-run
  set_is "2 a workflow edit selects the workflow set and not go-work-floor" "$WF_IDS"
  edit 'echo "# c" >> go.work'; runcase --base HEAD --dry-run
  set_is "3 go.work selects the workflow set plus go-work-floor" "$WF_IDS go-work-floor"
  # 4 ABI.md, 5 engine/imports.go (also a .go)
  edit 'echo "y" >> ABI.md'; runcase --base HEAD --dry-run
  set_is "4 ABI.md selects exactly the five host-export guards" "$HOSTABI_IDS"
  GOT=$(tr ' ' '\n' <<<"$HOSTABI_IDS" | grep -c .)
  expect "4b the host-export set has five members" '[ "$GOT" -eq 5 ]'
  edit 'echo "// c" >> engine/imports.go'; runcase --base HEAD --dry-run
  set_is "5 engine/imports.go selects the five plus the .go guards" "$HOSTABI_IDS $GO_IDS"
  # 6 dialect-gated tests
  edit 'printf "package engine\nvar _ = registeredBackends\n" > engine/n_test.go'; runcase --base HEAD --dry-run
  set_is "6 a new test over registeredBackends selects the skip guards and the .go guards" "$SKIP_IDS $GO_IDS"
  runcase --base HEAD
  expect "6c a dialect-gated change: exit 0, dead-exports under NOT RUN, DSN and ledger reminder printed" \
    '[ "$rc" -eq 0 ] && has "NOT RUN (opt-in" && has "dead-exports" && has "ONLY that" && has "skip-ledger.d"'
  edit 'echo "db := setup(t)" >> engine/s_test.go'; runcase --base HEAD --dry-run
  set_is "6d a test whose pattern PRE-EXISTS and gains an unrelated line selects the skip guards" "$SKIP_IDS $GO_IDS"
  edit 'sed -i.bak "/t.Skip/d" engine/s_test.go && rm engine/s_test.go.bak'; runcase --base HEAD --dry-run
  set_is "6e a REMOVED t.Skip still selects the skip guards (base content)" "$SKIP_IDS $GO_IDS"
  edit 'git rm -q engine/s_test.go'; runcase --base HEAD --dry-run
  set_is "6f a deleted dialect-gated test still selects the skip guards" "$SKIP_IDS $GO_IDS"
  # 7 negative control for 6
  edit 'echo "// c" >> engine/p_test.go'; runcase --base HEAD --dry-run
  set_is "7 a test with no dialect pattern selects the .go guards and NO skip guards" "$GO_IDS"
  # 8 trace guard; 17 untracked
  edit 'printf "package x\nvar _ = http.NewRequestWithContext(ctx)\n" > plugins/x/y.go && git add -N plugins/x/y.go'
  runcase --base HEAD --dry-run
  set_is "8a a non-test .go adding http.NewRequestWithContext selects the trace guard" "$GO_IDS trace-test"
  edit 'printf "package x\nvar _ = http.NewRequestWithContext(ctx)\n" > plugins/x/y_test.go && git add -N plugins/x/y_test.go'
  runcase --base HEAD --dry-run
  set_is "8b the same line in a _test.go does not" "$GO_IDS"
  edit 'printf "package x\nvar _ = http.NewRequest(m)\n" > plugins/x/new.go'; runcase --base HEAD --dry-run
  set_is "17a an UNTRACKED .go adding http.NewRequest selects the trace guard" "$GO_IDS trace-test"
  expect "17b ... and warns that guards reading git ls-files cannot see it" 'has "git add -N" && has "plugins/x/new.go"'
  edit 'echo "select 3;" > migrations/postgres/z.sql'; runcase --base HEAD
  expect "17c an untracked migration warns (in the run and again in the summary), exit 0" \
    '[ "$rc" -eq 0 ] && has "migrations/postgres/z.sql" && [ "$(grep -c "WARNING: 1 untracked" <<<"$OUT")" -eq 2 ]'
  edit 'echo "select 3;" > migrations/postgres/z.sql && git add -N migrations/postgres/z.sql'; runcase --base HEAD
  expect "17d the same file after git add -N does not warn" '[ "$rc" -eq 0 ] && ! has "WARNING"'
  edit 'git rm -q migrations/postgres/y.sql'; runcase --base HEAD
  expect "17e a git rm'd migration is a deletion, not an untracked file: no warning" \
    '[ "$rc" -eq 0 ] && has "migrations/postgres/y.sql" && ! has "WARNING" && ! has "git add -N"'
  edit 'git mv migrations/postgres/x.sql docs/x.sql'; runcase --base HEAD
  expect "17f a git mv'd migration warns about neither side (old: deleted, new: tracked)" \
    '[ "$rc" -eq 0 ] && has "migrations/postgres/x.sql" && ! has "WARNING"'
  edit 'rm migrations/postgres/y.sql'; runcase --base HEAD
  expect "17g a deleted-but-unstaged migration does not warn either" '[ "$rc" -eq 0 ] && ! has "WARNING"'
  # 9 an unknown path and a path with a space trigger nothing
  edit 'echo b >> "docs/a b.txt"; echo z > foo.unknown'; runcase --base HEAD
  expect "9 unknown and spaced paths trigger nothing: exit 0, 'no guards triggered', no guard ran" \
    '[ "$rc" -eq 0 ] && has "no guards triggered" && ! has "STUB RAN"'
  # 10-12 exit statuses
  edit 'echo "# c" >> go.work'
  STUB_FAIL="wf-guards" runcase --base HEAD
  expect "10 a failing guard exits 1 and the LAST line names it" '[ "$rc" -eq 1 ] && last_matches "FAILED wf-guards"'
  expect "10b a failure does not stop the guards after it" 'has "STUB RAN go-work-floor"'
  STUB_UNMEAS="wf-guards" runcase --base HEAD
  expect "11a a guard that itself exits 2 is UNMEASURED, exit 2, with the explanation" \
    '[ "$rc" -eq 2 ] && has "UNMEASURED: wf-guards" && has "not a finding about the tree"'
  STUB_FAIL="wf-guards" STUB_UNMEAS="go-work-floor" runcase --base HEAD
  expect "12 one failure and one UNMEASURED: exit 1 (1 wins), both named on the last line" \
    '[ "$rc" -eq 1 ] && last_matches "FAILED wf-guards.*UNMEASURED go-work-floor"'
  # 13 an unresolvable base
  runcase --base does-not-exist
  expect "13 an unresolvable base is UNMEASURED, exit 2, no guard run" '[ "$rc" -eq 2 ] && has "UNMEASURED" && ! has "STUB RAN"'
  # 14 opt-in
  edit 'echo "// c" >> engine/p_test.go'; runcase --base HEAD
  expect "14a a .go edit without --slow: exit 0, dead-exports NOT RUN, not-run=1, nothing UNMEASURED" \
    '[ "$rc" -eq 0 ] && has "NOT RUN (opt-in" && has "not-run=1" && ! has "STUB RAN dead-exports" && ! has "UNMEASURED"'
  runcase --base HEAD --slow
  expect "14b with --slow it runs, and not-run=0" '[ "$rc" -eq 0 ] && has "STUB RAN dead-exports" && has "not-run=0"'
  # CI-only
  edit 'echo "select 3;" >> migrations/postgres/x.sql'; runcase --base HEAD
  expect "5b CI-only guards are listed with their reason and never run" \
    '[ "$rc" -eq 0 ] && has "CI-only (not run here)" && has "ci-migration-rerun" && ! has "STUB RAN ci-"'
  # 15 bad flags
  runcase --bogus
  expect "15 an unknown flag exits 2 with usage" '[ "$rc" -eq 2 ] && has "usage:"'
  runcase --base
  expect "15b --base without a value exits 2" '[ "$rc" -eq 2 ]'
  # --list
  runcase --list
  missing=""
  for id in $ALL_IDS; do has "  $id [" || missing="$missing $id"; done
  GOT=$missing
  expect "L --list names every guard id with its kind, and runs nothing" \
    '[ "$rc" -eq 0 ] && [ -z "$GOT" ] && has "[opt-in --slow]" && has "[CI-only]"'

  # The REAL precheck, with a fake `go` and a fake wasmtime marker.
  mkdir -p "$T/wt"; : > "$T/wt/go.mod"
  precheck_case() { # GO-FUNCTION-BODY ID
    (
      WASMTIME_MARK=$T/wt/go.mod
      eval "go() { $1; }"
      guard_precheck "$2"; r=$?
      echo "REASON=$REASON"
      exit "$r"
    ) >"$T/out" 2>&1
    rc=$?
    OUT=$(cat "$T/out")
  }
  precheck_case 'printf "TestEveryOutboundCallJoinsTheTrace\nok x 0.1s\n"' trace-test
  expect "11b a -list that returns exactly the named tests is ready" '[ "$rc" -eq 0 ]'
  precheck_case 'printf "TestWorkflowClaimsAboutRequiredChecksAreTrue\nTestAConditionalJobStatesWhatItCannotSee\nTestAHungChaosSampleLeavesSomethingToRead\nok x 0.1s\n"' wf-test-cmd
  expect "11c a -list one test short is UNMEASURED (exit 2) and names the missing test" \
    '[ "$rc" -eq 2 ] && has "TestTheChaosSampleDiagnosisGuardNamesEachWayOfLosingIt"'
  precheck_case 'echo "# x [build failed]" >&2; return 1' trace-test
  expect "11d a -list that fails is a FAILURE (1) with the compiler output shown, not UNMEASURED" \
    '[ "$rc" -eq 1 ] && has "build failed"'
  precheck_case 'return 0' trace-test
  expect "11e a -list that returns nothing is UNMEASURED" '[ "$rc" -eq 2 ]'
  precheck_case 'printf "TestEveryOutboundCallJoinsTheTrace\nTestSomethingElse\n"' trace-test
  expect "11e2 a -list that returns an extra test is UNMEASURED" '[ "$rc" -eq 2 ] && has "TestSomethingElse"'
  (
    WASMTIME_MARK=$T/does-not-exist/go.mod
    guard_precheck trace-test; r=$?
    echo "REASON=$REASON"
    exit "$r"
  ) >"$T/out" 2>&1
  rc=$?; OUT=$(cat "$T/out")
  expect "11f a missing wasmtime archive is UNMEASURED and names the fix" '[ "$rc" -eq 2 ] && has "make wasmtime-archive"'
  (
    have_tool() { return 1; }
    guard_precheck migration-numbers; r=$?
    echo "REASON=$REASON"
    exit "$r"
  ) >"$T/out" 2>&1
  rc=$?; OUT=$(cat "$T/out")
  expect "11h a missing python3 is UNMEASURED" '[ "$rc" -eq 2 ] && has "python3 is not installed"'

  # -count=1: the check itself, then the REAL table
  argv_ok go test ./x -run T; r1=$?
  argv_ok go test ./x -count=1 -run T; r2=$?
  GOT="r1=$r1 r2=$r2"
  expect "C1 argv_ok refuses a go test without -count=1 and accepts one with it" '[ "$r1" -ne 0 ] && [ "$r2" -eq 0 ]'
  bad_table=""
  MB=deadbeef
  for id in $ALL_IDS; do
    guard_cmds "$id" || { bad_table="$bad_table $id(no-cmds)"; continue; }
    [ "$(guard_kind "$id")" = ci ] && continue
    argv_ok "${ARGV[@]}" || bad_table="$bad_table $id(count)"
    script=$(argv_script "${ARGV[@]}")
    [ -z "$script" ] || [ -x "$ROOT/$script" ] || bad_table="$bad_table $id($script)"
    if [ "${#PRE[@]}" -gt 0 ]; then
      script=$(argv_script "${PRE[@]}")
      [ -z "$script" ] || [ -x "$ROOT/$script" ] || bad_table="$bad_table $id($script)"
    fi
    if [ -n "$GOTEST_PKG" ]; then
      for n2 in $GOTEST_NAMES; do
        grep -rqE "^func $n2\\(" --include='*_test.go' "$ROOT/${GOTEST_PKG#./}" || bad_table="$bad_table $id($n2)"
      done
    fi
  done
  GOT=$bad_table
  expect "R every guard in the REAL table has -count=1, an executable script and existing tests" '[ -z "$GOT" ]'

  echo
  echo "$(( n - bad )) of $n cases passed"
  if [ "$bad" -ne 0 ]; then echo "pre-push-guards self-test: FAILED"; return 1; fi
  echo "pre-push-guards self-test: ok"
}

main() {
  if [ "${1:-}" = "--self-test" ]; then
    [ $# -eq 1 ] || { echo "--self-test takes no other argument" >&2; return 2; }
    self_test
    return $?
  fi
  [ -n "$ROOT" ] || { echo "UNMEASURED: not inside a git checkout" >&2; return 2; }
  cd "$ROOT" || return 2
  run_main "$@"
}

main "$@"
