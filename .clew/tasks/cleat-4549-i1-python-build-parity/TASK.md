cleat#4549 item 1: the Go CLI's Python stamping and `python -m cleat_sdk.build` both stay, bound by a parity test on one fixture

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat/build_python.go` (the metadata/schema stamping half only), `python-sdk/cleat_sdk/build.py` (or wherever `python -m cleat_sdk.build` lives), the parity test and its fixture, one document. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It edits `build_python.go`, so it must not run beside cleat-4545 (same file) — serial; and it must not run beside cleat-4549-i4 (`cmd/cleat-worker`) — different files, may run together.**

## The issue and the owner's decision

**cleat#4549 item 1.** Today only `cleat build --target python` stamps the metadata and writes `<wasm>.schema.json`, so a Python project needs a Go toolchain (~13 s compile, a 381 MB builder image) just to finish a build. **The owner decided (2026-12-04): keep BOTH implementations — the Go CLI's and a Python one (`python -m cleat_sdk.build`) — and BIND them with a parity test: both run on the SAME fixture and must produce identical metadata and an identical `<wasm>.schema.json`.** The parity test is the binding: neither side may drift silently. A Python project then needs no Go toolchain.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4549` on a line of its own IF item 4 also lands by then; otherwise `Refs #4549` and say why** (a maintainer closes the issue when both items are in).

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Estimate the total in the plan.**

**What to build:**
1. **READ the Go stamping half** (`build_python.go`, the sidecar block after "Wrote"): the exact metadata fields, their order and encoding, and the schema JSON shape. The Python implementation must reproduce them byte-for-byte on the fixture, not "equivalently".
2. **The Python entry point:** `python -m cleat_sdk.build` performing exactly that metadata + schema stamping (no componentize call: that stays `python-sdk/scripts/build_wasm.py`). `python-sdk/`'s own packaging/tests are its home.
3. **The parity test:** one fixture (a small Python workflow source with a known entry) built by BOTH paths; the test asserts the metadata bytes are IDENTICAL and `<wasm>.schema.json` is IDENTICAL. Where the test runs (Go test invoking the Python module, or a script under `scripts/` wired into CI): prefer the Go test (the repo's pattern for cross-language guards is one test that shells out; READ an existing cross-language guard first). The parity test must FAIL if either side drifts — a mutant on each side proves it.
4. **A document** (the Python SDK README or the build how-to): the two paths, the parity guarantee, and that a Python project needs no Go toolchain.
5. **No change to the Go CLI's output** on the fixture (byte-identical before/after, shown); quote the existing tests.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
