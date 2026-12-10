package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

// cleat#1717. The retry that existed was `maxRetries = 5` on ONE of the six
// routes to eventFlushFailed, and an attempt count is not the quantity an
// operator can size: what a deployment knows is how long its database can be
// away, not how many INSERTs that is worth.
//
// These tests measure the replacement rather than asserting its arithmetic.
// Each one states what it would have printed under the old code.

// TestTheDefaultWindowReproducesTheHistoricalFiveAttempts pins the one property
// that makes DefaultFlushRetryWindow a non-change: an operator who sets nothing
// gets what the batch path has always done.
//
// 50+100+200+400 = 750ms of sleeping across five attempts. The deadline form
// reproduces it only because the deadline is checked BEFORE the sleep rather
// than against it -- checking whether the backoff would overshoot gives four.
// That is a one-line difference with no outward sign, which is why it is
// measured here and not left to the comment on retryFlushUntilDeadline.
func TestTheDefaultWindowReproducesTheHistoricalFiveAttempts(t *testing.T) {
	attempts := 0
	err := retryFlushUntilDeadline(context.Background(), 0, "probe", func() error {
		attempts++
		return errors.New("a transient error errIsRetryable does not recognise")
	})
	if err == nil {
		t.Fatal("retryFlushUntilDeadline returned nil for a function that never succeeds")
	}
	if attempts != 5 {
		t.Errorf("the default window bought %d attempts, want 5 (the historical maxRetries)", attempts)
	}
}

// TestHowManyAttemptsAWindowBuys is a measurement, not an assertion of a
// formula. The bounds are loose on purpose: time.After overshoots, and a test
// that pins an exact count at a sub-second window is a test that goes red on a
// loaded machine for no defect. What it exists to catch is a window that buys
// the WRONG ORDER OF MAGNITUDE of attempts -- a backoff cap that stopped
// scaling, or a loop that ignores its deadline.
//
// Deliberately short windows. A five-minute window is the case the flag exists
// for and is not testable in a unit test; flushRetryMaxBackoff's behaviour there
// is stated in its doc and reachable by reading, which is the honest limit of
// what this file measures.
func TestHowManyAttemptsAWindowBuys(t *testing.T) {
	for _, tc := range []struct {
		window  time.Duration
		atLeast int
		atMost  int
	}{
		{window: 100 * time.Millisecond, atLeast: 2, atMost: 4},
		{window: 750 * time.Millisecond, atLeast: 5, atMost: 5},
		{window: 2 * time.Second, atLeast: 6, atMost: 8},
	} {
		t.Run(tc.window.String(), func(t *testing.T) {
			attempts := 0
			start := time.Now()
			_ = retryFlushUntilDeadline(context.Background(), tc.window, "probe", func() error {
				attempts++
				return errors.New("still failing")
			})
			elapsed := time.Since(start)
			t.Logf("window=%v attempts=%d elapsed=%v maxBackoff=%v",
				tc.window, attempts, elapsed, flushRetryMaxBackoff(tc.window))
			if attempts < tc.atLeast || attempts > tc.atMost {
				t.Errorf("window %v bought %d attempts, want %d..%d", tc.window, attempts, tc.atLeast, tc.atMost)
			}
			// The overshoot bound the doc claims: at most one backoff past the
			// deadline. Stated as the cap rather than the actual last sleep,
			// since the cap is what bounds it in the worst case.
			if limit := tc.window + flushRetryMaxBackoff(tc.window) + 500*time.Millisecond; elapsed > limit {
				t.Errorf("window %v took %v, past the claimed bound of %v", tc.window, elapsed, limit)
			}
		})
	}
}

