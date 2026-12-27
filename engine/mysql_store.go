package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// MySQL error code helpers
// ---------------------------------------------------------------------------

func isDuplicateKeyError(err error) bool {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1062
	}
	return false
}

func isLockWaitTimeout(err error) bool {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1205
	}
	return false
}

func isDeadlockError(err error) bool {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlErr.Number == 1213
	}
	return false
}

// isSignalsWorkflowFKViolation checks for a foreign-key violation (error
// 1452) on workflow_signals' FK to workflow_instances(id)
// (migrations/mysql/001_schema.sql). MySQL auto-names this constraint
// rather than carrying a fixed one, so it is identified by the CHILD table
// -- "workflow_signals" -- which a 1452 message always includes and which
// this table's schema references in exactly one FK, rather than by a name
// that depends on creation order and could change across a schema rebuild.
//
// deliverSignalTx's EXISTS-gated INSERT (this file) reads
// workflow_instances as a plain, non-locking SELECT: the EXISTS predicate
// can be true when it is evaluated and false by the time the INSERT's own
// FK check runs a moment later, if the target is hard-deleted in between --
// a purge racing a signal, in the caller's own tenant. When that race is
// lost, the INSERT fails HERE instead of the EXISTS predicate simply being
// false, and without this check the raw FK error would reach the caller
// unwrapped, indistinguishable from an unrelated database failure and
// invisible to a caller checking errors.Is(err, ErrWorkflowNotFound) --
// including eventtriggers.signalAwaiters, which unregisters on that
// specifically and would otherwise treat this race as a transient failure
// and retry it forever against a workflow that is never coming back.
func isSignalsWorkflowFKViolation(err error) bool {
	var mysqlErr *mysql.MySQLError
	if !errors.As(err, &mysqlErr) {
		return false
	}
	if mysqlErr.Number != 1452 {
		return false
	}
	return strings.Contains(mysqlErr.Message, "workflow_signals")
}

// ---------------------------------------------------------------------------
// MySQLStore
// ---------------------------------------------------------------------------

// MySQLStore implements WorkflowStore using a MySQL 8.0+ or MariaDB 10.6+
// database. MySQL has no row-level security, so tenant isolation is
// enforced at the database level — each tenant gets its own database
// (cleat_<tenant_id>). The store's connection pool is scoped to the
// tenant's database, making cross-tenant data access impossible at the
// connection level. WHERE tenant_id = ? clauses are retained as
// defense-in-depth.
//
// Because there is no RLS, those WHERE clauses are the only thing scoping a
// query to a tenant once a connection is open — PostgreSQL's seven policies
// have no MySQL equivalent (IMPROVEMENT-PLAN.md 1.7). A tenantID of "" is
// therefore not a harmless empty filter: it is a query running with no
// identity and no database-level backstop. See requireTenant below.
type MySQLStore struct {
	db                *sql.DB
	taskQueues        []string
	tenantID          string
	dialect           Dialect
	idempotencyKeyTTL time.Duration
	notifyChannel     string // MySQL has no LISTEN/NOTIFY; empty = disabled (forward compat)

	// Encryption at rest for sensitive event payloads.
	// NOTE: MySQL does not yet support encryption at rest; these fields are
	// present for forward compatibility so that StreamEventHistory can
	// contain the same decryption guard as the Postgres variant.
	encryption               *PayloadEncryption
	encryptSensitivePayloads bool

	// lockConflictRetries, when a TEST sets it, counts the whole-transaction retries retryingLockConflict makes on this store: each time InnoDB refused a transaction as
	// a deadlock victim (1213) or a lock wait timeout (1205) and it was run again. It is nil in production and then costs one nil check. A pointer and not an
	// atomic.Int64 value because this struct is copied by value (per-tenant clones). It exists because the only server-side evidence of a deadlock, INNODB_METRICS
	// lock_deadlocks, is server-wide and moves for any session, so a test that engineers a deadlock could not tell its own from another test's (cleat#4444).
	lockConflictRetries *atomic.Int64

	// perTenantDatabase records that this store was built by
	// MySQLStoreFactory, whose topology gives each tenant its own physical
	// database (cleat_<tenant_id>). It existed for ClaimWorkflowsAcrossTenants
	// to refuse on: dropping a tenant_id predicate could not widen a
	// connection already pointed at a single tenant's database, so that claim
	// would have returned one tenant's work and reported success. #1926
	// retired ClaimWorkflowsAcrossTenants; this field is set below but has no
	// remaining reader.
	perTenantDatabase bool

	logger *slog.Logger
}

// NewMySQLStore creates a MySQLStore scoped to the given task queues.
// The taskQueues slice specifies which task queues this worker pool should
// poll (e.g., "default", "gpu", "high-memory"). Defaults to ["default"].
// The tenantID defaults to the default tenant UUID.
func NewMySQLStore(db *sql.DB, taskQueues ...string) *MySQLStore {
	tqs := taskQueues
	if len(tqs) == 0 {
		tqs = []string{"default"}
	}
	return &MySQLStore{
		db:                db,
		taskQueues:        tqs,
		tenantID:          "00000000-0000-0000-0000-000000000000",
		dialect:           DialectMySQL,
		idempotencyKeyTTL: 720 * time.Hour,
	}
}

// NoTenantSuspension implements NoTenantSuspensionMarker: MySQL is single-tenant by construction (D1,
// mysql/038), so there is no admin.tenants row and nothing to suspend. This is a declaration, not a gap --
// TenantSuspended reports "not suspended" for it only because it says so here, and a store type that
// forgets to say either thing is refused by the start paths instead of skipped.
func (*MySQLStore) NoTenantSuspension() {}

// WithIdempotencyKeyTTL returns a copy of the store with the given idempotency key TTL.
func (s *MySQLStore) WithIdempotencyKeyTTL(ttl time.Duration) *MySQLStore {
	cp := *s
	cp.idempotencyKeyTTL = ttl
	return &cp
}

// WithEncryption returns a copy of the store carrying the given payload
// encryption, with encryption at rest off.
//
// It refuses to enable encryption: MySQL cannot seal payloads, and a store
// that believes it can is only HALF sealed. StartChildWorkflowAtomic routes
// its event through encodeEventForStorage with this flag (cleat#3906), so it
// would seal a child's start event while AppendEventHistoryBatch keeps every
// ordinary event beside it plaintext -- and MySQL's populateFromPayload reads
// this column with no decryption at all, so the sealed row comes back as
// silent field loss rather than an error. See engine/event_storage_encoding.go
// for why MySQL and SQL Server are deliberately not routed through that
// encoder.
//
// The method is present, and keeps its disabled form, for forward
// compatibility: StreamEventHistory carries the same decryption guard as the
// PostgreSQL variant.
func (s *MySQLStore) WithEncryption(enc *PayloadEncryption, enabled bool) *MySQLStore {
	if enabled {
		panic("engine: payload encryption at rest cannot be enabled on MySQL; " +
			"only PostgreSQL can seal payloads (cleat#3906)")
	}
	cp := *s
	cp.encryption = enc
	cp.encryptSensitivePayloads = false
	return &cp
}

// WithLogger returns a copy of the store with the given structured logger.
func (s *MySQLStore) WithLogger(l *slog.Logger) *MySQLStore {
	cp := *s
	cp.logger = l
	return &cp
}

