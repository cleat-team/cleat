cleat#4193 S3c: 6 fake-dependent K1 identities, fetch stays pending, final K1 JSON state

The six K1 identities that need S3a's fakes — durable-schedule-cron, -delete-cron, -list-crons, plugin-call, plugin-call-streaming — plus the fetch decision executed (row stays pending on S3a's issue), and the final S3 state of calls.json and inventory.json with the aggregate green.

This is the S3c decomposition child of cleat-4193-s3-k1-go-python, dispatched as a leaf task after the S3 decomposition's round-3 review impasse. The coordinator amended the sibling S3a/S3b contracts on `clew/clew_state` (commit 3b572820); this contract is unchanged. Dispatch only after `cleat-4193-s3b-k1-cases-core` merges. Review artifact: `task_state/cleat-4193-s3-k1-go-python/artifacts/review-decomp-round3-ec7a32ba-*.md`.
