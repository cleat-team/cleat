package plugin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/cleat-team/cleat/internal/pinnedtx"
)

// This file is cleat#4879 S3 (design docs/design/plugin-database-handle.md §4):
// plugin migrations that target a SEPARATE plugin database. PostgreSQL only.

// pluginDatabaseSchemaRE is the schema rule for a separate plugin database:
// lowercase, so the literal, its unquoted DDL form, its %I form and
// pg_namespace.nspname are one string. 63 bytes is NAMEDATALEN-1.
var pluginDatabaseSchemaRE = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// bootstrapRoleRE is the rule for the two cluster role names the bootstrap
// interpolates: lowercase for the same reason as the schema.
var bootstrapRoleRE = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// ValidPluginDatabaseSchema reports why schema cannot be used with a separate
// plugin database, or nil. Reserved: admin, cleat, information_schema, any pg_
// prefix, and every name in pluginDatabaseSchemaKeywords.
func ValidPluginDatabaseSchema(schema string) error {
	if !pluginDatabaseSchemaRE.MatchString(schema) {
		return fmt.Errorf("plugin: schema %q must be a lowercase unquoted PostgreSQL name (at most 63 bytes) for a separate plugin database", schema)
	}
	if schema == "admin" || schema == "cleat" || schema == "information_schema" || strings.HasPrefix(schema, "pg_") {
		return fmt.Errorf("plugin: schema %q is reserved (admin, cleat, information_schema and pg_* cannot hold plugin tables in a separate plugin database)", schema)
	}
	if _, bad := pluginDatabaseSchemaKeywords[schema]; bad {
		return fmt.Errorf("plugin: schema %q is a PostgreSQL reserved keyword; choose another --schema", schema)
	}
	return nil
}

// WithPostgresPluginDatabase marks the run as initialising or updating a
// SEPARATE plugin database (cleat#4879 S3, design §4). PostgreSQL only.
func WithPostgresPluginDatabase() MigrationOption {
	return func(o *migrationOptions) { o.pluginDatabase = true }
}

// bootstrapRoles names the cluster roles the bootstrap checks and grants to.
// Tests substitute scratch roles so they never alter cleat_app or cleat_sweep.
type bootstrapRoles struct{ App, Sweep string }

var defaultBootstrapRoles = bootstrapRoles{App: "cleat_app", Sweep: "cleat_sweep"}

func withBootstrapRoles(r bootstrapRoles) MigrationOption {
	return func(o *migrationOptions) { o.roles = &r }
}

// execFunc is the shape execSQLStatements already takes, named so the
// bootstrap and its recording test fake share it. tx.ExecContext satisfies it.
type execFunc = func(ctx context.Context, query string, args ...any) (sql.Result, error)

// rowsQuerier is what the multi-row reads need. *sql.DB, *sql.Conn and *sql.Tx
// all satisfy it; migrationSession does not (it has no QueryContext).
type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// PreconditionError is returned before anything is changed.
type PreconditionError struct {
	Check  string // "roles", "runtime-membership", "owner", "owner-sweep", "owner-create", "foreign-owner"
	Detail string // role and catalog object names only; never connection data
	Remedy string
}

func (e *PreconditionError) Error() string {
	return fmt.Sprintf("plugin database precondition %s: %s; %s", e.Check, e.Detail, e.Remedy)
}

// BootstrapError names the bootstrap step that failed; the transaction was
// rolled back. Detail is set only by checks this package writes
// (runtime-privileges) and holds catalog names only; Err is the driver error
// for a failed statement, or the *RuntimePrivilegeError.
type BootstrapError struct {
	Step   string
	Detail string
	Err    error
}

func (e *BootstrapError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("plugin database bootstrap step %s: %s", e.Step, e.Detail)
	}
	return fmt.Sprintf("plugin database bootstrap step %s: %v", e.Step, e.Err)
}

func (e *BootstrapError) Unwrap() error { return e.Err }

// AnyMigrating reports whether any healthy plugin ships a migration. With none,
// a separate plugin database needs no plugin history (design §4).
func AnyMigrating(plugins []*LoadedPlugin) bool {
	for _, lp := range plugins {
		if !lp.Healthy {
			continue
		}
		if p, ok := lp.Plugin.(HasMigrations); ok && len(p.Migrations()) > 0 {
			return true
		}
	}
	return false
}

