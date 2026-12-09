cleat#4685: a change to a public SDK signature compiles the ports that use it before it merges — a broken signature fails the guard, and the guard's removal is the mutant

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds `scripts/check-ports-compile.sh` (a guard script) and its self-test, a README/Makefile entry for running it, and prepares one step in `.github/workflows/ci.yml` (the owner-push lane — the step itself may not be pushable; see below). It edits no SDK source. It must not run beside another task or pull request that changes those files or the `.github/workflows/` file: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4685: `cleat-team/cleat`'s public SDK surfaces (`cleat/` Go, `python-sdk/cleat_sdk/`, `crates/cleat-sdk/`, `crates/cleat-java/`, `packages/cleat-ts/`, `packages/cleat-csharp/`) are consumed by the **separate** `cleat-team/cleat-ports` repo, and **nothing in cleat's CI builds the ports**: `ci.yml`'s only mention is a comment at `:126` ("cleat-ports solves exactly this with a `ports-gate` job"), the ecosystem jobs (`ecosystem-ci.yml:59/81/97`) build the SDKs in-repo, and `ecosystem-ci.yml` has no `merge_group` trigger. So a public signature can change and every port that uses it breaks only after merge. `ci.yml` already runs on `merge_group` (`:72`) and has no `paths:` filter, so a step inside it needs its own changed-path check (the Go SDK is `cleat/**`; the other surfaces by their trees).

**Read at your head, and quote what you find:** the comment at `ci.yml:126` and its context; `ci.yml`'s triggers and job structure (which required job a step fits, and the changed-path guards other steps already use); `ecosystem-ci.yml`'s jobs and triggers; the SDK trees' public entry points; and **`cleat-team/cleat-ports`** — its layout, how it depends on cleat (a `replace`? a version pin?), and whether cleat's CI token can read it (public or private).

## For this task

**Deliverable: the guard script and its proof; the CI step prepared; READY with a PR if the workflow push is allowed, otherwise the stop-and-report shape (proven twice on this repo).**

1. **The script** (`scripts/check-ports-compile.sh`): given a base and a head, it decides whether a **public SDK surface** changed (the Go SDK tree `cleat/**` at least; name the other surfaces and whether they are covered in v1), and when one did, checks out `cleat-team/cleat-ports` at its default branch, points it at the head under test (the mechanism you find: a `replace` or a module edit), and **builds it** (`go build ./...` or the repo's own build command — quote what the ports repo's CI runs). Exit codes: 0 = nothing to check or the ports build; 1 = the ports do not compile against this head; 2 = UNMEASURED (the ports repo could not be fetched) — the same fail-closed convention the other scripts in `scripts/` use (say which you followed).
2. **The proof, as the owner asked: a deliberately broken signature in a port that uses it fails the guard.** Break one public signature in a scratch worktree (e.g. rename a Go SDK function the ports call), run the script, show it **red naming the compile error**; revert. Then the **mutant**: remove the guard's invocation (the workflow step or the script call) → the same broken head reports green; show that too. If the ports repo cannot be fetched in this environment, say UNMEASURED for the build and still deliver the script + self-test with a stub ports checkout; do not fake a green.
3. **The self-test:** the script's changed-path decision, its exit codes and its fail-closed path, runnable without the network (a stub ports tree), registered where `scripts/`' self-tests are run.
4. **The CI step, with the honest lane:** add the step to the required job in `ci.yml` (or a new job that reports on `pull_request` **and** `merge_group`). **The session's PAT has never pushed `.github/workflows/`** — every workflow change this cycle came from the owner's clone. Make the whole change, commit, attempt the push. If it succeeds, open the PR READY (`Refs #4685`, body "Closes nothing.") and report its number. **If refused, stop: leave the branch and commit untouched and report the branch, the full sha, the exact refused command, and the PR you would have opened.** If the ports repo is private, say what token scope the job needs so the owner wires it with the step.

**Not for this task:** changing any SDK signature; the ports repo itself; a ports-side CI change; other languages' guards beyond what the script covers in v1 (name them as follow-ups); any migration.

## Acceptance

- The script distinguishes changed-surface/no-change/red/unmeasured with the fail-closed convention; the broken-signature proof and the guard-removal mutant are shown (or UNMEASURED with what would measure it); the self-test runs offline; the CI step is prepared and its push outcome stated exactly.
- `bash -n`, `shellcheck` (if the repo runs it), the self-test.
- What the task asks for is built, or the PR/result says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
