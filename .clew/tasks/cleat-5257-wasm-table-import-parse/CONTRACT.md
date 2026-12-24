S6 of the 0.8.0 hostile review (cleat#5257): `readImportModuleNames` (`wasm/metadata.go:887-899`) misparses a table import descriptor (never consumes the limits minimum, and does not validate the reftype), unlike `StrictImportList`/`skipImportDesc`/`CountMemories`. Pre-existing, low severity. Base: current `develop`. Owner disposition 2026-12-24: fix before RC1.

## Scope

Fix the table-import case in `readImportModuleNames` to read reftype → limits flags → minimum → optional maximum, rejecting truncated/unsupported flags; add tests (table import followed by another import; truncated/unsupported controls). Done when the metadata tests and tree guards pass and the PR is green.

**Not:** other hostile-review findings, broad wasm/metadata refactors.

## Files

`wasm/metadata.go`, its test file(s) (`wasm/*metadata*_test.go`), `wasm/scan_strict.go` only if a shared helper is the chosen shape, `changelog.d/` only if the repo's rules ask, new test files (name each in the PR body).

## Parallel wave (coordinator, 2026-12-24)

Runs with four sibling hostile-review fix tasks (#5253, #5254, #5255/#5256, #5258/#5259). Files are disjoint; coordinator resolves any union conflict. Do not edit another task's files or reformat shared files.

## Tests and safety

Run the wasm package tests, `go vet ./...`, and the tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Mutations per changed rule, red for its own reason and restored by content. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the table descriptor bytes against the WebAssembly binary format; the controls; no unrelated behaviour change.

## PR

READY; `Closes #5257`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.
