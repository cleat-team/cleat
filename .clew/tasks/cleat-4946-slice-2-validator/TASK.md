cleat#4946 slice 2: the validator library and `cleat capability-check` for core modules

**Scope, first line: a validator package and the `capability-check` CLI over core-module `.wasm` inputs. No component reader (that is slice 5), no admission, no server change.**

## Why this task exists

Slice 2 of the five-slice decomposition in `docs/design/tier-capabilities.md` (§14). It depends on slice 1 (merged as `c0eee39e`: `contract/` package, registry, served route, closure guards). **READ §9 (the validation contract) and §14's slice-2 bullet at your head** — they are the specification. The owner decided O1/O2/O5: every workflow-facing id is mandatory; limits are notices; **WASI imports are a notice in v1**, not a finding.

## For this task

1. **A validator library** that, given a workflow artefact and a target advertisement, derives the required call set and judges it:
   - **Inputs (§9.1):** the `.wasm`; the target — `--deployment-tier <file>` (file form) or `--worker-url <base>` (served form); the embedded registry (`--registry <file>` for tests); the known tier advertisements embedded (`--known-deployment-tiers <dir>` for tests). The credential comes from the environment, is never echoed or written to the report; reuse whatever `cleat deploy` uses (READ it).
   - **Deriving the required set (§9.4):** check `cleat.metadata`'s `abi_version` first (newer than the registry → exit 2); parse the **core** import section directly (never `NeededEnvImports`, whose nil means "register everything"); an empty import section means "requires nothing"; a parse error is exit 2. A **component** input exits 2 with "component import listing not implemented; required set unknown" until slice 5.
   - **The several import rules of §9.3:** `env.<export>` → requires `call.<name>`; `env.abort`, `teavm.*` → notice `support-import`; `wasi_snapshot_preview1.*` → notice `wasi-import` (O5: notice, never a finding); any other module/name → `not-in-registry`.
   - **Findings (§9.6) with their combination rules:** `tier-lacks-capability`, `no-tier-implements` ((b) subsumes (a)), `disabled-by-deployment` (served form, names its source), `not-in-registry`, `invalid-tier-set`; a finding is reported once per id with each import under it.
   - **Exit codes (§9.7):** 0 all required ids present; 1 any finding; 2 could-not-establish, printing `UNMEASURED:` plus "a failure of the check, not a finding about the workflow". A usage error is 2. No result of a check that did not run is 0.
2. **`cleat capability-check`** (O4 name) with the text report (§9.8's order: preconditions, one line per required id, findings, notices, verdict) and `--json` printing the declared schema in §9.8, **pinned by tests** (field names, `exit`, `verdict`, `preconditions`, `findings`, `notices`).
3. **Tests:** a workflow importing an id the target does not advertise exits 1 with `tier-lacks-capability`; an id no known tier has gives `no-tier-implements` alone; a `not-in-registry` import; an unreadable/garbage `.wasm` exits 2, never 0 or 1; a component input exits 2; the `--json` schema matches; the text report's preconditions appear beside every verdict.

## Acceptance

- All the above with red-before/green shown (the parent tree has no `capability-check`).
- `go build`, `go vet`, `go test` for the packages touched; the repo's tree-scanning guards.
- One changelog fragment (a new operator-facing command).
- If a `.github/workflows` change is genuinely needed, STOP and report it.

CONTRACT.md is binding and wins where this file and it disagree.
