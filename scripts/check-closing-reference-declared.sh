#!/usr/bin/env bash
# Gathers the PR body and closingIssuesReferences, then hands off to
# check-closing-reference-declared.py -- the actual text analysis lives
# there (see its own docstring).
#
# READ LIVE, via `gh pr view`, in this one process -- not through the
# workflow step's `env:`. cleat#2703 found exactly that wiring silently
# broken for the negated-reference check next door: GitHub Actions
# step-level `env:` does not carry across steps, so a value meant to arrive
# that way arrived empty instead, and an empty string passed straight
# through the UNMEASURED-on-None guard, so the check ran, found nothing,
# and reported clean. This has only one step, so the same cross-step gap
# cannot occur here either way -- but reading live rather than trusting a
# single step's own `env:` is the same discipline check-negated-closing-
# references.sh adopted after that incident, and there is no reason for a
# new script in the same file to reintroduce the weaker form.
#
# THE BODY TRAVELS THROUGH A FILE, not the environment. This used to `export PR_BODY=...`
# and `exec python3`. Linux caps one environment string at 131,072 bytes and GitHub allows
# a body of 65,536 characters, which is more than that when most are multibyte. Measured
# 2026-11-30 on Linux: a 150,017-byte body gave rc 126 "Argument list too long", none of
# this check's statuses (cleat#4658; siblings cleat#4459, cleat#4457). No `exec` now: the
# wrapper outlives Python to map its status and to remove the work dir.
set -euo pipefail

# --self-test (same shape as check-negated-closing-references.sh's own):
# asserts the wrapper's usage guard AND its pass-through of the Python
# script's status and text, using a stub `gh` on PATH rather than the
# network.
self_test() {
  local self_path stub_dir failures=0 rc out
  self_path="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
  stub_dir="$(mktemp -d)"
  # shellcheck disable=SC2064
  trap "rm -rf '$stub_dir'" EXIT

  check() { # <label> <want-rc> <want-text> <got-rc> <got-text>
    if [ -z "$3" ]; then
      echo "  FAIL $1: caller passed an EMPTY want-text, which matches any output at all" >&2
      failures=$((failures + 1))
      return
    fi
    if [ "$4" -ne "$2" ]; then
      echo "  FAIL $1: rc=$4 want=$2" >&2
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

  # 1. No PR_NUMBER at all. Exits before any gh call.
  rc=0; out=$(env -u PR_NUMBER -u REPO bash "$self_path" 2>&1) || rc=$?
  check "no PR_NUMBER" 2 "UNMEASURED:" "$rc" "$out"

  # 2. PR_NUMBER set, REPO unset -- the half a single-variable check misses.
  rc=0; out=$(env -u REPO PR_NUMBER=1 bash "$self_path" 2>&1) || rc=$?
  check "PR_NUMBER set, REPO unset" 2 "UNMEASURED:" "$rc" "$out"

  # 3. Both set: the inner script's status must pass through unchanged.
  mkdir -p "$stub_dir"
  cat > "$stub_dir/gh" <<'STUB_GH'
#!/usr/bin/env bash
json=""
while [ $# -gt 0 ]; do case "$1" in --json) json="$2"; shift 2 ;; *) shift ;; esac; done
case "$json" in author|body|closingIssuesReferences) ;; *) echo "stub gh: unhandled --json '$json'" >&2; exit 9 ;; esac
# 1 is real gh's failure status, the one that collides with this guard's "finding".
if [ "${STUB_FAIL-}" = "$json" ]; then echo "stub gh: failing" >&2; exit 1; fi
if [ "${STUB_EMPTY-}" = "$json" ]; then exit 0; fi
case "$json" in
  author)                  printf '%s\n' "${STUB_IS_BOT:-false}" ;;
  body)                    if [ -n "${STUB_BODY_FILE-}" ]; then cat "$STUB_BODY_FILE"; else printf '%s' "${STUB_BODY-}"; fi ;;
  closingIssuesReferences) printf '%s' "${STUB_CLOSING-}" ;;
