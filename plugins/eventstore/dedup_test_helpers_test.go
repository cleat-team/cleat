package eventstore

// Shared helpers for the host-function, dedup and sweep tests of cleat#4518 S4.

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// newTestPlugin runs this plugin's migrations against be (Version 5 included)
// and returns a Plugin wired to a tenant-aware adapter.
//
// Config{MaxEventSize: 1 << 20} is REQUIRED. Init is what supplies
// MaxEventSize (plugin.go), so a bare &Plugin{} carries 0 and append's
// `len(Event) > p.config.MaxEventSize` check would refuse every non-empty
// event as too_large. The merged kvstore helper sets MaxValueSize for the same
// reason.
func newTestPlugin(t *testing.T, be testutil.PluginTestBackend) *Plugin {
	t.Helper()
	pd := plugin.Dialect(string(be.Dialect))
	p := &Plugin{dialect: pd, logger: slog.Default(), config: Config{MaxEventSize: 1 << 20}}
	if err := plugin.RunMigrations(context.Background(), be.DB, pd, nil,
		[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}); err != nil {
		t.Fatalf("migrations on %s: %v", be.Name, err)
	}
	p.db = &engine.SQLDBAdapter{DB: be.DB, Dialect: pd}
	return p
}

// dedupCtx is the context a host call carries on the direct-call path: the
// tenant's session scope (plugin.ForTenant, which engine.beginTenantTx reads),
// the CallContext requireTenant reads, and the RunID/Step the dedup token is
// derived from.
//
// WithCallContext must layer over the tenant-marked context, not over
// context.Background(): on PostgreSQL the tenant-marked context is what the
// adapter reads to set cleat.tenant_id, and without it the first statement
// fails with "cleat.tenant_id is not set", which reads like a broken migration.
func dedupCtx(tid uuid.UUID, workflowID, runID string, step int) context.Context {
	return plugin.WithCallContext(plugin.ForTenant(context.Background(), tid), &plugin.CallContext{
		TenantID:   tid.String(),
		WorkflowID: workflowID,
		RunID:      runID,
		Step:       step,
	})
}

// tenantCtx is a context with the tenant scope and NO CallContext -- the shape
// a read-only helper needs, since only the tenant matters for a statement.
func tenantCtx(tid uuid.UUID) context.Context {
	return plugin.ForTenant(context.Background(), tid)
}

// seedESEvent writes one event row directly, under the tenant's own context.
// Every fixture statement against a tenant-scoped table goes through
// plugin.ForTenant for the same reason the kvstore helpers do: the raw pool
// carries no session context, and the policy reads it.
func seedESEvent(t *testing.T, p *Plugin, tid uuid.UUID, streamID string, seq int64, body string) {
	t.Helper()
	if _, err := p.db.Exec(tenantCtx(tid), insertEvent.For(p.dialect),
		tid, streamID, seq, body); err != nil {
		t.Fatalf("seeding event %d of %q: %v", seq, streamID, err)
	}
}

// countESEvents is how many event rows one tenant's stream has.
func countESEvents(t *testing.T, p *Plugin, tid uuid.UUID, streamID string) int {
	t.Helper()
	var n int
	if err := plugin.ScanRow(p.db.QueryRow(tenantCtx(tid),
		`SELECT count(*) FROM event_stream WHERE tenant_id = $1 AND stream_id = $2`,
		tid, streamID), &n); err != nil {
		t.Fatalf("counting events of %q: %v", streamID, err)
	}
	return n
}

// countESDedupRows is how many dedup token rows one tenant has.
func countESDedupRows(t *testing.T, p *Plugin, tid uuid.UUID) int {
	t.Helper()
	var n int
	if err := plugin.ScanRow(p.db.QueryRow(tenantCtx(tid),
		`SELECT count(*) FROM event_stream_dedup WHERE tenant_id = $1`, tid), &n); err != nil {
		t.Fatalf("counting dedup rows for %s: %v", tid, err)
	}
	return n
}

// headSequence is the stored event_stream_head value for one stream, or 0 when
// there is no row.
func headSequence(t *testing.T, p *Plugin, tid uuid.UUID, streamID string) int64 {
	t.Helper()
	var n int64
	if err := plugin.ScanRow(p.db.QueryRow(tenantCtx(tid),
		`SELECT head_sequence FROM event_stream_head WHERE tenant_id = $1 AND stream_id = $2`,
		tid, streamID), &n); err != nil {
		t.Fatalf("reading the head of %q: %v", streamID, err)
	}
	return n
}

// seedESDedupRow writes one token row with an explicit created_at, for the
// sweep's age assertions.
func seedESDedupRow(t *testing.T, p *Plugin, tid uuid.UUID, token string, created time.Time) {
	t.Helper()
	if _, err := p.db.Exec(tenantCtx(tid),
		`INSERT INTO event_stream_dedup (tenant_id, token, result, created_at) VALUES ($1, $2, $3, $4)`,
		tid, token, plugin.JSONColumn{Raw: []byte(`{"sequence":1}`)}, created); err != nil {
		t.Fatalf("seeding dedup row %s for %s: %v", token, tid, err)
	}
}

// cleanupESTenant deletes only this test's own rows, under the tenant's own
// context. Never testutil.CleanupPostgresTestData: its DELETE is unqualified.
func cleanupESTenant(t *testing.T, p *Plugin, tid uuid.UUID) {
	t.Helper()
	for _, stmt := range []string{
		`DELETE FROM event_stream_dedup WHERE tenant_id = $1`,
		`DELETE FROM event_stream_head WHERE tenant_id = $1`,
		`DELETE FROM event_stream WHERE tenant_id = $1`,
	} {
		if _, err := p.db.Exec(tenantCtx(tid), stmt, tid); err != nil {
			t.Fatalf("cleaning up %s for %s: %v", stmt, tid, err)
		}
	}
}

// dedupResult reads one token row's stored result. It is the value appendOnce
// writes with updateDedupResultSQL, which is what a re-execution replays.
func dedupResult(t *testing.T, p *Plugin, tid uuid.UUID, token string) []byte {
	t.Helper()
	var col plugin.JSONColumn
	if err := plugin.ScanRow(p.db.QueryRow(tenantCtx(tid),
		`SELECT result FROM event_stream_dedup WHERE tenant_id = $1 AND token = $2`,
		tid, token), &col); err != nil {
		t.Fatalf("reading the stored result of token %s: %v", token, err)
	}
	return col.Raw
}

// countESDedupToken is how many rows one tenant has at one token.
func countESDedupToken(t *testing.T, p *Plugin, tid uuid.UUID, token string) int {
	t.Helper()
	var n int
	if err := plugin.ScanRow(p.db.QueryRow(tenantCtx(tid),
		`SELECT count(*) FROM event_stream_dedup WHERE tenant_id = $1 AND token = $2`,
		tid, token), &n); err != nil {
		t.Fatalf("counting token %s for %s: %v", token, tid, err)
	}
	return n
}

// dedupRetention is the sweep's retention as a Go duration, for tests that seed
// a row a day either side of the cutoff. It lives here, not beside
// dedupRetentionDays in background.go, because production has no consumer for
// it: the sweep's cutoff is a SQL-side interval expression, one arm per
// dialect. Derived from dedupRetentionDays so the owner's 30 days stays
// single-sourced.
const dedupRetention = dedupRetentionDays * 24 * time.Hour
