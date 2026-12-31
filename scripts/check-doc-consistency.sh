#!/usr/bin/env bash
#
# Assert that ABI.md agrees with the code it specifies.
#
# ABI.md is a public contract: it is what an SDK author in another language
# implements against. It has been wrong in both directions.
#
#   * It claimed ABI version 4 in the header and 5 in the changelog. The
#     shipped value has always been 1.
#   * It documented every output-buffer capacity as 65536 bytes, in 30 places,
#     while the host passes engine/memory.go's DefaultOutBufSize (1048576).
#     An SDK sized from the document under-allocates by 16x.
#   * It described the scratch region at a fixed 0xA00000/0xA10000 with a
#     10 MiB + 128 KiB growth target. The base is dynamic and the output
#     buffer sits 1 MiB past it, not 64 KiB.
#
# None of that is catchable by a test suite; the document is not executable.
# This script makes the two numbers that matter checkable.
#
# It also runs scripts/check-app-design-docs.py over the app-design guide and skill (cleat#4696).
#
# It also runs scripts/check-markdown-links.py over every tracked markdown file and
# scripts/check-nested-gomod-pins.py over the nested go.mod files (cleat#5368).
#
# It also runs scripts/check-worker-config-table.py over worker-config.md's generated flag table (cleat#4176).
#
# Usage: scripts/check-doc-consistency.sh

set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT" || exit 1

fail=0

note_failure() {
  echo "ERROR: $1" >&2
  fail=1
}

# --- 1. ABI version -------------------------------------------------------
# Code:  wasm/metadata.go   const CurrentABIVersion = 1
# Doc:   ABI.md            "ABI version: 1 — ..."
code_abi="$(grep -oE 'CurrentABIVersion[[:space:]]*=[[:space:]]*[0-9]+' wasm/metadata.go |
  grep -oE '[0-9]+$' | head -1)"
doc_abi="$(grep -oiE '^ABI version:[[:space:]]*[0-9]+' ABI.md |
  grep -oE '[0-9]+' | head -1)"

if [ -z "$code_abi" ]; then
  note_failure "could not find CurrentABIVersion in wasm/metadata.go"
elif [ -z "$doc_abi" ]; then
  note_failure "could not find an 'ABI version: N' line in ABI.md"
elif [ "$code_abi" != "$doc_abi" ]; then
  note_failure "ABI version mismatch: wasm/metadata.go says $code_abi, ABI.md says $doc_abi"
fi

# --- 2. Output buffer capacity -------------------------------------------
# Code: engine/memory.go   const DefaultOutBufSize = 1048576
# Doc:  ABI.md            "Output buffer capacity (1048576)" x N
#
# Every *_max_len parameter carries this number. 65536 is also the WASM page
# size and legitimately appears in the page-size note, so this checks that the
# buffer rows carry the code's value rather than banning a literal.
code_buf="$(grep -oE 'DefaultOutBufSize[[:space:]]*=[[:space:]]*[0-9]+' engine/memory.go |
  grep -oE '[0-9]+$' | head -1)"

if [ -z "$code_buf" ]; then
  note_failure "could not find DefaultOutBufSize in engine/memory.go"
