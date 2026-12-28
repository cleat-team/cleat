package auth

// The drained tenant routes, the store half (cleat#3552 S5c-2b, with S5d's compares).
//
// suspend-drained, drop-drained and resume-drained are guarded writes: each is a caller's act on one
// INCARNATION of a tenant, taken under the tenant row's lock, so that a caller that read the tenant's state
// some time ago cannot act on a state that has since moved. Four things can have moved, and each has its
// own refusal, checked in this order by checkDrained (steps 3 to 6 of the design's route contract), after
// the lock is held and before the write (step 7):
//
//	3. the deadline: the DATABASE's clock, read after the lock, is at or past the request's not_after
//	   (ErrRequestExpired). A request that waited on the lock for longer than the caller would wait is
//	   refused rather than acted on late.
//	4. the fence is present (ErrFenceRequired), for the two routes that take one.
//	5. the fence is the row's current drain_fence (ErrFenceMoved): a resume moves it, so the tenant has
//	   been resumed since the caller read it.
//	6. the incarnation is the row's (IncarnationMovedError): the id was dropped and recreated.
//
// The order is the point. A request that is both expired and stale answers expired, because that is the one
// answer that never depends on the row; a held fence with a stale incarnation answers fence_moved, because
// the fence is the finer-grained of the two; only a current fence on another incarnation reaches step 6.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The refusals of steps 3 to 5. Step 6 is IncarnationMovedError, which already carries the caller's value.
var (
	// ErrRequestExpired is step 3: the database clock is at or past the request's not_after.
	ErrRequestExpired = errors.New("auth: the request's not_after has passed")
	// ErrFenceRequired is step 4: a drained request that must carry a fence carried none.
	ErrFenceRequired = errors.New("auth: a drained request must carry the tenant's fence")
	// ErrFenceMoved is step 5: the tenant has been resumed since the caller read its fence.
	ErrFenceMoved = errors.New("auth: the tenant's drain fence has moved")
)

// drainedRow is what a drained request compares against: the two counters of the LOCKED tenant row.
type drainedRow struct {
	Incarnation int64
	DrainFence  int64
}

// drainedRequest is what a drained request carries. Fence is a pointer because absent is a state of its own
// (step 4), not a zero that happens to differ from every real fence.
type drainedRequest struct {
	NotAfter    time.Time
	Fence       *int64
	Incarnation int64
}

// checkDrained is steps 3 to 6, and nothing else: it reads no database and takes the clock as an argument,
// so the order can be tested exactly. requireFence is true from both drained routes that take a fence; the
// false arm exists so that a test can show step 6 refusing a request step 4 would have stopped first (it is
// the only way to reach a stale incarnation with no fence).
func checkDrained(locked drainedRow, req drainedRequest, now time.Time, requireFence bool) error {
	if !now.Before(req.NotAfter) {
		return ErrRequestExpired
	}
	if requireFence && req.Fence == nil {
		return ErrFenceRequired
	}
	if req.Fence != nil && *req.Fence != locked.DrainFence {
		return ErrFenceMoved
	}
	if req.Incarnation != locked.Incarnation {
		return &IncarnationMovedError{Requested: req.Incarnation}
	}
	return nil
}

// readDBClock reads the database's own clock inside the transaction, as a separate statement AFTER the lock
// (and after the test hook that follows it), so that time spent waiting for the lock is counted against the
// request's deadline. clock_timestamp() and not now(): now() is the transaction's start, before the wait.
func readDBClock(ctx context.Context, tx *sql.Tx, dialect string) (time.Time, error) {
	q := `SELECT clock_timestamp()`
	if dialect == DialectMSSQL {
		q = `SELECT SYSUTCDATETIME()`
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, q).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("auth: read the database clock: %w", err)
	}
	// SYSUTCDATETIME() scans without a location, and a PostgreSQL timestamptz scans in the session's.
	return now.UTC(), nil
}

// DrainedSuspendRequest is what suspend-drained asks for.
//
// OnlyCreator follows DropRequest's rule and not SuspendTenantByCreator's: EMPTY MEANS ANY TENANT, and the
// handler that sets it is the one place that decides by scope. SuspendTenantByCreator refuses an empty
// creator because it is the method a provision key's suspend calls with nothing else bound to the request.
// This type carries a required Incarnation and Fence that bind it to one row of one tenant, and its sibling on
// the same route family, DropRequest, already has the convention; two spellings of "no limit" on one family
// of routes would be the larger hazard.
type DrainedSuspendRequest struct {
	TenantID    uuid.UUID
	OnlyCreator string
	NotAfter    time.Time
	// Fence is nil when the caller sent none; checkDrained then refuses it (step 4).
	Fence       *int64
	Incarnation int64
}

