#!/usr/bin/env bash
#
# Run the `cleat build` command each example's README documents, and require it
# to succeed. cleat#1814.
#
# WHY THIS EXISTS
#
# Measured 2026-09-17: 18 example directories, 10 whose README documents a
# `cleat build …`, and ZERO built by any workflow. Every `cleat build` string in
# .github/workflows/ is inside a comment. So the commands we tell users to run
# were the commands nothing ran.
#
# That was load-bearing, twice in one day. Two independent implementations of the
# Python determinism gate both refused `examples/python-langchain`'s documented
# command, producing 24 false positives from a test harness (cleat#1813). One was
# caught by running the command by hand; the other (cleat#1809) reached 51
# passing checks with one failure, and that failure was an unrelated lint. Remove
# that lint and it merges.
#
# A green CI run was evidence that the unit tests pass. It was not evidence that
# the product does what the documentation says.
#
# DERIVED, NOT LISTED
#
# The set comes from the READMEs, not from a list in this file. A hand-maintained
# list is the thing that goes stale silently -- ci.yml:810 already carries that
# lesson about a shellcheck file list that had been missing four scripts for
# months. Add an example with a documented build and it is covered; nobody has to
# remember this script.
#
# EXCLUSIONS ARE NAMED, WITH AN ISSUE
#
# An example whose documented command is known broken is listed in
# KNOWN_BROKEN with the issue that tracks it. That keeps this job green and
# honest at once: the exclusion is visible, it names why, and when the issue is
# fixed the entry is deleted and the example is covered. A job that silently
# skipped what it could not build would report the same green as one that built
# everything.
set -uo pipefail

cd "$(git rev-parse --show-toplevel)" || exit 2

# Examples this job does not run, as "dir<TAB>reason" lines.
#
# Emptied by cleat#1854: the Python toolchain was installed in the job, and the last two entries -- both Python examples, excluded only because
# nothing here could build them -- were deleted. Two entries were added after that, both BUILT ELSEWHERE, and they are the only
# ones today.
#
# TWO KINDS OF REASON, and they are not interchangeable. An entry may be here
# because the documented command is BROKEN (an issue against the product), or
# because THIS JOB cannot run it (an issue against the job). "known broken"
# over an example that builds perfectly well by hand is a claim about the
# product that nothing would ever recheck -- say which kind an entry is.
#
# NOT an associative array: macOS ships bash 3.2, which has none, and a script
# the author cannot run locally is how this job would come to be trusted without
# being exercised -- which is the failure this whole file exists to prevent.
#
# A BUILT ELSEWHERE ENTRY IS A CLAIM ABOUT ANOTHER PLACE, AND THIS JOB CHECKS THE PLACE, NOT THE BUILD. (cleat#4012.) Both entries say the documented
# command is run by a test in another job, which has a toolchain this job is deliberately not given (it runs on many PRs). Until cleat#4012
# those entries were only printed: delete the other job, rename its test, comment out its step, or point its test at another target, and this
# script went on reporting the same skip. So an entry whose reason contains "BUILT ELSEWHERE" must have rows in the wiring table below, every row
# is checked on every run, and a row that no longer holds is a TRIPWIRE: it names the entry and exits 1. An entry that says BUILT ELSEWHERE and
# has no rows is a tripwire too, because a claim nothing checks is the thing this exists to prevent.
#
# WHAT THIS CAN AND CANNOT SAY. It checks that the named files exist and carry the named lines uncommented. It does NOT check that the other
# job ran, passed, was not skipped, or is required (tiers.yaml DECLARES the TypeScript jobs required, with the owner's
# branch-protection change outstanding; nothing here reads whether GitHub enforces it). Every checked skip therefore says "the build was not"
# run, and the summary counts them as "wiring checked", never as built. An entry with no BUILT ELSEWHERE claim and no rows (a known-broken
# example, say) is printed as NOTHING CHECKED and counted that way.
#
# Delete an entry, and its wire rows, if this job ever gains the toolchain: STALE WIRING fails a row set with no entry.
KNOWN_BROKEN="examples/ts-workflow\tBUILT ELSEWHERE, NOT RUN HERE: typescript-tier2.yml runs examples/ts-workflow/workflow.test.ts, which runs this command, on every pull request whose diff the path classifier calls relevant to the `typescript` group (every code change; scripts/ci-path-groups.py, step 0 of each of the three jobs). Those three jobs are DECLARED required contexts in tiers.yaml's required_contexts, with the owner's branch-protection change still outstanding, so whether a failure there blocks a merge depends on that setting rather than on this line. THIS JOB has no Node, Javy or wasm32-wasip1 toolchain and is deliberately not given one (it runs on many PRs). The wiring is checked below; the build is not.\nexamples/rust-workflow\tBUILT ELSEWHERE, NOT RUN HERE: TestRustExampleEntryPointResolutionLive (cmd/cleat/rust_entry_point_resolution_live_test.go) builds this example in the test-go cleat leg of ci.yml, which installs the wasm32-unknown-unknown target. THIS JOB installs only Go, Python and Java, so cleat build --target rust fails here with the missing-target error. Delete this entry if this job ever gains that target (cleat#4527). The wiring is checked below; the build is not."

