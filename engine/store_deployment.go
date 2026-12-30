package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// LoadWASM returns the compiled WASM bytes for a workflow definition. For a definition installed from a
// library the bytes are the library member's, and they are returned only if they hash to the digest the
// member records: otherwise the result is an *LibraryMemberDigestMismatchError (ErrLibraryMemberDigestMismatch)
// and no bytes (cleat#3630).
func (s *PostgresStore) LoadWASM(ctx context.Context, defName string, defVersion int) ([]byte, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("load wasm: begin: %w", err)
	}
	defer tx.Rollback()

	var wasmBytes []byte
	var library sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT wasm_bytes, library FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3
	`, defName, defVersion, s.tenantID).Scan(&wasmBytes, &library)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("wasm not found: %s v%d", defName, defVersion)
	}
	if err != nil {
		return nil, fmt.Errorf("load wasm: %w", err)
	}
	if library.Valid {
		// An installed library definition has no bytes of its own: it names an
		// immutable member of a published library (cleat#3540). A second read,
		// and only for such a row, so an ordinary definition never touches the
		// library schema and does not depend on the role's grant on it.
		var recorded string
		if err := tx.QueryRowContext(ctx, `
			SELECT wasm_bytes, wasm_sha256 FROM library.members WHERE library = $1 AND name = $2 AND version = $3
		`, library.String, defName, defVersion).Scan(&wasmBytes, &recorded); err != nil {
			return nil, libraryMemberReadError("load wasm", library.String, defName, defVersion, err)
		}
		// The bytes are checked against the digest recorded beside them (cleat#3630). ck_members_digest makes
		// a mismatch impossible while it stands, so this only fires after a table owner removed it.
		if err := verifyLibraryMemberDigest(library.String, defName, defVersion, recorded, wasmBytes); err != nil {
			return nil, err
		}
	}
	return wasmBytes, tx.Commit()
}

// GetWASMLength returns the byte length of the stored WASM binary.

func (s *PostgresStore) GetWASMLength(ctx context.Context, defName string, defVersion int) (int64, error) {
	// In an RLS transaction, like LoadWASM above, rather than on a bare
	// connection.
	//
	// This ran on s.db with no cleat.tenant_id set, so on the role the engine
	// is meant to run as (cleat_app, 1.10) the
	// policy on workflow_defs could not be evaluated and the call failed with
	//
	//	pq: invalid input syntax for type uuid: "" (22P02)
	//
	// every time. That is not a leak but it is not harmless either: the one
	// caller is Worker.loadWASM, which uses the length as a cache-freshness
	// check on every cache hit, and treats an error as "keep serving the
	// cache". So on PostgreSQL a redeployed definition was never picked up by
	// a worker with a warm cache -- the staleness check could not fire.
	// IMPROVEMENT-PLAN 3.11.
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("get wasm length: begin: %w", err)
	}
	defer tx.Rollback()

	var length sql.NullInt64
	var library sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT length(wasm_bytes), library FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3`,
		defName, defVersion, s.tenantID).Scan(&length, &library); err != nil {
		return 0, err
	}
	if library.Valid {
		// The member's stored length, checked against its bytes when it was
		// published, so a library definition is validated without reading them.
		var memberLength int64
		if err := tx.QueryRowContext(ctx, `
			SELECT wasm_length FROM library.members WHERE library = $1 AND name = $2 AND version = $3
		`, library.String, defName, defVersion).Scan(&memberLength); err != nil {
			return 0, libraryMemberReadError("get wasm length", library.String, defName, defVersion, err)
		}
		return memberLength, tx.Commit()
	}
	return length.Int64, tx.Commit()
}

// TraceWorkflow sets the W3C trace_id on a workflow instance.