else
  # Any buffer-capacity row quoting something other than $code_buf is stale.
  stale="$(grep -nE '(Output buffer capacity|Capacity of output buffer) \([0-9]+' ABI.md |
    grep -vE "\($code_buf" || true)"
  if [ -n "$stale" ]; then
    note_failure "ABI.md documents an output buffer capacity other than DefaultOutBufSize ($code_buf):"
    printf '%s\n' "$stale" | sed 's/^/    /' >&2
  fi

  # And there should be at least one such row, or the grep above is vacuous
  # and this check would silently pass on a rewritten document.
  count="$(grep -cE "(Output buffer capacity|Capacity of output buffer) \($code_buf" ABI.md)"
  if [ "$count" -eq 0 ]; then
    note_failure "ABI.md has no output-buffer-capacity rows quoting $code_buf; has the table format changed?"
  fi
fi

# --- 3. The documented host-call set vs the engine's exports ---------------
# Code: engine/imports.go  builder...Export("cleat_call")
# Doc:  ABI.md             #### 2.1 `cleat_call`
#
# Added after ABI.md spent two days announcing seven entries it no longer
# contained, and shipped a table naming two host calls by a binding name no
# guest can import -- `cleat_plugin_call` for `plugin_call`. Checks 1 and 2
# above are two numbers; this is the membership, which is what an SDK author
# actually implements against.
#
# ANCHOR TO WHERE THE ARTIFACT LIVES. An entry is a heading. A retraction is
# prose in a body and can never start one, so `^####` tells a host call from a
# sentence about a removed host call -- which `grep -c <name>` cannot, and did
# not: its count ROSE as removals were documented more thoroughly.
#
# Do NOT put `cleat_` in either pattern. Three exports carry no prefix
# (plugin_call, plugin_call_streaming, set_query_state), and a prefix-anchored
# scan drops all three while still returning a plausible total.
# shellcheck disable=SC2016  # the backticks are literal: ABI.md wraps each
# host call in a markdown code span, so the heading is exactly "#### 2.1 `name`".
doc_calls="$(grep -oE '^#### 2\.[0-9]+[a-z]? `[a-z_]+`' ABI.md |
  sed 's/.*`\(.*\)`/\1/' | sort -u)"
code_calls="$(grep -oE '\.Export\("[^"]+"\)' engine/imports.go |
  sed 's/.*Export("//;s/")//' | sort -u)"

n_doc="$(printf '%s\n' "$doc_calls" | grep -c . || true)"
n_code="$(printf '%s\n' "$code_calls" | grep -c . || true)"

# Vacuity guard first: an extractor that matches nothing agrees with everything.
if [ "$n_doc" -eq 0 ]; then
  note_failure "extracted 0 host-call entries from ABI.md; has the '#### 2.N \`name\`' heading format changed?"
elif [ "$n_code" -eq 0 ]; then
  note_failure "extracted 0 exports from engine/imports.go; has the builder.Export(...) form changed?"
else
  only_doc="$(comm -23 <(printf '%s\n' "$doc_calls") <(printf '%s\n' "$code_calls"))"
  only_code="$(comm -13 <(printf '%s\n' "$doc_calls") <(printf '%s\n' "$code_calls"))"
  if [ -n "$only_doc" ]; then
    note_failure "ABI.md documents host calls the engine does not export (an SDK binding one gets a module that fails to instantiate):"
    printf '%s\n' "$only_doc" | sed 's/^/    /' >&2
  fi
  if [ -n "$only_code" ]; then
    note_failure "engine/imports.go exports host calls ABI.md does not document:"
    printf '%s\n' "$only_code" | sed 's/^/    /' >&2
  fi
fi

# --- 4. No other document restates the count ------------------------------
# Section 3 holds ABI.md's host-call SET to the code. Nothing held any other
# document to anything, and on 2026-09-13 that showed: eight tracked documents
# stated a count and seven were wrong, three of them by five (cleat#1414). The
# one that was right is the one section 3 checks.
#
# Delegated to Python rather than written here, because the claim wraps across
# lines -- "HostCall imports" and the number were never on one line together, so
# a line-oriented grep for it returned empty and was nearly published as "no
# other occurrences". A guard for something this shape should not be a shell
# script; see CLAUDE.md's zsh/bash section for why.
if ! python3 scripts/check-host-call-counts.py; then
  fail=1
fi

# --- 5. The app-design guide and agent skill name only things that exist ---
# cleat#4696. Links, file paths, backticked names and the stated version in
# docs/how-to/design-an-application-on-cleat.md and skills/cleat-app-design/.
# Self-test and mutation test first: a guard whose rules can be skipped without
# a test going red is a guard nobody can trust.
app_fail=0
python3 scripts/check-app-design-docs.py --self-test || app_fail=1
python3 scripts/check-app-design-docs.py --mutation-test || app_fail=1
python3 scripts/check-app-design-docs.py || app_fail=1