known_broken_reason() {
  printf '%b\n' "$KNOWN_BROKEN" | while IFS="$(printf '\t')" read -r d reason; do
    [ "$d" = "$1" ] && printf '%s' "$reason"
  done
}

# THE WIRING TABLE: one row per thing a BUILT ELSEWHERE entry relies on. dir<TAB>kind<TAB>file<TAB>text.
#
# Read back with IFS=<tab>, and tab is IFS WHITESPACE, so an empty field anywhere but the last would collapse and shift the columns. Only `text`
# may be empty, and only as the last field. Each `wire` call is one physical line starting `wire examples/<dir> ` at column 0, which is what the
# self-test edits by. No backslash in any text: nothing here goes through printf %b, and a fixed-string match is what a row means.
#
# Kinds (all matching is FIXED-STRING, never a regex; `text` may contain @TARGET@, replaced by the --target in the example's README command):
#   file          <file> is tracked by git and exists                                             (text unused)
#   line          some UNCOMMENTED line of <file> contains text
#   cmdline       as `line`, and the same line also contains `node --test `
#   decl          some line of <file> STARTS with text, at column 0 (so `test.skip(` is not `test(`)
#   under=<key>   inside the first `<key>:` block of <file>, some uncommented line contains text
#   absent        NO line of <file>, after leading whitespace and an optional `- `, starts with text. Comments are NOT skipped: `//go:build` is one
# An unrecognised kind FAILS (a typo in a row must not switch its check off).
# A comment is a line whose first non-blank characters are `//` (.ts, .go) or `#` (anything else).
WIRING=""
wire() { WIRING+="$(printf '%s\t%s\t%s\t%s' "$1" "$2" "$3" "$4")"$'\n'; }

wire examples/ts-workflow   file               .github/workflows/typescript-tier2.yml ''
# The relevance of this example to the TypeScript suite lives in the CLASSIFIER's table now, not in a workflow-level
# pull_request path (cleat#4181): typescript-tier2.yml reports on every pull request, and scripts/ci-path-groups.py maps
# examples/ts-workflow/** to its `typescript` group. A `line` row, so a rule deleted from the table is a TRIPWIRE.
wire examples/ts-workflow   line               scripts/ci-path-groups.py 'examples/ts-workflow/**'
wire examples/ts-workflow   cmdline            .github/workflows/typescript-tier2.yml 'examples/ts-workflow/workflow.test.ts'
wire examples/ts-workflow   absent             .github/workflows/typescript-tier2.yml 'if: false'
# shellcheck disable=SC2016  # a fixed string: the `${{` is GitHub's expression syntax, not a shell expansion
wire examples/ts-workflow   absent             .github/workflows/typescript-tier2.yml 'if: ${{ false }}'
wire examples/ts-workflow   file               examples/ts-workflow/workflow.test.ts ''
wire examples/ts-workflow   decl               examples/ts-workflow/workflow.test.ts 'test('
wire examples/ts-workflow   line               examples/ts-workflow/workflow.test.ts '"--target", "@TARGET@"'
wire examples/ts-workflow   line               examples/ts-workflow/workflow.test.ts 'examples/ts-workflow/'
wire examples/rust-workflow file               cmd/cleat/rust_entry_point_resolution_live_test.go ''
wire examples/rust-workflow absent             cmd/cleat/rust_entry_point_resolution_live_test.go '//go:build'
wire examples/rust-workflow absent             cmd/cleat/rust_entry_point_resolution_live_test.go '// +build'
wire examples/rust-workflow decl               cmd/cleat/rust_entry_point_resolution_live_test.go 'func TestRustExampleEntryPointResolutionLive('
wire examples/rust-workflow line               cmd/cleat/rust_entry_point_resolution_live_test.go '"--target", "@TARGET@"'
wire examples/rust-workflow line               cmd/cleat/rust_entry_point_resolution_live_test.go '"rust-workflow"'
wire examples/rust-workflow line               .github/workflows/ci.yml 'targets: wasm32-unknown-unknown'

