package kvstore

// The dedup sweep: the background job that deletes expired kv_dedup rows
// (design row 8a, owner 2026-12-04: dedup rows are kept 30 days).
//
// Implementing Run is the whole wiring. plugin.HasBackground is asserted by
// cmd/cleat-worker/main.go and its loop is started by setup.go's
// startPluginBackground, so no cmd/cleat-worker change accompanies this file.
// The interface assertion below makes deleting Run a build error rather than a
// sweep that is silently never started.

import (
	"context"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

var _ plugin.HasBackground = (*Plugin)(nil)

// dedupSweepInterval is how often Run sweeps. A var, not a constant, for the
// reason eventstore's cleanupInterval gives: the test drives a real tick, and
// at an hour nothing in a test could make the loop fire, which would leave the
// AcrossAllTenants call in sweep covered by no test at all.
//
// An hour is this file's choice, not the owner's. It is well under the 30-day
// retention, so a row is swept within an hour of expiring and the table's
// growth is bounded by retention plus one interval.
var dedupSweepInterval = time.Hour

// dedupRetentionDays is the owner's value (row 8a, answered 2026-12-04): dedup
// rows are kept 30 days. It is the single source for the three SQL arms in
// queries.go, so a change cannot leave one behind.
//
// There is deliberately no Go time.Duration beside it any more. The sweep's
// cutoff is a SQL-side interval expression, one arm per dialect
// (deleteExpiredDedupTokensSQL in queries.go), so production has no consumer
// for a duration -- only the tests do, and they derive one from this constant
// in dedup_test_helpers_test.go. This const is read by production code; that
// derived duration is not, which is why it lives with the tests.
const dedupRetentionDays = 30

// Run sweeps expired dedup tokens on dedupSweepInterval and returns nil when
// ctx is done, in eventstore's shape.
func (p *Plugin) Run(ctx context.Context) error {
	if p.db == nil {
		p.logger.Warn("kvstore: no database, dedup sweep disabled")
		<-ctx.Done()
		return nil
	}

	ticker := time.NewTicker(dedupSweepInterval)
	defer ticker.Stop()

	p.logger.Info("kvstore: dedup sweep started", "interval", dedupSweepInterval)

	for {
		select {
		case <-ctx.Done():
			p.logger.Info("kvstore: dedup sweep stopped")
			return nil
		case <-ticker.C:
			start := time.Now()
			n, err := p.sweep(ctx)
			if err != nil {
				// Logged and the loop continues: a failed sweep is retried on the
				// next tick rather than stopping the job for the process lifetime.
				p.logger.Error("kvstore: dedup sweep failed", "error", err)
				continue
			}
			p.logger.Info("kvstore: dedup sweep completed",
				"deleted_tokens", n,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		}
	}
}

// sweep deletes every token older than dedupRetentionDays (30 days) across
// every tenant and returns how many rows it removed.
//
// THE CONTEXT IS MARKED HERE, not in Run. plugins/tenantlifecycle's sweep
// records why (cleat#2340): a direct sweep(ctx) call is the natural way to unit
// test the scan, and marking only in Run leaves that call running unscoped --
// which on SQL Server matches nothing and reports success, and on PostgreSQL is
// refused by the policy. Marking inside sweep makes every caller correct by
// construction, including Run.
//
// The PostgreSQL half of that failure is invisible on the ordinary test
// connection, which is a superuser and bypasses row-level security
// unconditionally; FORCE ROW LEVEL SECURITY binds the table's owner, not a
// superuser. It is observable only through testutil.OpenPostgresRLSTestDB,
// which is why the sweep's tests use that connection.
//
// THE CUTOFF IS A SQL-SIDE INTERVAL EXPRESSION, one arm per dialect
// (queries.go's deleteExpiredDedupTokensSQL), not a Go time bound. A bound
// time.Time reaches MySQL as a UTC wall-clock literal that MySQL reinterprets
// in the session's time zone, which shifts the effective age threshold by the
// session offset -- enough to sweep a token hours before its retention.
// Evaluating the interval in the session that holds the column makes the
// comparison session-consistent on every dialect; plugins/eventstore/queries.go
// uses the same shape for its retention.
//
// IN-FLIGHT TOKENS ARE SAFE BY CONSTRUCTION, not by a lock: created_at
// defaults at INSERT, so a token written now can never match a 30-day-old
// cutoff, and an uncommitted row is invisible to this statement on every
// dialect. Proving that with a held-open transaction on a second connection is
// UNMEASURED; the test that would settle it is: open a tx, insert a token,
// run sweep, assert the row survives, commit, run sweep again.
func (p *Plugin) sweep(ctx context.Context) (int64, error) {
	ctx = plugin.AcrossAllTenants(ctx,
		"kvstore dedup sweep: retention deletes expired dedup tokens by age across every tenant")
	return p.db.Exec(ctx, deleteExpiredDedupTokensSQL.For(p.dialect))
}
