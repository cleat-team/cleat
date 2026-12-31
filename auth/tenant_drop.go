package auth

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/internal/auditexpect"
	"github.com/cleat-team/cleat/internal/tenantdrop"
)

// Dropping a tenant, the store half. cleat#3552, B3b-2. The route that calls it is in cmd/cleat-worker.
//
// A drop is ONE TRANSACTION that does, in this order:
//
//  1. lock the tenant's admin.tenants row, so that a resume, a second drop or a suspend cannot interleave;
//  2. check the preconditions the lock makes stable: the tenant is suspended, and it has no unsettled run;
//  3. read where each of the tenant's own audit chains ends, because the drop is about to delete them;
//  4. write the tombstone;
//  5. call admin.drop_tenant, which deletes the tenant.
//
// Everything is atomic, so a drop that fails anywhere leaves the tenant exactly as it was, with no
// tombstone, and a drop that succeeds leaves the tombstone and no tenant. The tombstone is the one record of
// the drop that is atomic with it. The audit log's row for the request is enqueued after the handler
// returns (plugins/auditlog/middleware.go), so a crash in between loses it; the tombstone holds the
// principal, the time and the end of each of the dropped tenant's chains without it.
//
// WHAT THIS DOES NOT DO, so a reader does not credit it with more. It does not stop a run that is already
// executing: it REFUSES while any run is unsettled, and the operator settles or cancels them first. It does
// not close the window between a start that read the suspended flag before the suspend and the insert of its
// run: a run inserted in that window after the count is deleted by the drop, as every row of the tenant is.
// And it does not clear what the worker holds in memory for the tenant; the egress allowlist cache lives out
// its TTL.

// The two reasons a drop is refused for a tenant the caller may act on. Both are carried by
// DropRefusedError, which an API turns into a 409.
const (
	DropRefusedNotSuspended  = "not_suspended"
	DropRefusedUnsettledRuns = "unsettled_runs"
)

// DropRefusedError is a drop that cannot proceed yet and may succeed after the operator acts.
type DropRefusedError struct {
	Reason string
	// Unsettled is the number of runs that have not reached a terminal status. Set for
	// DropRefusedUnsettledRuns.
	Unsettled int64
}

func (e *DropRefusedError) Error() string {
	switch e.Reason {
	case DropRefusedNotSuspended:
		return "auth: the tenant must be suspended before it is dropped"
	default:
		return fmt.Sprintf("auth: the tenant has %d unsettled run(s); settle or cancel them before dropping it", e.Unsettled)
	}
}

// DropRequest is what a caller asks for.
type DropRequest struct {
	TenantID uuid.UUID

	// Incarnation binds a checked request to the tenant described by its plan.
	// A nil value binds the drop by ID alone.
	Incarnation *int64

	// AuditExpectation requests a comparison under the audit writer's locks.
	// A nil value accepts audit loss, with or without an incarnation binding.
	AuditExpectation *auditexpect.Expectation

	// DroppedBy is the principal making the request: the same string the tenant's created_by uses, so
	// "clew-service" for a provision key and "operator:<KeyID>" for an admin key. Required.
	DroppedBy string

	// OnlyCreator, when set, limits the drop to a tenant that principal created. A tenant it did not
	// create, one made offline and one that does not exist all answer ErrTenantNotFound, so the answer
	// confirms nothing about a tenant the caller has no claim to. Empty means any tenant, and is for the
	// caller that is entitled to say so; it is a separate field rather than a flag so that an empty
	// variable cannot widen access by accident -- it can only fail to narrow it, and the handler that sets
	// it is the one deciding by scope.
	OnlyCreator string

	// Schema is the schema holding this deployment's cleat tables, the worker's --schema. PostgreSQL only,
	// and required there: admin.drop_tenant refuses an empty one rather than resolve through search_path.
	Schema string

	// NotAfter, when non-nil, makes this a DRAINED drop (cleat#3552 S5c-2b): the checks of checkDrained run
	// under the lock, in order, before the suspended check, and Incarnation must be positive. Nil is every
	// other drop, whose path is unchanged.
	NotAfter *time.Time

	// Fence is the drain fence the caller read. Only a drained drop (NotAfter set) carries one, and it
	// REQUIRES one: absent is ErrFenceRequired. See Tombstone.DrainFence for the repeat.
	Fence *int64
}

