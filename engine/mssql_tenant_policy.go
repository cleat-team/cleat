package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// This file is the SQL Server half of the tenant policy storage (slice S5,
// part A).
//
// Every tenant_settings statement runs inside beginTxWithContext, for the
// reason GetTenantSettings documents at length (cleat#2210): WithTenant mutates
// only s.tenantID and shares the original pool, whose connections carry the
// ORIGINAL tenant's SESSION_CONTEXT, and dbo.TenantFilter_Settings' block
// predicate needs a matching context on INSERT. A transaction that sets it
// explicitly agrees with s.tenantID however the store was obtained.
//
// The BOUNDS table is read and written on plain s.db: tenant_policy_bounds has
// no tenant_id, so no security policy covers it and no session context is
// involved.
//
// Nothing reads these values yet: S4 reads the read-logging level and S6 reads
// the retention windows.

// GetTenantPolicy reads this tenant's policy columns from dbo.tenant_settings.
// No row is not an error: it reads as the zero TenantPolicy.
func (s *MSSQLStore) GetTenantPolicy(ctx context.Context) (TenantPolicy, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return TenantPolicy{}, fmt.Errorf("get tenant policy for %s: begin: %w", s.tenantID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var c tenantPolicyScan
	err = tx.QueryRowContext(ctx, tenantPolicyColumns+`
		FROM dbo.tenant_settings
		WHERE tenant_id = @p1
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
func (s *MSSQLStore) ReadTenantPolicyForUpdate(ctx context.Context) (TenantPolicy, TenantPolicyRevision, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return TenantPolicy{}, TenantPolicyRevision{}, fmt.Errorf("read tenant policy for %s: begin: %w", s.tenantID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var c tenantPolicyScan
	err = tx.QueryRowContext(ctx, tenantPolicyColumns+`,
		       updated_at
		FROM dbo.tenant_settings
		WHERE tenant_id = @p1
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
// # Why a plain INSERT
//
// INSERT ... WHERE NOT EXISTS needs UPDLOCK, HOLDLOCK to be a guard rather than
// a window, so it is not used. The primary key pk_tenant_settings makes a plain
// INSERT atomic, and errors 2601/2627 (isMSSQLDuplicateKey) are then an
// unambiguous "a row appeared meanwhile" that maps to ErrTenantSettingsConflict.
//
// SQL Server's RowsAffected counts rows MATCHED (unlike MySQL's changed), so a
// zero on the UPDATE is unambiguous. The revision bump is SYSUTCDATETIME(),
// never now(): the column is datetimeoffset(7) and every SQL Server settings
// statement names sysutcdatetime().
func (s *MSSQLStore) WriteTenantPolicy(ctx context.Context, p TenantPolicy, rev TenantPolicyRevision) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("write tenant policy for %s: begin: %w", s.tenantID, err)
	}
	defer func() { _ = tx.Rollback() }()

	level, eventsDays, eventsForever, completedDays, completedForever, deadLetterDays, deadLetterForever :=
		tenantPolicyToColumns(p)

	var n int64
	if !rev.Existed {
		res, execErr := tx.ExecContext(ctx, `
			INSERT INTO dbo.tenant_settings
				(tenant_id, audit_read_logging,
				 retention_events_days, retention_events_forever,
				 retention_completed_days, retention_completed_forever,
				 retention_dead_letter_days, retention_dead_letter_forever,
				 updated_at)
			VALUES (@p1, @p2, @p3, @p4, @p5, @p6, @p7, @p8, SYSUTCDATETIME())
		`, s.tenantID, level, eventsDays, eventsForever, completedDays, completedForever,
			deadLetterDays, deadLetterForever)
		if execErr != nil {
			if isMSSQLDuplicateKey(execErr) {
				return ErrTenantSettingsConflict
			}
			return fmt.Errorf("write tenant policy: %w", execErr)
		}
		n, err = res.RowsAffected()
	} else {
		res, execErr := tx.ExecContext(ctx, `
			UPDATE dbo.tenant_settings
			SET audit_read_logging = @p2,
			    retention_events_days = @p3, retention_events_forever = @p4,
			    retention_completed_days = @p5, retention_completed_forever = @p6,
			    retention_dead_letter_days = @p7, retention_dead_letter_forever = @p8,
			    updated_at = SYSUTCDATETIME()
			WHERE tenant_id = @p1 AND updated_at = @p9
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
// Plain s.db: the table has no tenant_id and no security policy. An absent row
// is an error -- the migration seeds exactly one.
func (s *MSSQLStore) GetTenantPolicyBounds(ctx context.Context) (TenantPolicyBounds, error) {
	var floor sql.NullString
	var eventsFloor, eventsCeiling, completedFloor, completedCeiling, deadLetterFloor, deadLetterCeiling sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT audit_read_floor,
		       retention_events_floor_days, retention_events_ceiling_days,
		       retention_completed_floor_days, retention_completed_ceiling_days,
		       retention_dead_letter_floor_days, retention_dead_letter_ceiling_days
		FROM dbo.tenant_policy_bounds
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
