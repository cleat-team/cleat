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
-- MUST BE SAFE TO RUN TWICE (see 016). MySQL 8 has no ADD COLUMN IF NOT EXISTS, so each column is guarded by a
-- throwaway procedure that asks information_schema first; DDL is not transactional, so an interrupted run can add
-- some columns and not others, and a per-column guard lets the second run add only the missing ones.
DROP PROCEDURE IF EXISTS cleat_migrate_022_on_behalf_grant;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_022_on_behalf_grant()
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_api_keys' AND COLUMN_NAME = 'act_on_behalf'
    ) THEN
        ALTER TABLE tenant_api_keys ADD COLUMN act_on_behalf TINYINT(1) NULL;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_api_keys' AND COLUMN_NAME = 'on_behalf_issuer'
    ) THEN
        ALTER TABLE tenant_api_keys ADD COLUMN on_behalf_issuer VARCHAR(2048) NULL;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_api_keys' AND COLUMN_NAME = 'on_behalf_audience'
    ) THEN
        ALTER TABLE tenant_api_keys ADD COLUMN on_behalf_audience VARCHAR(512) NULL;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_api_keys' AND COLUMN_NAME = 'on_behalf_max_age_seconds'
    ) THEN
        ALTER TABLE tenant_api_keys ADD COLUMN on_behalf_max_age_seconds INT NULL;
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_022_on_behalf_grant();
DROP PROCEDURE cleat_migrate_022_on_behalf_grant;