func (s *PostgresStore) TraceWorkflow(ctx context.Context, workflowID, traceID string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("trace workflow: begin: %w", err)
	}
	defer tx.Rollback()

	// trace_id is written exactly once, here. It was mirrored onto
	// workflow_payloads in cleat#3245 Phase 3 step 3 piece F; since B1b it is
	// written to workflow_payloads only, which is where every reader reads it.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_payloads SET trace_id = $2 WHERE id = $1
	`, workflowID, traceID); err != nil {
		return fmt.Errorf("trace workflow: %w", err)
	}
	return tx.Commit()
}

// ResolveTenantFromAPIKey looks up a tenant UUID by API key hash.
//
// Mirrors auth.TenantStore.ResolveTenantFromAPIKey's expiry clause
// (auth/tenant_store.go) -- cleat#2352 enforced expiry there but never
// touched this store, so an expired key authenticated against any host that
// wires an engine store directly instead of auth.TenantStore. cleat#2370.
func (s *PostgresStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	tenantID, _, err := s.ResolveAPIKey(ctx, keyHash)
	return tenantID, err
}

// ResolveAPIKey is ResolveTenantFromAPIKey plus the key's own id (cleat#3623), the one statement both
// answer through. It satisfies auth.KeyResolver, and answers through ResolveAPIKeyGrant, dropping the grant.
func (s *PostgresStore) ResolveAPIKey(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, err error) {
	tenantID, keyID, _, _, _, _, err = s.ResolveAPIKeyGrant(ctx, keyHash)
	return tenantID, keyID, err
}

// ResolveAPIKeyGrant is ResolveAPIKey plus the key's act_on_behalf grant (cleat#4514 S3), read in the same
// statement. It satisfies auth.GrantResolver; the grant comes back as plain values because auth and engine
// import neither each other. actOnBehalf is false for a key with no grant (a NULL or false flag).
func (s *PostgresStore) ResolveAPIKeyGrant(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, actOnBehalf bool, issuer, audience string, maxAgeSeconds int64, err error) {
	var (
		flag    sql.NullBool
		gIssuer sql.NullString
		gAud    sql.NullString
		gMaxAge sql.NullInt64
	)
	err = s.db.QueryRowContext(ctx,
		`SELECT tenant_id, key_id, act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys
		 WHERE key_hash = $1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > now())`, keyHash).Scan(&tenantID, &keyID, &flag, &gIssuer, &gAud, &gMaxAge)
	if err != nil {
		return uuid.Nil, uuid.Nil, false, "", "", 0, err
	}
	return tenantID, keyID, flag.Valid && flag.Bool, gIssuer.String, gAud.String, gMaxAge.Int64, nil
}

// LoadWorkflowMaxMemoryMB implements WorkflowMemoryLimitReader.
func (s *PostgresStore) LoadWorkflowMaxMemoryMB(ctx context.Context, defName string, defVersion int) (int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("load workflow memory limit: begin: %w", err)
	}
	defer tx.Rollback()

	var maxMemoryMB int
	err = tx.QueryRowContext(ctx, `
		SELECT max_memory_mb FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3
	`, defName, defVersion, s.tenantID).Scan(&maxMemoryMB)
	if err == sql.ErrNoRows {
		return 0, err
	}
	if err != nil {
		return 0, fmt.Errorf("load workflow memory limit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("load workflow memory limit: commit: %w", err)
	}
	return maxMemoryMB, nil
}

// LoadWorkflowConfig returns configuration for a workflow definition.

func (s *PostgresStore) LoadWorkflowConfig(ctx context.Context, defName string, defVersion int) (int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("load workflow config: begin: %w", err)
	}
	defer tx.Rollback()

	var maxHistoryLength int
	err = tx.QueryRowContext(ctx, `
		SELECT max_history_length FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3
	`, defName, defVersion, s.tenantID).Scan(&maxHistoryLength)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s v%d", ErrWorkflowDefNotFound, defName, defVersion)
	}
	if err != nil {
		return 0, fmt.Errorf("load workflow config: %w", err)
	}
	return maxHistoryLength, tx.Commit()
}

// LoadDAGSpec returns the dag_spec JSON for a workflow definition, or nil if none.

func (s *PostgresStore) LoadDAGSpec(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("load dag_spec: begin: %w", err)
	}
	defer tx.Rollback()

	// *[]byte, not json.RawMessage. dag_spec is `JSONB DEFAULT NULL`
	// (001_schema.sql:202) and json.RawMessage does not implement sql.Scanner,
	// so a NULL fails the scan outright:
	//
	//	sql: Scan error on column index 0, name "dag_spec": unsupported Scan,
	//	storing driver.Value type <nil> into type *jsontext.Value
	//
	// Every workflow that is not a DAG has a NULL there, which is nearly all of
	// them, so GET /api/workflows/{id}/dag answered with that raw driver error.
	// The doc comment above already promised "or nil if none"; the code could
	// not deliver it. MySQL (mysql_ops.go:683) and SQL Server
	// (mssql_deployment.go:81) both got this right; PostgreSQL alone did not,
	// which is the dialect nearly everyone runs.
	var raw *[]byte
	err = tx.QueryRowContext(ctx, `
		SELECT dag_spec FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3
	`, defName, defVersion, s.tenantID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s v%d", ErrWorkflowDefNotFound, defName, defVersion)
	}
	if err != nil {
		return nil, fmt.Errorf("load dag_spec: %w", err)
	}
	if raw == nil {
		return nil, tx.Commit()
	}
	return json.RawMessage(*raw), tx.Commit()
}

// ListVersions returns all deployed versions of a workflow.

func (s *PostgresStore) ListVersions(ctx context.Context, defName string) ([]int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("list versions: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT version FROM workflow_defs WHERE name = $1 AND tenant_id = $2 ORDER BY version DESC
	`, defName, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("list versions: %w", err)
	}
	defer rows.Close()

	var versions []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return versions, tx.Commit()
}