// TestAFenceLossIsNotRetried is the test this change most needed, and the
// reason errFlushRetryPointless exists.
//
// errIsRetryable's closing clause returns TRUE for any error it does not
// recognise -- deliberately, "better to retry a few times than drop events".
// ErrFenceLost is not a database error at all: another worker holds the claim,
// which is the ordinary outcome of reaping, and it is the commonest thing the
// direct flush path returns. Wrapping that path in a retry without this check
// would make every step of a reaped worker's remaining segment sleep out the
// whole window -- 750ms per step at the default, five minutes per step for the
// operator who sized the flag for a failover.
//
// WITHOUT errFlushRetryPointless this test reports 5 attempts and ~750ms.
func TestAFenceLossIsNotRetried(t *testing.T) {
	attempts := 0
	start := time.Now()
	err := retryFlushUntilDeadline(context.Background(), 5*time.Second, "probe", func() error {
		attempts++
		return fmt.Errorf("flush event: %w", ErrFenceLost)
	})
	elapsed := time.Since(start)
	if !errors.Is(err, ErrFenceLost) {
		t.Errorf("got %v, want it to surface ErrFenceLost unchanged", err)
	}
	if attempts != 1 {
		t.Errorf("a fence loss was attempted %d times, want 1 -- retrying it can only fail again", attempts)
	}
	if elapsed > 100*time.Millisecond {
		t.Errorf("a fence loss took %v to report; it should not have slept at all", elapsed)
	}

	// KNOWN-POSITIVE. Without this, the assertions above are satisfied by a
	// retryFlushUntilDeadline that never retries anything -- including a
	// genuinely transient error -- and the test would stay green over a change
	// that silently disabled the whole mechanism.
	retried := 0
	_ = retryFlushUntilDeadline(context.Background(), 200*time.Millisecond, "probe", func() error {
		retried++
		return errors.New("connection reset by peer")
	})
	if retried < 2 {
		t.Fatalf("UNMEASURED: a retryable error was attempted %d times, so this test cannot "+
			"distinguish 'fence loss is exempt' from 'nothing is ever retried'", retried)
	}
}

// TestAContextCancellationEndsTheRetryImmediately covers the other half of
// errFlushRetryPointless. A cancelled context is not a transient condition, and
// a worker shutting down should not wait out the window per in-flight step.
func TestAContextCancellationEndsTheRetryImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	attempts := 0
	start := time.Now()
	err := retryFlushUntilDeadline(ctx, 5*time.Second, "probe", func() error {
		attempts++
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if attempts != 1 {
		t.Errorf("attempted %d times against a cancelled context, want 1", attempts)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Errorf("took %v against a cancelled context", elapsed)
	}
}

// TestAPoolClosedErrorIsStillNotRetried guards the pre-existing exemption, which
// this change routes through a new function and could have dropped. A closed
// pool is application shutdown; it cannot recover, and #1720's characterization
// harness depends on it failing in one attempt.
func TestAPoolClosedErrorIsStillNotRetried(t *testing.T) {
	attempts := 0
	_ = retryFlushUntilDeadline(context.Background(), 5*time.Second, "probe", func() error {
		attempts++
		return errors.New("sql: database is closed")
	})
	if attempts != 1 {
		t.Errorf("a closed pool was attempted %d times, want 1", attempts)
	}
}

// TestARetryOfAnAlreadyCommittedFlushIsNotAFenceLoss is the safety argument for
// retrying the DIRECT path at all, measured rather than reasoned.
//
// The hazard: an attempt whose INSERT committed but whose acknowledgement was
// lost to a dropped connection. The retry re-runs the same statement, which
// conflicts, affects zero rows -- and afterFencedInsert reads zero rows as
// "maybe the fence was lost". If it stopped there, a successful write would be
// reported as ErrFenceLost and the step would be treated as unpersisted when it
// is in fact durable. It does not stop there: it asks Heartbeat, which still
// holds, and returns nil.
//
// Committing twice is how the lost acknowledgement is simulated, because from
// the database's side those are the same thing -- the same statement arriving
// twice under the same fence.
//
// BEFORE THIS CHANGE THE DIRECT PATH NEVER RETRIED, so this property was never
// exercised. It is asserted here because the change now depends on it.
func TestARetryOfAnAlreadyCommittedFlushIsNotAFenceLoss(t *testing.T) {
	for _, backend := range registeredBackends {
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			wfID := newIntentWorkflow(t, ctx, store, "flush-retry-idempotent")

			wf, err := store.ClaimWorkflow(ctx, "worker-A")
			if err != nil || wf == nil || wf.ID != wfID {
				t.Fatalf("ClaimWorkflow: wf=%v err=%v", wf, err)
			}

			eng := NewEngine(nil, nil,
				WithDB(rawDBOf(t, store)),
				WithWorkflowStore(store),
				WithWorkerID("worker-A"),
				WithGeneration(wf.Generation),
				WithTenantID(DefaultTenantUUID))

			rec := EventRecord{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op", Response: "committed-once"}

			if err := eng.flushEvent(ctx, wfID, rec, ""); err != nil {
				t.Fatalf("UNMEASURED: the first flush failed (%v), so the second is not a retry "+
					"of a committed write and this test measures nothing", err)
			}
			if err := eng.flushEvent(ctx, wfID, rec, ""); err != nil {
				t.Fatalf("the retry of an already-committed flush returned %v, want nil. "+
					"A lost acknowledgement would be reported as an unpersisted step.", err)
			}

			// KNOWN-POSITIVE: the same call under a stale generation must
			// report ErrFenceLost. Without it, a flushEvent that had stopped
			// checking the fence altogether would satisfy everything above.
			stale := NewEngine(nil, nil,
				WithDB(rawDBOf(t, store)),
				WithWorkflowStore(store),
				WithWorkerID("worker-A"),
				WithGeneration(wf.Generation),
				WithTenantID(DefaultTenantUUID))
			if _, err := store.ReapStaleInstances(ctx, -1*time.Second, 0); err != nil {
				t.Fatalf("ReapStaleInstances: %v", err)
			}
			rec2 := EventRecord{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "op", Response: "from-zombie"}
			if err := stale.flushEvent(ctx, wfID, rec2, ""); !errors.Is(err, ErrFenceLost) {
				t.Fatalf("UNMEASURED: a stale generation flushed with err=%v, want ErrFenceLost. "+
					"This test cannot tell a held fence from an unchecked one.", err)
			}
		})
	}
}