// Tombstone is the record a drop leaves.
type Tombstone struct {
	TenantID  uuid.UUID
	Name      string
	OrgID     uuid.UUID
	CreatedBy string
	DroppedBy string
	DroppedAt time.Time

	// Incarnation is absent for tombstones written before S5k.
	Incarnation *int64

	// DrainFence is the dropped tenant's drain fence at the drop, absent for a tombstone written before S5d.
	// A repeat of a drained drop is answered only for the fence that made this tombstone.
	DrainFence *int64

	// AuditChainSeq and AuditChainHash are where the dropped tenant's ACCESS audit chain ended. Nil when
	// the tenant had no chain in that stream: the audit plugin was not installed, or never recorded a row
	// for it. The names are unchanged since cleat#3552 and now mean the access stream specifically;
	// renaming them would buy nothing and churn a compatibility surface.
	AuditChainSeq  *int64
	AuditChainHash *string

	// AuditDomainChainSeq and AuditDomainChainHash are where the tenant's DOMAIN audit chain ended. Nil
	// when it had no domain chain, which is every tenant until a production path writes a domain row
	// (slice S3). They hold the same kind of value the access pair does: a chain position and a hash,
	// taken from the head row rather than from any row's contents.
	AuditDomainChainSeq  *int64
	AuditDomainChainHash *string
}

// The two audit streams a tenant can have. The plugin's own constants are unexported and out of this
// task's scope, so the names are spelled here; they are the values the plugin's `stream` column holds.
const (
	auditStreamAccess = "access"
	auditStreamDomain = "domain"
)

// DropResult is the outcome of DropTenant.
type DropResult struct {
	Tombstone          Tombstone
	AuditCoverage      auditexpect.Expectation
	AuditExpectation   string
	AuditUnchainedLoss int64

	// AlreadyDropped is true when the tenant was gone and its tombstone was found: a repeat of a drop that
	// succeeded. Nothing was changed by this call.
	AlreadyDropped bool
}

// dropStmts are one dialect's statements.
type dropStmts struct {
	lockTenant      string // name, org_id, created_by, suspended, incarnation, drain_fence
	readTombstone   string
	insertTombstone string
	unsettled       string
}

func dropStatements(dialect string) (dropStmts, error) {
	switch dialect {
	case DialectPostgres:
		return dropStmts{
			lockTenant:    `SELECT name, org_id::text, COALESCE(created_by, ''), suspended, incarnation, drain_fence FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE`,
			readTombstone: `SELECT name, org_id::text, COALESCE(created_by, ''), dropped_by, dropped_at, audit_chain_seq, audit_chain_hash, audit_domain_chain_seq, audit_domain_chain_hash, incarnation, drain_fence FROM admin.tenant_tombstones WHERE dropped_tenant_id = $1`,
			insertTombstone: `INSERT INTO admin.tenant_tombstones (dropped_tenant_id, name, org_id, created_by, dropped_by, audit_chain_seq, audit_chain_hash, audit_domain_chain_seq, audit_domain_chain_hash, incarnation, drain_fence)
				VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, $7, $8, $9, $10, $11) RETURNING dropped_at`,
			unsettled: tenantdrop.UnsettledPostgres,
		}, nil
	case DialectMSSQL:
		return dropStmts{
			lockTenant:    `SELECT name, LOWER(CONVERT(NVARCHAR(36), org_id)), ISNULL(created_by, N''), suspended, incarnation, drain_fence FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @p1`,
			readTombstone: `SELECT name, LOWER(CONVERT(NVARCHAR(36), org_id)), ISNULL(created_by, N''), dropped_by, dropped_at, audit_chain_seq, audit_chain_hash, audit_domain_chain_seq, audit_domain_chain_hash, incarnation, drain_fence FROM admin.tenant_tombstones WHERE dropped_tenant_id = @p1`,
			insertTombstone: `INSERT INTO admin.tenant_tombstones (dropped_tenant_id, name, org_id, created_by, dropped_by, audit_chain_seq, audit_chain_hash, audit_domain_chain_seq, audit_domain_chain_hash, incarnation, drain_fence)
				OUTPUT INSERTED.dropped_at
				VALUES (@p1, @p2, @p3, NULLIF(@p4, N''), @p5, @p6, @p7, @p8, @p9, @p10, @p11)`,
			unsettled: tenantdrop.UnsettledMSSQL,
		}, nil
	default:
		return dropStmts{}, fmt.Errorf("auth: dropping a tenant is not supported for %s: multi-tenancy is PostgreSQL and SQL Server only", dialect)
	}
}

