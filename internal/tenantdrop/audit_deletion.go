package tenantdrop

import (
	"context"
	"database/sql"
	"slices"
)

const auditDeletionLocksSQL = `WITH RECURSIVE a(oid) AS (
 SELECT oid FROM pg_class WHERE relname IN ('audit_events', 'audit_chain_heads')
 UNION SELECT i.inhrelid FROM pg_inherits i JOIN a ON a.oid = i.inhparent)
 SELECT l.relation, l.mode, l.relation::regclass::text FROM pg_locks l JOIN a ON a.oid = l.relation
 WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.granted
 AND l.mode = 'RowExclusiveLock'
 ORDER BY l.relation`

// CheckAuditDeletion checks the deletion and final inventory before the caller commits.
func CheckAuditDeletion(ctx context.Context, tx *sql.Tx, dialect string, baseline []AuditRelation) error {
	if dialect == "postgres" {
		locks, err := auditLocks(ctx, tx, auditDeletionLocksSQL)
		if err != nil {
			return err
		}
		moved := &ErrAuditMoved{Phase: "post_delete_identity"}
		for _, lock := range locks {
			if !slices.ContainsFunc(baseline, func(rel AuditRelation) bool { return rel.contains(lock.ID) }) {
				moved.Locks = append(moved.Locks, lock)
			}
		}
		for _, rel := range baseline {
			if rel.is(auditEvents) && !slices.ContainsFunc(locks, func(lock AuditLock) bool { return lock.ID == rel.ID }) {
				moved.Missing = append(moved.Missing, rel)
			}
		}
		if len(moved.Locks)+len(moved.Missing) != 0 {
			return moved
		}
	}
	return checkAuditInventory(ctx, tx, dialect, baseline, "post_delete_inventory")
}

func checkAuditInventory(ctx context.Context, tx *sql.Tx, dialect string, baseline []AuditRelation, phase string) error {
	current, err := readAuditInventory(ctx, tx, dialect)
	if err != nil {
		return err
	}
	added := missingAuditRelations(current, baseline)
	missing := missingAuditRelations(baseline, current)
	if len(added)+len(missing) != 0 {
		return &ErrAuditMoved{Phase: phase, Added: added, Missing: missing}
	}
	return nil
}

func missingAuditRelations(from, in []AuditRelation) []AuditRelation {
	var missing []AuditRelation
	for _, rel := range from {
		if !slices.ContainsFunc(in, func(other AuditRelation) bool {
			return other.Schema == rel.Schema && other.Table == rel.Table && other.ID == rel.ID
		}) {
			missing = append(missing, rel)
		}
	}
	return missing
}
