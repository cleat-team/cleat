# Contract: cleat#4928 — `setup-wasmtime` becomes check-only (the LTO write workaround is retired)

The base is current `develop`. The PR targets `develop`. **No workflow file is touched: this task must be pushable by the agent token.**

## Files

- `cmd/cleat/setup_wasmtime.go`, `cmd/cleat/setup_wasmtime_test.go`, `cmd/cleat/init_setup_wasmtime_hint_test.go`, `cmd/cleat/main.go`, `cmd/cleat/init.go`; `scripts/e2e-setup-wasmtime.sh`; `README.md`; `docs/tutorials/quick-start.md`; one `changelog.d/` fragment.
- **Not** `.github/workflows/*` (three workflows invoke the e2e; keep the e2e's file name so they need no edit), not `packaging/homebrew/*`, not `scripts/verify-release-cleat.sh`, not `.goreleaser.yml`, not `scripts/wasmtime-archive.sh`, not `engine/`, not the pin, not `deploy/`.

## The decision

- Owner 2026-12-11: **retire the write path, keep `--check`**; Go's two-version support policy means the 1.27.4-and-earlier LTO workaround is not kept.
- `--check` behaviour and exit codes are unchanged (0 set up / not using wasmtime, 1 not set up, 2 check could not run). The Homebrew test and the release gate depend on them.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- The command's tests must not write into a real project or the user's cache: use temp dirs; clean up only what you created.
- Nothing is promoted or deployed by this task.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4928` on a line of its own.** READY, not a draft.
- The body carries: what the write path did and why it is safe to remove now (the 1.27.5 measurement); what `--check` still verifies; the test that a bare run does not modify a project, with its red-before and green; the greps showing no stale instruction remains; the changelog fragment; Deviations (or "none"), Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path; no branch name here is an instruction. **Merge is by the agent.**
