package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/lib/pq"
)

// DefaultFlushRetryWindow is how long a failed event flush is retried when no
// window is configured.
//
// It is the SLEEP BUDGET the batch path has always had, not a new number.
// retryBatchFlush was `maxRetries = 5` with 50ms doubling, so its four sleeps
// totalled 50+100+200+400 = 750ms, and `maxBackoff = 2s` was unreachable.
// Expressed as a deadline with the same backoff, 750ms yields the same five
// attempts -- see TestTheDefaultWindowReproducesTheHistoricalFiveAttempts,
// which measures it rather than asserting the arithmetic.
//
// WHY THE DEFAULT IS NOT LONGER. A database failover outlasts this by two
// orders of magnitude, and covering one is exactly what --flush-retry-window
// exists for. But the retry sits on the engine's hottest write path, and
// errIsRetryable returns true for errors it does not recognise -- so raising
// the default would make an unrecognised PERMANENT error stall every step by
// the new window. An operator who knows their failover budget can say so;
// nobody else pays for it. cleat#1717.
const DefaultFlushRetryWindow = 750 * time.Millisecond

// flushRetryBaseBackoff is the first sleep; each subsequent one doubles.
const flushRetryBaseBackoff = 50 * time.Millisecond

// flushRetryMaxBackoff caps the doubling, scaled to the window.
//
// At the default window the cap is 2s and unreachable, which is what the
// constant it replaces did. At a window sized for a failover it matters: a
// fixed 2s cap over a 5-minute window is ~150 attempts against a database that
// is down, where window/20 gives 15s and ~25. Measured by
// TestHowManyAttemptsAWindowBuys.
func flushRetryMaxBackoff(window time.Duration) time.Duration {
	return max(2*time.Second, window/20)
}

// retryFlushUntilDeadline calls fn until it succeeds, until fn returns an error
// that retrying cannot fix, or until window has elapsed.
//
// THE DEADLINE IS CHECKED BEFORE SLEEPING, NOT BEFORE ATTEMPTING, and that is
// deliberate rather than incidental: a check of "would this backoff carry me
// past the deadline" would make the default window buy four attempts where the
// attempt-count form it replaces always bought five. Checking first means the
// last attempt may start just inside the deadline and overshoot it by up to one
// backoff -- bounded by flushRetryMaxBackoff, so 2s at the default and 15s at a
// 5-minute window. A caller for whom that overshoot matters should pass a ctx
// with its own deadline; ctx is honoured during every sleep.
//
// window <= 0 means DefaultFlushRetryWindow. There is no way to spell "do not
// retry at all", because no caller wants one: the direct path had no retry and
// that is the defect, not the configuration.
func retryFlushUntilDeadline(ctx context.Context, window time.Duration, op string, fn func() error) error {
	if window <= 0 {
		window = DefaultFlushRetryWindow
	}
	maxBackoff := flushRetryMaxBackoff(window)
	deadline := time.Now().Add(window)

	var lastErr error
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			if time.Now().After(deadline) {
				return fmt.Errorf("%s failed after %d attempts over %s: %w", op, attempt, window, lastErr)
			}
			backoff := time.Duration(math.Min(
				float64(flushRetryBaseBackoff)*math.Pow(2, float64(attempt-1)),
				float64(maxBackoff)))
			slog.Warn("retrying event flush",
				"op", op,
				"attempt", attempt,
				"backoff", backoff,
				"window", window,
				"prevErr", lastErr,
			)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
		}
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err
		if !errIsRetryable(err) {
			return err
		}
	}
}

// errFlushRetryPointless reports whether err describes a refusal that a later
// attempt would receive identically.
//
// ErrFenceLost is the case that made this necessary. It is not a database
// failure at all -- another worker holds the claim, which is the normal outcome
// of reaping -- and it is what the direct flush path returns most often when it
// returns anything. errIsRetryable's closing clause returns true for errors it
// does not recognise, so without this a routine reassignment would sleep out
// the whole window on every subsequent step of a zombie's segment.
//
// cleat#4919 found a flush statement that ran with no tenant set on its
// connection. The refusal it received is a configuration refusal, not a
// database failure, and the flush retried it to the deadline.
func errFlushRetryPointless(err error) bool {
	return errors.Is(err, ErrFenceLost) ||
		errors.Is(err, ErrEventQuotaExceeded) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		isTenantUnsetRefusal(err)
}

