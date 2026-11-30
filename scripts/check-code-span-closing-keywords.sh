#!/usr/bin/env bash
# Gathers the PR body and closingIssuesReferences, then hands off to
# check-code-span-closing-keywords.py -- the text analysis lives there, since a
# guard that has to tell a code span from prose should not be a shell script.
#
# WHY THIS EXISTS (cleat#3028). A closing keyword inside a code span is INERT:
# GitHub does not read it, so `Closes #3018` written in backticks closes
# nothing, the PR merges green, and the issue stays open with no detector
# except a person asking why. Two of the last forty merged PR bodies carry one,
# and they are the two cases -- #3021 (nothing live, issue stayed open) and
# #3038 (a QUOTE, with a live closer elsewhere, closed correctly). The
# discriminator that separates them, and the reason this check can exist at all
# without revoking the sibling guards' code-span exemption, is
# `closingIssuesReferences`. See the .py's docstring for the full account.
#
# READING IT LIVE, not through the step's `env:`. That is the negated wrapper's
# lesson (cleat#2703): a step-level env that does not carry silently turned
# "unset" into "empty", and the check then ran, found nothing, and reported OK.
# Reading live removes the cross-step wiring entirely.
#
# THE BODY TRAVELS THROUGH A FILE (cleat#4459). It used to be exported as an
# environment variable. Linux caps one environment string at 131,072 bytes and
# GitHub allows a body of 65,536 characters, so a mostly-multibyte body could
# exceed the cap, and then not even `dirname` or `python3` could be started:
# "Argument list too long", exit 126, which is none of this guard's statuses.
# Measured 2026-11-30 in a Linux container on a 150,016-byte body of 50,000
# characters: exactly that, on both commands. The body and the closing
# references are now written to files and named by PR_BODY_FILE and
# CLOSING_ISSUES_FILE (the sibling's fix, cleat#4458), and anything the wrapper
# cannot read or run is 2, never 0 or 1.
#
# --self-test asserts on the TEXT as well as the status, and it carries #3038's
# shape as a fixture: a code span whose issue IS closed live elsewhere must
# PASS, because flagging it would revoke the exemption its siblings rely on.
set -euo pipefail

self_test() {
  local self_path stub_dir failures=0 rc out
  self_path="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
  stub_dir="$(mktemp -d)"
  # shellcheck disable=SC2064
  trap "rm -rf '$stub_dir'" EXIT

  check() { # <label> <want-rc> <want-text> <got-rc> <got-text>
    # An empty want-text makes the text assertion vacuous -- `grep -qF -- ""`
    # matches every input -- so it is refused at the call (cleat#3024).
    if [ -z "$3" ]; then
      echo "  FAIL $1: caller passed an EMPTY want-text, which matches any output at all" >&2
      failures=$((failures + 1))
      return
    fi
    if [ "$4" -ne "$2" ]; then
      echo "  FAIL $1: rc=$4 want=$2" >&2
      # The output says WHY the status is wrong; "rc=2 want=1" alone cannot
      # tell a wrapper that could not start from a missing file.
      printf '%s\n' "$5" | sed 's/^/        /' >&2
      failures=$((failures + 1))
    elif ! printf '%s' "$5" | grep -qF -- "$3"; then
      echo "  FAIL $1: rc=$4 is right but the TEXT lacks '$3'" >&2
      printf '%s\n' "$5" | sed 's/^/        /' >&2
      failures=$((failures + 1))
    else
      echo "  ok   $1"
    fi
  }

  run() { # <stub body> <stub closing> ; sets rc and out
    rc=0
    out=$(PATH="$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo \
        STUB_BODY="$1" STUB_CLOSING="$2" STUB_COMMITS='' \
        bash "$self_path" 2>&1) || rc=$?
  }

  # 1. No PR_NUMBER -- exits before any gh call.
  rc=0; out=$(env -u PR_NUMBER -u REPO bash "$self_path" 2>&1) || rc=$?
  check "no PR_NUMBER" 2 "UNMEASURED:" "$rc" "$out"

  mkdir -p "$stub_dir"
  cat > "$stub_dir/gh" <<'STUB_GH'
#!/usr/bin/env bash
json=""
while [ $# -gt 0 ]; do case "$1" in --json) json="$2"; shift 2 ;; *) shift ;; esac; done
case "$json" in
  body|closingIssuesReferences) ;;
  commits) printf '%s' "${STUB_COMMITS-}"; exit 0 ;;
  *) echo "stub gh: unhandled --json '$json'" >&2; exit 9 ;;