// log returns the configured logger or the default logger.
func (s *MySQLStore) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// requireTenant rejects an operation attempted with no tenant set.
//
// MSSQLStore has had this check since it was written, in setSessionContext:
// "tenant ID must be set before setting session context for an RLS-scoped
// transaction". MySQL had no equivalent anywhere — 90 references to s.tenantID
// across mysql_ops.go, mysql_events.go, mysql_lifecycle.go and this file, and
// not one guard. An empty tenantID simply produced a comparison against the
// empty string, which matches nothing, returns no rows and no error, and so
// reads to the caller as "this tenant has no data" rather than "this query had
// no identity".
//
// This was invisible because TestUnauthenticatedQueryRejection's type switch
// had no case for *MySQLStore: the MySQL subtest fell through to default: and
// skipped itself, unconditionally, every time — including in multi-db-ci.yml's
// test-mysql job, which exists to test MySQL. The conditional-skip audit turned
// that skip into a failure, which is how this surfaced.
//
// Scope, stated plainly: this guard is currently applied to
// GetActiveInstanceCountsByVersion only, the one method the test covers. Do not
// read the presence of this helper as a claim that MySQL tenant scoping is
// enforced.
//
// This used to point at "auditing the other ~89 tenant-scoped MySQL call
// sites" as IMPROVEMENT-PLAN.md 1.7 work that "is not done". Corrected
// 2026-08-31: tiers.yaml records multi-tenancy-mysql as NOT SUPPORTED --
// single-tenant only (D1, 2026-08-06), "a documented product boundary, not an
// open engineering item", because emulating RLS costs 6.1x on scans. So there
// is no tenant-isolation audit outstanding here, and a comment sending the
// next reader at one is worse than no comment.
//
// What this guard is actually for survives that decision, which is why it
// stays: it is a wrong-answer guard, not a multi-tenancy guard. An empty
// tenantID makes every tenant_id predicate a comparison against the empty
// string -- no rows, no error -- so a query with no identity reads to the
// caller as "this tenant has no data". That is just as wrong in the
// single-tenant deployment MySQL is supported for.
func (s *MySQLStore) requireTenant(op string) error {
	if s.tenantID == "" {
		return fmt.Errorf("%s: tenant ID must be set; MySQL has no row-level "+
			"security, so an unscoped query has no database-level backstop", op)
	}
	return nil
}

// WithTenant returns a copy of the store scoped to the given tenant ID.
// This is used in the dispatch loop to set the correct tenant context
// before executing a workflow. The returned store's methods will add
// WHERE tenant_id = ? to every tenant-scoped query.
func (s *MySQLStore) WithTenant(tenantID string) *MySQLStore {
	cp := *s
	cp.tenantID = tenantID
	return &cp
}

// beginTx starts a new transaction. MySQL has no RLS equivalent, so no
// additional setup is needed -- tenant isolation is handled by explicit
// WHERE tenant_id = ? clauses on every query.
func (s *MySQLStore) beginTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	return tx, nil
}

// beginTxReadCommitted starts a claim transaction at READ COMMITTED isolation.
//
// cleat#1116. MySQL's default REPEATABLE READ fixes a consistent-read snapshot
// at the transaction's first read, so a plain SELECT count(*) of queue_holders
// taken after the queues row is locked would still read the stale snapshot and
// two concurrent claims could both see "one slot free" and both insert. READ
// COMMITTED makes each statement read the latest committed rows, so the count
// under the queues lock is the authoritative number of holders.
func (s *MySQLStore) beginTxReadCommitted(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin tx read committed: %w", err)
	}
	return tx, nil
}

// inClausePlaceholders returns a comma-separated list of n "?" placeholders
// for use in MySQL IN (...)-clauses.
func inClausePlaceholders(n int) string {
	parts := make([]string, n)
	for i := 0; i < n; i++ {
		parts[i] = "?"
	}
	return strings.Join(parts, ", ")
}

// taskQueueClause returns the IN-clause SQL fragment and argument slice
// for filtering by the store's configured task queues.
func (s *MySQLStore) taskQueueClause() (string, []any) {
	phs := make([]string, len(s.taskQueues))
	args := make([]any, len(s.taskQueues))
	for i, tq := range s.taskQueues {
		phs[i] = "?"
		args[i] = tq
	}
	return strings.Join(phs, ", "), args
}

// ---------------------------------------------------------------------------
// RequestCancellation / CheckCancellation
// ---------------------------------------------------------------------------

// RequestCancellation sets the cancellation flag on a workflow.
func (s *MySQLStore) RequestCancellation(ctx context.Context, workflowID, reason string) error {
	return s.requestCancellationTo(ctx, workflowID, reason, nil, false)
}

// requestCancellationTo sets the flag on the END of workflowID's continue-as-new chain, under the lock that orders it against that run's continue (cleat#4340). A flag set on a run
// that then continues is carried to its successor by ContinueAsNew.
//
// guarded adds the run-row predicate of `cancel-guarded` (cleat#3552 S5c-1), and only that: MySQL has no tenant row to lock. See preemptivelySettleTo.
func (s *MySQLStore) requestCancellationTo(ctx context.Context, workflowID, reason string, settled *string, guarded bool) error {
	return s.retryingLockConflict("request cancellation", func() error {
		return s.requestCancellationOnceTo(ctx, workflowID, reason, settled, guarded)
	})
}

func (s *MySQLStore) requestCancellationOnceTo(ctx context.Context, workflowID, reason string, settled *string, guarded bool) error {
	hint, err := latestRunInChain(ctx, workflowID, s.successorOfRun)
	if err != nil {
		return fmt.Errorf("request cancellation: resolve the chain: %w", err)
	}
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("request cancellation: begin: %w", err)
	}
	defer tx.Rollback()
	end, err := s.lockChainEndTx(ctx, tx, workflowID, hint)
	if err != nil {
		return fmt.Errorf("request cancellation: lock: %w", err)
	}
	if settled != nil {
		*settled = end
	}
	// The end's status, under the lock lockChainEndTx took; see PostgresStore.requestCancellationTo.
	var endStatus string
	switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_instances WHERE id = ? AND tenant_id = ?`, end, s.tenantID).Scan(&endStatus); {
	case err == nil:
		if refusal := cooperativeRefusal(workflowID, end, endStatus); refusal != nil {
			return refusal
		}
	case errors.Is(err, sql.ErrNoRows):
		return ErrWorkflowNotFound
	default:
		return fmt.Errorf("request cancellation: read the end's status: %w", err)
	}
	workflowID = end
	if guarded {
		if err := mysqlRefuseIfDeferPhase(ctx, tx, end, s.tenantID, "request cancellation"); err != nil {
			return err
		}
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET cancellation_requested = true, cancellation_reason = ?
		WHERE id = ? AND tenant_id = ?
	`, reason, workflowID, s.tenantID)
	if err != nil {
		return err
	}

	return tx.Commit()
}

