package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// This file is the PostgreSQL half of the tenant policy storage (slice S5,
// part A). The types and interfaces are in tenant_policy.go; the retention and
// read-logging VALUES are written into tenant_settings, beside the execution
// limits, and the operator's BOUNDS are a separate database-wide row in
// tenant_policy_bounds.
//
// Nothing reads these values yet: S4 reads the read-logging level and S6 reads
// the retention windows.

// tenantPolicyScan holds the seven policy columns while a row is scanned.
type tenantPolicyScan struct {
	level                                              sql.NullString
	eventsDays, completedDays, deadLetterDays          sql.NullInt64
	eventsForever, completedForever, deadLetterForever bool
	updatedAt                                          time.Time
}

func (c *tenantPolicyScan) scanDest(withUpdatedAt bool) []any {
	dest := []any{
		&c.level,
		&c.eventsDays, &c.eventsForever,
		&c.completedDays, &c.completedForever,
		&c.deadLetterDays, &c.deadLetterForever,
	}
	if withUpdatedAt {
		dest = append(dest, &c.updatedAt)
	}
	return dest
}

func (c *tenantPolicyScan) policy() TenantPolicy {
	return tenantPolicyFromColumns(c.level, c.eventsDays, c.eventsForever,
		c.completedDays, c.completedForever, c.deadLetterDays, c.deadLetterForever)
}

const tenantPolicyColumns = `
		SELECT audit_read_logging,
		       retention_events_days, retention_events_forever,
		       retention_completed_days, retention_completed_forever,
		       retention_dead_letter_days, retention_dead_letter_forever`

// GetTenantPolicy reads this tenant's policy columns from tenant_settings.
//
// The read runs inside beginTxWithRLS, so the row-level security policy
// tenant_isolation_settings is in force (migrations/postgres/001_schema.sql:
// ENABLE ROW LEVEL SECURITY, and the CREATE POLICY in the same file). That
// matters more than the `tenant_id = $1` predicate below: the predicate is the
// layer a bug can remove, and the policy is the layer that still holds when it
// does. Both are present deliberately -- engine/tenant_policy_rls_test.go
// proves the policy separately by breaking it.
//
// No row is not an error. A tenant that has never written a policy has no row,
// which is the common case on an upgrade, and it reads as the zero
// TenantPolicy.
func (s *PostgresStore) GetTenantPolicy(ctx context.Context) (TenantPolicy, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return TenantPolicy{}, fmt.Errorf("get tenant policy: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var c tenantPolicyScan
	err = tx.QueryRowContext(ctx, tenantPolicyColumns+`
		FROM tenant_settings
		WHERE tenant_id = $1
	`, s.tenantID).Scan(c.scanDest(false)...)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantPolicy{}, nil
	}
	if err != nil {
		return TenantPolicy{}, fmt.Errorf("get tenant policy for %s: %w", s.tenantID, err)
	}
	return c.policy(), nil
}

// ReadTenantPolicyForUpdate returns the policy AND the revision to present back.
// Split from GetTenantPolicy for the same reason the limits reader is split:
// the read path should not carry a field only writers need.
func (s *PostgresStore) ReadTenantPolicyForUpdate(ctx context.Context) (TenantPolicy, TenantPolicyRevision, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return TenantPolicy{}, TenantPolicyRevision{}, fmt.Errorf("read tenant policy: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var c tenantPolicyScan
	err = tx.QueryRowContext(ctx, tenantPolicyColumns+`,
		       updated_at
		FROM tenant_settings
		WHERE tenant_id = $1
	`, s.tenantID).Scan(c.scanDest(true)...)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantPolicy{}, TenantPolicyRevision{}, nil
	}
	if err != nil {
		return TenantPolicy{}, TenantPolicyRevision{}, fmt.Errorf("read tenant policy for %s: %w", s.tenantID, err)
	}
	return c.policy(), TenantPolicyRevision{UpdatedAt: c.updatedAt, Existed: true}, nil
}

