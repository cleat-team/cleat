package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/cleat-team/cleat/plugin"
	"github.com/lib/pq"
)

// cleat#4879 S3: the checks a worker makes on the plugin database before it
// migrates or serves. Every error from a plugin pool goes through a formatter
// here that builds its text from catalog names and SQLSTATE only: a driver or
// server message can carry a credential from a URL or keyword DSN.

// runtimeRoles names the two cluster roles the checks refer to. main passes
// cleat_app and cleat_sweep; tests pass scratch roles.
type runtimeRoles struct{ App, Sweep string }

var productionRuntimeRoles = runtimeRoles{"cleat_app", "cleat_sweep"}

// pluginDatabaseError is a stage failure with no driver text and no Unwrap, so
// nothing later can print the driver's message through %v or %w.
type pluginDatabaseError struct {
	Target, Stage, SQLState, Objects string
}

func (e *pluginDatabaseError) Error() string {
	if e.SQLState == "" {
		return fmt.Sprintf("%s: %s failed (could not connect or no SQLSTATE)", e.Target, e.Stage)
	}
	return fmt.Sprintf("%s: %s failed (SQLSTATE %s)%s", e.Target, e.Stage, e.SQLState, e.Objects)
}

// pqObjectFields renders the non-secret object fields of a *pq.Error: catalog
// names the server fills from the failing object. Message, Detail, Hint, Where,
// InternalQuery and Position are never read.
func pqObjectFields(e *pq.Error) string {
	var b strings.Builder
	for _, f := range []struct{ k, v string }{{"table", e.Table}, {"constraint", e.Constraint}, {"schema", e.Schema}, {"routine", e.Routine}} {
		if f.v != "" {
			b.WriteString(" " + f.k + "=" + f.v)
		}
	}
	return b.String()
}

func pluginDatabaseStageError(target, stage string, err error) error {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) {
		return &pluginDatabaseError{Target: target, Stage: stage, SQLState: string(pgErr.Code), Objects: pqObjectFields(pgErr)}
	}
	return &pluginDatabaseError{Target: target, Stage: stage}
}

// describePluginMigrationFailure builds the operator-facing text of a failed
// plugin database migration from typed fields only.
func describePluginMigrationFailure(err error, target string) string {
	var pgErr *pq.Error
	state, objects := "", ""
	if errors.As(err, &pgErr) {
		state, objects = string(pgErr.Code), pqObjectFields(pgErr)
	}
	sqlstate := func() string {
		if state == "" {
			return "(no SQLSTATE)"
		}
		return "(SQLSTATE " + state + ")" + objects
	}
	var pre *plugin.PreconditionError
	if errors.As(err, &pre) {
		return target + ": " + pre.Error()
	}
	var be *plugin.BootstrapError
	if errors.As(err, &be) {
		if be.Detail != "" {
			return target + ": plugin database bootstrap step " + be.Step + ": " + be.Detail
		}
		return target + ": plugin database bootstrap step " + be.Step + " failed " + sqlstate()
	}
	var se *plugin.MigrationStepError
	if errors.As(err, &se) {
		step := ""
		if se.Step != "" {
			step = " " + se.Step
		}
		out := fmt.Sprintf("%s: plugin %s migration v%d%s failed %s", target, se.Plugin, se.Version, step, sqlstate())
		if state == "42501" {
			out += "; the plugin migration owner lacks a privilege"
		}
		return out
	}
	return target + ": plugin database migrations failed " + sqlstate()
}