// tenantUnsetMessage is the start of the message cleat.assert_tenant_set()
// raises (migrations/postgres/001_schema.sql). It is a prefix, not the whole
// text, so a rewording after the "--" does not disarm the match.
// TestTheFlushRetryTenantMessageIsTheTextTheMigrationRaises reads the migration
// and fails if this stops being a prefix of what the migration raises.
const tenantUnsetMessage = "cleat.tenant_id is not set"

// isTenantUnsetRefusal reports whether err is the row-security refusal that
// PostgreSQL raised for a statement that ran with no tenant set.
//
// BOTH HALVES OF THE MATCH ARE NEEDED, and neither is enough alone.
//
//   - The code alone: P0001 is plpgsql's default SQLSTATE for every RAISE
//     EXCEPTION that names no ERRCODE, and other routines in the migrations
//     raise it. Exempting every P0001 would stop retrying refusals nobody has
//     classified.
//   - The message alone, as a substring of err.Error(): that matches any error
//     whose text carries the phrase -- a non-pq error, a wrapped log line, a
//     different SQLSTATE whose message quotes it. Only the server's own Message
//     on a *pq.Error under that code is the refusal itself.
//
// WHY A RETRY CANNOT HELP. Read at f6c610b2 (line numbers drift; the branch
// conditions are the anchors). Each attempt read the same tenant field, and
// nothing assigned that field after the Engine (WithTenantID) or the
// AdaptiveFlusher was built. Two of the call sites of retryFlushUntilDeadline
// reached flushEventUngated (flush.go): the direct flush (lifecycle.go:363,
// through flushEvent) and the failure-path flush (flush.go:956). That function
// had three PostgreSQL write paths:
//
//   - Its quota path, `if e.maxQuotaEvents > 0 && e.workflowStore != nil`
//     (flush.go:627), opened a transaction (628) but called setRLSOnFlushTx
//     only `if e.tenantID != ""` (633-634). With an empty tenant no set_config
//     ran, so the first statement, `SELECT event_count FROM workflow_instances`
//     (639) on a policed table, ran with no tenant set and could raise this
//     refusal. No row value is involved: the policy calls
//     cleat.assert_tenant_set().
//   - Its tenanted path, `if e.tenantID != ""` (flush.go:693), opened a
//     transaction (694) and called setRLSOnFlushTx (699) before its INSERT. It
//     could not raise this refusal.
//   - Its untenanted path (flush.go:715-717), reached only when e.tenantID was
//     empty, was one auto-committing INSERT through e.db.ExecContext: no BEGIN
//     and no set_config.
//
// The third call site, retryBatchFlush (adaptive_flush.go:746), opened a
// transaction per attempt and called setRLSOnFlushTx(af.tenantID)
// unconditionally (756). An empty af.tenantID set the setting to the empty
// string, which cleat.assert_tenant_set() treats as not set
// (migrations/postgres/001_schema.sql:2340).
//
// So wherever a tenant-unset refusal came from, it came from a tenant that was
// empty (or from a connection with none set), and that was fixed when the
// Engine or AdaptiveFlusher was built. It was the same on every later attempt
// as on the first, so a retry could not help. The change that would make this
// exemption wrong is a SESSION-level set_config on a pooled connection,
// because a retry could then land on a connection holding a different tenant;
// revisit this if that is ever introduced.
//
// Evidence, in the past tense: cleat#4919 recorded 20 refusal lines and a
// suspended run from retrying this refusal to the deadline. In cleat#4919
// itself the batch statement ran with no tenant set on its connection (its
// WITH cfg AS (SELECT set_config(...)) CTE did not take effect for the
// NOT EXISTS scan), fixed in cleat#4923 by setting it in a prior statement of
// an explicit transaction; that state was equally the same on every attempt.
func isTenantUnsetRefusal(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) &&
		pqErr.Code == "P0001" &&
		strings.HasPrefix(pqErr.Message, tenantUnsetMessage)
}
