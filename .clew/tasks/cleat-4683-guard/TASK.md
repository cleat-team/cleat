cleat#4683: guard cleat_dispatcher in the PostgreSQL baseline through the generator, and let the chain check accept the old 001 checksum (version 1 only)

Build the change for cleat#4683 as the contract below describes. The issue and the maintainers' read of its cause and of the checksum question (a long comment, with its measurements) are copied here as they stood when this task was written. **The comment's "Options" section lists four options: option A was chosen, and the rest of this task says what that means.**

## The issue: #4683, TestTheMigrationSetAppliesWithoutASuperuser fails on a fresh cluster: role cleat_dispatcher does not exist

`TestTheMigrationSetAppliesWithoutASuperuser` (`engine/the_migration_set_applies_without_a_superuser_test.go`) fails on a **fresh PostgreSQL cluster** at its first migration, and passes in CI only because the CI cluster is shared with earlier tests.

**Reproduction (measured 2026-12-01, PostgreSQL 16.16, a new container, nothing run before it):**

    docker run -d --name pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=cleat -p 127.0.0.1::5432 postgres:16
    CLEAT_TEST_POSTGRES='postgres://postgres:postgres@127.0.0.1:<port>/cleat?sslmode=disable' \
      go test ./engine/ -run TestTheMigrationSetAppliesWithoutASuperuser -count=1

    first pass: the migration set does not apply as a non-superuser: migration 001_schema.sql: execute: pq: role "cleat_dispatcher" does not exist (42704)

Run any superuser schema test first in the same cluster (for example `-run TestEveryStoreReadsTheQueryStateVersion`) and the same command passes.

**Cause (read, not separately measured):** `001_schema.sql` creates `cleat_dispatcher` only when the connection is a superuser (it needs `BYPASSRLS`) and otherwise leaves it out with a notice; roles are cluster-global, so on a cluster where an earlier test already created it as a superuser the role exists and the managed-role test goes on to the migrations it was written to check. On a cluster where nothing created it, the test fails at file 001, before reaching any migration.

**Why it matters:** the test is the guard for installing cleat on a managed PostgreSQL, and its result depends on which tests ran before it in the cluster. A reader running it alone (as a developer or a new CI shard would) is told that the migration set does not apply as a non-superuser, which is not what it measured. It should create the role itself as the admin connection, or say `UNMEASURED` when the precondition is absent.

Found while working on #4552. Not in that PR.

### Comment on #4683

> Note for this task: the container recipe below was written for another session. **Use the container name and the rules in this task's Safety section** (one container, named `cleat-cleat-4683-guard-<random>`, disk gates, `docker rm -f -v`); where the recipe says whom to tell, the PR body is where you say it.