# wire_awk <program> <kind-arg> <file> <text> [also]: runs one fixed-string scan, prints what the program prints. The text goes through ENVIRON
# and not `awk -v`, which would process backslash escapes in it.
wire_awk() {
  W_TEXT="$4" W_ALSO="${5:-}" W_KEY="$2" W_CMT="$(wire_comment "$3")" awk "$1" "$3"
}
wire_comment() {
  case "$1" in
    *.ts|*.go) printf '%s' '//' ;;
    *) printf '%s' '#' ;;
  esac
}

# shellcheck disable=SC2016  # awk programs: `$0` is awk's, and the single quotes are what keep the shell from expanding it
AWK_LINE='
BEGIN { t = ENVIRON["W_TEXT"]; c = ENVIRON["W_CMT"]; x = ENVIRON["W_ALSO"] }
{ s = $0; sub(/^[ \t]+/, "", s); if (index(s, c) == 1) next
  if (index($0, t) > 0 && (x == "" || index($0, x) > 0)) { print NR; exit } }'
# shellcheck disable=SC2016  # as above
AWK_DECL='BEGIN { t = ENVIRON["W_TEXT"] } index($0, t) == 1 { print NR; exit }'
# shellcheck disable=SC2016  # as above
AWK_ABSENT='
BEGIN { t = ENVIRON["W_TEXT"] }
{ s = $0; sub(/^[ \t]+/, "", s); if (index(s, "- ") == 1) s = substr(s, 3)
  if (index(s, t) == 1) { print NR; exit } }'
