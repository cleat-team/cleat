-- Harness-only audit for cleat#3806. Applied to the SCRATCH database only; nothing here is engine code.
-- I = event_history insert, D = event_history delete, P = compaction boundary (workflow_payloads.compaction_step update),
-- read inside the compacting transaction, so by_kind is the run's live rows right after that transaction's DELETE.
CREATE TABLE wec_audit (
  id bigserial PRIMARY KEY, xid bigint NOT NULL DEFAULT txid_current(), at timestamptz NOT NULL DEFAULT clock_timestamp(),
  op char(1) NOT NULL, workflow_id text NOT NULL, step int, kind text, timeout_ms bigint, ec bigint, live jsonb);

CREATE FUNCTION wec_i() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN INSERT INTO wec_audit(op, workflow_id, step, kind, timeout_ms) VALUES ('I', NEW.workflow_id, NEW.step, NEW.event_type, NEW.timeout_ms); RETURN NULL; END $$;
CREATE FUNCTION wec_d() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
BEGIN INSERT INTO wec_audit(op, workflow_id, step, kind) VALUES ('D', OLD.workflow_id, OLD.step, OLD.event_type); RETURN NULL; END $$;
CREATE FUNCTION wec_p() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE k jsonb; n bigint; lo int; hi int; ec bigint;
BEGIN
  SELECT coalesce(jsonb_object_agg(event_type, c), '{}'), coalesce(sum(c), 0), min(mn), max(mx)
    INTO k, n, lo, hi FROM (SELECT event_type, count(*) c, min(step) mn, max(step) mx FROM event_history WHERE workflow_id = NEW.id GROUP BY event_type) s;
  SELECT event_count INTO ec FROM workflow_instances WHERE id = NEW.id;
  INSERT INTO wec_audit(op, workflow_id, ec, live) VALUES ('P', NEW.id, ec, jsonb_build_object('by_kind', k, 'n', n, 'min_step', lo, 'max_step', hi));
  RETURN NULL;
END $$;
CREATE TRIGGER wec_i AFTER INSERT ON event_history FOR EACH ROW EXECUTE FUNCTION wec_i();
CREATE TRIGGER wec_d AFTER DELETE ON event_history FOR EACH ROW EXECUTE FUNCTION wec_d();
CREATE TRIGGER wec_p AFTER UPDATE OF compaction_step ON workflow_payloads FOR EACH ROW EXECUTE FUNCTION wec_p();
