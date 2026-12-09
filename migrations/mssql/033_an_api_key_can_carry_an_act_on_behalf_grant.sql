-- cleat#4514 S3 (docs/design/attested-actor.md row 9 (a)): an API key can carry an act_on_behalf grant, which lets a
-- request made with that key present an end-user subject token (header X-Cleat-Subject-Token) that the worker
-- verifies and records as the acting subject. Four nullable columns on tenant_api_keys:
--
--   act_on_behalf              the grant exists. NULL or false means NO grant (every key minted before this migration).
--   on_behalf_issuer           the one OIDC issuer whose tokens are accepted for this key.
--   on_behalf_audience         the audience (the app's client id) the token must name.
--   on_behalf_max_age_seconds  the largest accepted age of the token's iat claim.
--
-- Why a flag AND three value columns: a row written by SQL can hold a grant with no issuer, and the verifier must
-- REFUSE that (design row 13, "no issuer on the grant"). One column set that doubles as the flag could not
-- represent a grant that exists without an issuer.
--
-- No backfill: a key with no grant is unchanged. A grant changes by minting a new key and revoking the old one;
-- nothing updates these columns after the insert.
--
-- Each ALTER is guarded on its own column, so a re-run is a no-op for whichever already landed. The table is
-- admin.tenant_api_keys ONLY: dbo.tenant_api_keys is the unused duplicate (engine/mssql_deployment.go).
IF COL_LENGTH(N'admin.tenant_api_keys', N'act_on_behalf') IS NULL
    ALTER TABLE admin.tenant_api_keys ADD act_on_behalf BIT NULL;
GO

IF COL_LENGTH(N'admin.tenant_api_keys', N'on_behalf_issuer') IS NULL
    ALTER TABLE admin.tenant_api_keys ADD on_behalf_issuer NVARCHAR(2048) NULL;
GO

IF COL_LENGTH(N'admin.tenant_api_keys', N'on_behalf_audience') IS NULL
    ALTER TABLE admin.tenant_api_keys ADD on_behalf_audience NVARCHAR(512) NULL;
GO

IF COL_LENGTH(N'admin.tenant_api_keys', N'on_behalf_max_age_seconds') IS NULL
    ALTER TABLE admin.tenant_api_keys ADD on_behalf_max_age_seconds INT NULL;
GO
