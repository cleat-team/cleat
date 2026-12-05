-- cleat#4543 (slice S2, part B): the domain chain's head beside the access chain's. See
-- migrations/postgres/021 for the reasoning; this is the same change. The application role reaches the
-- table through 001_schema.sql's schema-level GRANT, which covers columns added later, and 014's DENY
-- UPDATE still covers them.
--
-- Idempotent: each ADD runs only when COL_LENGTH says the column is absent, as 022 and 024 do.
IF COL_LENGTH(N'admin.tenant_tombstones', N'audit_domain_chain_seq') IS NULL
    ALTER TABLE admin.tenant_tombstones ADD audit_domain_chain_seq bigint NULL;
GO

IF COL_LENGTH(N'admin.tenant_tombstones', N'audit_domain_chain_hash') IS NULL
    ALTER TABLE admin.tenant_tombstones ADD audit_domain_chain_hash char(64) NULL;
GO