# --- 6. worker-config.md's generated flag table is structurally intact (cleat#4176) ---
# Structure only: this step runs before the Lint job has wasmtime, so it cannot regenerate the
# table. The regenerating check is TestTheWorkerConfigFlagTableIsCurrent (cmd/cleat-worker).
wc_fail=0
python3 scripts/check-worker-config-table.py --self-test || wc_fail=1
python3 scripts/check-worker-config-table.py || wc_fail=1

# --- 7. The capability registry and the shipped tier advertisement (cleat#4946 slice 1) ---
# The registry (contract/capabilities.yaml), the database tier's file form
# (deploy/capabilities/database.yaml) and the tree they claim to describe. The
# guard's subject -- "the documented contract agrees with the code" -- is this
# script's subject, so it is chained here rather than in a new workflow step (that
# would need a .github/workflows edit, which this task forbids).
#
# PyYAML is not guaranteed on the runner image, and depending on image contents is
# how a guard stops running without failing. Install it here, from the chained
# script, and let the guard's ImportError path answer 2 if the install fails.
cap_fail=0
cap_unmeasured=0
python3 -c 'import yaml' >/dev/null 2>&1 || python3 -m pip install --quiet pyyaml >/dev/null 2>&1 || true

python3 scripts/check-capabilities.py --self-test
cap_rc=$?
if [ "$cap_rc" -eq 2 ]; then
  cap_unmeasured=1
elif [ "$cap_rc" -ne 0 ]; then
  cap_fail=1
fi
python3 scripts/check-capabilities.py
cap_rc=$?
if [ "$cap_rc" -eq 2 ]; then
  cap_unmeasured=1
elif [ "$cap_rc" -ne 0 ]; then
  cap_fail=1
fi

# The Go tests for the three capability-contract packages. This step runs at the
# "ABI doc/code consistency guard" step, ~550 lines BEFORE the Lint job's "Setup Go"
# and "Prepare the official wasmtime library" steps. GOWORK=off is required for THAT
# reason: with go.work in force, go cannot load the root module, because go.work
# replaces wasmtime-go with ./.wasmtime/wasmtime-go (go.work), which does not exist yet
# at this point in the job. The Lint job as a whole DOES prepare the library
# (CLAUDE.md rule 8 holds for the job); this step simply runs earlier than that step.
#
# What the three packages need without the workspace: contract and deploy/capabilities
# use only the standard library and gopkg.in/yaml.v3; contract/validate adds ./wasm,
# which pulls internal/analyzer, internal/callgraph, internal/closure,
# golang.org/x/mod and golang.org/x/tools. All of those are root-module packages and
# none links wasmtime (go list -deps ./contract/validate | grep -i wasmtime is empty),
# so GOWORK=off builds them. Verified with a COLD module cache:
#   GOMODCACHE=$(mktemp -d) GOWORK=off go test ./contract/ ./contract/validate ./deploy/capabilities/
go_out="$(GOWORK=off go test ./contract/ ./contract/validate ./deploy/capabilities/ -count=1 2>&1)" && go_rc=0 || go_rc=$?
if [ "$go_rc" -ne 0 ]; then
  if ! printf '%s\n' "$go_out" | grep -qE '^(ok|FAIL)[[:space:]]'; then
    # No package line: the run never started. Before Setup Go, go is the runner's
    # preinstalled copy; a missing binary or a failed toolchain download is a failed
    # PRECONDITION, not a finding about the tree.
    echo "UNMEASURED: the contract/deploy go test never started (no ok/FAIL package line in its output)" >&2
    echo "(this is a failure of the check, not a finding about the tree)" >&2
    cap_unmeasured=1
  else
    printf '%s\n' "$go_out"
    cap_fail=1
  fi
fi

