package kvstore

// Shared helpers for the dedup and write tests (cleat#4518 S3).

import (
	"context"
	"testing"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// dedupRetention is the sweep's retention as a Go duration, for tests that seed
// a row a day either side of the cutoff. It lives here, not beside
// dedupRetentionDays in background.go, because production has no consumer for
// it: the sweep's cutoff is a SQL-side interval expression, one arm per dialect
// (deleteExpiredDedupTokensSQL in queries.go), so a duration is only ever
// something a test needs. Derived from dedupRetentionDays so the owner's 30 days
// stays single-sourced.
const dedupRetention = dedupRetentionDays * 24 * time.Hour

// dedupCtx is the context a writing host call carries on the direct-call path:
// the tenant's session scope (plugin.ForTenant, which engine.beginTenantTx
// reads), the CallContext requireTenant reads, and the RunID/Step the dedup
// token is derived from.
//
// It must layer WithCallContext over callCtx rather than over
// context.Background(): a context built with WithCallContext alone carries the
// CallContext but not the tenant, so on PostgreSQL the first statement fails
// with "cleat.tenant_id is not set", which reads like a broken migration rather
// than a test-context mistake.
//
// workflowID is a parameter rather than left empty because the token hashes it
// too: a test that seeds a token for another tenant must use the SAME
// WorkflowID this context carries, or the seeded token is not the token the
// call computes and the assertion is about nothing.
func dedupCtx(tid uuid.UUID, workflowID, runID string, step int) context.Context {
	return plugin.WithCallContext(callCtx(tid), &plugin.CallContext{
		TenantID:   tid.String(),
		WorkflowID: workflowID,
		RunID:      runID,
		Step:       step,
	})
}

// countDedupTokenRows is how many kv_dedup rows one tenant has at one token.
// It goes through the adapter with plugin.ForTenant, like seedDialectKV: the
// raw *sql.DB would bypass the session context the policy reads.
func countDedupTokenRows(t *testing.T, p *Plugin, tid uuid.UUID, token string) int {
	t.Helper()
	var n int
	err := plugin.ScanRow(p.db.QueryRow(plugin.ForTenant(context.Background(), tid),
		`SELECT count(*) FROM kv_dedup WHERE tenant_id = $1 AND token = $2`, tid, token), &n)
	if err != nil {
		t.Fatalf("counting kv_dedup rows for token %s: %v", token, err)
	}
	return n
}

// cleanupDedupTenant deletes only this test's own dedup rows, under the tenant's
// own context. Never testutil.CleanupPostgresTestData: its DELETE is
// unqualified.
func cleanupDedupTenant(t *testing.T, p *Plugin, tid uuid.UUID) {
	t.Helper()
	if _, err := p.db.Exec(plugin.ForTenant(context.Background(), tid),
		`DELETE FROM kv_dedup WHERE tenant_id = $1`, tid); err != nil {
		t.Fatalf("cleaning up kv_dedup for %s: %v", tid, err)
	}
}
