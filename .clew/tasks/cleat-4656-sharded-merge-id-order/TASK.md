cleat#4656: the sharded listing merge orders run ids the way each shard does — not as raw bytes — or the assumption is stated where the merge can read it

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/sharded_store.go` (the listing merge and its comparator) and/or the id creation guard, the per-dialect ordering path it must agree with (`engine/workflow_list_query.go` is read, not changed, unless the chosen fix needs it), their tests, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes the sharded/listing path (the read-model line, #4552's `state_version` included): if you find one open when you start, stop and say so. No migration for the fixes proposed here — say so if your chosen fix would need one.**

## Why this task exists

cleat#4656: the sharded merge compares ids **as bytes** while each shard's SQL pages with `created_at, id` under **that column's collation**. Read: `ShardedStore.ListWorkflows` (`engine/sharded_store.go:1062`), the merge loop (`:1088-1110`) and the comparator (`:1123-1134`, tie-break `return a.ID < b.ID` / `> b.ID`); the per-shard query builds its cursor under `engine/workflow_list_query.go:338` (`workflowListOrder`) and `:364` (`applyWorkflowListAfter`), whose comment (`:361-363`) says the comparison and `ORDER BY` share the table collation so they cannot disagree. **They can disagree with the merge:** PostgreSQL's `workflow_leases.id text` is deterministic (bytes), but MySQL's `varchar(255)` carries the table default `utf8mb4_0900_ai_ci` (case- and accent-insensitive, `migrations/mysql/001_schema.sql:331`) and SQL Server's `nvarchar(255)` the database default (`migrations/mssql/001_schema.sql:307`). Two ids differing only by case order one way in a MySQL shard and the other way in the byte comparator, so a merged, paged list can repeat or drop an entry at the seam.

**Read at your head, and quote what you find:** the comparator and the merge; each dialect's id column, collation and listing SQL; **who supplies a run id** (minted by the engine from a known alphabet, or accepted from clients — `StartNewRun` and any API that names an id); the existing tests `engine/sharded_list_merge_test.go:42`, `engine/a_keyset_listing_on_postgres_and_across_shards_test.go:21`, `engine/sharded_store_test.go:2480` (PostgreSQL-only today).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4656` on a line of its own, whose body says "Closes nothing."**

1. **Decide on evidence, from the issue's three options** — constrain ids, return an ordering key, or state the assumption — and give the reason yours is the right one **from who supplies ids**: if every id is engine-minted from a lowercase-safe alphabet, a guard at creation (plus a test that a non-conforming id is refused or normalised) makes the byte comparator correct by construction; if clients may supply ids, say so and take one of the other options or document the assumption where the merge reads it. A fix does not widen the comparator to emulate three collations.
2. **Show the divergence before the fix:** two shards, mixed-case ids, a paged listing that repeats or drops an entry at the seam — on MySQL (or SQL Server) if the suites can run it there, or the smallest measured form that demonstrates the collation difference plus the comparator's opposite order; if a dialect cannot run in the time box, say UNMEASURED for it and state what would measure it.
3. **Tests, each falsified by a named mutant (red test names in the PR body):**
   - the seam case above passes after the fix. **Mutant: restore the byte comparator with mixed-case ids reachable → red.**
   - the existing PostgreSQL merge tests stay green (quote one).
   - if ids are constrained: a non-conforming id is refused/normalised. **Mutant: accept any id → red.**
4. **Per-dialect runs** for any test over `registeredBackends`: only that DSN, skips read, the 4-line skip-ledger fragment in the same commit.
5. **One `changelog.d/` fragment** (`fixed:` — the sharded merge agrees with each shard's ordering).

**Not for this task:** changing a column's collation (a migration); the keyset SQL; the read-model fields (#4552); any other listing path.

## Acceptance

- The chosen fix is justified from who supplies ids; the divergence is shown before and gone after, or UNMEASURED with what would measure it; the mutants are red and named; the PostgreSQL tests stay green.
- `gofmt`, `go vet`, the sets you state; per-dialect runs and skip-ledger fragments where the tests are dialect-gated.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
