-- cleat migration 031 (SQL Server): the change feed is written by a trigger (cleat#4553, producers, part two; design docs/design/change-feed.md sections 4, 5 and 10).
--
-- The SQL Server counterpart of migrations/postgres/016. 026 created the tables, the switch and the epoch and left the switch OFF; this file adds the one trigger that writes the rows.
-- THE SWITCH STAYS OFF AND THE EPOCH IS NOT TOUCHED. Nothing here calls admin.change_feed_enable.
--
-- WHEN 026 SAYS "027" OR "THE NEXT MIGRATION" ABOUT THE TRIGGER, IT MEANS THIS FILE. 026 is applied and is not edited; 027 is an unrelated migration.
--
-- WHICH MECHANISM WRITES THE ROWS (READ): this trigger, and only this trigger. cleat#4789 rewrote four bare OUTPUT statements to OUTPUT ... INTO @t (engine/mssql_lifecycle.go,
-- engine/mssql_defer_phase.go) because SQL Server refuses a bare OUTPUT on a table with an enabled trigger of that DML type (Msg 334). It did not insert outbox rows explicitly,
-- so there is no explicit write to reconcile and no double write. engine/the_change_feed_outbox_has_one_writer_on_sql_server_test.go keeps it that way.
--
-- ONE STATEMENT TRIGGER, AFTER INSERT, UPDATE, DELETE, SET-BASED. PostgreSQL has four row triggers calling one function; T-SQL cannot share the head and coalescing logic across
-- several triggers without a table-typed procedure, and one trigger reads `inserted` and `deleted` once per statement. It emits per row of those pseudo-tables.
--
-- WHAT EMITS (design section 5), the rule PostgreSQL 016 uses:
--   INSERT                       kind 'created'.
--   DELETE                       kind 'deleted' (a tombstone): status and state NULL, def_name and state_version from the deleted row.
--   UPDATE, status changed       kind 'changed', EXCEPT when old and new status are both in {ready, running}: a claim, a reclaim or a release happens once per attempt and emits nothing.
--   UPDATE, query_state changed  kind 'changed'. "Changed" is the comparison 022 uses for query_state_version: Latin1_General_100_BIN2 with NULL handled explicitly, so a change of letter
--                                case counts and "the feed saw a change" agrees with "the version moved". BIN2 ignores trailing spaces; that is accepted for JSON.
--   Anything else (a heartbeat, next_wake_at alone, a parent wake) returns at UPDATE() before any lock is taken.
-- A FINDING, copied from 016 because it holds here too: a run that owes a defer phase sits in 'terminating', and terminating <-> running is NOT a {ready, running} move, so its claim,
-- reap and release DO emit when the feed is on. The design said the claim never reaches the switch lock; for those runs it does. Built as the design's rule says.
--
-- THE SWITCH (D1, DEVIATION from design section 10, which says sp_getapplock in Shared mode). 026's admin.change_feed_enable and _disable take NO applock: they UPDATE
-- dbo.change_feed_meta, which takes X on its one row, and 026 says that update "waits for every in-flight writer that read it with HOLDLOCK". A shared applock here would conflict with
-- nothing enable takes, so enable would not wait. The trigger therefore reads the row WITH (HOLDLOCK), after the transition test, so a heartbeat or a claim never touches it. The S lock is
-- held to commit; it is compatible with other writers and incompatible with enable's X. No writer writes the row, so there is no S -> X upgrade. engine/the_change_feed_switch_waits_for_a_writer_on_sql_server_test.go
-- measures that enable waits for a writer that read "off", with read-committed-snapshot off AND on.
-- Off, or no meta row: emit nothing and never fail the caller.
-- A LATER UPDATE OF dbo.change_feed_meta (a retention setter that lives on that row, for one) waits for every in-flight qualifying writer for the same reason enable does, and new writers queue
-- behind it; the 032 task should account for that. engine/the_change_feed_switch_waits_for_a_writer_on_sql_server_test.go pins that a heartbeat and a claim never take the lock.
--
-- COALESCING, ONE ROW PER TRANSACTION THAT CHANGES A RUN (design section 5, option (a)). workflow_change_heads (tenant_id, run_id) holds change_seq, last_status, last_xact, last_token. The trigger
-- creates the head if absent, then reads it WITH (UPDLOCK, ROWLOCK, FORCESEEK), which serialises change_seq per run and holds to commit. If the head's last_token equals this transaction's token, the
-- transaction already emitted for the run and that row is rewritten instead of a second one added: kind precedence deleted > created > changed; status and state are the latest.
--   token = CONCAT(CURRENT_TRANSACTION_ID(), ':', @@SPID, ':', the session's login_time, style 126).
-- CURRENT_TRANSACTION_ID() alone is not unique across a restart of the server, so the session and its login time are added (PostgreSQL 016 uses now() for the same reason). MEASURED 2026-12-08
-- on SQL Server 2022 (the 2022-latest image) with a login that is a member of nothing but a database user: sys.dm_exec_sessions returns the caller's own session row without VIEW SERVER STATE,
-- CURRENT_TRANSACTION_ID() is the same across two batches of one transaction and different in the next. Stated limit, UNMEASURED: login_time has millisecond resolution, so a restart that reuses a
-- transaction id, a session id and a login millisecond would coalesce wrongly; the effect is one fewer row for one run, in the direction design section 5 already names.
-- last_xact is written for parity with PostgreSQL's head and for diagnosis; nothing reads it today, the coalescing test reads last_token. A reader or sweeper task may use it, or drop it.
-- No HOLDLOCK on the heads, UPDLOCK only: it forces a locking read under read-committed-snapshot, holds to commit, and takes no key-range locks.
-- Every head and outbox row of a run is written only inside the trigger of a statement that already holds X on that run's workflow_instances row, so two writers of one run are already serialised.
--
-- WHAT A WRITING PRINCIPAL NEEDS. The trigger runs as the CALLER: a DML trigger does not get ownership chaining here (MEASURED 2026-09-16, engine/testutil/mssql_row_disappearance.go:112-117).
--   * From the moment THIS FILE IS APPLIED, with the feed OFF: SELECT on dbo.change_feed_meta, for every principal that writes dbo.workflow_instances and changes a status or a state.
--   * Once the feed is on: INSERT, SELECT and UPDATE on dbo.workflow_changes and dbo.workflow_change_heads as well.
-- 026 grants all of these to cleat_app_role, so the application is unaffected. A principal outside that role (an operator's own login with DML on workflow_instances) gets a permission error on its
-- first qualifying write after this file is applied, and a second one after enable. Grant it SELECT on change_feed_meta first. The 'off needs only SELECT on meta' half is READ from the trigger's order, UNMEASURED.
--
-- TRUNCATE bypasses triggers. It is used only by 026's two switch procedures, on the feed's own tables (re-derive: git grep -n -i truncate -- engine cmd migrations/mssql | grep -v _test).
-- admin.drop_tenant (026) deletes workflow_instances first, which fires this trigger and writes tombstones, then deletes the three feed tables, which removes them.
--
-- RE-RUNNABLE: CREATE OR ALTER TRIGGER. The file holds no routine and no security policy.

CREATE OR ALTER TRIGGER dbo.trg_workflow_instances_change_feed
ON dbo.workflow_instances
AFTER INSERT, UPDATE, DELETE
AS
BEGIN
    -- The caller's RowsAffected and @@ROWCOUNT stay the statement's own, and no statement here returns a result set.
    SET NOCOUNT ON;

    -- 0. REACHED BY EVERY ZERO-ROW STATEMENT, AND REDUNDANT. A SQL Server DML trigger fires once per statement even when the statement affected no row (a fenced UPDATE that lost its fence is
    --    the routine case), with `inserted` and `deleted` both empty. Without this line that case would build an empty @c and leave at the `IF NOT EXISTS (SELECT 1 FROM @c) RETURN` below, taking
    --    no lock: measured as a mutant that removes this line and stays green. Kept as the cheap early exit, the standard first line of a trigger.
    IF NOT EXISTS (SELECT 1 FROM inserted) AND NOT EXISTS (SELECT 1 FROM deleted) RETURN;

    DECLARE @c TABLE (
        tenant_id      uniqueidentifier  NOT NULL,
        run_id         nvarchar(255)     NOT NULL,
        kind           nvarchar(16)      NOT NULL,
        def_name       nvarchar(255)     NOT NULL,
        status         nvarchar(32)      NULL,
        state          nvarchar(max)     NULL,
        state_version  bigint            NOT NULL,
        run_created_at datetimeoffset(7) NULL,
        PRIMARY KEY (tenant_id, run_id));

    -- 1. The transition test. No lock has been taken, so a heartbeat, a claim of a run that owes no defer phase and a release all stop here.
    IF EXISTS (SELECT 1 FROM inserted)
    BEGIN
        IF EXISTS (SELECT 1 FROM deleted)
        BEGIN
            IF NOT (UPDATE(status) OR UPDATE(query_state)) RETURN;
            INSERT INTO @c (tenant_id, run_id, kind, def_name, status, state, state_version, run_created_at)
            SELECT i.tenant_id, i.id, N'changed', i.def_name, i.status, i.query_state, i.query_state_version, i.created_at
              FROM inserted i
              JOIN deleted d ON d.id = i.id
             WHERE (d.status <> i.status
                    AND NOT (d.status IN (N'ready', N'running') AND i.status IN (N'ready', N'running')))
                OR (   (d.query_state IS NULL AND i.query_state IS NOT NULL)
                    OR (d.query_state IS NOT NULL AND i.query_state IS NULL)
                    OR (d.query_state IS NOT NULL AND i.query_state IS NOT NULL
                        AND d.query_state COLLATE Latin1_General_100_BIN2 <> i.query_state COLLATE Latin1_General_100_BIN2));
        END
        ELSE
            INSERT INTO @c (tenant_id, run_id, kind, def_name, status, state, state_version, run_created_at)
            SELECT tenant_id, id, N'created', def_name, status, query_state, query_state_version, created_at FROM inserted;
    END
    ELSE
        INSERT INTO @c (tenant_id, run_id, kind, def_name, status, state, state_version, run_created_at)
        SELECT tenant_id, id, N'deleted', def_name, NULL, NULL, query_state_version, created_at FROM deleted;

    IF NOT EXISTS (SELECT 1 FROM @c) RETURN;

    -- 2. The switch: S on the one row, held to commit, so admin.change_feed_enable/_disable (X on it) wait for this transaction.
    DECLARE @enabled bit;
    SELECT @enabled = enabled FROM dbo.change_feed_meta WITH (HOLDLOCK) WHERE id = 1;
    IF @enabled IS NULL OR @enabled = 0 RETURN;

    -- 3. This transaction's token.
    DECLARE @xact bigint = CURRENT_TRANSACTION_ID();
    DECLARE @token nvarchar(80) = CONCAT(CONVERT(nvarchar(20), @xact), N':', CONVERT(nvarchar(10), @@SPID), N':',
        (SELECT CONVERT(nvarchar(34), s.login_time, 126) FROM sys.dm_exec_sessions s WHERE s.session_id = @@SPID));

    -- 4. The heads: create the absent ones, then lock and read all of them.
    INSERT INTO dbo.workflow_change_heads (tenant_id, run_id)
    SELECT c.tenant_id, c.run_id FROM @c c
     WHERE NOT EXISTS (SELECT 1 FROM dbo.workflow_change_heads h WITH (UPDLOCK, ROWLOCK)
                        WHERE h.tenant_id = c.tenant_id AND h.run_id = c.run_id);

    DECLARE @h TABLE (
        tenant_id  uniqueidentifier NOT NULL,
        run_id     nvarchar(255)    NOT NULL,
        change_seq bigint           NOT NULL,
        merge_into bit              NOT NULL,
        PRIMARY KEY (tenant_id, run_id));
    INSERT INTO @h (tenant_id, run_id, change_seq, merge_into)
    SELECT h.tenant_id, h.run_id, h.change_seq,
           CASE WHEN h.change_seq > 0 AND h.last_token = @token THEN 1 ELSE 0 END
      FROM @c c
      JOIN dbo.workflow_change_heads h WITH (UPDLOCK, ROWLOCK, FORCESEEK)
        ON h.tenant_id = c.tenant_id AND h.run_id = c.run_id;

    -- 5a. This transaction already emitted for the run: rewrite that row. Not expected, and handled by falling through to a new row: a matching head whose row is gone.
    UPDATE h SET merge_into = 0
      FROM @h h
     WHERE h.merge_into = 1
       AND NOT EXISTS (SELECT 1 FROM dbo.workflow_changes w
                        WHERE w.tenant_id = h.tenant_id AND w.run_id = h.run_id AND w.change_seq = h.change_seq);

    UPDATE w SET kind = CASE WHEN c.kind = N'deleted' THEN N'deleted' WHEN w.kind = N'created' THEN N'created' ELSE c.kind END,
                 status = c.status, state = c.state, state_version = c.state_version,
                 def_name = c.def_name, run_created_at = COALESCE(c.run_created_at, w.run_created_at)
      FROM dbo.workflow_changes w
      JOIN @h h ON h.tenant_id = w.tenant_id AND h.run_id = w.run_id AND h.change_seq = w.change_seq
      JOIN @c c ON c.tenant_id = h.tenant_id AND c.run_id = h.run_id
     WHERE h.merge_into = 1;

    UPDATE hd SET last_status = c.status
      FROM dbo.workflow_change_heads hd
      JOIN @h h ON h.tenant_id = hd.tenant_id AND h.run_id = hd.run_id
      JOIN @c c ON c.tenant_id = hd.tenant_id AND c.run_id = hd.run_id
     WHERE h.merge_into = 1;

    -- 5b. A new row.
    INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, run_created_at, state)
    SELECT c.tenant_id, c.def_name, c.run_id, h.change_seq + 1, c.state_version, c.status, c.kind, c.run_created_at, c.state
      FROM @c c
      JOIN @h h ON h.tenant_id = c.tenant_id AND h.run_id = c.run_id
     WHERE h.merge_into = 0;

    UPDATE hd SET change_seq = h.change_seq + 1, last_status = c.status, last_xact = @xact, last_token = @token,
                  changed_at = SYSDATETIMEOFFSET()
      FROM dbo.workflow_change_heads hd
      JOIN @h h ON h.tenant_id = hd.tenant_id AND h.run_id = hd.run_id
      JOIN @c c ON c.tenant_id = hd.tenant_id AND c.run_id = hd.run_id
     WHERE h.merge_into = 0;
END
GO
