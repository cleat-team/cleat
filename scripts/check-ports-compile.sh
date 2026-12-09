#!/usr/bin/env bash
#
# A public change to cleat's Go SDK must not break the ports that compile
# against it.  cleat#4685.
#
#   scripts/check-ports-compile.sh <base-rev> <head-rev>
#   scripts/check-ports-compile.sh --self-test
#
# WHY THIS EXISTS. cleat-team/cleat-ports builds ~76 workflow packages
# (`package main`, under ports/*/workflows/**) against this repo's Go SDK, the
# module github.com/cleat-team/cleat/cleat in `cleat/`. Nothing in this repo's
# CI built them, so a public signature could change here and every port that
# used it broke only after the merge, in the other repo.
#
# WHAT IT DOES.
#   1. Decides, from `git diff --name-only --no-renames <base> <head>`, whether
#      the SDK surface changed. If not: exit 0 before any network access.
#   2. Gets cleat-ports at its default branch (a throwaway shallow clone, one
#      retry) or uses an existing checkout (CLEAT_PORTS_DIR).
#   3. Copies every ports/*/workflows tree into a scratch module that replaces
#      the SDK with a `git archive` of <head>, and type-checks all of it.
#   4. Fails (exit 1) on a port compile error that the base did not already
#      have.
#
# WHAT "SURFACE" MEANS IN v1. Covered: `cleat/` (the Go SDK module, the only
# SDK any port compiles against), the root go.mod and go.sum (the staged module
# replaces the root module with the snapshot), and this script. NOT covered,
# and named here as follow-ups: python-sdk/, crates/cleat-sdk/,
# crates/cleat-java/, packages/cleat-ts/, packages/cleat-csharp/. No port
# compiles against them today, so there is nothing to build.
#
# EXIT CODES. This follows CLAUDE.md's "give 'I could not look' its own exit
# status" (as scripts/check-go-work-floor.sh and
# scripts/check-doc-comment-reattachment.py do):
#   0  nothing to check; or the ports compile at head; or every port compile
#      error at head already existed at base (verdict=PRE-EXISTING-RED)
#   1  the head adds a port compile error the base did not have
#   2  UNMEASURED: the check could not establish what it measures (usage,
#      missing tool, ports not fetchable, a snapshot that failed, nothing
#      staged, a coverage check that disagreed, module resolution failed, the
#      SDK itself would not compile, the head is red with no base to compare).
#      Exit 2 prints "UNMEASURED: <reason>" and says it is a failure of the
#      check, not a finding about the tree. It fails CI like 1 does; it sends
#      the reader somewhere else.
# Every verdict line carries its preconditions (revs, ports sha, package
# counts), so a result that measured nothing cannot read as a pass.
#
# THE SUPPORTED ROUTE FOR A DELIBERATE SDK CHANGE. This guard exists to fail a
# PR that breaks a port, and that holds when the break is intended: a PR that
# renames or removes a public SDK symbol a port uses exits 1, by design. The
# ports fix cannot land first either, because it would not compile against
# `develop`. The sequence that is green at every step:
#   1. add the new API BESIDE the old one in cleat (nothing breaks);
#   2. migrate the ports in cleat-ports (green against develop, which now has
#      both);
#   3. remove the old API in cleat (no port uses it any more).
# Any other route needs an owner decision. There is NO bypass flag, on
# purpose. The base comparison below is narrower than a bypass: it removes
# only the deadlock where the ports are ALREADY red at base for an unrelated
# reason.
#
# THE BASE COMPARISON (verdict=PRE-EXISTING-RED). The ports track cleat's
# develop and can be red at base for a reason unrelated to the PR. Without a
# comparison that one break would fail every SDK-touching cleat PR until a
# ports fix landed. The base is measured only when the head has errors; a
# green head costs one snapshot and one compile. LIMITATION: a new error can
# still hide behind an old one, because go/types stops checking an expression
# once part of it fails. Compiling with -gcflags=-e removes the per-package
# error cap, so the masking is reduced, not gone; a new error KEY on an
# already-red package is still reported.
#
# WHAT IT DOES NOT PROVE. It proves the ports' Go type-checks against the
# head's SDK, which is the #4685 failure. It does NOT cover `cleat build`'s
# analyzer rules (for example E009), WASM linking or runtime behaviour, or the
# ports' own tests. Those remain the job of the ports repo's ports-gate.
#
# WHY NOT `go build ./...` OR `go vet ./...`.
#   * `go build ./...` LINKS every `package main`, and every port package
#     fails with "function main is undeclared in the main package" because
#     `cleat build` generates main(). `-buildmode=archive` prints "no packages
#     to build" and exits 0: a vacuous green.
#   * `go vet` runs analyzers, so a printf finding in a port would read as a
#     compile error, and it reports only the FIRST type error per package.
#     Measured 2026-12-09 (go1.27.4): it printed one of three errors.
#   * `go list -gcflags=-e -export` compiles without linking, runs no
#     analyzers, and prints every error per package.
# Do not "simplify" to either.
#
# ENVIRONMENT (all optional):
#   CLEAT_SDK_REPO           the git repo the revs live in (default: the repo
#                            containing this script). The self-test uses it.
#   CLEAT_PORTS_DIR          an existing cleat-ports checkout; used as is and
#                            nothing is cloned. A path that does not exist is
#                            exit 2, never a fallback to cloning.
#   CLEAT_PORTS_REPO         default https://github.com/cleat-team/cleat-ports.git
#   CLEAT_PORTS_REF          default empty = the remote's default branch.
#                            Passed to `git clone --branch`, so a branch or tag
#                            name, not a SHA; to test a SHA, check it out
#                            yourself and use CLEAT_PORTS_DIR.
#   CLEAT_PORTS_RETRY_DELAY  seconds before the single clone retry (default 5).
#   SELFTEST_VERBOSE         with --self-test, also print each passing case's output.
#
# THINGS A READER SHOULD KNOW.
#   * It compiles COMMITTED revs (`git archive`). An uncommitted edit to the SDK
#     is invisible to it, including through `make check-ports`.
#   * The snapshot is `cleat/`, go.mod and go.sum only (not the ~100 MB tree).
#     That is right while every port imports only the SDK's root package:
#     cleat/embedded, cleat/wasmtest, cleat/cleattest and cleat/dagrun import
#     the root module's engine/, which the snapshot lacks. A port that starts
#     importing one fails module resolution (exit 2, "does not contain package
#     .../engine"). The repair is to widen the archive paths and record why.
#   * Exit 2 at HEAD resolution can be caused by this change (for example a
#     removed SDK package a port imports); read the printed error before
#     treating it as an infrastructure failure. Re-classifying it as exit 1
#     needs a base resolution plus a retry to separate a flake from a break,
#     and is a follow-up.
#   * Coverage predicates, each a second reading that can disagree with the
#     glob (a hard-coded package-count floor was rejected: it lets coverage
#     vanish silently): (a) zero staged packages is never a measurement;
#     (b) every ports/*/workflows directory must contribute a package, so a
#     port that keeps a workflows/ with no Go on purpose fails closed and the
#     check must be narrowed deliberately; (c) every .go file in the ports tree
#     that imports any github.com/cleat-team/cleat package must be among the
#     staged files; (d) the compile must list exactly as many packages as were
#     staged. (d) compares a directory count with `go list ./...`, which skips
#     testdata/, vendor/ and directories starting with _ or . ; a port that
#     adds one makes (d) fail with a count mismatch that is not a snapshot bug.
#     Today's figure, for information only (no check depends on it): 76
#     packages; re-derive with
#       find ports/*/workflows -name '*.go' ! -name '*_test.go' \
#         -exec dirname {} \; | sort -u | grep -c .
#   * GOWORK=off sits literally in front of every go command so an enclosing
#     go.work cannot leak in. Nothing enforces that inside this file:
#     scripts/check-workflow-guards.py reads workflow files, never scripts/*.sh.
#
# Written for bash 3.2 and up (no mapfile, no associative arrays).

