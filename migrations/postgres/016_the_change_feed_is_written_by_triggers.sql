-- cleat migration 016: the change feed is written by triggers (cleat#4553, slice 1b; design docs/design/change-feed.md sections 4, 5 and 10).
--
-- WITH THE SWITCH OFF (the state migration 014 leaves it in, and the only state this file ever sets) a run behaves as before: the triggers below read `enabled` and return. Nothing in
-- this file turns the feed on; admin.change_feed_enable does, and a test calls it.
--
-- WHERE EACH TRIGGER GOES (READ: migrations/postgres/001_schema.sql, 013, 014). The tables are workflow_leases (status, created_at, no def_name) and workflow_payloads (def_name,
-- query_state, query_state_version from 013, query_state_digest from 014). A run's two rows are created lease first, then payload (insertLeaseAndPayloadRows, engine/store_lifecycle.go).
--   change_feed_created  AFTER INSERT ON workflow_payloads            kind 'created'. The payload row carries def_name, so the row can name the definition; the lease already exists.
--   change_feed_status   AFTER UPDATE OF status ON workflow_leases     kind 'changed'. WHEN the status changed and not (old and new both in ready, running).
--   change_feed_state    AFTER UPDATE OF query_state ON workflow_payloads   kind 'changed'. WHEN the stored value differs (a sealed state differs on every write: see the digest).
--   change_feed_deleted  AFTER DELETE ON workflow_payloads            kind 'deleted' (a tombstone). def_name comes from OLD, so it does not depend on the order PostgreSQL
--                                                                     fires the cascades from workflow_instances.
-- All four call one function, change_feed_capture(), which is SECURITY INVOKER with search_path = pg_catalog and names every table through format('%I.<table>', TG_TABLE_SCHEMA),
-- because admin.drop_tenant is SECURITY DEFINER with search_path = pg_catalog and an unqualified name would not resolve there. The function is created in the pool's own schema
-- (unqualified, like finalize_workflow_status), not in admin, so it is not part of the shared-schema surface.
--
-- WHAT EMITS (design section 5, Q4). Every state change; create; delete; every status change except one whose old and new values are both in {ready, running}, which is a claim,
-- a reclaim or a release and happens once per attempt. A claim of a run that owes no defer phase therefore never enters the function, and so never takes the lock below.
-- READ, AND A FINDING: a run that owes a defer phase sits in `terminating`, and the claim selects status IN ('ready', 'terminating') (engine/store_lifecycle.go), and the reap and the
-- release write CASE WHEN pending_terminal_status IS NOT NULL THEN 'terminating' ELSE 'ready' END. So terminating<->running IS a status change under the rule above: it enters the
-- function, takes the shared lock and emits when the feed is on. The design said "the claim never reaches the switch lock"; for those runs it does. Built as the design's rule says.
-- An alternative for a maintainer, not built: also exempt a move between two of {ready, running, terminating} while OLD.pending_terminal_status IS NOT DISTINCT FROM
-- NEW.pending_terminal_status. TestADeferPhaseClaimAndReapEmitUnderTheDesignsRule pins the present counts and flips with that decision.
--
-- THE LOCK (design section 10). Namespace 1668047718, second key pg_catalog.hashtext(TG_TABLE_SCHEMA), SHARED, taken inside the function after the WHEN test, then `enabled` is read.
-- admin.change_feed_enable and _disable take the exclusive side, so they wait for every writer that read the old setting and no writer reads it after they begin.
--
-- COALESCING (design section 5, option (a)): ONE ROW PER TRANSACTION THAT CHANGES A RUN. workflow_change_heads (tenant_id, run_id) records change_seq, last_status,
-- last_state_hmac, last_xact and changed_at. The function takes the head row FOR UPDATE (inserting it first if absent), which serialises change_seq per run and holds to commit.
-- If last_xact = pg_current_xact_id() AND changed_at = now() (now() is the transaction's start time, so the pair cannot recur after a restore reuses an xid), this transaction already
-- emitted for the run and the row is rewritten in place instead of a second one added: kind precedence is deleted > created > changed, and the state and status are the latest.
-- A finalize that sets `done` fires the status trigger (state read from the payload, still the old one) and then the state trigger, so the one row ends as (done, new state).
--
-- THE DIGEST (design section 5, Q5). A sealed state is a fresh ciphertext on every write (a random nonce), so `OLD.query_state IS DISTINCT FROM NEW.query_state` is true for a write
-- of an unchanged state. query_state_digest = '<hex sha256 of the base64 text inside the sealed JSON string>:<hex HMAC-SHA256 of the canonical plaintext under the tenant digest key>',
-- written by every sealed-state writer on the PostgreSQL store (engine/encryption.go queryStateDigest). The canonical plaintext is the bytes the store seals, which every caller produces
-- with marshalQueryState (encoding/json sorts map keys). The function trusts the hmac half only if the binding half equals sha256 of the ciphertext actually stored, and suppresses
-- a state write whose hmac equals the head's last_state_hmac. A writer that omits the digest, or leaves a digest bound to the PREVIOUS ciphertext, costs a redundant row and nothing
-- else: the failure direction is an extra row, never a lost one. A plaintext state needs no digest. After a key rotation the first write of an unchanged state per run emits once more
-- (INFERRED: the digest key derives from the ring's current key, so the hmac differs from the head's).
--
-- WHAT A WRITING ROLE NEEDS. The function is SECURITY INVOKER, so it runs as the role that wrote the run. With the switch off it reads only change_feed_meta (SELECT, granted by 014).
-- With it on it also needs INSERT, SELECT and UPDATE on workflow_changes and workflow_change_heads and USAGE on workflow_changes_seq_seq (all granted by 014). The label for this is
-- INFERRED from the function body and MEASURED by TestATenantRoleNeedsTheFeedGrantsToWriteARunOnceTheTriggersExist.
-- Roles: cleat_dispatcher holds SELECT, UPDATE on workflow_leases (001) and no path writes as it (READ: `git grep -n -E 'SET (LOCAL )?ROLE' -- '*.go'` finds only cleat_sweep, which holds no
-- grant on these tables, and `OWNER TO cleat_dispatcher` names only two read-only admin functions), so no grant to it is added. This file touches no role, so it applies on a
-- cluster where cleat_dispatcher was never created.
--
-- finalize_workflow_status gains an 11th parameter, p_query_state_digest text DEFAULT NULL, because the procedure writes query_state itself and the digest has to arrive in the same
-- statement (a separate earlier UPDATE of workflow_payloads would take the payload row lock before the lease, the reverse of PublishQueryState's order). The 10-argument signature is
-- DROPPED rather than left beside the new one: one definition, so that the three tests that scan the routine's text (TestProcedureMigrationListsAreComplete,
-- TestEveryQueryStateWriterBumpsTheVersion, TestTheDatabaseHasTheLatestDefinitionOfEveryRoutineTheMigrationsShip) see one; and no reachable copy of 013's body, which writes no digest and
-- would leave the previous digest behind an old binary's write (a redundant row, not a lost one). A 10-argument positional call from an old binary still resolves, through the DEFAULT, and
-- writes a NULL digest. 013's text is now history.
--
-- FOUND IN THE TREE (READ 2026-12-01): `git grep -n -i -E 'truncate|session_replication_role' -- engine cmd migrations` finds, outside tests, TRUNCATE only in 014's two switch functions and
-- on the feed's own three tables, and no session_replication_role: no writer bypasses these triggers. A raw `UPDATE` by an operator on the tables does fire them.
--
-- Idempotent (CREATE OR REPLACE, DROP TRIGGER IF EXISTS then CREATE TRIGGER; CREATE OR REPLACE TRIGGER needs PostgreSQL 14). No superuser needed.

CREATE OR REPLACE FUNCTION change_feed_capture() RETURNS trigger
    LANGUAGE plpgsql SECURITY INVOKER SET search_path = pg_catalog
    AS $_$
DECLARE
    s           text := TG_TABLE_SCHEMA;
    v_tenant    uuid;
    v_run       text;
    v_kind      text;
    v_enabled   boolean;
    v_status    text;
    v_created   timestamptz;
    v_def       text;
    v_state     jsonb;
    v_version   bigint;
    v_digest    text;
    v_hmac      text;
    v_seq       bigint;
    v_last_hmac text;
    v_last_xact xid8;
    v_head_at   timestamptz;
    v_xact      xid8 := pg_current_xact_id();
    v_rows      bigint;
BEGIN
    IF TG_OP = 'DELETE' THEN
        v_tenant := OLD.tenant_id; v_run := OLD.id; v_kind := 'deleted';
    ELSE
        v_tenant := NEW.tenant_id; v_run := NEW.id;
        v_kind := CASE WHEN TG_OP = 'INSERT' THEN 'created' ELSE 'changed' END;
    END IF;

    -- The switch, under the shared side of the lock admin.change_feed_enable and _disable take exclusively (014). 1668047718 is 0x636c6366, "clcf".
    PERFORM pg_advisory_xact_lock_shared(1668047718, hashtext(s));
    EXECUTE format('SELECT enabled FROM %I.change_feed_meta', s) INTO v_enabled;
    IF v_enabled IS NOT TRUE THEN RETURN NULL; END IF;     -- off, or the meta row is missing: emit nothing

    -- What the row will say.
    IF TG_OP = 'DELETE' THEN
        v_def := OLD.def_name; v_version := OLD.query_state_version;
        -- Informational: NULL when the cascade has already removed the lease.
        EXECUTE format('SELECT created_at FROM %I.workflow_leases WHERE id = $1 AND tenant_id = $2', s)
            INTO v_created USING v_run, v_tenant;
    ELSE
        EXECUTE format('SELECT status, created_at FROM %I.workflow_leases WHERE id = $1 AND tenant_id = $2', s)
            INTO v_status, v_created USING v_run, v_tenant;
        IF TG_TABLE_NAME = 'workflow_payloads' THEN
            v_def := NEW.def_name; v_state := NEW.query_state; v_version := NEW.query_state_version; v_digest := NEW.query_state_digest;
        ELSE
            EXECUTE format('SELECT def_name, query_state, query_state_version, query_state_digest FROM %I.workflow_payloads WHERE id = $1 AND tenant_id = $2', s)
                INTO v_def, v_state, v_version, v_digest USING v_run, v_tenant;
        END IF;
        -- The hmac counts only if its binding names the ciphertext actually stored.
        IF jsonb_typeof(v_state) = 'string' AND v_digest IS NOT NULL
           AND split_part(v_digest, ':', 1) = encode(sha256(convert_to(v_state #>> '{}', 'UTF8')), 'hex') THEN
            v_hmac := split_part(v_digest, ':', 2);
        END IF;
    END IF;

    -- The head row: create it if absent, then lock it. Its lock serialises change_seq per run, and is held to commit.
    EXECUTE format('INSERT INTO %I.workflow_change_heads (tenant_id, run_id) VALUES ($1, $2) ON CONFLICT (tenant_id, run_id) DO NOTHING', s)
        USING v_tenant, v_run;
    EXECUTE format('SELECT change_seq, last_state_hmac, last_xact, changed_at FROM %I.workflow_change_heads WHERE tenant_id = $1 AND run_id = $2 FOR UPDATE', s)
        INTO v_seq, v_last_hmac, v_last_xact, v_head_at USING v_tenant, v_run;

    IF v_seq > 0 AND v_last_xact = v_xact AND v_head_at = now() THEN
        -- (1) This transaction already emitted for this run: rewrite that row (one row per transaction).
        EXECUTE format($q$UPDATE %I.workflow_changes
                SET kind = CASE WHEN $3::text = 'deleted' THEN 'deleted' WHEN kind = 'created' THEN 'created' ELSE $3::text END,
                    status = $4::text, state = $5::jsonb, state_version = $6::bigint,
                    def_name = COALESCE($7::text, def_name), run_created_at = COALESCE($8::timestamptz, run_created_at)
              WHERE xid = $9::xid8 AND tenant_id = $1 AND run_id = $2 AND change_seq = $10::bigint$q$, s)
            USING v_tenant, v_run, v_kind,
                  CASE WHEN v_kind = 'deleted' THEN NULL ELSE v_status END,
                  CASE WHEN v_kind = 'deleted' THEN NULL ELSE v_state END,
                  v_version, v_def, v_created, v_xact, v_seq;
        GET DIAGNOSTICS v_rows = ROW_COUNT;
        IF v_rows > 0 THEN
            EXECUTE format('UPDATE %I.workflow_change_heads SET last_status = $3, last_state_hmac = $4 WHERE tenant_id = $1 AND run_id = $2', s)
                USING v_tenant, v_run, CASE WHEN v_kind = 'deleted' THEN NULL ELSE v_status END, v_hmac;
            RETURN NULL;
        END IF;
        -- Zero rows is not expected; fall through and insert rather than fail the caller's write.
    ELSIF TG_OP = 'UPDATE' AND TG_TABLE_NAME = 'workflow_payloads' AND v_hmac IS NOT NULL AND v_hmac = v_last_hmac THEN
        -- (2) A sealed state write whose plaintext is the one already emitted: nothing to say.
        RETURN NULL;
    END IF;

    -- (3) A new row.
    EXECUTE format($q$INSERT INTO %I.workflow_changes
              (tenant_id, def_name, run_id, change_seq, state_version, status, kind, run_created_at, state)
              VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)$q$, s)
        USING v_tenant, COALESCE(v_def, ''), v_run, v_seq + 1, v_version,
              CASE WHEN v_kind = 'deleted' THEN NULL ELSE v_status END, v_kind, v_created,
              CASE WHEN v_kind = 'deleted' THEN NULL ELSE v_state END;
    EXECUTE format('UPDATE %I.workflow_change_heads SET change_seq = $3, last_status = $4, last_state_hmac = $5, last_xact = $6, changed_at = now() WHERE tenant_id = $1 AND run_id = $2', s)
        USING v_tenant, v_run, v_seq + 1, CASE WHEN v_kind = 'deleted' THEN NULL ELSE v_status END, v_hmac, v_xact;
    RETURN NULL;
END;
$_$;

DROP TRIGGER IF EXISTS change_feed_created ON workflow_payloads;
CREATE TRIGGER change_feed_created AFTER INSERT ON workflow_payloads
    FOR EACH ROW EXECUTE FUNCTION change_feed_capture();

DROP TRIGGER IF EXISTS change_feed_status ON workflow_leases;
CREATE TRIGGER change_feed_status AFTER UPDATE OF status ON workflow_leases
    FOR EACH ROW
    WHEN (OLD.status IS DISTINCT FROM NEW.status
          AND NOT (OLD.status IN ('ready', 'running') AND NEW.status IN ('ready', 'running')))
    EXECUTE FUNCTION change_feed_capture();

DROP TRIGGER IF EXISTS change_feed_state ON workflow_payloads;
CREATE TRIGGER change_feed_state AFTER UPDATE OF query_state ON workflow_payloads
    FOR EACH ROW WHEN (OLD.query_state IS DISTINCT FROM NEW.query_state)
    EXECUTE FUNCTION change_feed_capture();

DROP TRIGGER IF EXISTS change_feed_deleted ON workflow_payloads;
CREATE TRIGGER change_feed_deleted AFTER DELETE ON workflow_payloads
    FOR EACH ROW EXECUTE FUNCTION change_feed_capture();

DROP FUNCTION IF EXISTS finalize_workflow_status(p_workflow_id text, p_worker_id text, p_generation bigint, p_final_status text, p_result text, p_error_code text, p_error_op text, p_query_state jsonb, p_next_wake_at TIMESTAMPTZ, p_notify_channel text);

CREATE OR REPLACE FUNCTION finalize_workflow_status(p_workflow_id text, p_worker_id text, p_generation bigint, p_final_status text, p_result text, p_error_code text, p_error_op text, p_query_state jsonb, p_next_wake_at TIMESTAMPTZ, p_notify_channel text, p_query_state_digest text DEFAULT NULL) RETURNS boolean
    LANGUAGE plpgsql
    AS $$
DECLARE
    v_rows_updated INT;
    v_parent_workflow_id text;
BEGIN
    -- Update workflow status, fenced on (assigned_to, generation) so a
    -- caller that no longer owns the workflow cannot modify it.
    CASE p_final_status
        WHEN 'done' THEN
            UPDATE workflow_leases
            SET status = 'done',
                completed_by = assigned_to,
                assigned_to = NULL
            WHERE id = p_workflow_id
              AND assigned_to = p_worker_id
              AND generation = p_generation
            RETURNING parent_workflow_id INTO v_parent_workflow_id;

        WHEN 'ready' THEN
            UPDATE workflow_leases
            SET status = 'ready',
                assigned_to = NULL,
                next_wake_at = CASE
                                    WHEN signal_seq <> signal_seq_at_claim
                                      OR signal_consumed_seq <> signal_consumed_at_claim
                                      OR promise_seq <> promise_seq_at_claim
                                    THEN now() ELSE p_next_wake_at END
            WHERE id = p_workflow_id
              AND assigned_to = p_worker_id
              AND generation = p_generation;

        ELSE
            RAISE EXCEPTION 'finalize_workflow_status: unknown final status: %', p_final_status;
    END CASE;

    GET DIAGNOSTICS v_rows_updated = ROW_COUNT;

    IF v_rows_updated > 0 THEN
        CASE p_final_status
            WHEN 'done' THEN
                UPDATE workflow_payloads
                SET result = p_result::jsonb,
                    query_state_version = query_state_version + (query_state IS DISTINCT FROM p_query_state)::int,
                    query_state = p_query_state,
                    query_state_digest = p_query_state_digest,
                    completed_at = now()
                WHERE id = p_workflow_id;

            WHEN 'ready' THEN
                UPDATE workflow_payloads
                SET query_state_version = query_state_version + (query_state IS DISTINCT FROM p_query_state)::int,
                    query_state = p_query_state,
                    query_state_digest = p_query_state_digest
                WHERE id = p_workflow_id;
        END CASE;
    END IF;

    -- Terminal status side-effects -- only run if the fenced UPDATE above
    -- actually matched this caller's (worker_id, generation), and only for
    -- 'done': a real failure never reaches this procedure (cleat#1973), so
    -- there is no 'failed' case left to guard here.
    IF v_rows_updated > 0 AND p_final_status = 'done' THEN
        -- Wake parent workflow atomically.
        IF v_parent_workflow_id IS NOT NULL THEN
            UPDATE workflow_leases
            SET next_wake_at = now()
            WHERE id = v_parent_workflow_id
              AND status IN ('ready', 'suspended');
        END IF;

        -- Delete this workflow's events -- they are no longer needed
        -- for replay once the workflow has reached a terminal state.
        -- This keeps event_history bounded to active workflows only,
        -- preventing unbounded table growth that slows per-step INSERTs.
        DELETE FROM event_history WHERE workflow_id = p_workflow_id;
    END IF;

    -- Dispatch hint
    IF p_notify_channel IS NOT NULL AND p_notify_channel != '' THEN
        PERFORM pg_notify(p_notify_channel, '');
    END IF;

    RETURN v_rows_updated > 0;
END;
$$;

GRANT ALL ON FUNCTION finalize_workflow_status(p_workflow_id text, p_worker_id text, p_generation bigint, p_final_status text, p_result text, p_error_code text, p_error_op text, p_query_state jsonb, p_next_wake_at TIMESTAMPTZ, p_notify_channel text, p_query_state_digest text) TO cleat_app;
