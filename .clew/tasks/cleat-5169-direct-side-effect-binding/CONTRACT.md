serial-after: cleat-5164-5165-5166-expressibility

The SDK-surface half of the conformance gaps (#5169), owner-prioritised for 0.8.0. Plan-first: the public binding's name and shape are chosen in the plan.

## Scope

An additive direct `cleat_side_effect` binding on Go and Python SDKs (distinct from the composite SideEffect/side_effect), tests for it, the `side-effect` K1 conformance case file, the calls.json/inventory.json flips, and the guest arms the case needs. No engine change expected. Other-SDK parity only if trivial; otherwise Not done.

## Files

`cleat/` (Go SDK host calls + tests), `python-sdk/cleat_sdk/host_calls.py` (and tests), `tests/hostcalls/cases/side-effect.json` (new), `tests/hostcalls/calls.json`, `tests/hostcalls/inventory.json`, `tests/hostcalls/testdata/guests/go/`, `tests/hostcalls/testdata/guests/python/`, `tests/hostcalls/runner/` only if the new arm needs it (name it in the PR body), `scripts/skip-ledger.d/` and `scripts/skip-baseline.txt` only if a new conditional skip needs one, `changelog.d/` if the changelog guard asks (SDK surface is shipped code), plus SDK docs the SDKs' own guards require.

## Tests and safety

SDK tests both languages; both hostcalls legs locally as the workflow runs them and the aggregate; `go vet ./...`; the repo's tree guards; each new conditional skip carries its ledger fragment/baseline line. Mutation per rule 6.

## PR

READY; `Closes #5169`; `Refs #4193`; Summary, Verification, Deviations, Not done; trailers contiguous and last. Merge by the agent; never merge on red.
