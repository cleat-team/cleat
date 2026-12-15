package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

const envPluginDBProbe = "CLEAT_TEST_PLUGIN_DB_PROBE"

type pluginDBProbe struct{}

func (pluginDBProbe) Info() plugin.PluginInfo {
	return plugin.PluginInfo{Name: "zz-plugin-db-probe", Version: "0.0.0", DatabaseAccess: plugin.DatabaseAccessReadWrite}
}

func (pluginDBProbe) Init(ctx context.Context, env *plugin.Environment) error {
	var name string
	if err := env.DB.QueryRow(ctx, "SELECT current_database()").Scan(&name); err != nil {
		return err
	}
	return os.WriteFile(os.Getenv(envPluginDBProbe), []byte(name), 0o600)
}

func init() {
	if os.Getenv(envBootRefusalSubprocess) == "1" && os.Getenv(envPluginDBProbe) != "" {
		plugin.Register(pluginDBProbe{}.Info(), func() plugin.Plugin { return pluginDBProbe{} })
	}
}

func TestPluginDatabaseWorkerBoot(t *testing.T) {
	if testing.Short() {
		t.Skip("boots the real worker against a live database")
	}
	if dbTestAdminDSN(t) == "" {
		t.Skip("no PostgreSQL test database configured")
	}

	pg := deployDialect{"postgres", "CLEAT_TEST_POSTGRES", "postgres"}
	engineDSN, engineDB := deployScratchNamed(t, pg, "cleat_4879_engine_")
	runtimeDSN, runtimeDB := deployScratchNamed(t, pg, "cleat_4879_plugin_")
	engineName := pluginBootDatabaseName(t, engineDB)
	runtimeName := pluginBootDatabaseName(t, runtimeDB)

	// The shard that is NOT the plugin database. S2 used the plugin database as
	// shard s1; S3 refuses that (checkPluginDatabaseNotAShard).
	shardDSN, shardDB := deployScratchNamed(t, pg, "cleat_4879_shard_")
	for _, dsn := range []string{engineDSN, shardDSN} {
		code, _ := runBootSubprocess(t, []string{"--db=" + dsn, "--migrate-only"}, "")
		if code != 0 {
			t.Fatalf("scratch database setup exited %d", code)
		}
	}
	appEngineDSN := pgAppRoleDSN(t, engineDB, engineDSN)
	appRuntimeDSN := replaceDBName(t, appEngineDSN, runtimeName)
	appShardDSN := replaceDBName(t, appEngineDSN, pluginBootDatabaseName(t, shardDB))
	setPluginProbeGrant(t, engineDB, true)
	setPluginProbeGrant(t, shardDB, true)
	setPluginProbeGrant(t, runtimeDB, true)
	// The plugin database is initialised the S3 way: its own bootstrap, run as the
	// scratch owner (a superuser here), with the engine database untouched. It is
	// NOT engine-migrated, which is what S2's fixture did, and which left cleat_app
	// with DML on the plugin history and registry that a serving boot now refuses.
	enginePluginRows := countPluginHistory(t, engineDB, "public")
	initArgs := []string{"--db=" + engineDSN, "--plugin-db=" + appRuntimeDSN, "--plugin-migrate-db=" + runtimeDSN, "--migrate-only"}
	if code, out := runBootSubprocess(t, initArgs, ""); code != 0 {
		t.Fatalf("plugin database initialisation exited %d: %s", code, tailLines(out, 12))
	}
	if got := countPluginHistory(t, runtimeDB, "public"); got == 0 {
		t.Fatalf("the plugin database has no plugin history after --migrate-only")
	}
	if got := countPluginHistory(t, engineDB, "public"); got != enginePluginRows {
		t.Fatalf("--migrate-only with --plugin-db changed the engine database's plugin history: %d -> %d", enginePluginRows, got)
	}

	engineArgs := []string{"--db=" + appEngineDSN, "--api-addr=127.0.0.1:0"}
	pluginArgs := []string{"--plugin-db=" + appRuntimeDSN, "--plugin-migrate-db=" + runtimeDSN}
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"same database", "--plugin-db names the same database", []string{"--plugin-db=" + engineDSN}},
		{"wrong migration database", "--plugin-migrate-db must name the same PostgreSQL database", []string{"--plugin-db=" + runtimeDSN, "--plugin-migrate-db=" + engineDSN}},
		{"unreachable plugin database", "--plugin-db: could not connect to or probe", []string{"--plugin-db=postgres://user:synthetic-sentinel@localhost/plugins?host=" + url.QueryEscape(t.TempDir())}},
		{"uninstall", "plugin down-migrations are not yet routed to the plugin database", []string{"--plugin-db=" + runtimeDSN, "--uninstall-plugin=zz"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requirePluginDatabaseRefusal(t, append(engineArgs, tc.args...), tc.want)
		})
	}

	t.Run("unsharded routing", func(t *testing.T) {
		requireBootPluginDatabase(t, append(engineArgs, pluginArgs...), runtimeName)
	})
	t.Run("unsharded default", func(t *testing.T) {
		requireBootPluginDatabase(t, engineArgs, engineName)
	})
	shardArgs := append(engineArgs, "--shards-file="+writePluginTestShards(t, appEngineDSN, appShardDSN))
	t.Run("sharded routing", func(t *testing.T) {
		requireBootPluginDatabase(t, append(shardArgs, pluginArgs...), runtimeName)
	})
	t.Run("sharded default", func(t *testing.T) {
		requireBootPluginDatabase(t, shardArgs, engineName)
	})

	appArgs := []string{"--db=" + appEngineDSN, "--plugin-db=" + appRuntimeDSN, "--api-addr=127.0.0.1:0"}
	for _, tc := range []struct {
		name, label string
		db          *sql.DB
		args        []string
	}{
		{"missing plugin grant", "--plugin-db", runtimeDB, appArgs},
		{"missing engine grant", "--db", engineDB, appArgs},
		{"missing admin shard grant", "the admin shard of --shards-file", engineDB,
			append(appArgs, "--shards-file="+writePluginTestShards(t, appEngineDSN, appShardDSN))},
		{"missing migration grant", "--plugin-migrate-db", runtimeDB,
			append(engineArgs, "--plugin-db="+runtimeDSN, "--plugin-migrate-db="+appRuntimeDSN)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPluginProbeGrant(t, tc.db, false)
			t.Cleanup(func() { setPluginProbeGrant(t, tc.db, true) })
			requirePluginDatabaseRefusal(t, tc.args, tc.label+": grant EXECUTE on pg_catalog.pg_control_system()")
		})
	}
	t.Run("granted runtime and engine", func(t *testing.T) {
		requireBootPluginDatabase(t, appArgs, runtimeName)
	})
}

