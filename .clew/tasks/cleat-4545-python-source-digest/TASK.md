cleat#4545: a Python build stamps a source digest, and a redeploy of the same version with the same digest is a no-op instead of a 409

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat/build_python.go`, the deploy/register path that refuses to replace a version's bytes while runs are open (find it: `grep -rn 'refusing to replace the WASM' .`), their tests, and the docs next to that refusal. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It edits files the 4518-series and the python build parity task touch: it must not run beside cleat-4549-i1 (same `build_python.go`) — serial.**

## The issue and the owner's decision

**cleat#4545 (MEASURED on release/v0.6.0).** Python builds are not reproducible (componentize-py: five builds of unchanged source gave five SHA-256s), so a redeploy of an unchanged workflow fails with a 409 while any run is open on the version. Every app then grows its own source-stamp workaround. **The owner decided (2026-12-04, posted on the issue): BOTH proposals, proposal 2 FIRST:**
1. Stamp a **source digest** (staged files + SDK version + toolchain version) into the module metadata; deploy treats "same version, different bytes, SAME digest" as a **no-op** instead of the 409. This is the guarantee.
2. Then **attempt a reproducible build** (pin `SOURCE_DATE_EPOCH`, `PYTHONHASHSEED=0`, sorted inputs, a fixed build directory); a reproducible build also makes `cleat lock`/provenance meaningful. If some nondeterminism cannot be pinned, say so with the measurement and keep (1) as the guarantee.
3. Until both land, the docs say plainly that a Python rebuild always counts as changed (`-force` or a higher version).

## What exists today (READ at your head; say in the PR what differs)

- `cmd/cleat/build_python.go`: the builder; its header quotes the five-build measurement; the sidecar block writes `<wasm>.schema.json`.
- The refusal: the exact message "refusing to replace the WASM of workflow ... the bytes differ ... run(s) are still open" — find its site; that is where "(same version, same digest) = no-op" lands.
- The module metadata mechanism in use (custom sections? a sidecar?) — READ what `cleat build` already stamps and extend it rather than inventing a second place.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4545` on a line of its own.** **Estimate the total in the plan.** If p1's experiments run long, ship p2 + docs and record p1 as Not done with what you tried (never ship neither: p2 is the guarantee).

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order:**
1. **The digest stamp (p2).** At build time compute a digest over the staged source files (sorted, content hashes), the SDK version and the toolchain version (componentize-py + Python); write it into the module metadata (wherever `cleat build` already writes machine-readable build facts) and surface it where deploy reads it.
2. **The deploy no-op.** At the refusal site: same version, bytes differ, **digest equal** → do NOT refuse; record the redeploy as a no-op (say in the response/log what it did) and keep the deployed bytes. Bytes differ AND digest differs (or either side lacks a digest: UNMEASURED) → today's 409 stands. Tests: equal-digest no-op (known-positive), different-digest refusal (unchanged behaviour), missing-digest refusal.
3. **The reproducible attempt (p1).** Try the pins the owner named, one at a time, MEASURED: build the same fixture N≥3 times per knob and record every SHA-256; a build that becomes byte-identical keeps the knob; a knob that cannot pin the output is reported with its measurement and NOT faked. The PR says which combination (if any) is reproducible.
4. **Docs.** Next to the redeploy refusal: Python rebuilds count as changed (`-force` or a higher version) UNTIL this ships; after this PR, same-digest redeploys are no-ops; the reproducible status (or its absence, MEASURED) is stated. One `changelog.d/` fragment.
5. **No behaviour change for Go or any other target**; quote the existing tests.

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
