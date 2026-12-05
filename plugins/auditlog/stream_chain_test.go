package auditlog

// S1's chain tests (cleat#4543): two streams of one tenant have two chains, two heads,
// two locks and two floors, and every statement reads only its own. In S1 no production
// code wrote a domain row, so these tests were the only callers of streamDomain; since S3
// record_event is a production caller. They append through the real path, which is why
// ensureHead and headsSeen are keyed on (tenant, stream).

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// appendStream appends one event to one chain through the plugin's own path.
func appendStream(t *testing.T, p *Plugin, tenant uuid.UUID, stream string, ts time.Time) {
	t.Helper()
	ev := chainEvent{
		tenantID: tenant, stream: stream, ts: ts,
		method: "GET", path: "/stream/" + stream, statusCode: 200,
		userID: "user-" + stream, ipAddress: "10.0.0.1", userAgent: "stream-test",
	}
	if err := p.appendChained(plugin.ForTenant(context.Background(), tenant), ev); err != nil {
		t.Fatalf("append to the %s stream: %v", stream, err)
	}
}

// verifyStream verifies one chain directly. The context MUST carry the tenant:
// verifyOnce does not set one (VerifyChain does), and an unmarked context raises P0001 on
// PostgreSQL or reads zero rows on SQL Server.
func verifyStream(t *testing.T, e *chainEnv, p *Plugin, tenant uuid.UUID, stream string) ChainReport {
	t.Helper()
	rep, err := verifyOnce(plugin.ForTenant(context.Background(), tenant), p.db, e.d.dialect, tenant, stream, VerifyOptions{})
	if err != nil {
		t.Fatalf("verify the %s stream: %v", stream, err)
	}
	return rep
}

// TestTheAccessChainVerifiesWithADomainChainBesideIt is "S1 alone is a no-op" made
// testable: two chains that number their rows independently must each verify alone.
func TestTheAccessChainVerifiesWithADomainChainBesideIt(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		now := time.Now().UTC().Truncate(time.Microsecond)
		for i := 0; i < 3; i++ {
			appendStream(t, p, tenant, streamAccess, now.Add(time.Duration(i)*time.Second))
			appendStream(t, p, tenant, streamDomain, now.Add(time.Duration(i)*time.Second))
		}

		for _, stream := range []string{streamAccess, streamDomain} {
			rep := verifyStream(t, e, p, tenant, stream)
			if !rep.OK() || rep.Checked != 3 || rep.HeadSeq != 3 || rep.FloorSeq != 0 || rep.Unchained != 0 {
				t.Errorf("the %s chain: %+v (break %+v), want ok with 3 checked and head 3", stream, rep, rep.Break)
			}
		}

		// Each chain's rows are its own: the seq numbers repeat across streams and the
		// hashes do not, so a statement missing its stream predicate cannot pass this.
		var accessRows, domainRows int
		e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND stream = 'access'`, []any{tenant}, &accessRows)
		e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND stream = 'domain'`, []any{tenant}, &domainRows)
		if accessRows != 3 || domainRows != 3 {
			t.Errorf("%d access rows and %d domain rows, want 3 and 3", accessRows, domainRows)
		}
	})
}

// TestRetentionPrunesOneStream pins that a sweep of the access chain cannot reach the
// domain chain -- whose rows carry the same seq numbers.
func TestRetentionPrunesOneStream(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		old := time.Now().UTC().Truncate(time.Microsecond).Add(-48 * time.Hour)
		fresh := time.Now().UTC().Truncate(time.Microsecond)

		// A three-row expired prefix in BOTH streams, then one live access row so the
		// pruned chain still has a row to verify and a floor to link to.
		for i := 0; i < 3; i++ {
			appendStream(t, p, tenant, streamAccess, old.Add(time.Duration(i)*time.Second))
			appendStream(t, p, tenant, streamDomain, old.Add(time.Duration(i)*time.Second))
		}
		appendStream(t, p, tenant, streamAccess, fresh)

		cutoff := time.Now().UTC().Add(-24 * time.Hour)
		n, err := p.retainTenant(context.Background(), tenant, cutoff, streamAccess)
		if err != nil {
			t.Fatalf("retainTenant: %v", err)
		}
		if n != 3 {
			t.Errorf("the sweep deleted %d rows, want 3 (the expired access prefix only)", n)
		}

		var accessRows, domainRows int
		e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND stream = 'access'`, []any{tenant}, &accessRows)
		e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND stream = 'domain'`, []any{tenant}, &domainRows)
		if accessRows != 1 {
			t.Errorf("%d access rows survive, want 1: the expired prefix was not pruned", accessRows)
		}
		if domainRows != 3 {
			t.Errorf("%d domain rows survive, want 3: the sweep reached the other stream", domainRows)
		}

		access := verifyStream(t, e, p, tenant, streamAccess)
		if !access.OK() || access.Checked != 1 || access.FloorSeq != 3 {
			t.Errorf("the pruned access chain: %+v (break %+v), want ok, 1 checked, floor 3", access, access.Break)
		}
		if domain := verifyStream(t, e, p, tenant, streamDomain); !domain.OK() || domain.Checked != 3 || domain.FloorSeq != 0 {
			t.Errorf("the untouched domain chain: %+v (break %+v), want ok, 3 checked, floor 0", domain, domain.Break)
		}
	})
}

