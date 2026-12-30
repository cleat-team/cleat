package tenantdrop

import (
	"fmt"
	"strings"
	"time"
)

// The pieces of a drop plan that are not a table list (cleat#3552, B3b-1b).
//
// A plan says what dropping a tenant would remove and whether the tenant is ready to be dropped,
// without removing anything. It is cleatctl's drop-tenant preview made available to the worker.
// It cannot be cleatctl's code run in the worker, because the two connect differently: cleatctl is
// handed a superuser connection that RLS does not apply to, and the worker is not. So the plan is
// assembled from two reads, split along a line that was MEASURED rather than assumed (PostgreSQL,
// the RLS role, a tenant-scoped transaction): every PostgresTables entry counts there except
// admin.tenant_api_keys, admin.tenant_roles and admin.tenant_egress_allow, which that role may not
// read. The three change-feed tables (cleat#4553) are on the measured side: the cleat_app role
// reads each in a tenant-scoped transaction (engine/the_change_feed_tables_are_tenant_isolated_test.go).
//
//   - the tenant's DATA (everything outside the admin schema) is counted in that tenant's own
//     scope, through its own store, so a count cannot see another tenant's rows;
//   - the admin.* tables are counted on the admin connection, which has the privilege and where
//     they carry no row-level security.

// PostgresDataTables is PostgresTables without the admin.* entries: what a tenant's own scope can
// count.
func PostgresDataTables() []Table {
	var out []Table
	for _, t := range PostgresTables {
		if !strings.HasPrefix(t.Label, "admin.") {
			out = append(out, t)
		}
	}
	return out
}

// PostgresAdminTables is the admin.* entries of PostgresTables: what the admin connection counts.
func PostgresAdminTables() []Table {
	var out []Table
	for _, t := range PostgresTables {
		if strings.HasPrefix(t.Label, "admin.") {
			out = append(out, t)
		}
	}
	return out
}

// UnsettledPostgres counts a tenant's runs that have not reached a terminal status. PostgreSQL
// keeps the status on workflow_leases while SQL Server keeps it on workflow_instances.
// The internal counts derive from their dialect's total so the settled predicates stay in sync.
// TestTheDropPlanSpellsSettledLikeTheEngine checks all four queries against the engine's settled set.
const UnsettledPostgres = `SELECT count(*) FROM workflow_leases WHERE tenant_id = $1 AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')`

// UnsettledMSSQL is UnsettledPostgres for SQL Server.
const UnsettledMSSQL = `SELECT count(*) FROM workflow_instances WHERE tenant_id = @p1 AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')`

// UnsettledInternalPostgres restricts UnsettledPostgres to runs whose stored definition version is internal.
const UnsettledInternalPostgres = UnsettledPostgres + ` AND EXISTS (
	SELECT 1 FROM workflow_payloads AS p
	JOIN workflow_defs AS d ON d.tenant_id = p.tenant_id AND d.name = p.def_name AND d.version = p.def_version
	WHERE p.tenant_id = workflow_leases.tenant_id AND p.id = workflow_leases.id AND d.exposure = 'internal'
)`

// UnsettledInternalMSSQL restricts UnsettledMSSQL to runs whose stored definition version is internal.
const UnsettledInternalMSSQL = UnsettledMSSQL + ` AND EXISTS (
	SELECT 1 FROM dbo.workflow_defs AS d
	WHERE d.tenant_id = workflow_instances.tenant_id AND d.name = workflow_instances.def_name
		AND d.version = workflow_instances.def_version AND d.exposure = 'internal'
)`

// PluginTable is a table a plugin registered in admin.plugin_tables as holding per-tenant rows.
type PluginTable struct {
	Schema string
	Table  string
}

// Label is the schema-qualified name as the plan reports it.
func (p PluginTable) Label() string { return p.Schema + "." + p.Table }

// PluginCountQuery counts a tenant's rows in a plugin table, PostgreSQL only. The identifiers come
// from the registry, which a plugin writes, so they are quoted as identifiers rather than trusted;
// the same is true of admin.drop_tenant's format('%I.%I').
func PluginCountQuery(p PluginTable) Table {
	return Table{
		Label: p.Label(),
		Query: fmt.Sprintf(`SELECT count(*) FROM %s.%s WHERE tenant_id = $1`, quoteIdent(p.Schema), quoteIdent(p.Table)),
	}
}

// quoteIdent renders a PostgreSQL identifier the way quote_ident does: double quotes, with an
// embedded double quote doubled.
func quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

// RetainedTable is a table that a drop deliberately LEAVES holding rows that name the tenant, and the
// reason. A plan that lists only what is removed leaves a reader to infer that everything else is kept, and
// an inference is not a statement: the retained list is the statement, and a test pins that nothing is on
// both lists.
type RetainedTable struct {
	Table  string `json:"table"`
	Reason string `json:"reason"`
}