// DropTenant drops a tenant and leaves its tombstone. See the file comment for the order and what is
// atomic.
//
// Repeating a drop that succeeded answers AlreadyDropped with the tombstone and changes nothing, so a
// caller whose response was lost can repeat the request. Who may see that is decided as for the tenant
// itself: with OnlyCreator set, the tombstone's recorded creator must match, or it is ErrTenantNotFound.
//
// A DRAINED drop (req.NotAfter set; see tenant_drained.go) adds, under the lock and before the suspended
// check, checkDrained's four guards in their fixed order, and answers a repeat only for the fence that made
// the tombstone: no fence is ErrFenceRequired and any other is ErrFenceMoved, never AlreadyDropped. The
// deadline is NOT consulted for a repeat, because a lost reply is repeated after the drop committed. Every
// other request takes the path it always did.
func (s *TenantStore) DropTenant(ctx context.Context, req DropRequest) (DropResult, error) {
	st, err := dropStatements(s.dialect)
	if err != nil {
		return DropResult{}, err
	}
	if strings.TrimSpace(req.DroppedBy) == "" {
		return DropResult{}, errors.New("auth: a drop needs the principal making it")
	}
	if req.TenantID == uuid.Nil {
		return DropResult{}, errors.New("auth: the default tenant cannot be dropped")
	}
	if s.dialect == DialectPostgres && req.Schema == "" {
		return DropResult{}, errors.New("auth: a PostgreSQL drop needs the schema the cleat tables live in (the worker's --schema)")
	}

	if (req.Incarnation == nil && req.AuditExpectation != nil) || (req.Incarnation != nil && *req.Incarnation <= 0) {
		return DropResult{}, errors.New("auth: a checked drop needs a positive incarnation")
	}
	drained := req.NotAfter != nil
	if drained && req.Incarnation == nil {
		return DropResult{}, errors.New("auth: a drained drop needs a positive incarnation")
	}
	if !drained && req.Fence != nil {
		return DropResult{}, errors.New("auth: a fence belongs to a drained drop, which needs a not_after")
	}
	tx, done, err := s.beginDropTx(ctx, req.TenantID)
	if err != nil {
		return DropResult{}, err
	}
	defer done()
	defer func() { _ = tx.Rollback() }()

	// 1. Lock the tenant.
	var name, orgID, createdBy string
	var suspended bool
	var incarnation, drainFence int64
	switch err := tx.QueryRowContext(ctx, st.lockTenant, req.TenantID.String()).Scan(&name, &orgID, &createdBy, &suspended, &incarnation, &drainFence); {
	case errors.Is(err, sql.ErrNoRows):
		// No tenant. If a tombstone says it was dropped, this is a repeat.
		tomb, found, terr := readTombstone(ctx, tx, st, req.TenantID)
		if terr != nil {
			return DropResult{}, terr
		}
		if !found || !mayActOn(req.OnlyCreator, tomb.CreatedBy) {
			return DropResult{}, ErrTenantNotFound
		}
		if err := compareDropIncarnation(req.Incarnation, tomb.Incarnation); err != nil {
			return DropResult{}, err
		}
		if drained {
			// A repeat is answered for the fence that made THIS tombstone and no other. The deadline is not
			// consulted: a lost reply is repeated after the drop committed, and the request's time has
			// nothing to say about a drop that is already done. An absent fence is refused rather than
			// matched, because a request without one cannot have been the drop that wrote a fenced
			// tombstone, and a tombstone without one (written before S5d) is not provably this request's.
			if req.Fence == nil {
				return DropResult{}, ErrFenceRequired
			}
			if tomb.DrainFence == nil || *tomb.DrainFence != *req.Fence {
				return DropResult{}, ErrFenceMoved
			}
		}
		return DropResult{Tombstone: tomb, AlreadyDropped: true}, nil
	case err != nil:
		return DropResult{}, err
	}
	if !mayActOn(req.OnlyCreator, createdBy) {
		return DropResult{}, ErrTenantNotFound
	}

	if drained {
		if s.afterDrainedLock != nil {
			s.afterDrainedLock()
		}
		now, err := readDBClock(ctx, tx, s.dialect)
		if err != nil {
			return DropResult{}, err
		}
		if err := checkDrained(drainedRow{Incarnation: incarnation, DrainFence: drainFence},
			drainedRequest{NotAfter: *req.NotAfter, Fence: req.Fence, Incarnation: *req.Incarnation}, now, true); err != nil {
			return DropResult{}, err
		}
	} else if err := compareDropIncarnation(req.Incarnation, &incarnation); err != nil {
		return DropResult{}, err
	}
	// 2. Preconditions.
	if !suspended {
		return DropResult{}, &DropRefusedError{Reason: DropRefusedNotSuspended}
	}
	var unsettled int64
	if err := tx.QueryRowContext(ctx, st.unsettled, req.TenantID.String()).Scan(&unsettled); err != nil {
		return DropResult{}, fmt.Errorf("auth: count the tenant's unsettled runs: %w", err)
	}
	if unsettled > 0 {
		return DropResult{}, &DropRefusedError{Reason: DropRefusedUnsettledRuns, Unsettled: unsettled}
	}

	// 3. Bind the expected coverage, or sample the legacy pair when loss was accepted.
	res := DropResult{AuditExpectation: "none", Tombstone: Tombstone{Incarnation: &incarnation}}
	var baseline []tenantdrop.AuditRelation
	if req.AuditExpectation != nil {
		baseline, err = s.compareDropAudit(ctx, tx, req, &res)
		if err != nil {
			return DropResult{}, err
		}
		if s.beforeDropDelete != nil {
			s.beforeDropDelete()
		}
	} else {
		seq, hash, err := s.readChainHead(ctx, tx, req.TenantID, auditStreamAccess)
		if err != nil {
			return DropResult{}, err
		}
		domainSeq, domainHash, err := s.readChainHead(ctx, tx, req.TenantID, auditStreamDomain)
		if err != nil {
			return DropResult{}, err
		}

		res.Tombstone.AuditChainSeq, res.Tombstone.AuditChainHash = seq, hash
		res.Tombstone.AuditDomainChainSeq, res.Tombstone.AuditDomainChainHash = domainSeq, domainHash
	}
	tomb := &res.Tombstone
	// 4. The tombstone.
	oid, err := uuid.Parse(orgID)
	if err != nil {
		return DropResult{}, fmt.Errorf("auth: the tenant's org id %q is not a UUID: %w", orgID, err)
	}
	var droppedAt time.Time
	if err := tx.QueryRowContext(ctx, st.insertTombstone,
		req.TenantID.String(), name, oid.String(), createdBy, req.DroppedBy, tomb.AuditChainSeq, tomb.AuditChainHash, tomb.AuditDomainChainSeq, tomb.AuditDomainChainHash, incarnation, drainFence).Scan(&droppedAt); err != nil {
		return DropResult{}, fmt.Errorf("auth: write the tombstone: %w", err)
	}

	// 5. The drop.
	switch s.dialect {
	case DialectPostgres:
		_, err = tx.ExecContext(ctx, `SELECT admin.drop_tenant($1::uuid, $2)`, req.TenantID.String(), req.Schema)
	default:
		// This procedure sets SESSION_CONTEXT tenant_id to the tenant being dropped and restores the caller's
		// value only on the normal path and in CATCH. A request that is cancelled inside it (the worker passes
		// r.Context()) is a TDS attention, CATCH does not run, the transaction rolls back and the dropped
		// tenant stays in the SESSION (measured, cleat#3647). It runs as the application login, the one the
		// tenant-scoped stores use. What keeps the stale value from the next statement is beginDropTx's
		// release(), which discards a connection it cannot clear, and behind it go-mssqldb (v1.11.2 when measured
		// on 2026-10-31, v1.12.0 on 2026-12-31) resetting
		// the session when database/sql reuses the connection. release() was not always a layer: it swallowed
		// the clear's failure on exactly this path (cleat#3647).
		// engine.TestACancelledCallThatSetsTheSessionContextIsNotSeenByTheNextPoolUse is what notices if a
		// driver bump loses the reset, and TestAClientAbortDuringADropLeavesNoTenantOnThePool pins release().
		// Not covered (unmeasured as of 2026-12-31, handed to cleat#5407 when cleat#3647 closed): any other
		// driver or pooler, and READ_COMMITTED_SNAPSHOT on.
		_, err = tx.ExecContext(ctx, `EXEC admin.drop_tenant @tenant_id = @p1`, req.TenantID.String())
	}
	if err != nil {
		return DropResult{}, fmt.Errorf("auth: admin.drop_tenant: %w", err)
	}
	if req.AuditExpectation != nil {
		if s.afterDropRoutine != nil {
			s.afterDropRoutine()
		}
		if err := tenantdrop.CheckAuditDeletion(ctx, tx, s.dialect, baseline); err != nil {
			return DropResult{}, err
		}
		if s.beforeDropCommit != nil {
			s.beforeDropCommit()
		}
	}
	if err := tx.Commit(); err != nil {
		return DropResult{}, err
	}
	tomb.TenantID, tomb.Name, tomb.OrgID, tomb.CreatedBy = req.TenantID, name, oid, createdBy
	tomb.DroppedBy, tomb.DroppedAt = req.DroppedBy, droppedAt
	return res, nil
}