// DeployWorkflowDef inserts or updates a workflow definition.

func (s *PostgresStore) DeployWorkflowDef(ctx context.Context, def *WorkflowDef) error {
	keys, err := CanonicalSortableStateKeys(def.SortableStateKeys)
	if err != nil {
		return err
	}
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("deploy workflow def: begin: %w", err)
	}
	defer tx.Rollback()
	if keys != nil {
		if err := checkPostgresSortableStateKeysDeploy(ctx, tx, keys); err != nil {
			return err
		}
	}

	// json.Marshal of a nil map returns the four bytes "null", not nil, so the
	// guard this replaced -- `if pluginDepsJSON == nil` -- could never fire and
	// every workflow that declares no plugin dependencies stored the literal
	// `null`. PostgreSQL JSONB and MySQL JSON both accept a bare JSON scalar, so
	// nothing noticed; SQL Server's ISJSON does not (`ISJSON('null')` = 0),
	// which is how the CHECK constraint in migrations/mssql/036 found it.
	//
	// An error is folded in for the same reason the default exists: the column
	// is NOT NULL DEFAULT '{}' on all three dialects, so "no dependencies" has
	// one spelling and it is not `null`.
	pluginDepsJSON, err := json.Marshal(def.PluginDeps)
	if err != nil || len(pluginDepsJSON) == 0 || string(pluginDepsJSON) == "null" {
		pluginDepsJSON = []byte("{}")
	}

	// entry_point_schemas is nullable with no default
	// (migrations/postgres/001_schema.sql; it arrived in the retired
	// 006_entry_point_schemas.sql, folded in by #3358), unlike plugin_deps above: "no schema was computed" is a real state, and a
	// nil []byte parameter binds to SQL NULL rather than the literal `null`
	// json.Marshal(nil map) would produce -- so, unlike pluginDepsJSON, nothing
	// here needs to fold an empty/erroring marshal into a placeholder value.
	var entryPointSchemasJSON []byte
	if len(def.EntryPointSchemas) > 0 {
		entryPointSchemasJSON, err = json.Marshal(def.EntryPointSchemas)
		if err != nil {
			return fmt.Errorf("deploy workflow def: marshal entry point schemas: %w", err)
		}
	}

	// The definition records the tenant that deployed it.
	//
	// This line used to be a literal `tenantID :=
	// "00000000-0000-0000-0000-000000000000"`, ignoring s.tenantID, so every
	// definition every tenant deployed was written as the default tenant's --
	// and this table's RLS policy USED TO admit the default tenant by design
	// (`tenant_id = cleat.assert_tenant_set() OR tenant_id = '000…'`, for
	// shared definitions), so every definition was a shared definition.
	// IMPROVEMENT-PLAN 3.12.
	//
	// THAT OR CLAUSE IS GONE. #594 (§3.77, D7, 2026-09-02) made definition
	// names per-tenant and removed it from `tenant_isolation_defs` along
	// with `ErrWorkflowDefOwnedByAnotherTenant` -- the policy today is
	// exactly `tenant_id = cleat.assert_tenant_set()`, with no default-tenant
	// exemption on any dialect. A definition owned by the default tenant is
	// readable ONLY when the session's tenant is also the default tenant.
	// cleat#2620: a CHANGELOG entry from before #594 still describes the old
	// behaviour as current.
	tenantID := s.tenantID

	// cleat#3497: this tenant's own redeploy of a version with open runs may not
	// replace its bytes. See engine/workflow_def_replacement.go for the rule.
	if _, err := checkWorkflowDefReplacementPostgres(ctx, tx, tenantID, def.Name, def.Version, def.WASMBytes, def.ReplaceUnderOpenRuns, keys); err != nil {
		return err
	}

	// No ownership check: under (tenant_id, name, version) another tenant's
	// definition of the same name is a different row, so there is nothing to
	// adjudicate. The ON CONFLICT below can now only fire for this tenant's own
	// redeploy of the same version, which is an ordinary upsert.
	// IMPROVEMENT-PLAN 3.77.
	queueInsert, queueUpdate := workflowDefTaskQueueParams(def.TaskQueue)
	insertColumns := ""
	insertValues := ""
	args := []any{def.Name, def.Version, def.WASMBytes, def.ABIVersion, def.MinVersion, pluginDepsJSON, def.DisabledAt, def.GCEligible, tenantID, def.MaxHistoryLength, entryPointSchemasJSON, def.InputValidationDisabled, def.Exposure.OrDefault(), queueInsert, queueUpdate, def.CarryForwardOnConflict, def.MaxMemoryMB}
	if keys != nil {
		insertColumns = ", sortable_state_keys"
		insertValues = ", $18"
		var declaration []string
		if len(keys) > 0 {
			declaration = keys
		}
		args = append(args, pq.Array(declaration))
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, min_version, plugin_deps, disabled_at, gc_eligible, tenant_id, max_history_length, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb`+insertColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $17`+insertValues+`)
		ON CONFLICT (tenant_id, name, version) DO UPDATE SET
			wasm_bytes = EXCLUDED.wasm_bytes,
			abi_version = EXCLUDED.abi_version,
			min_version = EXCLUDED.min_version,
			plugin_deps = EXCLUDED.plugin_deps,
			disabled_at = CASE WHEN $16::boolean THEN workflow_defs.disabled_at ELSE EXCLUDED.disabled_at END,
			gc_eligible = CASE WHEN $16::boolean THEN workflow_defs.gc_eligible ELSE EXCLUDED.gc_eligible END,
			max_history_length = EXCLUDED.max_history_length,
			max_memory_mb = EXCLUDED.max_memory_mb,
			entry_point_schemas = EXCLUDED.entry_point_schemas,
			input_validation_disabled = CASE WHEN $16::boolean THEN workflow_defs.input_validation_disabled ELSE EXCLUDED.input_validation_disabled END,
			exposure = CASE WHEN $16::boolean THEN workflow_defs.exposure ELSE EXCLUDED.exposure END,
			task_queue = COALESCE($15::text, workflow_defs.task_queue)
	`, args...)
	if err != nil {
		return fmt.Errorf("deploy workflow def: %w", err)
	}
	if keys != nil {
		if err := s.checkStoredSortableStateKeys(ctx, tx, def, keys); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// preflightWorkflowDefReplacement asks cleat#3497's question for def without writing: would deploying
// these bytes replace a version's WASM under runs that are still open on THIS database. ShardedStore
// asks it of every shard before it writes any (sharded_store_defs.go). The transaction is read-only
// in effect and is rolled back.
func (s *PostgresStore) preflightWorkflowDefReplacement(ctx context.Context, def *WorkflowDef) error {
	keys, err := CanonicalSortableStateKeys(def.SortableStateKeys)
	if err != nil {
		return err
	}
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("preflight workflow def replacement: begin: %w", err)
	}
	defer tx.Rollback()
	if keys != nil {
		if err := checkPostgresSortableStateKeysDeploy(ctx, tx, keys); err != nil {
			return err
		}
	}
	_, err = checkWorkflowDefReplacementPostgres(ctx, tx, s.tenantID, def.Name, def.Version, def.WASMBytes, def.ReplaceUnderOpenRuns, keys)
	return err
}

