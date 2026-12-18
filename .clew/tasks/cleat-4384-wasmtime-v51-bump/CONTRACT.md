# Contract: cleat#4384 — bump wasmtime-go and the pinned wasmtime release to v51

serial-after: cleat-4181-ts-tier1-all-dialects-ci

The base is current `develop`. The PR targets `develop`. Read cleat#4384 (and #4382 for the COW
background), `scripts/wasmtime-archive.sh` and `.pins`, the vendored headers, go.mod/go.work/go.wasmtime.mod,
Dockerfiles, packaging and CI references before planning.

## Scope

- Move wasmtime-go from v48 to the v51 major (module path/checksums) and the official wasmtime archive pin to
  51.x (latest available 51.0.x, verified digests for all four platforms); update every pin and reference
  derived from the tree: go.mod/go.sum (root, cleat, benchmarks/workflows as needed), go.work,
  go.wasmtime.mod, Dockerfile(s), scripts/wasmtime-archive.sh + .pins, engine/wasmtimeinc/, Homebrew formula,
  release/CI workflows, cmd/cleat setup/embed and docs/tests citing v48.
- Fix 51 API/header differences without changing behaviour; default memory init stays COW. Confirm #4384's
  repro (large Go guest with memory_init_cow=false compiles/instantiates) on the new pin with evidence.
- Run the pin/release guards, archive script self-test, affected Go tests and guest toolchain checks the
  machine supports; report UNMEASURED with reason. Do not invent digests; no cache clearing without
  announcement.
- **Not:** COW default change, #4382 densify, wasmtime 52+, other toolchains.

## Files

`go.mod`, `go.sum`, `go.work`, `go.wasmtime.mod`, `Dockerfile`, `scripts/wasmtime-archive.sh`, `scripts/wasmtime-archive.pins`, `engine/wasmtimeinc/`, `engine/`, `cmd/cleat/`, `cleat/`, `benchmarks/workflows/`, `packaging/homebrew/Formula/cleat.rb.tmpl`, `.github/workflows/`, `docs/`, `CHANGELOG.md`.

## Tests and safety

- Run `bash scripts/wasmtime-archive.sh` self-test/verification, repo pin guards, `go vet`, affected engine and
  cmd/cleat tests, and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create;
  never print/copy credentials; check the low-disk marker before heavy work; ephemeral containers removed.
- Reviewers read: every pin matches across platforms and files; no behaviour change; the repro evidence is
  from this head; guards agree with the tree.

## Other

- `Refs #4384` on own line; `Closes nothing.` until the bump lands (then `Closes #4384`); READY PR; body with
  summary, inventory, verification, Deviations (or none), Not done; changelog per repo policy; commits end
  with trailers contiguous and last; merge is by the agent.
