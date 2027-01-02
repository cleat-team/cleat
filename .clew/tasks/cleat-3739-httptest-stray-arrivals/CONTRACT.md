# Contract: cleat-3739-httptest-stray-arrivals (the seven exposed cmd/cleat-worker httptest tests record and assert only their own requests)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/a_replay_resolves_its_secret_references_test.go`
- `cmd/cleat-worker/an_ambiguity_lookup_resolves_a_crash_end_to_end_test.go`
- `cmd/cleat-worker/an_idempotency_key_replay_resolves_a_crash_end_to_end_test.go`
- `cmd/cleat-worker/an_ambiguous_call_is_settled_through_a_lookup_test.go`
- `cmd/cleat-worker/an_idempotency_key_replay_is_settled_by_status_code_test.go`
- `cmd/cleat-worker/a_named_service_reaches_a_registered_endpoint_test.go`
- `cmd/cleat-worker/the_idempotency_key_reaches_the_request_test.go`
- one of the six "unclear" files named in the issue only if the same one-line handler change is needed for a test touched here (name it)
- `scripts/skip-ledger.d/3739-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/3739-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: production code (`cmd/cleat-worker/*.go` non-test), other packages, the safe files, new feature tests.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- Each of the seven handlers records/asserts only its own test's requests; a stray arrival (any path/method) neither fails it, sets its `reached` flag, nor changes its count; the negative ContentLength read is guarded.
- The injected-stray proof per file (before/after where the unfixed test fails), the mutant red then restored.
- Evidence: the targeted `go test ./cmd/cleat-worker -run …` lines, `gofmt`, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3739` on its own line; body: per file the change and the stray proof, the mutant, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3739-httptest-stray-arrivals` and nothing else. Merge is by the agent; never merge on red.
