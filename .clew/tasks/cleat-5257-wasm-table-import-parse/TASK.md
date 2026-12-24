cleat#5257: read a table import descriptor's limits minimum in readImportModuleNames

Read cleat#5257, finding S6 in `.coord-notes/clew-dogfood-coordinator/hostile-review-2026-12-21/FINDINGS.md` (hostile review, 2026-12-24), and the code at your base.

`wasm/metadata.go:887-899` (`readImportModuleNames`, `case 1: // table`) skips the reftype byte, then reads the limits **flags** and optional maximum but never consumes the required limits **minimum**. The correct readers are `wasm/scan_strict.go:157-195` (`StrictImportList`), `wasm/metadata.go:692-699` (`skipImportDesc`) and `wasm/memory.go` (`CountMemories`); cleat#4975's comment that all readers are consistent is not true for this site. A legal module importing `env.__indirect_function_table` (`01 70 00 01`) followed by any import is misparsed (`corrupt WASM import ...`), so `hasComponentModelImports` returns false and `DetectLanguage`'s component-import fallback is defeated (silent fallback to the `go` default). Pre-existing and low severity.

What to do: make the table case consume reftype → limits flags → minimum → optional maximum (rejecting truncated/unsupported flags) exactly as `StrictImportList` does (or share its helper); add tests importing a table followed by another import and the truncated/unsupported cases; keep existing metadata tests green. `changelog.d/` only if the repo's rules ask. Run the wasm tests, `go vet ./...`, and the tree-scanning guards before the first push; mutations per changed rule, restored by content.

Not in scope: the other hostile-review findings, broader wasm metadata refactors.
PR: READY; `Closes #5257`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; trailers contiguous and last; merge by the agent; never merge on red.