// CheckCancellation checks if a workflow has been cancelled.
func (s *MySQLStore) CheckCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	var cancelled bool
	var reason sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT cancellation_requested, cancellation_reason
		FROM workflow_instances WHERE id = ? AND tenant_id = ?
	`, workflowID, s.tenantID).Scan(&cancelled, &reason)
	if err != nil {
		return false, "", err
	}
	return cancelled, reason.String, nil
}

// ---------------------------------------------------------------------------
// StartChildWorkflow / GetChildResult
// ---------------------------------------------------------------------------

// StartChildWorkflow creates a child workflow instance linked to a parent.
// defVersion is the explicit workflow definition version to use, or 0 to use
// default resolution (SELECT MAX(version)).
func (s *MySQLStore) StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error) {
	runID := uuid.New().String()

	var err error
	if defVersion > 0 {
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO workflow_instances (id, def_name, def_version, status, input, parent_workflow_id, parent_close_policy, task_queue, tenant_id, priority)
			VALUES (?, ?, ?, 'ready', ?, ?,
			        COALESCE(NULLIF(?, ''), 'ABANDON'),
			        COALESCE((SELECT t.task_queue FROM (SELECT task_queue FROM workflow_instances WHERE id = ?) AS t), 'default'),
			        ?, ?)
		`, runID, defName, defVersion, inputJSON, parentID, parentClosePolicy, parentID, s.tenantID, priority)
	} else {
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO workflow_instances (id, def_name, def_version, status, input, parent_workflow_id, parent_close_policy, task_queue, tenant_id, priority)
			VALUES (?, ?, (SELECT COALESCE(MAX(version), 0) FROM workflow_defs WHERE name = ? AND disabled_at IS NULL AND tenant_id = ?), 'ready', ?, ?,
			        COALESCE(NULLIF(?, ''), 'ABANDON'),
			        COALESCE((SELECT t.task_queue FROM (SELECT task_queue FROM workflow_instances WHERE id = ?) AS t), 'default'),
			        ?, ?)
		`, runID, defName, defName, s.tenantID, inputJSON, parentID, parentClosePolicy, parentID, s.tenantID, priority)
	}
	if err != nil {
		return "", fmt.Errorf("start child workflow: %w", err)
	}
	return runID, nil
}

// StartChildWorkflowAtomic creates a child workflow and records the parent's
// child_workflow event in a single transaction, guaranteeing exactly-once creation.
func (s *MySQLStore) StartChildWorkflowAtomic(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error) {
	if childID == "" {
		childID = uuid.New().String()
	}

	tx, err := s.beginTx(ctx)
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: begin tx: %w", err)
	}
	defer tx.Rollback()

	// 1. INSERT child workflow instance.
	if defVersion > 0 {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO workflow_instances (id, def_name, def_version, status, input, parent_workflow_id, parent_close_policy, task_queue, tenant_id, priority)
			VALUES (?, ?, ?, 'ready', ?, ?,
			        COALESCE(NULLIF(?, ''), 'ABANDON'),
			        COALESCE((SELECT t.task_queue FROM (SELECT task_queue FROM workflow_instances WHERE id = ?) AS t), 'default'),
			        ?, ?)
		`, childID, defName, defVersion, inputJSON, parentID, parentClosePolicy, parentID, s.tenantID, priority)
	} else {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO workflow_instances (id, def_name, def_version, status, input, parent_workflow_id, parent_close_policy, task_queue, tenant_id, priority)
			VALUES (?, ?, (SELECT COALESCE(MAX(version), 0) FROM workflow_defs WHERE name = ? AND disabled_at IS NULL AND tenant_id = ?), 'ready', ?, ?,
			        COALESCE(NULLIF(?, ''), 'ABANDON'),
			        COALESCE((SELECT t.task_queue FROM (SELECT task_queue FROM workflow_instances WHERE id = ?) AS t), 'default'),
			        ?, ?)
		`, childID, defName, defName, s.tenantID, inputJSON, parentID, parentClosePolicy, parentID, s.tenantID, priority)
	}
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: insert child: %w", err)
	}

	// 2. INSERT IGNORE child_workflow event into parent's event_history.
	event.RunID = childID
	// previousStoredChecksum, not a hand-rolled read: it runs on tx (so it sees
	// this transaction and carries its RLS/tenant context), qualifies by
	// tenant_id, and distinguishes "no predecessor" from a failed read. The
	// copy that used to be here ran on s.db -- the raw pool, no RLS context --
	// and discarded the error, so under a non-superuser role it silently
	// checksummed against an empty predecessor and broke the chain.
	prevCS, err := s.previousStoredChecksum(ctx, tx, parentID, event.Step)
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: previous checksum: %w", err)
	}
	checksum := computeEventChecksum(event, prevCS)

	// The same encoder every other event_history writer calls (cleat#2328;
	// see PostgresStore.StartChildWorkflowAtomic). MySQL does not support
	// encryption at rest: WithEncryption refuses to enable it (cleat#3906),
	// so s.encryptSensitivePayloads is false here and this is a no-op
	// transform. Routing through it anyway means there is exactly one place
	// that builds the payload column and the payload_encoding column, rather
	// than a second hand-rolled copy that would need to be found again if
	// MySQL ever gains encryption.
	// The checksum above is computed BEFORE this call, over the plaintext
	// event, for the same reason encodeEventForStorage's doc gives: it must
	// match what VerifyWorkflowEvents recomputes from the decrypted record.
	stored, err := encodeEventForStorage(event, s.encryption, s.encryptSensitivePayloads, tenantForAAD(s.tenantID))
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: encode event: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT IGNORE INTO event_history (workflow_id, step, event_type, child_name, child_input, run_id, created_at, checksum, tenant_id, payload, payload_encoding)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, parentID, event.Step, string(event.EventType),
		nullStr(event.ChildName), nullStr(stored.ChildInput), nullStr(childID),
		time.UnixMilli(event.TimestampMs), checksum, s.tenantID, stored.Payload, stored.Encoding)
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: insert event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("start child workflow atomic: commit: %w", err)
	}
	return childID, nil
}

// GetChildResult reports what a child workflow left behind -- see the
// ChildWorkflowStore interface. The returned error is a STORE error; a child
// that ran and failed is a successful call with Failed set (cleat#1115).
func (s *MySQLStore) GetChildResult(ctx context.Context, runID string) (ChildOutcome, error) {
	// Resolve the chain first -- see PostgresStore.GetChildResult for why: a
	// child that continued as new leaves its first run 'done' with an empty
	// result, and that is the run the parent holds the id of (cleat#955). And
	// ask for a successor again after the row is read (cleat#4069).
	return readChildOutcomeFollowingTheChain(ctx, runID, s.successorOfRun, s.readChildOutcome)
}

// readChildOutcome reads ONE run's row and says what it settled as. It does not follow the chain.
func (s *MySQLStore) readChildOutcome(ctx context.Context, runID string) (ChildOutcome, error) {
	var result string
	var status string
	var errMsg sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(result, '{}'), status, error_msg FROM workflow_instances WHERE id = ? AND tenant_id = ?
	`, runID, s.tenantID).Scan(&result, &status, &errMsg)
	if errors.Is(err, sql.ErrNoRows) {
		return ChildOutcome{}, nil
	}
	if err != nil {
		return ChildOutcome{}, fmt.Errorf("get child result: %w", err)
	}
	// See PostgresStore.GetChildResult (store_children.go) for why this
	// derives from childOutcomeForSettledStatus rather than its own
	// "failed"/"dead_lettered"/"done" literals -- cleat#1213 and cleat#1974
	// are both a hand-written terminal-status list here falling behind the
	// one settledStatusList spells.
	if status == statusDone {
		result = compactJSONString(result)
	}
	outcome, _ := childOutcomeForSettledStatus(status, result, errMsg)
	return outcome, nil
}

// ---------------------------------------------------------------------------
// GetQueryState
// ---------------------------------------------------------------------------

// GetQueryState returns the query state for a workflow instance key.
func (s *MySQLStore) GetQueryState(ctx context.Context, workflowID, key string) (string, error) {
	var value sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT JSON_UNQUOTE(JSON_EXTRACT(query_state, ?)) FROM workflow_instances WHERE id = ? AND tenant_id = ?
	`, "$."+key, workflowID, s.tenantID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get query state: %w", err)
	}
	return value.String, nil
}

// ListQueryState returns every key a run published. See the PostgreSQL
// implementation for why this reads the whole column rather than using MySQL's
// JSON functions.
func (s *MySQLStore) ListQueryState(ctx context.Context, workflowID string) (map[string]string, error) {
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT query_state FROM workflow_instances WHERE id = ? AND tenant_id = ?`,
		workflowID, s.tenantID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list query state: %w", err)
	}
	return decodeQueryState(raw)
}

// ---------------------------------------------------------------------------
// DeliverSignal / PollSignal / PollCancellation / PollAndClaimSignal
// ---------------------------------------------------------------------------