esac
if [ "${STUB_FAIL-}" = "$json" ]; then echo "stub gh: failing" >&2; exit 7; fi
if [ "${STUB_EMPTY-}" = "$json" ]; then exit 0; fi
# Real gh ends every --jq result with a newline. A body above the environment's
# per-string cap cannot come through STUB_BODY, so it arrives by path.
case "$json" in
  body) if [ -n "${STUB_BODY_FILE-}" ]; then cat "$STUB_BODY_FILE"; else printf '%s\n' "${STUB_BODY-}"; fi ;;
  closingIssuesReferences) printf '%s\n' "${STUB_CLOSING-}" ;;
esac
STUB_GH
  chmod +x "$stub_dir/gh"

  # 2. #3021's shape: a code-spanned closer, and nothing live to close it. 1.
  # (The backticks below are the FIXTURE, not command substitution: the
  # single quotes keep them literal on purpose.)
  # shellcheck disable=SC2016
  run 'This is what a trapped closer looks like: `Closes #3018`.' '[]'
  check "a trapped closer, nothing live" 1 "CODE-SPAN CLOSING KEYWORD" "$rc" "$out"

  # 3. #3038's shape -- THE ACCEPTANCE FIXTURE. A quote, with a live closer
  #    elsewhere. It must pass, or this check revokes the exemption its sibling
  #    guards depend on.
  # (The backticks below are the FIXTURE, not command substitution: the
  # single quotes keep them literal on purpose.)
  # shellcheck disable=SC2016
  run 'It says `Closes #3003` as an example, and the real one is here: Closes #3003.' '[3003]'
  check "#3038: a quoted span, closed live elsewhere" 0 "No closing keyword is trapped in a code span." "$rc" "$out"

  # 4. A live closer and no code span at all -- the ordinary PR.
  run 'Closes #42.' '[42]'
  check "an ordinary live closer" 0 "No closing keyword is trapped in a code span." "$rc" "$out"

  # 5. The MALFORMED form in a code span is the sibling guards subject, not
  #    this one, and must never be flagged here.
  # (The backticks below are the FIXTURE, not command substitution: the
  # single quotes keep them literal on purpose.)
  # shellcheck disable=SC2016
  run 'A PR quoting the bad form: `Closes cleat#99`.' '[]'
  check "the malformed form in a span is not ours" 0 "No closing keyword is trapped in a code span." "$rc" "$out"

  # 6. THE KNOWN FALSE POSITIVE, pinned rather than left to be discovered -- and
  #    it is the check's OWN documentation that trips it. A body whose subject is
  #    this inertness carries a code-spanned closer and no live reference, so the
  #    discriminator fires on it correctly and the author is wronged anyway.
  #    WS-3's point, which the 40-PR sample could not have shown: a sample cannot
  #    contain a case nobody has written yet, and this class did not exist before
  #    this check did. It is asserted here so it is a known shape with a stated
  #    remedy, not a surprise on someone's merge.
  # (The backticks below are the FIXTURE, not command substitution: the
  # single quotes keep them literal on purpose.)
  # shellcheck disable=SC2016
  run 'A code-spanned `Closes #3018` is inert, so the issue stays open.' '[]'
  check "KNOWN FP: a body documenting the inertness fires" 1 "CODE-SPAN CLOSING KEYWORD" "$rc" "$out"

  # 7. And the remedy that message prescribes must actually pass -- advice that
  #    does not work is worse than none, since it sends the reader to a second
  #    red build.
  # (The backticks below are the FIXTURE, not command substitution: the
  # single quotes keep them literal on purpose.)
  # shellcheck disable=SC2016
  run 'A code-spanned `Closes #<n>` is inert, and so is `Closes cleat#N`.' '[]'
  check "the prescribed remedy passes" 0 "No closing keyword is trapped in a code span." "$rc" "$out"

  # 8-9. A body above the environment's per-string cap (131,072 bytes on
  #      Linux). 50,000 three-byte characters is 150,000 bytes, still under
  #      GitHub's 65,536-character limit. The closer is at the END, so a
  #      truncated read reports 0 and fails case 8. PLATFORM NOTE: these two
  #      only discriminate the old environment route on Linux, where CI runs
  #      them; macOS has no per-string cap and passes either way.
  python3 -c "import sys; sys.stdout.write('\u4e2d' * 50000 + '\n')" > "$stub_dir/big_body"
  size=$(wc -c < "$stub_dir/big_body" | tr -d ' ')
  if [ "$size" -le 131072 ]; then
    echo "  FAIL big fixture: $size bytes does not exceed 131072, so it cannot reproduce the limit" >&2
    failures=$((failures + 1))
  fi
  # shellcheck disable=SC2016
  { cat "$stub_dir/big_body"; printf '%s\n' '`Closes #3018`'; } > "$stub_dir/big_trapped"
  { cat "$stub_dir/big_body"; printf '%s\n' 'Nothing trapped here.'; } > "$stub_dir/big_clean"
  STUB_BODY_FILE="$stub_dir/big_trapped" run '' '[]'
  check "big multibyte body, trapped closer" 1 "CODE-SPAN CLOSING KEYWORD" "$rc" "$out"
  STUB_BODY_FILE="$stub_dir/big_clean" run '' '[]'
  check "big multibyte body, clean" 0 "No closing keyword is trapped in a code span." "$rc" "$out"

  # 10-12. gh fails, or prints nothing. Real gh prints at least a newline, so
  #        zero bytes is "gh printed nothing", not "the PR said nothing".
  STUB_FAIL=body run 'x' '[]'
  check "gh fails reading the body" 2 "UNMEASURED: could not read the PR's body" "$rc" "$out"
  STUB_EMPTY=body run 'x' '[]'
  check "gh prints nothing for the body" 2 "UNMEASURED: gh printed nothing for the PR's body" "$rc" "$out"
  # shellcheck disable=SC2016
  STUB_EMPTY=closingIssuesReferences run 'A trapped `Closes #3018` here.' '[]'
  check "gh prints nothing for the closing references" 2 "UNMEASURED: gh printed nothing" "$rc" "$out"

  # 13. A closing read that is not a JSON list is not "nothing closed live".
  # shellcheck disable=SC2016
  run 'A trapped `Closes #3018` here.' 'oops'
  check "closing references not a JSON list" 2 "is not a JSON list" "$rc" "$out"

  # 14. An empty PR body is a measurement: nothing is trapped in it.
  run '' '[]'
  check "an empty PR body is measured, not unmeasured" 0 "No closing keyword is trapped" "$rc" "$out"

  # 15. The .py exiting with a status that is none of 0/1/2 (the old failure
  #     was 126) is 2, whatever platform this runs on.
  mkdir -p "$stub_dir/shim"
  printf '#!/bin/sh\nexit 126\n' > "$stub_dir/shim/python3"
  chmod +x "$stub_dir/shim/python3"
  rc=0
  out=$(PATH="$stub_dir/shim:$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo STUB_BODY=x STUB_CLOSING='[]' \
      bash "$self_path" 2>&1) || rc=$?
  check "python exits with a status that is none of its own" 2 "exited 126, which is none of its statuses" "$rc" "$out"

  # 16-18. The .py driven directly.
  py="$(cd "$(dirname "$0")" && pwd)/check-code-span-closing-keywords.py"
  rc=0
  out=$(PR_BODY_FILE="$stub_dir/missing" CLOSING_ISSUES='[]' python3 "$py" 2>&1) || rc=$?
  check "PR_BODY_FILE names a missing file" 2 "UNMEASURED: PR_BODY_FILE=" "$rc" "$out"
  printf '\377\376 not utf-8' > "$stub_dir/notutf8"
  rc=0
  out=$(PR_BODY_FILE="$stub_dir/notutf8" CLOSING_ISSUES='[]' python3 "$py" 2>&1) || rc=$?
  check "PR_BODY_FILE is not UTF-8" 2 "could not be read" "$rc" "$out"
  # shellcheck disable=SC2016
  printf '%s\n' '`Closes #3018`' > "$stub_dir/span"
  rc=0
  out=$(PR_BODY=x PR_BODY_FILE="$stub_dir/span" CLOSING_ISSUES='[]' python3 "$py" 2>&1) || rc=$?
  check "the file wins over the environment" 1 "CODE-SPAN CLOSING KEYWORD" "$rc" "$out"

  if [ "$failures" -ne 0 ]; then
    echo "self-test: $failures case(s) failed" >&2
    return 1
  fi
  echo "self-test: ok"
  return 0
}

