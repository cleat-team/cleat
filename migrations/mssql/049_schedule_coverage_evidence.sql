-- cleat#5116: current permit evidence and permanent lineage vetoes have
-- separate writers and lifetimes. The platform binds and serializes permits.
IF OBJECT_ID(N'admin.schedule_coverage_state', N'U') IS NULL
    CREATE TABLE admin.schedule_coverage_state (
        deployment_id UNIQUEIDENTIFIER NOT NULL,
        engine_lineage_id UNIQUEIDENTIFIER NOT NULL,
        destination_incarnation_id UNIQUEIDENTIFIER NOT NULL,
        generation_id UNIQUEIDENTIFIER NOT NULL,
        CONSTRAINT pk_schedule_coverage_state PRIMARY KEY (deployment_id, engine_lineage_id)
    );

IF OBJECT_ID(N'admin.schedule_coverage_marks', N'U') IS NULL
    CREATE TABLE admin.schedule_coverage_marks (
        engine_lineage_id UNIQUEIDENTIFIER NOT NULL,
        event_id UNIQUEIDENTIFIER NOT NULL,
        is_sharded BIT NOT NULL,
        is_split BIT NOT NULL,
        affected_engine_lineage_ids NVARCHAR(MAX) COLLATE Latin1_General_100_BIN2 NOT NULL,
        destination_ids NVARCHAR(MAX) COLLATE Latin1_General_100_BIN2 NOT NULL,
        scheduler_destination_id UNIQUEIDENTIFIER NULL,
        recorded_at DATETIMEOFFSET(7) NOT NULL DEFAULT SYSUTCDATETIME(),
        CONSTRAINT pk_schedule_coverage_marks PRIMARY KEY (engine_lineage_id, event_id),
        CHECK (is_sharded = 1 OR is_split = 1),
        CHECK ((is_split = 1 AND scheduler_destination_id IS NOT NULL)
            OR (is_split = 0 AND scheduler_destination_id IS NULL)),
        -- Removing JSON whitespace makes every spelling of an empty array equal to [].
        CHECK (ISJSON(affected_engine_lineage_ids, ARRAY) = 1
            AND REPLACE(REPLACE(REPLACE(REPLACE(affected_engine_lineage_ids, N' ', N''), NCHAR(9), N''), NCHAR(10), N''), NCHAR(13), N'') <> N'[]'),
        CHECK (ISJSON(destination_ids, ARRAY) = 1
            AND REPLACE(REPLACE(REPLACE(REPLACE(destination_ids, N' ', N''), NCHAR(9), N''), NCHAR(10), N''), NCHAR(13), N'') <> N'[]')
    );

IF DATABASE_PRINCIPAL_ID(N'cleat_coverage_publisher') IS NULL
    CREATE ROLE [cleat_coverage_publisher];
IF DATABASE_PRINCIPAL_ID(N'cleat_coverage_mark_writer') IS NULL
    CREATE ROLE [cleat_coverage_mark_writer];
GO

CREATE OR ALTER PROCEDURE admin.record_schedule_coverage_mark
    @engine_lineage_id UNIQUEIDENTIFIER, @event_id UNIQUEIDENTIFIER,
    @is_sharded BIT, @is_split BIT,
    @affected_engine_lineage_ids NVARCHAR(MAX), @destination_ids NVARCHAR(MAX),
    @scheduler_destination_id UNIQUEIDENTIFIER
AS
BEGIN
    SET NOCOUNT ON;
    IF @@TRANCOUNT = 0
        THROW 51000, 'Recording a schedule coverage mark requires an explicit transaction.', 1;

    -- Lock the existing key or its insertion range through caller commit.
    IF NOT EXISTS (
        SELECT 1 FROM admin.schedule_coverage_marks WITH (UPDLOCK, HOLDLOCK)
        WHERE engine_lineage_id = @engine_lineage_id AND event_id = @event_id
    )
    BEGIN
        INSERT INTO admin.schedule_coverage_marks (
            engine_lineage_id, event_id, is_sharded, is_split,
            affected_engine_lineage_ids, destination_ids, scheduler_destination_id
        ) VALUES (
            @engine_lineage_id, @event_id, @is_sharded, @is_split,
            @affected_engine_lineage_ids, @destination_ids, @scheduler_destination_id
        );
        RETURN;
    END;

    -- BIN2 comes from the columns. Length also matters because SQL string
    -- equality pads the shorter operand. Existing rows passed the checks above.
    IF NOT EXISTS (
        SELECT 1 FROM admin.schedule_coverage_marks
        WHERE engine_lineage_id = @engine_lineage_id AND event_id = @event_id
          AND is_sharded = @is_sharded AND is_split = @is_split
          AND affected_engine_lineage_ids = @affected_engine_lineage_ids
          AND DATALENGTH(affected_engine_lineage_ids) = DATALENGTH(@affected_engine_lineage_ids)
          AND destination_ids = @destination_ids
          AND DATALENGTH(destination_ids) = DATALENGTH(@destination_ids)
          AND (scheduler_destination_id = @scheduler_destination_id
              OR (scheduler_destination_id IS NULL AND @scheduler_destination_id IS NULL))
    )
        THROW 51001, 'Schedule coverage mark replay has different evidence.', 1;
END;
GO

-- Object denies override the baseline app grants on the admin schema.
DENY INSERT, UPDATE, DELETE ON [admin].[schedule_coverage_state] TO [cleat_app_role];
DENY INSERT, UPDATE, DELETE ON [admin].[schedule_coverage_marks] TO [cleat_app_role];
DENY EXECUTE ON [admin].[record_schedule_coverage_mark] TO [cleat_app_role];
GRANT SELECT ON [admin].[schedule_coverage_state] TO [cleat_app_role];
GRANT SELECT ON [admin].[schedule_coverage_marks] TO [cleat_app_role];
GRANT SELECT, INSERT, UPDATE, DELETE ON [admin].[schedule_coverage_state] TO [cleat_coverage_publisher];
GRANT EXECUTE ON [admin].[record_schedule_coverage_mark] TO [cleat_coverage_mark_writer];
GO
