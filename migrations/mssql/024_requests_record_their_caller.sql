-- cleat#4514: an update request and a signal record the authenticated caller at admission (design rows 2 and 3).
--
-- One nullable column per request table, holding the caller document's TEXT, {"sub":"<subject>"}. It is copied
-- unchanged onto the history event and nothing decodes it (design row 8: a later field inside the same document
-- must verify without a second read-side release), so it is NVARCHAR(MAX), matching the payload column beside it
-- (001_schema.sql) with deliberately NO isjson CHECK: the store never validates the document, and a later release
-- may widen what it holds without a migration.
--
-- NULL is "no caller" and there is no backfill: a row written before this migration reads as no caller, and a
-- plain write after it is the same NULL.
--
-- Not sealed: payload encryption is PostgreSQL only (docs/explanation/security-model.md). SQL Server stores the
-- document as plaintext alongside a payload the same file leaves plaintext too.
--
-- DDL only, no rows touched, so no tenant context is needed (contrast 022's tenant-filtered backfill); it defines
-- no routine and creates no security policy, so the procedure-list and replay-list guards stay as they are.
--
-- Idempotent: each ADD runs only when COL_LENGTH says the column is absent, as 022 does.
IF COL_LENGTH(N'dbo.workflow_update_requests', N'caller') IS NULL
    ALTER TABLE dbo.workflow_update_requests ADD caller NVARCHAR(MAX) NULL;
GO

IF COL_LENGTH(N'dbo.workflow_signals', N'caller') IS NULL
    ALTER TABLE dbo.workflow_signals ADD caller NVARCHAR(MAX) NULL;
GO
