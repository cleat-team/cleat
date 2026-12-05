-- cleat#4543 (slice S2, part B). A tenant has TWO audit chains after S1 (access and domain), so the
-- tombstone that survives a drop has to record where each one ended. The pair that is already here
-- keeps its meaning: it is the ACCESS chain's head, which was the only chain when 007 wrote it. The
-- new pair is the DOMAIN chain's, and NULL means "that chain did not exist" -- exactly what 007 says
-- of the access pair, and what every tombstone written before this migration holds, because nothing
-- writes a domain row before S3.
--
-- NO NEW GRANT, and the reason is worth stating: 007 and 011 grant SELECT, INSERT and DELETE at the
-- TABLE level, which covers a column added later, and 011's REVOKE UPDATE covers it too. So the drop's
-- INSERT may write the pair and no code path may rewrite it -- the property 011 exists for is kept
-- without repeating it here.
--
-- DDL only: no rows are touched, so no tenant context and no backfill. Idempotent, because
-- engine/the_migration_set_applies_without_a_superuser_test.go applies the set twice.
ALTER TABLE admin.tenant_tombstones
    ADD COLUMN IF NOT EXISTS audit_domain_chain_seq  bigint,
    ADD COLUMN IF NOT EXISTS audit_domain_chain_hash char(64);
