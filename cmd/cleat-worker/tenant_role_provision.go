package main

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

const tenantRoleProvisionMaxConns = 2
const tenantRoleProvisionFlag = "--tenant-role-provision-db-file"

var errTenantRoleProvision = errors.New("database role provisioning failed")

type tenantRoleCreate func(context.Context, auth.ProvisionRequest) (auth.ProvisionResult, error)

func validateTenantRoleProvisionConfig(file string, mode tenantIsolationMode, adminHTTP bool) error {
	if file == "" {
		return nil
	}
	if mode != isolationRole {
		return errors.New(tenantRoleProvisionFlag + " requires --tenant-isolation=role on PostgreSQL")
	}
	if !adminHTTP {
		return errors.New(tenantRoleProvisionFlag + " requires --api-addr and --enable-admin-api")
	}
	return nil
}

func sameTenantRoleDatabase(engine, provision databaseIdentity) bool {
	return engine.systemIdentifier == provision.systemIdentifier && engine.databaseOID == provision.databaseOID
}

// configureTenantRoleCreate keeps the privileged pool behind a create-only
// function. A configured failure keeps the HTTP route available with a named refusal.
func configureTenantRoleCreate(ctx context.Context, runtime *sql.DB, file, schema string, secret []byte) (tenantRoleCreate, func()) {
	if file == "" {
		return nil, func() {}
	}
	db, err := openTenantRoleProvisionDB(ctx, runtime, file, schema)
	if err != nil {
		slog.WarnContext(ctx, "admin: tenant role provisioning unavailable", "error", err)
		return func(context.Context, auth.ProvisionRequest) (auth.ProvisionResult, error) {
			return auth.ProvisionResult{}, errTenantRoleProvision
		}, func() {}
	}
	store := auth.NewTenantStore(db)
	return func(ctx context.Context, req auth.ProvisionRequest) (auth.ProvisionResult, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := checkTenantRoleLogin(ctx, db); err != nil {
			return auth.ProvisionResult{}, tenantRoleFailure(ctx, "check provisioning login", err)
		}
		res, err := store.ProvisionTenantWithRole(ctx, req, func(ctx context.Context, tx *sql.Tx, id uuid.UUID) error {
			return ensureTenantRole(ctx, tx, id, secret)
		})
		var conflict *auth.ProvisionConflictError
		if err == nil || errors.Is(err, errTenantRoleProvision) || errors.Is(err, auth.ErrOrgNotFound) || errors.As(err, &conflict) {
			return res, err
		}
		var pgErr *pq.Error
		if errors.Is(err, sqldriver.ErrBadConn) || errors.Is(err, context.DeadlineExceeded) ||
			(errors.As(err, &pgErr) && pgErr.Code.Class() == "08") {
			return res, tenantRoleFailure(ctx, "connect to provisioning store", err)
		}
		// Keep ordinary store failures on the existing 500 path with a safe
		// diagnostic. PostgreSQL error messages can contain bound values.
		if pgErr != nil {
			return res, fmt.Errorf("tenant role provisioning store failed (SQLSTATE %s)", pgErr.Code)
		}
		return res, errors.New("tenant role provisioning store failed")
	}, func() { _ = db.Close() }
}

