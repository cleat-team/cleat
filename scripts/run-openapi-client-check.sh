#!/usr/bin/env bash
#
# Generate a TypeScript client from the worker's own /api/openapi.json and
# require it to type-check a correct call and to REFUSE a misspelled one
# (cleat#2972, cleat#1980's acceptance item 3).
#
# ---------------------------------------------------------------------------
# WHAT THIS DOES AND DOES NOT COVER. Read this before trusting a green.
#
# EXERCISED
#   cleat build -> the real sidecar it writes (workflow.wasm.schema.json,
#     a map of engine.EntryPointSchema keyed by WASM export name)
#   -> the real handler, reading it the way a served request would
#   -> the document
#   -> openapi-typescript
#   -> tsc
#
# NOT EXERCISED, and a green here says nothing about them:
#   * the sidecar READ in `cleatctl deploy` (cmd/cleatctl/deploy.go)
#   * the deploy itself
#   * the HTTP routing registration and a worker actually serving the route
#
# Those have their own tests. The build -> deploy JOIN is cleat#1980's
# acceptance item 1 and is deliberately not claimed here.
#
# ---------------------------------------------------------------------------
# THE NEGATIVE CONTROL IS THE DELIVERABLE, so it is worth being precise about
# what it can and cannot catch.
#
# On the typed-start family the emitted schema sets additionalProperties:true,
# deliberately: it mirrors the binding, which ignores keys it does not know
# (cleat#1690). So a typo in an EXTRA key COMPILES there -- openapi-typescript
# emits an index signature -- and the misspelled-field case has to mean a
# misspelled REQUIRED field, where the required key is consequently absent.
# extra-key.ts asserts the compile so that boundary is documented rather than
# discovered.
#
# That paragraph is scoped to the start family because it is not true of the
# whole document: the signal body is CLOSED (it carries no additionalProperties
# key) and an extra key there is REFUSED (measured 2026-12-12: TS2353). So no
# fixture asserts "an extra key compiles" against the signal route, and the
# case both families have in common -- a misspelled REQUIRED field must be
# refused -- is the one checked on each.
#
# ---------------------------------------------------------------------------
# EXIT STATUS. Three outcomes, because a check that measured nothing agrees
# with every tree:
#
#   0  the document supports a typed client: the correct call compiles and the
#      misspelled one does not.
#   1  a finding about the DOCUMENT: the generated types accept a call the
#      endpoint would reject, or reject one it would accept.
#   2  the check could not establish what it was measuring -- no node,
#      `cleat build` failed, the document was not produced, the generator
#      failed. This is a failure of the CHECK, not of the document.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT" || exit 2

# Pinned exactly, per the repo's convention for tooling a check depends on:
# a floating generator version turns "the document changed" into "the tool
# changed".
OPENAPI_TS_VERSION="${OPENAPI_TS_VERSION:-7.10.1}"
TYPESCRIPT_VERSION="${TYPESCRIPT_VERSION:-5.9.3}"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

failures=0

# unmeasured <reason> -- exit 2 territory: the check could not look.
unmeasured() {
  echo "UNMEASURED: $1" >&2
  echo "  This is a failure of the CHECK, not a finding about the document." >&2
  exit 2
}

command -v node >/dev/null 2>&1 || unmeasured "node is not installed"
command -v npx >/dev/null 2>&1 || unmeasured "npx is not installed"

# --- 1. Build the worker's own cleat binary, then a real fixture workflow. ----
echo "==> building cleat"
if ! go build -o "$WORK/cleat" ./cmd/cleat 2>"$WORK/cleat-build.err"; then
  cat "$WORK/cleat-build.err" >&2
  unmeasured "go build ./cmd/cleat failed"
fi

# testdata/optionalparam is the fixture internal/jsonschema's own tests use:
# ApplyCoupon(h, userID string, promo *Coupon) -- one required parameter and one
# pointer (optional) one, so the negative control has a required field to
# misspell.
echo "==> cleat build testdata/optionalparam"
if ! "$WORK/cleat" build -o "$WORK/fixture" ./testdata/optionalparam >"$WORK/cleat-build.log" 2>&1; then
  cat "$WORK/cleat-build.log" >&2
  unmeasured "cleat build failed for testdata/optionalparam"
fi

