package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ReadLoggingLevel is a tenant's audit read-logging policy: `all` records every
// read, `writes_only` records only the operator's writes. The empty value means
// no value has been written.
//
// The EFFECTIVE level for a tenant with no value is `all` (design section 5.1,
// maintainer decision 2026-12-03), but that resolution is S4's: this slice only
// stores what was written. A read of a tenant with no row therefore returns the
// empty value, NOT `all`, so that "nobody wrote anything" stays distinguishable
// from "somebody wrote all" -- the upgrade sentence in the changelog rests on
// exactly that distinction.
type ReadLoggingLevel string

const (
	// ReadLoggingUnset is "no value written". It is deliberately the zero value.
	ReadLoggingUnset ReadLoggingLevel = ""
	// ReadLoggingAll records every read.
	ReadLoggingAll ReadLoggingLevel = "all"
	// ReadLoggingWritesOnly records only the operator's writes.
	ReadLoggingWritesOnly ReadLoggingLevel = "writes_only"
)

// RetentionWindow is one retention arm's window: how long the sweeper keeps
// that arm's rows. The zero value is "no value written".
//
// # "Keep forever" is a flag beside a nullable number, not the number zero
//
// The design (section 6.1) left the representation to this slice and ruled out
// reusing 0: the days columns carry a `> 0` CHECK, because a stored 0 for a
// window would be a second spelling of "no value". A boolean is unambiguous,
// and a mutual-exclusion CHECK makes the fourth combination unrepresentable:
//
//	Days   Forever  read as
//	0      false    no value written (the upgrade case)
//	0      true     keep forever
//	N (>0) false    keep N days
//	N      true     refused by the table's CHECK
type RetentionWindow struct {
	// Days is the window in days. It is > 0 when set.
	Days int
	// Forever means "keep this arm's rows indefinitely".
	Forever bool
}

// TenantPolicy is a tenant's read-logging level and its three retention
// windows.
//
// # It is deliberately NOT a field of TenantSettings
//
// TenantSettings is read per execution on the hot path (engine/tenant_settings.go,
// ensureLimits), with retries; widening that read would put three more columns
// on every execution. The values here are read by S4 (the read-logging level)
// and S6 (the sweep's cutoffs), which are not on that path, so they get their
// own reader.
//
// A read of a tenant with no row returns the zero TenantPolicy and no error:
// "nothing written" is the common case on an upgraded deployment. The BOUNDS
// reader is the opposite -- an absent bounds row is an error, because the
// migration seeds exactly one.
type TenantPolicy struct {
	ReadLogging         ReadLoggingLevel
	RetentionEvents     RetentionWindow // events and compaction state
	RetentionCompleted  RetentionWindow // completed runs
	RetentionDeadLetter RetentionWindow // dead-lettered runs
}

// TenantPolicyRevision is the precondition a write presents. It is the row's
// updated_at, reused from TenantSettingsRevision because the policy and the
// execution limits live on ONE row and therefore share one revision.
//
// A single-dialect store uses UpdatedAt and Existed, exactly as
// WriteTenantSettings does. ShardedStore fills Shards with each shard's own
// revision and refuses a write whose Shards is nil: a single-dialect revision
// cannot guard a fan-out.
//
// The shared revision has two consequences, both accepted deliberately: a
// limits write invalidates a policy revision and a policy write invalidates a
// limits revision, and the two writers serialise against each other. Nothing is
// lost -- their UPDATEs touch disjoint columns -- and a second
// `policy_updated_at` column would cost a column and a second guard for no
// gain.
type TenantPolicyRevision struct {
	UpdatedAt time.Time
	Existed   bool
	// Shards is set only by ShardedStore.ReadTenantPolicyForUpdate.
	Shards map[string]TenantSettingsRevision
}

// TenantPolicyReader is implemented by stores that can read the policy row for
// the tenant they are scoped to. A tenant with no row is not an error.
type TenantPolicyReader interface {
	GetTenantPolicy(ctx context.Context) (TenantPolicy, error)
}

// TenantPolicyWriter reads a policy with its revision, and writes one guarded
// by that revision. A stale revision is refused with ErrTenantSettingsConflict,
// the same sentinel the limits writer uses.
type TenantPolicyWriter interface {
	ReadTenantPolicyForUpdate(ctx context.Context) (TenantPolicy, TenantPolicyRevision, error)
	WriteTenantPolicy(ctx context.Context, p TenantPolicy, rev TenantPolicyRevision) error
}

