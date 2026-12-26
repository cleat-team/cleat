package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/lib/pq"
)

func validatePluginDatabase(driver, shardsFile, runtimeURL, migrateURL, schema string, maxConns int, uninstallPlugin bool) error {
	if runtimeURL == "" && migrateURL == "" {
		return nil
	}
	// Shards always use PostgreSQL, regardless of the --driver value.
	if driver != "postgres" && shardsFile == "" {
		return errors.New("--plugin-db and --plugin-migrate-db require PostgreSQL")
	}
	if runtimeURL == "" {
		return errors.New("--plugin-migrate-db requires --plugin-db")
	}
	if !isPluginDatabaseURL(runtimeURL) {
		return errors.New("--plugin-db requires a postgres:// or postgresql:// URL with a database name")
	}
	if migrateURL != "" && !isPluginDatabaseURL(migrateURL) {
		return errors.New("--plugin-migrate-db requires a postgres:// or postgresql:// URL with a database name")
	}
	if maxConns <= 0 {
		return errors.New("--plugin-db requires --max-plugin-connections > 0")
	}
	if err := plugin.ValidPluginDatabaseSchema(schema); err != nil {
		return errors.New("--plugin-db: --schema must be a lowercase unquoted PostgreSQL name that is not a reserved keyword, and not admin, cleat, information_schema or pg_*")
	}
	for _, u := range []struct{ flag, url string }{{"--plugin-db", runtimeURL}, {"--plugin-migrate-db", migrateURL}} {
		if u.url != "" && urlSetsSearchPath(u.url) {
			return fmt.Errorf("%s: the URL must not set search_path; the worker pins it to --schema", u.flag)
		}
	}
	if uninstallPlugin {
		return errors.New("--plugin-db cannot be used with --uninstall-plugin: plugin down-migrations are not yet routed to the plugin database (cleat#4879)")
	}
	return nil
}

// urlSetsSearchPath reports whether a URL carries a search_path query key, or an
// options value that sets one, in any case.
func urlSetsSearchPath(dsn string) bool {
	u, err := url.Parse(dsn)
	if err != nil {
		return false
	}
	for k, vs := range u.Query() {
		if strings.EqualFold(k, "search_path") {
			return true
		}
		if strings.EqualFold(k, "options") {
			for _, v := range vs {
				if strings.Contains(strings.ToLower(v), "search_path") {
					return true
				}
			}
		}
	}
	return false
}

func isPluginDatabaseURL(dsn string) bool {
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") {
		return false
	}
	u, err := url.Parse(dsn)
	return err == nil && strings.Trim(u.Path, "/") != ""
}

// pluginDatabaseDSN pins search_path to schema on a validated PostgreSQL URL.
// It always appends it, including for public: dsnWithSchema skips public and a
// DSN that already names a search_path, and either skip would let a role- or
// URL-level setting decide where plugin tables land. The URL is validated to
// carry none. An empty DSN stays empty: main.go stores the result as
// configuredPluginDSN, the one-database sentinel.
func pluginDatabaseDSN(dsn, schema string) string {
	if dsn == "" {
		return ""
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + schema
}

// openPluginMigrateDB opens the --plugin-migrate-db pool. The error is fixed
// text: a driver error can carry the DSN.
func openPluginMigrateDB(migrateURL, schema string) (*sql.DB, error) {
	db, err := sql.Open("postgres", pluginDatabaseDSN(migrateURL, schema))
	if err != nil {
		return nil, errors.New("--plugin-migrate-db: could not open the configured database pool")
	}
	db.SetMaxOpenConns(2)
	return db, nil
}

type databaseIdentity struct {
	systemIdentifier string
	databaseOID      string
	databaseName     string
}

func probeDatabaseIdentity(ctx context.Context, db *sql.DB, flagLabel string) (databaseIdentity, error) {
	var id databaseIdentity
	// Give each target its own query deadline.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := db.QueryRowContext(ctx, `
SELECT c.system_identifier::text,
       (SELECT d.oid::text FROM pg_catalog.pg_database d WHERE d.datname = pg_catalog.current_database()),
       pg_catalog.current_database()
  FROM pg_catalog.pg_control_system() c
`).Scan(&id.systemIdentifier, &id.databaseOID, &id.databaseName)
	if err != nil {
		return databaseIdentity{}, pluginDatabaseProbeError(flagLabel, err)
	}
	return id, nil
}

func pluginDatabaseProbeError(flagLabel string, err error) error {
	// Driver and server messages can include credentials from URL or keyword
	// DSNs. Build diagnostics exclusively from the target label and SQLSTATE.
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		if pgErr.Code == "42501" {
			return fmt.Errorf("%s: grant EXECUTE on pg_catalog.pg_control_system() to the connection role in the database named by %s", flagLabel, flagLabel)
		}
		return fmt.Errorf("%s: could not probe the configured database (SQLSTATE %s)", flagLabel, pgErr.Code)
	}
	return fmt.Errorf("%s: could not connect to or probe the configured database", flagLabel)
}

func comparePluginDatabaseIdentity(engine, runtime databaseIdentity, migrate *databaseIdentity) error {
	if engine.systemIdentifier != runtime.systemIdentifier {
		return errors.New("--plugin-db must name a database on the same PostgreSQL cluster as the engine database or admin shard")
	}
	if engine.databaseOID == runtime.databaseOID {
		return errors.New("--plugin-db names the same database as the engine database or admin shard; it must be distinct")
	}
	if migrate != nil && (migrate.systemIdentifier != runtime.systemIdentifier || migrate.databaseOID != runtime.databaseOID) {
		return errors.New("--plugin-migrate-db must name the same PostgreSQL database as --plugin-db")
	}
	return nil
}

func checkPluginDatabaseIdentity(ctx context.Context, engine, runtime, migrate *sql.DB, engineFlag string) (databaseIdentity, error) {
	if runtime == nil {
		return databaseIdentity{}, errors.New("--plugin-db: plugin database pool is unavailable")
	}
	engineID, err := probeDatabaseIdentity(ctx, engine, engineFlag)
	if err != nil {
		return databaseIdentity{}, err
	}
	runtimeID, err := probeDatabaseIdentity(ctx, runtime, "--plugin-db")
	if err != nil {
		return databaseIdentity{}, err
	}
	var migrateID *databaseIdentity
	if migrate != nil {
		id, err := probeDatabaseIdentity(ctx, migrate, "--plugin-migrate-db")
		if err != nil {
			return databaseIdentity{}, err
		}
		migrateID = &id
	}
	return runtimeID, comparePluginDatabaseIdentity(engineID, runtimeID, migrateID)
}