SIDECAR="$WORK/fixture/workflow.wasm.schema.json"
if [[ ! -s "$SIDECAR" ]]; then
  # The sidecar is the whole input. Its absence is not "a document with no
  # schemas" -- it is the check having nothing to measure.
  unmeasured "cleat build produced no schema sidecar at $SIDECAR"
fi
echo "    sidecar: $(wc -c <"$SIDECAR") bytes"

# --- 2. Emit the document through the real handler. -------------------------
echo "==> emitting the document from the real handler"
if ! CLEAT_OPENAPI_SCHEMA_SIDECAR="$SIDECAR" \
     CLEAT_OPENAPI_DOC_OUT="$WORK/openapi.json" \
     go test ./cmd/cleat-worker/ \
       -run TestEmitOpenAPIDocumentForTheGeneratedClientCheck -count=1 >"$WORK/emit.log" 2>&1; then
  cat "$WORK/emit.log" >&2
  unmeasured "the document-emitting test failed"
fi
if [[ ! -s "$WORK/openapi.json" ]]; then
  unmeasured "the handler emitted no document"
fi
echo "    document: $(wc -c <"$WORK/openapi.json") bytes"

# --- 3. Generate the client. ------------------------------------------------
echo "==> openapi-typescript@$OPENAPI_TS_VERSION"
if ! npx --yes "openapi-typescript@$OPENAPI_TS_VERSION" \
       "$WORK/openapi.json" -o "$WORK/api.d.ts" >"$WORK/gen.log" 2>&1; then
  cat "$WORK/gen.log" >&2
  unmeasured "openapi-typescript failed"
fi
if [[ ! -s "$WORK/api.d.ts" ]]; then
  unmeasured "openapi-typescript produced no output"
fi

