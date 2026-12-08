package auditlog

// S3 (cleat#4543): a domain row written by record_event is scoped to its tenant, like every
// other row.
//
// This is the cross-tenant known-positive for the PRODUCER. It copies the shape of
// events_a_domain_read_is_scoped_to_its_tenant_test.go: a suite database of its own, the
// plugin's own migrations (so the policy under test is the one the runtime emits), and a
// connection as a role that cannot bypass row-level security. The write side is what this
// test's mutant moves: the READ side's scoping is the policy's, and S2's
// TestADomainReadIsScopedToItsTenant owns that mutant (dropping a SQL tenant_id predicate
// cannot red a PostgreSQL RLS read, so that mutant would be inert here).
//
// POSTGRESQL ONLY, because row-level security is the mechanism under test. So this test adds
// NO skip-ledger fragment: `testutil.SuiteTestDB` is PostgreSQL's, exactly as in S2's file.

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// TestADomainRowWrittenByRecordEventIsInvisibleToAnotherTenant is TASK's test (h).
func TestADomainRowWrittenByRecordEventIsInvisibleToAnotherTenant(t *testing.T) {
	su := testutil.SuiteTestDB(t, "auditlog")
	t.Cleanup(func() { su.Close() })
	testutil.SetupFullSchema(t, su, testutil.DialectPostgres)

	ctx := context.Background()
	dialect := plugin.DialectPostgres
	p := &Plugin{
		dialect: dialect,
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		config:  Config{RetentionDays: 90, DomainRetentionDays: 90},
	}
	const schema = "public"
	if err := plugin.RunMigrations(ctx, su, dialect, nil,
		[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}},
		plugin.WithSchema(schema)); err != nil {
		t.Fatalf("auditlog migrations: %v", err)
	}

	rls := testutil.OpenPostgresRLSTestDB(t, su)
	t.Cleanup(func() { rls.Close() })
	for _, g := range []string{
		`GRANT USAGE ON SCHEMA ` + schema + ` TO ` + testutil.PostgresRLSTestRole,
		`GRANT SELECT, INSERT, DELETE ON ` + schema + `.audit_events TO ` + testutil.PostgresRLSTestRole,
		`GRANT SELECT, INSERT, UPDATE ON ` + schema + `.audit_chain_heads TO ` + testutil.PostgresRLSTestRole,
	} {
		if _, err := su.ExecContext(ctx, g); err != nil {
			t.Fatalf("granting the RLS role access: %v\n  %s", err, g)
		}
	}
	p.db = &engine.SQLDBAdapter{DB: rls, Dialect: dialect}

	// Precondition: the RLS connection can resolve the table. If it cannot, every arm below
	// fails inside the plugin with 42P01, which reads as a finding about scoping.
	var visible bool
	if err := rls.QueryRowContext(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, schema+".audit_events").Scan(&visible); err != nil {
		t.Fatalf("asking the RLS connection whether it can see audit_events: %v", err)
	}
	if !visible {
		t.Fatal("UNMEASURED: the RLS-role connection cannot resolve audit_events, so this " +
			"test cannot observe the policy at all")
	}

	mine := uuid.MustParse("3f2b1c00-0000-4000-8000-0000000e0001")
	theirs := uuid.MustParse("7c8d9e00-0000-4000-8000-0000000e0002")
	// The SAME run id for both tenants: the only thing distinguishing their rows is the
	// tenant, so a predicate that lost the tenant would return both.
	const run = "run-shared"

	// Seed BOTH rows first, and assert each exists: a clean probe over empty tables proves
	// nothing, and "my read returns only my row" is satisfied by a table holding one row.
	if _, err := p.recordEvent(recordEventCallCtxWithRun(mine, "wf-mine", run, 0),
		RecordEventInput{EventType: "tenant.suspended"}); err != nil {
		t.Fatalf("recordEvent for my tenant: %v", err)
	}
	if _, err := p.recordEvent(recordEventCallCtxWithRun(theirs, "wf-theirs", run, 0),
		RecordEventInput{EventType: "tenant.suspended"}); err != nil {
		t.Fatalf("recordEvent for the other tenant: %v", err)
	}
	mineID := recordEventStepID(mine, "wf-mine", run, 0).String()
	theirsID := recordEventStepID(theirs, "wf-theirs", run, 0).String()

	code, got, body := readAs(t, p, mine, "/audit/events?run_id="+run)
	if code != 200 {
		t.Fatalf("my run_id read: %d %s", code, body)
	}
	if !checkExactlyOnce(t, "my run_id read", []string{mineID}, got) {
		t.Errorf("my run_id read returned %v", idsOf(got))
	}
	notIn(t, "my run_id read", got, map[string]string{theirsID: "the other tenant's domain row"})

	code, got, body = readAs(t, p, theirs, "/audit/events?run_id="+run)
	if code != 200 {
		t.Fatalf("their run_id read: %d %s", code, body)
	}
	checkExactlyOnce(t, "their run_id read", []string{theirsID}, got)
	notIn(t, "their run_id read", got, map[string]string{mineID: "my domain row"})
}