// TestADomainHeadLockDoesNotBlockAnAccessAppend is the first MEASUREMENT of the design's
// hot-path claim (tenant-policy-audit-and-retention.md, its sections 4.6 and 10, which mark
// it UNMEASURED): a domain append takes the DOMAIN chain's head lock, so it cannot queue an
// HTTP append behind it. It measures that only -- not throughput, not latency under load.
func TestADomainHeadLockDoesNotBlockAnAccessAppend(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		now := time.Now().UTC().Truncate(time.Microsecond)

		// BOTH heads must exist before the lock is taken, and through this same plugin instance,
		// so appendChained's ensureHead is a cached no-op rather than an INSERT that could
		// itself wait on a lock. With only the domain head present, a lock that wrongly keys on
		// the tenant alone still grabs one row, the access head is created afterwards by
		// ensureHead, and the test measures nothing while reading green.
		appendStream(t, p, tenant, streamAccess, now)
		appendStream(t, p, tenant, streamDomain, now)

		// A second pool: the locking transaction must not share a connection with the append.
		db, err := sql.Open(e.d.driver, e.dsn)
		if err != nil {
			t.Fatal(err)
		}
		lockDB := &engine.SQLDBAdapter{DB: db, Dialect: e.d.dialect}
		t.Cleanup(func() { _ = db.Close() })
		ctx := plugin.ForTenant(context.Background(), tenant)
		tx, err := lockDB.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the locking transaction: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback() }) // the lock lives as long as the transaction

		var seq int64
		var hash string
		if err := plugin.ScanRow(tx.QueryRow(ctx, lockHeadSQL(e.d.dialect), tenant, streamDomain), &seq, &hash); err != nil {
			t.Fatalf("lock the domain head: %v", err)
		}
		if seq != 1 {
			t.Fatalf("the locked head is at seq %d, want 1: this is not the domain head", seq)
		}

		// The append is synchronous, so no goroutine is needed: if it blocks, this call blocks.
		ctxAppend, cancel := context.WithTimeout(plugin.ForTenant(context.Background(), tenant), 10*time.Second)
		defer cancel()
		if err := p.appendChained(ctxAppend, chainEvent{tenantID: tenant, stream: streamAccess,
			method: "GET", path: "/while-domain-is-locked", statusCode: 200}); err != nil {
			t.Fatalf("the access append did not complete while the domain head lock was held (10s): %v", err)
		}

		var accessSeq int64
		e.scan(tenant, `SELECT seq FROM audit_events WHERE tenant_id = $1 AND stream = 'access' AND path = '/while-domain-is-locked'`,
			[]any{tenant.String()}, &accessSeq)
		if accessSeq != 2 {
			t.Errorf("the new access row is at seq %d, want 2 (the access chain's second row)", accessSeq)
		}
	})
}

// TestEachStreamHasItsOwnHeadAndLock exercises the (tenant, stream) key of the head table
// and of the process's own headsSeen map.
func TestEachStreamHasItsOwnHeadAndLock(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin() // ONE instance: headsSeen is per process
		tenant := uuid.New()
		now := time.Now().UTC().Truncate(time.Microsecond)

		appendStream(t, p, tenant, streamAccess, now)
		if _, ok := p.headsSeen.Load(headKey{tenant, streamAccess}); !ok {
			t.Errorf("the access append did not record headsSeen[%s, %s]", tenant, streamAccess)
		}
		// A tenant-only key must not be what the map holds: the key is the chain.
		if _, ok := p.headsSeen.Load(tenant); ok {
			t.Errorf("headsSeen is keyed on the tenant alone after the access append")
		}

		appendStream(t, p, tenant, streamDomain, now)
		if _, ok := p.headsSeen.Load(headKey{tenant, streamDomain}); !ok {
			t.Errorf("the domain append did not record headsSeen[%s, %s]", tenant, streamDomain)
		}

		var heads int
		e.scan(tenant, `SELECT COUNT(*) FROM audit_chain_heads WHERE tenant_id = $1`, []any{tenant}, &heads)
		if heads != 2 {
			t.Errorf("%d head rows for the tenant, want 2 (one per stream)", heads)
		}

		for _, stream := range []string{streamAccess, streamDomain} {
			rep := verifyStream(t, e, p, tenant, stream)
			if !rep.OK() || rep.Checked != 1 || rep.HeadSeq != 1 {
				t.Errorf("the %s chain: %+v (break %+v), want ok with 1 checked", stream, rep, rep.Break)
			}
		}
	})
}
