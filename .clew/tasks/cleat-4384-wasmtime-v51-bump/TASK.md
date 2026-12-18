cleat#4384: bump wasmtime-go and the pinned wasmtime release to v51

## Why this task exists

cleat#4384: compiling a large Go guest with `memory_init_cow` disabled aborts in Cranelift
(`MemFlagsSetOverflow`) on the pinned wasmtime-go v48 / wasmtime 48.0.10; stock wasmtime 51.0.0
already compiles it (exit 0). The fix is the wasmtime bump, and the owner has asked for it in 0.8.0.
cleat pins wasmtime-go/v48 (`go.mod`, `go.work`, Dockerfile, `wasmtime-archive.sh`) and the official
wasmtime 48.0.10 archive (`scripts/wasmtime-archive.pins`, `scripts/wasmtime-archive.sh`,
`engine/wasmtimeinc/`, Homebrew formula, release/CI references). Read cleat#4384 (and #4382 for the
COW-image background), the tree's pins and `scripts/wasmtime-archive.sh` before planning.

## For this task

- Inventory every pin and reference to wasmtime v48 / 48.0.10 / `wasmtime-go/v48` in the tree
  (go.mod/go.sum, go.work, go.wasmtime.mod, Dockerfiles, archive pins and script, vendored headers,
  packaging/Homebrew, CI/release workflows, docs/tests that cite version numbers); re-derive from
  the tree, do not trust this list.
- Move the wasmtime-go module to the v51 major (its `/v51` module path and checksums) and the
  official archive pin to a 51.x release (latest 51.0.x; verify release availability and every
  platform's digest; update `scripts/wasmtime-archive.pins`, the script's module path, vendored
  `engine/wasmtimeinc/` headers, Homebrew formula, release images and workflows). A fresh module
  tag can be negative-cached by the Go proxy: verify with `GOPROXY` if the first download 404s,
  without clearing the shared module cache.
- Fix whatever API/header differences the 51 headers bring, keeping current behaviour: default
  memory init stays COW; do not switch `memory_init_cow` off by default. Confirm the #4384 abort
  path now succeeds (a large Go guest compiled with `memory_init_cow=false`; where the repro
  requires the experimental switch, a focused test or measured command in the PR body is fine).
- Verify: build and test the affected packages and engines (`go vet`, the engine and cmd/cleat tests
  that link wasmtime; the archive script's self-test; component/python/ts/c-sharp guests where
  their toolchains are available; `scripts/check-go-toolchain-pins.py` and other repo pin guards;
  tree-scanning guards) and update docs/benchmark citations only where they would now be false.
  Report unrun checks UNMEASURED with reason (release dry-run/Homebrew workflows if they cannot
  run locally).
- Version bumps and digests must all agree across platforms; do not invent a digest. If 51.x has a
  blocking incompatibility, say so in the plan/PR body with the evidence and propose the nearest
  workable version rather than silently staying on 48.
- **Not:** enabling `memory_init_cow=false` by default or changing COW behaviour; #4382's Python
  densify work; unrelated wasmtime 52+ features; other toolchains.

## Acceptance

- `Refs #4384` (and `Closes #4384` once the bump and its evidence land) on own lines; READY PR; body
  with summary, the pin inventory and every new version/digest, #4384's repro result, verification,
  Deviations (or none), Not done; changelog fragment per repo policy; trailers contiguous and last;
  merge is by the agent.
- CONTRACT.md is binding.
