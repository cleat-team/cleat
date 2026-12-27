package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// TenantLister enumerates the tenants a worker should do work for.
//
// # Why this is not a cross-tenant read
//
// Every other "across tenants" operation on a store needs an RLS exemption and
// says so. This one does not, and the difference is the table: `admin.tenants`
// carries no row-level security, while `workflow_instances` has it enabled and
// FORCEd.
//
//	admin.tenants        relrowsecurity = f   relforcerowsecurity = f
//	workflow_instances   relrowsecurity = t   relforcerowsecurity = t
//
// `cleat_app` already holds SELECT on it. So a worker can learn WHICH tenants
// exist through its ordinary connection, and then claim each tenant's work
// under that tenant's own RLS context -- which is what the rotating claim does,
// and why it needs no `cleat_dispatcher` role.
//
// That matters beyond tidiness. `BYPASSRLS` can only be granted by a true
// superuser, and managed PostgreSQL does not have one: RDS's master role is
// documented as `NOSUPERUSER ... CREATEDB CREATEROLE`, and Cloud SQL and Azure
// are equivalent. Measured on PostgreSQL 16, a role of exactly that shape gets
//
//	ERROR:  permission denied to create role
//	DETAIL:  Only roles with the BYPASSRLS attribute may create roles with
//	         the BYPASSRLS attribute.
//
// applying migration 023. So the function-based cross-tenant claim is not
// merely unconfigured on those platforms, it is unavailable -- and enumerating
// here is what makes a multi-tenant worker possible on them at all.
//
// # What it deliberately does not do
//
// It does not report which tenants HAVE runnable work. That read is against
// `workflow_instances`, which is RLS-scoped, so answering it across tenants
// would need the exemption this exists to avoid. The caller pays for that by
// polling tenants that turn out to be idle, which is what the per-tick ceiling
// and the rotation cursor are for.
type TenantLister interface {
	ListTenantIDs(ctx context.Context) ([]string, error)
}

// ListTenantIDs returns every tenant id in `admin.tenants`, oldest first.
//
// ORDERED, and by a stable key, because the caller rotates through the result
// with a cursor it carries between ticks. An unordered scan would let the
// cursor land on a different tenant each tick for reasons unrelated to what it
// served last, which is not round robin -- it is a slower random selection with
// extra state.
//
// `created_at` rather than `tenant_id`: a new tenant then joins at the END of
// the rotation rather than in the middle of it, so admitting one does not
// reorder the tenants already being served.
//
// SUSPENDED TENANTS ARE EXCLUDED. This is where tenant suspension is enforced,
// and enforcing it here is why it is cheap: both loops that do per-tenant work
// -- the dispatch claim and the due-schedule read -- enumerate through this one
// function, so one predicate stops new work and cron together.
//
// It stops NEW CLAIMS. A run already executing is not interrupted: it finishes,
// its heartbeats continue, and it reaches a terminal state normally. That is
// deliberate and it is why suspension needs no special handling anywhere else
// -- nothing is left half-run for the reclaim loop to find, and
// cleat_workflows_stuck does not see a frozen population that is not actually
// stuck. To stop work that is already running, cancel it; suspension and
// cancellation are different instruments and conflating them would make the
// reversible one destructive.
func (s *PostgresStore) ListTenantIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tenant_id FROM admin.tenants
		 WHERE NOT suspended
		 ORDER BY created_at, tenant_id
	`)
	if err != nil {
		return nil, fmt.Errorf("list tenant ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list tenant ids: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tenant ids: %w", err)
	}
	return ids, nil
}

// ListTenantIDs is the SQL Server form. See the PostgreSQL implementation for
// why this needs no exemption.
//
// The same reasoning holds here for a different reason: `fn_tenant_filter` is
// bound to the tenant-scoped tables, and `admin.tenants` is not one of them.
//
// The ids are lower-cased because SQL Server renders a uniqueidentifier in upper case, and the ids go to
// storeForTenant, whose sinks accept only the canonical (lower-case) form (cleat#4823). NVARCHAR is
// deliberate: it is what lets TestMSSQLUUIDColumnsAreConvertedInProjections recognise this as SQL Server.
func (s *MSSQLStore) ListTenantIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT LOWER(CONVERT(NVARCHAR(36), tenant_id)) FROM admin.tenants
		 WHERE suspended = 0
		 ORDER BY created_at, tenant_id
	`)
	if err != nil {
		return nil, fmt.Errorf("list tenant ids: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list tenant ids: scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tenant ids: %w", err)
	}
	return ids, nil
}

