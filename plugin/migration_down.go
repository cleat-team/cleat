package plugin

// Migration.Down finally has a caller. cleat#1290.
//
// Eighteen plugins populate it across twenty-nine sites, fourteen of them
// assert it is non-empty in their own tests across twenty-one assertions, and
// until now NOTHING read it: `git grep '\.Down' -- '*.go'` returned only
// plugin.DownloadWASM, a substring match. Plugin authors have been writing
// rollback SQL that no code path could execute, and their test suites have been
// enforcing that they keep doing it.
//
// Note the method used to establish that, because the obvious one is wrong:
// `git grep -E '\.Down\b'` matches NOTHING under git grep, which does not
// support \b -- so the absence of readers reads identically to a broken
// pattern. The control was the same pattern against .UpMySQL, which is
// demonstrably read, and also returned zero.
//
// WHAT THIS DELIBERATELY REFUSES TO DO is as important as what it does.
// Reversing some of a plugin's migrations and not the rest leaves a schema that
// is neither the old shape nor the new one, and no later run can tell which
// half it is looking at. So the whole operation is checked before any statement
// executes, and a gap is a refusal rather than a partial teardown.

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/internal/pinnedtx"
)

// DownResult reports what a reversal did.
type DownResult struct {
	// Reversed lists the versions whose Down ran, newest first -- the order
	// they were applied in, backwards.
	Reversed []int

	// TenantScopedTables lists the tables those migrations had declared. Not
	// "tables dropped": the Down SQL is the plugin author's, and whether it
	// drops every table it created is their contract, not this function's
	// claim.
	TenantScopedTables []string
}

