package auth

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// SetDropHooks installs synchronization points on a store owned by a test.
func SetDropHooks(s *TenantStore, afterHead func(string), beforeCount, beforeDelete, afterRoutine, beforeCommit func()) {
	s.afterDropHeadLock = afterHead
	s.beforeDropCount = beforeCount
	s.beforeDropDelete = beforeDelete
	s.afterDropRoutine = afterRoutine
	s.beforeDropCommit = beforeCommit
}

// SetTombstoneReleaseHooks installs synchronization points on a test store.
func SetTombstoneReleaseHooks(s *TenantStore, afterInventory, beforeCommit func()) {
	s.afterReleaseInventory = afterInventory
	s.beforeTombstoneDelete = beforeCommit
}

// SetDrainedHooks installs the synchronization points of the drained routes on a store owned by a test.
func SetDrainedHooks(s *TenantStore, afterLock, beforeCommit func()) {
	s.afterDrainedLock = afterLock
	s.beforeDrainedCommit = beforeCommit
}

// SetRecoveryHooks installs the synchronization point of MintRecoveryKey on a store owned by a test.
func SetRecoveryHooks(s *TenantStore, afterCompare func()) {
	s.afterRecoveryCompare = afterCompare
}

// CheckDrainedOnLockedRow locks the tenant's row, reads the database clock and runs checkDrained against the
// real locked row, then rolls back. It exists for the case checkDrained's false arm serves: a request with
// no fence reaching step 6, which no route can do.
func CheckDrainedOnLockedRow(ctx context.Context, s *TenantStore, id uuid.UUID, notAfter time.Time, fence *int64, incarnation int64, requireFence bool) error {
	st, err := dropStatements(s.dialect)
	if err != nil {
		return err
	}
	tx, done, err := s.beginDropTx(ctx, id)
	if err != nil {
		return err
	}
	defer done()
	defer func() { _ = tx.Rollback() }()
	locked, _, _, err := lockForDrained(ctx, tx, st, id)
	if err != nil {
		return err
	}
	now, err := readDBClock(ctx, tx, s.dialect)
	if err != nil {
		return err
	}
	return checkDrained(locked, drainedRequest{NotAfter: notAfter, Fence: fence, Incarnation: incarnation}, now, requireFence)
}

// CheckDrained runs the pure order of steps 3 to 6 for a test.
func CheckDrained(incarnation, fence int64, reqNotAfter time.Time, reqFence *int64, reqIncarnation int64, now time.Time, requireFence bool) error {
	return checkDrained(drainedRow{Incarnation: incarnation, DrainFence: fence},
		drainedRequest{NotAfter: reqNotAfter, Fence: reqFence, Incarnation: reqIncarnation}, now, requireFence)
}