set -uo pipefail

SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
SURFACE_RE='^cleat/|^go\.mod$|^go\.sum$|^scripts/check-ports-compile\.sh$'
MOD_PREFIX='cleatports/compilecheck/'
IMPORT_RE='^[[:space:]]*(import[[:space:]]+)?([A-Za-z_.][A-Za-z0-9_]*[[:space:]]+)?"github\.com/cleat-team/cleat(/[^"]*)?"'

work=""

die2() {
  echo "UNMEASURED: $1"
  echo "this is a failure of the check, not a finding about the tree"
  exit 2
}

# new_errors <base-keys-file> <head-keys-file>: the keys in head and not in
# base. BOTH inputs are sorted here, never by the callers: the keys come from
# `go list -export ./...`, which compiles packages in parallel and prints in
# completion order, so key order differs between head, base and reruns, and
# `comm` on unsorted input is silently wrong in both directions. Measured
# 2026-12-09: comm -13 <(printf 'z\na\n') <(printf 'a\nm\nz\n') prints a and m
# (an old error reported as new: a false RED); the sorted form prints only m.
# LC_ALL=C fixes the collation so comm and sort agree.
new_errors() {
  comm -13 <(LC_ALL=C sort -u "$1") <(LC_ALL=C sort -u "$2")
}

