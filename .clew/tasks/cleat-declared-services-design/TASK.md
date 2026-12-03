cleat #4515: design document: operator-declared services a workflow can call, without a Go plugin and without a private-address exemption for fetch (cleat#4515)

A design document for the maintainers to read and decide on. It changes no behaviour and adds one file under `docs/design/`. The questions a maintainer must answer, each with a recommended answer, are the first lines of the document.

## For this task

**Serial hold, first line: this task adds ONE new file under `docs/design/` and changes nothing else, so it conflicts with no code task and may run beside any. If you find another open pull request that adds a design document for declared services or egress, stop and say so in your result. The code task this document feeds changes the worker's flags and the service caller (`cmd/cleat-worker/config.go`, `setup.go`, `service_egress.go`) and does not start before it has merged and a maintainer has answered its questions: say so in the document.**

**Deliverable: one PR to `develop` that adds `docs/design/declared-services.md`** (`Refs #4515`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4515" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is a DESIGN: it changes no behaviour.**

**The problem (issue #4515, read it and every comment first).** A workflow has no supported way to call the application it belongs to. Named services (`DurableCall("svc", "Op", ...)` / `cleat_call`) resolve, per the issue, only to `http.fetch`, `--bench-svc-url` or a Go plugin compiled into the worker, with no endpoint table; `http.fetch` is always refused for loopback, link-local and RFC1918 addresses (the egress floor, `docs/operations/egress-policy.md`), and the app's own API sits on exactly those addresses in a compose stack, in Kubernetes or in a VPC; `--plugin-egress-allow-private` exists but only for plugin endpoints. The issue proposes **operator-declared services**: the operator names a service and its address in worker configuration (`--service priorauth=http://api.internal:8000`, or a services block), granted to tenants as egress is today; a workflow calls `cleat_call("priorauth", "GetCoverage", req)` and the worker maps it to a `POST` to the declared address with the existing retry policies and a recorded result; **the workflow never supplies an address, so the SSRF exposure is the operator's own list**; private addresses are allowed only for declared services, never for `fetch`; link-local and metadata stay refused regardless; optionally a per-service auth header from tenant secrets.

**THE FIRST THING TO ESTABLISH, before any design: what exists today.** The code names a `dbServiceCaller` (`cmd/cleat-worker/setup.go`, `service_egress.go` with a `serviceEgressGuard`, and a comment in `main.go` about `resolveSecrets`). **READ it fully and say, with the commit, whether a database-backed service registry and its egress guard already exist at `develop`, what they do, and whether the issue's statement "there is no endpoint table and no service registry" (quoted from `docs/reference/error-codes.md`) is still true.** If something already exists, the design is what is MISSING, and the document says so first. Do not design what is already built.

**Read first (READ, and confirm each at your head; the paths are where to start):**
- The issue; `docs/operations/egress-policy.md` (the floor, the allow lists and how a tenant is granted egress), `docs/reference/error-codes.md` (the service-call errors), `docs/how-to/use-secrets.md` and the secrets code (`${secret:...}`: how a secret reaches an outbound call and what is redacted), `docs/reference/worker-config.md` (the flags), PR #4577 (the Python README rewrite around what works today).
- `cmd/cleat-worker/config.go` (`--bench-svc-url`, `--plugin-egress-allow-private` and the egress flags), `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/service_egress.go`, the engine's durable call path (`DurableCall`, the recorded result and the retry policy: READ how a call's retry is configured), and the SDK surface for a named call in each language (it exists: say what it is called).
- The address checks: how the floor decides an address is private (resolution time, DNS, redirects, IPv6, IPv4-mapped addresses), because a declared private address must not widen what `fetch` may reach.

**The decisions to take (each a section with options, a recommendation and tests; every one is a row in the questions table):**
1. **What is missing** (from the first thing above), and therefore the scope.
2. **Configuration shape:** a flag per service, a flag with a file, a database table managed through `cleatctl` or the admin API, a services block in a config file; **per worker or per database** (workers must not disagree: the change-feed design rejected a worker flag for that reason; say whether the same reasoning applies here); how a service is **granted to a tenant** ("as egress is today": READ how); whether a tenant may see the list.
3. **The call:** how an operation name maps to a request (`POST <base>/<Op>`, or a path template, or a verb per operation), the request and response encoding, headers, the size and time limits, the status-code mapping to the SDK's errors, and **idempotency and retry** (a durable call retries: what is the retry policy for a declared service and who sets it; does the worker send an idempotency key the app can use).
4. **Security, the heart of it:** private addresses allowed only for declared services; **DNS resolved at call time and the address checked after resolution, redirects refused or re-checked, no following to a non-declared host**; link-local and metadata refused regardless (name the ranges); TLS (plain HTTP allowed for a private address? a private CA?); authentication to the service (a static header from a tenant secret, a signed request, mutual TLS) and **what the service receives about the caller** (tenant, run id: a header the app can trust?); what a compromised workflow definition can do with a declared service and what bounds it (the operator's list, per-tenant grants, rate and size limits).
5. **Observability and operations:** metrics and logs for a declared call (without secrets), the audit record, the error codes, how an operator sees the declared list, the failure of the service (circuit breaking: say whether it is in or out of v1).
6. **Slicing:** the flags and the registry, the caller and the address policy, secrets, the SDK documentation; **for each slice the files, the guards it trips and its serial conflicts**: `cmd/cleat-worker/config.go` and `setup.go` are touched by the per-tenant retention setting and the Python build's `--api-key-file` (cleat#3707, #4549): say they must be serial with this one.

**The document's shape (the model is `docs/design/change-feed.md`, PR #4681: read it first, and follow its form).**
1. **First lines:** the title, `**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.`, the date and the commit the code was read at, and then, BEFORE anything else, **"Questions a maintainer must answer"**: a numbered table, one row per question, each with **the recommended answer in one sentence** and a pointer to the section that argues it. A maintainer who reads only this table must be able to decide. **Every open question in the document is in that table, with a recommendation; a question with no recommendation is a defect.**
2. **"What happens today":** facts, each labelled **READ** (a place: file and line, or the issue and its comment, or a measurement already on an issue, with the commit), **DERIVED** (worked out from READ facts, not run), **INFERRED** (reasoned from documentation or from how something is built, not run) or **UNMEASURED** (not settled, with the command or test that would settle it). **Every claim carries one of the four labels, and a claim you could not label is not made.** Do not state a mechanism you did not read.
3. **One section per decision:** the options (at least two, with what each costs in files, guards, migrations and rollback), the recommendation and why, and **the test that would show each choice right or wrong**, each with the mutant or known-positive that would turn it red.
4. **Slicing into pull requests, smallest first, each reversible:** for each slice, the files it touches (READ them), the guards it trips (READ which guards exist for those files: the repository has tree-scanning guards, a skip ledger, an ABI document and generated adapters; name the ones that apply), its dependency on the other slices, **and its serial conflicts with the other open work in the same files** (say which open pull requests or issues touch them).
5. **"Not measured, and what would measure it"** as the last section: every INFERRED and UNMEASURED item, each with a command or test.
**No code, no migration, no test, no change to any file but the one new document** (and, only if `docs/` has an index that lists the other design documents, one line there: READ whether it does; the change-feed document's PR added no index line). **No container, no build, no benchmark:** a measurement you would want is written down as UNMEASURED with the command, not run. **Do not make the decision: recommend it, with the reasoning, and leave it to the maintainers.**

**The time.** The implementation phase has a hard limit of 180 minutes. **After reading the issues and the code, estimate the total in the plan and CUT to fit 120 minutes** in this order: the questions table and the "what happens today" facts first, then the decisions in the order the issue lists them, then slicing, then "not measured"; say what you cut and mark it UNMEASURED in the document. **Commit and PUSH the document after each section**, so a stopped phase loses at most one. **Before the first push run `scripts/check-doc-consistency.sh`, the repository's markdown and link checks and the whole-tree guards that scan `docs/`** (READ `CLAUDE.md` and the CI workflow for which exist), and say what they printed.

**What the PR body must say:** the questions table (copied, so a reviewer reads the decisions without opening the file); what you read and at which commit; every UNMEASURED item and the command that would settle it; **which code tasks this document feeds, and that none of them starts before a maintainer has answered the questions**.

**Not in this task (each named in the PR body as not done):** any code, migration or test; the SDKs (a named call exists); a service mesh, discovery or a gateway; egress for `fetch` (the floor stays); the Python README (cleat#4519 already merged).

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