esac
STUB_GH
  chmod +x "$stub_dir/gh"

  # 3a. Nothing declared -- the FINDING status, 1.
  rc=0; out=$(PATH="$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo \
      STUB_BODY='Refactors the retry loop.' STUB_CLOSING='[]' \
      bash "$self_path" 2>&1) || rc=$?
  check "both set, nothing declared" 1 "No linked issue" "$rc" "$out"

  # 3b. A real link -- clean, status 0.
  rc=0; out=$(PATH="$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo \
      STUB_BODY='Adds the audit.' STUB_CLOSING='[42]' \
      bash "$self_path" 2>&1) || rc=$?
  check "both set, a real link" 0 "links 1 issue" "$rc" "$out"

  # 3c. An explicit "closes nothing" statement -- clean, status 0.
  rc=0; out=$(PATH="$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo \
      STUB_BODY='Closes nothing. Pure refactor.' STUB_CLOSING='[]' \
      bash "$self_path" 2>&1) || rc=$?
  check "both set, explicitly closes nothing" 0 "explicitly says" "$rc" "$out"

  # 3d. cleat#3354: a BOT author (dependabot and friends) -- exempt, status 0,
  # even with nothing linked and nothing declared. This is the case that was
  # structurally unsatisfiable before this exemption: a bot never closes an
  # issue and the body is machine-generated, so neither of the two escapes
  # above is available to it.
  rc=0; out=$(PATH="$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo \
      STUB_IS_BOT='true' STUB_BODY='Bumps foo from 1.2.3 to 1.2.4.' STUB_CLOSING='[]' \
      bash "$self_path" 2>&1) || rc=$?
  check "bot author, nothing linked, nothing declared" 0 "author is a bot" "$rc" "$out"

  # 3e. The exemption must not swallow a REAL finding for a human author --
  # same body/closing shape as 3a, with the bot flag explicitly false. Proves
  # 3d is reading the flag rather than passing everything now.
  rc=0; out=$(PATH="$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo \
      STUB_IS_BOT='false' STUB_BODY='Refactors the retry loop.' STUB_CLOSING='[]' \
      bash "$self_path" 2>&1) || rc=$?
  check "human author, nothing linked, nothing declared, still a finding" 1 "No linked issue" "$rc" "$out"

  # run <env assignments...>: the wrapper under the stub; sets rc and out.
  run() {
    rc=0; out=$(env PATH="$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo "$@" bash "$self_path" 2>&1) || rc=$?
  }

  # 4, 5. A body over 131,072 BYTES, mostly multibyte (cleat#4658). It travels by path, never through
  # this script's own environment, or these arms would fail for the wrong reason. PLATFORM NOTE: only on
  # Linux, where the environment cap exists and CI runs, do these tell the file route from the
  # old export route; elsewhere they pass either way. The declaration is at the END, so a cut-short body fails 4.
  big="$stub_dir/big_body"
  python3 -c "import sys; sys.stdout.write('\u4e2d' * 50000 + '\nCloses nothing.\n')" > "$big"
  python3 -c "import sys; sys.stdout.write('\u4e2d' * 50000 + '\nRefactors the retry loop.\n')" > "$big.none"
  if [ "$(wc -c < "$big")" -le 131072 ]; then
    echo "  FAIL big fixture: $(wc -c < "$big") bytes does not exceed 131072" >&2
    failures=$((failures + 1))
  fi
  run STUB_BODY_FILE="$big" STUB_CLOSING='[]'
  check "big multibyte body, declares closes nothing" 0 "explicitly says" "$rc" "$out"
  run STUB_BODY_FILE="$big.none" STUB_CLOSING='[]'
  check "big multibyte body, declares nothing" 1 "No linked issue" "$rc" "$out"

  # 6-9. gh failing or printing nothing is the check failing (2), never a finding (1).
  run STUB_FAIL=author STUB_BODY=x STUB_CLOSING='[]'
  check "gh fails reading the author" 2 "UNMEASURED: could not read the PR's author" "$rc" "$out"
  run STUB_FAIL=body STUB_BODY=x STUB_CLOSING='[]'
  check "gh fails reading the body" 2 "UNMEASURED: could not read the PR's body" "$rc" "$out"
  run STUB_EMPTY=body STUB_BODY=x STUB_CLOSING='[]'
  check "gh prints nothing for the body" 2 "UNMEASURED: gh printed nothing for the PR's body" "$rc" "$out"
  run STUB_EMPTY=closingIssuesReferences STUB_BODY=x STUB_CLOSING='[]'
  check "gh prints nothing for the closing references" 2 "UNMEASURED: gh printed nothing" "$rc" "$out"

  # 10. Not JSON. 11. An empty body is a measurement (the stub's body printf adds the newline gh does).
  run STUB_BODY=x STUB_CLOSING='oops'
  check "closing references not JSON" 2 "not valid JSON" "$rc" "$out"
  printf '\n' > "$stub_dir/empty_body"
  run STUB_BODY_FILE="$stub_dir/empty_body" STUB_CLOSING='[]'
  check "an empty PR body is measured, not unmeasured" 1 "No linked issue" "$rc" "$out"

  # 12. python3 exiting with a status that is none of its own (126, as the old route did).
  mkdir -p "$stub_dir/shim"
  printf '#!/bin/sh\nexit 126\n' > "$stub_dir/shim/python3"
  chmod +x "$stub_dir/shim/python3"
  rc=0; out=$(env PATH="$stub_dir/shim:$stub_dir:$PATH" PR_NUMBER=1 REPO=owner/repo \
      STUB_BODY=x STUB_CLOSING='[]' bash "$self_path" 2>&1) || rc=$?
  check "python exits with a status that is none of its own" 2 "exited 126, which is none of its statuses" "$rc" "$out"

  # 13-16. The Python half's file inputs, driven directly.
  py="$(dirname "$self_path")/check-closing-reference-declared.py"
  rc=0; out=$(env -u PR_BODY PR_BODY_FILE="$stub_dir/missing" CLOSING_ISSUES='[]' python3 "$py" 2>&1) || rc=$?
  check "PR_BODY_FILE names a missing file" 2 "UNMEASURED: PR_BODY_FILE=" "$rc" "$out"
  printf '\377\376 not utf-8' > "$stub_dir/bad_utf8"
  rc=0; out=$(env PR_BODY_FILE="$stub_dir/bad_utf8" CLOSING_ISSUES='[]' python3 "$py" 2>&1) || rc=$?
  check "PR_BODY_FILE is not UTF-8" 2 "could not be read" "$rc" "$out"
  rc=0; out=$(env PR_BODY=x CLOSING_ISSUES_FILE="$stub_dir/missing" python3 "$py" 2>&1) || rc=$?
  check "CLOSING_ISSUES_FILE names a missing file" 2 "UNMEASURED: CLOSING_ISSUES_FILE=" "$rc" "$out"
  printf 'Refactors.\n' > "$stub_dir/file_body"
  rc=0; out=$(env PR_BODY='Closes nothing.' PR_BODY_FILE="$stub_dir/file_body" CLOSING_ISSUES='[]' python3 "$py" 2>&1) || rc=$?
  check "the file wins over the environment" 1 "No linked issue" "$rc" "$out"

  # 17. The wrapper removes its work dir on exit.
  mkdir -p "$stub_dir/scratch"
  run TMPDIR="$stub_dir/scratch" STUB_BODY='Closes nothing.' STUB_CLOSING='[]'
  if [ -n "$(ls -A "$stub_dir/scratch")" ]; then
    echo "  FAIL work dir left behind in TMPDIR" >&2; failures=$((failures + 1))
  else
    echo "  ok   work dir removed on exit"
  fi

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

# USAGE GUARD -- exits 2 (UNMEASURED), not the finding status 1, for the
# same reason check-negated-closing-references.sh's own guard does: a
# caller that forgot to set PR_NUMBER/REPO must not read as "this PR
# declares nothing", which is a claim about the PR rather than about how
# this script was invoked.
if [ -z "${PR_NUMBER-}" ] || [ -z "${REPO-}" ]; then
  echo "UNMEASURED: PR_NUMBER and REPO must both be set." >&2
  echo "            This wrapper reads the PR body and closing references live," >&2
  echo "            so it has nothing to measure without them." >&2
  exit 2
fi

# cleat#3354: a bot-authored PR (dependabot and friends) closes nothing and
# names no issue, so it can never satisfy either escape the check below
# offers -- a structural false positive, not an occasional one, and one that
# was blocking every dependency-bump PR plus (the same night) a human
# release-prep PR carried along by the same red. `gh pr view --json author`
# gives a direct `is_bot` boolean rather than a login string to pattern-match
# (`app/dependabot` here, `dependabot[bot]` elsewhere, a different name for
# every other bot) -- read live, same discipline as everything else this
# wrapper reads, and checked BEFORE the body/closing-issues reads below so a
# bot PR never pays for a question that does not apply to it.
script_dir="$(cd "$(dirname "$0")" && pwd)"
unmeasured() {
  echo "UNMEASURED: $1" >&2
  echo "            This is a failure of the check, not a finding about the PR." >&2
  exit 2
}

# A failed read is the check failing, not a finding: real gh exits 1, which is this
# guard's finding status.
author_is_bot=$(gh pr view "$PR_NUMBER" --repo "$REPO" --json author --jq '.author.is_bot') \
  || unmeasured "could not read the PR's author with gh (PR $PR_NUMBER in $REPO)."
if [ "$author_is_bot" = "true" ]; then
  echo "OK: author is a bot (dependabot and friends never close an issue by design;" \
    "the body is machine-generated, so there is nothing for a human to declare either way)."
  exit 0
fi

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/closing-ref-declared.XXXXXX")" || unmeasured "could not create a scratch directory for the PR's text."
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
  python3 "$script_dir/check-closing-reference-declared.py" || rc=$?
case "$rc" in
  0|1|2) exit "$rc" ;;
  *) unmeasured "check-closing-reference-declared.py exited $rc, which is none of its statuses (0 declared, 1 a finding, 2 unmeasured)." ;;
esac