// TenantSuspensionReader reports whether one tenant is suspended, or has been dropped.
//
// A DROPPED tenant (cleat#3552, B3b-2) has a row in admin.tenant_tombstones and none in admin.tenants,
// and it counts as suspended here: a start for it is refused. Without that, "no row" would read as "not
// suspended" and a plugin still holding a dropped tenant's id could start a run that writes rows under it.
//
// Separate from TenantLister because the two answer different questions at
// different rates: the lister runs once per dispatch tick and is a whole-table
// read, this runs once per start request and is a primary-key lookup.
type TenantSuspensionReader interface {
	IsTenantSuspended(ctx context.Context, tenantID string) (bool, error)
}

// IsTenantSuspended reports whether admin.tenants marks this tenant suspended, or admin.tenant_tombstones
// says it was dropped.
//
// A tenant with no row in either is NOT suspended. That is the honest answer rather than
// a safe-looking one: admin.tenants is a registry that a deployment can run
// without populating -- 002_defaults.sql seeds only the default tenant -- so
// treating "absent" as suspended would refuse every start on a deployment that
// never created the row, which is a working configuration today.
func (s *PostgresStore) IsTenantSuspended(ctx context.Context, tenantID string) (bool, error) {
	var suspended bool
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT suspended FROM admin.tenants WHERE tenant_id = $1::uuid), false)
		     OR EXISTS (SELECT 1 FROM admin.tenant_tombstones WHERE dropped_tenant_id = $1::uuid)`,
		tenantID).Scan(&suspended)
	if err != nil {
		return false, fmt.Errorf("is tenant suspended: %w", err)
	}
	return suspended, nil
}

// scopedTenantID is the tenant a store is scoped to. A ShardedStore reads it off a shard's store to ask the OTHER shards whether that tenant is suspended before a guarded cancel
// (cleat#3552 S5c-1); it is unexported because no caller outside the engine should depend on how a scoped store names its tenant.
func (s *PostgresStore) scopedTenantID() string { return s.tenantID }

// scopedTenantID is the SQL Server form. See the PostgreSQL implementation.
func (s *MSSQLStore) scopedTenantID() string { return s.tenantID }

// IsTenantSuspended is the SQL Server form. See the PostgreSQL implementation.
func (s *MSSQLStore) IsTenantSuspended(ctx context.Context, tenantID string) (bool, error) {
	var suspended bool
	err := s.db.QueryRowContext(ctx,
		`SELECT CASE WHEN EXISTS (SELECT 1 FROM admin.tenants WHERE tenant_id = @p1 AND suspended = 1)
		               OR EXISTS (SELECT 1 FROM admin.tenant_tombstones WHERE dropped_tenant_id = @p1)
		            THEN CAST(1 AS bit) ELSE CAST(0 AS bit) END`, tenantID).Scan(&suspended)
	if err != nil {
		return false, fmt.Errorf("is tenant suspended: %w", err)
	}
	return suspended, nil
}

// pgLockTenantSuspended takes the caller's admin.tenants row lock in tx, with the statement a tenant drop locks the same row with (auth/tenant_drop.go), and reports whether the tenant
// is suspended or dropped (cleat#3552 S5c-1). It is for a guarded cancel, which must read the answer under the lock: a shared read is compatible with a suspend that is about to commit, so
// a cancel that read "not suspended" could still write after the tenant was suspended.
//
// The flag is read by the locking statement itself. Under READ COMMITTED a statement that waited on a row lock re-evaluates that row's NEW version, so a suspend that committed
// while this waited is what it reads. The tombstone is a SEPARATE statement afterwards, because it must take a fresh snapshot: a drop that deleted the row while this waited
// committed its tombstone in the same transaction, and a snapshot taken before the wait would not see it.
//
// A tenant with no admin.tenants row has nothing to lock and is not suspended, unless a tombstone says it was dropped (IsTenantSuspended answers the same).
func pgLockTenantSuspended(ctx context.Context, tx *sql.Tx, tenantID string) (bool, error) {
	var suspended bool
	switch err := tx.QueryRowContext(ctx, `SELECT suspended FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE`, tenantID).Scan(&suspended); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		suspended = false
	default:
		return false, fmt.Errorf("lock the tenant row: %w", err)
	}
	if suspended {
		return true, nil
	}
	var dropped bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM admin.tenant_tombstones WHERE dropped_tenant_id = $1)`, tenantID).Scan(&dropped); err != nil {
		return false, fmt.Errorf("read the tenant tombstone: %w", err)
	}
	return dropped, nil
}

