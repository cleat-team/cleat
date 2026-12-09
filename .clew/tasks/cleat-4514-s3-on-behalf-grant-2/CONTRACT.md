# Contract: cleat-4514-s3-on-behalf-grant-2: cleat#4514 S3 re-cut — the act_on_behalf grant, the verifier, and the egress allowlist check before any JWKS fetch

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- One forward migration per dialect (`migrations/postgres/`, `migrations/mysql/`, `migrations/mssql/`); `auth/middleware.go`, `auth/tenant_keys.go`, `auth/` store files implementing `ResolveAPIKey`; `cmd/cleat-worker/api_keys.go`, `cmd/cleat-worker/main.go` (wiring), `cmd/cleat-worker/server.go` (the two handlers and the caller recording), `plugins/oauthprovider/oidc.go` (the new verifier only); **`docs/operations/egress-policy.md`** (the requirement this re-cut adds); their tests; one `changelog.d/` fragment.
- **Not** the SDKs (`crates/`, `packages/`, `python-sdk/`, `cleat/`), the caller envelope types (`engine/caller.go`, `engine/updater.go`), `engine/service_grants_store.go`, `cmd/cleatctl/`, any other plugin, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key — including the test tokens you mint: generate them in the test process and never log one.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit. Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, `scripts/check_migration_numbers.py`, `scripts/check-migration-versions.sh`, `scripts/check-skips.sh` and the tree-scanning guards. A guard you did not run is UNMEASURED.
- **Tests that need a database: start ONE container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path, and no other database's container.** The migration runs on fresh databases in all three dialects; a test over `registeredBackends` is also run per-dialect with only that DSN, its skips read, and the 4-line skip-ledger fragment committed with it.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4514` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the design rows quoted; the failure matrix as implemented, case by case, with the test that pins each; **the egress check as implemented (where the allowlist is read, the 401-without-fetch case, the per-(tenant, issuer) budget, the cache-fill evidence) with the tests that pin each**; the migration numbers per dialect; the every-store grant test and its mutant; the refetch-bound measurements; the ABI answer with file:line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 240-minute implementation limit; over 180 minutes, stop at a working slice and say exactly what is missing — the migration and the store test are the floor, the handlers' failure matrix next, the audit/history recording last.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4514-s3-on-behalf-grant-2`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
