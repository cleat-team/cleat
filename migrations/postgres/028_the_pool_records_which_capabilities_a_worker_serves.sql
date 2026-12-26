-- cleat#4946 slice 3a: which call.* capability ids some worker in the pool has ever served.
--
-- The deploy admission check (design tier-capabilities.md §9.9) refuses a definition whose
-- module requires a call id no served worker provides. That needs a pool-wide fact, and
-- admin.workers cannot carry it: a worker's row is deleted on a clean shutdown (Deregister)
-- and by the expiry sweep (SweepExpired), so "some worker serves this" would collapse into
-- "some worker is live now" and a deploy would start failing across a rolling restart. This
-- table is written at registration and NOTHING deletes from it.
--
-- THE WHOLE TUPLE IS THE KEY, ON PURPOSE (§9.9 item 2). A worker restarts with
-- --enable-workflow-fetch off, and its call.cleat_fetch row flips from `served` to
-- `disabled` while an older row still says `served`. The pool must be able to hold both:
-- a `served` and a `disabled` row for one id coexist, and neither is deleted. An upsert on
-- capability_id alone would silently erase the fact that some worker served the id once,
-- which is the one thing this table exists to remember.
--
-- Insert-if-absent: an existing row is never touched (last_seen_at included). The write is
-- INSERT ... ON CONFLICT DO NOTHING, and the three dialects share no upsert syntax, so each
-- is written out in full rather than guessed from the others.
--
-- disabled_by is NOT NULL DEFAULT '': SQL Server and MySQL refuse NULL in a primary key, so
-- "the whole tuple is the key" is implementable only by spelling a served row's empty source
-- as ''. The engine refuses a `disabled` row with no source (there would be nothing to name).
--
-- In `admin`, so it is shared by every --schema pool in a database, like admin.workers and
-- admin.registered_plugins -- see migration/the_shared_schema_surface_is_a_declared_list_test.go.
--
-- The application role gets SELECT, INSERT and UPDATE, which is all the registration write
-- and the deploy check need, and DELETE is REVOKED from it: "never deleted" is a privilege
-- and not only a promise in this comment, so a future sweep written against it fails with a
-- permission error instead of quietly erasing which ids the pool has served.
--
-- Re-runnable: the whole definition lives in one CREATE TABLE IF NOT EXISTS (no separate
-- ALTER TABLE ... ADD CONSTRAINT), and GRANT/REVOKE are idempotent.
CREATE TABLE IF NOT EXISTS admin.registered_capabilities (
    capability_id text NOT NULL,
    state         text NOT NULL,
    disabled_by   text NOT NULL DEFAULT '',
    first_seen_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT pk_registered_capabilities PRIMARY KEY (capability_id, state, disabled_by),
    CONSTRAINT ck_registered_capabilities_id CHECK (length(capability_id) BETWEEN 1 AND 128),
    CONSTRAINT ck_registered_capabilities_state CHECK (state IN ('served', 'disabled')),
    CONSTRAINT ck_registered_capabilities_disabled_by CHECK (length(disabled_by) <= 128)
);

GRANT SELECT, INSERT, UPDATE ON admin.registered_capabilities TO cleat_app;
REVOKE DELETE ON admin.registered_capabilities FROM cleat_app;