# The block of <key>: starts at the first uncommented line whose stripped form is exactly `<key>:` (a trailing comment is allowed) and ends at the
# next non-blank, uncommented line indented no deeper than it. Prints the line number of the first hit, NOKEY if there is no such key, else nothing.
# shellcheck disable=SC2016  # as above
AWK_UNDER='
BEGIN { t = ENVIRON["W_TEXT"]; k = ENVIRON["W_KEY"]; c = ENVIRON["W_CMT"]; inb = 0; seen = 0 }
{ s = $0; sub(/^[ \t]+/, "", s)
  if (s == "" || index(s, c) == 1) next
  ind = length($0) - length(s)
  if (!inb) {
    h = s; sub(/[ \t]+#.*$/, "", h); sub(/[ \t]+$/, "", h)
    if (h == k ":") { inb = 1; seen = 1; kind = ind }
    next
  }
  if (ind <= kind) exit
  if (index($0, t) > 0) { print NR; exit } }
END { if (!seen) print "NOKEY" }'

WV_STATE="" WV_LINES=""
wv_ok()  { WV_LINES+="      ok      $1"$'\n'; }
wv_bad() { WV_LINES+="      $1"$'\n'; WV_BAD=1; }

# wiring_verdict <dir> <target> <reason>: sets WV_STATE to wired | unwired | tripwire and WV_LINES to one line per row. Globals, not a
# subshell, so the caller reads both. EVERY row is evaluated (no early stop), so the output names everything that moved.
wiring_verdict() {
  local dir=$1 target=$2 reason=$3 rd rk rf rt text n any=0
  WV_STATE="" WV_LINES="" WV_BAD=0
  while IFS=$'\t' read -r rd rk rf rt; do
    [[ -n $rd && $rd == "$dir" ]] || continue
    any=1
    text=$rt
    if [[ $text == *@TARGET@* ]]; then
      if [[ -z $target ]]; then
        wv_bad "MISSING the README command names no --target, so $rf cannot be matched to it"
        continue
      fi
      text=${text//@TARGET@/$target}
    fi
    # Presence is checked per row, so a missing file is the message for every row that names it (grep or awk erroring on a missing file is never it).
    if ! { git ls-files --error-unmatch -- "$rf" >/dev/null 2>&1 && [[ -f $rf ]]; }; then
      wv_bad "MISSING $rf does not exist (or is not tracked)"
      continue
    fi
    case "$rk" in
      file)
        wv_ok "$rf is tracked and present" ;;
      line)
        n="$(wire_awk "$AWK_LINE" "" "$rf" "$text")"
        if [[ -n $n ]]; then wv_ok "$rf:$n $text"; else wv_bad "MISSING no uncommented line in $rf contains $text"; fi ;;
      cmdline)
        n="$(wire_awk "$AWK_LINE" "" "$rf" "$text" "node --test ")"
        if [[ -n $n ]]; then wv_ok "$rf:$n $text"; else wv_bad "MISSING no uncommented 'node --test' line in $rf runs $text"; fi ;;
      decl)
        n="$(wire_awk "$AWK_DECL" "" "$rf" "$text")"
        if [[ -n $n ]]; then wv_ok "$rf:$n $text"; else wv_bad "MISSING $rf has no line starting $text"; fi ;;
      under=?*)
        n="$(wire_awk "$AWK_UNDER" "${rk#under=}" "$rf" "$text")"
        if [[ $n == NOKEY ]]; then wv_bad "MISSING $rf has no '${rk#under=}:' key"
        elif [[ -n $n ]]; then wv_ok "$rf:$n $text"
        else wv_bad "MISSING no uncommented line in the '${rk#under=}:' block of $rf contains $text"; fi ;;
      absent)
        n="$(wire_awk "$AWK_ABSENT" "" "$rf" "$text")"
        if [[ -n $n ]]; then wv_bad "PRESENT $rf:$n starts with $text, which turns off what this entry relies on"
        else wv_ok "$rf has no line starting $text"; fi ;;
      *)
        wv_bad "MISSING unrecognised wire kind '$rk' for $rf (a typo in a row must not switch its check off)" ;;
    esac
  done <<<"$WIRING"
  if (( any == 0 )); then
    if [[ $reason == *"BUILT ELSEWHERE"* ]]; then
      WV_STATE=tripwire
      WV_LINES="      MISSING the entry says BUILT ELSEWHERE but names no wiring to check; add wire rows for it or drop the claim"$'\n'
    else
      WV_STATE=unwired
    fi
  elif (( WV_BAD == 1 )); then
    WV_STATE=tripwire
  else
    WV_STATE=wired
  fi
}

CLEAT_BIN="${CLEAT_BIN:-$(pwd)/.bin/cleat}"
if [[ ! -x "$CLEAT_BIN" ]]; then
  echo "UNMEASURED: no cleat binary at $CLEAT_BIN. Build it first:" >&2
  echo "  go build -o .bin/cleat ./cmd/cleat" >&2
  exit 2
fi

# How much of a failed build's log is printed. A real Gradle failure of the
# shape cleat#3592 hit is ~30 lines; this is generous enough for a build with a
# long compiler diagnostic and small enough not to bury the other examples.
FAIL_LOG_LINES="${BDE_FAIL_LOG_LINES:-400}"

