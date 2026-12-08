package auditlog

// S2 (cleat#4543): retention is per (tenant, stream), each chain with its own window,
// cutoff, head and floor. These tests sweep the whole database, so each gets a database of
// its own (forEachIsolatedChainDialect) rather than the shared one.
//
// Rows are aged AT APPEND (chainEvent.ts is settable and the hash covers the value as
// supplied). An UPDATE of a timestamp after the append would break the row's hash.

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestRetentionSweepsEachStreamWithItsOwnCutoff is TASK's test (a): after one sweep, an
// aged domain row is pruned and the access floor is where the access window put it, and
// neither window can explain the other's result.
//
// The fixture gives BOTH windows its own evidence: the access chain has a row only the
// 90-day window removes (at -100d), and the domain chain has one only the 1-day window
// removes (at -48h). A fixture where both streams aged the same rows would make "the
// domain arm swept the access chain" indistinguishable from the correct answer.
func TestRetentionSweepsEachStreamWithItsOwnCutoff(t *testing.T) {
	forEachIsolatedChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		p.config = Config{RetentionDays: 90, DomainRetentionDays: 1}
		now := time.Now().UTC().Truncate(time.Microsecond)
		p.now = func() time.Time { return now }

		tenant := uuid.New()
		ages := []time.Duration{-100 * 24 * time.Hour, -48 * time.Hour, 0}
		for _, age := range ages {
			appendStream(t, p, tenant, streamAccess, now.Add(age))
			appendStream(t, p, tenant, streamDomain, now.Add(age))
		}

		n, err := p.cleanupRetention(context.Background())
		if err != nil {
			t.Fatalf("cleanupRetention: %v", err)
		}
		if n != 3 {
			t.Errorf("the sweep deleted %d rows, want 3 (one access row and two domain rows)", n)
		}

		var accessRows, domainRows int
		e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND stream = 'access'`, []any{tenant}, &accessRows)
		e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1 AND stream = 'domain'`, []any{tenant}, &domainRows)
		if accessRows != 2 {
			t.Errorf("%d access rows survive, want 2: only the 90-day window removes one", accessRows)
		}
		if domainRows != 1 {
			t.Errorf("%d domain rows survive, want 1: the 1-day window removes two", domainRows)
		}

		var accessFloor, domainFloor int64
		e.scan(tenant, `SELECT floor_seq FROM audit_chain_heads WHERE tenant_id = $1 AND stream = 'access'`, []any{tenant}, &accessFloor)
		e.scan(tenant, `SELECT floor_seq FROM audit_chain_heads WHERE tenant_id = $1 AND stream = 'domain'`, []any{tenant}, &domainFloor)
		if accessFloor != 1 {
			t.Errorf("the access floor is %d, want 1", accessFloor)
		}
		if domainFloor != 2 {
			t.Errorf("the domain floor is %d, want 2", domainFloor)
		}

		// Each floor's own row is older than that chain's own window, so each verifies clean
		// against its own retention and no other.
		rep, err := VerifyChainStream(context.Background(), p.db, e.d.dialect, tenant, streamAccess,
			VerifyOptions{RetentionDays: p.retentionDaysFor(streamAccess), Now: p.now})
		if err != nil || !rep.OK() {
			t.Errorf("the swept access chain: %+v (break %+v, err %v), want ok", rep, rep.Break, err)
		}
		rep, err = VerifyChainStream(context.Background(), p.db, e.d.dialect, tenant, streamDomain,
			VerifyOptions{RetentionDays: p.retentionDaysFor(streamDomain), Now: p.now})
		if err != nil || !rep.OK() {
			t.Errorf("the swept domain chain: %+v (break %+v, err %v), want ok", rep, rep.Break, err)
		}
	})
}

// TestEachStreamVerifiesAgainstItsOwnRetention is TASK's test (b): a domain chain with a
// shorter window does not report BreakFloorUnexpired on an intact log.
func TestEachStreamVerifiesAgainstItsOwnRetention(t *testing.T) {
	forEachIsolatedChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		p.config = Config{RetentionDays: 90, DomainRetentionDays: 30}
		now := time.Now().UTC().Truncate(time.Microsecond)
		p.now = func() time.Time { return now }

		tenant := uuid.New()
		old := now.Add(-60 * 24 * time.Hour)
		for i := 0; i < 3; i++ {
			appendStream(t, p, tenant, streamAccess, old.Add(time.Duration(i)*time.Second))
			appendStream(t, p, tenant, streamDomain, old.Add(time.Duration(i)*time.Second))
		}
		appendStream(t, p, tenant, streamAccess, now)
		appendStream(t, p, tenant, streamDomain, now)

		if _, err := p.cleanupRetention(context.Background()); err != nil {
			t.Fatalf("cleanupRetention: %v", err)
		}

		access, err := VerifyChainStream(context.Background(), p.db, e.d.dialect, tenant, streamAccess,
			VerifyOptions{RetentionDays: p.retentionDaysFor(streamAccess), Now: p.now})
		if err != nil {
			t.Fatalf("verify access: %v", err)
		}
		if !access.OK() || access.FloorSeq != 0 || access.Checked != 4 {
			t.Errorf("the access chain: %+v (break %+v), want ok, floor 0, 4 checked", access, access.Break)
		}
		domain, err := VerifyChainStream(context.Background(), p.db, e.d.dialect, tenant, streamDomain,
			VerifyOptions{RetentionDays: p.retentionDaysFor(streamDomain), Now: p.now})
		if err != nil {
			t.Fatalf("verify domain: %v", err)
		}
		if !domain.OK() || domain.FloorSeq != 3 || domain.Checked != 1 {
			t.Errorf("the domain chain: %+v (break %+v), want ok, floor 3, 1 checked", domain, domain.Break)
		}
	})
}
