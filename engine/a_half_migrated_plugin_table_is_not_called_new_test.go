package engine

import (
	"strings"
	"testing"
)

// cleat#4251: TestEveryTenantOwnedTableIsEmptiedByDropTenant was red only on a
// long-lived database, and called a half-migrated plugin table "a new
// tenant-owned table". These tests pin the decision ratchetFailure makes, with
// no database: the DB-backed test can only reach the half-migrated branch on a
// database that is in that state, which CI's fresh one never is.
//
// Every test here is pure, so none can skip and none needs a skip-ledger
// fragment.

// preChangeNewTableMessage is the new-table message exactly as the t.Fatalf in
// TestEveryTenantOwnedTableIsEmptiedByDropTenant spelled it before cleat#4251
// (git show origin/develop~N:engine/a_dropped_tenants_rows_all_go_with_it_test.go),
// with the %v replaced by tables. It is a hand-written literal on purpose: it
// must NOT reference newTenantOwnedTableMessage, or an edit to that constant
// would move the test with it and nothing would notice.
func preChangeNewTableMessage(tables string) string {
	return tables + " carries a tenant_id column and is not seeded by this test.\n\n" +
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
}

func requireContains(t *testing.T, msg string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(msg, w) {
			t.Errorf("message does not contain %q\n--- message ---\n%s", w, msg)
		}
	}
}

func requireAbsent(t *testing.T, msg string, unwanted ...string) {
	t.Helper()
	for _, u := range unwanted {
		if strings.Contains(msg, u) {
			t.Errorf("message contains %q, which it must not\n--- message ---\n%s", u, msg)
		}
	}
}

func TestARatchetFailureOnAHalfMigratedPluginTableNamesItsRepair(t *testing.T) {
	fromRegistry := func() map[string][]string { return declaredTenantScopedPluginTables(t) }
	msg := ratchetFailure(
		[]string{"public.kafka_config", "public.seeded_one"},
		map[string]bool{"public.seeded_one": true},
		fromRegistry)

	requireContains(t, msg,
		"public.kafka_config",
		"kafka-connect v3",
		"admin.plugin_tables has no row with tenant_scoped = true",
		"recreate the database",
		"this test's own setup does not",
		"if kafka-connect v3 is NOT yet recorded in plugin_migrations",
		"RunMigrations skips a recorded version",
		"an exemption would make this test pass silently",
		"Seeding it here is not a repair either")
	requireAbsent(t, msg,
		"That is a new tenant-owned table",
		"public.seeded_one",
		"either would make this test pass",
		"a fresh CREATE DATABASE runs every migration")
}

func TestARatchetFailureOnAnUndeclaredTableKeepsItsMessage(t *testing.T) {
	fromRegistry := func() map[string][]string { return declaredTenantScopedPluginTables(t) }
	msg := ratchetFailure([]string{"public.t4251_new"}, nil, fromRegistry)

	// One substring per line first, so a failure names the line that changed.
	requireContains(t, msg,
		"  * drop_tenant should delete it -- add it to the core array in a new migration that redefines the function, and seed it in seedRemainingTenantTables;",
		"  * it already reaches the tenant by ON DELETE CASCADE from admin.tenants -- seed it here anyway",
		"  * it is genuinely NOT tenant-owned despite the column -- say so here, in a named exemption with the reason",
		"What is not an option is leaving it out")
	if want := preChangeNewTableMessage("[public.t4251_new]"); msg != want {
		t.Errorf("the new-table message changed.\n--- got ---\n%s\n--- want (pre-cleat#4251) ---\n%s", msg, want)
	}
}

func TestARatchetFailureOnAMixOfNewAndHalfMigratedTablesNamesEach(t *testing.T) {
	fromRegistry := func() map[string][]string { return declaredTenantScopedPluginTables(t) }
	msg := ratchetFailure([]string{"public.t4251_new", "public.kafka_config"}, nil, fromRegistry)

	if !strings.HasPrefix(msg, "public.kafka_config carries a tenant_id column and is declared TenantScoped by kafka-connect v3") {
		t.Errorf("the half-migrated paragraph must come first\n--- message ---\n%s", msg)
	}
	if want := "\n\n" + preChangeNewTableMessage("[public.t4251_new]"); !strings.HasSuffix(msg, want) {
		t.Errorf("the message must end with the new-table message for the undeclared table alone\n--- message ---\n%s", msg)
	}
	requireAbsent(t, msg, "[public.t4251_new public.kafka_config]", "[public.kafka_config]")
}

// TestARatchetFailureCanSeeKafkaConnectDeclareKafkaConfig keeps the tests above
// from passing vacuously on an empty registry: if nothing registered
// kafka-connect, kafka_config would read as new and T1 and T3 would be red for
// the wrong reason, or a stubbed-empty fixture would hide it.
func TestARatchetFailureCanSeeKafkaConnectDeclareKafkaConfig(t *testing.T) {
	got := declaredTenantScopedPluginTables(t)["kafka_config"]
	for _, g := range got {
		if g == "kafka-connect v3" {
			return
		}
	}
	t.Errorf(`declaredTenantScopedPluginTables(t)["kafka_config"] = %v, want it to contain "kafka-connect v3"`, got)
}

// A plugin that is not registered in this binary cannot be recognised, so its
// table reads as new: still fatal. That is the documented verdict.
func TestARatchetFailureOnAnUnregisteredPluginsTableCallsItNew(t *testing.T) {
	nothingDeclared := func() map[string][]string { return map[string][]string{} }
	got := ratchetFailure([]string{"public.kafka_config"}, nil, nothingDeclared)
	if want := preChangeNewTableMessage("[public.kafka_config]"); got != want {
		t.Errorf("an unregistered plugin's table must read as new.\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestARatchetFailureIsEmptyAndSkipsDiscoveryWhenAllIsSeeded(t *testing.T) {
	mustNotCall := func() map[string][]string {
		t.Fatal("declared called with nothing unseeded")
		return nil
	}
	if got := ratchetFailure([]string{"public.a"}, map[string]bool{"public.a": true}, mustNotCall); got != "" {
		t.Errorf("everything seeded: got %q, want empty", got)
	}
	if got := ratchetFailure(nil, nil, mustNotCall); got != "" {
		t.Errorf("empty universe: got %q, want empty", got)
	}
}

func TestARatchetFailureSeparatesTwoHalfMigratedTablesByABlankLine(t *testing.T) {
	stub := func() map[string][]string {
		return map[string][]string{"x_one": {"p-one v2"}, "x_two": {"p-two v1", "p-three v4"}}
	}
	msg := ratchetFailure([]string{"public.x_one", "admin.x_two"}, nil, stub)

	if n := strings.Count(msg, "is declared TenantScoped by"); n != 2 {
		t.Fatalf("want exactly two half-migrated paragraphs, got %d\n--- message ---\n%s", n, msg)
	}
	first, second, ok := strings.Cut(msg, "\n\n"+"admin.x_two carries a tenant_id column")
	if !ok {
		t.Fatalf("the second paragraph must start after a blank line\n--- message ---\n%s", msg)
	}
	requireContains(t, first, "public.x_one", "p-one v2")
	requireContains(t, second, "is declared TenantScoped by p-two v1, p-three v4",
		"if p-two v1, p-three v4 is NOT yet recorded in plugin_migrations")
	requireAbsent(t, msg, "That is a new tenant-owned table")
}
