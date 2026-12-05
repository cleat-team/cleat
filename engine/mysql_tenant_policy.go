package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// This file is the MySQL half of the tenant policy storage (slice S5, part A).
//
// MySQL is single-tenant: tiers.yaml D1 makes it so, and the unique key
// uq_tenants_mysql_is_single_tenant_only_see_tiers_yaml_d1 on tenants(singleton)
// (migrations/mysql/001_schema.sql) refuses a second tenant outright. A table
// that can only hold one tenant's row has no cross-tenant read to prevent, so
// there is no row-level policy here and `tenant_id = ?` is the only scoping
// there is. (The comment this replaces once cited
// migrations/mysql/038_single_tenant_guard.sql, which does not exist.)
//
// Nothing reads these values yet: S4 reads the read-logging level and S6 reads
// the retention windows.

// GetTenantPolicy reads this tenant's policy columns from tenant_settings.
// No row is not an error: it reads as the zero TenantPolicy.
func (s *MySQLStore) GetTenantPolicy(ctx context.Context) (TenantPolicy, error) {
	var c tenantPolicyScan
	err := s.db.QueryRowContext(ctx, tenantPolicyColumns+`
		FROM tenant_settings
		WHERE tenant_id = ?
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
func (s *MySQLStore) ReadTenantPolicyForUpdate(ctx context.Context) (TenantPolicy, TenantPolicyRevision, error) {
	var c tenantPolicyScan
	err := s.db.QueryRowContext(ctx, tenantPolicyColumns+`,
		       updated_at
		FROM tenant_settings
		WHERE tenant_id = ?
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
// changed since rev was read.
//
// # Why a plain INSERT and not INSERT IGNORE or ON DUPLICATE KEY UPDATE
//
// INSERT IGNORE downgrades some errors to warnings, so a CHECK violation could
// read as a zero-row "conflict". ON DUPLICATE KEY UPDATE plus RowsAffected is
// the "changed, not matched" trap in another costume -- 0 versus 2 rather than
// 1 versus 0. A plain INSERT on the tenant_settings primary key is atomic, and
// error 1062 is unambiguous, so isDuplicateKeyError maps it to
// ErrTenantSettingsConflict and every other error is returned wrapped.
//
// # Why zero RowsAffected on the UPDATE is a conflict
//
// MySQL counts rows CHANGED, not rows MATCHED. That is safe here only because
// the statement always assigns a fresh `updated_at = NOW(6)`: a matched row
// changes unless the new timestamp equals the stored one in the same
// microsecond, in which case the write is a no-op and reporting a conflict is
// harmless (the caller re-reads). A statement added to this UPDATE later may
// not have that property.
//
// MySQL binds `?` by APPEARANCE, so the argument order below must match the
// column order in the text, not a numbering.
func (s *MySQLStore) WriteTenantPolicy(ctx context.Context, p TenantPolicy, rev TenantPolicyRevision) error {
	level, eventsDays, eventsForever, completedDays, completedForever, deadLetterDays, deadLetterForever :=
		tenantPolicyToColumns(p)

	var n int64
	if !rev.Existed {
		res, err := s.db.ExecContext(ctx, `
			INSERT INTO tenant_settings
				(tenant_id, audit_read_logging,
				 retention_events_days, retention_events_forever,
				 retention_completed_days, retention_completed_forever,
				 retention_dead_letter_days, retention_dead_letter_forever,
				 updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, NOW(6))
		`, s.tenantID, level, eventsDays, eventsForever, completedDays, completedForever,
			deadLetterDays, deadLetterForever)
		if err != nil {
			if isDuplicateKeyError(err) {
				return ErrTenantSettingsConflict
			}
			return fmt.Errorf("write tenant policy: %w", err)
		}
		if n, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("write tenant policy: rows affected: %w", err)
		}
	} else {
		res, err := s.db.ExecContext(ctx, `
			UPDATE tenant_settings
			SET audit_read_logging = ?,
			    retention_events_days = ?, retention_events_forever = ?,
			    retention_completed_days = ?, retention_completed_forever = ?,
			    retention_dead_letter_days = ?, retention_dead_letter_forever = ?,
			    updated_at = NOW(6)
			WHERE tenant_id = ? AND updated_at = ?
		`, level, eventsDays, eventsForever, completedDays, completedForever,
			deadLetterDays, deadLetterForever, s.tenantID, rev.UpdatedAt)
		if err != nil {
			return fmt.Errorf("write tenant policy: %w", err)
		}
		if n, err = res.RowsAffected(); err != nil {
			return fmt.Errorf("write tenant policy: rows affected: %w", err)
		}
	}
	if n == 0 {
		return ErrTenantSettingsConflict
	}
	return nil
}

// GetTenantPolicyBounds reads the operator's single bounds row.
//
// Plain s.db: the table has no tenant_id and no policy. An absent row is an
// error -- the migration seeds exactly one.
func (s *MySQLStore) GetTenantPolicyBounds(ctx context.Context) (TenantPolicyBounds, error) {
	var floor sql.NullString
	var eventsFloor, eventsCeiling, completedFloor, completedCeiling, deadLetterFloor, deadLetterCeiling sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT audit_read_floor,
		       retention_events_floor_days, retention_events_ceiling_days,
		       retention_completed_floor_days, retention_completed_ceiling_days,
		       retention_dead_letter_floor_days, retention_dead_letter_ceiling_days
		FROM tenant_policy_bounds
		WHERE id = 1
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