// DeliverSignal stores a signal for a workflow, as its own row.
//
// It used ON DUPLICATE KEY UPDATE until IMPROVEMENT-PLAN 3.215, which made a
// second signal of the same name silently replace the first. The clause is
// gone because the duplicate key is gone.
func (s *MySQLStore) DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error {
	_, err := s.DeliverSignalReceipt(ctx, workflowID, signalName, payload, "")
	return err
}

// DeliverSignalIdempotent implements SignalIdempotencyStore. See the
// PostgreSQL implementation for why the key insert comes first.
//
// INSERT IGNORE rather than ON CONFLICT, and RowsAffected rather than
// RETURNING: MySQL has neither of the latter. A zero-row insert is the
// duplicate, which is the same decision by a different spelling.
func (s *MySQLStore) DeliverSignalIdempotent(ctx context.Context, workflowID, signalName, payload, idempotencyKey string) (bool, error) {
	r, err := s.DeliverSignalReceipt(ctx, workflowID, signalName, payload, idempotencyKey)
	return r.Replay, err
}

// mysqlNullableCaller is how every MySQL write records a caller: "" is SQL NULL, never an empty string, which is engine.Caller.Document's contract and what makes the plain path's row identical
// to the WithCaller path's when no caller was resolved.
func mysqlNullableCaller(caller string) sql.NullString {
	return sql.NullString{String: caller, Valid: caller != ""}
}

// DeliverSignalReceipt implements SignalReceiptStore: a delivery, keyed when idempotencyKey is not empty, that says where the signal went (cleat#4340). The signal goes to the END of the
// addressed run's chain; see signal_forward.go and PostgresStore.DeliverSignalReceipt.
func (s *MySQLStore) DeliverSignalReceipt(ctx context.Context, workflowID, signalName, payload, idempotencyKey string) (SignalReceipt, error) {
	r, err := s.deliverSignalReceipt(ctx, workflowID, signalName, payload, idempotencyKey, "")
	// Only the WithCaller path fills SignalID (SignalReceipt's doc comment), so the plain path zeroes it even though the row has an id.
	r.SignalID = 0
	return r, err
}

// DeliverSignalReceiptWithCaller implements CallerRecordingStore (cleat#4514): DeliverSignalReceipt plus the caller, an opaque JSON document's text, and a SignalID the handler joins the audit
// row on. The caller is written on the row actually inserted, so a forwarded signal carries it to the successor. "" records no caller (a NULL column).
func (s *MySQLStore) DeliverSignalReceiptWithCaller(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error) {
	return s.deliverSignalReceipt(ctx, workflowID, signalName, payload, idempotencyKey, caller)
}