// TenantPolicyBounds is the operator's database-wide bounds: the lowest allowed
// read-logging level and the floor and ceiling for each retention arm.
//
// ReadFloor is never empty: the row is seeded `writes_only` and CHECKed. A zero
// day bound means "no bound written" -- the columns' positive CHECKs make 0
// unrepresentable, so 0 is unambiguous. Unlike TenantPolicy, an absent bounds
// row is an ERROR from the reader: the migration seeds exactly one, so no row
// means a partially-migrated deployment, and the design's "no live flag
// fallback" says to fail toward recording rather than silently widening.
type TenantPolicyBounds struct {
	ReadFloor                                  ReadLoggingLevel
	EventsFloorDays, EventsCeilingDays         int
	CompletedFloorDays, CompletedCeilingDays   int
	DeadLetterFloorDays, DeadLetterCeilingDays int
}

// TenantPolicyBoundsReader reads the operator's single bounds row. It takes no
// tenant argument: the row is database-wide, not tenant-scoped, and carries no
// row-level policy.
//
// # No ShardedStore implementation, deliberately
//
// A sharded deployment has one bounds row per shard database, so "the bounds"
// is not one value there. Which shard an S6 sweep should read -- or whether the
// operator writes the same row to every shard -- is S6's question, not this
// slice's, and guessing would be a property of the deployment this code cannot
// see. S4/S6 add it if they need it.
type TenantPolicyBoundsReader interface {
	GetTenantPolicyBounds(ctx context.Context) (TenantPolicyBounds, error)
}

// TenantPolicyShardWriteError reports a ShardedStore fan-out that stopped
// part-way. There is no cross-shard transaction: the shards named in Written
// hold the new value, Failed does not, and every shard after it was not
// attempted. Two readers can therefore disagree until the write is re-run --
// and re-running it needs a FRESH revision first, because the written shards'
// updated_at moved: call ReadTenantPolicyForUpdate, then WriteTenantPolicy with
// the revision it returns.
type TenantPolicyShardWriteError struct {
	// Written names the shards that accepted the write, in shard order.
	Written []string
	// Failed names the shard whose write returned Err.
	Failed string
	// Err is the shard's own error. Unwrap makes errors.Is(err,
	// ErrTenantSettingsConflict) work, so a caller can tell a stale revision
	// from a connectivity failure.
	Err error
}

func (e *TenantPolicyShardWriteError) Error() string {
	return fmt.Sprintf("write tenant policy: shard %q failed after %d shard(s) were written (%v); "+
		"there is no cross-shard transaction, so those shards hold the new value and the rest do not -- "+
		"re-read with ShardedStore.ReadTenantPolicyForUpdate, then re-run",
		e.Failed, len(e.Written), e.Err)
}

func (e *TenantPolicyShardWriteError) Unwrap() error { return e.Err }

// errNoTenantPolicyBoundsRow is the error an absent bounds row produces. It is
// not exported: an operator or a later slice reacts to it by looking at the
// migration state, not by matching on a sentinel, and one slice's sentinel in a
// public API is a compatibility promise this slice cannot keep.
var errNoTenantPolicyBoundsRow = errors.New("tenant_policy_bounds has no row; this deployment is not fully migrated")

// tenantPolicyBoundsFromNulls builds a TenantPolicyBounds from the seven
// nullable columns. The level is NOT NULL in the table, but it is scanned as a
// sql.NullString so a row whose value is somehow NULL still reads as "unset"
// rather than failing the whole read; the reader's contract is that ReadFloor
// is never empty on a correctly-migrated database, and a test asserts that.
func tenantPolicyBoundsFromNulls(floor sql.NullString,
	eventsFloor, eventsCeiling, completedFloor, completedCeiling,
	deadLetterFloor, deadLetterCeiling sql.NullInt64) TenantPolicyBounds {
	days := func(v sql.NullInt64) int {
		if !v.Valid || v.Int64 <= 0 {
			return 0
		}
		return int(v.Int64)
	}
	level := ReadLoggingUnset
	if floor.Valid {
		level = ReadLoggingLevel(floor.String)
	}
	return TenantPolicyBounds{
		ReadFloor:             level,
		EventsFloorDays:       days(eventsFloor),
		EventsCeilingDays:     days(eventsCeiling),
		CompletedFloorDays:    days(completedFloor),
		CompletedCeilingDays:  days(completedCeiling),
		DeadLetterFloorDays:   days(deadLetterFloor),
		DeadLetterCeilingDays: days(deadLetterCeiling),
	}
}
