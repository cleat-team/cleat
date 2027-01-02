cleat#3739: the seven remaining cmd/cleat-worker httptest tests that assert over every arriving request — record and assert only their own test's requests

Read cleat#3739 (the audit of 22 files / 37 httptest servers under `cmd/cleat-worker`, its **Exposed** list, the measured injected-stray reproduction on `a_replay_resolves_its_secret_references_test.go`, and its caveat), the seven files it lists as exposed after #3728 fixed the eighth:

- `cmd/cleat-worker/a_replay_resolves_its_secret_references_test.go`
- `cmd/cleat-worker/an_ambiguity_lookup_resolves_a_crash_end_to_end_test.go`
- `cmd/cleat-worker/an_idempotency_key_replay_resolves_a_crash_end_to_end_test.go`
- `cmd/cleat-worker/an_ambiguous_call_is_settled_through_a_lookup_test.go`
- `cmd/cleat-worker/an_idempotency_key_replay_is_settled_by_status_code_test.go`
- `cmd/cleat-worker/a_named_service_reaches_a_registered_endpoint_test.go`
- `cmd/cleat-worker/the_idempotency_key_reaches_the_request_test.go`

**The problem.** Each of these handlers records every arrival (count, `reached` flag, appended key) or fails on an unexpected path; a stray client that happens to connect to the ephemeral port breaks the test (#3711's incident).

**For this task.** ONE PR to `develop`, READY, `Closes #3739`, branch `feature/cleat-3739-httptest-stray-arrivals`:

1. **Fix the seven handlers/assertions** so a stray arrival cannot fail the test or pollute its count: record/assert only this test's own requests (match the expected path/operation or shape; answer anything else without failing, setting `reached`, or counting it). Also guard the `make([]byte, r.ContentLength)` read in `a_replay_resolves_its_secret_references_test.go:72` against a negative/chunked ContentLength (the issue names the panic).
2. **Prove it per file**: inject a stray request before the assertion (the issue's measured shape: `http.Get(srv.URL)` against the server's port) and show the test still passes after the fix — and, for `a_replay_resolves_its_secret_references_test.go` (or any other file where the unfixed test fails with the stray), show the pre-fix failure. Mutant: revert one file's fix → the injected stray makes it red again; restore.
3. **Verify** (each command with its result line): the seven files' tests (the package's targeted `go test ./cmd/cleat-worker -run '<names>' -count=1`), `gofmt`, `make lint` (go vet, parts triggered), `scripts/pre-push-guards.sh` for the changed paths, `python3 scripts/check-changelog-fragments.py` (test-only: a fragment only if the guard requires one — say).
4. **Not in scope:** the six "unclear" and the safe files (unless one of them needs the same one-line handler change for a test you touch — name it), production code (`cmd/cleat-worker/*.go` non-test), other packages, adding new tests beyond the stray-arrival proofs.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3739` on its own line; body: per file what changed and how a stray is now handled, the injected-stray proof per file, the mutant, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
