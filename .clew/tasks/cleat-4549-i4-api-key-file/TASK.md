cleat#4549 item 4: `--api-key-file` — the worker creates its key 0600 if absent, never prints it, and the compose order is documented

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/` (the flag, key loading/creation, the log line and the file-permission refusal), their tests, and the compose/quickstart documents. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It MAY run beside cleat-4549-i1 (different files); it must not run beside any open PR or task that changes `cmd/cleat-worker/`.**

## The issue and the owner's decision

**cleat#4549 item 4.** A worker started with no key prints an auto-generated one into its log; a compose stack must therefore migrate → `--generate-api-key <tenant UUID>` → worker, and every app greps the log. **The owner decided (2026-12-04):**
- `--api-key-file <path>`: file exists with a key → the worker uses it; absent → the worker generates a key **for its configured tenant**, writes it to that path **mode 0600**, and **never prints the key**.
- A file readable by group or other is **refused at startup**, naming the path.
- With the flag, the log says only that a key was created and where; **without the flag, keep today's behaviour for compatibility but document it as not for production** (the auto-generated value still appears in the log only in that legacy mode).
- `--generate-api-key <tenant UUID>` stays for admin and CI; the documented compose order becomes **migrate → worker (with `--api-key-file`)**, with the explicit-generation order kept as an alternative.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4549` (a maintainer closes it when item 1 is also in; if you know item 1 is merged, `Closes #4549`).**

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Estimate the total in the plan.**

**What to build:**
1. **The flag** with the owner's semantics exactly; READ how the key is generated today (`--generate-api-key`, the auto-generation path, `cmd/cleat-worker/config.go`'s tenant UUID validation) and reuse that generator — one generator, no second implementation.
2. **The permission refusal:** stat the file; group- or other-readable (any bit in 0o077) → fatal at startup naming the path; 0600 or stricter accepted. A test with a 0644 file (refused) and a 0600 file (accepted) — on the real file system, not mocked.
3. **The log discipline:** with the flag, the key value appears NOWHERE (grep the test's captured log for the value: zero hits); the legacy no-flag path keeps the banner and says in one line that it is not for production.
4. **Docs:** the compose recipe in the how-to/quickstart (migrate → worker with `--api-key-file`; the explicit `--generate-api-key` order as the alternative), and the `_FILE` forms in `docs/how-to/use-secrets.md` (issue item 5 rides here: `CLEAT_SECRET_MASTER_KEY_FILE` works in code but is undocumented: verify it at head and document it; if item 5 is already documented, say so).
5. **No change to `--generate-api-key`**; quote its existing tests.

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
