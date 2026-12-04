-- cleat#4514 (docs/design/attested-actor.md rows 2 and 16): the request rows record the caller of an update or a signal as the TEXT of a JSON
-- document ({"sub":"..."}), sealed like the payload beside it when sensitive-payload encryption is on.
--
-- TEXT, never JSONB: jsonb reorders keys and re-spaces, so the bytes read would not be the bytes written, and a sealed value is bare base64, which
-- is not JSON at all. The caller never touches the payload's bytes (design row 2): it is a separate column and a separate event key.
--
-- NULL means no caller, which is what every request written before this migration carries and what every write with caller "" records.
--
-- No UPDATE and no backfill, so no FORCE/NO FORCE ROW LEVEL SECURITY dance is needed: 013 needed one only for its backfill UPDATE. Both tables are
-- FORCE-RLS'd, but an additive nullable column with no default runs no DML, so the owner exemption is irrelevant here. Idempotent; the migrating role
-- owns both tables, as for every ALTER TABLE, and nothing here needs the cleat_dispatcher role.
ALTER TABLE workflow_update_requests ADD COLUMN IF NOT EXISTS caller text NULL;
ALTER TABLE workflow_signals         ADD COLUMN IF NOT EXISTS caller text NULL;
