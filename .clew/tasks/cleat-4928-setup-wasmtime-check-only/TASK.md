cleat#4928: retire `cleat setup-wasmtime`'s write path — the command becomes the `--check` verification, its LTO workaround is gone on supported toolchains

**Scope, first line: `cmd/cleat/setup_wasmtime.go` and its tests, `cmd/cleat/main.go`/`init.go` help, `scripts/e2e-setup-wasmtime.sh`, README.md, docs/tutorials/quick-start.md, one changelog fragment. No workflow file, no engine.**

## Why this task exists

Owner decisions 2026-12-11: **option 2 shape — retire the write path, keep `--check`**; and **Go's two-version support policy applies — we do not keep old-toolchain workarounds.** With the Go 1.27.5 security bump (cleat#4926) the linker accepts wasmtime-go's bundled library, so the write path (copying the embedded library into a project's `.wasmtime`) fixes a failure that no longer occurs on any supported toolchain. The `--check` verification is still used and must keep working exactly: the Homebrew formula's test block runs `cleat setup-wasmtime --check --dir <testpath>` and asserts "nothing to set up", and `scripts/verify-release-cleat.sh` runs the same check as a release gate.

## For this task

1. **Retire the write path.** In `cmd/cleat/setup_wasmtime.go` remove what writes a project (the default action: `writePrepared` and its call, the `download` fetch that only the write needs). `--check` keeps its exact behaviour and exit codes: 0 when the project already links the library this cleat carries or does not depend on wasmtime-go ("nothing to set up"), 1 when it does not, 2 when the check itself cannot run. A bare `cleat setup-wasmtime` must no longer write anything: either it runs the check (and says setup is no longer needed) or it refuses with a message naming `--check` — pick what the code and help best support and say why. **Remove the `GOTOOLCHAIN=go1.27.3` hint** (old-toolchain advice).
2. **Keep the embedded library.** `--check` compares against the library a release cleat carries; do not remove the embedding unless you READ that nothing uses it. `.goreleaser.yml`, the Homebrew formula and `scripts/verify-release-cleat.sh` must keep passing unchanged; if one of them only uses the write path, STOP and name it rather than editing it.
3. **Retire the e2e's BEFORE step, keep the e2e.** `scripts/e2e-setup-wasmtime.sh` exists to prove the LTO failure; its premise is gone. Rewrite it to assert the check-only behaviour (what a supported toolchain actually does), or reduce it to the check, **keeping the file name** so `.github/workflows/ci.yml`, `verify-packaging.yml` and `full-matrix.yml` need no edit (workflow files are out of scope for this task).
4. **Docs.** `README.md` (line ~453) and `docs/tutorials/quick-start.md` currently tell a user to run `cleat setup-wasmtime` once to write the library. Replace with: supported toolchains need no setup; `cleat setup-wasmtime --check` verifies an existing archive. Say plainly that the write path existed for Go 1.27.4 and earlier, which are out of support (two-version policy).
5. **Changelog.** One fragment naming the last toolchain that needed the write path (Go 1.27.4) and the new check-only behaviour. READ `changelog.d/4926-setup-wasmtime-no-longer-required.md` first: extend it if it is still unreleased and says the same thing, otherwise add a new fragment as `changelog.d/README.md` directs.
6. **Tests.** The existing `setup_wasmtime_test.go` and `init_setup_wasmtime_hint_test.go` are rewritten for the check-only command: a test that a bare run **does not modify** a project that depends on wasmtime-go (no `.wasmtime` write, no go.mod change), and the check tests unchanged in behaviour. Red-before: the "does not modify" test fails against the old binary because it writes.

**Out of scope:** workflow files, the Homebrew formula, `scripts/verify-release-cleat.sh`, `.goreleaser.yml`, `scripts/wasmtime-archive.sh` (the checkout path `make wasmtime-archive` stays), any engine or worker code, and any support for toolchains before 1.27.4.

## Acceptance

- `go build ./...`, `go vet ./cmd/cleat`, `go test ./cmd/cleat` pass; the rewritten e2e passes.
- `cleat setup-wasmtime --check --dir <an empty temp dir>` prints "nothing to set up" and exits 0, as the Homebrew test and the release gate expect.
- Greps at your head show no instruction left to run the write path (README, quick-start, help text, init hint).
- One changelog entry naming Go 1.27.4 as the last toolchain that needed the write path.
- PR READY, `Closes #4928`. Every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
