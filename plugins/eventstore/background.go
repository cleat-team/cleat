package eventstore

import (
	"context"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

// cleanupInterval is how often Run sweeps expired events.
//
// A var rather than a literal so that the test which proves Run marks its own
// sweep can drive a real tick. At an hour, nothing in a test can make the loop
// fire, so the AcrossAllTenants call below would be covered by no test at all
// -- and it is the one line whose absence breaks the worker outright rather
// than degrading it. cleat#1512.
var cleanupInterval = time.Hour

// dedupRetentionDays is the owner's value (design row 8a, answered
// 2026-12-04): append dedup tokens are kept 30 days. It is the single source
// for the three SQL arms in queries.go, so a change cannot leave one behind.
//
// There is deliberately no Go time.Duration beside it: the sweep's cutoff is a
// SQL-side interval expression, one arm per dialect, so production has no
// consumer for a duration -- only the tests do, and they derive one from this
// constant in the test file.
const dedupRetentionDays = 30

// Run starts the periodic cleanup goroutine. It sweeps on cleanupInterval and
// respects context cancellation. Returns when ctx is done.
func (p *Plugin) Run(ctx context.Context) error {
	if p.db == nil {
		p.logger.Warn("eventstore: no database, cleanup disabled")
		<-ctx.Done()
		return nil
	}

	// THE SWEEP NAMES ITSELF CROSS-TENANT. cleat#1512. event_stream carries a
	// row-level policy from migration v2, and the policy calls
	// cleat.assert_tenant_set(), which RAISEs rather than filtering when no
	// tenant is in scope. Without this the loop does not degrade -- it fails
	// outright on its first statement after the migration lands.
	//
	// AcrossAllTenants rather than ForTenant, because there is no tenant to be
	// had: cleanup deletes by AGE across every stream, and a retention policy
	// that ran per-tenant would need a tenant it was never given. The
	// discrimination matters -- a writer that HAS a tenant and drops it on the
	// way to context.Background() wants ForTenant, and bypassing there compiles,
	// passes every test, and silently disables isolation on that path.
	//
	// Marked ONCE here rather than inside cleanup(), because every statement
	// reachable from this function is cross-tenant for the same reason. The
	// three handlers in routes.go are deliberately NOT marked: they run on
	// r.Context(), which carries the request's tenant. Nor is the poll loop
	// INSIDE handleSSE -- a 1s ticker in a for/select, which reads exactly like
	// a background loop and is not one. Its context is still the request's, so
	// marking it would widen every SSE read to every tenant.
	ctx = plugin.AcrossAllTenants(ctx,
		"eventstore cleanup: retention deletes events by age across every tenant's streams")

	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()

	p.logger.Info("eventstore: cleanup started", "interval", cleanupInterval)

	for {
		select {
		case <-ctx.Done():
			p.logger.Info("eventstore: cleanup stopped")
			return nil

		case <-ticker.C:
			start := time.Now()
			n := p.cleanup(ctx)
			// ONE statement, in its own function, not folded into cleanup: a
			// dedup token is not an event, and cleanup's own unmarked-context
			// behaviour is pinned by a test this must not disturb.
			d, derr := p.sweepDedupTokens(ctx)
			if derr != nil {
				p.logger.Error("eventstore: dedup sweep failed", "error", derr)
			}
			p.logger.Info("eventstore: work cycle completed",
				"plugin", p.Info().Name,
				"duration_ms", time.Since(start).Milliseconds(),
				"deleted_events", n,
				"deleted_dedup_tokens", d,
			)
		}
	}
}

// cleanup runs a single round of event stream housekeeping and returns the
// number of deleted events.
func (p *Plugin) cleanup(ctx context.Context) int64 {
	retentionDays := p.config.RetentionDays
	if retentionDays == 0 {
		retentionDays = 30 // default 30 days
	}
	if retentionDays < 0 {
		p.logger.Info("eventstore: cleanup skipped (retention disabled)")
		return 0
	}

	result, err := p.db.Exec(ctx, deleteEventsOlderThan.For(p.dialect),
		retentionDays,
	)
	if err != nil {
		p.logger.Error("eventstore: cleanup failed", "error", err)
		return 0
	}
	if result > 0 {
		p.logger.Info("eventstore: cleanup completed",
			"deleted_events", result,
			"retention_days", retentionDays,
		)
	}
	return result
}

// sweepDedupTokens deletes every append dedup token older than
// dedupRetentionDays across every tenant and returns how many rows it removed.
//
// THE CONTEXT IS MARKED HERE, not in Run. A direct sweepDedupTokens(ctx) call
// is the natural way to unit test the scan, and marking only in Run would leave
// that call unscoped -- on SQL Server it matches nothing and reports success,
// on PostgreSQL the policy refuses it. Marking inside the function makes every
// caller correct by construction, including Run. cleat#2340, and the same
// shape kvstore's sweep uses.
//
// The PostgreSQL half of that failure is invisible on the ordinary test
// connection, which is a superuser and bypasses row-level security
// unconditionally; it is observable only through testutil.OpenPostgresRLSTestDB,
// which is why the marking test uses that connection.
//
// In-flight tokens are safe by construction, not by a lock: created_at defaults
// at INSERT, so a token written now can never match a 30-day-old cutoff, and an
// uncommitted row is invisible to this statement on every dialect.
func (p *Plugin) sweepDedupTokens(ctx context.Context) (int64, error) {
	ctx = plugin.AcrossAllTenants(ctx,
		"eventstore dedup sweep: retention deletes expired append dedup tokens by age across every tenant")
	return p.db.Exec(ctx, deleteExpiredDedupTokensSQL.For(p.dialect))
}