// mayActOn reports whether a caller limited to onlyCreator may act on a tenant created by createdBy.
// Empty onlyCreator is no limit; otherwise the creator must be recorded and equal, compared here in Go
// exactly as ConfirmProvisionedTenant and SuspendTenantByCreator compare it, because SQL Server's
// default collation is case-insensitive and PostgreSQL's is not.
func mayActOn(onlyCreator, createdBy string) bool {
	return onlyCreator == "" || (createdBy != "" && createdBy == onlyCreator)
}

// clearTenantStmt clears the session tenant on a SQL Server connection.
const clearTenantStmt = `EXEC sp_set_session_context @key = N'tenant_id', @value = NULL`

// releaseClearTimeout bounds the clear releaseTenantConn runs; one that has not answered by then fails and
// the connection is discarded.
const releaseClearTimeout = 5 * time.Second

// releaseTenantConn puts a pinned SQL Server connection back as it found it: it clears the tenant the
// caller set and closes the connection, and when the clear does not succeed it discards the connection
// instead of pooling it.
//
// FAIL CLOSED (cleat#3647). A connection whose clear did not succeed may still carry the tenant, and must
// never go back to the pool. This used to discard the error and return the connection anyway, and the
// clear does fail: a request cancelled inside admin.drop_tenant is a TDS attention, database/sql rolls the
// transaction back itself, the driver's connection is left holding the aborted transaction, so the next
// batch is refused with "server does not have an active transaction ... XACT_ABORT" and the context stayed
// set. Only the driver's session reset on reuse kept the next statement from running as the dropped tenant.
// Returning ErrBadConn from Raw makes database/sql close the connection instead of pooling it.
//
// The clear runs on a context of its own, not the caller's: it must run even when the request was
// cancelled, and it is bounded (releaseClearTimeout) because it is on the request path and a clear that
// does not answer is a connection to discard, not one to wait on. scopedRead (cleat#3678) uses it too, so
// neither path depends on the driver's reset.
func releaseTenantConn(conn *sql.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), releaseClearTimeout)
	defer cancel()
	if _, err := conn.ExecContext(ctx, clearTenantStmt); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	_ = conn.Close()
}

