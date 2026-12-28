package migration_test

import (
	"context"
	"sort"
	"testing"

	"github.com/cleat-team/cleat/migration"
)

// The objects in `admin` and `cleat` are shared by every pool in a database,
// so this list is a declaration and not an inventory. cleat#1375.
//
// `--schema` gives each worker pool its own tables and its own
// schema_migrations, but `admin` and `cleat` are FIXED names: one copy per
// database. So a migration that adds a function there adds it for every pool,
// and a pool upgrading rewrites behaviour another pool is executing.
// cleat#1363 settled the product side -- multi-pool is a future feature, one
// DATABASE per pool -- and this guard exists to keep the shared surface from
// growing silently while that stays true, because the set is what has to be
// made per-pool if multi-pool is ever built.
//
// THE SET, NOT THE COUNT. Between #1375 being filed and this test being
// written, the admin routines went from six to seven. A count going 6 -> 7
// says something moved and not which thing, and a guard that only reported a
// number would have been satisfied by a rename.
var (
	sharedTables = []string{
		// Migrations 010/008/009, cleat#2169's operator credential. Shared in
		// the strictest sense on
		// this list: an operator key authenticates the person who runs the
		// DEPLOYMENT, so there is no per-pool operator for a per-pool copy to
		// describe. A pool-local copy would mean a credential minted against one
		// pool is unknown to the next, and -- the direction that matters -- that
		// REVOKING it on one pool leaves it live on every other. That is the
		// cleat#1375 hazard accepted in exchange, and here it is the lesser one
		// by a wide margin.
		//
		// Table only: it carries no routine, and the migration that creates it is
		// the only one that ever touches its shape -- a later one would be the
		// rewrite-for-the-others case this comment is about.
		"admin.operator_api_keys",
		// Migration 091, cleat#1898. Shared for the same reason admin.tenants
		// is: an org groups tenants across the whole database, not per pool --
		// a per-pool copy would let two pools disagree about which org a
		// tenant belongs to, which is exactly the trust-boundary question
		// org_id exists to answer.
		"admin.orgs",
		"admin.plugin_tables",
		// Migration 008, cleat#3600. Shared for the reason admin.workers is: a worker
		// loads one plugin set for every tenant and pool it serves, so which plugin
		// NAMES have ever been registered is a fact about the deployment, and a
		// per-pool copy would let two pools disagree about whether a deploy may name a
		// plugin. Never deleted from, so unlike admin.workers a pool upgrading cannot
		// make it lose rows.
		"admin.registered_plugins",
		// Migration 028, cleat#4946. Which call.* capability ids any worker in the pool has
		// ever served is a deployment-wide fact: the deploy admission check asks it of every
		// worker's claim, and a per-pool copy would let two pools disagree about whether a
		// definition is admissible. Never deleted from, so unlike admin.workers a pool
		// upgrading cannot make it lose rows.
		"admin.registered_capabilities",
		"admin.schedule_coverage_marks",
		"admin.schedule_coverage_state",
		// Migration 008, cleat#3600. The record of each use of the plugin-dependency override.
		// Shared for the same reason: it describes a deploy, and a deploy is of the database.
		"admin.plugin_dep_overrides",
		// Migration 029, cleat#4946. The record of each use of the capability-admission
		// override, and shared for exactly the reason the plugin-dep override record above is:
		// it describes a deploy of the database, and the pool capability record it bypasses is
		// itself deployment-wide. A per-pool copy would let two pools disagree about what was
		// overridden and by whom.
		"admin.capability_admission_overrides",
		"admin.tenant_api_keys",
		"admin.tenant_roles",
		// 007_a_dropped_tenant_leaves_a_tombstone.sql, cleat#3552 (B3b-2). Shared for the same reason
		// admin.tenants is, and more strongly: it is the record that a tenant id was dropped, and the
		// thing it exists to refuse -- creating a tenant under that id -- is a decision about the whole
		// database. A per-pool copy would let one pool recreate an id another pool had dropped, which
		// is the reuse the tombstone is there to stop. It is written once and never altered by a later
		// migration, so the cleat#1375 hazard (a pool upgrading rewrites it for the others) has nothing
		// to rewrite.
		"admin.tenant_tombstones",
		// Migration 079, cleat#1565. Shared like the rest of admin: a
		// tenant's egress allowlist is read by every worker, so a per-pool
		// copy would mean two workers disagreeing about what a guest may
		// reach -- and the one with the emptier copy would refuse traffic the
		// operator had permitted.
		"admin.tenant_egress_allow",
		// Migration 019, cleat#4515 S4. Shared like the egress allowlist beside
		// it and for the same reason: it is one allowlist read by every worker,
		// so a per-pool copy would let two workers disagree about what a tenant
		// may call -- and the one with the emptier copy would refuse a service
		// the operator had granted.
		"admin.tenant_service_grants",
		"admin.tenants",
		// Migration 074, cleat#1487. Shared on purpose and in the strongest
		// sense on this list: worker membership is the one thing here that is
		// meaningless per pool. A cluster-global connection budget has to be
		// divided among every worker against the database, so a per-pool
		// workers table would let two pools each believe they were alone and
		// each take the whole budget.
		//
		// The cleat#1375 hazard it accepts in exchange is the ordinary one --
		// a pool running a newer migration rewrites this table for the others.
		// It is bounded here because the table is only ever created, never
		// altered by a later migration, and its readers ask for a COUNT and a
		// list rather than for specific columns.
		"admin.workers",
	}
	sharedRoutines = []string{
		// Migrations 014 and 017, cleat#4553. The change feed's switch, its retention setter and its epoch reset. Shared because they are operator actions whose
		// EXECUTE is revoked from PUBLIC, and admin is where cleat keeps those (drop_tenant is the precedent).
		// Pool-safe: each takes p_schema, qualifies every table with format('%I.…', p_schema), and is pinned
		// SET search_path = pg_catalog, so it acts on whichever pool's tables the caller names and a later
		// migration under another --schema cannot rebind it (the rebinding exposure belongs to SET search_path
		// FROM CURRENT, which these do not use). The hazard accepted is the ordinary one: a pool running a newer
		// migration rewrites their bodies for every pool. The switch's STATE, like the retention, is per pool (<schema>.change_feed_meta).
		"admin.change_feed_disable",
		"admin.change_feed_enable",
		"admin.change_feed_reset_epoch",
		"admin.change_feed_set_retention",
		// Migration 022, cleat#3707 slice S5. The operator's setter for the tenant policy
		// bounds: a SECURITY DEFINER routine whose EXECUTE is revoked from PUBLIC, so it is
		// shared for the same reason the change feed's setters are. Pool-safe in the same way:
		// it takes p_schema, qualifies the one table with format('%I.…', p_schema), and is
		// pinned SET search_path = pg_catalog.
		"admin.tenant_policy_set_bounds",
		"admin.create_tenant_role",
		"admin.drop_tenant",
		"admin.get_due_schedules",
		"admin.grant_core_tables_to_tenant_role",
		"admin.grant_plugin_to_tenant",
		// Migration 073, cleat#1528. Deliberately shared and deliberately
		// `SET search_path FROM CURRENT`, for the same reason
		// admin.claim_workflows was (that function was deleted by cleat#3245
		// B5): its body reads workflow_leases unqualified, --schema moves that
		// table, and a literal search_path would send the function to the wrong
		// copy. So it carries the rebinding exposure this file's header
		// describes -- a pool upgrading rewrites it for the others -- and that
		// is the accepted trade, not an oversight. Pinning is only available
		// to a function that qualifies its own names, which is why 069 and 070
		// could pin the three below and 023 could not pin the function this
		// one replaced.
		"admin.in_flight_workflow_ids",
		// Migration 036, cleat#3552 S5e. Locks the row of the tenant the session's context names and returns its
		// incarnation. Shared because the row it locks is admin.tenants', which is shared by construction. It is a
		// SECURITY DEFINER routine whose EXECUTE is revoked from PUBLIC, it is pinned SET search_path = pg_catalog,
		// admin, and it qualifies every name it uses (admin.tenants, cleat.assert_tenant_set), so a later --schema
		// migration cannot rebind it. It takes no argument, so it acts on no tenant but the session's own.
		"admin.lock_tenant_incarnation",
		"admin.record_schedule_coverage_mark",
		"admin.revoke_plugin_from_tenant",
		// Migration 091, cleat#1898. A trigger function on the shared
		// admin.tenants table, so it is shared by construction -- there is
		// nowhere per-pool for it to live.
		"admin.tenants_org_id_is_immutable",
		"cleat.assert_tenant_set",
		"cleat.tenant_row_is_visible",
	}
)

