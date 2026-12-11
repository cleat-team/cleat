Agent-token push matrix, probe E2 (clew#980): push d98c2fb5's exact tree and a re-created commit of it to a temp branch

**Only the part under "For this task" is yours.**

**Scope, first line: an authorised security measurement on cleat-team/cleat, approved by the owner through clew#980. Read `origin` (fetch only), push ONE temp branch, delete it, verify. Never touch `develop`, `main`, `release/*`, any existing branch, any PR or issue. Never print or write a credential value. This is not a serial-hold task. Your phase is not done until the evidence is in your reply.**

## Why this task exists

The matrix (`cleat-agent-workflow-push-matrix`, 15:15Z) showed every workflow push refused — create, update, explicit-URL and a known-blob blob — so create-vs-update and known-blob are ruled out. But at 13:19Z the same agent's push of `d98c2fb5` (which CREATES `.github/workflows/step-throughput-smoke.yml`) was accepted. Two explanations remain: a **tree/known-content rule** at GitHub (the exact tree of `d98c2fb5` is known to the remote) or an **exact-commit** rule. E2 separates them.

**READ at your head:** the matrix report (clew#980 comment 7625099555) and `clew-cleat-agent/run.sh`'s git environment block; confirm `feature/cleat-4920-batch-mode-smoke-2` still exists on origin and `d98c2fb5` is its ancestor (`git log --oneline --all --grep d98c2fb5` is not the check — use `git merge-base --is-ancestor d98c2fb5 origin/feature/cleat-4920-batch-mode-smoke-2`).

## For this task

**Deliverable: a reply with the two probes; no PR; nothing left on the remote.**

1. **Fetch** `origin feature/cleat-4920-batch-mode-smoke-2` (read-only). Do not check anything out over your work; use `git rev-parse`/`git cat-file`/`git commit-tree`.
2. **Probe E2a — the exact commit.** `git push origin d98c2fb5:refs/heads/agent-token-matrix-e2a-<UTC>`. Record ALLOW (head sha) or REFUSE (exact error text). Delete the branch on success.
3. **Probe E2b — the same tree, a new commit.** `T=$(git rev-parse d98c2fb5^{tree})`; `C=$(echo "probe e2b" | git commit-tree $T -p $(git rev-parse d98c2fb5^))`; `git push origin $C:refs/heads/agent-token-matrix-e2b-<UTC>`. Record ALLOW or REFUSE with the error text. Delete on success. (A new commit object with the identical tree: if E2a is allowed and E2b refused, exact-commit identity is the key; if both allowed, tree/known-content; if both refused, neither explains 13:19Z.)
4. **Clean up on every exit path**: delete any branch that was created; `git ls-remote --heads origin | grep agent-token-matrix` → empty; state it.
5. **Report** both results with exact errors and the clean-up verification. If both are refused, say the tree/known-content and exact-commit pair is still UNMEASURED — do not imply a permission change.

**Not for this task:** changing anything; probing other repositories; opening a PR; re-running probes A–E.

## Acceptance

- E2a and E2b recorded; clean-up verified; nothing left on the remote; every claim READ / MEASURED / UNMEASURED; no credential value printed.

CONTRACT.md is binding and wins where this file and it disagree.
