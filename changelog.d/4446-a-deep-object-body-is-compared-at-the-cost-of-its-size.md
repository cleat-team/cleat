---
section: fixed
---
- **Comparing two request bodies that differ as bytes no longer costs depth × size on a deeply nested object (cleat#4446).** Each object level's canonical text was copied into its parent's, so canonicalising one body holding a 2 MiB string under 255 nested objects cost ~28 ms and ~554 MB of allocation; it now costs ~5.3 ms and ~21 MB (per canonicalisation, measured 2026-12-08 with `go test ./engine/ -run '^$' -bench CanonicalJSONOfADeepObjectNest -benchmem`). A comparison canonicalises both bodies. The canonical form is byte-identical.