// Retained is every table a tenant drop keeps. A table is added here when something decides its rows must
// outlive the tenant, and it must then be absent from PostgresTables and from what SQL Server's catalogue
// sweep deletes -- which on SQL Server means it has no column named tenant_id, because admin.drop_tenant
// there deletes from every table that does (migrations/mssql/003_procedures.sql). The tombstone is keyed by
// dropped_tenant_id for exactly that reason.
//
// admin.plugin_dep_overrides and admin.capability_admission_overrides (cleat#4946 slice 3b) are the operator-override
// audit records. Their tenant column is for_tenant_id and not tenant_id for the same SQL Server reason as the
// tombstone's key, and engine/an_override_record_outlives_its_tenant_test.go pins both halves of the plugin one:
// the column name on all three dialects, and a real drop leaving the record behind.
var Retained = []RetainedTable{
	{
		Table: "admin.tenant_tombstones",
		Reason: "the record this drop leaves: who dropped the tenant, when, and where its own audit chain ended. " +
			"It is written in the drop's transaction and is what stops the id being reused",
	},
	{
		Table: "admin.capability_admission_overrides",
		Reason: "append-only audit record of an operator using allow_missing_capabilities past an unmet " +
			"capability requirement (cleat#4946); kept after a tenant drop deliberately, as the plugin-dep " +
			"override record beside it is. It holds the tenant id, the definition name and version, who asked " +
			"and by which path, and the missing call ids with their codes, and no payloads",
	},
	{
		Table: "admin.plugin_dep_overrides",
		Reason: "append-only audit record of an operator using --allow-missing-plugins past an unmet plugin " +
			"dependency; kept after a tenant drop deliberately. It holds the tenant id, the definition name and " +
			"version, who asked and by which path, and the missing plugin names and constraints, and no payloads",
	},
}

// IsRetained reports whether a table label names a retained table.
func IsRetained(label string) bool {
	for _, r := range Retained {
		if r.Table == label {
			return true
		}
	}
	return false
}

// RowCount is one table's row count in a plan.
type RowCount struct {
	Table string `json:"table"`
	Rows  int64  `json:"rows"`
}

// Plan is what dropping a tenant would remove, and whether it may be dropped now.
type Plan struct {
	Incarnation *int64 `json:"incarnation,omitempty"`
	TenantID    string `json:"tenant_id"`
	Name        string `json:"name"`
	Suspended   bool   `json:"suspended"`

	// Fence is the tenant row's drain_fence: a value of one global sequence that every resume moves and no
	// suspend moves (cleat#3552, S5c-2a). It is reported for every real tenant, so it has no omitempty.
	Fence int64 `json:"fence"`

	// Now is the database's clock when the plan's header was read: clock_timestamp() on PostgreSQL,
	// SYSUTCDATETIME() on SQL Server, in UTC and RFC 3339 in the JSON. A caller compares a deadline against
	// this, never against its own clock.
	Now time.Time `json:"now"`

	// UnsettledRuns is the number of the tenant's runs that have not reached a terminal status. A
	// drop requires it to be zero, because dropping removes a run that is still executing.
	UnsettledRuns int64 `json:"unsettled_runs"`

	// UnsettledInternalRuns counts unsettled runs whose exact definition version has internal exposure.
	// This subset is read separately from UnsettledRuns and can briefly exceed it during concurrent changes.
	UnsettledInternalRuns *int64 `json:"unsettled_internal_runs,omitempty"`

	// Tables lists every table counted, zeros included: a table that is absent from the list and a
	// table that is empty must not look alike.
	Tables    []RowCount `json:"tables"`
	TotalRows int64      `json:"total_rows"`

	// PluginTables are the registered per-tenant plugin tables that exist (PostgreSQL). On SQL
	// Server they are in Tables, because that dialect derives its table list from the catalogue.
	PluginTables []RowCount `json:"plugin_tables,omitempty"`

	// UncountedPluginTables are registered plugin tables that exist but that the tenant's scope could not
	// count (for example a table whose grants never reached the tenant role). They are listed rather than
	// reported as zero, because a table that could not be read is not an empty one, and rather than
	// failing the whole plan, because one mis-granted plugin table would then hide everything else.
	// admin.drop_tenant still deletes their rows.
	UncountedPluginTables []string `json:"uncounted_plugin_tables,omitempty"`

	// SkippedPluginTables are registry rows that name a table that does not exist. admin.drop_tenant
	// skips them with a warning, so the plan says so instead of counting zero.
	SkippedPluginTables []string `json:"skipped_plugin_tables,omitempty"`

	// Retained are the tables a drop keeps, with the reason. Always present, never counted: what is kept is
	// not part of total_rows, which is what the drop removes.
	Retained []RetainedTable `json:"retained"`
}