// deliverSignalReceipt is the body of both entry points above, so the plain and WithCaller paths cannot drift.
func (s *MySQLStore) deliverSignalReceipt(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error) {
	// An UNLOCKED read of the chain's end, before the transaction so its second connection is not held while this call holds one; lockChainEnd checks it again under the lock.
	hint, err := latestRunInChain(ctx, workflowID, s.successorOfRun)
	if err != nil {
		return SignalReceipt{}, fmt.Errorf("deliver signal: resolve the chain: %w", err)
	}

	tx, err := s.beginTx(ctx)
	if err != nil {
		return SignalReceipt{}, fmt.Errorf("deliver signal: begin: %w", err)
	}
	defer tx.Rollback()

	if idempotencyKey != "" {

		// expires_at from the CONFIGURED TTL, not the column default.
		//
		// idempotency_keys.expires_at defaults to now() + 7 days, and the
		// store's idempotencyKeyTTL defaults to 720 hours. The start path sets
		// it explicitly; this one did not when it was added in cleat#1266, so a
		// SIGNAL token silently stopped working after 7 days while the
		// configured and documented lifetime was 30 -- a retry on day 8 would
		// be delivered a second time, which is the whole thing the token exists
		// to prevent.
		//
		// Same shape as cleat#1261, where cleanup deleted at created_at + 7
		// days against the same 720h default and swept LIVE keys 23 days early:
		// idempotency that stops working long before it says it does, silently,
		// because nothing compares the two numbers.
		res, err := tx.ExecContext(ctx, `
		INSERT IGNORE INTO idempotency_keys (key_hash, workflow_id, expires_at, tenant_id)
		VALUES (?, ?, DATE_ADD(NOW(6), INTERVAL ? SECOND), ?)
	`, signalIdempotencyHash(idempotencyKey), workflowID,
			int(s.idempotencyKeyTTL.Seconds()), s.tenantID)
		if err != nil {
			return SignalReceipt{}, fmt.Errorf("deliver signal: claim idempotency key: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return SignalReceipt{}, fmt.Errorf("deliver signal: rows affected: %w", err)
		}
		if n == 0 {
			return SignalReceipt{Replay: true}, tx.Commit()
		}
	}

	to, signalID, err := s.deliverForwardedTx(ctx, tx, workflowID, hint, signalName, payload, caller)
	if err != nil {
		// The idempotency key claimed above rolls back with this transaction, so a refused delivery does not spend the token.
		return SignalReceipt{}, err
	}
	// The key is recorded against the run that HOLDS the signal (cleat#4340). It was claimed above against the addressed run, which for a forwarded signal is a completed run the retention sweep
	// deletes, and a sweep deletes the keys of the runs it removes: the key would go while the signal still sits on a live run, and a retry under it would deliver the signal a second time.
	if idempotencyKey != "" && to != workflowID {
		if _, err := tx.ExecContext(ctx, `UPDATE idempotency_keys SET workflow_id = ? WHERE key_hash = ? AND tenant_id = ?`, to, signalIdempotencyHash(idempotencyKey), s.tenantID); err != nil {
			return SignalReceipt{}, fmt.Errorf("deliver signal: record the key against the run that holds the signal: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return SignalReceipt{}, err
	}
	r := receiptFor(workflowID, to)
	r.SignalID = signalID
	return r, nil
}

// deliverForwardedTx stores a signal on the END of the chain the addressed run belongs to, under the lock that orders it against that run's continue-as-new (cleat#4340). The run's row is
// read FOR UPDATE, and the successor read is a locking read too: under REPEATABLE READ a plain read would use the snapshot the transaction's first plain read took, which may predate a continue
// that committed while this call waited for the lock.
func (s *MySQLStore) deliverForwardedTx(ctx context.Context, tx *sql.Tx, workflowID, hint, signalName, payload, caller string) (string, int64, error) {
	end, err := lockChainEnd(workflowID, hint,
		func(run string) (string, bool, error) {
			var status string
			switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_instances WHERE id = ? AND tenant_id = ? FOR UPDATE`, run, s.tenantID).Scan(&status); {
			case errors.Is(err, sql.ErrNoRows):
				return "", false, nil
			case err != nil:
				return "", false, fmt.Errorf("deliver signal: lock the run: %w", err)
			}
			return status, true, nil
		},
		func(run string) (string, error) {
			return successorScan(tx.QueryRowContext(ctx, `SELECT id FROM workflow_instances WHERE continued_from = ? AND tenant_id = ? FOR SHARE`, run, s.tenantID))
		})
	if err != nil {
		return "", 0, err
	}
	// The caller is written on the row actually inserted -- the chain's END -- so a forwarded signal carries it to the successor (cleat#4514).
	id, err := s.deliverSignalTx(ctx, tx, end, signalName, payload, caller)
	if err != nil {
		return "", 0, refusalFor(err, workflowID, end)
	}
	return end, id, nil
}

// deliverSignalTx is the body of a delivery, inside a caller's transaction.
// Extracted so the two entry points above cannot drift.
//
// It returns the workflow_signals surrogate key of the row it inserted, which is what deliverSignalReceipt reports as SignalID (design row 7's audit join).
func (s *MySQLStore) deliverSignalTx(ctx context.Context, tx *sql.Tx, workflowID, signalName, payload, caller string) (int64, error) {
	// Gated on EXISTS rather than a plain VALUES INSERT -- cleat#2218.
	// workflow_signals carries FOREIGN KEY (workflow_id) REFERENCES
	// workflow_instances(id), so a nonexistent workflowID throws instead of
	// writing an orphan row, while a workflowID that exists under a DIFFERENT
	// tenant satisfies the FK and writes one silently -- an existence oracle
	// by error-versus-nil. MySQL has no RLS, so the WHERE clause is the only
	// tenant check there is; adding it here (rather than only on the UPDATE
	// below) makes "foreign tenant" and "does not exist" the same outcome.
	//
	// RowsAffected()==0 now returns ErrWorkflowNotFound rather than nil --
	// cleat#2227. See the identical comment on PostgresStore's deliverSignalTx
	// (engine/store_signals.go) for why: it is loud again without reopening
	// the oracle, because "foreign tenant" and "does not exist" still cannot
	// be told apart here.
	//
	// The EXISTS predicate above is a plain, non-locking read: it takes no
	// lock on the workflow_instances row it checks. A hard delete of the
	// target, in the caller's own tenant, racing this signal can commit in
	// the gap between that read and this INSERT's own FK enforcement -- the
	// predicate was true when read, the row is gone by the time the FK is
	// checked, and the INSERT fails with a foreign-key violation instead of
	// RowsAffected()==0. isSignalsWorkflowFKViolation catches that shape and
	// reports it the same way -- see its own doc comment for why the race
	// exists and who depends on the two being indistinguishable.
	// caller is LAST in both the column and the value list, so the `?` order matches the text order: MySQL binds `?` by APPEARANCE, not by number (CLAUDE.md).
	res, err := tx.ExecContext(ctx, `
		INSERT INTO workflow_signals (workflow_id, signal_name, payload, tenant_id, caller)
		SELECT ?, ?, ?, ?, ?
		WHERE EXISTS (SELECT 1 FROM workflow_instances WHERE id = ? AND tenant_id = ? AND status NOT IN ('done', 'cancelled'))
	`, workflowID, signalName, encodeJSONPayload(payload), s.tenantID, mysqlNullableCaller(caller), workflowID, s.tenantID)
	if err != nil {
		if isSignalsWorkflowFKViolation(err) {
			return 0, ErrWorkflowNotFound
		}
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, fmt.Errorf("deliver signal: rows affected: %w", err)
	} else if n == 0 {
		// Nothing was written: no run of this tenant by this id, or a SETTLED one (cleat#4340). See signalRefusal.
		var status string
		switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_instances WHERE id = ? AND tenant_id = ?`, workflowID, s.tenantID).Scan(&status); {
		case errors.Is(err, sql.ErrNoRows):
			return 0, ErrWorkflowNotFound
		case err != nil:
			return 0, fmt.Errorf("deliver signal: classify refusal: %w", err)
		}
		return 0, signalRefusal(workflowID, status, true)
	}
	// The row's surrogate key, which the audit join and PollSignal both identify the delivery by. LAST_INSERT_ID() is per-connection and this is the row this statement inserted; it is READ
	// from the driver's OK-packet semantics and measured by the round trip's "signal id:" tag.
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("deliver signal: last insert id: %w", err)
	}
	// This UPDATE only runs once the INSERT above has proven the EXISTS
	// predicate true, under this same tenant, in this same transaction, so
	// the explicit "AND tenant_id = ?" here is a second, redundant guard --
	// the row cannot have gone missing between the two statements.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET signal_seq = signal_seq + 1,
		    next_wake_at = CASE WHEN status = 'ready' THEN NOW(6) ELSE next_wake_at END
		WHERE id = ? AND tenant_id = ?
	`, workflowID, s.tenantID); err != nil {
		return 0, err
	}
	return id, nil
}

// PollSignal returns the oldest unconsumed delivery with this name without
// consuming it. This is non-destructive — the delivery remains available until
// ConsumeSignal removes it by id.
func (s *MySQLStore) PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error) {
	var id int64
	var payload string
	var deliveredAt time.Time
	var caller string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, payload, delivered_at, COALESCE(caller, '') FROM workflow_signals
		WHERE workflow_id = ? AND signal_name = ? AND tenant_id = ?
		ORDER BY id
		LIMIT 1
	`, workflowID, signalName, s.tenantID).Scan(&id, &payload, &deliveredAt, &caller)
	if errors.Is(err, sql.ErrNoRows) {
		return SignalDelivery{}, false, nil
	}
	if err != nil {
		return SignalDelivery{}, false, fmt.Errorf("poll signal: %w", err)
	}
	return SignalDelivery{
		ID:            id,
		Payload:       decodeJSONPayload(payload),
		DeliveredAtMs: deliveredAt.UnixMilli(),
		Caller:        caller,
	}, true, nil
}

// PollCancellation checks whether the workflow has been cancelled.
func (s *MySQLStore) PollCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	return s.CheckCancellation(ctx, workflowID)
}

// GetAllowedSignalCallers returns the allowed_signals list for a workflow.
// Returns nil, with no error, when the workflow exists but allowed_signals
// is NULL or empty (deny-all semantics). Returns ErrWorkflowNotFound when no
// workflow with this id is visible to the calling store's tenant -- see that
// error's doc comment (engine/store_signals.go).
func (s *MySQLStore) GetAllowedSignalCallers(ctx context.Context, workflowID string) ([]string, error) {
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT allowed_signals FROM workflow_instances WHERE id = ? AND tenant_id = ?`,
		workflowID, s.tenantID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrWorkflowNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get allowed signal callers: %w", err)
	}
	if !raw.Valid || raw.String == "" || raw.String == "null" {
		return nil, nil
	}
	var callers []string
	if err := json.Unmarshal([]byte(raw.String), &callers); err != nil {
		return nil, fmt.Errorf("get allowed signal callers: parse: %w", err)
	}
	return callers, nil
}

// SetAllowedSignalCallers replaces the allowed_signals list for a workflow.
// See PostgresStore.SetAllowedSignalCallers. IMPROVEMENT-PLAN 3.15.
//
// Scoped by tenant: MySQL has no row-level security, so this predicate is the
// whole of the isolation -- without it one tenant could grant callers on
// another tenant's workflow by id.
func (s *MySQLStore) SetAllowedSignalCallers(ctx context.Context, workflowID string, callers []string) error {
	encoded, err := encodeAllowedSignals(callers)
	if err != nil {
		return fmt.Errorf("set allowed signal callers: %w", err)
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE workflow_instances SET allowed_signals = ? WHERE id = ? AND tenant_id = ?`,
		encoded, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("set allowed signal callers: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set allowed signal callers: rows affected: %w", err)
	}
	if n == 0 {
		// MySQL reports 0 for "matched but unchanged" as well as "no such row",
		// so confirm the row is genuinely absent before reporting not-found --
		// otherwise setting a list to the value it already holds looks like a
		// missing workflow.
		var exists int
		err := s.db.QueryRowContext(ctx,
			`SELECT 1 FROM workflow_instances WHERE id = ? AND tenant_id = ?`,
			workflowID, s.tenantID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrWorkflowNotFound
		}
		if err != nil {
			return fmt.Errorf("set allowed signal callers: confirm: %w", err)
		}
	}
	return nil
}

