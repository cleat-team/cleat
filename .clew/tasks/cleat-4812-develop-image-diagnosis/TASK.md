cleat#4812/#4689 (diagnosis): the two develop-image publish failures have different roots — name each, and whether any code change is owed

**Only the part under "For this task" is yours.**

**Read-only task: you make NO branch and NO pull request. Your result IS the deliverable.** It touches no file.

## Why this task exists

Two `develop-image` issues are open: **#4689** (develop, `891418e4`) and **#4812** (release/v0.7.0, `723e2640`). Someone must say whether they share a cause and whether a fix is owed, before a task is written.

## For this task

**Deliverable: a written verdict in your result, every claim READ or UNMEASURED.** No branch, no PR.

1. **#4689**: read run `46674348013`'s failed job log ("Build and push cleat-worker image"). What I have already seen (verify it): the build failed on `mirror.gcr.io` answering **429 Too Many Requests** for golang base blobs, i.e. registry throttling during the build, before any push. Say whether a rerun would publish the tag, whether the tag exists now (`docker buildx imagetools inspect`), and whether any change is owed (a retry/backoff would live in `.github/workflows/`, which needs an owner push; say so).
2. **#4812**: read run `47823560932`. **One pre-read is that the job "Verify the commit being published landed through develop or a pull request" refused `723e2640` because it is not an ancestor of develop and did not land through a merged PR into the release branch — by design. Treat that as a hypothesis: confirm it from the log, quote the refusal, and correct it if the log says otherwise.** Say whether the recovery (`gh workflow run develop-image.yml --ref release/v0.7.0`) publishes the current head, whether `rc-723e2640…` exists (it should not), and whether #4812 is a defect at all or a correct refusal whose notification is working.
3. **Answer both questions the plan asks**: do the two share a cause (I believe they do not — one is a throttle, the other a landed-sha refusal)? Is any code change owed, and if so where does it live (and does it need an owner push of a workflow)?

**Not for this task:** changing anything, closing the issues, re-running a workflow, or pinning any image.

## Acceptance

- Each issue gets its root cause with the log line quoted, a rerun/recovery verdict, and a "code change owed: yes/no, in <file>, owner-pushed: yes/no".
- Every claim READ or UNMEASURED; no file changed; no branch.

CONTRACT.md is binding and wins where this file and it disagree.