type bootstrapStatement struct{ Name, SQL string }

// assertTenantSetSQL is byte-for-byte the CREATE OR REPLACE FUNCTION at
// migrations/postgres/001_schema.sql (minus its semicolon).
// TestPluginBootstrapAssertTenantSetMatchesTheNewestMigration keeps it so.
const assertTenantSetSQL = `CREATE OR REPLACE FUNCTION cleat.assert_tenant_set() RETURNS uuid
    LANGUAGE plpgsql STABLE
    AS $$
DECLARE
    tid text;
BEGIN
    tid := current_setting('cleat.tenant_id', true);
    IF tid IS NULL OR tid = '' THEN
        RAISE EXCEPTION 'cleat.tenant_id is not set -- tenant context required for RLS-scoped query';
    END IF;
    RETURN tid::uuid;
END;
$$`

const extensionMemberPredicate = `NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = '%CLASS%'::regclass AND d.objid = %OID% AND d.deptype = 'e')`

func extMember(class, oid string) string {
	return strings.NewReplacer("%CLASS%", class, "%OID%", oid).Replace(extensionMemberPredicate)
}

func createSchemaIfMissingSQL(schema string) string {
	return "DO $$ BEGIN IF to_regnamespace('" + schema + "') IS NULL THEN CREATE SCHEMA " + schema + "; END IF; END $$"
}

// postgresPluginDatabaseBootstrap returns B0-B21 in execution order. schema
// satisfies ValidPluginDatabaseSchema and the roles bootstrapRoleRE, so they
// are interpolated unquoted. Each entry is executed with ONE exec call.
func postgresPluginDatabaseBootstrap(schema string, r bootstrapRoles) []bootstrapStatement {
	sub := strings.NewReplacer("{schema}", schema, "{app}", r.App, "{sweep}", r.Sweep)
	reconcile := func(kind string) string {
		switch kind {
		case "tables":
			return sub.Replace(`DO $$ DECLARE r record; BEGIN
FOR r IN SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
          WHERE n.nspname = '{schema}' AND c.relkind IN ('r','p','v','m','f') AND c.relname <> 'plugin_migrations'
            AND ` + extMember("pg_class", "c.oid") + `
LOOP EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.%I TO {app}', '{schema}', r.relname); END LOOP;
END $$`)
		case "sequences":
			return sub.Replace(`DO $$ DECLARE r record; BEGIN
FOR r IN SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
          WHERE n.nspname = '{schema}' AND c.relkind = 'S'
            AND ` + extMember("pg_class", "c.oid") + `
LOOP EXECUTE format('GRANT SELECT, USAGE ON SEQUENCE %I.%I TO {app}', '{schema}', r.relname); END LOOP;
END $$`)
		default:
			return sub.Replace(`DO $$ DECLARE r record; BEGIN
FOR r IN SELECT p.oid FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
          WHERE n.nspname = '{schema}'
            AND ` + extMember("pg_proc", "p.oid") + `
LOOP EXECUTE format('GRANT EXECUTE ON ROUTINE %s TO {app}', r.oid::regprocedure); END LOOP;
END $$`)
		}
	}
	return []bootstrapStatement{
		{"schema-plugin", createSchemaIfMissingSQL(schema)},
		{"history-table", createPluginMigrationsTableSQL(DialectPostgres)},
		{"schema-cleat", createSchemaIfMissingSQL("cleat")},
		{"schema-admin", createSchemaIfMissingSQL("admin")},
		{"assert-tenant-set", assertTenantSetSQL},
		{"registry-table", `CREATE TABLE IF NOT EXISTS admin.plugin_tables (
    plugin_name text NOT NULL,
    table_name text NOT NULL,
    schema_name text DEFAULT "current_schema"() NOT NULL,
    tenant_scoped boolean DEFAULT false NOT NULL
)`},
		{"registry-pkey", `DO $do$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = 'plugin_tables_pkey'
                   AND conrelid = 'admin.plugin_tables'::regclass) THEN
        ALTER TABLE ONLY admin.plugin_tables
            ADD CONSTRAINT plugin_tables_pkey PRIMARY KEY (plugin_name, schema_name, table_name);
    END IF;
END $do$`},
		{"connect", sub.Replace(`DO $$ DECLARE r text; BEGIN
FOREACH r IN ARRAY ARRAY['{app}', '{sweep}'] LOOP
  IF NOT has_database_privilege(r, current_database(), 'CONNECT') THEN
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), r);
  END IF;
END LOOP;
END $$`)},
		{"schema-usage", sub.Replace(`GRANT USAGE ON SCHEMA cleat, admin, {schema} TO {app}, {sweep}`)},
		{"predicate-execute", sub.Replace(`GRANT EXECUTE ON FUNCTION cleat.assert_tenant_set() TO {app}, {sweep}`)},
		{"default-tables", sub.Replace(`ALTER DEFAULT PRIVILEGES IN SCHEMA {schema} GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO {app}`)},
		{"default-sequences", sub.Replace(`ALTER DEFAULT PRIVILEGES IN SCHEMA {schema} GRANT SELECT, USAGE ON SEQUENCES TO {app}`)},
		{"default-functions", sub.Replace(`ALTER DEFAULT PRIVILEGES IN SCHEMA {schema} GRANT EXECUTE ON FUNCTIONS TO {app}`)},
		{"reconcile-tables", reconcile("tables")},
		{"reconcile-sequences", reconcile("sequences")},
		{"reconcile-functions", reconcile("functions")},
		{"history-readonly", sub.Replace(`REVOKE INSERT, UPDATE, DELETE, TRUNCATE, TRIGGER ON {schema}.plugin_migrations FROM {app}`)},
		{"history-select", sub.Replace(`GRANT SELECT ON {schema}.plugin_migrations TO {app}`)},
		{"registry-readonly", sub.Replace(`REVOKE INSERT, UPDATE, DELETE, TRUNCATE, TRIGGER ON admin.plugin_tables FROM {app}`)},
		{"registry-select", sub.Replace(`GRANT SELECT ON admin.plugin_tables TO {app}, {sweep}`)},
		{"revoke-create-schemas", sub.Replace(`REVOKE CREATE ON SCHEMA cleat, admin, {schema} FROM {app}`)},
		{"revoke-create-database", sub.Replace(`DO $$ BEGIN
IF pg_has_role(current_user, (SELECT datdba FROM pg_database WHERE datname = current_database()), 'USAGE') THEN
  EXECUTE format('REVOKE CREATE ON DATABASE %I FROM {app}', current_database());
END IF;
END $$`)},
	}
}

