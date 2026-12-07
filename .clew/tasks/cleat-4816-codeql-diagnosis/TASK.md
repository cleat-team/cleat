cleat#4816 (diagnosis): decide whether CodeQL alert #20 in engine/mysql_store.go:1153 is a real SQL injection or a false positive, and say exactly why

**Only the part under "For this task" is yours.**

**Read-only task: you make NO branch and NO pull request. Your result IS the deliverable.** It touches no file, so it may run beside anything.

## Why this task exists

`develop` carries an open **high** CodeQL alert, `go/sql-injection`, at `engine/mysql_store.go:1153` ("Database query built from user-controlled sources"), created 2026-10-03. It makes the `CodeQL` check fail on any large PR (it was red on the 0.7.0 release cut #4811/#4814/#4815 whose diffs touch no `engine/` file). Before anyone fixes or dismisses it, someone must decide what it is: a real injection or a false positive. The fix's scope depends on that answer.

## For this task

**Deliverable: a written verdict in your result, with every claim labelled READ or UNMEASURED.** No branch, no PR.

1. **Read the alert**: `gh api repos/cleat-team/cleat/code-scanning/alerts/20` and its `most_recent_instance` (the exact line and message). **If the API answers 403 (the token lacks security-events read), report UNMEASURED and say so — do not guess the alert's contents.** The public `CodeQL` check's failure summary on the PRs named below also carries the alert's path, line and message, if you can read it.
2. **Read the code**, not just the line: `engine/mysql_store.go` around :1153 — the query it builds, the function's callers, and where each interpolation's value comes from (a caller parameter, a table/column name from a fixed set, a tenant id, a user value). Follow each user-controlled candidate to its source, or show that it cannot be user-controlled.
3. **Decide, with the evidence:**
   - **real injection**: name the value, the path from the user to the query, the minimal fix shape (what to parameterise or allowlist) — but do NOT implement it here;
   - **false positive**: name why the value cannot reach the query as a user value (a fixed set, an earlier validation, a constant), and say whether `CodeQL` will keep flagging it until dismissed, and what the dismissal reason should say;
   - **undetermined**: say which fact you could not establish and what would settle it.
4. **Say whether a dismissal needs a code change or only a recorded reason**, and whether the alert would reappear on the next analysis.

**Not for this task:** changing any file, dismissing the alert yourself, the Dependabot `ws` alerts (#128/#129 have their own task), or the CodeQL check's configuration.

## Acceptance

- The verdict names the exact value(s), the path (or the proof it cannot be user-controlled), and the recommended action (fix shape or dismissal text).
- Every behavioural claim carries READ or UNMEASURED.
- No file is changed and no branch is created; state that in the result.

CONTRACT.md is binding and wins where this file and it disagree.