// WriteTenantPolicy writes this tenant's policy columns, refusing if the row
// changed since rev was read. The revision is the row's updated_at (D4): the
// policy and the limits share one row, so one revision guards both.
//
// # It names ONLY the policy columns
//
// The INSERT names tenant_id, the seven policy columns and updated_at; the
// UPDATE names the seven policy columns and updated_at. That is what makes
// test (b) pass -- a policy write leaves the four execution limits untouched --
// and it is also why a pre-migration worker keeps working against the new
// schema: its own SELECT and UPDATE name only the four limit columns, so it
// neither reads nor overwrites anything added here.
//
// # There is no Go-side copy of the table's CHECKs
//
// The level and the forever/days combination are refused by the table, and only
// by the table. A Go-side guard would be a second statement of the same rule,
// free to drift from the first: the failure mode this repository records as
// "a mechanism that exists and is wired to nothing", except that a copy which
// drifts is worse than an unused one because it answers yes. Test (d) asserts
// the CHECKs directly in raw SQL, so the table is measured as the layer that
// refuses impossible values.
func (s *PostgresStore) WriteTenantPolicy(ctx context.Context, p TenantPolicy, rev TenantPolicyRevision) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("write tenant policy: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	level, eventsDays, eventsForever, completedDays, completedForever, deadLetterDays, deadLetterForever :=
		tenantPolicyToColumns(p)

	var n int64
	if !rev.Existed {
		// First write. ON CONFLICT DO NOTHING rather than an upsert: if a row
		// appeared since the read, this caller's precondition ("there was no
		// row") is false and it must be told, not silently merged.
		res, execErr := tx.ExecContext(ctx, `
			INSERT INTO tenant_settings
				(tenant_id, audit_read_logging,
				 retention_events_days, retention_events_forever,
				 retention_completed_days, retention_completed_forever,
				 retention_dead_letter_days, retention_dead_letter_forever,
				 updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
			ON CONFLICT (tenant_id) DO NOTHING
		`, s.tenantID, level, eventsDays, eventsForever, completedDays, completedForever,
			deadLetterDays, deadLetterForever)
		if execErr != nil {
			return fmt.Errorf("write tenant policy: %w", execErr)
		}
		n, err = res.RowsAffected()
	} else {
		res, execErr := tx.ExecContext(ctx, `
			UPDATE tenant_settings
			SET audit_read_logging = $2,
			    retention_events_days = $3, retention_events_forever = $4,
			    retention_completed_days = $5, retention_completed_forever = $6,
			    retention_dead_letter_days = $7, retention_dead_letter_forever = $8,
			    updated_at = now()
			WHERE tenant_id = $1 AND updated_at = $9
		`, s.tenantID, level, eventsDays, eventsForever, completedDays, completedForever,
			deadLetterDays, deadLetterForever, rev.UpdatedAt)
		if execErr != nil {
			return fmt.Errorf("write tenant policy: %w", execErr)
		}
		n, err = res.RowsAffected()
	}
	if err != nil {
		return fmt.Errorf("write tenant policy: rows affected: %w", err)
	}
	if n == 0 {
		return ErrTenantSettingsConflict
	}
	return tx.Commit()
}

// GetTenantPolicyBounds reads the operator's single bounds row.
//
// Plain s.db, not beginTxWithRLS: tenant_policy_bounds has no tenant_id and no
// row-level policy, and cleat_app holds SELECT on it. An absent row is an
// error rather than a zero value -- the migration seeds exactly one, so no row
// means a partially-migrated deployment, and the design's "no live flag
// fallback" says to fail toward recording rather than silently widening.
func (s *PostgresStore) GetTenantPolicyBounds(ctx context.Context) (TenantPolicyBounds, error) {
	var floor sql.NullString
	var eventsFloor, eventsCeiling, completedFloor, completedCeiling, deadLetterFloor, deadLetterCeiling sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT audit_read_floor,
		       retention_events_floor_days, retention_events_ceiling_days,
		       retention_completed_floor_days, retention_completed_ceiling_days,
		       retention_dead_letter_floor_days, retention_dead_letter_ceiling_days
		FROM tenant_policy_bounds
		WHERE id
	`).Scan(&floor, &eventsFloor, &eventsCeiling, &completedFloor, &completedCeiling,
		&deadLetterFloor, &deadLetterCeiling)
	if errors.Is(err, sql.ErrNoRows) {
		return TenantPolicyBounds{}, fmt.Errorf("get tenant policy bounds: %w", errNoTenantPolicyBoundsRow)
	}
	if err != nil {
		return TenantPolicyBounds{}, fmt.Errorf("get tenant policy bounds: %w", err)
	}
	return tenantPolicyBoundsFromNulls(floor, eventsFloor, eventsCeiling, completedFloor,
		completedCeiling, deadLetterFloor, deadLetterCeiling), nil
}
