package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/lib/pq"
	mssql "github.com/microsoft/go-mssqldb"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/quotaversion"
	"github.com/cleat-team/cleat/internal/tenantctx"
	"github.com/cleat-team/cleat/plugin"
)

type adminQuotaStore struct {
	metadata *engine.SQLDBAdapter
	quota    *engine.SQLDBAdapter
}

var (
	errQuotaUnavailable = errors.New("tenant quotas are unavailable")
	errQuotaConflict    = errors.New("quota precondition failed")
)

// withTenant authorizes before invoking prepare and holds the registry lock
// through quota commit, including when the quota table uses a separate pool.
func (s adminQuotaStore) withTenant(ctx context.Context, tenant uuid.UUID, creator *string, write bool,
	prepare func() bool, run func(context.Context, plugin.PluginTx) error,
) error {
	if s.metadata == nil {
		return errQuotaUnavailable
	}
	ctx = tenantctx.With(ctx, tenant)
	meta, err := s.metadata.Begin(ctx)
	if err != nil {
		return err
	}
	defer meta.Rollback()
	if err := auth.CheckTenantForQuota(ctx, meta, s.metadata.Dialect, tenant, creator, write); err != nil {
		return err
	}
	if !prepare() {
		return nil
	}
	if s.quota == nil {
		return errQuotaUnavailable
	}
	tx := meta
	if s.quota.DB != s.metadata.DB {
		tx, err = s.quota.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
	}
	if err := run(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

type quotaRevision struct {
	body      TenantQuotaWire
	updatedAt time.Time
}

func (q quotaRevision) etag() string {
	return `"` + q.updatedAt.UTC().Format(time.RFC3339Nano) + `"`
}

func readAdminQuota(ctx context.Context, tx plugin.PluginTx, tenant, resource string) (quotaRevision, error) {
	var q quotaRevision
	var storedResource string
	err := tx.QueryRow(ctx, `SELECT resource, limit_count, window_seconds, enforce, updated_at
		FROM tenant_quota WHERE tenant_id = $1 AND resource = $2`, tenant, resource).
		Scan(&storedResource, &q.body.LimitCount, &q.body.WindowSeconds, &q.body.Enforce, &q.updatedAt)
	if err == nil && storedResource != resource {
		// A case-insensitive index can find a noncanonical CLI resource.
		return quotaRevision{}, sql.ErrNoRows
	}
	return q, err
}

func setAdminQuota(ctx context.Context, tx plugin.PluginTx, tenant, resource, match string, body TenantQuotaWire) (quotaRevision, error) {
	if match == "*" {
		updatedAt := quotaversion.Next(time.Now(), time.Time{})
		_, err := tx.Exec(ctx, `INSERT INTO tenant_quota
			(tenant_id, resource, limit_count, window_seconds, enforce, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6)`,
			tenant, resource, body.LimitCount, body.WindowSeconds, body.Enforce, updatedAt)
		if quotaDuplicate(err) {
			return quotaRevision{}, errQuotaConflict
		}
		if err != nil {
			return quotaRevision{}, err
		}
	} else {
		current, err := readAdminQuota(ctx, tx, tenant, resource)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && current.etag() != match) {
			return quotaRevision{}, errQuotaConflict
		}
		if err != nil {
			return quotaRevision{}, err
		}
		if err := updateAdminQuota(ctx, tx, tenant, resource, current.updatedAt, body); err != nil {
			return quotaRevision{}, err
		}
	}
	q, err := readAdminQuota(ctx, tx, tenant, resource)
	if err != nil {
		return quotaRevision{}, fmt.Errorf("reading written quota: %w", err)
	}
	return q, nil
}

func updateAdminQuota(ctx context.Context, tx plugin.PluginTx, tenant, resource string, previous time.Time, body TenantQuotaWire) error {
	updatedAt := quotaversion.Next(time.Now(), previous)
	n, err := tx.Exec(ctx, `UPDATE tenant_quota SET limit_count = $1, window_seconds = $2, enforce = $3, updated_at = $4
		WHERE tenant_id = $5 AND resource = $6 AND updated_at = $7`,
		body.LimitCount, body.WindowSeconds, body.Enforce, updatedAt, tenant, resource, previous)
	switch {
	case err != nil:
		return err
	case n == 0:
		return errQuotaConflict
	case n != 1:
		return fmt.Errorf("quota update affected %d rows", n)
	default:
		return nil
	}
}

func quotaDuplicate(err error) bool {
	var pg *pq.Error
	var my *mysql.MySQLError
	var ms mssql.Error
	return (errors.As(err, &pg) && pg.Code == "23505") ||
		(errors.As(err, &my) && my.Number == 1062) ||
		(errors.As(err, &ms) && (ms.Number == 2627 || ms.Number == 2601))
}
