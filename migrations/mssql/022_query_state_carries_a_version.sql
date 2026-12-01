-- cleat#4552: a run's published query state carries a version. See migrations/postgres/013 for the full reasoning; this is the same change on workflow_instances,
-- which is where SQL Server keeps query_state.
--
-- Every statement that assigns query_state adds 0 or 1 to query_state_version in the same UPDATE, by a comparison that is BINARY (Latin1_General_100_BIN2) because the
-- default collation would call two documents that differ only in the case of a key equal, and the write would then not move the version. NULL is compared explicitly
-- (NULL = NULL is not true). finalize_workflow_status, replaced below with CREATE OR ALTER, is one of those statements; the body is the 003 body with exactly two
-- assignments added.
--
-- Idempotent: the column is added only when COL_LENGTH says it is absent, and the backfill's `query_state_version = 0` guard makes a second run a no-op for every row it
-- touched. The backfill sets 1 on runs that already hold state, so "wait for the first publish" does not wait on a run that has published.
IF COL_LENGTH(N'dbo.workflow_instances', N'query_state_version') IS NULL
    ALTER TABLE dbo.workflow_instances ADD query_state_version BIGINT NOT NULL CONSTRAINT DF_workflow_instances_query_state_version DEFAULT 0;
GO

-- THE BACKFILL RUNS ONCE PER TENANT, WITH THAT TENANT'S CONTEXT SET. The tenant filter on dbo.workflow_instances is `tenant_id = SESSION_CONTEXT('tenant_id')` with no
-- exemption for a privileged login (migrations/mssql/011 measured that sa, a db_owner, sees 0 rows without it), and a migration runs with no context. A plain UPDATE here
-- therefore matched NOTHING in production: measured 2026-12-01 on SQL Server 2022 on the plain predicate form, from a no-context sa session over two seeded runs, one holding
-- state, the run that holds state still read version 0 after this file had been applied. (The first version of the test applied it through a connection that sees across
-- tenants, which cannot show that.) The tenants visited are the ones in admin.tenants plus the default tenant, the same set 011 visits, and with the same limit: a run in a
-- tenant that has no admin.tenants row is not reached, stays at version 0, and so reads as "published nothing" until its next write moves it. The context and the UPDATE are
-- in ONE batch because the driver resets session state each time a pooled connection is reused, and the context is cleared at the end.
DECLARE @t uniqueidentifier;
DECLARE tenants CURSOR LOCAL FAST_FORWARD FOR
  SELECT tenant_id FROM admin.tenants UNION SELECT CAST('00000000-0000-0000-0000-000000000000' AS uniqueidentifier);
BEGIN TRY
  OPEN tenants;
  FETCH NEXT FROM tenants INTO @t;
  WHILE @@FETCH_STATUS = 0
  BEGIN
    EXEC sp_set_session_context N'tenant_id', @t;
    UPDATE dbo.workflow_instances
       SET query_state_version = 1
     WHERE query_state_version = 0
       AND query_state IS NOT NULL
       AND query_state <> N'{}';
    FETCH NEXT FROM tenants INTO @t;
  END
  CLOSE tenants;
  DEALLOCATE tenants;
  EXEC sp_set_session_context N'tenant_id', NULL;
END TRY
BEGIN CATCH
  EXEC sp_set_session_context N'tenant_id', NULL;
  THROW;
END CATCH;
GO

CREATE OR ALTER PROCEDURE dbo.finalize_workflow_status
    @p_workflow_id      NVARCHAR(255),
    @p_worker_id        NVARCHAR(255),
    @p_generation       BIGINT,
    @p_final_status     NVARCHAR(32),     -- 'done' or 'ready'
    @p_result           NVARCHAR(MAX),
    @p_error_code       NVARCHAR(255),
    @p_error_op         NVARCHAR(255),
    @p_query_state      NVARCHAR(MAX),
    @p_next_wake_at     DATETIMEOFFSET,
    @p_notify_channel   NVARCHAR(255)
AS
BEGIN
    SET NOCOUNT ON;

    DECLARE @rows_updated INT = 0;

    BEGIN TRY
        -- Update workflow status, fenced on (assigned_to, generation) so a
        -- caller that no longer owns the workflow cannot modify it.
        IF @p_final_status = 'done'
        BEGIN
            UPDATE dbo.workflow_instances
            SET status = 'done',
                result = @p_result,
                completed_at = SYSUTCDATETIME(),
                assigned_to = NULL,
                query_state_version = query_state_version + CASE WHEN (query_state IS NULL AND @p_query_state IS NULL)
                    OR query_state COLLATE Latin1_General_100_BIN2 = @p_query_state COLLATE Latin1_General_100_BIN2 THEN 0 ELSE 1 END,
                query_state = @p_query_state
            WHERE id = @p_workflow_id
              AND assigned_to = @p_worker_id
              AND generation = @p_generation;
            SET @rows_updated = @@ROWCOUNT;
        END
        ELSE IF @p_final_status = 'ready'
        BEGIN
            UPDATE dbo.workflow_instances
            SET status = 'ready',
                assigned_to = NULL,
                next_wake_at = CASE
                                    WHEN signal_seq <> signal_seq_at_claim
                                      OR signal_consumed_seq <> signal_consumed_at_claim
                                      OR promise_seq <> promise_seq_at_claim
                                    THEN SYSUTCDATETIME() ELSE @p_next_wake_at END,
                query_state_version = query_state_version + CASE WHEN (query_state IS NULL AND @p_query_state IS NULL)
                    OR query_state COLLATE Latin1_General_100_BIN2 = @p_query_state COLLATE Latin1_General_100_BIN2 THEN 0 ELSE 1 END,
                query_state = @p_query_state
            WHERE id = @p_workflow_id
              AND assigned_to = @p_worker_id
              AND generation = @p_generation;
            SET @rows_updated = @@ROWCOUNT;
        END
        ELSE
        BEGIN
            THROW 50000, 'finalize_workflow_status: unknown final status', 1;
        END

        -- Terminal status side-effects -- only run if the fenced UPDATE
        -- above actually matched this caller's (worker_id, generation), and
        -- only for 'done': a real failure never reaches this procedure
        -- (cleat#1973).
        IF @rows_updated > 0 AND @p_final_status = 'done'
        BEGIN
            -- Wake parent workflow atomically.
            UPDATE dbo.workflow_instances
            SET next_wake_at = SYSUTCDATETIME()
            WHERE id = (
                SELECT parent_workflow_id
                FROM dbo.workflow_instances
                WHERE id = @p_workflow_id
            )
            AND status IN ('ready', 'suspended');


            -- Delete this workflow's events -- they are no longer needed
            -- for replay once the workflow has reached a terminal state.
            -- This keeps event_history bounded to active workflows only,
            -- preventing unbounded table growth that slows per-step INSERTs.
            DELETE FROM dbo.event_history WHERE workflow_id = @p_workflow_id;
        END

        -- Dispatch hint: MSSQL has no native pg_notify equivalent.
        -- External notification (Service Broker, polling, etc.) is handled
        -- by the caller. @p_notify_channel is accepted for interface
        -- compatibility with the PostgreSQL signature.

        -- Report whether the fence held so Go callers can distinguish a
        -- lost fence (normal under reaping) from a real error.
        SELECT CASE WHEN @rows_updated > 0 THEN CAST(1 AS BIT) ELSE CAST(0 AS BIT) END AS fence_held;
    END TRY
    BEGIN CATCH
        THROW;
    END CATCH
END;
GO
