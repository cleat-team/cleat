-- cleat#4552: a run's published query state carries a version, so a reader can ask for state at least as new as one it has already seen.
--
-- query_state_version counts the writes that CHANGED query_state: it is 0 until the run first publishes, and every statement that assigns query_state adds
-- `(query_state IS DISTINCT FROM <the new value>)::int` in the same UPDATE, so a write that stores what was already stored does not move it. It never goes down
-- and it has gaps in no useful sense: a reader may rely on "version >= n means a state at least as new as version n", and on nothing about what equal versions mean.
-- It lives next to the column it describes, on workflow_payloads.
--
-- Every writer of query_state is listed by TestEveryQueryStateWriterBumpsTheVersion (a scan of the SQL text) and driven by
-- TestQueryStateVersionMovesOnlyWhenTheStateChanges (which runs each writer path on a real database); finalize_workflow_status, replaced below, is one of them.
-- The replacement below is the 003 body with exactly two UPDATEs changed; nothing else in it moves.
--
-- Backfill: a run that published before this migration carries state and would read as version 0, so a client waiting for "the first publish" would wait on a
-- run that had already published. Runs holding any state are set to 1. It rewrites those rows once; the guard `query_state_version = 0` makes a second run a no-op for
-- every row it already touched.
--
-- Idempotent.
ALTER TABLE workflow_payloads ADD COLUMN IF NOT EXISTS query_state_version bigint NOT NULL DEFAULT 0;

UPDATE workflow_payloads
   SET query_state_version = 1
 WHERE query_state_version = 0
   AND query_state IS NOT NULL
   AND query_state <> '{}'::jsonb;

CREATE OR REPLACE FUNCTION finalize_workflow_status(p_workflow_id text, p_worker_id text, p_generation bigint, p_final_status text, p_result text, p_error_code text, p_error_op text, p_query_state jsonb, p_next_wake_at TIMESTAMPTZ, p_notify_channel text) RETURNS boolean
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
                    completed_at = now()
                WHERE id = p_workflow_id;

            WHEN 'ready' THEN
                UPDATE workflow_payloads
                SET query_state_version = query_state_version + (query_state IS DISTINCT FROM p_query_state)::int,
                    query_state = p_query_state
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

GRANT ALL ON FUNCTION finalize_workflow_status(p_workflow_id text, p_worker_id text, p_generation bigint, p_final_status text, p_result text, p_error_code text, p_error_op text, p_query_state jsonb, p_next_wake_at TIMESTAMPTZ, p_notify_channel text) TO cleat_app;