// runBootstrapStatements executes each entry with exactly ONE exec call and its
// SQL byte-for-byte. It never calls splitStatements, which would cut a DO body
// at its first semicolon.
func runBootstrapStatements(ctx context.Context, exec execFunc, stmts []bootstrapStatement) error {
	for _, s := range stmts {
		if _, err := exec(ctx, s.SQL); err != nil {
			return &BootstrapError{Step: s.Name, Err: err}
		}
	}
	return nil
}

// runBootstrapTx begins one transaction on the pinned session, runs stmts, then
// CheckRuntimePrivileges, and commits; any error rolls back.
func runBootstrapTx(ctx context.Context, session *sql.Conn, stmts []bootstrapStatement, schema string, r bootstrapRoles) error {
	tx, err := pinnedtx.Begin(ctx, session, nil)
	if err != nil {
		return &BootstrapError{Step: "begin", Err: err}
	}
	defer func() { _ = tx.Rollback() }()
	if err := runBootstrapStatements(ctx, tx.ExecContext, stmts); err != nil {
		return err
	}
	if err := CheckRuntimePrivileges(ctx, tx, schema, r.App); err != nil {
		var rpe *RuntimePrivilegeError
		if errors.As(err, &rpe) {
			return &BootstrapError{Step: "runtime-privileges", Detail: rpe.Error(), Err: rpe}
		}
		return &BootstrapError{Step: "runtime-privileges", Err: err}
	}
	if err := tx.Commit(); err != nil {
		return &BootstrapError{Step: "commit", Err: err}
	}
	return nil
}

// pluginDatabaseSession is pluginMigrationSession without the CREATE SCHEMA:
// advisory lock, search_path pin (accepted for a schema that does not exist
// yet), lock_timeout, and the same release.
func pluginDatabaseSession(ctx context.Context, db *sql.DB, schema string) (*sql.Conn, func(), error) {
	return pinPostgresMigrationConn(ctx, db, schema, false)
}