// SuspendDrained suspends a tenant only if it is drained: no unsettled run, counted under the tenant row's
// lock, in the same transaction as the write. The lock is the one the guarded cancel and the drop take, so a
// cancel that races the count waits for it and then finds the tenant suspended.
//
// It answers the tenant's fence and incarnation as they are after the write. A suspend never moves the fence.
// A tenant that does not exist, or one this caller may not act on, is ErrTenantNotFound. A tenant that is
// already suspended is not refused for that: it is counted all the same, and succeeds when it is drained.
func (s *TenantStore) SuspendDrained(ctx context.Context, req DrainedSuspendRequest) (TenantFence, error) {
	st, err := dropStatements(s.dialect)
	if err != nil {
		return TenantFence{}, err
	}
	if req.TenantID == uuid.Nil {
		return TenantFence{}, ErrTenantNotFound
	}
	if req.Incarnation <= 0 {
		return TenantFence{}, errors.New("auth: a drained suspend needs a positive incarnation")
	}
	tx, done, err := s.beginDropTx(ctx, req.TenantID)
	if err != nil {
		return TenantFence{}, err
	}
	defer done()
	defer func() { _ = tx.Rollback() }()

	locked, createdBy, _, err := lockForDrained(ctx, tx, st, req.TenantID)
	if err != nil {
		return TenantFence{}, err
	}
	if !mayActOn(req.OnlyCreator, createdBy) {
		return TenantFence{}, ErrTenantNotFound
	}
	if s.afterDrainedLock != nil {
		s.afterDrainedLock()
	}
	now, err := readDBClock(ctx, tx, s.dialect)
	if err != nil {
		return TenantFence{}, err
	}
	if err := checkDrained(locked, drainedRequest{NotAfter: req.NotAfter, Fence: req.Fence, Incarnation: req.Incarnation}, now, true); err != nil {
		return TenantFence{}, err
	}
	var unsettled int64
	if err := tx.QueryRowContext(ctx, st.unsettled, req.TenantID.String()).Scan(&unsettled); err != nil {
		return TenantFence{}, fmt.Errorf("auth: count the tenant's unsettled runs: %w", err)
	}
	if unsettled > 0 {
		return TenantFence{}, &DropRefusedError{Reason: DropRefusedUnsettledRuns, Unsettled: unsettled}
	}
	fence, err := setTenantSuspendedOn(ctx, tx, s.dialect, true, req.TenantID)
	if err != nil {
		return TenantFence{}, err
	}
	if s.beforeDrainedCommit != nil {
		s.beforeDrainedCommit()
	}
	if err := tx.Commit(); err != nil {
		return TenantFence{}, err
	}
	return fence, nil
}

// ResumeDrained is the back-out of a drained suspend: it resumes the tenant only if it is still the
// incarnation the caller suspended. The comparison is against the LOCKED row, so a tenant that was dropped
// and recreated under the same id, and suspended again, is not resumed by a caller that meant the old one.
// It moves the fence, as every resume does.
//
// There is no creator check and no deadline: it is an admin act and a back-out, and a back-out that expires
// is not one. A tenant that does not exist is ErrTenantNotFound.
func (s *TenantStore) ResumeDrained(ctx context.Context, tenantID uuid.UUID, incarnation int64) (TenantFence, error) {
	st, err := dropStatements(s.dialect)
	if err != nil {
		return TenantFence{}, err
	}
	if tenantID == uuid.Nil {
		return TenantFence{}, ErrTenantNotFound
	}
	if incarnation <= 0 {
		return TenantFence{}, errors.New("auth: a drained resume needs a positive incarnation")
	}
	tx, done, err := s.beginDropTx(ctx, tenantID)
	if err != nil {
		return TenantFence{}, err
	}
	defer done()
	defer func() { _ = tx.Rollback() }()

	locked, _, _, err := lockForDrained(ctx, tx, st, tenantID)
	if err != nil {
		return TenantFence{}, err
	}
	if s.afterDrainedLock != nil {
		s.afterDrainedLock()
	}
	if locked.Incarnation != incarnation {
		return TenantFence{}, &IncarnationMovedError{Requested: incarnation}
	}
	fence, err := setTenantSuspendedOn(ctx, tx, s.dialect, false, tenantID)
	if err != nil {
		return TenantFence{}, err
	}
	if s.beforeDrainedCommit != nil {
		s.beforeDrainedCommit()
	}
	if err := tx.Commit(); err != nil {
		return TenantFence{}, err
	}
	return fence, nil
}

// lockForDrained takes the tenant's row lock and reads its counters. No row is ErrTenantNotFound. It returns
// the row's creator and its suspended flag as well, for the callers that need them.
func lockForDrained(ctx context.Context, tx *sql.Tx, st dropStmts, tenantID uuid.UUID) (drainedRow, string, bool, error) {
	var name, orgID, createdBy string
	var suspended bool
	var row drainedRow
	err := tx.QueryRowContext(ctx, st.lockTenant, tenantID.String()).Scan(&name, &orgID, &createdBy, &suspended, &row.Incarnation, &row.DrainFence)
	if errors.Is(err, sql.ErrNoRows) {
		return drainedRow{}, "", false, ErrTenantNotFound
	}
	if err != nil {
		return drainedRow{}, "", false, err
	}
	return row, createdBy, suspended, nil
}