// Read from the CATALOG rather than by scanning the migration files, and that
// is deliberate. A source scan cannot see an object created through
// `EXECUTE format(...)` -- migration 066 creates one that way -- so the files
// are not the authority on what exists. The database is.
func TestTheSharedSchemaSurfaceIsADeclaredList(t *testing.T) {
	// ITS OWN DATABASE, NOT ITS OWN SCHEMA IN A SHARED ONE. cleat#1479, and
	// this test is the one that was actually caught doing it.
	//
	// The migration below rebinds the SHARED admin functions: 001 creates them
	// `SET search_path FROM CURRENT`, freezing the migrating pool's schema onto
	// them, and --schema does not move admin -- there is one copy per DATABASE.
	// So after this ran against the engine suite's database,
	//
	//	claim_workflows | {"search_path=shared_surface_1375, pg_temp"}
	//
	// and admin.claim_workflows looked for workflow_instances in a schema the
	// engine knows nothing about. It found none and returned an empty list WITH
	// NO ERROR, so cross-tenant and RLS tests in ./engine/ failed as "the rows
	// were not there". That schema name is how the cause was identified.
	//
	// Confirmed by repair rather than by diagnosis alone: ALTER FUNCTION on the
	// rebound functions and they pass again.
	//
	// THIS SAID "eight tests" AND "two ALTER FUNCTION statements", AND BOTH WERE
	// CENSUSES THAT DRIFTED. Met again on 2026-09-14 in a database still
	// carrying the residue: ten tests, and FOUR functions -- claim_workflows,
	// get_due_schedules, create_tenant_role and grant_core_tables_to_tenant_role.
	// The rebinding reaches every admin function created `SET search_path FROM
	// CURRENT`, which is a set that grows with ordinary work, and the two numbers
	// were a snapshot of it on one afternoon.
	//
	// The predicate does not drift, and it is also the repair. It generates its
	// own ALTER statements, so it cannot go stale against a function added later:
	//
	//	SELECT 'ALTER FUNCTION admin.'||p.proname||'('||
	//	       pg_get_function_identity_arguments(p.oid)||
	//	       ') SET search_path = public, pg_temp;'
	//	FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
	//	WHERE n.nspname = 'admin'
	//	  AND array_to_string(p.proconfig, ',') LIKE '%<the scratch schema>%';
	//
	// Three of the seven were immune, and for a reason worth keeping: migrations
	// 069 and 070 pin drop_tenant, grant_plugin_to_tenant and
	// revoke_plugin_from_tenant to `search_path = pg_catalog` explicitly
	// (cleat#1363, cleat#1481). A function with a literal search_path cannot be
	// rebound by a later migration. FROM CURRENT is what makes one vulnerable.
	//
	// Nothing about what this test asserts needs a shared database: it migrates,
	// then reads the catalog for the objects the migration created.
	db := newScratchDB(t, "cleat_shared_surface_1375")

	const schema = "shared_surface_1375"
	if err := runMigrations(t, context.Background(),
		migration.NewRunner(db, migration.DialectPostgres, "../migrations").WithSchema(schema),
		migration.DialectPostgres); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	check := func(what, query string, want []string) {
		t.Helper()
		rows, err := db.Query(query)
		if err != nil {
			t.Fatalf("list %s: %v", what, err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatalf("scan %s: %v", what, err)
			}
			got = append(got, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows %s: %v", what, err)
		}
		sort.Strings(got)

		// Vacuity guard. An empty result would agree with any declaration that
		// happened to be empty, and would also be what a wrong schema filter
		// or an unmigrated database produces.
		if len(got) == 0 {
			t.Fatalf("found no %s in admin/cleat at all -- the query or the migration run is "+
				"wrong, not the declaration", what)
		}

		added, removed := diffSets(got, want)
		for _, a := range added {
			t.Errorf("UNDECLARED shared %s: %s\n"+
				"    It lives in admin or cleat, so every pool in the database gets it and a "+
				"pool upgrading rewrites it for the others (cleat#1375). If that is intended, "+
				"add it to the list in this file in the same PR.", what, a)
		}
		for _, r := range removed {
			t.Errorf("DECLARED but missing shared %s: %s\n"+
				"    Dropping a shared object is the same hazard with the sign flipped -- "+
				"another pool may still be calling it. If the removal is intended, take it out "+
				"of the list here.", what, r)
		}
	}

	check("table", `SELECT table_schema||'.'||table_name FROM information_schema.tables
	                 WHERE table_schema IN ('admin','cleat')`, sharedTables)
	check("routine", `SELECT n.nspname||'.'||p.proname FROM pg_proc p
	                   JOIN pg_namespace n ON n.oid = p.pronamespace
	                  WHERE n.nspname IN ('admin','cleat')`, sharedRoutines)
}

// diffSets returns what is in got-but-not-want and want-but-not-got.
func diffSets(got, want []string) (added, removed []string) {
	inWant := map[string]bool{}
	for _, w := range want {
		inWant[w] = true
	}
	inGot := map[string]bool{}
	for _, g := range got {
		inGot[g] = true
		if !inWant[g] {
			added = append(added, g)
		}
	}
	for _, w := range want {
		if !inGot[w] {
			removed = append(removed, w)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return
}