// PollAndClaimSignal atomically checks for and claims a pending signal.
// ConsumeSignal removes one delivery by id.
//
// No SELECT ... FOR UPDATE, and no transaction: the previous method here read
// and deleted in one step, which needed a lock to be atomic. Deleting a known
// id is already atomic, and deleting one that is already gone is the
// documented no-op, so there is nothing left for the lock to protect.
func (s *MySQLStore) ConsumeSignal(ctx context.Context, workflowID string, id int64) error {
	// The consumed counter, bumped in the same statement batch as the delete.
	//
	// finalize wakes a segment that CONSUMED something and still has rows
	// waiting, because a segment that consumed once can consume again --
	// progress is what separates a burst worth draining from an unrelated
	// pending signal that would spin (cleat#953). Bumped here rather than
	// through a new store method, because ConsumeSignal already writes.
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM workflow_signals
		WHERE id = ? AND workflow_id = ? AND tenant_id = ?
	`, id, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("consume signal: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances SET signal_consumed_seq = signal_consumed_seq + 1
		WHERE id = ? AND tenant_id = ?
	`, workflowID, s.tenantID); err != nil {
		return fmt.Errorf("consume signal: bump consumed counter: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// UpdateStickyWorker / ClearStickyWorker
// ---------------------------------------------------------------------------

// UpdateStickyWorker sets the sticky worker for a workflow.
func (s *MySQLStore) UpdateStickyWorker(ctx context.Context, workflowID, workerID string) error {
	// The `AND tenant_id` is load-bearing HERE and absent on the other two
	// dialects on purpose: MySQL has no row-level security, so this statement
	// is the tenant boundary. Postgres enforces it with a FOR ALL RLS policy
	// and SQL Server with session-context policies -- see the note on
	// PostgresStore.UpdateStickyWorker before concluding the others have a gap.
	_, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances SET sticky_worker_id = ? WHERE id = ? AND tenant_id = ?
	`, workerID, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("update sticky worker: %w", err)
	}
	return nil
}

// ClearStickyWorker removes the sticky worker assignment.
func (s *MySQLStore) ClearStickyWorker(ctx context.Context, workflowID string) error {
	_, err := s.db.ExecContext(ctx, `
		-- The AND tenant_id is the tenant boundary on MySQL, which has no RLS.
		-- Postgres and SQL Server omit it on purpose; see the note on
		-- PostgresStore.UpdateStickyWorker.
		UPDATE workflow_instances SET sticky_worker_id = NULL WHERE id = ? AND tenant_id = ?
	`, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("clear sticky worker: %w", err)
	}
	return nil
}

// ---- ReleaseWorkflowConcurrencyKeys ----

// ReleaseWorkflowConcurrencyKeys releases all concurrency keys held by a workflow.
// Runs as a best-effort operation.
func (s *MySQLStore) ReleaseWorkflowConcurrencyKeys(ctx context.Context, workflowID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE workflow_id = ? AND tenant_id = ?`, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: %w", err)
	}
	// A registered queue's slot lives in queue_holders; release it with the bare
	// keys so a finished run frees its queue slot the same way it frees a mutex.
	_, err = s.db.ExecContext(ctx, `DELETE FROM queue_holders WHERE workflow_id = ? AND tenant_id = ?`, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: queue holders: %w", err)
	}
	return nil
}

// ResolveTenantFromAPIKey looks up a tenant UUID by API key hash.
//
// Mirrors auth.TenantStore.ResolveTenantFromAPIKey's expiry clause
// (auth/tenant_store.go) -- cleat#2352 enforced expiry there but never
// touched this store, so an expired key authenticated against any host that
// wires an engine store directly instead of auth.TenantStore. cleat#2370.
func (s *MySQLStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	tenantID, _, err := s.ResolveAPIKey(ctx, keyHash)
	return tenantID, err
}

// ResolveAPIKey is ResolveTenantFromAPIKey plus the key's own id (cleat#3623), the one statement both
// answer through. It satisfies auth.KeyResolver, and answers through ResolveAPIKeyGrant, dropping the grant.
func (s *MySQLStore) ResolveAPIKey(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, err error) {
	tenantID, keyID, _, _, _, _, err = s.ResolveAPIKeyGrant(ctx, keyHash)
	return tenantID, keyID, err
}

// ResolveAPIKeyGrant is ResolveAPIKey plus the key's act_on_behalf grant (cleat#4514 S3), read in the same
// statement. It satisfies auth.GrantResolver; the grant comes back as plain values because auth and engine
// import neither each other. actOnBehalf is false for a key with no grant (a NULL or false flag).
func (s *MySQLStore) ResolveAPIKeyGrant(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, actOnBehalf bool, issuer, audience string, maxAgeSeconds int64, err error) {
	var (
		flag    sql.NullBool
		gIssuer sql.NullString
		gAud    sql.NullString
		gMaxAge sql.NullInt64
	)
	err = s.db.QueryRowContext(ctx,
		`SELECT tenant_id, key_id, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM tenant_api_keys
		 WHERE key_hash = ? AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > NOW(6))`, keyHash).Scan(&tenantID, &keyID, &flag, &gIssuer, &gAud, &gMaxAge)
	if err != nil {
		return uuid.Nil, uuid.Nil, false, "", "", 0, err
	}
	return tenantID, keyID, flag.Valid && flag.Bool, gIssuer.String, gAud.String, gMaxAge.Int64, nil
}

// ---------------------------------------------------------------------------
// MySQLStoreFactory
// ---------------------------------------------------------------------------

// MySQLStoreFactory implements StoreFactory for MySQL/MariaDB with
// per-tenant database isolation. Each tenant gets its own MySQL database
// (cleat_<tenant_id>), and the connection pool is scoped to that database.
type MySQLStoreFactory struct {
	mu sync.RWMutex

	// masterDB is connected without a default database — used for
	// CREATE DATABASE and other administrative operations.
	masterDB *sql.DB

	// baseDSN is a DSN template used to open per-tenant connections.
	// It should include the base connection parameters (user, password,
	// host, port, params) but NOT the database name. The database name
	// is appended per tenant.
	// Example: "user:pass@tcp(localhost:3306)/?parseTime=true&multiStatements=true"
	baseDSN string

	// tenantDBs maps tenantID -> per-tenant connection pool.
	//
	// Leased rather than bare, so EvictIdle can reclaim a pool no store is
	// holding. See leasedPool for why a timestamp alone is not enough.
	tenantDBs map[string]*leasedPool

	idempotencyKeyTTL  time.Duration
	tenantPoolMaxConns int

	// clock is time.Now unless a test replaces it, so eviction can be tested
	// without sleeping. Same reasoning as plugin.TenantPools.clock: a test
	// that waits for real time to pass is measuring the scheduler as much as
	// the code, and the usual repair -- widening the window -- makes it slower
	// and no more truthful.
	clock func() time.Time

	logger *slog.Logger
}

// NewMySQLStoreFactory creates a MySQLStoreFactory.
// masterDB is a *sql.DB connected without a default database (used for
// administrative operations like CREATE DATABASE). baseDSN is a DSN template
// with connection parameters but without a database name — the per-tenant
// database name is appended for each tenant's connection.
func NewMySQLStoreFactory(masterDB *sql.DB, baseDSN string, idempotencyKeyTTL ...time.Duration) *MySQLStoreFactory {
	ttl := 720 * time.Hour
	if len(idempotencyKeyTTL) > 0 {
		ttl = idempotencyKeyTTL[0]
	}
	return &MySQLStoreFactory{
		masterDB:           masterDB,
		baseDSN:            baseDSN,
		tenantDBs:          make(map[string]*leasedPool),
		idempotencyKeyTTL:  ttl,
		tenantPoolMaxConns: 25,
	}
}

// now reports the current time through the injectable clock.
func (f *MySQLStoreFactory) now() time.Time {
	if f.clock == nil {
		return time.Now()
	}
	return f.clock()
}

// WithLogger sets the structured logger on the factory. Stores created by
// OpenStore will inherit it.
func (f *MySQLStoreFactory) WithLogger(l *slog.Logger) *MySQLStoreFactory {
	f.logger = l
	return f
}

// log returns the configured logger, or slog.Default() when none was set.
//
// Mirrors wasmtimeBackend.log(). The nil case is slog.Default() rather than a
// discard because the caller that most needs these records -- cmd/cleat-worker
// at startup -- is also the one most likely to reach here before a logger has
// been attached.
func (f *MySQLStoreFactory) log() *slog.Logger {
	if f.logger != nil {
		return f.logger
	}
	return slog.Default()
}

// WithTenantPoolMaxConns sets the max open connections per tenant pool.
func (f *MySQLStoreFactory) WithTenantPoolMaxConns(n int) *MySQLStoreFactory {
	if n > 0 {
		f.tenantPoolMaxConns = n
	}
	return f
}

// buildTenantDSN inserts the database name into the base DSN.
// The baseDSN has connection parameters without a database name, e.g.
// "user:pass@tcp(host:port)/?parseTime=true". The database name is
// inserted after the last '/' and before any '?' query parameters.
func (f *MySQLStoreFactory) buildTenantDSN(dbName string) string {
	base := f.baseDSN
	slash := strings.LastIndex(base, "/")
	if slash < 0 {
		return base + dbName
	}
	return base[:slash+1] + dbName + base[slash+1:]
}

// MySQLTenantDatabaseName is the database a tenant's per-tenant tables live in
// on MySQL, which has no schemas and no row-level security and so isolates
// those tables with one database per tenant instead.
//
// Exported, and the ONLY definition of the rule, because the name is now needed
// outside this package: cleatctl has to reach a tenant's database to read or
// write a per-tenant table (cleat#1956), and a reader that only wants to LOOK
// must be able to name the database without calling CreateTenantDatabase, which
// creates it. A diagnostic that creates what it is checking for cannot report
// its absence. The rule was written out twice inside this file before that, and
// a third copy in another package is how the three come to disagree.
//
// It does NOT validate tenantID -- callers that go on to interpolate the result
// into an identifier must pass the canonical form (canonicalTenantID, or
// uuid.UUID.String() of a parsed id), as CreateTenantDatabase does. uuid.Parse
// succeeding is not enough: it admits braces, a urn: prefix and any two
// characters wrapped round an id (cleat#4823). Returning a name for an
// unvalidated string is safe; putting one in a statement is not.
func MySQLTenantDatabaseName(tenantID string) string {
	// Hyphens are not legal unquoted in an identifier, and backtick-quoting a
	// name with them is a trap rather than a fix.
	return "cleat_" + strings.ReplaceAll(tenantID, "-", "_")
}

// errNonCanonicalTenantID is what a tenant sink returns for an id that parses as a
// UUID but is not spelled the way uuid.UUID.String() spells it.
var errNonCanonicalTenantID = errors.New("tenant ID is not in canonical form")

// canonicalTenantID admits tenantID only when it is exactly uuid.UUID.String() of
// itself: 36 bytes, lower-case hex, hyphens at 8-13-18-23. uuid.Parse alone is
// not that check -- it accepts {...}, urn:uuid:..., 32 bare hex digits and upper
// case, and for a 38-byte input it discards byte 0 and never reads byte 37, so
// any two characters may wrap a valid id (measured 2026-12-07, google/uuid
// v1.6.0, cleat#4823). A non-canonical value is refused, not rewritten:
// rewriting would put two spellings on one MySQL database. A caller holding a
// raw string canonicalises at its own boundary (tid.String(), as cleat#3012 did);
// to repair a refusal, pass the canonical form named in the error.
func canonicalTenantID(tenantID string) (uuid.UUID, error) {
	u, err := uuid.Parse(tenantID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("invalid tenant ID %q: %w", tenantID, err)
	}
	if c := u.String(); c != tenantID {
		return uuid.Nil, fmt.Errorf("tenant ID %q must be given as %q: %w", tenantID, c, errNonCanonicalTenantID)
	}
	return u, nil
}

// CreateTenantDatabase creates a new database for the given tenant and
// returns a connection pool scoped to that database. It is idempotent —
// if the database already exists, it just opens a new pool to it.
func (f *MySQLStoreFactory) CreateTenantDatabase(ctx context.Context, tenantID string) (*sql.DB, error) {
	// tenantID must equal its own canonical form, so the identifier is "cleat_"
	// plus 32 lower-case hex digits and 4 underscores and no quoting character
	// can reach the backticks. Parsing alone would not establish that. CodeQL
	// does not model the equality as a sanitizer, so the statement is built from
	// u.String() -- a value it does not treat as tainted -- rather than from the
	// input (cleat#4823).
	u, err := canonicalTenantID(tenantID)
	if err != nil {
		return nil, err
	}
	tenantID = u.String()
	dbName := MySQLTenantDatabaseName(tenantID)

	f.mu.Lock()
	defer f.mu.Unlock()

	// Check if we already have a pool for this tenant.
	if existing, ok := f.tenantDBs[tenantID]; ok {
		return existing.db, nil
	}

	// Creating the database and opening its pool is the longest unlogged
	// stretch of a MySQL worker's startup, and MySQL is the only dialect that
	// reaches it -- cmd/cleat-worker runs the whole migration set a second
	// time against the tenant database (main.go, `if *driver == "mysql"`).
	//
	// Measured 2026-09-09 over four cold starts: each migration pass was a
	// steady 2s, while THIS region ranged 1s to 9s with nothing written in
	// between. Anything watching log output to decide whether a starting
	// worker is alive -- cleat-ports' scripts/worker.sh does exactly that --
	// sees a healthy worker as a hung one. cleat#1084.
	f.log().InfoContext(ctx, "creating tenant database", "tenant_id", tenantID, "database", dbName)
	started := time.Now()

	// Create the database via the master connection.
	_, err = f.masterDB.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS `"+dbName+"`")
	if err != nil {
		return nil, fmt.Errorf("create tenant database %s: %w", dbName, err)
	}

	// Open a new connection pool scoped to this tenant's database.
	tenantDSN := f.buildTenantDSN(dbName)
	tenantDB, err := sql.Open("mysql", tenantDSN)
	if err != nil {
		return nil, fmt.Errorf("open tenant pool %s: %w", dbName, err)
	}

	// Configure the pool.
	tenantDB.SetMaxOpenConns(f.tenantPoolMaxConns)
	tenantDB.SetMaxIdleConns(max(2, f.tenantPoolMaxConns/5))
	tenantDB.SetConnMaxLifetime(5 * time.Minute)

	// Verify connectivity.
	if err := tenantDB.PingContext(ctx); err != nil {
		tenantDB.Close()
		return nil, fmt.Errorf("ping tenant db %s: %w", dbName, err)
	}

	f.tenantDBs[tenantID] = newLeasedPool(tenantDB, f.now())
	// Duration rather than a bare "done": how long this took is the fact that
	// had to be reconstructed by hand from migration timestamps when it was
	// slow, and it is free to report here.
	f.log().InfoContext(ctx, "tenant database ready", "tenant_id", tenantID, "database", dbName,
		"duration_ms", time.Since(started).Milliseconds())
	return tenantDB, nil
}

// DropTenantDatabase removes a tenant database and closes its connection pool.
//
// tenantID must be the canonical form, refused by name otherwise: this builds a
// DROP DATABASE statement from it, and it had no guard at all before cleat#4823.
func (f *MySQLStoreFactory) DropTenantDatabase(tenantID string) error {
	u, err := canonicalTenantID(tenantID)
	if err != nil {
		return err
	}
	tenantID = u.String()
	dbName := MySQLTenantDatabaseName(tenantID)

	f.mu.Lock()
	defer f.mu.Unlock()

	// Closed regardless of any outstanding lease, unlike EvictIdle. Dropping
	// the database underneath a store is the point of this command; leaving
	// the pool open so a doomed query can reach a dropped schema would be the
	// worse answer, and an operator asking for a drop is not asking to wait.
	if p, ok := f.tenantDBs[tenantID]; ok {
		p.db.Close()
		delete(f.tenantDBs, tenantID)
	}

	_, err = f.masterDB.Exec("DROP DATABASE IF EXISTS `" + dbName + "`")
	return err
}

// getOrCreateTenantPool returns the leased pool for a tenant, creating the
// tenant database if needed.
func (f *MySQLStoreFactory) getOrCreateTenantPool(ctx context.Context, tenantID string) (*leasedPool, error) {
	f.mu.RLock()
	p, ok := f.tenantDBs[tenantID]
	f.mu.RUnlock()
	if ok {
		return p, nil
	}
	if _, err := f.CreateTenantDatabase(ctx, tenantID); err != nil {
		return nil, err
	}
	f.mu.RLock()
	p, ok = f.tenantDBs[tenantID]
	f.mu.RUnlock()
	if !ok {
		// CreateTenantDatabase succeeded, so the entry it installed was
		// removed between its unlock and this read -- only DropTenantDatabase
		// or Close does that. Reporting it beats returning a nil pool to a
		// caller that will dereference it.
		return nil, fmt.Errorf("tenant pool for %s was removed while it was being opened", tenantID)
	}
	return p, nil
}

// TenantDB returns a *sql.DB connection pool for the given tenant, creating
// a new per-tenant database and connection pool if one does not already exist.
//
// The returned pool carries NO LEASE, so a caller that holds it across an
// eviction window can have it closed underneath. Every in-tree caller uses it
// briefly and immediately (migrations at startup, cleatctl); anything holding
// one for the length of a workflow should go through OpenStore, whose closer
// is the lease.
func (f *MySQLStoreFactory) TenantDB(ctx context.Context, tenantID string) (*sql.DB, error) {
	p, err := f.getOrCreateTenantPool(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	// Stamped, so a caller using this path keeps the pool out of the sweep's
	// way for the idle window even without a lease.
	p.lastUsed.Store(f.now().UnixNano())
	return p.db, nil
}

// OpenStore creates a MySQLStore scoped to the given tenant and task queues.
// The store's connection pool is scoped to the tenant's database.
//
// NOTE: Encryption at rest (--encrypt-sensitive-payloads) is not yet supported
// on MySQL backends. See PostgresStore.WithEncryption for the reference implementation.
func (f *MySQLStoreFactory) OpenStore(ctx context.Context, tenantID string, taskQueues ...string) (WorkflowStore, io.Closer, error) {
	p, err := f.getOrCreateTenantPool(ctx, tenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("open store for tenant %s: %w", tenantID, err)
	}
	// THE RETURNED CLOSER IS A LEASE, not a pool shutdown: it says this caller
	// is finished with the store. Callers that hold a store for an unbounded
	// time -- a workflow execution, the worker's process-wide store -- must
	// hold the lease for exactly as long, or EvictIdle will close the pool
	// underneath them.
	lease := p.acquire(f.now)

	store := NewMySQLStore(p.db, taskQueues...)
	store.tenantID = tenantID
	store = store.WithLogger(f.logger)
	// Set last: WithLogger returns a copy, so anything set before it survives
	// only by accident of struct copying.
	store.perTenantDatabase = true
	return store, lease, nil
}

// OpenIsolatedStore is OpenStore's shape, on a pool of its own rather than
// the tenant's shared leased pool -- for a caller (cleat#2009's heartbeat
// pool) that wants MySQL's per-tenant topology (the tenant DSN, its own
// database) without competing with execution traffic for f.tenantDBs'
// connections or being subject to EvictIdle closing that pool underneath it.
//
// A bare sql.Open(driver, baseDSN) is NOT equivalent to this: MySQL has no
// RLS, so which physical database a connection is pointed at IS the tenant
// scoping. Opening against the base database silently reaches a database
// with none of the tenant's rows -- see the doc comment on OpenStore and
// cleat#2009's own history, where exactly that mistake shipped once already.
//
// The returned closer owns this pool outright and closes it -- unlike
// OpenStore's lease, there is nothing shared here for EvictIdle to reclaim.
func (f *MySQLStoreFactory) OpenIsolatedStore(ctx context.Context, tenantID string, maxConns int, taskQueues ...string) (WorkflowStore, io.Closer, error) {
	u, err := canonicalTenantID(tenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: %w", tenantID, err)
	}
	tenantID = u.String()
	dbName := MySQLTenantDatabaseName(tenantID)

	// Idempotent, and needed here independent of whether OpenStore has
	// already been called for this tenant: nothing else guarantees ordering
	// between the two, and CREATE DATABASE IF NOT EXISTS costs one round trip
	// against a database that already exists.
	if _, err := f.masterDB.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS `"+dbName+"`"); err != nil {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: create tenant database: %w", tenantID, err)
	}

	tenantDSN := f.buildTenantDSN(dbName)
	isolatedDB, err := sql.Open("mysql", tenantDSN)
	if err != nil {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: %w", tenantID, err)
	}
	isolatedDB.SetMaxOpenConns(maxConns)
	isolatedDB.SetMaxIdleConns(maxConns)
	isolatedDB.SetConnMaxLifetime(5 * time.Minute)
	if err := isolatedDB.PingContext(ctx); err != nil {
		isolatedDB.Close()
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: ping: %w", tenantID, err)
	}

	store := NewMySQLStore(isolatedDB, taskQueues...)
	store.tenantID = tenantID
	store = store.WithLogger(f.logger)
	store.perTenantDatabase = true
	return store, isolatedDB, nil
}

