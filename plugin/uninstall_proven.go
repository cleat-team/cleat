package plugin

import "sort"

// cleat#2306. cleat-review measured uninstall-then-migrate for every loaded
// plugin, fresh database each time, 2026-09-25: PostgreSQL reversed all 18
// cleanly, MySQL failed 7 of 18 (a generic `DROP COLUMN/INDEX IF EXISTS`
// MySQL rejects outright), and SQL Server failed 17 of 18 (a security policy
// left referencing the table it should have been dropped before, a bare
// `DROP INDEX`, orphaned default constraints, stale syntax). None of that had
// ever run before #2290 gave RunDownMigrations its first caller.
//
// A failed reversal is not a no-op: RunDownMigrations executes newest-applied
// first and stops at the first error, so a broken Down partway through a
// chain leaves the schema in neither shape. On SQL Server that has already
// bricked a database beyond repair -- notifications' partial reversal left
// "Cannot find the object webhook_delivery (4902)" with no further migration
// able to run.
//
// Most of the rest DO recover with a follow-up --migrate-only, on either
// dialect, but not all: cleat#2306 phase 2's schema-equality check
// (cmd/cleat-worker/a_uninstall_down_chain_is_classified_on_every_dialect_test.go,
// migration/catalogdiff) found pairs where the follow-up run returns no
// error yet the recovered schema is missing an object the failed Down
// destroyed -- plugin_migrations still records that migration as applied, so
// the recovery run has nothing pending to re-apply. Measured 2026-09-25:
// blobstore/MySQL (loses the workflow_blob_refs table), oauth-provider/MSSQL
// (loses oauth_sessions.nonce), webhook-ingest/MSSQL (loses
// webhook_events.error_msg) -- three pairs at the time. cleat#2850 wrapped
// each RunDownMigrations version in its own transaction, and on SQL Server,
// which supports transactional DDL, that stops a failed Down from leaving a
// destroyed object behind: oauth-provider/MSSQL and webhook-ingest/MSSQL
// reclassified to outcomeRecoverable as a result, and blobstore/MySQL (MySQL
// commits each DDL statement as it runs, so the transaction only orders
// statements there, it does not roll them back) is the only one still
// classified outcomeUnrecoverable in knownBrokenPluginDown, same as a pair whose
// follow-up run fails outright -- "the command exited 0" is not the bar,
// "the schema matches a clean install" is. Do not tell an operator
// --migrate-only repairs an uninstall for any (plugin, dialect) pair without
// checking that file's current classification first.
//
// So --uninstall-plugin refuses up front on MySQL and SQL Server for any
// plugin whose Down chain is not proven, end to end, by its own test against
// a real database of that dialect --
// plugins/scheduledbackup/a_v4_down_keeps_uninstall_working_test.go is the
// template (TestUninstallSchedulerBackupOnEveryDialect). PostgreSQL carries
// no such gate: cleat-review's measurement above is a clean 18 of 18, and
// nothing here second-guesses it.
//
// provenPluginDialects is therefore a claim about TEST COVERAGE, not about
// the SQL -- add a plugin's name here in the SAME PR as the test that proves
// it, never ahead of that test landing. cleat#2306's phase 2 is the
// table-driven version of this across every plugin;
// TestUninstallDownChainIsClassifiedOnEveryDialect
// (cmd/cleat-worker/a_uninstall_down_chain_is_classified_on_every_dialect_test.go)
// IS that proving test -- it drives RunMigrations, RunDownMigrations and a
// re-Up for every plugin listed here, on every dialect, against a real
// database, and fails if any of them stops passing. A plugin no longer needs
// its own dedicated file (scheduled-backup's predates the harness and stays
// as belt-and-suspenders); it needs a passing subtest in that one.
//
// Every MySQL entry below beyond scheduled-backup was moved here 2026-09-25
// out of the harness's own knownBrokenPluginDown map: the phase-2 sweep
// (cleat#2306) found those Down chains already clean on MySQL, matching
// cleat-review's #2290 measurement, and the harness itself is what proves it
// now. The MSSQL entries (the same ten, plus notifications and jobqueue)
// arrived the same day for a different reason: cleat#2342 -- drop the
// SECURITY POLICY before the table it filters -- fixed the shared defect that
// had broken every one of them on SQL Server, so one fix cleared many Down
// chains at once. jobqueue stays MySQL-broken and carries only an MSSQL entry
// here; its MySQL half remains in knownBrokenPluginDown.
var provenPluginDialects = map[string]map[Dialect]bool{
	"scheduled-backup": {DialectMySQL: true, DialectMSSQL: true},
	"audit-log":        {DialectMySQL: true, DialectMSSQL: true},
	"datadog-export":   {DialectMySQL: true, DialectMSSQL: true},
	"eventstore":       {DialectMySQL: true, DialectMSSQL: true},
	"feature-flags":    {DialectMySQL: true, DialectMSSQL: true},
	"jobqueue":         {DialectMSSQL: true},
	"kvstore":          {DialectMySQL: true, DialectMSSQL: true},
	"notifications":    {DialectMySQL: true, DialectMSSQL: true},
	"pagerduty-alert":  {DialectMySQL: true, DialectMSSQL: true},
	"rate-limiter":     {DialectMySQL: true, DialectMSSQL: true},
	"slack-notify":     {DialectMySQL: true, DialectMSSQL: true},
	"tenant-quota":     {DialectMySQL: true, DialectMSSQL: true},
	// cleat#2534: tenant_trials is a single TenantScoped table with a plain
	// `DROP TABLE IF EXISTS` Down and no DROP COLUMN/INDEX of the kind that
	// broke other plugins on MySQL -- the same shape as tenant-quota above,
	// which is already proven on both. Listed here in the same PR as
	// TestUninstallDownChainIsClassifiedOnEveryDialect's own subtests proving
	// it, per this file's own rule.
	"tenant-lifecycle": {DialectMySQL: true, DialectMSSQL: true},
	// cleat#3890: pgvector has no MySQL or SQL Server arm (its migrations are
	// DialectSpecific), so on those dialects both versions are recorded without
	// running and the down chain only untracks them. That is
	// RunDownMigrations' "did nothing here, so nothing to reverse" branch, and
	// the harness proves it end to end against a real database on each.
	"pgvector": {DialectMySQL: true, DialectMSSQL: true},
}

// UninstallProvenOnDialect reports whether pluginName's Down chain is
// verified end to end for dialect, per provenPluginDialects above.
// PostgreSQL is always true (cleat#2306's measurement, not this list); MySQL
// and SQL Server are true only for a plugin this file names.
//
// This does not gate RunDownMigrations itself -- a test proving a plugin's
// Down chain (this file's own template, and cleat#2306's phase 2) has to be
// able to call RunDownMigrations against an UNPROVEN plugin and see its real
// error, not this function's refusal. The gate belongs at the operator
// entrypoint, cmd/cleat-worker/main.go's --uninstall-plugin handler, which is
// the only thing between this function and a live database an operator
// cannot walk back from a MSSQL bricking.
func UninstallProvenOnDialect(pluginName string, dialect Dialect) bool {
	if dialect != DialectMySQL && dialect != DialectMSSQL {
		return true
	}
	return provenPluginDialects[pluginName][dialect]
}

// ProvenPluginNamesForDialect lists, sorted, the plugins UninstallProvenOnDialect
// allows on dialect -- for an operator-facing refusal message to name what
// IS verified, not just what is not.
func ProvenPluginNamesForDialect(dialect Dialect) []string {
	var names []string
	for name, byDialect := range provenPluginDialects {
		if byDialect[dialect] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}
