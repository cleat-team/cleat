clew#863: a plan that names a branch other than `feature/<task id>` must not produce a second pull request

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/clew-agent/github.go`, `cmd/clew-agent/executor.go` and their tests. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It edits `cmd/clew-agent/executor.go`, so it must not run beside clew#868 (the contract-Files check, same file): those two are serial.**

## The issue

**clew#863 (MEASURED 2026-12-03, on cleat#4734/#4736).** One leaf task opened TWO pull requests: PR A on a `docs/<issue>-<topic>` branch that the plan named (opened by the implement phase), PR B on `feature/<task id>` (opened by create_pr), with PR B's head a strict superset of PR A's. Both PRs added the same file; a reader following the status link could land on the stale one. Three neighbouring tasks opened one PR each. **UNMEASURED in the issue:** which phase decides the branch name, and whether the implement phase opens a PR on any branch it pushed or only on one that is not `feature/<task id>`.

**READ the code and settle that first, then record what you found in the PR's body** (it changes which of the fix's two halves is needed):
- `taskBranch(task)` (`cmd/clew-agent/github.go` about :3986) is `"feature/" + path.Base(task.TaskPath)` — the one name the code uses.
- Branch phases are pushed by the host through `hostPushBranch(ctx, cfg, taskBranch(task), head, ...)` (`cmd/clew-agent/executor.go` about :630); the phase prompt tells the model clew-agent pushes for it and it must not run `git push`/`gh` (about :1048-1070), in host mode and in the sandbox.
- The create_pr phase finds the PR by `gh pr view <branch>` (`tail.prNumber`, `github.go` about :414) and opens one when none exists.
So the duplicate needs a path where a plan-named branch is pushed or where a PR is opened for something other than `taskBranch`. **Find it (grep the prompts for the plan's branch text, the worktree creation, and every `gh pr create`); if the code already enforces one name, say so with the grep and make the test below pin it.**

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #863` on a line of its own.** (A maintainer may add the milestone.) **Estimate the total in the plan.** This is a small agent change: if your plan exceeds 90 minutes, stop at plan review and say what you would cut.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build:**
1. **One branch decision point (the issue's option (a), recommended).** Whatever the plan, the task text or the model says, the branch a task pushes and the PR it opens is `feature/<task id>`; a plan's branch name is ignored (say in the PR where the plan text was previously consulted, if anywhere). If your READ finds the duplicate came from a different site (an implement-phase `gh pr create`), fix THAT site the same way: the agent, not the model, decides what branch exists and which PR is opened.
2. **The test that pins it.** A unit test over the agent's branch decision: a task whose plan text names `docs/…` (and one whose task text names it) yields exactly `feature/<task id>`, and the create_pr path for that branch sees one PR. If the duplicate involved a prompt, assert the prompt text no longer invites a branch of the model's own.
3. **No behaviour change for any other phase:** existing github/executor tests still pass; quote the packages and the summary line.

**Do not** close or edit the two PRs from the issue: that is a maintainer's decision (say so in "Not done").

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