# A TRANSIENT DEPENDENCY FETCH IS RETRIED, AND NOTHING ELSE IS. cleat#4254.
#
# examples/java-workflow's Gradle build fetches the TeaVM plugin's own dependencies (teavm-core, teavm-tooling) through the Gradle Plugin
# Portal, which reaches Maven Central. Measured 2026-11-20: four completed failures of this job in one day, all of them that example and those
# two artifacts; one log says `Received status code 429 from server: Too Many Requests` from repo.maven.apache.org, three say `Could not find
# org.teavm:teavm-core:0.10.2` at plugins.gradle.org with no status shown. Nothing in the repository changed between a green run and a red
# one. Gradle does not retry these, and a cache cannot help (this job is excluded from the develop push, so nothing seeds one).
#
# THE SIGNATURE IS NARROW ON PURPOSE. A compile error, a vet failure, a determinism-gate refusal or a missing toolchain must fail on the first
# attempt, exactly as before: retrying "any failure" would turn this job into one that cannot go red. The signature is a failed FETCH: an HTTP
# 429 or 5xx status from a repository, or `Could not find <group>:<name>:<version>`. That second form also matches a dependency that really does
# not exist (a typo in a version), which is retried and then fails after the cap -- the cost is the backoff, not a wrong answer.
#
# NO SILENT FLAKES. Every retry prints the lines that matched, so the cause of the first failure is in the log whether or not the build later
# passes, and an example that needed a retry is listed in the summary even when it is OK. A run that recovered is not the same as a run that
# never failed, and the job's output must not say they are.
#
# BDE_FETCH_RETRIES is the number of retries after the first attempt (0 disables them); BDE_RETRY_SLEEP is the base wait in seconds, DOUBLED
# per retry and then given jitter (below). Defaults: 3 retries, 30s -- waits of 30, 60 and 120s before jitter, 210s in all and at most 315s
# with it, per example, inside the job's 15 minute timeout.
#
# WHY THE WAIT WAS LENGTHENED, AND WHAT IS NOT KNOWN. cleat#4353, 2026-11-22, one head (a2b1dcab). The `edited` run 44995571470 failed on its
# attempt 1 (06:59Z) and again on its attempt 2 (08:07Z), 68 minutes apart, each time on all three of this script's own attempts and each time on
# `Received status code 429 from server: Too Many Requests` for teavm-core and teavm-tooling 0.10.2; its attempt 3 passed (08:27Z). A DIFFERENT run
# on the same head, the `synchronize` run 44995553068, PASSED at 07:17Z, between the two failures. So each episode ended without help. The record
# bounds each from both sides and no more: the 30s and 60s waits (90s in all) did not clear it, so it lasted AT LEAST about 1.5 minutes; and nothing
# fetched between the first one's last failed fetch (07:02Z) and a clean one (07:17Z), or between the second's (08:10Z) and 08:27Z, so it lasted AT
# MOST about 15 and about 17 minutes. Those are the times to the next observation, not durations. That is n = 2 episodes.
#
# WHAT THAT DOES NOT SAY. The waits below total 210s (315s at most, with jitter). Whether that is shorter or longer than either episode is UNKNOWN: both
# lie between 1.5 minutes and 15 or 17, and so does 210s. No claim is made that this change would have cleared either; it helps if a throttle ends
# inside the new waits and not if it outlasts them. The RETRY lines print every wait, so the next red run is more evidence. The defence against a
# long one is the Gradle cache in ci.yml, which a re-run of the same pull request restores after one successful run, and an explained re-run of
# this one job after a pause.
#
# JITTER, because two or more of these jobs start at once on a busy day (every PR, every merge-group entry) and a fixed 30/60/120 would send
# them back to Maven Central in step: the same shape as scripts/fetch-wasm-tools.sh's backoff_wait (cleat#4347).
FETCH_RETRIES="${BDE_FETCH_RETRIES:-3}"
RETRY_SLEEP="${BDE_RETRY_SLEEP:-30}"

# backoff_wait <delay>: sets WAIT_S to <delay> plus a random 0..delay/2 inclusive. A global and not `$(...)`: a command substitution is a
# subshell and would draw from a copy of $RANDOM's state, so successive calls could repeat. The modulus makes the jitter 0 for a delay of 0,
# which keeps BDE_RETRY_SLEEP=0 (the self-test) instantaneous.
backoff_wait() {
  WAIT_S=$(($1 + RANDOM % ($1 / 2 + 1)))
}
TRANSIENT_FETCH='Received status code (429|5[0-9][0-9])|Could not find [^[:space:]]+:[^[:space:]]+:[^[:space:]]+'

examined=0 built=0 failed=0 skipped=0 wired=0 unwired=0 tripwires=0
declare -a FAILURES=()
declare -a RETRIED=()
# Comma-joined lists for the closing block; EXAMINED_DIRS is space-delimited at both ends, for a membership test.
WIRED_DIRS="" UNWIRED_DIRS="" TRIPWIRE_DIRS="" EXAMINED_DIRS=" "