func pluginBootDatabaseName(t *testing.T, db *sql.DB) string {
	t.Helper()
	var name string
	if err := db.QueryRow("SELECT current_database()").Scan(&name); err != nil {
		t.Fatal("could not read scratch database name")
	}
	return name
}

func setPluginProbeGrant(t *testing.T, db *sql.DB, grant bool) {
	t.Helper()
	stmt := "REVOKE EXECUTE ON FUNCTION pg_catalog.pg_control_system() FROM PUBLIC, cleat_app"
	if grant {
		stmt = "GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO cleat_app"
	}
	if _, err := db.Exec(stmt); err != nil {
		t.Fatal("could not set pg_control_system() privilege")
	}
	var got bool
	if err := db.QueryRow("SELECT has_function_privilege('cleat_app', 'pg_catalog.pg_control_system()', 'EXECUTE')").Scan(&got); err != nil || got != grant {
		t.Fatalf("expected pg_control_system() privilege = %t", grant)
	}
}

func writePluginTestShards(t *testing.T, admin, other string) string {
	t.Helper()
	config, err := json.Marshal([]map[string]string{
		{"name": "s0", "conn_str": admin},
		{"name": "s1", "conn_str": other},
	})
	if err != nil {
		t.Fatal("could not encode shard configuration")
	}
	path := filepath.Join(t.TempDir(), "shards.json")
	if err := os.WriteFile(path, config, 0o600); err != nil {
		t.Fatal("could not write shard configuration")
	}
	return path
}

func requirePluginDatabaseRefusal(t *testing.T, args []string, want string) {
	t.Helper()
	code, output := runBootSubprocess(t, args, "")
	if code != 1 || !strings.Contains(output, want) {
		t.Fatalf("worker exited %d, expected startup refusal containing %q", code, want)
	}
	if strings.Contains(output, "synthetic-sentinel") {
		t.Fatal("worker output exposed the synthetic test password")
	}
}

func requireBootPluginDatabase(t *testing.T, args []string, want string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin-db")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, args...)
	cmd.Env = append(os.Environ(), envBootRefusalSubprocess+"=1", envPluginDBProbe+"="+path)
	// Retain logs privately to distinguish setup errors from identity refusals.
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal("could not start worker subprocess")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("worker exited before plugin Init (%v), identity refusal=%t", err, strings.Contains(output.String(), "refusing to start (plugin database)"))
		case <-ticker.C:
			got, err := os.ReadFile(path)
			if err == nil && len(got) != 0 {
				cancel()
				<-done
				if string(got) != want {
					t.Fatalf("plugin handle reached database %q, want %q", got, want)
				}
				return
			}
		}
	}
}

func countPluginHistory(t *testing.T, db *sql.DB, schema string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM " + schema + ".plugin_migrations").Scan(&n); err != nil {
		t.Fatalf("read %s.plugin_migrations: %v", schema, err)
	}
	return n
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