// mssqlLockTenantSuspended is pgLockTenantSuspended for SQL Server: UPDLOCK, ROWLOCK is the drop's own lock clause on the same row. Two statements, so the tombstone read takes
// its own statement-level snapshot of the committed state after the lock was granted.
func mssqlLockTenantSuspended(ctx context.Context, tx *sql.Tx, tenantID string) (bool, error) {
	var suspended bool
	switch err := tx.QueryRowContext(ctx, `SELECT suspended FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @p1`, tenantID).Scan(&suspended); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		suspended = false
	default:
		return false, fmt.Errorf("lock the tenant row: %w", err)
	}
	if suspended {
		return true, nil
	}
	var dropped bool
	if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN EXISTS (SELECT 1 FROM admin.tenant_tombstones WHERE dropped_tenant_id = @p1) THEN CAST(1 AS bit) ELSE CAST(0 AS bit) END`, tenantID).Scan(&dropped); err != nil {
		return false, fmt.Errorf("read the tenant tombstone: %w", err)
	}
	return dropped, nil
}

// NoTenantSuspensionMarker is implemented by a store that deliberately has no notion of a suspended
// tenant, and says so. MySQLStore is the one such store: it is single-tenant by construction (D1,
// mysql/038), so there is no admin.tenants row to consult.
//
// It exists because the start paths used to decide "may this tenant start work" with a bare type
// assertion on TenantSuspensionReader, and a store that failed the assertion was NOT refused -- the check
// was skipped without a word. That made "cannot answer" and "answered no" the same thing, which is how a
// sharded store (cleat#3596) and a suspended tenant's plugin starts (cleat#3594) went unguarded without
// anything failing. A store now has to be one or the other: a reader, or a declared opt-out.
type NoTenantSuspensionMarker interface {
	NoTenantSuspension()
}

// ErrTenantSuspensionUnanswerable is what TenantSuspended returns for a store that is neither a
// TenantSuspensionReader nor a NoTenantSuspensionMarker. A start path turns it into a refusal.
var ErrTenantSuspensionUnanswerable = errors.New(
	"store can neither report whether a tenant is suspended nor declares that it has no such notion")

// TenantSuspended asks a store whether tenantID is suspended, and refuses to guess.
//
//   - a TenantSuspensionReader answers (and its error is returned, never read as "not suspended");
//   - a NoTenantSuspensionMarker is "not suspended" -- by its own declaration, not by default;
//   - anything else is ErrTenantSuspensionUnanswerable, naming the store's type.
//
// A reader wins over a marker if a type somehow carries both: the more specific answer is the one to
// believe.
func TenantSuspended(ctx context.Context, store any, tenantID string) (bool, error) {
	if r, ok := store.(TenantSuspensionReader); ok {
		return r.IsTenantSuspended(ctx, tenantID)
	}
	if _, ok := store.(NoTenantSuspensionMarker); ok {
		return false, nil
	}
	return false, fmt.Errorf("%w: %T (add IsTenantSuspended(ctx, tenantID) (bool, error), or NoTenantSuspension() if the store has no tenants to suspend)",
		ErrTenantSuspensionUnanswerable, store)
}

// TenantExposurePolicyReader reports whether an operator has opted a tenant
// into the `public` exposure class (cleat#1986). It is the read half of the
// per-tenant operator opt-in ResolveDeployableExposure's doc comment names as
// the thing that does not exist yet -- it now does, here.
//
// Same shape as TenantSuspensionReader, and for the same reason: a deploy
// path type-asserts the store it already has rather than opening a second
// connection or a second store type for a single-column, primary-key lookup.
//
// NOT IMPLEMENTED FOR MySQLStore, matching IsTenantSuspended's own asymmetry
// above -- MySQL is single-tenant by construction (D1, mysql/038), so there is
// no cross-tenant operator policy to consult there. A deploy path that type-
// asserts against a store that does not implement this must treat the miss as
// "not opted in" (see ResolveDeployableExposure's caller contract), never as
// "nothing to check" -- the fail-closed default this whole feature exists to
// get right.
type TenantExposurePolicyReader interface {
	AllowsPublicExposure(ctx context.Context, tenantID string) (bool, error)
}

// AllowsPublicExposure reports whether admin.tenants has opted this tenant
// into `public`.
//
// A tenant with no row is NOT opted in. Same reasoning as IsTenantSuspended:
// admin.tenants is a registry a deployment can run without fully populating,
// and treating "absent" as "opted in" would be the exact permissive default
// cleat#1986's owner decision refuses -- "refused at deploy otherwise" means
// absence of a grant, not merely a false value in one.
func (s *PostgresStore) AllowsPublicExposure(ctx context.Context, tenantID string) (bool, error) {
	var allowed bool
	err := s.db.QueryRowContext(ctx,
		`SELECT allow_public_exposure FROM admin.tenants WHERE tenant_id = $1::uuid`, tenantID).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("allows public exposure: %w", err)
	}
	return allowed, nil
}

// AllowsPublicExposure is the SQL Server form. See the PostgreSQL implementation.
func (s *MSSQLStore) AllowsPublicExposure(ctx context.Context, tenantID string) (bool, error) {
	var allowed bool
	err := s.db.QueryRowContext(ctx,
		`SELECT allow_public_exposure FROM admin.tenants WHERE tenant_id = @p1`, tenantID).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("allows public exposure: %w", err)
	}
	return allowed, nil
}