// RunDownMigrations reverses a plugin's applied migrations, newest first.
//
// others is the rest of the loaded plugin set, used for the collision check
// below. Pass the full set; the target is skipped by name.
//
// Every reversal runs in its own transaction, with the tracking row deleted in
// the same one: a Down that succeeds and a tracking row that survives would
// make the migration un-re-appliable, and the reverse would make it run twice.
// ON A PINNED SESSION, exactly as RunMigrations runs. cleat#1307/#1362.
//
// That guarantee is real on PostgreSQL and SQL Server, which both support
// transactional DDL, and best-effort ORDERING ONLY on MySQL, which auto-commits
// each DDL statement regardless of an enclosing BEGIN/COMMIT: a multi-statement
// Down that fails partway through a CREATE/DROP sequence there still leaves
// whatever DDL already ran in place. The tracking row is not misleading in that
// case, but the transaction is not what saves it there -- an implicit commit
// from the first DDL statement ends it. What saves it is ORDERING: the row is
// only ever deleted AFTER every statement of the Down SQL before it has
// already succeeded, so a partial MySQL teardown is correctly left recorded as
// applied, not silently forgotten -- but "applied" then means "Down did not
// finish", not "the schema matches a clean install". cleat-review's own MySQL
// probe (cleat#2850's review) confirms this directly: run with NO transaction
// at all, it still leaves the tracking row applied, because the code never
// reaches the delete until the Down SQL has returned success. cleat#2850: until this
// paragraph and the transaction below existed, this comment claimed the
// stronger guarantee on all three dialects while the Phase 2 loop wrapped
// nothing in a transaction at all, so an interrupted Postgres or SQL Server
// reversal could ALSO leave a partial teardown -- the exact defect this
// sentence was written to rule out. cleat#2822's Version 8 hit the MSSQL
// instance of that gap directly (DownMSSQL dropped an index, then failed on a
// DROP COLUMN blocked by an unnamed default constraint, leaving the index
// dropped and the column not); that PR fixed the one migration, this one
// closes the general case for the two dialects it can be closed for.
//
// The first version used db.QueryRowContext and db.BeginTx directly, on
// whatever pool connection came back. That was wrong in a way local runs could
// not show: RunMigrations does its work on a session with
// `SET search_path = <schema>, pg_temp`, so plugin_migrations and every plugin
// table live in the CONFIGURED schema -- while a pool connection resolves
// `"$user", public`. Locally the role is postgres with no schema of that name,
// so the two coincide. In CI the role is `cleat` against a database with a
// `cleat` schema, so this read a different plugin_migrations, found nothing
// applied, and returned "nothing to do" -- which is why all three tests failed
// with the reversal silently doing nothing rather than with an error.
//
// Using the same helper rather than repeating the pin also inherits the
// advisory lock, so a reversal cannot interleave with another worker applying
// migrations.
func RunDownMigrations(ctx context.Context, db *sql.DB, dialect Dialect, target *LoadedPlugin, others []*LoadedPlugin, opts ...MigrationOption) (*DownResult, error) {
	if db == nil {
		return nil, fmt.Errorf("plugin: RunDownMigrations needs a database")
	}
	if target == nil || target.Plugin == nil {
		return nil, fmt.Errorf("plugin: RunDownMigrations needs a plugin")
	}
	name := target.Plugin.Info().Name

	var cfg migrationOptions
	for _, opt := range opts {
		opt(&cfg)
	}
	// Defaulted and validated exactly as RunMigrations does. Passing an empty
	// schema through makes pluginMigrationSession emit
	// `CREATE SCHEMA IF NOT EXISTS ` and fail with a syntax error at column 29
	// -- which is how this omission announced itself.
	if cfg.schema == "" {
		cfg.schema = "public"
	}
	if !plainIdentifier.MatchString(cfg.schema) {
		return nil, fmt.Errorf(
			"plugin: schema %q is not a plain identifier", cfg.schema)
	}
	session, release, err := pluginMigrationSession(ctx, db, dialect, cfg.schema)
	if err != nil {
		return nil, err
	}
	defer release()

	// The tracking table is created ON THE SESSION, exactly as RunMigrations
	// does it, and for a reason CI found and three local reproductions did not.
	//
	// A caller that creates plugin_migrations itself does so on a POOL
	// connection, which resolves `"$user", public`. Where a schema named after
	// the connecting role exists -- and migration 001 creates one called
	// `cleat`, which is also CI's database and role name -- the pool writes
	// cleat.plugin_migrations while this session reads public, and the check
	// below fails with
	//
	//	pq: relation "plugin_migrations" does not exist (42P01)
	//
	// Creating it here means the table this function reads is the table this
	// function made, in the schema it pinned. It also makes a never-applied
	// plugin a genuine no-op rather than an error, which is what
	// RunDownMigrations promises for one.
	if err := execSQLStatements(ctx, session.ExecContext, createPluginMigrationsTableSQL(dialect)); err != nil {
		return nil, fmt.Errorf("plugin: create migrations table: %w", err)
	}

	// HasMigrations, the same assertion RunMigrations makes. A plugin without
	// it declares no schema, so there is nothing to reverse and that is not an
	// error.
	withMigs, ok := target.Plugin.(HasMigrations)
	if !ok {
		return &DownResult{}, nil
	}
	migs := append([]Migration(nil), withMigs.Migrations()...)
	if len(migs) == 0 {
		return &DownResult{}, nil
	}
	// Newest first. Applied order reversed, so a migration that depends on an
	// earlier one is undone before the thing it depends on.
	sort.Slice(migs, func(i, j int) bool { return migs[i].Version > migs[j].Version })

	// ---- Phase 1: decide, touching nothing ----
	//
	// Both checks below are refusals, and both run before any statement, so a
	// refusal leaves the schema exactly as it was.

	var applied []Migration
	for _, m := range migs {
		var exists bool
		if err := session.QueryRowContext(ctx, checkPluginMigrationSQL(dialect), name, m.Version).Scan(&exists); err != nil {
			return nil, fmt.Errorf("plugin %s: check migration %d: %w", name, m.Version, err)
		}
		if exists {
			applied = append(applied, m)
		}
	}
	if len(applied) == 0 {
		return &DownResult{}, nil
	}

	// A GAP IS A REFUSAL. An applied migration with no Down cannot be reversed,
	// and reversing the ones around it would leave the schema in a state no
	// later run can identify.
	//
	// BUT ONLY WHERE THERE IS DDL TO UNDO, and that exception is not
	// hypothetical: kvstore v2 is `{Version: 2, TenantScoped: ["kv_store"]}` --
	// no Up, no Down, existing only to mark an existing table tenant-scoped
	// (cleat#1277). RunMigrations records it as applied regardless, so a check
	// that asked only "is Down empty" refused kvstore outright. Found by
	// running this against the real plugin set rather than against fixtures:
	// every fixture I wrote had an Up.
	//
	// A migration that created nothing has nothing to drop. Requiring Down for
	// it would make one plugin permanently un-uninstallable for declaring a
	// property rather than a table.
	var gaps []string
	for _, m := range applied {
		// PER DIALECT: a migration that does nothing HERE has nothing to
		// reverse here, even if it changes the schema elsewhere.
		if strings.TrimSpace(upFor(m, dialect)) == "" {
			continue
		}
		if strings.TrimSpace(downFor(m, dialect)) == "" {
			gaps = append(gaps, fmt.Sprintf("%d", m.Version))
		}
	}
	if len(gaps) > 0 {
		return nil, fmt.Errorf(
			"plugin %s: cannot reverse: version(s) %s are applied and declare no Down. "+
				"Reversing the rest would leave a schema that is neither shape, so nothing "+
				"has been changed. Add Down for those versions, or drop the plugin's tables "+
				"by hand", name, strings.Join(gaps, ", "))
	}

	// AND A SHARED TABLE IS A REFUSAL. Plugin tables live in one flat namespace
	// (cleat#1288), so two plugins can declare the same name and this function
	// cannot tell whose rows a DROP would take. admin.plugin_tables is
	// populated -- plugin.RunMigrations records the tables migrations declare
	// TenantScoped (cleat#1289) -- but only with that subset:
	// RegisterPluginTables, the writer of the rest, has no production caller.
	// So the check is made against the loaded set, which is the information
	// actually available here. This said "is never populated" until cleat#3081,
	// which RunMigrations had already stopped making true.
	claimed := map[string][]string{}
	for _, m := range applied {
		for _, t := range m.TenantScoped {
			claimed[t] = append(claimed[t], name)
		}
	}
	for _, o := range others {
		if o == nil || o.Plugin == nil || o.Plugin.Info().Name == name {
			continue
		}
		otherMigs, ok := o.Plugin.(HasMigrations)
		if !ok {
			continue
		}
		for _, m := range otherMigs.Migrations() {
			for _, t := range m.TenantScoped {
				if _, ours := claimed[t]; ours {
					return nil, fmt.Errorf(
						"plugin %s: cannot reverse: it declares table %q, and so does plugin "+
							"%s. Dropping it would take the other plugin's rows with it. "+
							"Nothing has been changed (cleat#1288)",
						name, t, o.Plugin.Info().Name)
				}
			}
		}
	}

	// ---- Phase 2: execute ----
	res := &DownResult{}
	for _, m := range applied {
		// pinnedtx.Begin, not session.BeginTx(ctx, ...): on the pinned
		// PostgreSQL connection a ctx that ends mid-reversal must not have
		// database/sql close the connection from another goroutine while
		// release() is still using it (cleat#2215) -- the same reason
		// RunMigrations' own per-migration transaction uses it, just above in
		// this package. Statements below still take ctx.
		//
		// One transaction per VERSION, not one for the whole loop: a later
		// version's Down failing must not roll back an earlier version's
		// already-committed reversal, which res.Reversed already promised the
		// caller happened (the error message below reports it by name).
		tx, err := pinnedtx.Begin(ctx, session, nil)
		if err != nil {
			return res, fmt.Errorf("plugin %s: reversing %d: begin: %w", name, m.Version, err)
		}
		// A safety net, not the mechanism: every path below rolls back or
		// commits explicitly, and Rollback after Commit is a no-op
		// (sql.ErrTxDone). See RunMigrations' identical comment for why this
		// matters on a pinned connection specifically -- cleat#2215's review
		// hung the plugin suite to its timeout with this omitted.
		defer func() { _ = tx.Rollback() }()

		// Untrack a no-DDL migration without executing any Down SQL: there is
		// no Down to run, and leaving the row would make it un-re-appliable.
		// Still transactional -- unregisterTenantScopedTables and
		// unapplyTenantScoping are DML/DDL of their own (cleat#1277 kvstore
		// v2 declares TenantScoped with no Up or Down at all), and the
		// untrack must not survive if either fails partway.
		if !declaresDDL(m) {
			if _, err := tx.ExecContext(ctx, deletePluginMigrationSQL(dialect), name, m.Version); err != nil {
				_ = tx.Rollback()
				return res, fmt.Errorf("plugin %s: untracking %d: %w", name, m.Version, err)
			}
			if err := unregisterTenantScopedTables(ctx, tx.ExecContext, dialect, cfg.schema, name, m.TenantScoped); err != nil {
				_ = tx.Rollback()
				return res, err
			}
			if err := unapplyTenantScoping(ctx, tx.ExecContext, dialect, m.TenantScoped); err != nil {
				_ = tx.Rollback()
				return res, err
			}
			if err := tx.Commit(); err != nil {
				return res, fmt.Errorf("plugin %s: untracking %d: commit: %w", name, m.Version, err)
			}
			res.Reversed = append(res.Reversed, m.Version)
			// A no-DDL migration that declared TenantScoped tables still
			// un-scoped those tables above, so they belong in the result
			// exactly as a DDL migration's do. Dropping them here under-reports
			// what --uninstall-plugin un-scoped for every declaration-only
			// plugin (cleat#1277 kvstore v2 is the shape).
			res.TenantScopedTables = append(res.TenantScopedTables, m.TenantScoped...)
			continue
		}
		// A migration with SQL for another dialect and none for THIS one did
		// nothing here: RunMigrations recorded it as applied without running it,
		// applied no tenant scoping and registered no table (the "no ... migration
		// -- skipping" path above). So there is nothing to reverse, and downFor
		// would be wrong to try: it falls back to Down, which is written for the
		// dialect that DID run the Up. pgvector's version 2 is
		// `ALTER TABLE pgvector_collections ...`, and run on MySQL or SQL Server,
		// where that table never existed, it fails the whole uninstall
		// (cleat#3890). Untrack only, as for a migration with no DDL at all, but
		// without un-scoping: unlike a declaration-only migration, the skipped
		// Up applied none.
		//
		// AFTER the declaresDDL branch, not folded into it: a declaration-only
		// migration (kvstore v2) has no Up on ANY dialect and must still un-scope.
		//
		// PostgreSQL never takes RunMigrations' skip branch, so there an empty Up
		// with a TenantScoped declaration DID apply its policy, and falls through
		// to the un-scoping path below rather than being untracked here.
		if strings.TrimSpace(upFor(m, dialect)) == "" && !(dialect == DialectPostgres && len(m.TenantScoped) > 0) {
			if _, err := tx.ExecContext(ctx, deletePluginMigrationSQL(dialect), name, m.Version); err != nil {
				_ = tx.Rollback()
				return res, fmt.Errorf("plugin %s: untracking %d: %w", name, m.Version, err)
			}
			if err := tx.Commit(); err != nil {
				return res, fmt.Errorf("plugin %s: untracking %d: commit: %w", name, m.Version, err)
			}
			res.Reversed = append(res.Reversed, m.Version)
			continue
		}
		// Down and its untracking go through the TRANSACTION on the pinned
		// SESSION, not the session directly: a pool transaction would resolve
		// unqualified names against a different search_path and drop nothing,
		// which is the bug this whole function had, and no transaction at all
		// is cleat#2850 -- a later statement in a multi-statement Down failing
		// after an earlier one already ran leaves a partial teardown that
		// PostgreSQL and SQL Server can otherwise roll back. It does not on
		// MySQL, which auto-commits DDL per statement regardless of the
		// wrapping transaction; see this function's doc comment.
		//
		// execSQLStatements, not a single tx.ExecContext(ctx, downFor(...)):
		// RunMigrations' own Up path already splits a migration's SQL into
		// individual statements before executing (the line above this one
		// does exactly that for the migrations-table DDL), because MySQL's
		// production DSN carries no CLIENT_MULTI_STATEMENTS flag and a
		// multi-statement Down -- the PREPARE/EXECUTE/DEALLOCATE idiom this
		// package's own migrations use to guard a conditional DDL -- fails
		// the whole statement at the SECOND `;` with a syntax error, on the
		// SQL after it rather than anything wrong with that SQL itself. The
		// Down path called ExecContext directly and never split, so it
		// worked only on however many single-statement Downs happened to be
		// written and had never been exercised end-to-end against a
		// multi-statement one until TestUninstallSchedulerBackupOnEveryDialect
		// (cleat#2247) reversed v5's pre-existing DownMySQL for the first
		// time. cleat-review's own CI, not a local run, is what caught it:
		// CI's CLEAT_TEST_MYSQL carries no multiStatements=true and a local
		// DSN typed by hand easily does.
		if err := unapplyTenantScoping(ctx, tx.ExecContext, dialect, m.TenantScoped); err != nil {
			_ = tx.Rollback()
			return res, err
		}
		if err := execSQLStatements(ctx, tx.ExecContext, downFor(m, dialect)); err != nil {
			_ = tx.Rollback()
			return res, fmt.Errorf("plugin %s: reversing %d: %w\n\nVersions already reversed: %v",
				name, m.Version, err, res.Reversed)
		}
		if _, err := tx.ExecContext(ctx, deletePluginMigrationSQL(dialect), name, m.Version); err != nil {
			_ = tx.Rollback()
			return res, fmt.Errorf("plugin %s: untracking %d: %w", name, m.Version, err)
		}
		if err := unregisterTenantScopedTables(ctx, tx.ExecContext, dialect, cfg.schema, name, m.TenantScoped); err != nil {
			_ = tx.Rollback()
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, fmt.Errorf("plugin %s: reversing %d: commit: %w", name, m.Version, err)
		}
		res.Reversed = append(res.Reversed, m.Version)
		res.TenantScopedTables = append(res.TenantScopedTables, m.TenantScoped...)
	}
	return res, nil
}

