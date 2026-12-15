package main

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/migration"
)

// TestPluginDatabaseMigrations is cleat#4879 S3 end to end: the real worker
// binary, a real engine database and a real plugin database on one cluster.
func TestPluginDatabaseMigrations(t *testing.T) {
	if testing.Short() {
		t.Skip("boots the real worker against a live database")
	}
	if dbTestAdminDSN(t) == "" {
		t.Skip("no PostgreSQL test database configured")
	}
	pg := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	engineDSN, engineDB := deployScratchNamed(t, pg, "cleat_4879m_engine_")
	pluginDSN, pluginDB := deployScratchNamed(t, pg, "cleat_4879m_plugin_")
	pluginName := pluginBootDatabaseName(t, pluginDB)
	if code, out := runBootSubprocess(t, []string{"--db=" + engineDSN, "--migrate-only"}, ""); code != 0 {
		t.Fatalf("engine setup exited %d: %s", code, tailLines(out, 8))
	}
	appEngineDSN := pgAppRoleDSN(t, engineDB, engineDSN)
	appPluginDSN := replaceDBName(t, appEngineDSN, pluginName)
	setPluginProbeGrant(t, engineDB, true)
	setPluginProbeGrant(t, pluginDB, true)
	t.Cleanup(func() { setPluginProbeGrant(t, pluginDB, true) })

	engineRows := countPluginHistory(t, engineDB, "public")
	// An engine registry row the adoption warning should name (the registry may
	// already hold rows from the plugins' own migrations; this makes it certain).
	if _, err := engineDB.Exec(`INSERT INTO admin.plugin_tables (plugin_name, schema_name, table_name) VALUES ('zz4879', 'public', 'zz4879_t') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("seed the engine registry: %v", err)
	}
	args := func(extra ...string) []string {
		return append([]string{"--db=" + engineDSN, "--plugin-db=" + appPluginDSN, "--plugin-migrate-db=" + pluginDSN}, extra...)
	}
	serveArgs := []string{"--db=" + appEngineDSN, "--plugin-db=" + appPluginDSN, "--api-addr=127.0.0.1:0"}

	t.Run("an uninitialised plugin database is a deploy step", func(t *testing.T) {
		code, out := runBootSubprocess(t, args("--migrate-on-start"), "")
		if code != 1 || !strings.Contains(out, "initializing it is a deploy step") {
			t.Fatalf("exit %d: %s", code, tailLines(out, 6))
		}
		if hasPluginHistory(pluginDB) {
			t.Errorf("a refused --migrate-on-start created plugin history")
		}
		// Verify-only on the same database names the plugin-database remedy.
		requirePluginDatabaseRefusal(t, serveArgs, "the plugin database's schema is behind this worker")
	})

	t.Run("migrate-only needs an owner that is not the runtime role", func(t *testing.T) {
		code, out := runBootSubprocess(t, []string{"--db=" + engineDSN, "--plugin-db=" + appPluginDSN, "--migrate-only"}, "")
		if code != 1 || !strings.Contains(out, "plugin database precondition owner") {
			t.Fatalf("exit %d: %s", code, tailLines(out, 6))
		}
		if hasPluginHistory(pluginDB) {
			t.Errorf("a refused run created plugin history")
		}
	})

	t.Run("--migrate-db must name the engine database", func(t *testing.T) {
		requirePluginDatabaseRefusal(t, append(args("--migrate-only"), "--migrate-db="+pluginDSN), "--migrate-db must name the same PostgreSQL database as --db")
	})

	t.Run("a --migrate-db with a foreign chain is refused as the wrong target, not as a chain error", func(t *testing.T) {
		foreignDSN, foreignDB := deployScratchNamed(t, pg, "cleat_4879m_foreign_")
		if _, err := foreignDB.Exec(`CREATE TABLE public.schema_migrations (version integer PRIMARY KEY); INSERT INTO public.schema_migrations VALUES (1)`); err != nil {
			t.Fatal(err)
		}
		// The control: CheckChain on this database really is a ForeignChainError
		// for version 1, so a refusal that is not one cannot have come from here by luck.
		cerr := migration.NewRunner(foreignDB, migration.DialectPostgres, "../../migrations").CheckChain(context.Background())
		var fc *migration.ForeignChainError
		if !errors.As(cerr, &fc) || len(fc.Mismatches) == 0 || fc.Mismatches[0].Version != "1" {
			t.Fatalf("fixture: want a ForeignChainError for version 1, got %v", cerr)
		}
		code, out := runBootSubprocess(t, append(args("--migrate-only"), "--migrate-db="+foreignDSN), "")
		if code != 1 || !strings.Contains(out, "--migrate-db must name the same PostgreSQL database as --db") ||
			strings.Contains(out, migration.ForeignChainMarker) {
			t.Fatalf("exit %d: %s", code, tailLines(out, 6))
		}
	})

	t.Run("first initialisation warns about the engine registry and migrates only the plugin database", func(t *testing.T) {
		code, out := runBootSubprocess(t, args("--migrate-only"), "")
		if code != 0 {
			t.Fatalf("exit %d: %s", code, tailLines(out, 10))
		}
		if !strings.Contains(out, "plugin registry names") || !strings.Contains(out, "zz4879_t (zz4879)") {
			t.Errorf("no adoption warning naming the registry rows: %s", tailLines(out, 10))
		}
		if got := countPluginHistory(t, pluginDB, "public"); got == 0 {
			t.Errorf("no plugin history in the plugin database")
		}
		if got := countPluginHistory(t, engineDB, "public"); got != engineRows {
			t.Errorf("the engine database's plugin history changed: %d -> %d", engineRows, got)
		}
		var n int
		if err := pluginDB.QueryRow(`SELECT count(*) FROM admin.plugin_tables WHERE plugin_name = 'zz4879'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("the engine registry row was copied (n=%d, err=%v)", n, err)
		}
	})

	t.Run("a rerun is quiet: no adoption warning once history exists", func(t *testing.T) {
		code, out := runBootSubprocess(t, args("--migrate-only"), "")
		if code != 0 || strings.Contains(out, "plugin registry names") {
			t.Fatalf("exit %d: %s", code, tailLines(out, 6))
		}
	})

	t.Run("a verify-only boot refuses an effective write on the registry, and migrate-only reconciles a direct one", func(t *testing.T) {
		requireBootPluginDatabase(t, serveArgs, pluginName)
		if _, err := pluginDB.Exec(`GRANT INSERT ON admin.plugin_tables TO cleat_app`); err != nil {
			t.Fatal(err)
		}
		requirePluginDatabaseRefusal(t, serveArgs, "cleat_app can INSERT admin.plugin_tables")
		if code, out := runBootSubprocess(t, args("--migrate-only"), ""); code != 0 {
			t.Fatalf("migrate-only did not reconcile a direct grant: exit %d: %s", code, tailLines(out, 8))
		}
		requireBootPluginDatabase(t, serveArgs, pluginName)
		if _, err := pluginDB.Exec(`GRANT INSERT ON public.plugin_migrations TO PUBLIC`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pluginDB.Exec(`REVOKE INSERT ON public.plugin_migrations FROM PUBLIC`) })
		requirePluginDatabaseRefusal(t, serveArgs, "granted to PUBLIC")
		if _, err := pluginDB.Exec(`REVOKE INSERT ON public.plugin_migrations FROM PUBLIC`); err != nil {
			t.Fatal(err)
		}
		requireBootPluginDatabase(t, serveArgs, pluginName)
	})

	t.Run("effective CREATE on the schema is refused on a verify-only boot", func(t *testing.T) {
		if _, err := pluginDB.Exec(`GRANT CREATE ON SCHEMA public TO PUBLIC`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pluginDB.Exec(`REVOKE CREATE ON SCHEMA public FROM PUBLIC`) })
		requirePluginDatabaseRefusal(t, serveArgs, "cleat_app can CREATE schema public")
		if _, err := pluginDB.Exec(`REVOKE CREATE ON SCHEMA public FROM PUBLIC`); err != nil {
			t.Fatal(err)
		}
		requireBootPluginDatabase(t, serveArgs, pluginName)
	})
}

func hasPluginHistory(db *sql.DB) bool {
	var ok bool
	if err := db.QueryRow(`SELECT to_regclass('public.plugin_migrations') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}
