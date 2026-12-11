cleat: the Tier 1 verdict must retry a required job row that has not appeared yet, not call it UNMEASURED

**Scope, first line: `scripts/tier1-verdict.py` and its own `--self-test`. No workflow file (`.github/workflows/` is out), no engine, no production code.**

## Why this task exists — MEASURED, and it is breaking the develop merge queue now

On 2026-12-11 the merge group for PR #4951 failed Tier 1 Gate twice (runs `48869427869` at 20:30:02Z and `48870423090` at 20:35:35Z). The log in both:

```
Tier 1 Shard Coverage: no row (neither expanded legs nor the unexpanded job)
Tier 1 Gate: UNMEASURED (2 of 3 required checks ok; 0 failed, 1 unmeasured)
```

The row exists — it is created **after** the gate reads the jobs list. In run `48870423090` the gate job (id 150285090000) finished and failed at **20:35:41Z**; the skipped `Tier 1 Shard Coverage` job (id 150285150099) has `created_at = 20:35:42Z`, one second later. On merge_group the three matrix jobs and coverage carry a job-level `if: github.event_name != 'merge_group'`, so they are skipped and the aggregate starts within ~5 s of the run — before GitHub has materialised the skipped rows.

The script already retries (`--retries 3`, `--retry-delay 5`), but its retry predicate is

```python
retry = rc == 2 and any("not final" in l for l in lines)
```

so a **missing row** breaks out immediately instead of retrying. Result: every PR's merge group fails Tier 1 Gate, and the merge queue ejects every PR — measured on #4951, ejected 20:36:06Z, 50 s after it was added.

## For this task

1. **Retry on a missing required row too, bounded as the retries already are.** Extract the decision into a small pure function (e.g. `should_retry(rc, lines)`) and make it return True for `rc == 2` when the unmeasured reasons are "not final" rows **or** missing rows (`": no row in this run"`, `": no row (neither expanded legs nor the unexpanded job)"`). A row that never appears still ends UNMEASURED after the last attempt — that behaviour must not change (self-test case 18 asserts the verdict; add the retry decision as its own test).
2. **Do not retry a failure or a genuine success.** A `fail` verdict must not be retried, and nothing about the fold or `judge()` changes.
3. **Tests in `--self-test`.** Add cases for `should_retry`: (a) missing-row lines → True; (b) "not final" lines → True (today's behaviour); (c) a failure line → False; (d) a PASS → False. **Red-before:** with the old predicate the missing-row case fails; show it red.
4. **Exercise the real shape.** The script accepts `--jobs-json`; feed it the jobs list of run `48870423090` fetched **before** the coverage row existed (5 rows: the gate, PR edit gate, Develop push was queued, and the two unexpanded matrix rows) and show the retry predicate decides to retry; then the 6-row list (with `Tier 1 Shard Coverage`) passes on the same groups. Record both lists' row names in the body. (Do not add the 5-row JSON to the repo as a fixture if the self-test can express it; the existing fixtures are real `go test`/API shapes — a small synthetic list is fine here and lives in the self-test.)

**Do not** change the workflow, the required-group derivation, the fold, `judge()`, or the exit codes. A row absent after every retry is still UNMEASURED.

## Acceptance

- `python3 scripts/tier1-verdict.py --self-test` passes, with the new cases; the red-before is shown.
- The PR body carries: the two failing runs and timestamps, the one-second row-creation lag, the old and new predicate, and the 5-row/6-row exercise.
- No workflow file is touched. `no-changelog: CI gate` (say the policy line that decides it).

CONTRACT.md is binding and wins where this file and it disagree.