// Close closes all tenant connection pools.
func (f *MySQLStoreFactory) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	for tenantID, p := range f.tenantDBs {
		p.db.Close()
		delete(f.tenantDBs, tenantID)
	}
	return nil
}

// EvictIdle closes every tenant pool that no store holds and that nothing has
// opened or released within maxIdle, and reports how many were closed.
// See engine.TenantPoolReaper.
func (f *MySQLStoreFactory) EvictIdle(maxIdle time.Duration) int {
	return evictIdleLeasedPools(&f.mu, f.tenantDBs, maxIdle, f.now)
}

// TenantPoolCount reports how many tenant pools are open right now.
func (f *MySQLStoreFactory) TenantPoolCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.tenantDBs)
}

// DriverName returns "mysql".
func (f *MySQLStoreFactory) DriverName() string { return "mysql" }

// Dialect returns DialectMySQL.
func (f *MySQLStoreFactory) Dialect() Dialect { return DialectMySQL }

// GetChildCompletedAtMs returns the child's completion instant in Unix
// milliseconds. See ChildWorkflowStore and engine/children.go's
// pollChildIsDeterministic. This is the DATABASE clock.
func (s *MySQLStore) GetChildCompletedAtMs(ctx context.Context, runID string) (int64, bool, error) {
	var completedAt sql.NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT completed_at FROM workflow_instances WHERE id = ? AND tenant_id = ?
	`, runID, s.tenantID).Scan(&completedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get child completed_at: %w", err)
	}
	if !completedAt.Valid {
		return 0, false, nil
	}
	return completedAt.Time.UnixMilli(), true, nil
}

// TenantPoolMaxConns reports this factory's per-tenant pool ceiling. See
// engine.PerTenantPooler: each tenant has its own database here, so its own
// pool.
func (f *MySQLStoreFactory) TenantPoolMaxConns() int { return f.tenantPoolMaxConns }