// tenantUnsetRefusal is the error PostgreSQL returns for a statement that ran
// with no tenant set. It is the FULL literal copied from
// migrations/postgres/001_schema.sql, deliberately not built from
// tenantUnsetMessage, so these tests and the predicate do not share a source.
// TestTheFlushRetryTenantMessageIsTheTextTheMigrationRaises ties the literal to
// the migration.
func tenantUnsetRefusal() *pq.Error {
	return &pq.Error{
		Code:    "P0001",
		Message: "cleat.tenant_id is not set -- tenant context required for RLS-scoped query",
	}
}

// TestAFlushRefusedForAnUnsetTenantIsNotRetried is cleat#4919's follow-up. The
// tenant-unset refusal is a configuration refusal: no later attempt can receive
// a different answer, so retrying it only burns the window.
//
// WITHOUT the clause in errFlushRetryPointless this test reports 5 attempts and
// about 750ms at the default window -- here, the whole 5s window.
func TestAFlushRefusedForAnUnsetTenantIsNotRetried(t *testing.T) {
	attempts := 0
	start := time.Now()
	err := retryFlushUntilDeadline(context.Background(), 5*time.Second, "probe", func() error {
		attempts++
		return fmt.Errorf("flush event: %w", tenantUnsetRefusal())
	})
	elapsed := time.Since(start)
	t.Logf("attempts=%d elapsed=%v", attempts, elapsed)

	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "P0001" {
		t.Errorf("got %v, want the P0001 refusal surfaced unchanged", err)
	}
	if attempts != 1 {
		t.Errorf("a tenant-unset refusal was attempted %d times, want 1 -- retrying it can only fail again", attempts)
	}
	// Any backoff sleep is at least flushRetryBaseBackoff, so this measures that
	// no sleep happened; it is not a settle-sleep.
	if elapsed >= flushRetryBaseBackoff {
		t.Errorf("a tenant-unset refusal took %v to report, want under the base backoff %v", elapsed, flushRetryBaseBackoff)
	}

	// KNOWN-POSITIVE: without this, the assertions above are satisfied by a
	// retryFlushUntilDeadline that never retries anything.
	retried := 0
	_ = retryFlushUntilDeadline(context.Background(), 200*time.Millisecond, "probe", func() error {
		retried++
		return errors.New("connection reset by peer")
	})
	if retried < 2 {
		t.Fatalf("UNMEASURED: a retryable error was attempted %d times, so this test cannot "+
			"distinguish 'the refusal is exempt' from 'nothing is ever retried'", retried)
	}
}

