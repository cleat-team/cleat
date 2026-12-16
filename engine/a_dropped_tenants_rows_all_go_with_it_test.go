package engine

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	// Registers kafka-connect, so declaredTenantScopedPluginTables can recognise
	// public.kafka_config on a half-migrated database (cleat#4251).
	_ "github.com/cleat-team/cleat/plugins/kafkaconnect"
)

// admin.drop_tenant deletes from a list of table names, and the list has
// drifted three times: tenant_settings (missing for "twenty migrations", per
// cmd/cleatctl/droptenant.go's own comment), workflow_defs (cleat#1201), and
// workflow_memory_{stats,samples} (cleat#1644, which this file is the durable
// half of).
//
// migration 056 named the structural reason, about a different guard:
//
//	so it answers "is every statement against a KNOWN tenant-scoped table
//	scoped?" and cannot answer "is every table that should be tenant-scoped
//	actually one?"
//
// admin.drop_tenant has that blind spot with the roles reversed. A test
// written from the same list as the function cannot see what both of them
// missed -- which is why the universe below is read from
// information_schema.columns and not from anything in this repository.
//
// THE SEED MAP IS THE RATCHET, and it matters more than the emptiness check.
// "Zero rows afterwards" is satisfied by a table that was never seeded, which
// is how cleat#1265 came to publish "4 of 4 clean" off a run where two of six
// seeds had failed. So every member of the universe must be seeded here, and a
// member with no seed fails NAMING ITSELF -- so the next migration to add a
// tenant_id column cannot land without someone deciding what drop_tenant does
// with it.

// tenantOwnedTablesSQL is the universe: every table carrying a tenant_id
// column, in the two schemas a single install owns.
//
// RESTRICTED TO public AND admin, deliberately. Per-tenant `tenant_<uuid>`
// schemas (001_schema.sql) also contain tables with a tenant_id column, and
// they belong to OTHER tenants -- two were present on the database this was
// written against. admin.drop_tenant removes the dropped tenant's own schema
// with DROP SCHEMA ... CASCADE and must not touch anyone else's, so sweeping
// them here would assert the opposite of what the function should do.
//
// 'public' rather than the --schema value because that is what this test drops
// from; see the p_schema argument below.
//
// EXCLUDES a table registered in admin.plugin_tables with tenant_scoped =
// true, and that exclusion is load-bearing rather than cosmetic -- cleat#2959.
// This test's own setup (testutil.SetupFullSchema + apply032DropTenantMigration)
// never runs a plugin's migrations, so whether e.g. plugins/tenantquota's
// tenant_quota exists here at all depends entirely on whether something ELSE
// has run plugin.RunMigrations against this physical database before this
// test did -- a fresh `createdb` passes, a long-lived shared database that
// cmd/cleat-worker or a plugin-harness test has booted against does not, with
// no code change between the two. That is the identical "a census of a
// growing population is guaranteed to be wrong" class CLAUDE.md names, with
// the population being whichever plugins happened to run first.
//
// The exclusion does not weaken the ratchet: admin.drop_tenant's own body
// (migrations/postgres/001_schema.sql) deletes from every table
// `admin.plugin_tables` names with tenant_scoped, generically, by schema- and
// table-qualified name -- and that generic mechanism is independently proven,
// for an arbitrary plugin table, by TestRunMigrationsRegistersATenantScopedTable
// and TestDropTenantDeletesAPluginsTenantRows two files over. A plugin table
// that IS correctly registered is therefore already covered by a test whose
// pass/fail does not depend on which other plugins happen to be loaded. A
// plugin table that carries tenant_id but was NOT registered TenantScoped
// (the exact #1289 class of bug) is NOT excluded by this clause -- it has no
// admin.plugin_tables row to match, so it still surfaces here and still
// forces the same decision this ratchet has always forced.
const tenantOwnedTablesSQL = `
	SELECT c.table_schema, c.table_name
	FROM information_schema.columns c
	WHERE c.column_name = 'tenant_id'
	  AND c.table_schema IN ('public', 'admin')
	  AND NOT EXISTS (
	        SELECT 1 FROM admin.plugin_tables pt
	        WHERE pt.tenant_scoped
	          AND pt.schema_name = c.table_schema
	          AND pt.table_name = c.table_name
	      )
	ORDER BY c.table_schema, c.table_name`