if [ "${1-}" = "--self-test" ]; then
  self_test
  exit $?
fi

# USAGE GUARD -- exit 2, the "could not establish" status, never 1. See the
# negated wrapper's header for why the `: "${X:?}"` form cannot express this.
if [ -z "${PR_NUMBER-}" ] || [ -z "${REPO-}" ]; then
  echo "UNMEASURED: PR_NUMBER and REPO must both be set." >&2
  echo "            This check reads the PR body and closing references live, so it" >&2
  echo "            has nothing to measure without them. (This is the check's own" >&2
  echo "            precondition failing; it says nothing about the PR.)" >&2
  exit 2
fi

script_dir="$(cd "$(dirname "$0")" && pwd)"
unmeasured() {
  echo "UNMEASURED: $1" >&2
  echo "            This is a failure of the check, not a finding about the PR." >&2
  exit 2
}
work_dir="$(mktemp -d)" || unmeasured "could not create a scratch directory for the PR's text."
# shellcheck disable=SC2329  # invoked by the trap below
cleanup() { [ -n "${work_dir-}" ] && [ -d "$work_dir" ] && rm -rf -- "$work_dir"; return 0; }
trap cleanup EXIT

# fetch <outfile> <what> <--json field> <--jq program>
fetch() {
  gh pr view "$PR_NUMBER" --repo "$REPO" --json "$3" --jq "$4" > "$1" \
    || unmeasured "could not read the PR's $2 with gh (PR $PR_NUMBER in $REPO)."
  # gh ends every --jq result with a newline, an empty body included, so ZERO
  # bytes means gh printed nothing, not that the PR said nothing.
  [ -s "$1" ] || unmeasured "gh printed nothing for the PR's $2 (PR $PR_NUMBER in $REPO)."
}
fetch "$work_dir/pr_body" "body" body '.body // ""'
fetch "$work_dir/closing_issues" "closing references" closingIssuesReferences '[.closingIssuesReferences[].number]'

rc=0
PR_BODY_FILE="$work_dir/pr_body" CLOSING_ISSUES_FILE="$work_dir/closing_issues" \
  python3 "$script_dir/check-code-span-closing-keywords.py" || rc=$?
case "$rc" in
  0|1|2) exit "$rc" ;;
  *) unmeasured "check-code-span-closing-keywords.py exited $rc, which is none of its statuses (0 clean, 1 a finding, 2 unmeasured)." ;;
esac
