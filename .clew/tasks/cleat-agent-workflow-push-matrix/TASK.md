Agent-token workflow-push matrix for the cleat agent (clew#980): which transport allows a workflow file, create vs update, on a throwaway branch

**Only the part under "For this task" is yours.**

**Scope, first line: an authorised security measurement on cleat-team/cleat, requested by the owner through clew#980. One throwaway branch (`agent-token-matrix-<UTC>`), one new workflow file, one update of an existing workflow file — pushed, recorded, and the branch DELETED. Never touch `develop`, `main`, `release/*`, any existing branch, any PR, any issue or label. Never print a credential value (see Safety). This is not a serial-hold task. Your phase is not done until the evidence is in your reply.**

## Why this task exists

Same agent, same repo, ~65 minutes apart: at 13:19Z the agent's own `git push` carried a commit that CREATED `.github/workflows/step-throughput-smoke.yml` and succeeded; at 14:24Z a push that UPDATED `.github/workflows/tier1-gate.yml` was refused ("refusing to allow a Personal Access Token to create or update workflow … without workflow scope"), and a second task's update was refused the same way. The Keychain item was not re-issued. `run.sh` forces the agent's git to HTTPS with its token (GIT_SSH_COMMAND=false, `url.https://github.com/.insteadOf`, a credential helper answering `username=x-access-token` + `password=$GH_TOKEN`), so the transport is the same; the open variables are CREATE vs UPDATE and the token's exact kind/permission.

**READ at your head, and quote:** `clew-cleat-agent/run.sh`'s "set the owner's GitHub access aside" block; the 13:19Z push in the task `cleat-4920-batch-mode-smoke-2` transcript; clew#980's two comments.

## For this task

**Deliverable: a reply with the matrix; no PR, no branch left behind.**

1. **Probe A — create a new workflow file.** Branch `agent-token-matrix-<UTC>` from `origin/develop`; add `.github/workflows/token-matrix-probe.yml` (name + `on: workflow_dispatch` + `permissions: {}` + a one-line echo). `git push -u origin <branch>`. Record ALLOW (with the new head sha) or REFUSE (exact error text).
2. **Probe B — update an existing workflow file.** On the same branch, append one comment line to `.github/workflows/ci.yml`, commit, `git push`. Record ALLOW or REFUSE and the error text. This is the #4766 shape.
3. **Probe C — explicit HTTPS URL.** Revert B, then push the create commit with `git push "https://x-access-token:${GH_TOKEN}@github.com/cleat-team/cleat.git" HEAD:refs/heads/<branch>`. The value is expanded by the shell, never echoed and never written; do not use `set -x`. Record ALLOW or REFUSE.
4. **Probe D — SSH reachability only.** `GIT_SSH_COMMAND=ssh git ls-remote ssh://git@github.com/cleat-team/cleat.git` (do not push over ssh; no key is expected). Record REACHABLE or the exact refusal, and whether the `url.https://github.com/.insteadOf` rules rewrote the URL (show with `GIT_TRACE=0 git ls-remote` on an already-https URL — or state the rewrite made this probe UNMEASURED, with the config line as evidence).
5. **Token kind, without the value:** `case "$GH_TOKEN" in ghp_*) K=classic ;; github_pat_*) K=fine-grained ;; gho_*) K=oauth ;; *) K=unknown ;; esac; echo "$K"`. Report the KIND only. Never print any part of the value.
6. **Clean up on every exit path**: `git push origin --delete <branch>` (and the branch of any probe that succeeded); verify with `git ls-remote --heads origin | grep agent-token-matrix` → empty. State it in the reply.
7. **Report** the matrix as a comment on clew#980 if the token can post comments (it may not — then the reply carries it): each probe's ALLOW/REFUSE with the exact error text, the token KIND, and the effective `git config --get-all url.*.insteadof` lines as the agent env sees them.

**Not for this task:** any change to run.sh, tokens, rulesets or workflows that lands anywhere; pushing to any non-throwaway ref; opening a PR.

## Acceptance

- Probes A–D recorded with exact errors; token KIND; clean-up verified; nothing left on the remote; every claim READ / MEASURED / UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