# error_records <errfile> [<only-keys-file>]: the compile-error records of a
# `go list` stderr, one per line matching ports/<path>.go:L:C: <msg>, each with
# the tab-indented continuation lines that follow (have/want). With one
# argument it writes the KEY of each record (its first line, $work replaced by
# <work>) to stdout. With two it writes the full BLOCK of each record whose key
# is listed in the second file.
error_records() {
  awk -v work="${work:-/nonexistent-work-dir}" -v keysfile="${2:-}" '
    function norm(s,   i, out) {
      out = ""
      while ((i = index(s, work)) > 0) {
        out = out substr(s, 1, i - 1) "<work>"
        s = substr(s, i + length(work))
      }
      return out s
    }
    function flush() {
      if (key != "" && (keysfile == "" || (key in want))) {
        if (keysfile == "") print key; else printf "%s", block
      }
      key = ""; block = ""
    }
    BEGIN {
      if (keysfile != "") while ((getline line < keysfile) > 0) want[line] = 1
    }
    /^ports\/[^:]+\.go:[0-9]+:[0-9]+: / { flush(); key = norm($0); block = norm($0) "\n"; next }
    /^\t/ { if (key != "") block = block norm($0) "\n"; next }
    { flush() }
    END { flush() }
  ' "$1"
}

usage() {
  die2 "usage: check-ports-compile.sh <base-rev> <head-rev> | --self-test"
}

# snapshot <rev>: extract cleat/, go.mod, go.sum of <rev> into $work/sdk. The
# tar goes to a file rather than a pipe so the two statuses stay separate.
snapshot() {
  rm -rf "$work/sdk"
  mkdir "$work/sdk" || die2 "could not snapshot $1: cannot create $work/sdk"
  git -C "$SDK" archive "$1" -- cleat go.mod go.sum > "$work/sdk.tar" \
    || die2 "could not snapshot $1: git archive failed"
  tar -xf "$work/sdk.tar" -C "$work/sdk" || die2 "could not snapshot $1: tar failed"
}

# write_module: (re)write the staged module for the snapshot in $work/sdk. A
# `replace` in a dependency's go.mod is ignored, so the staged go.mod replaces
# BOTH the SDK module and the root module it requires.
write_module() {
  local gover
  gover="$(sed -n 's/^go[[:space:]]\{1,\}\([0-9][0-9.]*\)[[:space:]]*$/\1/p' "$work/sdk/cleat/go.mod" | head -1)"
  [ -n "$gover" ] || die2 "no go directive in the snapshot's cleat/go.mod"
  {
    echo "module cleatports/compilecheck"
    echo "go $gover"
    echo "require github.com/cleat-team/cleat/cleat v0.0.0"
    echo "replace github.com/cleat-team/cleat/cleat => $work/sdk/cleat"
    echo "replace github.com/cleat-team/cleat => $work/sdk"
  } > "$work/staged/go.mod"
  { cat "$work/sdk/go.sum" 2>/dev/null; cat "$work/sdk/cleat/go.sum" 2>/dev/null; } \
    | LC_ALL=C sort -u > "$work/staged/go.sum"
}

# side_fail <side> <reason>: an exit-2 condition while measuring one side. A
# base failure says so in words, so it can never read as "the base had no
# errors".
side_fail() {
  if [ "$1" = base ]; then
    die2 "the base could not be measured: $2 at base"
  fi
  die2 "$2 at head"
}