// beginWorkflowDefPurge runs a purge's DELETE on THIS database and keeps the transaction OPEN, so
// ShardedStore can commit it only once every shard's DELETE has succeeded (cleat#3687). It is the
// statement PurgeWorkflowDef runs, so the question "would this be refused" is the statement itself
// and cannot drift from it: workflow_payloads_def_fkey is NO ACTION, so any run row of the version,
// finished or not, refuses it until retention removes the row.
//
// WHY THE DELETE IS HELD OPEN RATHER THAN ROLLED BACK. The roll-back version answered the question and
// then let go, so a run starting between the answer and the real delete made the real delete fail on
// that shard after the others had already committed. An uncommitted DELETE keeps its row lock, and a
// run insert for the same version has to take a share lock on that row for the foreign key, so the
// insert WAITS for the purge to finish and then fails cleanly because the version is gone. Measured as
// a non-superuser login with row-level security on (the test suite's RLS role) on 2026-11-08: the same-version insert
// waited the full 3 s the DELETE was held, a different version of the same name and a different name
// did not wait at all, and with a run committed first the DELETE refused with the same constraint.
//
// The caller bounds how long this stays open: the transaction is bound to ctx, and database/sql rolls
// it back when ctx ends.
func (s *PostgresStore) beginWorkflowDefPurge(ctx context.Context, name string, version int) (defPurgeHold, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("purge workflow def: begin: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3
	`, name, version, s.tenantID); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("purge workflow def: %w", err)
	}
	return &pgDefPurgeHold{tx: tx}, nil
}

// pgDefPurgeHold is a DELETE that has run and not been committed.
type pgDefPurgeHold struct{ tx *sql.Tx }

func (h *pgDefPurgeHold) commit() error { return h.tx.Commit() }

// rollback is safe after commit: ErrTxDone is the normal answer and is ignored.
func (h *pgDefPurgeHold) rollback() { _ = h.tx.Rollback() }

// ListWorkflowDefs returns all versions of a workflow, ordered by version DESC.
// If name is empty, returns all workflow definitions across all workflows.

func (s *PostgresStore) ListWorkflowDefs(ctx context.Context, name string) ([]WorkflowDef, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workflow defs: begin: %w", err)
	}
	defer tx.Rollback()

	var rows *sql.Rows
	if name == "" {
		rows, err = tx.QueryContext(ctx, `
			SELECT name, version, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
			FROM workflow_defs WHERE tenant_id = $1 ORDER BY name, version DESC
		`, s.tenantID)
	} else {
		rows, err = tx.QueryContext(ctx, `
			SELECT name, version, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
			FROM workflow_defs WHERE name = $1 AND tenant_id = $2 ORDER BY version DESC
		`, name, s.tenantID)
	}
	if err != nil {
		return nil, fmt.Errorf("list workflow defs: %w", err)
	}
	defer rows.Close()

	var defs []WorkflowDef
	for rows.Next() {
		var def WorkflowDef
		var pluginDepsRaw []byte
		var entryPointSchemasRaw []byte
		var createdAt time.Time
		if err := rows.Scan(&def.Name, &def.Version, &def.ABIVersion, &def.MinVersion,
			&pluginDepsRaw, &createdAt, &def.DisabledAt, &def.GCEligible, &entryPointSchemasRaw, &def.InputValidationDisabled, &def.Exposure, &def.TaskQueue, &def.MaxMemoryMB); err != nil {
			return nil, fmt.Errorf("scan workflow def: %w", err)
		}
		def.CreatedAt = createdAt
		if len(pluginDepsRaw) > 0 {
			def.PluginDeps = decodePluginDeps(s.log(), pluginDepsRaw, def.Name, def.Version)
		}
		if def.PluginDeps == nil {
			def.PluginDeps = make(map[string]string)
		}
		def.EntryPointSchemas = decodeEntryPointSchemas(s.log(), entryPointSchemasRaw, def.Name, def.Version)
		defs = append(defs, def)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return defs, tx.Commit()
}

// GetWorkflowDef returns a single workflow definition by name and version.

func (s *PostgresStore) GetWorkflowDef(ctx context.Context, name string, version int) (*WorkflowDef, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("get workflow def: begin: %w", err)
	}
	defer tx.Rollback()

	var def WorkflowDef
	var pluginDepsRaw []byte
	var entryPointSchemasRaw []byte
	var wasmBytes []byte
	var library sql.NullString
	var createdAt time.Time
	err = tx.QueryRowContext(ctx, `
		SELECT name, version, wasm_bytes, library, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
		FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3
	`, name, version, s.tenantID).Scan(&def.Name, &def.Version, &wasmBytes, &library, &def.ABIVersion,
		&def.MinVersion, &pluginDepsRaw, &createdAt, &def.DisabledAt, &def.GCEligible, &entryPointSchemasRaw, &def.InputValidationDisabled, &def.Exposure, &def.TaskQueue, &def.MaxMemoryMB)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, tx.Commit()
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow def: %w", err)
	}
	if library.Valid {
		// WorkflowDef.WASMBytes is the code the definition RUNS, wherever it is
		// stored. The start route resolves an entry point from it to pick the
		// input schema, and for a library definition an empty slice made that
		// resolution fail silently, which skipped input validation altogether.
		if err := tx.QueryRowContext(ctx, `
			SELECT wasm_bytes FROM library.members WHERE library = $1 AND name = $2 AND version = $3
		`, library.String, name, version).Scan(&wasmBytes); err != nil {
			return nil, libraryMemberReadError("get workflow def", library.String, name, version, err)
		}
	}
	def.WASMBytes = wasmBytes
	def.CreatedAt = createdAt
	if len(pluginDepsRaw) > 0 {
		def.PluginDeps = decodePluginDeps(s.log(), pluginDepsRaw, name, version)
	}
	if def.PluginDeps == nil {
		def.PluginDeps = make(map[string]string)
	}
	def.EntryPointSchemas = decodeEntryPointSchemas(s.log(), entryPointSchemasRaw, name, version)
	return &def, tx.Commit()
}

// MarkVersionDeprecated retires a workflow version, or restores it.
//
// IT WRITES BOTH COLUMNS, AND THAT IS THE SAFETY PROPERTY OF cleat#1702's
// SPLIT. `disabled_at` is admission control and `gc_eligible` is collection
// eligibility; deprecating a version means both, which is what `cleatctl
// versions deprecate` has always meant and keeps the operator workflow
// unchanged. What the split removes is a GENERIC writer of `disabled_at` being
// able to arm a deletion.
//
// A PARTIAL WRITE HERE WOULD BE WORSE THAN THE COLUMN IT REPLACED. This
// function also UN-deprecates (the bool), so clearing retirement without
// clearing eligibility leaves a version that is LIVE AND COLLECTABLE -- a state
// neither the old `deprecated` boolean nor either new column can express alone.
// The two writes are therefore one statement in one transaction, and
// engine/gc_eligibility_is_not_retirement_test.go asserts they move together
// rather than trusting the call sites to stay in step.
//
// COALESCE, not a bare now(): re-deprecating an already-disabled version must
// not reset the instant it was disabled.
func (s *PostgresStore) MarkVersionDeprecated(ctx context.Context, name string, version int, deprecated bool) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("mark version deprecated: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		UPDATE workflow_defs
		   SET disabled_at = CASE WHEN $3 THEN COALESCE(disabled_at, now()) ELSE NULL END,
		       gc_eligible = $3
		 WHERE name = $1 AND version = $2 AND tenant_id = $4
	`, name, version, deprecated, s.tenantID)
	if err != nil {
		return fmt.Errorf("mark version deprecated: %w", err)
	}
	return tx.Commit()
}

// PurgeWorkflowDef permanently deletes a workflow definition.

func (s *PostgresStore) PurgeWorkflowDef(ctx context.Context, name string, version int) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("purge workflow def: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		DELETE FROM workflow_defs WHERE name = $1 AND version = $2 AND tenant_id = $3
	`, name, version, s.tenantID)
	if err != nil {
		return fmt.Errorf("purge workflow def: %w", err)
	}
	return tx.Commit()
}

// CountActiveInstances returns the number of instances of a version that are not settled:
// ready, running or terminating. A terminating run is mid-shutdown, running its defer phase,
// which executes guest code (cleat#3506).

func (s *PostgresStore) CountActiveInstances(ctx context.Context, name string, version int) (int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("count active instances: begin: %w", err)
	}
	defer tx.Rollback()

	var count int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_leases l
		JOIN workflow_payloads p ON p.id = l.id
		WHERE p.def_name = $1 AND p.def_version = $2 AND l.tenant_id = $3
		  AND l.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
	`, name, version, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count active instances: %w", err)
	}
	return count, tx.Commit()
}

// GetActiveInstanceCountsByVersion returns a map of "name:version" -> count of instances
// that are not settled (see CountActiveInstances).

func (s *PostgresStore) GetActiveInstanceCountsByVersion(ctx context.Context) (map[string]int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("get active instance counts: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT p.def_name, p.def_version, COUNT(*) as cnt
		FROM workflow_leases l
		JOIN workflow_payloads p ON p.id = l.id
		WHERE l.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND l.tenant_id = $1
		GROUP BY p.def_name, p.def_version
	`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("get active instance counts: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var name string
		var version, count int
		if err := rows.Scan(&name, &version, &count); err != nil {
			return nil, fmt.Errorf("scan active instance count: %w", err)
		}
		key := name + ":" + fmt.Sprintf("%d", version)
		counts[key] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows iteration: %w", err)
	}
	return counts, tx.Commit()
}