**Cause, read from the code on develop `e3a2ff6a` (READ; I did not start a container, as agreed; the failing message and the pass-after-another-test behaviour are the issue body's, MEASURED there). One point changes what the fix should be: this is probably a product defect, and the test is right to fail.**

**What `001_schema.sql` does with `cleat_dispatcher`:**

1. It creates the role only if it is absent, and a refusal is a notice, not an error (`migrations/postgres/001_schema.sql:66-72`: `CREATE ROLE cleat_dispatcher NOLOGIN BYPASSRLS` inside `EXCEPTION WHEN insufficient_privilege THEN RAISE NOTICE`). A non-superuser cannot grant `BYPASSRLS`, so on a managed PostgreSQL the role is never created.
2. It then **uses the role unguarded**, and the first unguarded use fails with the issue's error. READ, in file order:
   - `:2954-2956`: `DO $do$ BEGIN EXECUTE format('GRANT USAGE ON SCHEMA %I TO %I', current_schema(), 'cleat_dispatcher'); END $do$;`, with no exception handler: `role "cleat_dispatcher" does not exist (42704)` is raised and the whole file fails. This is the first reference after the guarded one below, so it is the statement that fails.
   - `:3044`, `:3048`, `:3067`: plain `GRANT SELECT,UPDATE ON TABLE workflow_instances TO cleat_dispatcher;`, the same on `workflow_leases`, and `GRANT SELECT ON TABLE workflow_schedules TO cleat_dispatcher;`. Unguarded as well; they would fail next.
3. The one place that does expect the role to be absent is the function ownership block (`:2362-2389`): it attempts `ALTER FUNCTION ... OWNER TO cleat_dispatcher` and catches `insufficient_privilege OR undefined_object`, and its comment says that guarding on existence alone is the wrong question. The grants above did not get the same treatment.

**Where they came from (READ):** the file's header says it is "GENERATED from a pg_dump of the database built by the previous migrations/postgres chain, then wrapped by hand" (cleat#2059, re-compacted cleat#3347). A `pg_dump` writes the GRANTs as plain statements; the old chain's migrations 023/024/040/073 each guarded the role. The test's own comment records that "the handler itself was verified against a cluster with no cleat_* roles at all, where the full set applies 0-of-72 failing", which is the chain before the compaction; I found no scripted generator in `scripts/`, so the fold was by hand and the grants were not carried over guarded. UNKNOWN: whether the compaction PR checked this on a cluster with no roles. The test comment says it cannot exercise that case, by design ("KNOWN LIMIT OF THIS TEST").

**Why CI is green (READ, matches the issue):** on a cluster where an earlier test has already run `001` as a superuser, `cleat_dispatcher` exists, step 1 is skipped, and every unguarded use finds it. The test even removes the one thing that would paper over it: it excludes `cleat_dispatcher` from the `GRANT ... WITH ADMIN OPTION` loop on purpose (`engine/the_migration_set_applies_without_a_superuser_test.go:134-151`: "On managed PostgreSQL it cannot exist at all"). So the test sets up "the role is absent on managed PostgreSQL" in its comments and depends on it being present in its fixture.

**So the issue's proposed fix is the wrong one.** "Create the role itself as the admin connection, or report UNMEASURED" would make the test pass on a fresh cluster by giving it the role that a managed deployment cannot have, and would hide this. A managed install on a database where nothing created the role as a superuser fails at `001`, by reading. That is the case the test was written for.

**Fix shape (no code, not started):**
1. **(CORRECTED below: not as an in-place edit of `001`.)** In `001_schema.sql`, make the four unguarded uses tolerate an absent role: wrap each in `DO $do$ BEGIN IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cleat_dispatcher') THEN ... END IF; END $do$;` (or the catch-and-notice pattern of `:2385`, which also covers a role that exists but cannot be used). The cross-tenant path then stays off with the existing notice, as `:70` says.
2. Test: keep the test as it is for the case where the role pre-exists, and add the case the test cannot reach today: **drop `cleat_dispatcher` (if it exists and nothing else uses it), or run on a database cluster where it was never created**, as the managed role, and assert the whole set applies. That needs a cluster the test owns: a scratch cluster per run (a container the test starts) or a skip with the reason when the shared cluster already has the role, reported as UNMEASURED rather than green. I would not drop a role on a shared cluster: another test may be using it, as the test's own comment says.
3. Whichever way (2) is done, it needs a PostgreSQL container to see red then green. That is the measurement I would make first: the same command as the issue, the failing statement named, then after the change the whole set applying. (Written before the measurement further down.)

**Where it should go:** a change to `001` is release-affecting (it is the baseline every new install runs), so a maintainer should see the claim before code. Whether managed PostgreSQL is a supported target: a grep of `tiers.yaml`, `README.md` and `docs/` for managed / RDS / Cloud SQL / Aurora found no support claim (its only matches were unrelated words), so by that grep the claim lives in this test's header alone ("The whole migration set applies on managed PostgreSQL, where no superuser"). That is a weak search, not a ruling: if a maintainer says managed PostgreSQL is supported, this is a gap the test was hiding; if not, the test header is the claim that needs to change.

---

## Added 2026-12-01 after a maintainer's rulings: what editing the applied `001` does (READ, nothing run), and the container recipe

**Ruling recorded:** managed PostgreSQL is a supported target (`docs/operations/deploying-to-production.md:130-151` says `001` "says so with a NOTICE and continues" and that `TestTheMigrationSetAppliesWithoutASuperuser` proves it), so the product is wrong and the test is right; do not create the role in the test. The same unguarded GRANTs are in v0.5.0, v0.6.0 and `release/v0.6.1` (a maintainer's read), so it is not a regression and not a 0.6.1 item.

### The checksum question: an in-place edit of `001` makes every existing PostgreSQL database refuse to start. READ, not measured

- The runner records, for every applied version, the file name and the SHA-256 of its bytes (`migration/runner.go:923-930`, `identityOf` in `migration/chain_identity.go`). Before it changes anything it compares them with the binary's, and a version the binary ships "under a different name or checksum" is a **foreign chain** refusal (`chain_identity.go`, the `case row.name.String != want.name || row.checksum.String != want.checksum` arm). It runs at `--migrate-only` and at a normal start (`cmd/cleat-worker/main.go:1200` and `:1830`; `docs/operations/upgrading.md:160-175`). The comparison is on the file's bytes with no normalisation, so one added line in `001` is a different checksum.
- `postgres/001_schema.sql` is byte-identical in `v0.5.0`, `v0.6.0` and develop (`sha256` prefix `00efd767db54` for all three, from `git show <ref>:migrations/postgres/001_schema.sql | sha256sum`), so every PostgreSQL database migrated by a 0.5.0 or later binary carries that one recorded value for version 1. An edited `001` is read against it as "foreign", and the refusal text says to create a fresh database.
- **The migration-version guards do not see this.** `scripts/check_migration_numbers.py` and `scripts/check-migration-versions.sh` compare file NAMES and header numbers (duplicate prefixes, a header naming the wrong number); editing a file's content moves neither. `Runner.Verify`'s behind/equal/ahead answer is by version number too (`runner.go:430-455`). What would catch it is the `Upgrade From v0.5.0 (PostgreSQL)` workflow, which seeds a database with the published 0.5.0 worker and migrates it with the candidate, **on `release/**` branches only** (`upgrading.md:262-270`), so a PR into `develop` does not run it.
- **Two more things stand in the way of an in-place edit, and they are the repo's own rules.** `docs/contributor/migrations.md` ("The rule: the baseline is frozen") says to change schema only by adding a numbered migration, never by editing `001`/`002`/`003`, because they are generated; and `scripts/verify-postgres-baseline.py` (run in `multi-db-ci.yml`) requires the committed `001` and `003` to be byte-identical to a fresh emit of the generator plus the one committed transform (`scripts/postgres-baseline-transforms/b5-narrow-workflow-instances.sql`). A hand edit fails it; a change has to go through the generator's transform. I did not check whether the transform mechanism can express a guard on a GRANT.

### Why a new numbered migration (the frozen-baseline answer) cannot fix this

The failure is **inside `001`**, at its GRANT USAGE (`:2954`), before any later file is reached. A `013_*.sql` that guards or repairs the role runs after the failure that this issue is about. So the usual way to change a baseline (add a file on top) does not apply to a defect in the baseline's own first statements.

### Options for the plan (the choice is not mine; it changes what existing databases do)

- **A. Change `001` through the generator, and let existing databases through.** Add the guard to the generator's output (a new transform) and make the chain check accept a named list of earlier checksums for version 1 (the old `00efd767...`), on the argument that the two files differ only on a cluster where the old one failed, so any database that recorded the old one has the same schema. A runner change in an maintainer-decided mechanism (D18, cleat#3405): needs a maintainer. Costs: a hard-coded allowlist in the runner, and a test that a database seeded by the old `001` still boots.
- **B. Change `001` and require a fresh database, as D18 did for 0.4.0 to 0.5.0.** Simple, honest, and breaks every existing 0.5.0+ PostgreSQL database (the refusal text tells users to start fresh). Whether that is acceptable is a maintainer's call.
- **C. Do not change `001`; make the managed-PostgreSQL claim true another way.** For example the runner (not a migration) creates a plain `cleat_dispatcher NOLOGIN` role without `BYPASSRLS` when it is absent and the connection cannot make the real one. I argue against it: the ALTER FUNCTION OWNER arm of `001` (`:2385`) would then succeed, so the cross-tenant functions would be owned by a role that cannot see across tenants and silently return nothing, instead of the NOTICE and `--claim-strategy=rotate` the docs describe. UNMEASURED; it changes a security-relevant default.
- **D. Change the docs instead:** say a managed install needs the role pre-created by the provider's admin. Contradicts the supported-target ruling.

My recommendation: A, with the old checksum named and tested, if a maintainer is willing to touch the chain check; otherwise B with a maintainer's explicit word. Either way the fix is **not** "guard four statements in the file" alone.

### Container recipe for the role-less cluster (read-only here: nothing has been started)


    # 0. gate: free space, and nobody else's container
    df -g /Users/Shared/localssd | tail -1        # >= 55 free
    docker ps -a --format '{{.Names}}'            # none of mine left over
    # 1. a fresh cluster: no cleat_* roles exist, which is the precondition, so PROVE it
    docker run -d --name cleat-cleat-4683-guard-pg -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=cleat -p 127.0.0.1::5432 postgres:16
    PORT=$(docker port cleat-cleat-4683-guard-pg 5432/tcp | head -1 | sed 's/.*://')
    DSN="postgres://postgres:postgres@127.0.0.1:${PORT}/cleat?sslmode=disable"
    until docker exec cleat-cleat-4683-guard-pg pg_isready -U postgres -q; do sleep 1; done
    docker exec cleat-cleat-4683-guard-pg psql -U postgres -tAc "SELECT count(*) FROM pg_roles WHERE rolname LIKE 'cleat!_%' ESCAPE '!'"   # must print 0
    # 2. known-positive: the failure the issue reports, from this checkout, on develop
    CLEAT_TEST_POSTGRES="$DSN" go test ./engine/ -run TestTheMigrationSetAppliesWithoutASuperuser -count=1 -v 2>&1 | grep -c '^=== RUN'   # >= 1: the pattern selects something
    # expect: FAIL ... migration 001_schema.sql: execute: pq: role "cleat_dispatcher" does not exist (42704)
    # 3. which statement: run 001 as a non-superuser in psql, whose CONTEXT line names the statement
    docker exec cleat-cleat-4683-guard-pg psql -U postgres -c "CREATE ROLE mg LOGIN NOSUPERUSER CREATEDB CREATEROLE PASSWORD 'mg'" -c "CREATE DATABASE mgdb OWNER mg"
    docker exec -i cleat-cleat-4683-guard-pg env PGPASSWORD=mg psql -h 127.0.0.1 -U mg -d mgdb -v ON_ERROR_STOP=1 < migrations/postgres/001_schema.sql 2>&1 | tail -5
    # expect: ERROR role "cleat_dispatcher" does not exist / CONTEXT: SQL statement "GRANT USAGE ON SCHEMA ... TO cleat_dispatcher"
    # 4. negative control, as the issue says: the same command passes once the role exists
    CLEAT_TEST_POSTGRES="$DSN" go test ./engine/ -run TestEveryStoreReadsTheQueryStateVersion -count=1
    CLEAT_TEST_POSTGRES="$DSN" go test ./engine/ -run TestTheMigrationSetAppliesWithoutASuperuser -count=1     # passes now
    # 5. the checksum question, MEASURED (needs two binaries): on a NEW container, apply with the v0.6.0 worker `--migrate-only` as the
    #    superuser (records 001's checksum), then run the candidate worker `--migrate-only` on the same database:
    #    expect "foreign migration chain" naming version 1 if 001's bytes changed; and the UNEDITED develop worker must pass (control).
    # 6. afterwards
    docker rm -f -v cleat-cleat-4683-guard-pg

Step 3's psql is a second reading of the same failure from a different tool: the Go test says only "role does not exist", and the statement is what tells the four unguarded uses apart. The candidate for "first to fail" is the GRANT USAGE (`:2954`); the three table GRANTs after it can only be seen failing once that is guarded, so a guard that fixes one statement is not shown to fix the file until the whole set applies on this cluster.

**For the plan, UNKNOWN until step 5:** whether the refusal reads exactly as `upgrading.md` describes on a database that only the old `001` differs in; and whether `Upgrade From v0.5.0` would stay green under option A.

---

## MEASURED 2026-12-01 ~11:40-11:47Z (one container, `postgres:16` = 16.16, develop `e3a2ff6a`, no PR, no push)

Setup: a fresh cluster, proved role-less first (`SELECT count(*) FROM pg_roles WHERE rolname LIKE 'cleat!_%' ESCAPE '!'` printed **0**). Container and worktree are removed; `docker ps -a` is empty.

**1. The failure, reproduced (known-positive), and the statement named.**
- `go test ./engine/ -run '^TestTheMigrationSetAppliesWithoutASuperuser$' -count=1 -v` alone: `FAIL ... first pass: the migration set does not apply as a non-superuser: migration 001_schema.sql: execute: pq: role "cleat_dispatcher" does not exist (42704)`. The pattern selects the test (`-list` printed it once; `=== RUN` count 1).
- `001_schema.sql` run by `psql -v ON_ERROR_STOP=1` as a CREATEROLE non-superuser: `ERROR: role "cleat_dispatcher" does not exist` / `CONTEXT: SQL statement "GRANT USAGE ON SCHEMA public TO cleat_dispatcher"` / `PL/pgSQL function inline_code_block line 2 at EXECUTE`. So it is the schema GRANT (`:2954`), as read. Before it, the same run printed the NOTICE at `:66-72` (role not created) and, at `:369`, the NOTICE from the ALTER FUNCTION OWNER block (42704): the guarded block works, the unguarded one does not.
- **Control, role present:** `-run '^TestEveryStoreReadsTheQueryStateVersion$'` (superuser, creates the roles) then the same managed-role test: `--- PASS`. The test's result depends on the cluster's history, as the issue says.

**2. The checksum question, MEASURED (steps A-D, same database, `cleat-worker --migrate-only` built from develop).**

| step | what ran | result |
|---|---|---|
| A | develop worker, embedded migrations, fresh database | rc 0; `schema_migrations` row 1 = `001_schema.sql`, checksum `00efd767db54...` |
| B | same worker with `--migrations-dir` holding `001_schema.sql` plus ONE appended comment line | **rc 1, nothing applied:** `foreign migration chain: ... version 1: database has 001_schema.sql (00efd767db54d632...); this binary ships 001_schema.sql (dec544f44075...)` / `Nothing was changed. ... create a fresh database ...` |
| C | `--migrations-dir` with an unedited copy of the tree (control) | rc 0 |
| D | embedded again (control) | rc 0; `schema_migrations` unchanged by B, C and D |

So **an edited `001` is refused by `--migrate-only` on a database the unedited one migrated**, for a one-line comment change. The READ in the section above holds for `--migrate-only`; I did not run the boot path (`main.go:1830` is the same `CheckChain`).

Deviation from your instruction, stated: A used the **develop** worker, not a v0.6.0 binary. v0.6.0 does not build here (`disallowed LTO section` with this Go; it predates `make wasmtime-archive`), and the published v0.6.0 release has darwin/linux zips, which I did not run. What makes A a stand-in is measured, not assumed: `migrations/postgres/001_schema.sql` is byte-identical in v0.6.0 and develop (sha256 prefix `00efd767db54`), `migration/chain_identity.go` is byte-identical (`fc4c413b4c28`), and `runner.go` has the same four record/identity lines. UNKNOWN: a database actually migrated by the published v0.6.0 worker; it should record the same value, by those three facts.

**3. Is guarding the four uses enough? MEASURED with a scratch edit (not the generator, not committed).** I guarded the three table GRANTs and the schema GRANT on the role existing (`DO ... IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname='cleat_dispatcher') ...`) in a scratch copy of `001` and applied `001` then `002`..`013` by `psql -v ON_ERROR_STOP=1` as a fresh CREATEROLE non-superuser on a role-less cluster: **all 13 files applied**, and `cleat_dispatcher` does not exist afterwards (NOTICE path, as documented). The unedited `001` in the same harness stopped at file 001 (rc 3). So those four are the whole blocker in this set, not the first of several. Caveat: psql is not the runner (no per-file transaction, no `search_path` management); a runner run of the guarded files is still owed, and the engine test is the check.

## What this supports and rules out (A/B/C/D)

- **Supports A or B, rules out "edit 001 and nothing else":** a changed `001` is refused on every database that applied the old one (step B), so the guard alone ships a worker that refuses every 0.5.0+ PostgreSQL database.
- **A** (guard in `001` through the generator transform, plus the chain check accepting the old checksum for version 1) is the only one that keeps existing databases working; step B is what its test must flip (seeded by the old `001`, a candidate with the edited one must now boot; the unrelated-checksum case must still be refused).
- **B** (fresh database required) is what step B's refusal text already tells users, so it needs no runner change and breaks every existing database.
- **C** (runner pre-creates a plain `cleat_dispatcher`) is **not measured**; I still argue against it for the reason above. **D** (docs only) contradicts the supported-target ruling.
- Either way the test needs a role-less cluster to mean anything: on the shared one it passes whatever `001` does, which is this issue's whole point. The clew task should carry steps 1 and 3 as its red-then-green check.


## For this task

**Deliverable: one PR to `develop`** (`Closes #4683`; milestone 0.7.0) that does two things together, because neither is safe alone:

1. makes `migrations/postgres/001_schema.sql` apply on a PostgreSQL where the role `cleat_dispatcher` does not exist, **by changing what the baseline generator emits** (not by editing the file by hand); and
2. makes the migration chain check accept the **old** `001_schema.sql` checksum for **version 1 only**, so that every database that already applied the old file keeps starting.

**What is decided (a maintainer chose "option A" of the four the comment below lays out).** Take the comment below as the analysis. In particular: **do not "fix" this by making the test create the role** (a managed PostgreSQL cannot create it, so a test that supplies the role measures nothing about that case), and **do not guard only the four statements and stop**: the comment measures that a changed `001` is refused by every database that applied the old one.

**The old checksum** is `00efd767db54d632c04e111681b2d3a29b43131e4c13beeffda94caec376f9aa` (SHA-256 of the bytes of `migrations/postgres/001_schema.sql`). The comment gives the prefix `00efd767db54`; the full value above is the SHA-256 of that file at `v0.5.0`, `v0.6.0` and `develop` as of this task's writing (READ from the three refs by a maintainer on 2026-12-01). **Recompute it yourself from `git show v0.6.0:migrations/postgres/001_schema.sql | shasum -a 256` and from `v0.5.0`, and say in the PR body that all three agree with the value in the code** (MEASURED, with the command).

**What to build:**

1. **The guards, through the generator.** `001_schema.sql` is GENERATED (`scripts/gen-postgres-baseline.py`), and `scripts/verify-postgres-baseline.py` requires the committed file to be byte-identical to a fresh emit. **Do not hand-edit `001`.** Read how the generator works before choosing a mechanism, and say which you chose and why: `scripts/postgres-baseline-transforms/` holds SQL that is applied to the database **before** it is dumped (read `b5-narrow-workflow-instances.sql`'s header), and a `GRANT` guard is text in the **dump**, so a transform there may not be able to express it. The generator also has text rewrites of the dump (for example the `GRANT` rewrite in `un_freeze_schema` and the block that emits the guarded `ALTER FUNCTION ... OWNER TO cleat_dispatcher`): that may be the place. **Re-read the file at your head and search the whole of every PostgreSQL migration file for the role name and for any other statement that fails when the role is absent: the comment names four uses by line number from another commit, and there may be more.** Use the catch-and-notice pattern the file already uses for the function-ownership block (it catches `insufficient_privilege OR undefined_object`) or an `IF EXISTS (SELECT 1 FROM pg_roles ...)` guard; say which and why. When the role is absent, the cross-tenant path stays off with the notice the file already raises. **If the generator cannot express the guard without a change you judge too large, stop: make no change to `001`, and write what you found in the PR body under "Not done", as a draft PR whose only content is the finding. A reviewer decides.**
2. **`scripts/verify-postgres-baseline.py` stays green** on the regenerated files, and you run it and put the result line in the PR body. Run the generator the way the repository's docs say; if a regeneration changes anything in `001` or `003` **other than the guards**, that is a finding (the committed files were not a fresh emit, or the toolchain differs): say so and do not commit the unrelated change.
3. **The chain check accepts the old checksum for version 1, and only for version 1.** Read `migration/chain_identity.go` (`checkChain`; a version is foreign when "this binary ships that version under a different name or checksum"). Add the smallest mechanism that lets a database whose recorded version 1 is `001_schema.sql` with checksum `00efd767db54d632c04e111681b2d3a29b43131e4c13beeffda94caec376f9aa` pass, **in the same check that serves `--migrate-only` and the normal start** (READ that both go through `CheckChain`: `cmd/cleat-worker/main.go`, name the lines at your head). Requirements, each with a test:
   - a database seeded with version 1 recorded as the old `001` (name and checksum) **boots with the candidate** (no foreign-chain refusal);
   - **an unrelated checksum for version 1 is still refused**, with the existing `foreign migration chain` message;
   - the old checksum recorded for **any other version**, or under a different name, **is still refused**;
   - a database that recorded the **new** `001` passes as before.
   **Decide, say why, and test: does the runner leave the recorded checksum as it is when it accepts the old one, or rewrite it to the new one?** The recommended default is **leave it**: nothing in this task needs the row to change, a rolling upgrade keeps older binaries starting against it, and rewriting would turn an acceptance into a state change. If you choose otherwise, say what reads the row afterwards and what breaks. **Do not edit any other migration file, and do not touch the checksum of any version other than 1.**
4. **A real database seeded by the OLD file boots with the candidate (MEASURED).** On one PostgreSQL container: apply the **old** `001` (take it from `git show v0.6.0:migrations/postgres/001_schema.sql`, do not copy it into the repository) with the runner's own record of it (a worker built from `develop` before your change, or the runner at the parent commit, `--migrate-only`), then run the candidate's `--migrate-only` on the same database. Show the candidate **refusing** it on the code before your change (the `foreign migration chain` line) and **accepting** it after. If you can only seed the row (rewrite the recorded checksum of a database the candidate applied), say so: that measures the check and not that the two files leave the same schema. Do not add a copy of the old `001` to the tree as a test fixture (a large fixture trips repository-wide guards; seed from `git show` in the measurement, and in the test seed only the recorded row).
5. **Red-then-green on a role-less cluster.** The test the issue is about (`engine/the_migration_set_applies_without_a_superuser_test.go`) must be shown **failing** on the unchanged code on a cluster where `cleat_dispatcher` was never created, and **passing** after, on a new such cluster. The comment's container recipe and its measurements are the template (its steps 1 to 3 and the MEASURED section): a fresh `postgres:16`, proved role-less first (`SELECT count(*) FROM pg_roles WHERE rolname LIKE 'cleat!_%' ESCAPE '!'` prints 0), the known-positive failing line naming `001_schema.sql` and the role, then the same command after. **Then add or change the test so that it can see the role-less case on its own and says so when it cannot**: read how the existing test gets its connection and choose the smallest way that works (a test that starts its own scratch container, or a test that runs only when given a DSN for a role-less cluster in a new, named environment variable, and otherwise **skips with a reason that says UNMEASURED**). **Never drop, alter or create a role on a cluster you did not start.** Say in the PR what CI will do with it: if the shared cluster means it skips there, that is a gap, and the maintainers must hear it. The existing test **keeps its meaning** for the case where the role pre-exists: run it on a cluster where the role exists and say what it printed.
6. **Docs.** `docs/contributor/migrations.md` ("The rule: the baseline is frozen") and `docs/operations/upgrading.md` describe the rule and the refusal. Change them to say what is now true: the baseline is changed only through the generator, and version 1 accepts two checksums (the old and the new), and why. One `changelog.d` fragment (a baseline migration is user-visible: say what a managed-PostgreSQL install sees now, and that an existing database is unaffected).

**What you cannot run, and must say so:** the `Upgrade From v0.5.0 (PostgreSQL)` workflow seeds a database with the published 0.5.0 worker and migrates it with the candidate, **on `release/**` branches only**: a PR into `develop` does not run it. Say that in the PR body as UNMEASURED, and say that item 4 above is the substitute and what it does not cover (a worker built from `v0.5.0` does not necessarily build here; do not spend the task on it).

**Out of scope:** any other migration file, in any dialect; the other dialects' baselines; whether managed PostgreSQL is a supported target (decided: it is); `release/v0.6.1` (not touched: the same unguarded statements are in 0.5.0, 0.6.0 and 0.6.1 and are left there); a more general mechanism for accepting earlier checksums (the allowlist is for version 1 and this one value; say in the PR what the next change of a baseline would have to do).

**Which files:** `migrations/postgres/001_schema.sql` (and `003_procedures.sql` only if the generator's fresh emit differs there because of the guards), `scripts/gen-postgres-baseline.py` and/or a new file under `scripts/postgres-baseline-transforms/`, `migration/chain_identity.go` and its tests, the test file(s) for the role-less cluster, `scripts/skip-ledger.d/` fragments if a test skips, `docs/contributor/migrations.md`, `docs/operations/upgrading.md`, and one `changelog.d/cleat-4683-guard.md` fragment.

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