while IFS= read -r readme; do
  dir="$(dirname "$readme")"
  # The first documented `cleat build …` line, taken verbatim. A `$ ` prompt is
  # stripped; nothing else is rewritten, because rewriting the command would
  # test something other than what the README says.
  cmd="$(grep -m1 -oE '(^|\$ )cleat build[^`]*' "$readme" | sed 's/^\$ //' | sed 's/[[:space:]]*$//')"
  [[ -z "$cmd" ]] && continue
  examined=$((examined + 1))
  EXAMINED_DIRS+="$dir "

  reason="$(known_broken_reason "$dir")"
  if [[ -n "$reason" ]]; then
    # The README command's own --target, which a BUILT ELSEWHERE row may require the other place to build.
    target="$(sed -nE 's/.*--target[ =]([^ ]+).*/\1/p' <<<"$cmd")"
    wiring_verdict "$dir" "$target" "$reason"
    case "$WV_STATE" in
      wired)
        echo "SKIP  $dir  (BUILT ELSEWHERE, NOT RUN HERE: the other place's wiring was checked; the build was not)"
        wired=$((wired + 1)); skipped=$((skipped + 1)); WIRED_DIRS="${WIRED_DIRS:+$WIRED_DIRS, }$dir" ;;
      unwired)
        echo "SKIP  $dir  (NOTHING CHECKED by this job: a known-broken example, or an entry that names no other place)"
        unwired=$((unwired + 1)); skipped=$((skipped + 1)); UNWIRED_DIRS="${UNWIRED_DIRS:+$UNWIRED_DIRS, }$dir" ;;
      *)
        echo "TRIPWIRE $dir: the entry says it is BUILT ELSEWHERE, and the place it names no longer shows it"
        tripwires=$((tripwires + 1)); TRIPWIRE_DIRS="${TRIPWIRE_DIRS:+$TRIPWIRE_DIRS, }$dir" ;;
    esac
    echo "      $reason"
    printf '%s' "$WV_LINES"
    continue
  fi

  # Run it from the example's own directory when the command names no path, and
  # from the repository root when it does -- which is how each README presents
  # it. Both are user-facing forms and both must work.
  if [[ "$cmd" == *"./examples/"* ]]; then
    workdir="."
  else
    workdir="$dir"
  fi

  out="$(mktemp -d)"
  run="${cmd/cleat build/$CLEAT_BIN build}"
  run="${run/-o \/tmp\/out/-o $out}"
  attempt=1
  while :; do
    (cd "$workdir" && eval "$run") >/tmp/bde.log 2>&1 && ok=1 || ok=0
    if (( ok == 1 )); then break; fi
    if (( attempt <= FETCH_RETRIES )) && grep -qE "$TRANSIENT_FETCH" /tmp/bde.log; then
      backoff_wait $((RETRY_SLEEP * (1 << (attempt - 1))))
      wait_s=$WAIT_S
      echo "RETRY $dir (attempt $((attempt + 1)) of $((FETCH_RETRIES + 1)), after ${wait_s}s): the build failed fetching a dependency, which is retried. The failure:"
      grep -E "$TRANSIENT_FETCH" /tmp/bde.log | sed 's/^/      /' | head -4
      sleep "$wait_s"
      attempt=$((attempt + 1))
      continue
    fi
    break
  done
  if (( ok == 1 )); then
    if (( attempt > 1 )); then
      echo "OK    $dir (after $((attempt - 1)) retry(ies): see the RETRY lines above)"
      RETRIED+=("$dir")
    else
      echo "OK    $dir"
    fi
    built=$((built + 1))
  else
    echo "FAIL  $dir"
    if (( attempt > 1 )); then
      echo "      failed after $attempt attempts; the last attempt's log follows (the first failure's cause is in the RETRY lines above)"
    fi
    echo "      \$ $cmd"
    # The log, not its last eight lines (cleat#3592). Gradle prints the cause
    # ABOVE its own epilogue -- the compiler error, then `* What went wrong:` and
    # the exception -- and the epilogue is the part a tail keeps: `> Run with
    # --info`, `BUILD FAILED`. On the run that prompted this the cause was not
    # recoverable from CI at all. The cap is a bound, not a window onto the
    # cause: past it the earliest lines are dropped and the output says how many.
    total="$(wc -l </tmp/bde.log | tr -d ' ')"
    if (( total > FAIL_LOG_LINES )); then
      echo "      ... $((total - FAIL_LOG_LINES)) earlier line(s) of $total omitted; showing the last $FAIL_LOG_LINES"
    fi
    tail -n "$FAIL_LOG_LINES" /tmp/bde.log | sed 's/^/      /'
    FAILURES+=("$dir")
    failed=$((failed + 1))
  fi
  rm -rf "$out"
