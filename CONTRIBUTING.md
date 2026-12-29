# Contributing to cleat

Thank you for your interest in contributing. This document explains the process
and requirements.

## License

cleat is licensed under the [Apache License 2.0](LICENSE). By contributing to
this project, you agree that your contributions will be licensed under the same
terms.

## Contributor License Agreement (CLA)

**Before we can accept your first contribution, you must sign the cleat
Contributor License Agreement.** The CLA is documented in [docs/cla.md](docs/cla.md).

The CLA gives the project owner the right to re-license the project in the
future (for example, to adopt a stricter license if a managed cloud offering is
launched). It does NOT transfer copyright — you retain full ownership of your
code. It simply grants the project permission to sublicense your contributions
under different terms if needed.

### How to sign (individuals)

Open your pull request as normal. If you have not signed, the CLA Assistant
bot comments on it with a link to the agreement, and the `CLA Assistant` check
stays red until you reply on the pull request with exactly:

```
I have read the cleat Contributor License Agreement and I hereby sign the CLA
```

Your signature is then recorded in `signatures/version1/cla.json` on the
`cla-signatures` branch, against your GitHub username and the pull request you
signed on. You sign once; later pull requests are checked against that file.
If the check is stale for any reason, comment `recheck`.

> Until 2026-08-07 signing meant pasting a sentence into the pull request
> description. That established nothing — a description is editable after the
> fact and is not carried into the repository by a squash merge, so there was
> no record of who had agreed. The signature file is that record.

### Corporate contributors

If you are contributing as part of your employment, your employer must sign a
Corporate CLA. Contact the project owner to request one.

## Developer Certificate of Origin

