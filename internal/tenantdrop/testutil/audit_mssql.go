// Package testutil provides database fixtures for checked tenant drops.
package testutil

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/cleat-team/cleat/internal/tenantdrop"
)

// StageAuditPairMSSQL creates audit_events+suffix and optionally audit_chain_heads+suffix.
// Tests that rename either table must restore its staging name before cleanup.
func StageAuditPairMSSQL(t *testing.T, db *sql.DB, schema, suffix string, heads bool) {
	t.Helper()
	quote := tenantdrop.BracketQuote
	qualified := func(name string) string { return quote(schema) + "." + quote(name) }
	events := qualified("audit_events" + suffix)
	// Final shape from plugins/auditlog/migrations.go, V1, V3 and V4 UpMSSQL.
	stageAuditTable(t, db, qualified("audit_events"), events, fmt.Sprintf(`
 CREATE TABLE %[1]s (
  id UNIQUEIDENTIFIER PRIMARY KEY DEFAULT NEWID(),
  tenant_id UNIQUEIDENTIFIER NOT NULL,
  [timestamp] DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME(),
  method NVARCHAR(255) NOT NULL,
  path NVARCHAR(900) NOT NULL,
  status_code INT, user_id NVARCHAR(MAX), ip_address NVARCHAR(MAX), user_agent NVARCHAR(MAX),
  duration_ms INT, metadata NVARCHAR(MAX) DEFAULT ('{}'),
  seq BIGINT NULL, prev_hash CHAR(64) NULL, row_hash CHAR(64) NULL,
  stream NVARCHAR(16) NOT NULL CONSTRAINT %[2]s DEFAULT N'access',
  run_id NVARCHAR(MAX) NULL
 );
 CREATE INDEX idx_audit_events_tenant_ts ON %[1]s (tenant_id, [timestamp] DESC);
 CREATE INDEX idx_audit_events_tenant_path ON %[1]s (tenant_id, path);
 CREATE INDEX idx_audit_events_tenant_method ON %[1]s (tenant_id, method);
 CREATE UNIQUE INDEX idx_audit_events_tenant_seq ON %[1]s (tenant_id, stream, seq) WHERE seq IS NOT NULL;
 `, events, quote("DF_audit_events_stream"+suffix)))
	if heads {
		table := qualified("audit_chain_heads" + suffix)
		stageAuditTable(t, db, qualified("audit_chain_heads"), table, fmt.Sprintf(`
  CREATE TABLE %s (
   tenant_id UNIQUEIDENTIFIER NOT NULL, seq BIGINT NOT NULL, hash CHAR(64) NOT NULL,
   floor_seq BIGINT NOT NULL DEFAULT 0,
   floor_hash CHAR(64) NOT NULL DEFAULT '0000000000000000000000000000000000000000000000000000000000000000',
   floor_ts BIGINT NOT NULL DEFAULT 0,
   stream NVARCHAR(16) NOT NULL CONSTRAINT %s DEFAULT N'access',
   CONSTRAINT %s PRIMARY KEY (tenant_id, stream)
  );`, table, quote("DF_audit_chain_heads_stream"+suffix), quote("pk_audit_chain_heads_tenant_stream"+suffix)))
	}
}

func stageAuditTable(t *testing.T, db *sql.DB, original, staged, ddl string) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin staging %s: %v", staged, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(ddl); err != nil {
		t.Fatalf("stage %s: %v", staged, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit staging %s: %v", staged, err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP TABLE IF EXISTS " + staged); err != nil {
			t.Errorf("clean up %s: %v", staged, err)
		}
	})
	// Grant tokens are SQL Server's catalog permission names. Principals are quoted.
	rows, err := db.Query(`SELECT p.permission_name, u.name, p.state FROM sys.database_permissions p
 JOIN sys.database_principals u ON u.principal_id = p.grantee_principal_id
 WHERE p.class = 1 AND p.major_id = OBJECT_ID(@p1, 'U') AND p.minor_id = 0 AND p.state IN ('G', 'W')`, original)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var grants []string
	for rows.Next() {
		var permission, principal, state string
		if err := rows.Scan(&permission, &principal, &state); err != nil {
			t.Fatal(err)
		}
		grant := "GRANT " + permission + " ON OBJECT::" + staged + " TO " + tenantdrop.BracketQuote(principal)
		if state == "W" {
			grant += " WITH GRANT OPTION"
		}
		grants = append(grants, grant)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, grant := range grants {
		if _, err := db.Exec(grant); err != nil {
			t.Fatalf("mirror grant on %s: %v", staged, err)
		}
	}
}
