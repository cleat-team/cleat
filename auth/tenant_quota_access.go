package auth

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/plugin"
)

// CheckTenantForQuota checks visibility and locks the tenant until the quota
// transaction finishes. PUT competes with the lifecycle write lock. GET uses
// a shared lock so a concurrent drop and recreation cannot make a quota for a
// new tenant visible using the old tenant's creator check, even across pools.
func CheckTenantForQuota(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) plugin.RowScanner
}, dialect plugin.Dialect, tenant uuid.UUID, onlyCreator *string, write bool) error {
	var query string
	switch dialect {
	case plugin.DialectMySQL:
		if onlyCreator != nil {
			return ErrTenantNotFound
		}
		query = "SELECT '' FROM tenants WHERE tenant_id = $1"
	case plugin.DialectMSSQL:
		query = "SELECT ISNULL(created_by, N'') FROM admin.tenants WITH (HOLDLOCK, ROWLOCK) WHERE tenant_id = $1"
		if write {
			query = "SELECT ISNULL(created_by, N'') FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = $1"
		}
	default:
		query = "SELECT COALESCE(created_by, '') FROM admin.tenants WHERE tenant_id = $1"
	}
	if dialect != plugin.DialectMSSQL {
		if write {
			query += " FOR UPDATE"
		} else {
			query += " FOR SHARE"
		}
	}
	var creator string
	err := tx.QueryRow(ctx, query, tenant.String()).Scan(&creator)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTenantNotFound
	}
	if err != nil {
		return err
	}
	if onlyCreator != nil && (creator == "" || creator != *onlyCreator) {
		return ErrTenantNotFound
	}
	return nil
}
