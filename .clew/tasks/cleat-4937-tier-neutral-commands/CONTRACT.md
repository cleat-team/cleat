# Contract: cleat#4937 — author-facing commands over HTTP, build without a database

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat/` (the affected subcommands, the target-selection code #4878 introduced if it has landed, and their tests). If #4878's target interface has not landed on develop yet, build the smallest selection helper this task needs and say so; do not duplicate #4878's design.
- `docs/reference/cli.md`, `changelog.d/<issue>-<slug>.md`.
- **Not**: `cleatctl` (#4936), the deploy path, the worker's existing routes beyond what a new client call needs, the plugin model.

## Measurement first for schedule

Before routing it, run the worker's `/api/schedules` route against the add/list/delete/enable/disable cases (a test harness or the existing admin tests) and state the coverage in the body. Route only what exists; file the rest.

## Build change

- With no target configured and no `--db`/`CLEAT_DATABASE_URL`, `cleat build` must complete for a workflow with no child versions and must not open a database.
- With a child-version lookup needed and no target, it prints one line naming the database read it is about to do.
- A test pins both; the existing `openPostgresDB` guard (`cmd/cleat/db_open_guard_test.go`) must still hold.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each routed command against the worker's actual route (path, method, status codes) and every deferral against a filed issue number.

## Other

- **`Refs #4937`** on its own line. READY, not a draft.
- The body carries: the coverage measurement; the routed set; the deferred set with issue numbers; the build tests; Deviations (or "none"); Not done.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
