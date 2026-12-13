package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lib/pq"
)

func TestValidatePluginDatabase(t *testing.T) {
	const valid = "postgres://localhost/plugins"
	const validMigrate = "postgresql://localhost/plugins"
	const urlRequirement = " requires a postgres:// or postgresql:// URL with a database name"
	for _, tc := range []struct {
		name, driver, shards, runtime, migrate string
		conns                                  int
		migrateOnly, migrateOnStart, uninstall bool
		want                                   string
	}{
		{name: "empty", driver: "mysql", migrateOnly: true},
		{name: "runtime", driver: "postgres", runtime: valid, conns: 1},
		{name: "override", driver: "postgres", runtime: valid, migrate: validMigrate, conns: 1},
		{name: "sharded", driver: "mysql", shards: "shards.json", runtime: valid, conns: 1},
		{name: "mysql", driver: "mysql", runtime: valid, conns: 1, want: "require PostgreSQL"},
		{name: "sqlserver", driver: "mssql", runtime: valid, conns: 1, want: "require PostgreSQL"},
		{name: "override without runtime", driver: "postgres", migrate: valid, conns: 1, want: "--plugin-migrate-db requires --plugin-db"},
		{name: "malformed URL", driver: "postgres", runtime: "postgres://fake:sentinel@host/%", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "non-PostgreSQL URL", driver: "postgres", runtime: "mysql://localhost/plugins", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "single slash", driver: "postgres", runtime: "postgres:/plugins", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "no database", driver: "postgres", runtime: "postgres://localhost/", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "invalid override", driver: "postgres", runtime: valid, migrate: "postgres://localhost", conns: 1, want: "--plugin-migrate-db" + urlRequirement},
		{name: "zero connections", driver: "postgres", runtime: valid, want: "--plugin-db requires --max-plugin-connections > 0"},
		{name: "negative connections", driver: "postgres", runtime: valid, conns: -1, want: "--plugin-db requires --max-plugin-connections > 0"},
		{name: "migrate only", driver: "postgres", runtime: valid, conns: 1, migrateOnly: true, want: "these modes apply plugin DDL to the engine database"},
		{name: "migrate on start", driver: "postgres", runtime: valid, conns: 1, migrateOnStart: true, want: "these modes apply plugin DDL to the engine database"},
		{name: "uninstall", driver: "postgres", runtime: valid, conns: 1, uninstall: true, want: "these modes apply plugin DDL to the engine database"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validatePluginDatabase(tc.driver, tc.shards, tc.runtime, tc.migrate, tc.conns, tc.migrateOnly, tc.migrateOnStart, tc.uninstall)
			if tc.want == "" {
				if err != nil {
					t.Fatal("valid configuration refused")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sentinel") {
				t.Fatalf("expected a credential-free refusal containing %q", tc.want)
			}
		})
	}
}

func TestPluginDatabaseIdentityComparison(t *testing.T) {
	engine := databaseIdentity{systemIdentifier: "1", databaseOID: "123"}
	runtime := databaseIdentity{systemIdentifier: "1", databaseOID: "456"}
	// A colliding OID cannot establish identity across clusters.
	otherCluster := databaseIdentity{systemIdentifier: "2", databaseOID: "456"}
	for _, tc := range []struct {
		name    string
		runtime databaseIdentity
		migrate *databaseIdentity
		want    string
	}{
		{"distinct database", runtime, nil, ""},
		{"same database", engine, nil, "same database as the engine"},
		{"different cluster", otherCluster, nil, "same PostgreSQL cluster"},
		{"matching override", runtime, &runtime, ""},
		{"override points at engine", runtime, &engine, "--plugin-migrate-db must name the same"},
		{"override points at other cluster", runtime, &otherCluster, "--plugin-migrate-db must name the same"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := comparePluginDatabaseIdentity(engine, tc.runtime, tc.migrate)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("comparison error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPluginDatabaseProbeErrorOmitsCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, flag string
		err        error
		want       string
	}{
		{"URL", "--plugin-db", errors.New("postgres://user:secret%20value@host/plugins"), "could not connect to or probe"},
		{"passwordless URL", "--plugin-db", errors.New("postgres://host/plugins"), "could not connect to or probe"},
		{"keyword DSN", "--db", errors.New("host=internal dbname=test password='secret value'"), "could not connect to or probe"},
		{"server message", "--plugin-migrate-db", &pq.Error{Code: "3D000", Message: "postgres://user:secret@host/plugins"}, "SQLSTATE 3D000"},
		{"permission denied", "--db", fmt.Errorf("wrapped: %w", &pq.Error{Code: "42501", Message: "secret value"}), "grant EXECUTE on pg_catalog.pg_control_system()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := pluginDatabaseProbeError(tc.flag, tc.err).Error()
			if !strings.HasPrefix(msg, tc.flag+": ") || !strings.Contains(msg, tc.want) {
				t.Fatalf("expected %s diagnostic containing %q", tc.flag, tc.want)
			}
			for _, forbidden := range []string{"secret", "postgres://", "host=", "password="} {
				if strings.Contains(msg, forbidden) {
					t.Fatal("probe error retained connection details")
				}
			}
		})
	}
}