// TestOnlyTheTenantUnsetRefusalIsExemptFromFlushRetry pins the predicate's
// narrowness: each row is an error that resembles the refusal in ONE respect
// and must still be retried.
func TestOnlyTheTenantUnsetRefusalIsExemptFromFlushRetry(t *testing.T) {
	full := tenantUnsetRefusal().Message
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"an unrelated P0001", fmt.Errorf("flush event: %w", &pq.Error{Code: "P0001", Message: "some other application raise"})},
		{"the tenant text under another code", &pq.Error{Code: "XX000", Message: full}},
		{"the tenant text in a non-pq error", errors.New("pq: " + full)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			_ = retryFlushUntilDeadline(context.Background(), 200*time.Millisecond, "probe", func() error {
				attempts++
				return tc.err
			})
			t.Logf("attempts=%d", attempts)
			if attempts < 2 {
				t.Errorf("attempted %d times, want at least 2 -- this error is not the tenant-unset refusal and must still be retried", attempts)
			}
		})
	}
}

// TestTheOtherFlushRetryExemptionsAreUnchanged covers the quota and deadline
// clauses of errFlushRetryPointless, which the fence and cancel tests above do
// not reach. Each returns before the first sleep.
func TestTheOtherFlushRetryExemptionsAreUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"quota", fmt.Errorf("flush event: %w", ErrEventQuotaExceeded)},
		{"deadline", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			_ = retryFlushUntilDeadline(context.Background(), 5*time.Second, "probe", func() error {
				attempts++
				return tc.err
			})
			if attempts != 1 {
				t.Errorf("attempted %d times, want 1", attempts)
			}
		})
	}
}

// TestTheFlushRetryTenantMessageIsTheTextTheMigrationRaises ties
// tenantUnsetMessage, and the test helper's literal, to what the database
// raises. Without it every other test here is built from a copy of the text and
// stays green when the migration is reworded and the predicate silently stops
// matching.
//
// It reads ../migrations statically and Fatalf's rather than skips. It must not
// strip "--" comments: the message itself contains "--".
//
// CACHE CAVEAT: go test caches on files opened inside the package directory, so
// a change to ../migrations does not invalidate a cached local pass. Use
// -count=1. CI passes -count=1 to every matrix package.
func TestTheFlushRetryTenantMessageIsTheTextTheMigrationRaises(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "migrations", "postgres", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("UNMEASURED: no postgres migrations found (err=%v, files=%d)", err, len(files))
	}
	sort.Strings(files)

	def := regexp.MustCompile(`(?ms)^CREATE (?:OR REPLACE )?FUNCTION cleat\.assert_tenant_set\(\).*?\$\$(.*?)\$\$`)
	loose := regexp.MustCompile(`(?mi)^\s*CREATE\b[^;]*?FUNCTION\s+cleat\.assert_tenant_set`)
	var file, body string
	strict, looseCount := 0, 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("UNMEASURED: reading %s: %v", f, err)
		}
		if m := def.FindStringSubmatch(string(raw)); m != nil {
			file, body = f, m[1] // the highest-numbered definition is authoritative
			strict += len(def.FindAllStringIndex(string(raw), -1))
		}
		looseCount += len(loose.FindAllStringIndex(string(raw), -1))
	}
	if strict == 0 {
		t.Fatalf("UNMEASURED: no migration defines cleat.assert_tenant_set()")
	}
	// A second, deliberately looser reading: any CREATE ... FUNCTION mention. A
	// definition in a form the strict pattern does not parse (another
	// dollar-quote tag, say) would be missed by it and leave this test comparing
	// against an older text. GRANTs are not definitions and are not counted.
	if looseCount > strict {
		t.Fatalf("UNMEASURED: %d CREATE FUNCTION mentions of cleat.assert_tenant_set but only %d definitions parsed; "+
			"a redefinition is in a form this test does not read", looseCount, strict)
	}

	raises := regexp.MustCompile(`RAISE EXCEPTION '([^']*)'`).FindAllStringSubmatch(body, -1)
	if len(raises) != 1 {
		t.Fatalf("UNMEASURED: %s: want exactly one RAISE EXCEPTION in assert_tenant_set, found %d", file, len(raises))
	}
	raised := raises[0][1]
	t.Logf("%s raises %q", file, raised)

	if !strings.HasPrefix(raised, tenantUnsetMessage) {
		t.Errorf("%s raises %q, which does not start with tenantUnsetMessage %q: "+
			"the flush retries this refusal to the deadline again", file, raised, tenantUnsetMessage)
	}
	if want := tenantUnsetRefusal().Message; raised != want {
		t.Errorf("%s raises %q but the test literal in tenantUnsetRefusal() is %q; "+
			"update the literal so the tests keep mirroring the real message "+
			"(the predicate itself only needs the prefix)", file, raised, want)
	}
}