# --- 8. Every tracked markdown file's links, anchors and backticked paths resolve (cleat#5368) ---
# Rules (a), (u) and (b) of check-app-design-docs.py, over every tracked *.md outside the backlog
# and dated-record documents. The hits that existed when it landed are in
# scripts/markdown-links-known-failures.txt, which can only shrink. Chained here, not in a new
# workflow step, for the reason step 7 gives.
links_fail=0
links_unmeasured=0
for links_args in --self-test --mutation-test ""; do
  # links_args is deliberately unquoted: "" must expand to no argument at all.
  # shellcheck disable=SC2086
  python3 scripts/check-markdown-links.py $links_args
  links_rc=$?
  if [ "$links_rc" -eq 2 ]; then
    links_unmeasured=1
  elif [ "$links_rc" -ne 0 ]; then
    links_fail=1
  fi
done

# --- 9. A nested go.mod does not pin the root module a major or minor behind (cleat#5368) ---
gomod_fail=0
gomod_unmeasured=0
for gomod_args in --self-test --mutation-test ""; do
  # shellcheck disable=SC2086
  python3 scripts/check-nested-gomod-pins.py $gomod_args
  gomod_rc=$?
  if [ "$gomod_rc" -eq 2 ]; then
    gomod_unmeasured=1
  elif [ "$gomod_rc" -ne 0 ]; then
    gomod_fail=1
  fi
done

if [ "$fail" -ne 0 ]; then
  echo >&2
  echo "ABI.md is a public contract implemented by SDKs in other languages." >&2
  echo "Update it alongside the code, or update the code." >&2
fi
if [ "$app_fail" -ne 0 ]; then
  echo "The app-design guide or skill names something that does not exist, or a stale version; fix the doc or the name." >&2
fi
if [ "$wc_fail" -ne 0 ]; then
  echo "worker-config.md's generated flag table is damaged; run scripts/gen-worker-config-table.sh." >&2
fi
if [ "$cap_fail" -ne 0 ]; then
  echo "The capability registry or the shipped tier advertisement disagrees with the tree; see scripts/check-capabilities.py." >&2
fi
if [ "${cap_unmeasured:-0}" -ne 0 ]; then
  echo "The capability check could not establish what it measures (see its UNMEASURED line); this is a failure of the check, not of the tree." >&2
fi
if [ "$links_fail" -ne 0 ]; then
  echo "A tracked markdown file has a broken link, anchor or backticked path that scripts/markdown-links-known-failures.txt does not list (or the ledger lists one that is gone); fix the doc, or delete the stale ledger line." >&2
fi
if [ "$gomod_fail" -ne 0 ]; then
  echo "A nested go.mod pins github.com/cleat-team/cleat a major or minor behind the release, or the root go.mod pins a nested module at a pseudo-version; see scripts/check-nested-gomod-pins.py and scripts/nested-gomod-pins-known-failures.txt." >&2
fi
if [ "${links_unmeasured:-0}" -ne 0 ] || [ "${gomod_unmeasured:-0}" -ne 0 ]; then
  echo "The markdown-link or nested go.mod check could not establish what it measures (see its UNMEASURED line); this is a failure of the check, not of the tree." >&2
fi
if [ "$fail" -ne 0 ] || [ "$app_fail" -ne 0 ] || [ "$wc_fail" -ne 0 ]; then
  exit 1
fi
# A 2 must exit as 2, not fold into a generic 1: it says the check is broken, which
# sends the next person somewhere different from a finding about the tree.
if [ "${cap_unmeasured:-0}" -ne 0 ] || [ "${links_unmeasured:-0}" -ne 0 ] || [ "${gomod_unmeasured:-0}" -ne 0 ]; then
  exit 2
fi
if [ "$cap_fail" -ne 0 ] || [ "$links_fail" -ne 0 ] || [ "$gomod_fail" -ne 0 ]; then
  exit 1
fi

echo "OK: ABI.md agrees with the code (ABI version $code_abi, output buffer $code_buf bytes, $n_doc host calls)."