// beginDropTx opens the transaction and gives it the tenant's scope. The returned func must be called
// when the transaction is over, and puts the connection back as it found it.
//
// PostgreSQL scopes with set_config(..., true), which is transaction-local and cannot outlive it.
// SQL Server's session context belongs to the CONNECTION, so the transaction is pinned to one and the
// context is cleared before the connection returns to the pool; a pooled connection that kept it would
// serve the next caller as this tenant. A connection that cannot be cleared is discarded, not pooled.
func (s *TenantStore) beginDropTx(ctx context.Context, tenantID uuid.UUID) (*sql.Tx, func(), error) {
	switch s.dialect {
	case DialectPostgres:
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `SELECT set_config('cleat.tenant_id', $1, true)`, tenantID.String()); err != nil {
			_ = tx.Rollback()
			return nil, nil, fmt.Errorf("auth: scope the drop to the tenant: %w", err)
		}
		return tx, func() {}, nil
	default:
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return nil, nil, err
		}
		release := func() { releaseTenantConn(conn) }
		if _, err := conn.ExecContext(ctx, `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, tenantID.String()); err != nil {
			release()
			return nil, nil, fmt.Errorf("auth: scope the drop to the tenant: %w", err)
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			release()
			return nil, nil, err
		}
		return tx, release, nil
	}
}

// readChainHead reads where ONE stream of the tenant's audit chain ends. Both returns are nil when it
// has no head row in that stream, or the plugin's tables are absent.
//
// The caller names the stream: a tenant has two chains after slice S1, and an unqualified read of the
// head table returns an arbitrary one of the two.
//
// The audit log is a plugin, so its tables exist only where the plugin ran its migrations. On PostgreSQL
// the schema is read from admin.plugin_tables, the same registry admin.drop_tenant deletes by, so this
// reads exactly what the drop is about to remove; on SQL Server the plugin's tables are unqualified and
// OBJECT_ID resolves them the way the plugin does.
func (s *TenantStore) readChainHead(ctx context.Context, tx *sql.Tx, tenantID uuid.UUID, stream string) (*int64, *string, error) {
	var seq sql.NullInt64
	var hash sql.NullString
	switch s.dialect {
	case DialectPostgres:
		var schema sql.NullString
		err := tx.QueryRowContext(ctx,
			`SELECT schema_name FROM admin.plugin_tables
			 WHERE table_name = 'audit_chain_heads' AND tenant_scoped
			   AND to_regclass(format('%I.%I', schema_name, table_name)) IS NOT NULL
			 ORDER BY schema_name LIMIT 1`).Scan(&schema)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("auth: find the audit chain table: %w", err)
		}
		err = tx.QueryRowContext(ctx,
			fmt.Sprintf(`SELECT seq, hash FROM %s.audit_chain_heads WHERE tenant_id = $1 AND stream = $2`, quoteIdent(schema.String)),
			tenantID.String(), stream).Scan(&seq, &hash)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("auth: read the tenant's audit chain head: %w", err)
		}
	default:
		err := tx.QueryRowContext(ctx,
			`IF OBJECT_ID(N'audit_chain_heads', N'U') IS NULL
				SELECT CAST(NULL AS bigint), CAST(NULL AS char(64))
			ELSE
				EXEC sp_executesql N'SELECT seq, hash FROM audit_chain_heads WHERE tenant_id = @t AND stream = @s', N'@t uniqueidentifier, @s nvarchar(16)', @t = @p1, @s = @p2`,
			tenantID.String(), stream).Scan(&seq, &hash)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("auth: read the tenant's audit chain head: %w", err)
		}
	}
	var s2 *int64
	var h2 *string
	if seq.Valid {
		s2 = &seq.Int64
	}
	if hash.Valid {
		h := strings.TrimSpace(hash.String)
		h2 = &h
	}
	return s2, h2, nil
}

// readTombstone reads a tenant's tombstone inside the drop's transaction.
func readTombstone(ctx context.Context, tx *sql.Tx, st dropStmts, tenantID uuid.UUID) (Tombstone, bool, error) {
	// The read selects one column more than the delete that shares scanTombstone: the tombstone's drain
	// fence. The wrapper appends its destination, so scanTombstone and the delete are unchanged.
	var fence sql.NullInt64
	row := tx.QueryRowContext(ctx, st.readTombstone, tenantID.String())
	t, found, err := scanTombstone(func(dest ...any) error { return row.Scan(append(dest, &fence)...) }, tenantID)
	if err != nil {
		return Tombstone{}, false, fmt.Errorf("auth: read the tombstone: %w", err)
	}
	if fence.Valid {
		t.DrainFence = &fence.Int64
	}
	return t, found, nil
}

// scanTombstone reads one tombstone row from a statement that selects, in this order, name, org_id, created_by,
// dropped_by, dropped_at, audit_chain_seq, audit_chain_hash, audit_domain_chain_seq and
// audit_domain_chain_hash and incarnation. The read and the delete share it so that the row a caller was shown before a delete
// and the row the delete returns are scanned the same way. It returns the driver's error as it is: each caller
// says which statement failed, because "read the tombstone" on a failed DELETE sends whoever is debugging it to
// the wrong statement.
func scanTombstone(scan func(dest ...any) error, tenantID uuid.UUID) (Tombstone, bool, error) {
	t := Tombstone{TenantID: tenantID}
	var orgID string
	var seq, domainSeq sql.NullInt64
	var hash, domainHash sql.NullString
	err := scan(&t.Name, &orgID, &t.CreatedBy, &t.DroppedBy, &t.DroppedAt, &seq, &hash, &domainSeq, &domainHash, &t.Incarnation)
	if errors.Is(err, sql.ErrNoRows) {
		return Tombstone{}, false, nil
	}
	if err != nil {
		return Tombstone{}, false, err
	}
	if oid, perr := uuid.Parse(orgID); perr == nil {
		t.OrgID = oid
	}
	if seq.Valid {
		t.AuditChainSeq = &seq.Int64
	}
	if hash.Valid {
		h := strings.TrimSpace(hash.String)
		t.AuditChainHash = &h
	}
	if domainSeq.Valid {
		t.AuditDomainChainSeq = &domainSeq.Int64
	}
	if domainHash.Valid {
		h := strings.TrimSpace(domainHash.String)
		t.AuditDomainChainHash = &h
	}
	return t, true, nil
}

// quoteIdent renders a PostgreSQL identifier the way quote_ident does.
func quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

// IncarnationMovedError carries the caller's requested incarnation.
type IncarnationMovedError struct {
	Requested int64
}

func (e *IncarnationMovedError) Error() string {
	return "the requested tenant incarnation has moved"
}

func compareDropIncarnation(requested, actual *int64) error {
	if requested != nil && (actual == nil || *actual != *requested) {
		return &IncarnationMovedError{Requested: *requested}
	}
	return nil
}

// DropAuditCoverageError reports the observed coverage when it differs from the request.
type DropAuditCoverageError struct {
	Observed auditexpect.Expectation
}

func (e *DropAuditCoverageError) Error() string { return "the tenant's audit coverage has moved" }

// DropUnchainedCount is the number of unchained rows in one schema and stream.
type DropUnchainedCount struct {
	Schema    string `json:"schema"`
	Stream    string `json:"stream"`
	Unchained int64  `json:"unchained"`
}

// DropUnchainedError reports streams with unaccepted rows outside the hash chain.
type DropUnchainedError struct {
	Counts []DropUnchainedCount
}

func (e *DropUnchainedError) Error() string { return "the tenant has unchained audit rows" }

func (s *TenantStore) compareDropAudit(ctx context.Context, tx *sql.Tx, req DropRequest, res *DropResult) ([]tenantdrop.AuditRelation, error) {
	baseline, err := tenantdrop.InventoryAudit(ctx, tx, s.dialect)
	if err != nil {
		return nil, err
	}
	heads, err := tenantdrop.LockAuditHeads(ctx, tx, s.dialect, baseline, req.TenantID, s.afterDropHeadLock)
	if err != nil {
		return nil, err
	}
	if s.beforeDropCount != nil {
		s.beforeDropCount()
	}
	counts, err := tenantdrop.CountAudit(ctx, tx, s.dialect, baseline, req.TenantID)
	if err != nil {
		return nil, err
	}

	for _, count := range counts {
		if count.Stream != auditStreamAccess && count.Stream != auditStreamDomain {
			return nil, fmt.Errorf("count tenant audit events in %s: unexpected stream", count.Schema)
		}
	}
	res.AuditCoverage = dropAuditCoverage(baseline, heads, counts)
	if !auditexpect.EqualCoverage(withEmptyAuditStreams(*req.AuditExpectation), res.AuditCoverage) {
		return nil, &DropAuditCoverageError{Observed: res.AuditCoverage}
	}
	var unchained []DropUnchainedCount
	for _, schema := range res.AuditCoverage.Schemas {
		for _, stream := range schema.Streams {
			if stream.Unchained > 0 {
				unchained = append(unchained, DropUnchainedCount{schema.Schema, stream.Stream, stream.Unchained})
				res.AuditUnchainedLoss += stream.Unchained
			}
		}
	}
	if len(unchained) > 0 && req.AuditExpectation.UnchainedLoss != "accepted" {
		return nil, &DropUnchainedError{Counts: unchained}
	}

	tomb := &res.Tombstone
	for _, head := range heads {
		if head.Schema != baseline[0].Schema {
			break
		}
		if head.Seq == 0 {
			continue
		}
		switch head.Stream {
		case auditStreamAccess:
			tomb.AuditChainSeq, tomb.AuditChainHash = &head.Seq, &head.Hash
		case auditStreamDomain:
			tomb.AuditDomainChainSeq, tomb.AuditDomainChainHash = &head.Seq, &head.Hash
		}
	}
	res.AuditExpectation = "matched"
	return baseline, nil
}

func dropAuditCoverage(baseline []tenantdrop.AuditRelation, heads []tenantdrop.AuditHead, counts []tenantdrop.AuditCount) auditexpect.Expectation {
	type streamKey struct{ schema, stream string }
	byStream := make(map[streamKey]auditexpect.Stream, len(heads)+len(counts))
	for _, head := range heads {
		byStream[streamKey{head.Schema, head.Stream}] = auditexpect.Stream{Seq: head.Seq, Hash: head.Hash}
	}
	for _, count := range counts {
		key := streamKey{count.Schema, count.Stream}
		stream := byStream[key]
		stream.Events, stream.Unchained = count.Events, count.Unchained
		byStream[key] = stream
	}

	observed := auditexpect.Expectation{Schemas: []auditexpect.Schema{}}
	seen := make(map[string]bool, len(baseline))
	zero := strings.Repeat("0", 64)
	for _, rel := range baseline {
		if seen[rel.Schema] {
			continue
		}
		seen[rel.Schema] = true
		schema := auditexpect.Schema{Schema: rel.Schema}
		holdsRows := false
		for _, name := range []string{auditStreamAccess, auditStreamDomain} {
			stream := byStream[streamKey{rel.Schema, name}]
			stream.Stream = name
			if stream.Seq == 0 {
				stream.Hash = zero
			}
			holdsRows = holdsRows || stream.Seq != 0 || stream.Events > 0
			schema.Streams = append(schema.Streams, stream)
		}
		if holdsRows {
			observed.Schemas = append(observed.Schemas, schema)
		}
	}
	return observed
}

// Export-derived expectations omit empty streams. Compare their implicit zero
// checkpoint in every named schema so any newly nonempty stream still refuses.
func withEmptyAuditStreams(expected auditexpect.Expectation) auditexpect.Expectation {
	expected.Schemas = slices.Clone(expected.Schemas)
	for i := range expected.Schemas {
		schema := &expected.Schemas[i]
		if len(schema.Streams) != 1 {
			continue
		}
		missing := auditStreamDomain
		if schema.Streams[0].Stream == auditStreamDomain {
			missing = auditStreamAccess
		}
		schema.Streams = append(slices.Clone(schema.Streams), auditexpect.Stream{Stream: missing, Hash: strings.Repeat("0", 64)})
	}
	return expected
}