# compile_side <head|base>: compile the staged module and leave
# $work/<side>.keys (one key per error record) and $work/<side>.err.
compile_side() {
  local side="$1" rc pkgs_n dir pkg status
  # (a) resolve: loads imports without type-checking.
  (cd "$work/staged" && GOWORK=off GOFLAGS=-mod=mod CGO_ENABLED=0 \
    go list -deps ./... >/dev/null 2>"$work/$side.resolve")
  rc=$?
  if [ "$rc" -ne 0 ]; then
    cat "$work/$side.resolve"
    side_fail "$side" "module resolution failed"
  fi
  # (b) compile, no link, no analyzers, every error per package.
  (cd "$work/staged" && GOWORK=off GOFLAGS=-mod=mod CGO_ENABLED=0 \
    go list -gcflags=-e -export \
      -f '{{.ImportPath}} {{if .Export}}ok{{else}}fail{{end}}' ./... \
      >"$work/$side.pkgs" 2>"$work/$side.err")
  rc=$?
  pkgs_n=$(grep -c . "$work/$side.pkgs")
  if [ "$pkgs_n" -ne "$staged_n" ]; then
    cat "$work/$side.err"
    side_fail "$side" "the compile listed $pkgs_n packages but $staged_n were staged"
  fi
  error_records "$work/$side.err" > "$work/$side.keys"
  if [ "$rc" -ne 0 ] && [ ! -s "$work/$side.keys" ]; then
    cat "$work/$side.err"
    side_fail "$side" "the compile failed without a port compile error"
  fi
  # every failed package needs a record in its own directory, exactly
  : > "$work/$side.recdirs"
  awk '{ k = $0; sub(/:[0-9]+:[0-9]+: .*/, "", k); sub(/\/[^\/]*$/, "", k); print k }' \
    "$work/$side.keys" | LC_ALL=C sort -u > "$work/$side.recdirs"
  while read -r pkg status; do
    [ "$status" = fail ] || continue
    dir="${pkg#"$MOD_PREFIX"}"
    if ! grep -qxF "$dir" "$work/$side.recdirs"; then
      cat "$work/$side.err"
      side_fail "$side" "$pkg failed to compile without a port compile error"
    fi
  done < "$work/$side.pkgs"
}