func openTenantRoleProvisionDB(ctx context.Context, runtime *sql.DB, file, schema string) (*sql.DB, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, errors.New("could not read " + tenantRoleProvisionFlag)
	}
	dsn := strings.TrimSpace(string(raw))
	if !isPluginDatabaseURL(dsn) || urlSetsSearchPath(dsn) {
		return nil, errors.New(tenantRoleProvisionFlag + " requires a PostgreSQL URL with a database name and no search_path override")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return nil, errors.New("invalid tenant role provisioning URL")
	}
	q := u.Query()
	q.Set("connect_timeout", "5")
	if schema == "" {
		schema = "public"
	}
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	connector, err := pq.NewConnector(u.String())
	if err != nil {
		return nil, errors.New("invalid tenant role provisioning URL")
	}
	db := sql.OpenDB(pq.ConnectorWithNoticeHandler(connector, func(*pq.Error) {}))
	db.SetMaxOpenConns(tenantRoleProvisionMaxConns)
	db.SetMaxIdleConns(0)
	if err := checkTenantRoleDatabase(ctx, runtime, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func checkTenantRoleDatabase(ctx context.Context, runtime, provision *sql.DB) error {
	want, err := probeDatabaseIdentity(ctx, runtime, "--db")
	if err != nil {
		return err
	}
	got, err := probeDatabaseIdentity(ctx, provision, tenantRoleProvisionFlag)
	if err != nil {
		return err
	}
	if !sameTenantRoleDatabase(want, got) {
		return errors.New(tenantRoleProvisionFlag + " must name the same PostgreSQL database as --db")
	}
	return nil
}

type tenantRoleLoginQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkTenantRoleLogin(ctx context.Context, conn tenantRoleLoginQuery) error {
	var allowed bool
	err := conn.QueryRowContext(ctx, `SELECT rolsuper OR rolcreaterole FROM pg_catalog.pg_roles WHERE rolname = session_user`).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("provisioning login lacks CREATEROLE")
	}
	return nil
}

func tenantRoleFailure(ctx context.Context, step string, err error) error {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		slog.WarnContext(ctx, "admin: tenant role provisioning failed", "step", step, "sqlstate", string(pgErr.Code))
	} else {
		slog.WarnContext(ctx, "admin: tenant role provisioning failed", "step", step)
	}
	return errTenantRoleProvision
}

type tenantRoleRegistration struct {
	mappedRole sql.NullString
	login      bool
	role       bool
	schema     bool
	ownsSchema bool
}

func readTenantRoleRegistration(ctx context.Context, tx *sql.Tx, id uuid.UUID, role, schema string) (tenantRoleRegistration, error) {
	var r tenantRoleRegistration
	err := tx.QueryRowContext(ctx, `
SELECT (SELECT role_name FROM admin.tenant_roles WHERE tenant_id = $1),
       COALESCE(p.rolcanlogin, false), p.oid IS NOT NULL,
       n.oid IS NOT NULL, COALESCE(n.nspowner = p.oid, false)
FROM (SELECT 1) AS anchor
LEFT JOIN pg_catalog.pg_roles AS p ON p.rolname = $2
LEFT JOIN pg_catalog.pg_namespace AS n ON n.nspname = $3`, id.String(), role, schema).
		Scan(&r.mappedRole, &r.login, &r.role, &r.schema, &r.ownsSchema)
	return r, err
}

func (r tenantRoleRegistration) valid(role string) bool {
	return r.mappedRole.Valid && r.mappedRole.String == role && r.login && r.ownsSchema
}

func ensureTenantRole(ctx context.Context, tx *sql.Tx, id uuid.UUID, secret []byte) error {
	if err := checkTenantRoleLogin(ctx, tx); err != nil {
		return tenantRoleFailure(ctx, "check transaction login", err)
	}
	role, schema := plugin.TenantRoleName(id.String()), plugin.TenantSchemaName(id.String())
	registration, err := readTenantRoleRegistration(ctx, tx, id, role, schema)
	if err != nil {
		return tenantRoleFailure(ctx, "read role registration", err)
	}
	if registration.valid(role) {
		return nil
	}
	if registration.mappedRole.Valid || registration.role || registration.schema {
		return tenantRoleFailure(ctx, "conflicting role or schema registration", nil)
	}
	password, err := plugin.TenantRolePassword(secret, id.String())
	if err != nil {
		return tenantRoleFailure(ctx, "derive role password", err)
	}
	var created sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT admin.create_tenant_role($1::uuid, $2)`, id.String(), password).Scan(&created)
	if err != nil || !created.Valid || created.String != role {
		return tenantRoleFailure(ctx, "create role", err)
	}
	registration, err = readTenantRoleRegistration(ctx, tx, id, role, schema)
	if err != nil || !registration.valid(role) {
		return tenantRoleFailure(ctx, "verify role registration", err)
	}
	return nil
}
