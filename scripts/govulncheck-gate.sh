#!/usr/bin/env bash
#
# Decide whether one module's govulncheck result fails the Vulnerability Check.
#
#   govulncheck-gate.sh <module-dir>       run govulncheck in the module, decide
#   govulncheck-gate.sh --classify RC FILE decide from a captured run (used by
#                                          --self-test; no tool is run)
#   govulncheck-gate.sh --self-test
#
# Exit status, three ways on purpose:
#   0  passed -- nothing reachable was found
#   1  a finding -- a reachable vulnerability
#   2  could not establish what govulncheck reported (the check failed, not
#      necessarily the tree)
# CI treats 1 and 2 alike; the difference is where to send the reader.
#
# THERE IS NO WAIVER HERE ANY MORE. Until cleat#3701 closed, ONE advisory,
# GO-2026-6859 (net/http, fixed in go1.27.4), was waived through 2026-12-11
# (owner decision D69), because go1.27.4's cgo refused wasmtime-go's bundled
# libwasmtime.a and cleat could not be built with the Go that fixes it. A
# checkout now links the official wasmtime library with the LLVM sections
# stripped (scripts/wasmtime-archive.sh), and the repository builds with
# go1.27.4, where govulncheck v1.9.0 reports no reachable vulnerability in any
# of the eight modules (measured 2026-11-29). What this script was written to
# carry, a bounded acceptance of one named advisory, is deleted rather than left
# dormant: a waiver for an id that no longer appears excuses the next
# reachable finding that happens to carry it. Adding one again is a new owner
# decision with a new id and a new date, not an edit to a constant.
#
# THE TOOL IS PINNED in the Vulnerability Check step of .github/workflows/ci.yml
# (GOVULNCHECK_VERSION, cleat#3706), because this script parses its text output:
# a format change in a new release must not turn the required check red on every
# PR at once. The step prints a warning annotation when a newer version exists.
# Bumping it is deliberate: read the release notes, run --self-test, and run a
# real scan under the new version and compare the ids it lists.

set -uo pipefail

# classify RC FILE TODAY -- the decision, with no I/O beyond reading FILE.
#
# Reads the text output rather than the JSON stream, because text mode's own
# exit status is the authority on "reachable" (module- and package-level
# findings appear in JSON and do not fail a run). The text is then checked
# against itself: the ids listed must equal the count govulncheck states, so a
# format change that hides a finding yields 2 rather than a pass.
classify() {
  local rc="$1" file="$2" ids n_ids stated
  case "$rc" in
    0) echo "govulncheck: no reachable vulnerabilities"; return 0 ;;
    3) ;;
    *) echo "::error title=govulncheck::UNMEASURED: govulncheck exited $rc (want 0 or 3); this is a failure of the check, not a finding about the tree" >&2; return 2 ;;
  esac
  ids="$(sed -n 's/^Vulnerability #[0-9]\{1,\}: \(GO-[0-9]\{4\}-[0-9]\{1,\}\).*$/\1/p' "$file")"
  n_ids="$(printf '%s\n' "$ids" | grep -c .)"
  stated="$(sed -n 's/^Your code is affected by \([0-9]\{1,\}\) vulnerabilit.*$/\1/p' "$file" | head -1)"
  if [ "$n_ids" -eq 0 ] || [ -z "$stated" ] || [ "$n_ids" != "$stated" ]; then
    echo "::error title=govulncheck::UNMEASURED: exit 3 but listed $n_ids vulnerability ids against a stated count of '${stated:-none}'; this is a failure of the check, not a finding about the tree" >&2
    return 2
  fi
  echo "::error title=govulncheck::reachable vulnerabilities: $(printf '%s\n' "$ids" | paste -sd' ' -)" >&2
  return 1
}

run_module() {
  local dir="$1" out rc
  out="$(mktemp)"
  ( cd "$dir" && "${GOVULNCHECK:-govulncheck}" ./... ) >"$out" 2>&1
  rc=$?
  cat "$out"
  classify "$rc" "$out"
  rc=$?
  rm -f "$out"
  return $rc
}

self_test() {
  local d fails=0
  d="$(mktemp -d)"
  trap 'rm -rf "$d"' RETURN

  block() { # block ID -- one reachable-finding block in govulncheck's text form
    printf 'Vulnerability #%s: %s\n    some title\n  More info: https://pkg.go.dev/vuln/%s\n  Standard library\n    Found in: net/http@go1.27.3\n    Fixed in: net/http@go1.27.4\n' "$1" "$2" "$2"
  }
  summary() { printf 'Your code is affected by %s vulnerabilit%s from the Go standard library.\nexit status 3\n' "$1" "$([ "$1" = 1 ] && echo y || echo ies)"; }

  { echo '=== Symbol Results ==='; echo; block 1 GO-2026-6859; summary 1; } >"$d/formerly-waived"
  { echo '=== Symbol Results ==='; echo; block 1 GO-2026-6859; block 2 GO-2026-5856; summary 2; } >"$d/two"
  { echo '=== Symbol Results ==='; echo; block 1 GO-2026-5856; summary 1; } >"$d/other"
  { echo '=== Symbol Results ==='; echo; block 1 GO-2026-6859; summary 2; } >"$d/miscount"
  { echo 'something unrecognised'; summary 1; } >"$d/noids"
  echo 'No vulnerabilities found.' >"$d/clean"

  # expect NAME WANT-STATUS WANT-TEXT RC FILE -- asserts the status AND a
  # fragment of the message, so a case that exits right for the wrong reason
  # (an unrelated check supplying the status) is reported rather than passed.
  expect() {
    local name="$1" want="$2" text="$3" rc_in="$4" file="$5" got err
    err="$(classify "$rc_in" "$file" 2>&1)"
    got=$?
    if [ "$got" = "$want" ] && grep -qF -- "$text" <<<"$err"; then
      printf '  ok    %-44s rc=%s\n' "$name" "$got"
    else
      printf '  FAIL  %-44s rc=%s want=%s text-%s: %s\n' "$name" "$got" "$want" \
        "$(grep -qF -- "$text" <<<"$err" && echo found || echo MISSING)" "$err"
      fails=$((fails + 1))
    fi
  }

  expect "clean run"                               0 "no reachable"                  0 "$d/clean"
  # The case this PR exists for: the advisory that used to be waived is a finding like any other.
  expect "the formerly waived id is a finding"     1 "reachable vulnerabilities: GO-2026-6859" 3 "$d/formerly-waived"
  expect "two advisories are both named"           1 "reachable vulnerabilities: GO-2026-6859 GO-2026-5856" 3 "$d/two"
  expect "a different advisory"                    1 "reachable vulnerabilities: GO-2026-5856" 3 "$d/other"
  expect "count disagrees with the ids listed"     2 "UNMEASURED"                    3 "$d/miscount"
  expect "exit 3 with no ids parsed"               2 "UNMEASURED"                    3 "$d/noids"
  expect "govulncheck failed outright (rc 1)"      2 "UNMEASURED"                    1 "$d/formerly-waived"

  if [ "$fails" -ne 0 ]; then echo "govulncheck-gate self-test: $fails failed" >&2; return 1; fi
  echo "govulncheck-gate self-test: all passed"
}

case "${1:-}" in
  --self-test) self_test; exit $? ;;
  --classify)
    [ $# -eq 3 ] || { echo "usage: $0 --classify RC FILE" >&2; exit 2; }
    classify "$2" "$3"; exit $? ;;
  ""|-*) echo "usage: $0 <module-dir> | --classify RC FILE | --self-test" >&2; exit 2 ;;
  *) run_module "$1"; exit $? ;;
esac