// deletePluginMigrationSQL removes a tracking row so the migration can be
// applied again. Mirrors insertPluginMigrationSQL's dialect handling.
func deletePluginMigrationSQL(d Dialect) string {
	switch d {
	case DialectMySQL:
		return `DELETE FROM plugin_migrations WHERE plugin_name = ? AND version = ?`
	case DialectMSSQL:
		return `DELETE FROM plugin_migrations WHERE plugin_name = @p1 AND version = @p2`
	default:
		return `DELETE FROM plugin_migrations WHERE plugin_name = $1 AND version = $2`
	}
}

// declaresDDL reports whether a migration creates anything a Down could undo.
//
// A migration may legitimately carry only TenantScoped -- declaring that an
// existing table's rows belong to a tenant, which applyTenantScoping turns into
// row-level security. kvstore v2 is exactly that shape. Such a migration has no
// schema to reverse, so it needs no Down and must not block a reversal.
func declaresDDL(m Migration) bool {
	return strings.TrimSpace(m.Up) != "" ||
		strings.TrimSpace(m.UpMySQL) != "" ||
		strings.TrimSpace(m.UpMSSQL) != ""
}

// upFor and downFor select the SQL this dialect actually runs.
//
// A migration can be dialect-specific in BOTH directions, and the pair has to
// agree: requiring a Down from a migration that does nothing on this dialect
// would refuse a reversal over a version that changed nothing here, which is
// the same defect declaresDDL was written to avoid one level up. cleat#1622.
func upFor(m Migration, dialect Dialect) string {
	switch dialect {
	case DialectMySQL:
		if strings.TrimSpace(m.UpMySQL) != "" {
			return m.UpMySQL
		}
		return ""
	case DialectMSSQL:
		if strings.TrimSpace(m.UpMSSQL) != "" {
			return m.UpMSSQL
		}
		return ""
	}
	return m.Up
}

func downFor(m Migration, dialect Dialect) string {
	switch dialect {
	case DialectMySQL:
		if strings.TrimSpace(m.DownMySQL) != "" {
			return m.DownMySQL
		}
	case DialectMSSQL:
		if strings.TrimSpace(m.DownMSSQL) != "" {
			return m.DownMSSQL
		}
	}
	return m.Down
}