// tenantOwnedTables reads the universe from the live catalogue.
func tenantOwnedTables(t *testing.T, ctx context.Context, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, tenantOwnedTablesSQL)
	if err != nil {
		t.Fatalf("enumerate tenant-owned tables: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var schema, name string
		if err := rows.Scan(&schema, &name); err != nil {
			t.Fatalf("scan tenant-owned table: %v", err)
		}
		out = append(out, schema+"."+name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("enumerate tenant-owned tables: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no table in public or admin carries a tenant_id column, so every count " +
			"below would be zero for a reason that has nothing to do with drop_tenant")
	}

	// A PARTITION IS NOT A SEPARATE TENANT-OWNED TABLE. event_history is
	// hash-partitioned into 64 children (cleat#2059), each inheriting the
	// tenant_id column, so information_schema -- which lists partitions as
	// tables -- grew this universe by 64 entries for one table. Measured
	// 2026-09-26 on the shipped baseline: 88 entries, of which 64 are
	// event_history's children.
	//
	// Left unfolded, the ratchet below demands a decision, 64 times, about
	// storage for a table it already accounts for: admin.drop_tenant deletes
	// through event_history, and deleting through a partitioned parent reaches
	// every partition exactly as it reaches every row. The failure mode is not
	// only noise -- whether the entries pass depends on the seeding order and
	// on what is already in the tables, which is how this appeared in a suite
	// run and passed in isolation on a fresh database.
	//
	// Folded only when the parent is in the universe too, so the rule is "a
	// partition of a tenant-owned table" rather than "a name ending in
	// _p<digits>". partitionChildRe is shared with the tenant-coverage check,
	// which needs the same distinction, so the two cannot drift apart.
	owned := make(map[string]bool, len(out))
	for _, n := range out {
		owned[n] = true
	}
	kept := out[:0]
	for _, n := range out {
		dot := strings.LastIndex(n, ".")
		schema, name := n[:dot], n[dot+1:]
		if parent := partitionChildRe.ReplaceAllString(name, "$1"); parent != name &&
			owned[schema+"."+parent] {
			continue
		}
		kept = append(kept, n)
	}
	out = kept

	sort.Strings(out)
	return out
}

// seededByDropTenantFixture names the tables dropTenantFixture already seeds,
// including the two behind its withAPIKey and withRole switches, both of which
// this test passes true.
//
// A list rather than an inspection because dropTenantFixture is Go: there is
// nothing to read it out of. It is checked, not trusted -- every name here is
// asserted non-empty before the drop, so a fixture that stops seeding one of
// them fails the precondition rather than quietly weakening the test.
var seededByDropTenantFixture = []string{
	"admin.tenant_api_keys",
	"admin.tenant_roles",
	"admin.tenants",
	"public.concurrency_keys",
	"public.event_history",
	"public.idempotency_keys",
	"public.queue_holders",
	"public.workflow_defs",
	"public.workflow_instances",
	"public.workflow_leases",
	"public.workflow_payloads",
	"public.workflow_promises",
	"public.workflow_routing",
	"public.workflow_schedules",
	"public.workflow_signals",
	"public.workflow_state_sort",
	"public.workflow_tags",
	"public.workflow_update_requests",
}

// seedRemainingTenantTables covers the universe members dropTenantFixture does
// not: the five that reach a tenant by ON DELETE CASCADE from admin.tenants,
// and the two from cleat#1644 that reach it by nothing at all.
//
// The cascade ones are seeded even though no DELETE in admin.drop_tenant names
// them. That is the point: "the row went away" is the property under test, and
// whether a DELETE or a foreign key removed it is not something an operator
// distinguishes -- the same reasoning droptenant.go gives for listing them in
// its preview.
func seedRemainingTenantTables(t *testing.T, ctx context.Context, db *sql.DB, tenant, tag string) []string {
	t.Helper()
	seeds := []struct {
		table string
		stmt  string
		args  []any
	}{
		{"public.workflow_retention_sweeps", `INSERT INTO workflow_retention_sweeps (tenant_id, arm, cutoff, swept_at) VALUES ($1, 'events', now(), now()) ON CONFLICT DO NOTHING`, []any{tenant}},
		{"public.tenant_settings",
			`INSERT INTO tenant_settings (tenant_id) VALUES ($1) ON CONFLICT DO NOTHING`,
			[]any{tenant}},
		{"public.tenant_domains",
			`INSERT INTO tenant_domains (hostname, tenant_id) VALUES ($1, $2)`,
			[]any{"host-" + tag + ".example.test", tenant}},
		// cleat#2230. ON DELETE CASCADE from admin.tenants, like tenant_domains
		// above -- droptenant.go lists it in its preview for the same reason,
		// but the actual removal is the foreign key, not a DELETE admin.drop_tenant
		// names. team_id must satisfy ck_slack_workspace_team_id_shape (leading
		// T/E, uppercase alphanumeric only), hence the upper-cased tag.
		{"public.slack_workspace",
			`INSERT INTO slack_workspace (team_id, tenant_id) VALUES ($1, $2)`,
			[]any{"T" + strings.ToUpper(tag), tenant}},
		{"public.tenant_secrets",
			`INSERT INTO tenant_secrets (tenant_id, name, ciphertext) VALUES ($1, $2, $3)`,
			[]any{tenant, "secret-" + tag, []byte("ciphertext-" + tag)}},
		{"admin.tenant_egress_allow",
			`INSERT INTO admin.tenant_egress_allow (tenant_id, host) VALUES ($1, $2)`,
			[]any{tenant, "egress-" + tag + ".example.test"}},
		// cleat#4515 S4. ON DELETE CASCADE from admin.tenants, like the egress
		// allowlist above a dropped tenant's service grants go with it.
		{"admin.tenant_service_grants",
			`INSERT INTO admin.tenant_service_grants (tenant_id, service) VALUES ($1, $2)`,
			[]any{tenant, "grantsvc-" + tag}},
		// cleat#1116. ON DELETE CASCADE from admin.tenants, like tenant_settings
		// and tenant_domains above -- droptenant.go lists it in its preview for
		// the same reason.
		{"public.queues",
			`INSERT INTO queues (tenant_id, name, concurrency_limit) VALUES ($1, $2, 3)`,
			[]any{tenant, "queue-" + tag}},
		// cleat#1918. ON DELETE CASCADE from admin.tenants directly (not
		// chained through workflow_instances the way queue_holders is -- see
		// migration 097's header), so like queues above it reaches the
		// tenant by a foreign key no DELETE in admin.drop_tenant names.
		{"public.queue_rate_tokens",
			`INSERT INTO queue_rate_tokens (tenant_id, queue_name, workflow_id, expires_at)
			 VALUES ($1, $2, $3, now() + interval '1 hour')`,
			[]any{tenant, "queue-" + tag, "wf-" + tag}},
		// cleat#1644. Neither has a foreign key to anything, so neither
		// cascaded, and neither was named by any DELETE.
		{"public.workflow_memory_stats",
			`INSERT INTO workflow_memory_stats (tenant_id, def_name, mean_bytes, sample_count)
			 VALUES ($1, $2, 1048576, 1)`,
			[]any{tenant, "memprofile-" + tag}},
		// cleat#3540. No foreign key to anything (the bundle is named, not
		// referenced), so nothing cascades to it; admin.drop_tenant names it.
		{"public.tenant_library_installs",
			`INSERT INTO tenant_library_installs (tenant_id, library, bundle_version)
			 VALUES ($1, $2, '1')`,
			[]any{tenant, "library-" + tag}},
		// cleat#4553. No foreign key, so nothing cascades; admin.drop_tenant names them.
		{"public.workflow_changes",
			`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind)
			 VALUES ($1, $2, $3, 1, 'created')`,
			[]any{tenant, "feed-" + tag, "run-" + tag}},
		{"public.workflow_change_heads",
			`INSERT INTO workflow_change_heads (tenant_id, run_id) VALUES ($1, $2)`,
			[]any{tenant, "run-" + tag}},
		{"public.workflow_change_marks",
			`INSERT INTO workflow_change_marks (tenant_id, low_water_xid, low_water_seq)
			 VALUES ($1, '1'::xid8, 0)`,
			[]any{tenant}},
		{"public.workflow_memory_samples",
			`INSERT INTO workflow_memory_samples (tenant_id, def_name, sample_bytes)
			 VALUES ($1, $2, 1048576)`,
			[]any{tenant, "memprofile-" + tag}},
	}
	var names []string
	for _, s := range seeds {
		if _, err := db.ExecContext(ctx, s.stmt, s.args...); err != nil {
			t.Fatalf("seed %s(%s): %v", s.table, tag, err)
		}
		names = append(names, s.table)
	}
	return names
}

func countTenantRowsIn(t *testing.T, ctx context.Context, db *sql.DB, table, tenant string) int {
	t.Helper()
	var n int
	// The name comes from information_schema, not from a request. Quoted so a
	// table needing quotes is a quoted identifier rather than a syntax error.
	schema, name := splitQualified(table)
	stmt := fmt.Sprintf(`SELECT count(*) FROM %s.%s WHERE tenant_id = $1`,
		quoteIdentPG(schema), quoteIdentPG(name))
	if err := db.QueryRowContext(ctx, stmt, tenant).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func splitQualified(qualified string) (string, string) {
	for i := 0; i < len(qualified); i++ {
		if qualified[i] == '.' {
			return qualified[:i], qualified[i+1:]
		}
	}
	return "public", qualified
}

func quoteIdentPG(ident string) string {
	out := make([]byte, 0, len(ident)+2)
	out = append(out, '"')
	for i := 0; i < len(ident); i++ {
		if ident[i] == '"' {
			out = append(out, '"')
		}
		out = append(out, ident[i])
	}
	return string(append(out, '"'))
}

// declaredTenantScopedPluginTables maps a lower-cased plugin table name to the
// "<plugin-name> v<N>" entries whose Migration.TenantScoped declares it. It reads
// the registered plugins' Go declarations -- the same field plugin.RunMigrations
// turns into an admin.plugin_tables row -- so it describes what the registry
// SHOULD hold, independent of what a given database holds.
//
// It records DECLARATIONS, not a plugin's final intent: a later migration that
// un-scopes a table with raw SQL (plugins/scheduledbackup v4 sets backup_config
// and backup_history to tenant_scoped = false and drops their tenant_id) still
// leaves the earlier entry here. That is harmless while such a migration also
// drops the column, because the table then leaves the ratchet's universe.
//
// The key is the BARE table name; the schema is discarded. That is safe only
// while no core table in public or admin shares a bare name with a declared
// plugin table (cleat#4251 measured the intersection empty), and
// plugin/no_two_plugins_declare_the_same_table_test.go only keeps plugins from
// colliding with each other. A core table that ever took such a name would be
// told "half-migrated plugin table" instead of "new table, decide what
// drop_tenant does" -- still fatal, but with the wrong words.
func declaredTenantScopedPluginTables(t *testing.T) map[string][]string {
	t.Helper()
	plugins, err := plugin.Discover()
	if err != nil {
		t.Fatalf("plugin.Discover (only reached because a tenant-owned table is unseeded; "+
			"see the ratchet in TestEveryTenantOwnedTableIsEmptiedByDropTenant): %v", err)
	}
	out := map[string][]string{}
	for _, lp := range plugins {
		hm, ok := lp.Plugin.(plugin.HasMigrations)
		if !ok {
			continue
		}
		name := lp.Plugin.Info().Name
		for _, m := range hm.Migrations() {
			for _, table := range m.TenantScoped {
				key := strings.ToLower(table)
				out[key] = append(out[key], fmt.Sprintf("%s v%d", name, m.Version))
			}
		}
	}
	return out
}

// newTenantOwnedTableMessage is the ratchet's message for a table nobody
// declares. Moved, not edited, from the t.Fatalf it used to be (cleat#4251);
// TestARatchetFailureOnAnUndeclaredTableKeepsItsMessage holds it equal to a
// hand-written copy of the original.
const newTenantOwnedTableMessage = "%v carries a tenant_id column and is not seeded by this test.\n\n" +
	"That is a new tenant-owned table, and it needs a decision before it can land:\n" +
	"  * drop_tenant should delete it -- add it to the core array in a new migration " +
	"that redefines the function, and seed it in seedRemainingTenantTables;\n" +
	"  * it already reaches the tenant by ON DELETE CASCADE from admin.tenants -- seed " +
	"it here anyway, as tenant_settings and three others are, because the property " +
	"under test is that the row went away and not which mechanism removed it;\n" +
	"  * it is genuinely NOT tenant-owned despite the column -- say so here, in a " +
	"named exemption with the reason, the way plugin_defs is excluded in " +
	"admin.drop_tenant's own comment. There are none today, which is why there is no " +
	"exemption list to add to yet; write one.\n\n" +
	"What is not an option is leaving it out: a table that is never seeded counts " +
	"zero after the drop whether or not anything deleted it, so the assertion below " +
	"would pass it silently."

// halfMigratedPluginTableMessage is the paragraph for a table a registered
// plugin declares TenantScoped but admin.plugin_tables has no such row for.
// %[1]s is the table's schema-qualified name, %[2]s the declaring entries.
const halfMigratedPluginTableMessage = "%[1]s carries a tenant_id column and is declared TenantScoped by %[2]s, but\n" +
	"admin.plugin_tables has no row with tenant_scoped = true for it, so admin.drop_tenant never deletes from it.\n\n" +
	"That is NOT a new tenant-owned table. The likely cause (cleat#4251) is a long-lived database that applied\n" +
	"the plugin's earlier migrations but not %[2]s, the one that writes that row; this test does not\n" +
	"read plugin_migrations to confirm it. The repair is to the DATABASE, not to this test or to a migration:\n" +
	"  * recreate the database -- on a fresh one this table exists only if something runs the plugin's\n" +
	"    migrations (this test's own setup does not), and plugin.RunMigrations then applies them in order and\n" +
	"    writes the row, so either way the half-migrated state is gone;\n" +
	"  * or, if %[2]s is NOT yet recorded in plugin_migrations, run the plugin's migrations against it\n" +
	"    (plugin.RunMigrations, which cleat-worker runs at startup), which apply it and write the row. If it IS\n" +
	"    recorded, that does nothing: RunMigrations skips a recorded version and writes the row only for a version\n" +
	"    it runs, so a database that records it without the row disagrees with itself -- recreate it.\n" +
	"Do not exempt it here: an exemption would make this test pass silently on a database where dropping a\n" +
	"tenant leaves that tenant's rows in %[1]s. Seeding it here is not a repair either: the row\n" +
	"would survive the drop, and this test would fail further down, naming %[1]s as a table whose\n" +
	"rows the drop left behind."

// ratchetFailure decides THE RATCHET: it returns the Fatal text for every
// universe table not in seeded, or "" when every one is seeded. declared is
// called only when something is unseeded, so a green run does not instantiate
// every registered plugin, and a plugin.Discover error can only be reported
// alongside an unseeded table.
//
// A table a registered plugin declares TenantScoped is NOT new: on a long-lived
// database it is likely a plugin table whose registering migration never ran
// (cleat#4251, kafka_config) -- this function does not read plugin_migrations
// to confirm that -- and the message names the repair. A plugin that is not
// registered in this test binary cannot be recognised, so its table reads as
// new, as before cleat#4251: still fatal, and the fix there is to register the
// plugin (assertEveryPluginPackageIsRegistered enforces that for every
// plugins/* package that creates a table).
//
// Neither verdict seeds or excludes anything: the ratchet stays red, and only
// the words differ. Paragraphs for half-migrated tables come first, in universe
// order, then the new-table message for the rest, separated by one blank line.
func ratchetFailure(universe []string, seeded map[string]bool, declared func() map[string][]string) string {
	var unseeded []string
	for _, table := range universe {
		if !seeded[table] {
			unseeded = append(unseeded, table)
		}
	}
	if len(unseeded) == 0 {
		return ""
	}

	d := declared()
	var genuinelyNew, paragraphs []string
	for _, table := range unseeded {
		_, bare, _ := strings.Cut(table, ".")
		if by := d[strings.ToLower(bare)]; len(by) > 0 {
			paragraphs = append(paragraphs,
				fmt.Sprintf(halfMigratedPluginTableMessage, table, strings.Join(by, ", ")))
			continue
		}
		genuinelyNew = append(genuinelyNew, table)
	}
	if len(genuinelyNew) > 0 {
		paragraphs = append(paragraphs, fmt.Sprintf(newTenantOwnedTableMessage, genuinelyNew))
	}
	return strings.Join(paragraphs, "\n\n")
}

// TestEveryTenantOwnedTableIsEmptiedByDropTenant is the durable half of
// cleat#1644: it asserts the property the three drifts each violated, rather
// than the two table names the latest one happened to be about.
func TestEveryTenantOwnedTableIsEmptiedByDropTenant(t *testing.T) {
	adminDB := testutil.TestDB(t, testutil.DialectPostgres)
	defer adminDB.Close()
	testutil.SetupFullSchema(t, adminDB, testutil.DialectPostgres)
	apply032DropTenantMigration(t, adminDB)
	testutil.CleanupPostgresTestData(t, adminDB)
	defer testutil.CleanupPostgresTestData(t, adminDB)

	ctx := context.Background()
	const (
		victim    = "01d01644-0000-4000-8000-0000000016a4"
		bystander = "01d01644-0000-4000-8000-0000000016b4"
	)
	// cleat#4553. Cleaned BEFORE seeding as well as after: a run killed after seeding leaves a
	// fixed-UUID workflow_change_marks row (keyed on tenant_id alone) that would fail this seed on
	// its primary key, and the shared cleanup list does not name the feed tables.
	cleanupDropTenantExtras(t, ctx, adminDB, victim)
	cleanupDropTenantExtras(t, ctx, adminDB, bystander)
	defer cleanupDropTenantExtras(t, ctx, adminDB, victim)
	defer cleanupDropTenantExtras(t, ctx, adminDB, bystander)

	universe := tenantOwnedTables(t, ctx, adminDB)

	seeded := map[string]bool{}
	for _, tn := range []struct{ id, tag string }{{victim, "v1644"}, {bystander, "b1644"}} {
		defName := "drop-tenant-all-def-" + tn.tag
		// workflow_instances_def_fkey carries tenant_id since D7
		// (IMPROVEMENT-PLAN 3.77), so the definition is deployed for the
		// tenant whose instances the fixture seeds.
		deployDefForTenants(t, adminDB, defName, 1, tn.id)
		// Both switches true: this test needs admin.tenant_api_keys and
		// admin.tenant_roles populated, which are two members of the universe.
		dropTenantFixture(t, ctx, adminDB, tn.id, defName, tn.tag, true, true)
		for _, name := range seededByDropTenantFixture {
			seeded[name] = true
		}
		for _, name := range seedRemainingTenantTables(t, ctx, adminDB, tn.id, tn.tag) {
			seeded[name] = true
		}
	}

	// THE RATCHET. A tenant-owned table with no seed here would answer zero
	// after the drop whether or not admin.drop_tenant reaches it, so the
	// emptiness check below would pass it silently -- which is exactly how
	// workflow_memory_{stats,samples} went unnoticed from 056 to cleat#1644.
	//
	// cleat#4251: on a long-lived database a plugin table whose registering
	// migration never ran is unseeded too, and ratchetFailure names that repair
	// instead of calling it new. It is still a failure either way.
	if msg := ratchetFailure(universe, seeded, func() map[string][]string {
		return declaredTenantScopedPluginTables(t)
	}); msg != "" {
		t.Fatal(msg)
	}

	// Every seeded table genuinely holds a row for both tenants, checked before
	// anything is deleted. cleat#1265 published "4 of 4 clean" off a run where
	// two of six seeds had silently failed.
	for _, tn := range []struct{ id, label string }{{victim, "victim"}, {bystander, "bystander"}} {
		var empty []string
		for _, table := range universe {
			if countTenantRowsIn(t, ctx, adminDB, table, tn.id) == 0 {
				empty = append(empty, table)
			}
		}
		if len(empty) > 0 {
			t.Fatalf("PRECONDITION FAILED: the %s has no rows in %v before the drop. "+
				"A zero count afterwards would mean nothing for those tables", tn.label, empty)
		}
	}

	if _, err := adminDB.ExecContext(ctx,
		`SELECT admin.drop_tenant($1, 'public')`, victim); err != nil {
		t.Fatalf("admin.drop_tenant(victim): %v", err)
	}

	// Did it run at all? A function that silently did nothing leaves the same
	// surviving rows and reads as the same bug.
	if got := countTenantRowsIn(t, ctx, adminDB, "admin.tenants", victim); got != 0 {
		t.Fatalf("PRECONDITION FAILED: admin.drop_tenant left the victim's admin.tenants row "+
			"behind (count=%d), so it did not run to completion and every count below says "+
			"nothing", got)
	}

	var survived []string
	for _, table := range universe {
		if got := countTenantRowsIn(t, ctx, adminDB, table, victim); got != 0 {
			survived = append(survived, fmt.Sprintf("%s (%d rows)", table, got))
		}
	}
	if len(survived) > 0 {
		t.Errorf("admin.drop_tenant left the dropped tenant's rows in %v.\n\n"+
			"Every table listed carries a tenant_id column, so it holds rows owned by one "+
			"tenant. Either add it to the core array in a new migration that redefines "+
			"admin.drop_tenant, or establish an ON DELETE CASCADE from admin.tenants -- "+
			"the operator does not care which mechanism removed it, only that it is gone.",
			survived)
	}

	// The other direction, which is what stops a fix becoming "delete
	// everything". Counted over the whole universe rather than a sample,
	// because a DELETE that forgot its WHERE reaches every table equally.
	var collateral []string
	for _, table := range universe {
		if got := countTenantRowsIn(t, ctx, adminDB, table, bystander); got == 0 {
			collateral = append(collateral, table)
		}
	}
	if len(collateral) > 0 {
		t.Errorf("dropping one tenant emptied the bystander's rows in %v", collateral)
	}
}