main() {
  if [ "$#" -eq 1 ] && [ "$1" = "--self-test" ]; then
    self_test
    exit $?
  fi
  [ "$#" -eq 2 ] || usage
  local base_in="$1" head_in="$2" base="" head surface=changed files
  command -v git >/dev/null 2>&1 || die2 "git is not installed"
  SDK="${CLEAT_SDK_REPO:-$(cd "$(dirname "$SELF")/.." && pwd)}"

  # 1. revs. An unresolvable head is UNMEASURED; an unresolvable base (the CI
  # placeholder UNKNOWN included) makes the surface undecidable, which RUNS
  # the check: an undecidable diff fails toward checking, never toward skipping.
  head="$(git -C "$SDK" rev-parse --verify -q "${head_in}^{commit}")" \
    || die2 "head rev '$head_in' does not resolve in $SDK"
  if base="$(git -C "$SDK" rev-parse --verify -q "${base_in}^{commit}")"; then
    :
  else
    base=""
    surface=undecidable
  fi

  # 2. changed-surface decision. --no-renames so that both sides of a move out
  # of cleat/ are listed (with rename detection only the destination appears).
  if [ -n "$base" ]; then
    if files="$(git -C "$SDK" diff --no-renames --name-only "$base" "$head")"; then
      if ! printf '%s\n' "$files" | grep -Eq "$SURFACE_RE"; then
        echo "ports-compile: verdict=SKIP surface=unchanged base=${base:0:12} head=${head:0:12}"
        exit 0
      fi
    else
      surface=undecidable
    fi
  fi
  local b12="none"
  [ -n "$base" ] && b12="${base:0:12}"
  local h12="${head:0:12}"

  command -v go >/dev/null 2>&1 || die2 "go is not installed"
  work="$(mktemp -d "${TMPDIR:-/tmp}/ports-compile.XXXXXX")" || die2 "cannot create a work directory"
  # shellcheck disable=SC2064
  trap 'rm -rf "$work"' EXIT

  # 3. the ports tree.
  local ports ports_sha attempt
  if [ -n "${CLEAT_PORTS_DIR:-}" ]; then
    [ -d "$CLEAT_PORTS_DIR" ] || die2 "CLEAT_PORTS_DIR '$CLEAT_PORTS_DIR' does not exist"
    ports="$CLEAT_PORTS_DIR"
  else
    ports="$work/ports"
    attempt=1
    while :; do
      rm -rf "$ports"
      if git -c http.lowSpeedLimit=1000 -c http.lowSpeedTime=60 clone --quiet --depth 1 \
          ${CLEAT_PORTS_REF:+--branch "$CLEAT_PORTS_REF"} \
          "${CLEAT_PORTS_REPO:-https://github.com/cleat-team/cleat-ports.git}" "$ports"; then
        break
      fi
      [ "$attempt" -lt 2 ] || die2 "could not clone ${CLEAT_PORTS_REPO:-https://github.com/cleat-team/cleat-ports.git} after 2 attempts"
      attempt=$((attempt + 1))
      sleep "${CLEAT_PORTS_RETRY_DELAY:-5}"
    done
  fi
  ports_sha="$(git -C "$ports" rev-parse HEAD 2>/dev/null || echo local)"
  ports_sha="${ports_sha:0:12}"

  # 5. stage the ports once. Nested go.mod/go.work files are deleted: a nested
  # module drops silently out of ./....
  local staged="$work/staged" wf rel
  mkdir -p "$staged"
  for wf in "$ports"/ports/*/workflows; do
    [ -d "$wf" ] || continue
    rel="${wf#"$ports"/}"
    mkdir -p "$staged/$rel" || die2 "could not stage $rel"
    cp -R "$wf/." "$staged/$rel/" || die2 "could not stage $rel"
  done
  find "$staged" \( -name go.mod -o -name go.work \) -delete

  # 6. vacuity and coverage.
  find "$staged" -name '*.go' ! -name '*_test.go' -exec dirname {} \; \
    | LC_ALL=C sort -u > "$work/staged.dirs"
  staged_n=$(grep -c . "$work/staged.dirs")
  [ "$staged_n" -gt 0 ] || die2 "no port packages were staged from $ports"
  for wf in "$ports"/ports/*/workflows; do
    [ -d "$wf" ] || continue
    rel="${wf#"$ports"/}"
    grep -q "^$staged/$rel/" "$work/staged.dirs" \
      || die2 "$rel contributes no Go package; a workflows/ directory with no Go must be handled deliberately"
  done
  # (c) every SDK consumer in the ports tree is staged. The file list comes from
  # `git ls-files` only when $ports is itself the top of a git work tree (a
  # plain directory nested inside another checkout would list nothing); else
  # from `find`, pruning dot-directories (cleat-ports gitignores /.cleat-src/,
  # a full cleat clone its CI makes). Stub ports in the self-test are plain
  # directories, so they take the `find` branch.
  local top here f
  top="$(git -C "$ports" rev-parse --show-toplevel 2>/dev/null || true)"
  here="$(cd "$ports" && pwd -P)"
  : > "$work/consumers"
  {
    if [ -n "$top" ] && [ "$top" = "$here" ]; then
      git -C "$ports" ls-files -z '*.go'
    else
      (cd "$ports" && find . -mindepth 1 -type d -name '.*' -prune -o -type f -name '*.go' -print0) \
        | while IFS= read -r -d '' f; do printf '%s\0' "${f#./}"; done
    fi
  } | while IFS= read -r -d '' f; do
    if grep -Eq "$IMPORT_RE" "$ports/$f" 2>/dev/null; then
      echo "$f"
    fi
  done | LC_ALL=C sort -u > "$work/consumers"
  (cd "$staged" && find . -type f -name '*.go' | sed 's|^\./||' | LC_ALL=C sort -u) > "$work/staged.files"
  comm -23 "$work/consumers" "$work/staged.files" > "$work/outside"
  if [ -s "$work/outside" ]; then
    die2 "SDK consumers outside the staged set: $(tr '\n' ' ' < "$work/outside")"
  fi

  consumers_n=$(grep -c . "$work/consumers")

  # 4/7. head.
  snapshot "$head"
  write_module
  compile_side head
  local head_errors
  head_errors=$(grep -c . "$work/head.keys")
  if [ "$head_errors" -eq 0 ]; then
    echo "ports-compile: verdict=GREEN surface=$surface base=$b12 head=$h12 ports=$ports_sha staged_pkgs=$staged_n compiled_pkgs=$staged_n sdk_consumer_files=$consumers_n head_errors=0"
    exit 0
  fi

  # 8. head is red. Compare with the base.
  if [ -z "$base" ]; then
    error_records "$work/head.err" "$work/head.keys" | sed 's/^/  /'
    die2 "ports do not compile at head and there is no base to tell whether this change caused it"
  fi
  cp "$work/head.keys" "$work/head.keys.saved"
  snapshot "$base"
  write_module
  compile_side base
  local base_errors new_n
  base_errors=$(grep -c . "$work/base.keys")
  new_errors "$work/base.keys" "$work/head.keys.saved" > "$work/new.keys"
  new_n=$(grep -c . "$work/new.keys")
  local line="surface=$surface base=$b12 head=$h12 ports=$ports_sha staged_pkgs=$staged_n compiled_pkgs=$staged_n sdk_consumer_files=$consumers_n head_errors=$head_errors base_errors=$base_errors new=$new_n"
  if [ "$new_n" -eq 0 ]; then
    echo "NOTE: the ports already fail to compile at base; this change adds no new error"
    error_records "$work/head.err" "$work/head.keys.saved"
    echo "ports-compile: verdict=PRE-EXISTING-RED $line"
    exit 0
  fi
  echo "the head adds $new_n port compile error(s) the base did not have:"
  error_records "$work/head.err" "$work/new.keys"
  echo "ports-compile: verdict=RED $line"
  exit 1
}

