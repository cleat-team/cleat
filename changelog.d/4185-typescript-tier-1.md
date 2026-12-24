---
section: changed
---
- **TypeScript is a tier-1 guest language (cleat#4185).** It was tier 2 from 2026-11-17. `tiers.yaml` now names it in `tier1.languages` beside Go and Python, and the Tier 1 Gate runs the whole `tests/typescript` suite on PostgreSQL, MySQL and SQL Server in three jobs of its own, failing a run whose toolchain (Node 24, Rust with `wasm32-wasip1`, the pinned javy and esbuild) is absent rather than skipping its tests. `cleat build --target ts` no longer prints the notice that the target is tier 2, in development and not supported, which had been stale since 2026-11-17. The three `TypeScript Tier 2` required contexts keep their names and are classified tier 1.