// checkPluginRuntimeRole is the runtime role's own check, on one connection of
// the --plugin-db pool. migrating is true on a boot that will run the
// bootstrap, which reconciles privileges and creates the roles' membership
// check's subject, so a missing sweep role is left to the bootstrap's own
// "apply the engine migrations first".
func checkPluginRuntimeRole(ctx context.Context, runtime *sql.DB, schema string, r runtimeRoles, migrating bool) error {
	const target = "--plugin-db"
	fail := func(format string, args ...any) error {
		return fmt.Errorf(target+": "+format, args...)
	}
	conn, err := runtime.Conn(ctx)
	if err != nil {
		return pluginDatabaseStageError(target, "runtime role check", err)
	}
	defer conn.Close()
	var verNum int
	if err := conn.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&verNum); err != nil {
		return pluginDatabaseStageError(target, "runtime role check", err)
	}
	if verNum < 160000 {
		return fail("the plugin database's cluster is PostgreSQL server_version_num %d; a separate plugin database needs PostgreSQL 16 or later", verNum)
	}
	var sessionUser, currentUser, searchPath string
	var super, bypass, ownsDB, inheritsSweep, sweepExists, canSetSweep, canGrantSweep bool
	err = conn.QueryRowContext(ctx, `
SELECT session_user::text, current_user::text, r.rolsuper, r.rolbypassrls,
       pg_has_role(current_user, d.datdba, 'USAGE'),
       coalesce((SELECT pg_has_role(current_user, s.oid, 'USAGE') FROM pg_roles s WHERE s.rolname = $1::name), false),
       EXISTS (SELECT 1 FROM pg_roles s WHERE s.rolname = $1::name),
       coalesce((SELECT pg_has_role(current_user, s.oid, 'SET') FROM pg_roles s WHERE s.rolname = $1::name), false),
       coalesce((SELECT EXISTS (
           SELECT 1 FROM pg_auth_members m
            WHERE m.roleid = s.oid AND m.admin_option
              AND pg_has_role(current_user, m.member, 'MEMBER')) FROM pg_roles s WHERE s.rolname = $1::name), false),
       current_setting('search_path')
  FROM pg_roles r, pg_database d
 WHERE r.rolname = current_user AND d.datname = current_database()`, r.Sweep).
		Scan(&sessionUser, &currentUser, &super, &bypass, &ownsDB, &inheritsSweep, &sweepExists, &canSetSweep, &canGrantSweep, &searchPath)
	if err != nil {
		return pluginDatabaseStageError(target, "runtime role check", err)
	}
	if sessionUser != r.App || currentUser != r.App {
		return fail("the runtime login must be %s itself (connected as %s, acting as %s); see the plugin database prerequisites", r.App, sessionUser, currentUser)
	}
	if super {
		return fail("the runtime role %s is a superuser, which PostgreSQL never subjects to row-level security", r.App)
	}
	if bypass {
		return fail("the runtime role %s has BYPASSRLS, which bypasses plugin tenant policies", r.App)
	}
	if ownsDB {
		return fail("the runtime role %s owns the plugin database; transfer it to the plugin migration owner", r.App)
	}
	rows, err := conn.QueryContext(ctx, `
WITH objs(label, owner) AS (
  SELECT 'schema ' || n.nspname::text, n.nspowner FROM pg_namespace n WHERE n.nspname IN ('cleat'::name, 'admin'::name, $1::name)
  UNION ALL
  SELECT n.nspname::text || '.' || c.relname::text, c.relowner FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
   WHERE n.nspname IN ('cleat'::name, 'admin'::name, $1::name) AND c.relkind IN ('r','p','v','m','f','S')
  UNION ALL
  SELECT n.nspname::text || '.' || p.proname::text || '()', p.proowner FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
   WHERE n.nspname IN ('cleat'::name, 'admin'::name, $1::name))
SELECT label FROM objs WHERE EXISTS (
  -- every role the login can act as or widen its own options in: itself, and
  -- each role it is a member of, directly or indirectly. All memberships count,
  -- not just SET-able ones: a member with ADMIN OPTION on a role can grant
  -- itself SET or INHERIT on it, and a role reached through such a membership
  -- is reachable too.
  SELECT 1 FROM pg_roles x
   WHERE (x.rolname = current_user OR pg_has_role(current_user, x.oid, 'MEMBER'))
     AND (pg_has_role(x.oid, owner, 'USAGE') OR pg_has_role(x.oid, owner, 'SET')
          -- ADMIN OPTION alone lets x grant itself the owner with SET or INHERIT
          OR EXISTS (SELECT 1 FROM pg_auth_members m WHERE m.member = x.oid AND m.roleid = owner AND m.admin_option))) ORDER BY 1 LIMIT 10`, schema)
	if err != nil {
		return pluginDatabaseStageError(target, "runtime role check", err)
	}
	var owned []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			rows.Close()
			return pluginDatabaseStageError(target, "runtime role check", err)
		}
		owned = append(owned, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return pluginDatabaseStageError(target, "runtime role check", err)
	}
	if len(owned) > 0 {
		return fail("the runtime role %s owns %s; transfer them to the plugin migration owner", r.App, strings.Join(owned, ", "))
	}
	// Overlaps the bootstrap's C2 USAGE predicate (plugin.checkPostgresPluginDatabasePreconditions)
	// on purpose: this runs on the runtime pool on every boot, that one inside a
	// migrating run for a caller with no worker in front of it.
	if inheritsSweep {
		return fail("the runtime role %s has %s's privileges without SET ROLE; re-grant WITH INHERIT FALSE", r.App, r.Sweep)
	}
	if canGrantSweep {
		return fail("the runtime role %s holds ADMIN OPTION on %s, so it can grant itself %s's privileges without SET ROLE; re-grant WITH INHERIT FALSE, SET TRUE, ADMIN FALSE", r.App, r.Sweep, r.Sweep)
	}
	if searchPath != schema && searchPath != schema+", pg_temp" {
		return fail("the runtime connection's search_path is %s, not --schema %s; remove search_path from the role, database or URL settings", searchPath, schema)
	}
	switch {
	case sweepExists && !canSetSweep:
		return fail("the runtime role %s cannot SET ROLE %s, which every plugin sweep does (engine/plugindb_tenant.go:296); GRANT %s TO %s WITH INHERIT FALSE, SET TRUE", r.App, r.Sweep, r.Sweep, r.App)
	case !sweepExists && !migrating:
		return fail("role %s does not exist on the plugin database's cluster; apply the engine migrations to that cluster, then run --migrate-only with --plugin-migrate-db", r.Sweep)
	}
	return nil
}