In addition to the CLA, all commits must include a `Signed-off-by` line
certifying the [Developer Certificate of Origin](https://developercertificate.org/)
(DCO). You can add this automatically with:

```
git commit --signoff
```

The DCO confirms you have the right to submit the contribution under the
project's license. Unlike the CLA, it does not grant re-licensing rights —
that's what the CLA is for.

**This is enforced.** `DCO Check` is a required status check, and since
2026-08-07 it can actually fail — it reads the commits your pull request adds
and exits non-zero if any of them lacks the trailer. Before that date it
printed a warning and passed regardless, which is why most of the history
behind you is unsigned. It only ever looks at `base..head`, so that history
is not your problem; your own commits are.

To stop having to remember the flag, install the repo's hooks once per clone:

```
git config core.hooksPath .githooks
```

`.githooks/prepare-commit-msg` then appends the trailer from your
`user.name` and `user.email` on every commit. It is idempotent, so it
composes with `--signoff`, `--amend` and `git rebase --signoff` rather than
signing anything twice.

### Claude-Stream

The same hook stamps a second trailer naming the workstream that produced the
commit. Since 2026-11-28 `Stream Trailer Check` does **not** require it and
does not check its value: a commit with no `Claude-Stream:` line, or with any
value, passes. What the check still fails is a `Claude-Stream:` line that git
cannot read as a trailer (see below). `DCO Check` is unchanged.

If you use the hook, it needs one more setting, **per checkout**:

```
git config --local cleat.stream <stream>
```

The hook refuses a commit when this is unset, and stamps any value it is given;
it used to refuse a value outside a set that the check enumerated, and that set
is gone. A checkout that does not use the hook is not affected.

It refuses rather than defaulting because there is no default worth having: a
wrong stream is not "unattributed", it is attributed to someone else. That is
the failure the check was written after — two pull requests went out as
`coordinator`, and the coordinator session found a red pull request carrying
its own name that it had not opened.

A message that already names a stream is left alone, so `git commit --trailer`
and a rebase onto a checkout that never set the config both work.

**A `Claude-Stream:` line separated from the rest of the trailer block by a
blank line is invisible to git's own trailer parser**, which is what
`Stream Trailer Check` reads — so it is a malformed message, not an absent
trailer, and the two get different treatment. `prepare-commit-msg` notices
but does not refuse it: that hook runs *before* the commit-message editor
opens, so refusing there would block the only ways to fix it (`commit
--amend`, `rebase -i`'s `reword` both hand it the already-malformed message
first). It lets the message through unstamped and warns instead.
`.githooks/commit-msg` — installed by the same `core.hooksPath` setting —
runs on the *final* message, after any editor, and refuses it there if it
is still broken. `commit-msg` never runs for a pick that opens no editor.
`prepare-commit-msg` runs whenever git actually creates the commit (a
`cherry-pick`, or a rebase onto a base that moved) and only warns; a pick
git fast-forwards, because the parent is unchanged, reuses the existing
commit object and runs neither hook. In every case an already-malformed
commit passes through unrefused, and `Stream Trailer Check` is the
backstop, same as before this split existed. See `commit-msg`'s own doc
comment for the measured repair paths this is built around (cleat#2588).

**On `develop`, read it with an anchored grep — not the trailer parser.** Every
commit merged there is a squash, and `squash_merge_commit_message=COMMIT_MESSAGES`
concatenates the constituent messages, so each one's trailer block lands
mid-body. `%(trailers:key=Claude-Stream,valueonly)` then returns **empty for a
commit that plainly carries the line** — 9 of 9 measured 2026-09-17. The text is
in the commit; the parser is reading the wrong paragraph. (GitHub also appends a
block of its own after a `---------` separator, which is the paragraph that wins;
the giveaway is its lowercase `Co-authored-by:` against the hook's capitalised
`Co-Authored-By:`.)

`Stream Trailer Check` reads a pull request's own commits for exactly this
reason. The predicate that works on merged history is:

```
git log -1 --format='%B' <sha> | grep -qE '^Claude-Stream:'
```

Anything else resolving authorship from merged history needs the same treatment.
An empty parse there reports a formatting limitation, not an unattributed commit
— and those two lead to opposite conclusions about who did the work.

**A commit already under a release tag, or already on `develop`, is reported, not failed.** A squash onto a
`release/**` branch can leave the trailer outside the message's final paragraph
(`Claude-Stream: …`, a blank line, then GitHub's appended `Signed-off-by` /
`Co-authored-by`), and it does so at *merge*, after the pull request's own check
has already passed. It surfaces at the next `main` → `develop` back-merge, whose
range contains those commits — by then published, so the repair above would mean
rewriting a release. Measured on cleat#3486 (`739dffed`, from #3464). When a
finding is on a commit reachable from a `vX.Y.Z` tag, `Stream Trailer Check`
prints it as a `::notice::` naming the commit and the tag, and does not fail on
it; a prerelease tag does not count, and every other commit still fails.

A release pull request to `main` runs before its tag exists, so the tag alone
classifies none of its range. Most of that range is `develop`'s own squashes,
which GitHub assembles with the trailer mid-body (above) and which nobody can
amend, so a finding on a commit reachable from `origin/develop` is reported the
same way. Measured on #3466 with `v0.5.0` removed: 184 findings, 183 of them
already on `develop` and one not (cleat#3496). **This cannot loosen a pull
request into `develop`:** that range is `base..head`, which excludes everything
`develop` contains. It does not cover a squash made directly on `release/**`
and not yet back-merged, which is why such a PR is merged with a **merge
commit** (`docs/project/release-process.md`).

`scripts/test-stream-trailer-check.sh` runs the workflow's own step text against
fixture repositories to hold those lines (cleat#3488, cleat#3496).

The same setting enables `.githooks/pre-commit`, which refuses a commit that
adds an `IMPROVEMENT-PLAN.md` section outside your sandbox's allocated block.
CI cannot check that — it asserts uniqueness and block membership, both of
which a cross-stream misallocation satisfies — so the commit is the only point
where the answer is knowable. Ask for your number rather than picking one:

```
scripts/next-section-number.sh
```

If a branch is already unsigned:

```
git rebase --signoff origin/develop   # sign every commit the branch adds
git push --force-with-lease
```

## Prerequisites

To build and test cleat you will need:

**Minimum (write and run Go workflows):**
| Tool | Version | Required | Notes |
|------|---------|----------|-------|
| Go | 1.27.0 or newer | Yes | Standard Go toolchain (go.mod pins `toolchain go1.27.5`; with `GOTOOLCHAIN=auto`, the default, Go downloads it for you **only if yours is older**, see the note below) |
| PostgreSQL | 14+ (16 recommended) | Yes | Or MySQL 8.0+, or SQL Server 2017+ |
| Docker | Latest | No | Only if using Docker for the database |

> **A checkout links a prepared copy of the wasmtime library.** `go.work` replaces the `wasmtime-go` module with
> `.wasmtime/wasmtime-go`, which `make wasmtime-archive` (`scripts/wasmtime-archive.sh prepare`) creates: the pinned
> official wasmtime release for your platform, its sha256 checked against `scripts/wasmtime-archive.pins`. Until it
> exists, a `go` command that imports wasmtime fails with `reading .wasmtime/wasmtime-go/go.mod`, and one that does
> not import it still works. Every `make` target that builds or tests runs it for you, and it does nothing when the
> directory is current. It needs `curl`, `tar`, `xz`, and `objcopy` or `rust-objcopy` (macOS: `brew install xz`).
>
> **Each checkout needs its own, and a new worktree does not inherit it.** `.wasmtime/` is gitignored, so `git clone` and
> `git worktree add` do not carry it: run `make wasmtime-archive` once in every new clone or worktree. If you set
> `core.hooksPath` (above), `.githooks/post-checkout` prints this reminder when you create one without it. A job that
> only lists packages and builds nothing can use `GOWORK=off go list ...` instead.

> **`go install` by version needs Go 1.27.5 or newer; Go 1.27.4 alone cannot do it.** Go 1.27.4's cgo refused the
> `libwasmtime.a` that the wasmtime-go module ships (`disallowed LTO section ".llvmbc" in #cgo LDFLAGS` on Linux,
> `disallowed LTO section __LLVM,__bitcode in #cgo LDFLAGS` on macOS; upstream bytecodealliance/wasmtime-go#299), and
> Go 1.27.5 accepts it again (cleat#4954, measured on macOS arm64 and Linux arm64). A checkout never
> linked that copy: `make wasmtime-archive` prepares the official release with the LLVM sections removed, and the
> `toolchain` line in `go.mod` is go1.27.5. `go install pkg@version` ignores `go.work` and builds against the module's own
> copy, so for that command use `GOTOOLCHAIN=go1.27.5` (Go 1.27.3 links it too but lacks the standard-library fixes of
> 1.27.4 and 1.27.5). The `toolchain` line is a minimum, so a machine that already has a newer Go keeps it, which is fine
> for a checkout.

**Full (develop cleat itself):**
| Tool | Version | Required | Notes |
|------|---------|----------|-------|
| Everything above | | Yes | |
| Rust toolchain | Stable | No | For `cleat-macro` / `cleat-sdk` crates and Rust workflows |
| Python 3 | 3.10+ | No | For Python SDK |
| Java | 17+ | No | For Java SDK |
| Node.js | 20+ | No | For the Svelte web UI |
| MySQL | 8.0+ (Docker) | No | For MySQL backend integration tests |
| SQL Server | 2017+ (Docker) | No | For MSSQL backend integration tests |
| Docker | Latest | No | For cluster integration tests |

## Branch naming

cleat uses a gitflow-derived branch naming convention. All branches must follow
one of these prefixes:

| Prefix | Purpose | Example |
|--------|---------|---------|
| `feature/` | New functionality | `feature/multi-db-support` |
| `bugfix/` | Bug fixes | `bugfix/claim-race-condition` |
| `fix/` | CI, config, and tooling fixes | `fix/ci-token` |
| `docs/` | Documentation only | `docs/branch-conventions` |
| `release/` | Release preparation | `release/v1.2.0` |
| `hotfix/` | Critical production fixes | `hotfix/worker-panic-on-nil-input` |

Branch names must be lowercase, use hyphens (not underscores), and be concise
but descriptive. The prefix must be one of those listed above.

A CI check validates branch naming on pull requests. Branches opened by
dependabot or with the `bot` label are exempt.

### Where to branch from, and how it merges

`develop` is the integration branch and the repo default; `main` holds released
code only. Contributors work against `develop`:

| Your branch | Cut from | PR into | Merged with |
|-------------|----------|---------|-------------|
| `feature/`, `bugfix/`, `fix/`, `docs/` | `develop` | `develop` | **Squash** |
| `release/vX.Y.Z` | `develop` | `main`, then `develop` | **Merge commit** |
| `hotfix/...` | `main` | `main`, then `develop` | **Merge commit** |

Almost all contributions are the first row: branch from `develop`, PR into
`develop`, squashed on merge. The other two are maintainer release flows —
they merge into *both* long-lived branches, and they must use a real merge
commit, because squashing them would discard the parent that makes `main`
descend from the released history.

GitHub cannot enforce the method per target branch, so whoever merges picks it
from the dropdown. See [docs/project/release-process.md](docs/project/release-process.md)
for the full model.

## Contribution Process

1. **Discuss first.** For significant changes, open an issue to discuss the
   approach before writing code. Bug fixes and small improvements can go
   straight to a PR.

2. **One PR, one thing.** Keep pull requests focused. A PR that fixes a bug
   AND refactors unrelated code is hard to review.

3. **Tests.** New functionality should include tests. Bug fixes should include
   a test that demonstrates the bug was fixed.

4. **Go formatting.** Go code must pass `gofmt`. The CI pipeline enforces this.

5. **PR titles (conventional commits).** All pull request titles must follow the
   Angular-inspired conventional commit format. The CI pipeline enforces this
   via the `Semantic Pull Request` workflow.
   
   **Format:** `type(scope): description` or `type: description`
   
   Valid types:
   - `feat(scope): description` — new feature (scope expected)
   - `fix(scope): description` — bug fix (scope expected)
   - `docs(scope): description` — documentation (scope optional)
   - `test(scope): description` — tests (scope expected)
   - `refactor(scope): description` — refactoring (scope expected)
   - `chore(scope): description` — maintenance (scope optional)
   - `ci(scope): description` — CI changes (scope optional)
   - `perf(scope): description` — performance improvements (scope expected)
   
   Types that expect a scope (`feat`, `fix`, `refactor`, `test`, `perf`) should
   always include one. Types where scope is optional (`docs`, `chore`, `ci`) may
   omit it.
   
   Valid scopes: `engine`, `wasm`, `cli`, `worker`, `sdk`, `ui`, `plugins`,
   `docs`, `ci`, `deps`, `build`

6. **CI must pass.** All tests, linters, and checks must pass before a PR can
   be merged. This includes DCO, semantic PR title, branch naming, CLA check
   (for first-time contributors), and the AI review gates.

### Dependabot bumps of `web/` are rebuilt by hand

`.github/dependabot.yml` has an npm entry that covers `/web`, and the required
`Web Dashboard` check fails when the committed bundle in `cmd/cleat-worker/web/dist/`
differs from a fresh build of `web/`. A bump that changes the bundle (a new `vite`
or `svelte` changes the hashed asset names even when no source file moved) therefore
opens red and stays red until the bundle is rebuilt. **The person enqueueing that PR
does the rebuild**: check out the dependabot branch, run `npm ci && npm run build` in
`web/` inside a container, and commit `cmd/cleat-worker/web/dist/` with `-s`. The exact
commands are in "The committed bundle must match its source" in `web/README.md`.

**It is manual on purpose** (cleat#3470). The obvious automation is a workflow that
rebuilds and pushes, but a push made with the repository's own `GITHUB_TOKEN` starts
no workflows, so the pushed head would carry none of the required checks and could
never merge. A token whose pushes do start them would be a bot credential, which this
project does not use, and the build must not hold one anyway: it runs code from the
bumped packages.

## Quick setup

For a one-command toolchain check:

```bash
make setup        # minimum: Go + PostgreSQL (for workflow authors)
make setup-full   # everything: all languages + databases (for engine contributors)
```

Or open this repo in VS Code with the [Dev Containers](https://marketplace.visualstudio.com/items?itemName=ms-vscode-remote.remote-containers) extension — the `.devcontainer/` configuration provisions a complete environment automatically.

## Build from source

```bash
# Clone the repo
git clone https://github.com/cleat-team/cleat.git
cd cleat

# Build all Go packages
go build ./...

# Build CLI binaries (cleat, cleat-worker, cleat-gen)
go build ./cmd/...

# Build Rust crates (optional, for Rust workflow support)
cd crates/cleat-macro && cargo build && cd ../..
cd crates/cleat-sdk && cargo build && cd ../..

# Build the Svelte web UI (optional, embeds into cleat-worker)
cd web && npm ci && npm run build && cd ..

# Install CLI tools
go install ./cmd/cleat
go install ./cmd/cleat-worker
go install ./cmd/cleat-gen
```

## Package stability and supported interfaces

The `engine` package implements the worker and the CLI and carries no stability
guarantee for embedders. Its exported identifiers may change or disappear
between releases. The supported interfaces are the HTTP API, the WASM ABI
([ABI.md](ABI.md)) and the [SDKs](docs/reference/sdk-api.md).
The [plugin Go API](docs/contributor/plugins/plugin-developer-guide.md#plugins-are-part-of-the-os)
is internal by intent, with no stability promise. It serves in-tree drivers (cleat#4940).

Code in `cmd/`, the Go SDK module (`cleat/`), and the plugin harness
(`tests/plugin-harness/`) imports `engine`, as do tests across the repository.
When changing an exported engine identifier, update every in-repository
consumer in the same pull request. Derive the set of names used by those
consumers from current source when needed to avoid maintaining a stale list.

In `cleat/wasmtest`, `Execute` and `Replay` use the SDK's `Event` type.
`H()`, `Runtime()`, `WithPluginRegistry`, `Caller()`, and the in-memory stores
and workflow state are documented as non-contract extensions.
Where an SDK API exposes an engine type, support covers
only the behavior documented by the SDK. See [#4938](https://github.com/cleat-team/cleat/issues/4938)
and the package stability statement in [engine/doc.go](engine/doc.go).

## Test commands by category

```bash
# Unit tests (no database required)
go test -short ./...

# All tests (including integration tests that need a database)
#
# -p 1 is required, not tuning. Several packages are database-backed and share
# one database; engine/testutil's CleanupPostgresTestData is an unqualified
# DELETE across shared tables including workflow_instances, so concurrent
# packages delete each other's fixtures mid-test. See the header of scripts/skip-ledger.tsv.
go test -count=1 -p 1 ./...

# Tests for a specific package
go test -count=1 -v ./internal/transform/...

# Cluster integration tests (requires Docker)
# Starts a PostgreSQL cluster via docker-compose, then runs tests
#
# -timeout=1200s, not 120s (cleat#2252). ./engine/... runs every
# dialect-independent test regardless of which DSNs are set, so "one dialect
# configured" is not "one dialect's worth of work" -- measured 2026-09-30,
# fresh single-purpose Docker containers, no other load, `time go test
# -count=1 -p 1 -timeout=<generous> ./engine/...` with only the named DSN
# set:
#
#   postgres only:  452s (engine) +   4s (engine/testutil)
#   mysql only:     378s (engine) +   3s (engine/testutil)
#   mssql only:     574s (engine) +   3s (engine/testutil)
#   all three:      640s (engine) +   2s (engine/testutil)
#
# All four already exceed the old 120s by 3-5x on a dedicated, unloaded
# machine; CI and a shared dev box run slower still. 1200s is roughly 2x the
# worst measured figure (mssql), not the figure itself -- see "Any number you
# write down carries a date and the command that re-derives it" in this
# project's CLAUDE.md: re-run the command above before trusting these numbers
# again, don't just trust this comment.
#
# A TIMEOUT HERE LEAVES SHARED TEST-DATABASE STATE DIRTY, not just a slow
# result. `go test`'s own timeout panic skips every test's t.Cleanup, so a
# helper that flips session-level state for its duration and restores it in
# Cleanup (e.g. engine/testutil's MSSQLAdminDB, which flips
# admin.rls_predicate_form to 'admin' for the duration of a call) never gets
# to restore it. The next run then fails somewhere else entirely --
# TestMSSQLAdminDBRestoresThePlainPredicateAfterUse reading 'admin' where it
# expects 'plain' is the exact, reproduced symptom (cleat#2252): it looks like
# an unrelated new failure, and it is old, dirty state from a timeout in a
# PREVIOUS run. If ./engine/... has ever hit its timeout on your test
# databases, drop and recreate them before trusting the next run's failures --
# do not debug what a stale predicate or partially-applied fixture leaves
# behind.
CLEAT_TEST_DB=postgres://cleat:cleat@127.0.0.1:5432/cleat?sslmode=disable \
  go test -count=1 -p 1 -timeout=1200s ./engine/...

# MySQL backend tests (requires MySQL 8.0+ at localhost:3306)
# Skipped if CLEAT_TEST_MYSQL is not set
CLEAT_TEST_MYSQL=root:cleat@tcp(localhost:3306)/cleat \
  go test -count=1 -p 1 -timeout=1200s ./engine/...

# SQL Server backend tests (requires SQL Server 2017+ at localhost:1433)
# Skipped if CLEAT_TEST_MSSQL is not set
CLEAT_TEST_MSSQL=sqlserver://sa:CleatTest123!@localhost:1433?database=master \
  go test -count=1 -p 1 -timeout=1200s ./engine/...

# Rust crates
cd crates/cleat-macro && cargo test
cd crates/cleat-sdk && cargo test
```

> **Note:** The `CLEAT_TEST_DB` environment variable is used by cluster
> integration tests. See `docker-compose.cluster.yml` for the default Postgres,
> MySQL, and SQL Server configurations. The compose file defines all three
> database services for local multi-backend development.

> **Note:** `testutil.SuiteTestDB` gives a package's tests one database per
> suite name **per run** (e.g. `cleat_test_cleat_worker_r<unix>_<tag>`). Tests
> in one process still share it, so a test must not assume an empty queue, and
> `CleanupPostgresTestData` is still opt-in. Before cleat#4462 the name was
> fixed (`cleat_test_<suite>`), so a long-lived local server kept an earlier
> run's rows and deployed definitions and a later run failed on state it never
> created (cleat#2214 was the same class). Now `cmd/cleat-worker` drops its
> databases at the end of a run that exited 0 and whose ready-run scans both
> looked, and any other run's databases (a failed run's are kept as evidence)
> are swept by the next `SuiteTestDB` on that server once they are over six
> hours old and have no session attached. To keep one longer, hold a session
> open on it (the sweep never drops a database with a session attached) or
> rename it out of the `cleat_test_<suite>_r<unix>_<tag>` pattern. A fixed-name database left by a run before that change is
> never swept; drop it by hand once.

## Proving a test can fail

A passing test is evidence of nothing until you have seen it fail. Two specific
habits, both of which came out of real defects in this repo.

### Sabotage the read

**To find out whether a parameter is guarded, break it and run the suite.**
Replace the place the value is read with a constant, run the package, and see
whether anything goes red:

```go
idempotencyKey := "" // was r.Header.Get("Idempotency-Key")
```

If nothing fails, that parameter is unguarded — regardless of how many tests
mention it, and regardless of what they are called. This is the only check here
with no blind spot, because it asks the code rather than the names.

It is not hypothetical. `POST /api/dead-letters/{id}/reprocess` passed the empty
string where `StartNewRun` takes an idempotency key, so an operator retry after a
lost response re-drove work that had already failed partway (cleat#1167). Two
tests asserted idempotency and both passed on the broken code. Sabotaging the
start path — the one that *worked* — left them green as well, so "the header is
read at all" was under test nowhere in the package.

Run over every parameter a handler reads, the same method found that four of the
seven `/api/workflows` list filters were guarded by nothing (cleat#1248), while a
test named `TestTheTargetedFiltersReachTheStore` covered exactly three of them.

Beware the cheap proxy. "Is this parameter mentioned in a test file?" answered
**13 of 14 covered** for that same API. Sabotage answered 3 of 7 for the subset
it was asked about. The metric that is easy to compute reports close to the
opposite of the truth.

### A double that ignores an argument cannot see it

**Test doubles should record what they were handed**, not return a canned answer
regardless of it. This is blind:

```go
ms.startNewRunFn = func(_ context.Context, runID, defName string, defVersion int,
    input json.RawMessage, idempotencyKey, tenantID string, priority int) (string, bool, error) {
    return "wf-existing", true, nil   // "already started", whatever it is given
}
```

A test driving that asserts the handler *renders* the already-started branch,
never that anything can reach it.

Model the constraint the real thing enforces, and keep what you were passed.
`keyedRunStarter` in `cmd/cleat-worker/reprocess_idempotency_test.go` is the
worked example: `idempotency_keys` is `PRIMARY KEY (key_hash, tenant_id)`, so a
repeated key returns the original run, and every key it receives is appended to a
slice the test asserts on. Dropping the header then fails an assertion instead of
sailing past one.

One detail worth copying: treat an empty token as the **absence** of a token,
never as a token equal to `""`. Otherwise two callers who both send nothing
collide.

`scripts/check-blind-doubles.sh` ratchets this — it fails on a *new* double that
never reads a parameter its test is named after. It is a prompt to look, not a
verdict: some doubles ignore an argument on purpose, and
`TestGetCompactionCandidates_LimitEnforcement` is one (it returns three
candidates for a limit of two precisely so the assertion can prove the wrapper
truncates). Entries in `scripts/blind-doubles-baseline.txt` are not a to-do list.
Its blind spot is the reason the sabotage habit above is not optional: a double
whose test is named for the *concept* rather than the parameter is invisible to
it.

## Svelte UI dev setup

The web UI is a Svelte 5 application located in the `web/` directory. It
embeds into the `cleat-worker` binary at build time.

```bash
cd web
npm install
npm run dev
```

The dev server proxies API requests to the worker (`http://localhost:5173`
defaults to connecting to `http://localhost:8080`). Start the worker with the
`--api-addr` flag to serve the API:

```bash
cleat-worker --db "postgres://user:pass@localhost/cleat?sslmode=disable" \
    --api-addr :8080 --migrate-on-start
```

(`--migrate-on-start` creates the schema on a fresh development database; a worker
otherwise only verifies it.)

To build the UI for production (output goes to `cmd/cleat-worker/web/dist/`):

```bash
cd web
npm run build
```

## WASM build instructions

Workflows are compiled to WebAssembly using the `cleat build` command.

### Go WASM

```bash
# Compile with the standard Go toolchain (the only Go WASM target)
cleat build -o ./out ./path/to/workflow/package
```

The pipeline: analyzer.Load -> callgraph.Build -> closure.Compute -> transform ->
wasm.Compile. The output is a `.wasm` file ready for deployment.

### Rust WASM

```bash
cleat build --target rust -o ./out ./examples/rust-workflow/
```

Requires the `cleat-macro` and `cleat-sdk` crates (see `crates/`). Rust
workflows use the `#[cleat_entry]` proc-macro attribute.

### Deploy

```bash
cleat deploy --db "postgres://user:pass@localhost/cleat?sslmode=disable" \
    --name my_workflow ./out/my_workflow.wasm
```

## IDE debugging

The project does not ship VS Code launch configurations in the repository.
For debugging with VS Code + Delve, create a `.vscode/launch.json` in the
project root:

```json
{
    "version": "0.2.0",
    "configurations": [
        {
            "name": "Debug cleat-worker",
            "type": "go",
            "request": "launch",
            "mode": "exec",
            "program": "${workspaceFolder}/cmd/cleat-worker",
            "args": ["--db", "postgres://user:pass@localhost/cleat?sslmode=disable"]
        },
        {
            "name": "Debug cleat tests",
            "type": "go",
            "request": "launch",
            "mode": "test",
            "program": "${workspaceFolder}/internal/transform"
        }
    ]
}
```

For command-line debugging, use `dlv debug`:

```bash
dlv debug ./cmd/cleat-worker -- --db "postgres://..."

# Debug a specific test
dlv test ./internal/transform -- -test.run TestTransformOrder
```

## Code Review

All submissions require review. The project owner reviews all PRs. Review
feedback is about the code, not the person. Be respectful, assume good intent,
and focus on making the project better.

## PR process

All pull requests go through the same pipeline. The steps are sequential —
each gate must pass before the next begins.

### 1. Open the PR

Open a pull request against the `develop` branch from a branch that follows the
[branch naming convention](#branch-naming). Use the PR template to describe
your change. If you have not signed the CLA, a bot will comment on the pull
request asking you to (see [How to sign](#how-to-sign-individuals)); there is
nothing to prepare in advance.

Keep PRs small and focused. A single concern, a single PR.

### 2. Automated checks

CI runs automatically on every push. The following checks must all pass:

| Check | What it verifies |
|-------|-----------------|
| DCO | Every commit has a `Signed-off-by` line |
| Semantic PR title | Title follows `type(scope): description` format |
| Branch naming | Branch name follows `feature/`, `bugfix/`, `fix/`, `docs/`, `release/`, or `hotfix/` prefix convention |
| CLA Assistant | The author has signed the ICLA, recorded in `signatures/version1/cla.json` on the `cla-signatures` branch |
| Lint | `go vet`, `golangci-lint`, `ruff`, `shellcheck`, `clippy` |
| Test | Go (the version in `go.mod`; CI reads `go-version-file: go.mod`), Python (3.10–3.13), Java, Rust |
| Vulncheck | `govulncheck` for known vulnerabilities |
| CodeQL | CodeQL static analysis |
| Fuzz | Fuzz tests on the WASM runtime |
| Cross-language E2E | Multi-language WASM round-trip tests |
| Coverage | Go and Python coverage (informational, non-blocking) |

### 3. AI review

After automated checks pass, an AI code review is posted automatically. The
AI review is a first-pass filter — it catches obvious issues (missing error
handling, potential race conditions, API inconsistencies, test gaps) before a
human spends time on the PR.

The AI review is advisory, not blocking. It exists to save reviewer time, not
replace human judgment. Contributors may address AI feedback directly or
respond with a rationale for why the suggestion does not apply.

The PR template includes an
[AI disclosure](.github/PULL_REQUEST_TEMPLATE.md#ai-disclosure) section. If
AI/LLM tools assisted in creating the PR, this must be disclosed so the
reviewer can calibrate accordingly.

### 4. Human review

A maintainer (or the project owner) reviews the PR. Review is about the code,
not the person. The reviewer considers:

- Correctness: does it do what it claims?
- Safety: are there security, race, or data-loss concerns?
- Fit: does it follow project conventions and design principles?
- Tests: are the right things tested?

The reviewer may approve, request changes, or comment with questions.

### 5. Merge

Once approved and all checks are green, the PR is **squash-merged** into
`develop` — the branch it was opened against, and the repo default. It does not
go to `main`; only the `release/` and `hotfix/` flows touch `main`, and they use
merge commits rather than squash, for the reason given in
[Where to branch from](#where-to-branch-from-and-how-it-merges).

**`develop` is behind a merge queue, so you do not pick the method.** The queue
is configured `SQUASH`, and `gh pr merge --squash` reports "The merge strategy
for develop is set by the merge queue" and enqueues the PR rather than merging
it. Expect a wait behind other entries; the PR merges when it reaches the front
and its checks pass there. Re-derive the configuration with:

    gh api graphql -f query='{ repository(owner:"cleat-team",name:"cleat"){
      mergeQueue(branch:"develop"){ configuration { mergeMethod mergingStrategy } } } }'

The squash commit message must retain the PR title as its subject line and
include any `Co-authored-by` trailers for contributors who participated.

## Release process overview

Releases are automated via GoReleaser. When a maintainer pushes a version tag
(e.g., `v0.5.0`), `.github/workflows/release.yml` runs GoReleaser, which:

1. Builds `cleat` and `cleat-gen` for **linux and darwin**, amd64 and arm64,
   and `cleat-worker` for **linux only** — it links wasmtime through CGO, so
   each artifact is built on a matching host. **There is no Windows build**
   (`grep -i windows .goreleaser.yml` returns nothing).
2. Publishes those binaries to the GitHub release page.

That is the whole of it, and the list above is short on purpose. Three things
this section previously claimed do **not** happen, and the corrections are
dated 2026-09-04 with the command that re-derives each:

| previously claimed | actually |
|---|---|
| Windows amd64 binaries | no `windows` anywhere in `.goreleaser.yml` |
| `cleat-macro` and `cleat-sdk` published to crates.io | nothing publishes any crate. `git log -S'cargo publish' -- .goreleaser.yml .github/` is **empty**, so this was never true rather than having rotted |
| `cleat` Docker image pushed to GHCR | `.goreleaser.yml` has no `dockers:` section and `grep -rl ghcr.io .github/` finds nothing. The root `Dockerfile` is real and builds by hand; no automation pushes it |

Release candidates follow semver pre-release tags (e.g., `v0.5.0-rc.1`).

### SDK versions: which numbers are load-bearing

The Python, Rust and Java SDKs, the stamps below and the chart carry **one
number, the version the repo tag releases** (`0.8.0` at `v0.8.0`; commit
`5c18f5692`, "release: v0.8.0 changelog and version stamp", moved them). That is
owner decision 4 in cleat#2058, put on disk by cleat#2452, and
`.github/workflows/publish-pypi.yml` is built around it: its own header says the
whole repo is released under one tag, not a per-SDK `python-sdk/vX.Y.Z` tag. The
TypeScript package and the two `cleat-js-*` crates do not take part: they sit at
`0.0.0`. Only two of the SDKs below have a publisher: Go, through the module
proxy serving the tag, and Python, through a workflow. Values as read at
`0e0f4fe9f` (2026-12-29):

| SDK | version | set by | publisher |
|---|---|---|---|
| Go | repo tag (`v0.8.0`) | `git tag` | the module path — Go's proxy serves the tag |
| Python (`cleat-sdk`) | `0.8.0` | `python-sdk/pyproject.toml` | `.github/workflows/publish-pypi.yml` |
| Rust (`cleat-sdk`, `cleat-macro`, `cleat-test`) | `0.8.0` | `crates/*/Cargo.toml` | **none** |
| Java | `0.8.0` | `crates/cleat-java/build.gradle.kts` | **none** |
| TypeScript (`@cleat/ts`) | `0.0.0`, and `"private": true` | `packages/cleat-ts/package.json` | **none** — not published to npm |
| C# | no version declared | `packages/cleat-csharp` | **none** |

`crates/cleat-js-link` and `crates/cleat-js-plugin` are also `0.0.0` with no
publisher. Re-derive the table with
`grep -n '^version' crates/*/Cargo.toml python-sdk/pyproject.toml crates/cleat-java/build.gradle.kts`
and `grep -n '"version"' packages/cleat-ts/package.json`.

The chart takes the repo number (`charts/cleat/Chart.yaml`), and the number lives
in more places than the manifests. Each SDK stamps its own version into the
metadata of every workflow it compiles, so a bump that stops at the manifest
leaves the stamp behind — cleat#2452 moved
`python-sdk/cleat_sdk/version.py`, `python-sdk/scripts/stamp_metadata.py`,
`crates/cleat-sdk/src/bin/inject_metadata.rs`,
and `crates/cleat-java/scripts/inject-metadata.sh`. The Go module is a different
story: five modules in this repo consume it — `cleat/`, `cleat/backendkit/`,
`examples/`, `tests/cross-language/` and `tests/plugin-harness/` — and each
names it in its own `go.mod`. At `0e0f4fe9f` all five require `v0.6.1`, not the
current tag, and each carries a `replace` that points the root module at the
in-tree copy, so what builds is the working tree and the pinned version does
**not** move with the tag. Re-derive with
`grep -n 'cleat-team/cleat v' cleat/go.mod cleat/backendkit/go.mod examples/go.mod tests/cross-language/go.mod tests/plugin-harness/go.mod`.

**Measured 2026-09-04, overridden 2026-09-23.** This section used to argue the
opposite, and the argument it made is worth keeping, because it is sound as far as
it goes: a version in a manifest that no workflow publishes is *inert* — nothing
reads it, and nothing would break if it changed — so the three `0.1.0`s should be
left alone, and bumping them to `0.2.0` would be *worse* than leaving them,
because it would assert a release of a package whose `0.1.0` never shipped either,
so a first crate or npm release would find its version already claimed. What
overrides it is the publish path above: that workflow is designed around one
number for the whole repo, so uniformity is worth more than an unclaimed first
release. The cost was accepted rather than denied: if crate or npm publishing is
wired up later, its first release is numbered above the number then on disk
(cleat#2452 set it to `0.3.0`; re-derive the current number with
`grep '^version' python-sdk/pyproject.toml`).

Before cleat#2452 the values on disk were Python `0.2.0`, and Rust and Java
`0.1.0`.

The Python number is different: it *is* load-bearing, because a publisher reads
it. Historically it did not track the repo tag — `python-sdk` went `0.1.0` →
`0.2.0` on **2026-05-07**, six days before the `v0.1.0` tag (2026-05-13) and
three months before `v0.2.0` (2026-08-10); the agreement between "python-sdk
0.2.0" and "tag v0.2.0" was a coincidence of numbering, not a policy.
Re-derive the history with
`git log --format='%h %cI %s' -S'version = "0.2.0"' -- python-sdk/pyproject.toml`.

**As of cleat#2127 this is enforced, not coincidental.** `publish-pypi.yml`
fails the run before any upload if the pushed tag's version and
`python-sdk/pyproject.toml`'s version disagree, so since the 0.3.0 release
the two cannot drift apart silently — bump `pyproject.toml` on the
release branch before tagging, per #2058.

Which registries the project depends on is decided by tier, and
`.github/workflows/tier1-gate.yml` already states it: PyPI is accepted because
python is tier 1; Maven Central is not, because Java is tier 2. TypeScript has
been tier 1 since 2026-12-23 (cleat#4185), so its three jobs depend on npm and
crates.io (and Node and the javy release), but `@cleat/ts` is `private` and
nothing publishes it. Rust is not a tier-1 language, so nothing publishes the
Rust crates either. That is the reason the Rust and Java versions have no
publisher, and it is a deliberate position rather than an oversight.

**The Python publish path's trigger and version-check were fixed in
cleat#2127 — see IMPROVEMENT-PLAN 3.304.** `cleat-sdk` is on PyPI: 0.5.0 is
recorded as published at `CHANGELOG.md:1016` and `python-sdk/README.md:41`
(READ from those files), and `publish-pypi.yml` publishes on a pushed `v*` tag.
Whether 0.8.0 itself is on PyPI is **UNMEASURED** here, because no network call
was made. This settles it:
`curl -s https://pypi.org/pypi/cleat-sdk/json | python3 -c 'import sys,json;print(json.load(sys.stdin)["info"]["version"])'`.

## Areas that need help

- **Non-Go SDKs.** The Java SDK has known issues (see
  `prompts/fork_open_projects_issues.md`). Fixes are welcome.
- **Examples.** Real-world examples that demonstrate cleat's capabilities.
- **Documentation.** Clear, tested documentation for the Go SDK, WASM toolchain,
  and plugin development.
- **Plugins.** New plugins that extend cleat's "backend-in-a-box" story, or
  improvements to existing plugins.
- **Tests.** Integration tests, load tests, and edge-case coverage.

## Non-code contributions

Not a coder? There are many other valuable ways to contribute to cleat. These
are appreciated and valued equally with code contributions.

### Triage issues

Help manage the issue tracker by reproducing bugs, asking clarifying questions,
and confirming fixes. Good issue hygiene makes the project easier for everyone.

### Improve documentation

Fix typos, add examples, improve explanations, or translate documentation into
other languages. Clear documentation is a force multiplier for the community.

### Answer questions

Help others in GitHub Discussions. Answering questions is one of
the most impactful ways to contribute — it helps people get unstuck and frees
up maintainers to focus on development.

### Write tutorials and blog posts

Share how you use cleat. Tutorials, blog posts, and video guides help new users
get started and showcase what the project can do.

### Give talks and workshops

Spread the word at meetups, conferences, and user groups. A talk about your
cleat experience can inspire others to try it.

### Design and UX

Improve the web UI, suggest workflow improvements, or contribute mockups and
design feedback. Good design makes cleat more accessible.

### Test releases

Run release candidates and report issues. Testing prereleases helps catch
regressions before they reach production users.

## Finding work

The [issue tracker](https://github.com/cleat-team/cleat/issues) uses GitHub's
default label set. The two worth filtering on:

- [`good first issue`](https://github.com/cleat-team/cleat/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22)
  — well-scoped tasks with clear acceptance criteria, suitable for newcomers.
- [`help wanted`](https://github.com/cleat-team/cleat/issues?q=is%3Aissue+is%3Aopen+label%3A%22help+wanted%22)
  — contributions wanted, but may need more context to pick up.

Note the spaces: the names are `good first issue` and `help wanted`. Until
2026-08-07 this section advertised them hyphenated, along with five `area/*`
labels. None of those seven existed, so anyone who followed this list got an
empty result page. Re-derive the real set with `gh label list`.

Check the [Discussions](https://github.com/cleat-team/cleat/discussions) page for
RFCs and design proposals that need implementation.

## Documentation Standards

### SDK README template

All SDK READMEs should follow the template at
`docs/contributor/SDK_README_TEMPLATE.md`. The template covers:

1. Installation
2. Quick Start (minimal example)
3. HostCall API Reference (table format)
4. WASM Compilation
5. Constraints / Known Limitations
6. Testing Guide
7. Troubleshooting

See `python-sdk/README.md` for a complete worked example that follows the
template. When creating a new SDK or updating an existing one, use the template
as a starting point and fill in language-specific details.

### Diataxis documentation framework

The project follows the
[Diataxis](https://diataxis.fr/) framework for documentation:

- **Tutorials** — Learning-oriented, step-by-step guides (in `docs/tutorials/`)
- **How-to guides** — Goal-oriented recipes (in `docs/how-to/`)
- **Explanation** — Understanding-oriented background (in `docs/explanation/`)
- **Reference** — Information-oriented technical descriptions (in `docs/reference/`)

New documentation should be placed in the appropriate directory. If you are
unsure which category fits, ask in the PR review or open an issue for guidance.

### New SDKs must follow the template

Any new SDK added to the repository must include a README that follows the SDK
README template. The review gate for new SDK PRs includes a check that the
README covers all seven sections.

## Questions?

Open a GitHub issue or start a GitHub Discussion.
