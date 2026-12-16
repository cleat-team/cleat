package main

// cleat#4553 (SQL Server, producers): the four change-feed tables moved from postgresOnlyTables to
// notOnMySQLTables when SQL Server got migration 026.
//
// This test exists because nothing else covers the move. TestQualifiedTableMatchesEachDialectsMigrations
// skips every table absentByDesign reports as absent, so it stays green whether the four names are in
// postgresOnlyTables, notOnMySQLTables, or both -- and in postgresOnlyTables cleatctl check-db would
// treat a SQL Server deployment missing 026 as healthy, which is the direction that hides a gap.

import "testing"

func TestTheChangeFeedTablesAreExpectedOnSQLServerAndNotOnMySQL(t *testing.T) {
	feed := []string{
		"change_feed_meta",
		"workflow_changes",
		"workflow_change_heads",
		"workflow_change_marks",
	}
	for _, tbl := range feed {
		if absentByDesign(dialectMSSQL.name, tbl) {
			t.Errorf("%s is absent by design on SQL Server, so check-db would report a deployment "+
				"missing migration 026 as healthy; it is present (migrations/mssql/026)", tbl)
		}
		if !absentByDesign(dialectMySQL.name, tbl) {
			t.Errorf("%s is expected on MySQL, which has no change feed; check-db would report a "+
				"false MISSING table on every healthy MySQL deployment", tbl)
		}
	}

	// Known positive: absentByDesign must still say yes for a table that really is PostgreSQL-only,
	// or the two assertions above are satisfied by a predicate that always says no.
	if !absentByDesign(dialectMSSQL.name, "workflow_leases") {
		t.Error("the control has stopped working: workflow_leases is PostgreSQL-only, so " +
			"absentByDesign(\"mssql\", \"workflow_leases\") must be true")
	}
}

func TestWorkflowStateSortIsExpectedOnSQLServerAndPostgres(t *testing.T) {
	for _, dialect := range []string{"mssql", "postgres"} {
		if absentByDesign(dialect, "workflow_state_sort") {
			t.Errorf("check-db would overlook a missing workflow_state_sort table on %s", dialect)
		}
	}
	if !absentByDesign("mysql", "workflow_state_sort") {
		t.Error("workflow_state_sort is not shipped on MySQL")
	}
	if !absentByDesign("mssql", "workflow_leases") {
		t.Error("workflow_leases is PostgreSQL-only and must be absent by design on SQL Server")
	}
}