# ---------------------------------------------------------------------------
# Self-test: offline and hermetic. A fake SDK repo and stub ports trees are
# built under mktemp; GOPROXY=off enforces "no network".
# ---------------------------------------------------------------------------

st_commit() { # <repo> <tag>: commit the working tree and tag it
  git -C "$1" add -A >/dev/null && git -C "$1" commit -q -m "$2" >/dev/null && git -C "$1" tag "$2"
}

st_mk_ports() { # <dir> <stub>...
  local dir="$1" s
  shift
  mkdir -p "$dir"
  for s in "$@"; do
    case "$s" in
      p1) mkdir -p "$dir/ports/p1/workflows/w1"
          printf 'package main\n\nimport "github.com/cleat-team/cleat/cleat"\n\nfunc main() { _ = cleat.Hello(); _ = cleat.Two(1, 2) }\n' > "$dir/ports/p1/workflows/w1/main.go" ;;
      p2) mkdir -p "$dir/ports/p2/workflows/w2"
          printf 'package main\n\nimport "github.com/cleat-team/cleat/cleat"\n\nfunc main() { cleat.Nope() }\n' > "$dir/ports/p2/workflows/w2/main.go" ;;
      p3) mkdir -p "$dir/ports/p3/workflows/w3"
          printf 'package main\n\nimport (\n\t"fmt"\n\n\t"github.com/cleat-team/cleat/cleat"\n)\n\nfunc main() { _ = cleat.Hello(); fmt.Printf("%%d\\n", "s") }\n' > "$dir/ports/p3/workflows/w3/main.go" ;;
      p4) mkdir -p "$dir/ports/p4/workflows/nested"
          printf 'module nested\n\ngo 1.25\n' > "$dir/ports/p4/workflows/nested/go.mod"
          printf 'package main\n\nimport "github.com/cleat-team/cleat/cleat"\n\nfunc main() { cleat.Nope2() }\n' > "$dir/ports/p4/workflows/nested/main.go" ;;
      p5) mkdir -p "$dir/ports/p5/cmd/tool"
          printf 'package main\n\nimport "github.com/cleat-team/cleat/cleat"\n\nfunc main() { _ = cleat.Hello() }\n' > "$dir/ports/p5/cmd/tool/main.go" ;;
      p6) mkdir -p "$dir/ports/p6/workflows"
          echo "no go here" > "$dir/ports/p6/workflows/README" ;;
    esac
  done
}