// checkPluginRuntimeAccess: schema USAGE and, when plugin_migrations exists,
// SELECT on it, for current_user. A missing schema returns nil.
func checkPluginRuntimeAccess(ctx context.Context, runtime *sql.DB, schema string) error {
	var schemaExists, usage, historyExists, selectOK bool
	err := runtime.QueryRowContext(ctx, `
SELECT n.oid IS NOT NULL, coalesce(has_schema_privilege(n.oid, 'USAGE'), false),
       c.oid IS NOT NULL, coalesce(has_table_privilege(c.oid, 'SELECT'), false)
  FROM (SELECT 1) one
  LEFT JOIN pg_namespace n ON n.nspname = $1::name
  LEFT JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = 'plugin_migrations' AND c.relkind IN ('r','p')`, schema).
		Scan(&schemaExists, &usage, &historyExists, &selectOK)
	if err != nil {
		return pluginDatabaseStageError("--plugin-db", "runtime access check", err)
	}
	if schemaExists && (!usage || (historyExists && !selectOK)) {
		return fmt.Errorf("--plugin-db: the runtime role lacks USAGE on schema %s or SELECT on plugin_migrations; run --migrate-only with --plugin-migrate-db to apply the bootstrap grants", schema)
	}
	return nil
}

// formatPluginRuntimePrivilegeError renders CheckRuntimePrivileges' error.
func formatPluginRuntimePrivilegeError(err error) error {
	if err == nil {
		return nil
	}
	var rpe *plugin.RuntimePrivilegeError
	if errors.As(err, &rpe) {
		return errors.New("--plugin-db: " + rpe.Error())
	}
	return pluginDatabaseStageError("--plugin-db", "runtime privilege check", err)
}

func checkPluginRuntimePrivileges(ctx context.Context, runtime *sql.DB, schema, app string) error {
	return formatPluginRuntimePrivilegeError(plugin.CheckRuntimePrivileges(ctx, runtime, schema, app))
}

// checkPluginRuntimeForServing is the production check sequence for a boot
// that is about to serve; the first error is returned.
func checkPluginRuntimeForServing(ctx context.Context, runtime *sql.DB, schema string, r runtimeRoles) error {
	if err := checkPluginRuntimeRole(ctx, runtime, schema, r, false); err != nil {
		return err
	}
	if err := checkPluginRuntimeAccess(ctx, runtime, schema); err != nil {
		return err
	}
	return checkPluginRuntimePrivileges(ctx, runtime, schema, r.App)
}

// checkPluginDatabaseNotAShard refuses a plugin database that is also one of
// the --shards-file databases (index 0 is the admin shard, already compared).
func checkPluginDatabaseNotAShard(ctx context.Context, runtimeID databaseIdentity, shards []shardMigrationTarget) error {
	for i, t := range shards {
		if i == 0 {
			continue
		}
		id, err := probeDatabaseIdentity(ctx, t.db, "shard "+t.name+" of --shards-file")
		if err != nil {
			return err
		}
		if id.systemIdentifier == runtimeID.systemIdentifier && id.databaseOID == runtimeID.databaseOID {
			return fmt.Errorf("--plugin-db names the same database as shard %s of --shards-file; it must be distinct", t.name)
		}
	}
	return nil
}

// checkEngineMigrateTarget refuses a --migrate-db that does not name the engine
// database, when --plugin-db is set.
func checkEngineMigrateTarget(ctx context.Context, engine, mdb *sql.DB, engineFlag string) error {
	e, err := probeDatabaseIdentity(ctx, engine, engineFlag)
	if err != nil {
		return err
	}
	m, err := probeDatabaseIdentity(ctx, mdb, "--migrate-db")
	if err != nil {
		return err
	}
	if e.systemIdentifier != m.systemIdentifier || e.databaseOID != m.databaseOID {
		return fmt.Errorf("--migrate-db must name the same PostgreSQL database as %s when --plugin-db is set", engineFlag)
	}
	return nil
}