// checkPostgresPluginDatabasePreconditions runs read-only checks on the pinned
// session as the migration owner (current_user). q is the *sql.Conn
// pluginDatabaseSession returned.
func checkPostgresPluginDatabasePreconditions(ctx context.Context, q rowsQuerier, r bootstrapRoles, schema string) error {
	fail := func(check, detail, remedy string) error {
		return &PreconditionError{Check: check, Detail: detail, Remedy: remedy}
	}
	// C0 version: the membership checks below use pg_has_role(..., 'SET') and the
	// PostgreSQL 16 role-membership semantics.
	var verNum int
	if err := q.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&verNum); err != nil {
		return err
	}
	if verNum < 160000 {
		return fail("version", fmt.Sprintf("the plugin database's cluster is PostgreSQL server_version_num %d", verNum),
			"a separate plugin database needs PostgreSQL 16 or later")
	}
	// C1 roles.
	for _, role := range []string{r.App, r.Sweep} {
		var super, bypass bool
		err := q.QueryRowContext(ctx, `SELECT rolsuper, rolbypassrls FROM pg_catalog.pg_roles WHERE rolname = $1::name`, role).Scan(&super, &bypass)
		if errors.Is(err, sql.ErrNoRows) {
			return fail("roles", "role "+role+" does not exist on this cluster", "apply the engine migrations first")
		}
		if err != nil {
			return err
		}
		if role == r.App && (super || bypass) {
			return fail("roles", "the runtime role "+role+" is a superuser or has BYPASSRLS", "the runtime role must have neither; row-level security would not apply to it")
		}
	}
	// C2 runtime membership: four predicates. The ADMIN OPTION predicate refuses
	// a runtime role that could widen its own membership to INHERIT or SET.
	var member, usage, set, canGrant bool
	if err := q.QueryRowContext(ctx, `SELECT pg_catalog.pg_has_role($1::name, $2::name, 'MEMBER'),
		pg_catalog.pg_has_role($1::name, $2::name, 'USAGE'), pg_catalog.pg_has_role($1::name, $2::name, 'SET'),
		EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m JOIN pg_catalog.pg_roles s ON s.oid = m.roleid
		         WHERE s.rolname = $2::name AND m.admin_option
		           AND pg_catalog.pg_has_role($1::name, m.member, 'MEMBER'))`,
		r.App, r.Sweep).Scan(&member, &usage, &set, &canGrant); err != nil {
		return err
	}
	switch {
	case !member:
		return fail("runtime-membership", r.App+" is not a member of "+r.Sweep,
			"GRANT "+r.Sweep+" TO "+r.App+" WITH INHERIT FALSE, SET TRUE")
	// Deliberate overlap with the worker's runtime-role refusal (cmd/cleat-worker
	// checkPluginRuntimeRole): that runs on the runtime pool on every boot, this
	// on the owner's session inside a migrating run, where a direct caller of
	// RunMigrations has no worker in front of it. Neither is a duplicate.
	case usage:
		return fail("runtime-membership", r.App+" has "+r.Sweep+"'s privileges without SET ROLE",
			"re-grant WITH INHERIT FALSE, so the cross-tenant sweep policy does not apply to ordinary runtime queries")
	case canGrant:
		return fail("runtime-membership", r.App+" holds ADMIN OPTION on "+r.Sweep+" and can grant itself its privileges",
			"re-grant "+r.Sweep+" TO "+r.App+" WITH INHERIT FALSE, SET TRUE, ADMIN FALSE")
	case !set:
		return fail("runtime-membership", r.App+" cannot SET ROLE "+r.Sweep,
			"GRANT "+r.Sweep+" TO "+r.App+" WITH SET TRUE")
	}
	// C3 the owner is not the runtime role.
	var owner string
	if err := q.QueryRowContext(ctx, `SELECT current_user::text`).Scan(&owner); err != nil {
		return err
	}
	if owner == r.App {
		return fail("owner", "the plugin migration owner is "+r.App+", which must have no DDL rights in the plugin database",
			"pass --plugin-migrate-db with a distinct owner")
	}
	// C4 the owner can enter the sweep role (in-tree eventtriggers migrations SET LOCAL ROLE it).
	var ownerSet bool
	if err := q.QueryRowContext(ctx, `SELECT pg_catalog.pg_has_role(current_user, $1::name, 'SET')`, r.Sweep).Scan(&ownerSet); err != nil {
		return err
	}
	if !ownerSet {
		return fail("owner-sweep", owner+" cannot SET ROLE "+r.Sweep+", which plugin migrations such as eventtriggers do",
			"GRANT "+r.Sweep+" TO "+owner+" WITH INHERIT FALSE, SET TRUE")
	}
	// C5 the owner can create and grant.
	var dbCreate, anyMissing, schemaPresent, schemaOK bool
	if err := q.QueryRowContext(ctx, `SELECT pg_catalog.has_database_privilege(current_user, current_database(), 'CREATE'),
		(to_regnamespace('cleat') IS NULL OR to_regnamespace('admin') IS NULL OR to_regnamespace($1::text) IS NULL),
		to_regnamespace($1::text) IS NOT NULL,
		coalesce((SELECT pg_catalog.has_schema_privilege(current_user, n.oid, 'CREATE') AND pg_catalog.has_schema_privilege(current_user, n.oid, 'USAGE WITH GRANT OPTION')
		            FROM pg_catalog.pg_namespace n WHERE n.nspname = $1::name), false)`, schema).Scan(&dbCreate, &anyMissing, &schemaPresent, &schemaOK); err != nil {
		return err
	}
	remedy := "the plugin migration owner must own the plugin database, or own schema " + schema + " and every object in it (PostgreSQL 16 or later)"
	if schema == "public" {
		remedy = "with --schema public the plugin migration owner must own the plugin database (PostgreSQL 16 or later)"
	}
	if anyMissing && !dbCreate {
		return fail("owner-create", owner+" lacks CREATE on the plugin database and a managed schema does not exist yet", remedy)
	}
	if schemaPresent && !schemaOK {
		return fail("owner-create", owner+" lacks CREATE or USAGE WITH GRANT OPTION on schema "+schema, remedy)
	}
	// C6 no foreign-owned objects; extension members excluded.
	rows, err := q.QueryContext(ctx, `
WITH objs(label, owner) AS (
  SELECT 'schema ' || n.nspname::text, n.nspowner FROM pg_catalog.pg_namespace n
   WHERE n.nspname IN ('cleat'::name, 'admin'::name, $1::name) AND `+extMember("pg_namespace", "n.oid")+`
  UNION ALL
  SELECT n.nspname::text || '.' || c.relname::text, c.relowner
    FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
   WHERE c.relkind IN ('r','p','v','m','f','S')
     AND (n.nspname = $1::name OR (n.nspname = 'admin' AND c.relname = 'plugin_tables'))
     AND `+extMember("pg_class", "c.oid")+`
  UNION ALL
  SELECT n.nspname::text || '.' || p.proname::text || '()', p.proowner
    FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
   WHERE (n.nspname = $1::name OR (n.nspname = 'cleat' AND p.proname = 'assert_tenant_set'))
     AND `+extMember("pg_proc", "p.oid")+`)
SELECT o.label, r.rolname::text FROM objs o JOIN pg_catalog.pg_roles r ON r.oid = o.owner
 WHERE NOT pg_catalog.pg_has_role(current_user, o.owner, 'USAGE')
 ORDER BY 1 LIMIT 10`, schema)
	if err != nil {
		return err
	}
	defer rows.Close()
	var foreign []string
	for rows.Next() {
		var label, own string
		if err := rows.Scan(&label, &own); err != nil {
			return err
		}
		foreign = append(foreign, label+" ("+own+")")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(foreign) > 0 {
		return fail("foreign-owner", owner+" cannot act as the owner of: "+strings.Join(foreign, ", "),
			"transfer them to "+owner+", or run the plugin migration as their owner")
	}
	return nil
}

// runPostgresPluginDatabaseSetup is RunMigrations' prologue for a separate
// plugin database: session, preconditions, bootstrap. It returns the pinned
// session for the plugin loop and its release.
func runPostgresPluginDatabaseSetup(ctx context.Context, db *sql.DB, schema string, r bootstrapRoles) (migrationSession, func(), error) {
	conn, release, err := pluginDatabaseSession(ctx, db, schema)
	if err != nil {
		return nil, nil, err
	}
	if err := checkPostgresPluginDatabasePreconditions(ctx, conn, r, schema); err != nil {
		release()
		return nil, nil, err
	}
	if err := runBootstrapTx(ctx, conn, postgresPluginDatabaseBootstrap(schema, r), schema, r); err != nil {
		release()
		return nil, nil, err
	}
	return conn, release, nil
}