self_test() {
  local tmp fake pass=0 total=0 out rc failed=0
  unset CLEAT_PORTS_DIR CLEAT_PORTS_REPO CLEAT_PORTS_REF CLEAT_SDK_REPO
  tmp="$(mktemp -d "${TMPDIR:-/tmp}/ports-compile-selftest.XXXXXX")" || { echo "self-test: cannot create a temp dir"; return 2; }
  # shellcheck disable=SC2064
  trap "rm -rf '$tmp'" EXIT
  fake="$tmp/sdk"
  mkdir -p "$fake/cleat"
  git -C "$fake" init -q . || { echo "self-test: git init failed"; return 2; }
  git -C "$fake" config user.name selftest
  git -C "$fake" config user.email selftest@example.invalid
  git -C "$fake" config commit.gpgsign false
  git -C "$fake" config core.hooksPath /dev/null
  git -C "$fake" config tag.gpgsign false
  printf 'module github.com/cleat-team/cleat\n\ngo 1.25\n' > "$fake/go.mod"
  printf 'module github.com/cleat-team/cleat/cleat\n\ngo 1.25\n\nrequire github.com/cleat-team/cleat v0.0.0\n' > "$fake/cleat/go.mod"
  : > "$fake/go.sum"; : > "$fake/cleat/go.sum"
  printf 'package cleat\n\nfunc Hello() string { return "hi" }\nfunc Two(a, b int) int { return a + b }\n' > "$fake/cleat/sdk.go"
  echo base > "$fake/README"
  st_commit "$fake" A
  # C: README only. D: a compatible addition. B: Hello renamed.
  echo more >> "$fake/README"; st_commit "$fake" C
  git -C "$fake" checkout -q A
  printf 'func Extra() {}\n' >> "$fake/cleat/sdk.go"; st_commit "$fake" D
  git -C "$fake" checkout -q A
  sed -i.bak 's/Hello/Hello2/' "$fake/cleat/sdk.go"; rm -f "$fake/cleat/sdk.go.bak"; st_commit "$fake" B
  git -C "$fake" checkout -q A
  # E: the SDK itself does not compile, the error after every declaration.
  printf 'func Broken( {\n' >> "$fake/cleat/sdk.go"; st_commit "$fake" E
  git -C "$fake" checkout -q A
  # F: Two takes three arguments.
  sed -i.bak 's/Two(a, b int)/Two(a, b, c int)/' "$fake/cleat/sdk.go"; rm -f "$fake/cleat/sdk.go.bak"; st_commit "$fake" F
  git -C "$fake" checkout -q A
  # G: an unresolvable require.
  printf 'package cleat\n\nimport _ "example.invalid/x"\n\nfunc Hello() string { return "hi" }\nfunc Two(a, b int) int { return a + b }\n' > "$fake/cleat/sdk.go"
  printf 'module github.com/cleat-team/cleat/cleat\n\ngo 1.25\n\nrequire (\n\tgithub.com/cleat-team/cleat v0.0.0\n\texample.invalid/x v1.0.0\n)\n' > "$fake/cleat/go.mod"
  st_commit "$fake" G
  git -C "$fake" checkout -q A
  # A2: A plus a second SDK file. H: that file git-mv'd out of cleat/.
  printf 'package cleat\n\nfunc Extra2() {}\n' > "$fake/cleat/extra.go"; st_commit "$fake" A2
  git -C "$fake" mv cleat/extra.go extra.go; st_commit "$fake" H

  # run_case <n> <name> <want-rc> <ports-dir|-|NONE> <base> <head> <must>... -- <must-not>...
  run_case() {
    local n="$1" name="$2" want="$3" pdir="$4" base="$5" head="$6" ok=1 t mode=must
    shift 6
    if [ "$base" = NOARGS ]; then
      out="$(bash "$SELF" 2>&1)"
    elif [ "$pdir" = "-" ]; then
      out="$(env -u CLEAT_PORTS_DIR CLEAT_SDK_REPO="$fake" CLEAT_PORTS_RETRY_DELAY=0 GOPROXY=off \
        CLEAT_PORTS_REPO="${ST_REPO:-file:///nonexistent}" bash "$SELF" "$base" "$head" 2>&1)"
    else
      out="$(CLEAT_SDK_REPO="$fake" CLEAT_PORTS_RETRY_DELAY=0 GOPROXY=off CLEAT_PORTS_DIR="$pdir" \
        bash "$SELF" "$base" "$head" 2>&1)"
    fi
    rc=$?
    total=$((total + 1))
    [ "$rc" -eq "$want" ] || ok=0
    for t in "$@"; do
      if [ "$t" = "--" ]; then mode=not; continue; fi
      if [ "$mode" = must ]; then
        printf '%s\n' "$out" | grep -qF -- "$t" || ok=0
      else
        if printf '%s\n' "$out" | grep -qF -- "$t"; then ok=0; fi
      fi
    done
    if [ "$ok" -eq 1 ]; then
      pass=$((pass + 1)); echo "ok   $n $name"
      if [ -n "${SELFTEST_VERBOSE:-}" ]; then printf '%s\n' "$out" | sed 's/^/       | /'; fi
    else
      failed=1; echo "FAIL $n $name (rc=$rc want=$want)"
      printf '%s\n' "$out" | sed 's/^/       | /'
    fi
  }

  local P="$tmp/ports"
  st_mk_ports "$P/p1" p1
  st_mk_ports "$P/p13" p1 p3
  st_mk_ports "$P/p3" p3
  st_mk_ports "$P/p12" p1 p2
  st_mk_ports "$P/p14" p1 p4
  st_mk_ports "$P/p15" p1 p5
  st_mk_ports "$P/p16" p1 p6
  mkdir -p "$P/empty/ports"

  run_case 1 "unchanged surface never touches ports" 0 /nonexistent A C "surface=unchanged"
  run_case 2 "compatible change is green" 0 "$P/p1" A D "verdict=GREEN"
  run_case 3 "known-positive: renamed SDK function is red" 1 "$P/p1" A B "verdict=RED" "undefined: cleat.Hello"
  run_case 4 "signature mismatch prints continuation lines" 1 "$P/p1" A F "verdict=RED" "not enough arguments in call to cleat.Two" "want (int, int, int)"
  run_case 5 "analyzer finding is not a compile error" 1 "$P/p13" A B "undefined: cleat.Hello" -- "Printf format"
  run_case 6 "analyzer-only port is green" 0 "$P/p3" A D "verdict=GREEN" -- "PRE-EXISTING-RED"
  run_case 7 "ports dir missing is UNMEASURED" 2 /nonexistent A B "UNMEASURED" "not a finding about the tree"
  run_case 8 "clone failure is UNMEASURED" 2 - A B "UNMEASURED" "clone"
  run_case 9 "zero staged packages is UNMEASURED" 2 "$P/empty" A B "UNMEASURED" "no port packages"
  run_case 10 "workflows dir with no Go is UNMEASURED" 2 "$P/p16" A D "UNMEASURED" "p6"
  run_case 11 "SDK consumer outside workflows is UNMEASURED" 2 "$P/p15" A D "UNMEASURED" "ports/p5/cmd/tool/main.go"
  run_case 12 "nested go.mod is deleted and compiled" 0 "$P/p14" A D "PRE-EXISTING-RED" "undefined: cleat.Nope2"
  run_case 13 "SDK itself broken at head is UNMEASURED" 2 "$P/p1" A E "UNMEASURED" "without a port compile error" "at head"
  run_case 14 "base cannot be measured is not RED" 2 "$P/p1" E B "the base could not be measured" -- "verdict=RED"
  run_case 15 "unresolvable base, green head, still runs" 0 "$P/p1" UNKNOWN D "surface=undecidable" "verdict=GREEN"
  run_case 16 "unresolvable base, red head is UNMEASURED" 2 "$P/p1" UNKNOWN B "UNMEASURED" "no base"
  run_case 17 "pre-existing red is not a finding" 0 "$P/p12" A D "PRE-EXISTING-RED" "undefined: cleat.Nope"
  run_case 18 "pre-existing plus new reports only the new" 1 "$P/p12" A B "verdict=RED" "new=1" "undefined: cleat.Hello" -- "undefined: cleat.Nope"
  run_case 19 "module resolution failure at head is UNMEASURED" 2 "$P/p1" A G "module resolution failed" "at head"
  run_case 20 "usage" 2 "$P/p1" NOARGS NOARGS "usage"
  # 21: the key comparison is order-independent (calls new_errors directly).
  total=$((total + 1))
  printf 'z\na\n' > "$tmp/k.base"; printf 'a\nm\nz\n' > "$tmp/k.head"; printf 'z\na\n' > "$tmp/k.head2"
  if [ "$(new_errors "$tmp/k.base" "$tmp/k.head")" = "m" ] && [ -z "$(new_errors "$tmp/k.base" "$tmp/k.head2")" ]; then
    pass=$((pass + 1)); echo "ok   21 key comparison is order-independent"
  else
    failed=1; echo "FAIL 21 key comparison is order-independent: got '$(new_errors "$tmp/k.base" "$tmp/k.head" | tr '\n' ' ')'"
  fi
  run_case 22 "a file moved out of cleat/ is a surface change" 0 "$P/p1" A2 H "surface=changed" "verdict=GREEN"

  echo "self-test: $pass of $total passed"
  [ "$failed" -eq 0 ] && [ "$pass" -eq "$total" ]
}

main "$@"