done < <(git ls-files 'examples/*/README.md')

echo
echo "examples with a documented build: $examined   built: $built   skipped: $skipped (build NOT run here: wiring checked $wired, nothing checked $unwired)   tripwires: $tripwires   failed: $failed   needed a retry: ${#RETRIED[@]}"
if (( ${#RETRIED[@]} > 0 )); then
  echo "RETRIED and then built (a transient dependency fetch failed; not a clean run for these):"
  printf '  %s\n' "${RETRIED[@]}"
fi
# Which kind of skip each one was, one line per non-empty kind. Never empty, so a reader of the last lines always learns which.
if [[ -z $WIRED_DIRS && -z $UNWIRED_DIRS && -z $TRIPWIRE_DIRS ]]; then
  echo "skipped examples: none"
fi
[[ -n $WIRED_DIRS ]] && echo "built elsewhere, NOT run by this job, wiring checked: $WIRED_DIRS"
[[ -n $UNWIRED_DIRS ]] && echo "skipped with NOTHING checked by this job (a known-broken example, or an entry that names no other place): $UNWIRED_DIRS"
[[ -n $TRIPWIRE_DIRS ]] && echo "tripwired (counted in neither; see below): $TRIPWIRE_DIRS"

# A run that examined nothing is a broken check, not a clean tree. Ten READMEs
# document a build today; a scan finding none means the pattern or the path
# stopped matching, and "0 failures out of 0" is what that looks like from
# outside.
if (( examined < 8 )); then
  echo "UNMEASURED: found only $examined examples with a documented cleat build; expected at least 8." >&2
  echo "The scan stopped matching, so a clean result here would mean nothing." >&2
  exit 2
fi

# An exclusion that matches no example is a grant covering something that no
# longer exists -- the same arm every other guard in this repo carries.
while IFS="$(printf '\t')" read -r d _; do
  [ -z "$d" ] && continue
  if [[ ! -f "$d/README.md" ]]; then
    echo "STALE EXCLUSION: $d is listed in KNOWN_BROKEN but has no README.md; delete the entry." >&2
    exit 1
  fi
  # An entry for an example whose README no longer documents a build is never evaluated by the loop above (it `continue`s before the
  # reason is read), so its wiring would stop being checked while the entry stayed. cleat#4012.
  if [[ $EXAMINED_DIRS != *" $d "* ]]; then
    echo "STALE EXCLUSION: $d is listed in KNOWN_BROKEN but its README documents no cleat build, so this job never evaluates the entry; delete it." >&2
    exit 1
  fi
done < <(printf '%b\n' "$KNOWN_BROKEN")

# Wire rows for a directory with no entry check nothing and read as if they did.
while IFS=$'\t' read -r wd _; do
  [[ -z $wd ]] && continue
  if [[ -z "$(known_broken_reason "$wd")" ]]; then
    echo "STALE WIRING: $wd has wire rows but no KNOWN_BROKEN entry; delete them." >&2
    exit 1
  fi
done <<<"$WIRING"

rc=0
if (( tripwires > 0 )); then
  echo >&2
  echo "These KNOWN_BROKEN entries say BUILT ELSEWHERE, and the place they name no longer shows it:" >&2
  echo "  $TRIPWIRE_DIRS" >&2
  echo >&2
  echo "Restore the named place, correct the entry's wire rows to where it moved, or delete the entry so this job" >&2
  echo "builds the example. Do not delete the wire rows to make this pass." >&2
  rc=1
fi

if (( failed > 0 )); then
  echo >&2
  echo "These examples document a cleat build command that does not work:" >&2
  printf '  %s\n' "${FAILURES[@]}" >&2
  echo >&2
  echo "Fix the command, fix the build, or add the example to KNOWN_BROKEN with the" >&2
  echo "issue that tracks it. Do not delete the documented command." >&2
  rc=1
fi
exit "$rc"
