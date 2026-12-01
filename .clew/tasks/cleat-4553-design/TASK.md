cleat#4553: design document for the durable, resumable change feed (docs only)

Write the design document for cleat#4553, as the contract below describes. The issue and the design it depends on (#4552) are copied here as they stood when this task was written.

## The issue: #4553, A durable, resumable change feed of published query state per definition

**Problem.** When cleat's list API can't serve a read (joins with app data, full-text search, reporting, an ordering the API lacks), the app builds its own projection. Today nothing tells it reliably what changed. The prior-auth app's first pass:
- updated its projection from each update's own result, guarded by a sequence number;
- started a repair thread for each failed write (bounded to 16), and ran a full reconcile at startup.

The fault suite still found a hole: a dead API leaves the projection behind until something repairs it. The second pass narrowed the projection to the review queue (oldest first, not-in filter, which cleat can't serve: #4541). It still needs a reconcile and has a ghost-row residual.

**Checked:** event-triggers (`/api/events/publish`, `/api/events/subscriptions`) routes published events *to start workflows*. `/events/{stream_id}/stream` is token streaming. Neither is a feed of state changes.

**Proposal.** `GET /api/workflows/changes?def_name=<d>&after=<cursor>&limit=<n>`:
- returns `[{run_id, state_version, status, created_at, state}]` in commit order, plus a `next` cursor;
- offers long-poll (`wait=30s`) or SSE;
- **semantics:** at least once, ordered per run, resumable from any retained cursor. A consumer keeps `(run_id, state_version)` and ignores older versions, so a projection is idempotent by construction. The feed's retention is a setting, and if a cursor is too old the consumer gets a `410` and resyncs from the list.
- **sealed payloads:** the feed returns decrypted state to an authorized key, the same as `/query`.

**Why it matters.** It turns "cleat can't serve this read" from a second store the app must keep consistent into a derived store that's correct by construction. It's also what a search index, an analytics sink or a cache would want. Depends on `state_version` (#4552).

**Removes from the prior-auth app:** the repair threads, `reconcile`, and the ghost-row handling. The queue table would be fed by the feed.

## The design it depends on: #4552, Read-your-writes for query state: a monotonic state_version on run reads, and min_state_version on /query and lists

**Problem.** A client that has just written (start, or an update whose promise settled) can't ask cleat for "state at least as new as my write". Query state is published at segment end, and the promise can settle first (#4546). A started run can be missing from a list for 40–90 ms at p50, and for seconds under load.
- **Measured** on the prior-auth app (`release/v0.6.0` at `70e51029`): 12 of 100 list reads right after a claim were stale on a loaded run, and 32 of 32 list reads right after a `201` missed the new run.
- **The app's workaround** is a bounded `/query` polling barrier in `start` and `update`, which costs +60–70 ms per submit. On a stack that had run ~900 requests, it hit 53 barrier timeouts in one acceptance run.

**Proposal.**
1. **Every published query state carries `state_version`**, a per-run counter that increases at each publish. It's returned on `GET /api/workflows/{id}`, on `/query`, on list items (with #4541's `include=state`), and in an update's settled promise and the start response.
2. **`?min_state_version=<n>`** on `/query` and `GET /api/workflows/{id}` waits until the run's published version is at least `n`, with a bounded wait and a `409`/`425` on timeout, rather than returning stale state.
3. **On lists, `?consistent_after=<run_id>:<n>`** (or a tenant-level publish cursor), so "the list as of my last write" is one call.

**Why this and not only #4546.** #4546 fixes ordering for the updater itself. `state_version` also lets any other reader (another API replica, a cache, a projection fed from #4553) reason about freshness, and it's the cursor the change feed needs.

**Removes from the prior-auth app:** the barrier (`CLEAT_FIRST_BARRIER_CAP_S`), its timeout handling, and the extra `GET` per submit (with #4548).

### Comment 1 on #4552

The design for this issue and #4546 together is in one comment on #4546 (section 5 is this issue's `state_version` and `min_state_version`; section 4 is the settlement-time publish that #4546 needs first). No code is written yet.

### Comment 2 on #4552

Starting this one now that #4546 has merged (`479c1f7b`). I am claiming it outright; the design is section 5 of [the comment on #4546](https://github.com/cleat-team/cleat/issues/4546#issuecomment-7295699921), with the section 8 answers applied: `409` with `detail: state_version_not_reached` (and `state_version_unreachable` at once for a terminal run below `n`), `wait_ms` default 5000 and maximum 30000, polling the run's primary-key row from 10 ms backing off to 100 ms, no LISTEN/NOTIFY, and a cap on concurrent waiters refused with `429`.

What the PR will carry, so it can be disagreed with now:

- One migration per dialect adding `query_state_version BIGINT NOT NULL DEFAULT 0`, bumped in the same statement as every write of `query_state`; `state_version` on the run read, on `/query` (body and `X-State-Version`) and on list items asked for with `include=state`; `min_state_version` on the run read and on `/query`; the Go and Python client fields.
- **The 256 for the waiter cap is a guess, and the PR will say so.** Before the PR I will measure 256 concurrent waiters against one PostgreSQL (CPU, goroutines, database connections, at 1, 16, 64 and 256 waiters, next to a control that polls), and post the table in this thread. It will be a constant, not a flag.
- The docs for the update section gain one clause that #4546's review asked for and that was held back so as not to void a review in progress: an update promise rejected with "the update ran but its outcome could not be stored" means the handler **ran**, so a client should not retry it blindly.

Not in this PR, as in the design: a tenant-wide cursor (#4553), a version on the start response or on settled promises, and a `consistent_after` on lists.


## For this task

**Deliverable: one new file, `docs/design/change-feed.md`, status "Proposal", and one PR to `develop`** (`Refs #4553`, on a line of its own, followed by "Does not close it: the issue closes when the feature ships"; milestone 0.7.0; `no-changelog: design document, not user-visible`). **No code, no tests, no migrations, nothing outside that file.**

**Read first:**
1. The proposal, #4553 (copied below): `GET /api/workflows/changes?def_name&after&limit`, at-least-once, ordered per run, resumable, `410` on an expired cursor, sealed payloads decrypted for an authorized key.
2. #4552, the `state_version` / `min_state_version` design (copied below, with its claim and plan comment). **It is in progress: treat what it defines as given, and say which of its statements the feed relies on.** Do not change it.
3. `docs/design/resident-suspended-runs.md` and `docs/design/replay-step-dispatcher.md`: **the house style** (headings, how options and a recommendation are laid out, status line, how code is referred to).
4. The code the feed touches, which you read yourself: the query path (`/query`, and how it decrypts sealed payloads for an authorized key), the list API, the run and event tables per dialect, the migrations, row-level security on the multi-tenant tables, and the repository's design documents on MySQL's multi-tenancy limits.

**Labelling is the rule of this document.** **Mark every claim READ (with the file and line, or the function) or INFERRED.** **Make no claim about running behaviour without a measurement:** write "not measured", and say what would measure it, with the query or the test. **A reviewer who finds a claim without a mark, or a claim about running behaviour without a measurement or "not measured", raises it as a BLOCKER:** the rule of this document is that there are none.

**The document must decide each of these, with options, trade-offs and a recommendation for each:**
1. **The cursor and commit order.** A per-definition feed in *commit order* has the classic gap problem: auto-increment ids and sequence values are assigned before commit, so a consumer that has read past id N can miss a row that commits later with an id below N. State, for each dialect (PostgreSQL, SQL Server, and MySQL where multi-row feeds apply; MySQL's multi-tenancy limits are in the repository's design documents), how the feed gets a cursor that cannot skip a committed row. Options to weigh at least: a visibility bound such as the oldest in-flight transaction; a commit-sequence or outbox table written in the same transaction; row versions. Say what each costs on the write path.
2. **What the feed row is:** `{run_id, state_version, status, created_at, state}`. Whether the feed is a table of its own (an outbox) or a view over the existing rows. Per-run ordering, and how the consumer's `(run_id, state_version)` rule makes it idempotent.
3. **Retention and the `410`:** where retention is set, what "too old" means, and how a consumer resyncs from the list API.
4. **Delivery:** long-poll versus server-sent events (one first), the limits (page size, wait), and the cost of N idle consumers. **Do not hand-wave the poll loop:** give the per-poll query and say what to measure.
5. **Security:** tenant isolation under row-level security; sealed payloads decrypted for an authorized key **exactly as `/query` does it (name the code path)**; what a feed consumer's key may see; the audit story.
6. **The write-path cost** of publishing into the feed on every state change, and the read-path cost; what to measure before building.
7. **A slicing into PRs:** smallest first, each reversible, with the tests each needs. And **a list of open questions for the maintainers**, each with your recommended answer.

**Out of scope:** the implementation; any change to #4552's design; the SDK surfaces.

**Standard process.** The status stays "Proposal": a maintainer reads it and decides afterwards.

## Acceptance

- `docs/design/change-feed.md` exists, in the house style, with status "Proposal", and answers each of the seven points above with options, trade-offs and a recommendation.
- Every claim is marked READ (with the location) or INFERRED, and nothing about running behaviour is stated without "not measured" and what would measure it.
- It names which statements of #4552 the feed relies on, and changes none of them.
- The PR touches only that file, and its body lists what you read (file and function), and what you could not settle.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled, here READ or INFERRED (see below);
  - a change needs a `changelog.d` fragment or a `no-changelog: <reason>` line. This one is a design document: `no-changelog: design document, not user-visible`.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **Docs only.** The one file below. No code, no tests, no migrations, no scripts, no config.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. **This task needs no container, no database and no build at all.** If you start a container anyway, remove it with `docker rm -f -v`, and say in the PR body what you created.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.