// Heartbeat updates the heartbeat timestamp.

func (s *PostgresStore) ResolveLatestVersion(ctx context.Context, defName string) (int, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("resolve latest version: begin: %w", err)
	}
	defer tx.Rollback()

	var version int
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM workflow_defs
		WHERE name = $1 AND disabled_at IS NULL AND tenant_id = $2
	`, defName, s.tenantID).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("resolve latest version: %w", err)
	}
	return version, tx.Commit()
}

// ValidateVersion checks whether a specific workflow definition version
// exists and is not deprecated. Returns true if the version can be used.
//
//	SQL: SELECT EXISTS(SELECT 1 FROM workflow_defs
//	     WHERE name = $1 AND version = $2 AND disabled_at IS NULL AND tenant_id = $3)

func (s *PostgresStore) ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return false, fmt.Errorf("validate version: begin: %w", err)
	}
	defer tx.Rollback()

	var exists bool
	err = tx.QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM workflow_defs
			WHERE name = $1 AND version = $2 AND disabled_at IS NULL AND tenant_id = $3
		)
	`, defName, defVersion, s.tenantID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("validate version: %w", err)
	}
	return exists, tx.Commit()
}

// ---- Tag methods (deployment channels) ----

// SetWorkflowTag assigns a tag to a specific version.
// Uses INSERT ... ON CONFLICT DO UPDATE so reassigning a tag updates in place.