# --- 4. Compile the fixtures. ----------------------------------------------
cp scripts/openapi-client-check/*.ts scripts/openapi-client-check/tsconfig.*.json "$WORK/"

# Every fixture must be named by some tsconfig, and every tsconfig must be
# named by a compile call below -- in that direction too, because a config
# added without an invocation is copied to $WORK and never used, which looks
# exactly as wired as one that is. Set comparison, not a count: the question is
# "is anything missing", and a count of a growing set cannot answer it. A
# failure here is the CHECK's, not the document's -- that is what exit 2 is for.
#
# A helper module IMPORTED by a listed fixture is compiled through the import
# and need not be listed; if you ever add one, name that exception here.
for f in scripts/openapi-client-check/*.ts; do
  b="$(basename "$f")"
  grep -qF "\"$b\"" scripts/openapi-client-check/tsconfig.*.json ||
    unmeasured "fixture $b is not named by any tsconfig under scripts/openapi-client-check/"
done
for c in scripts/openapi-client-check/tsconfig.*.json; do
  b="$(basename "$c")"
  # Anchored to the invocation lines, so a config named in a comment does not
  # count as wired. The loose form would pass on this script's own `cp` glob.
  # awk rather than `grep ... | grep -q`: under `set -o pipefail` a `grep -q`
  # that matches early closes the pipe, the writer dies of SIGPIPE, and the
  # pipeline reports 141 -- measured on a 200k-line input, and silent only
  # because this file is short today.
  awk -v b="$b" '
    $1 == "check_positive" || $1 == "check_negative" { if (index($0, b)) found = 1 }
    END { exit(found ? 0 : 1) }
  ' scripts/run-openapi-client-check.sh ||
    unmeasured "tsconfig $b is named by no compile call in this script"
done

# tsc's exit code alone cannot separate "the types rejected this" from "tsc
# could not run", so the output is read for a type error rather than the status
# being trusted on its own. Measured: tsc exits 2 on TS2322, which is also the
# status some tooling failures produce.
#
# AND THE CODE RANGE IS LOAD-BEARING, not decoration. A first version matched a
# bare 'error TS' -- which is also what a CONFIGURATION error looks like. With
# the tsconfig accidentally not copied into the work directory, tsc emitted
# TS5058 ("the specified path does not exist"), the classifier called it a type
# error, and the script reported a broken check as a finding about the
# document. Semantic diagnostics are TS1xxx/TS2xxx; TS5xxx is the compiler
# telling you it could not set itself up. Matching only the former keeps
# "tsc could not run" (exit 2) apart from "the types rejected this" (exit 1).
compile() { # <name> <tsconfig> -> "ok" | "typeerror" | "toolerror"
  local out="$WORK/$1.out"
  if npx --yes --package "typescript@$TYPESCRIPT_VERSION" tsc -p "$WORK/$2" >"$out" 2>&1; then
    echo ok
  elif grep -qE 'error TS[12][0-9]{3}' "$out"; then
    echo typeerror
  else
    echo toolerror
  fi
}

# check_positive <label> <tsconfig> <route> -- the generated types accept a call
# the endpoint accepts. A client that refuses everything satisfies the negative
# control and is useless, which is what this case separates.
check_positive() { # <label> <tsconfig> <route>
  local label="$1" cfg="$2" route="$3" out
  out="$(compile "$label" "$cfg")"
  case "$out" in
    ok) echo "    ok" ;;
    typeerror)
      echo "FAIL: the generated types reject a call the endpoint accepts, for $route:" >&2
      cat "$WORK/$label.out" >&2
      failures=$((failures + 1))
      ;;
    *) cat "$WORK/$label.out" >&2; unmeasured "tsc could not run for the $label fixture" ;;
  esac
}

# check_negative <label> <tsconfig> <route> [required-field] -- the types REFUSE
# a misspelled required field, and, when a field is named, refuse it FOR THAT
# REASON.
#
# The status alone cannot say why a refusal happened. Measured: deleting the
# signal operation from the document makes signal-misspelled.ts fail with
# TS2339 ("Property 'post_api_workflows_by_id_signal' does not exist"), a
# semantic diagnostic the status classifier reads as a satisfied negative
# control over a document that does not contain the route. So the message must
# name the field the fixture misspells.
#
# The start family passes NO field and stays status-only, because this change's
# contract forecloses changing what the script asserts for the start route. Its
# refusal already names userID (measured TS2322 "Property 'userID' is
# missing"), so the assertion would be outcome-preserving today -- but "today"
# is the reason it is left to a change that is allowed to make it.
check_negative() { # <label> <tsconfig> <route> [required-field]
  local label="$1" cfg="$2" route="$3" field="${4:-}" out
  out="$(compile "$label" "$cfg")"
  case "$out" in
    typeerror)
      # grep -qF: the field is a FIXED string, not a pattern.
      if [[ -z "$field" ]]; then
        echo "    ok (rejected, as required)"
      elif grep -qF "$field" "$WORK/$label.out"; then
        echo "    ok (rejected on $field, as required)"
      else
        echo "FAIL: the $label fixture was refused, but not on $field, so it did not test" >&2
        echo "  what it names (route: $route). The refusal was:" >&2
        cat "$WORK/$label.out" >&2
        failures=$((failures + 1))
      fi
      ;;
    ok)
      echo "FAIL: a client generated from this document ACCEPTS a misspelled required field" >&2
      echo "  (${field:-required field}) on $route. The document's types do not constrain the call," >&2
      echo "  so a client generated from it cannot catch the error the acceptance is about." >&2
      failures=$((failures + 1))
      ;;
    *) cat "$WORK/$label.out" >&2; unmeasured "tsc could not run for the $label fixture" ;;
  esac
}

# ONE CONFIG PER FAMILY, and that is mandatory rather than tidy. Measured: with
# the start negative and a CORRECT signal fixture in one config, tsc exits 2 on
# the start file, the classifier says "typeerror", and the script reports "ok
# (rejected, as required)" while the signal fixture compiled cleanly -- the new
# case is never tested and the check is green. A shared config is a check that
# measures the case it was extended to cover only when it already fails.
echo "==> tsc: POST /api/workflows/{name}/start -- a correct call must COMPILE"
check_positive positive tsconfig.positive.json "POST /api/workflows/{name}/start"

echo "==> tsc: POST /api/workflows/{name}/start -- a misspelled required field must FAIL"
check_negative negative tsconfig.negative.json "POST /api/workflows/{name}/start"

echo "==> tsc: POST /api/workflows/{id}/signal -- a correct call must COMPILE"
check_positive signal-positive tsconfig.signal-positive.json "POST /api/workflows/{id}/signal"

echo "==> tsc: POST /api/workflows/{id}/signal -- a misspelled required field must FAIL"
check_negative signal-negative tsconfig.signal-negative.json "POST /api/workflows/{id}/signal" signal_name

echo
if (( failures > 0 )); then
  echo "FAILED: $failures finding(s) about the document."
  exit 1
fi
echo "OK: the document supports a typed client, and the negative control was refused."
exit 0