// openCheckedEngineMigrateDB opens the --migrate-db pool (dsn is already
// dsnWithSchema'd) and, before returning it, refuses unless it names the same
// database as engine. On error the pool is closed.
func openCheckedEngineMigrateDB(ctx context.Context, driver, dsn string, engine *sql.DB, engineFlag string) (*sql.DB, error) {
	mdb, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, errors.New("--migrate-db: could not open the configured database pool")
	}
	mdb.SetMaxOpenConns(2)
	if err := checkEngineMigrateTarget(ctx, engine, mdb, engineFlag); err != nil {
		mdb.Close()
		return nil, err
	}
	return mdb, nil
}

// pluginDatabaseHistory reports whether the plugin database has recorded any
// plugin migration.
func pluginDatabaseHistory(ctx context.Context, db *sql.DB, label, schema string) (bool, error) {
	var table bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
                  WHERE n.nspname = $1 AND c.relname = 'plugin_migrations' AND c.relkind IN ('r','p'))`, schema).Scan(&table); err != nil {
		return false, pluginDatabaseStageError(label, "plugin history read", err)
	}
	if !table {
		return false, nil
	}
	var rows bool
	// schema satisfies plugin.ValidPluginDatabaseSchema, so it is a plain lowercase name.
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+schema+`.plugin_migrations)`).Scan(&rows); err != nil {
		return false, pluginDatabaseStageError(label, "plugin history read", err)
	}
	return rows, nil
}

func anyMigratingPlugin(plugins []*plugin.LoadedPlugin) bool { return plugin.AnyMigrating(plugins) }

// pluginInitRefusal: the first initialisation of a plugin database is a deploy
// step, so a migrate-on-start boot with no history and pending migrations refuses.
func pluginInitRefusal(historyPresent bool, st plugin.PluginSchemaState) error {
	if historyPresent || !st.Behind() {
		return nil
	}
	return errors.New("the plugin database has no plugin migration history: initializing it is a deploy step. " +
		"Run cleat-worker --migrate-only --db <dsn> --plugin-db <runtime dsn> --plugin-migrate-db <plugin owner dsn> --max-plugin-connections <n> first; " +
		"--migrate-on-start applies later migrations only")
}

// warnLegacyPluginTables warns when the engine database's plugin registry names
// tables that may hold data, which initialising the plugin database does not copy.
func warnLegacyPluginTables(ctx context.Context, engineDB *sql.DB, engineLabel string, warn func(string, ...any)) error {
	rows, err := engineDB.QueryContext(ctx, `SELECT plugin_name, schema_name, table_name FROM admin.plugin_tables ORDER BY 1,2,3`)
	if err != nil {
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return nil
		}
		return pluginDatabaseStageError(engineLabel, "legacy plugin registry read", err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var p, s, t string
		if err := rows.Scan(&p, &s, &t); err != nil {
			return pluginDatabaseStageError(engineLabel, "legacy plugin registry read", err)
		}
		tables = append(tables, s+"."+t+" ("+p+")")
	}
	if err := rows.Err(); err != nil {
		return pluginDatabaseStageError(engineLabel, "legacy plugin registry read", err)
	}
	if len(tables) > 0 {
		warn(fmt.Sprintf("the engine database's plugin registry names %d plugin table(s) that may hold data; initializing the plugin database creates schema only and copies no data (see the cutover procedure)", len(tables)),
			"tables", tables)
	}
	return nil
}

// pluginDatabasePreflight runs before the core migrator on a migrating boot with
// --plugin-db, so a refusal changes neither database: it reads the plugin
// history, refuses a migrate-on-start boot that would be the first
// initialisation, and warns once when initialising a database next to an engine
// database whose plugin registry names tables.
func pluginDatabasePreflight(ctx context.Context, logger *slog.Logger, workerID string, engineMigrateDB, pdb *sql.DB, label string,
	plugList []*plugin.LoadedPlugin, schema string, migrateOnly, migrateOnStart bool, engineFlag string) error {
	if !anyMigratingPlugin(plugList) {
		return nil
	}
	present, err := pluginDatabaseHistory(ctx, pdb, label, schema)
	if err != nil {
		return err
	}
	st, err := pluginSchemaState(ctx, pdb, label, plugList, schema)
	if err != nil {
		return err
	}
	if migrateOnStart && !migrateOnly {
		if err := pluginInitRefusal(present, st); err != nil {
			return err
		}
	}
	if migrateOnly && !present {
		return warnLegacyPluginTables(ctx, engineMigrateDB, engineFlag, func(msg string, args ...any) {
			logger.WarnContext(ctx, msg, append([]any{"worker_id", workerID}, args...)...)
		})
	}
	return nil
}
