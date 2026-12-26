package engine

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
)

// LoadWASM returns the compiled WASM bytes for a workflow definition. For a definition installed from a
// library the bytes are the library member's, and they are returned only if they hash to the digest the
// member records: otherwise the result is an *LibraryMemberDigestMismatchError (ErrLibraryMemberDigestMismatch)
// and no bytes (cleat#3630).
func (s *MSSQLStore) LoadWASM(ctx context.Context, defName string, defVersion int) ([]byte, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210: a WithTenant copy
	// must run under its own tenant's SESSION_CONTEXT, not whatever the
	// pool's original connection happened to carry.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("load wasm: begin: %w", err)
	}
	defer tx.Rollback()

	var wasmBytes []byte
	var library sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT wasm_bytes, library FROM workflow_defs WHERE name = @p1 AND version = @p2 AND tenant_id = @p3
	`, defName, defVersion, s.tenantID).Scan(&wasmBytes, &library)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("wasm not found: %s v%d", defName, defVersion)
	}
	if err != nil {
		return nil, fmt.Errorf("load wasm: %w", err)
	}
	if library.Valid {
		// An installed library definition names an immutable member of a published
		// library instead of holding bytes (cleat#3540). A second read, only for
		// such a row, so an ordinary definition never depends on the library schema.
		var recorded string
		if err := tx.QueryRowContext(ctx,
			`SELECT wasm_bytes, wasm_sha256 FROM library.members WHERE library = @p1 AND name = @p2 AND version = @p3`,
			library.String, defName, defVersion).Scan(&wasmBytes, &recorded); err != nil {
			return nil, libraryMemberReadError("load wasm", library.String, defName, defVersion, err)
		}
		// The bytes are checked against the digest recorded beside them (cleat#3630). ck_members_digest makes
		// a mismatch impossible while it is enabled and trusted, so this only fires after a table owner
		// disabled it (NOCHECK) or removed it.
		if err := verifyLibraryMemberDigest(library.String, defName, defVersion, recorded, wasmBytes); err != nil {
			return nil, err
		}
	}
	return wasmBytes, nil
}

// GetWASMLength returns the byte length of the stored WASM binary.
func (s *MSSQLStore) GetWASMLength(ctx context.Context, defName string, defVersion int) (int64, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("get wasm length: begin: %w", err)
	}
	defer tx.Rollback()

	var length sql.NullInt64
	var library sql.NullString
	// Scoped by tenant: definition names are user-chosen, so one tenant asking
	// for another's name is ordinary rather than adversarial, and the size of
	// their compiled WASM is not the caller's to read. IMPROVEMENT-PLAN 3.11.
	err = tx.QueryRowContext(ctx,
		`SELECT len(wasm_bytes), library FROM workflow_defs WHERE name = @p1 AND version = @p2 AND tenant_id = @p3`,
		defName, defVersion, s.tenantID).Scan(&length, &library)
	if err != nil {
		return 0, err
	}
	if library.Valid {
		// The member's stored length, checked against its bytes at publish.
		var memberLength int64
		if err := tx.QueryRowContext(ctx,
			`SELECT wasm_length FROM library.members WHERE library = @p1 AND name = @p2 AND version = @p3`,
			library.String, defName, defVersion).Scan(&memberLength); err != nil {
			return 0, libraryMemberReadError("get wasm length", library.String, defName, defVersion, err)
		}
		return memberLength, nil
	}
	return length.Int64, nil
}

// ListVersions returns all deployed versions of a workflow.
func (s *MSSQLStore) ListVersions(ctx context.Context, defName string) ([]int, error) {
	// beginTxWithContext, not a plain s.db.QueryContext: this must run under
	// s.tenantID's own SESSION_CONTEXT, not whatever the connection's pool
	// happened to bake in at connect time. Those agree for a store obtained
	// the ordinary way (MSSQLStoreFactory.OpenStore), but not for a store
	// re-scoped via WithTenant after the fact -- WithTenant only mutates
	// s.tenantID, a plain query never re-asserts it, so a store built over
	// one tenant's pool silently kept answering as that tenant even after
	// being redirected. cleat#2187: startPluginWorkflow re-scopes the
	// process-wide store to a plugin start's destination tenant before
	// calling this, and a foreign tenant's own workflow_defs row was
	// invisible under the wrong ambient context, so "no versions deployed"
	// masked the correct answer.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("list versions: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT version FROM workflow_defs WHERE name = @p1 AND tenant_id = @p2 ORDER BY version DESC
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
	return versions, rows.Err()
}

// LoadWorkflowMaxMemoryMB implements WorkflowMemoryLimitReader.
func (s *MSSQLStore) LoadWorkflowMaxMemoryMB(ctx context.Context, defName string, defVersion int) (int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("load workflow memory limit: begin: %w", err)
	}
	defer tx.Rollback()

	var maxMemoryMB int
	err = tx.QueryRowContext(ctx, `
		SELECT max_memory_mb FROM workflow_defs WHERE name = @p1 AND version = @p2 AND tenant_id = @p3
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

// LoadWorkflowConfig returns the max_history_length for a workflow definition.
func (s *MSSQLStore) LoadWorkflowConfig(ctx context.Context, defName string, defVersion int) (int, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("load workflow config: begin: %w", err)
	}
	defer tx.Rollback()

	var maxHistoryLength int
	err = tx.QueryRowContext(ctx, `
		SELECT max_history_length FROM workflow_defs WHERE name = @p1 AND version = @p2 AND tenant_id = @p3
	`, defName, defVersion, s.tenantID).Scan(&maxHistoryLength)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s v%d", ErrWorkflowDefNotFound, defName, defVersion)
	}
	if err != nil {
		return 0, fmt.Errorf("load workflow config: %w", err)
	}
	return maxHistoryLength, nil
}

// LoadDAGSpec returns the dag_spec JSON for a workflow definition, or nil if none.
func (s *MSSQLStore) LoadDAGSpec(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("load dag_spec: begin: %w", err)
	}
	defer tx.Rollback()

	var raw *[]byte
	err = tx.QueryRowContext(ctx, `
		SELECT dag_spec FROM workflow_defs WHERE name = @p1 AND version = @p2 AND tenant_id = @p3
	`, defName, defVersion, s.tenantID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s v%d", ErrWorkflowDefNotFound, defName, defVersion)
	}
	if err != nil {
		return nil, fmt.Errorf("load dag_spec: %w", err)
	}
	if raw == nil {
		return nil, nil
	}
	return json.RawMessage(*raw), nil
}

// TraceWorkflow sets the W3C trace_id on a workflow instance.
func (s *MSSQLStore) TraceWorkflow(ctx context.Context, workflowID, traceID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances SET trace_id = @p2 WHERE id = @p1
	`, workflowID, traceID)
	return err
}

// ResolveTenantFromAPIKey looks up a tenant UUID by API key hash.
// Uses CONVERT(NVARCHAR(36), tenant_id) to avoid byte-swapping issues with
// MSSQL UNIQUEIDENTIFIER mixed-endian storage.
// admin.tenant_api_keys, qualified. This read was unqualified, which resolves
// against the connecting principal's default schema and so landed on
// dbo.tenant_api_keys -- a table migrations/mssql/001_schema.sql creates and
// no production code ever writes. The only writer is auth.TenantStore, which
// writes admin.tenant_api_keys, so on SQL Server this lookup queried a table
// that was always empty and API-key tenant resolution could not succeed.
//
// PostgreSQL names it admin.tenant_api_keys (engine/store_deployment.go:90);
// MySQL's unqualified name is correct there, because MySQL puts each tenant in
// its own database rather than a schema.
//
// The dbo.tenants / dbo.tenant_api_keys pair is duplicate schema and should be
// dropped in a migration -- not done here, because a DROP needs to know what
// an existing deployment has put in them.
//
// Also mirrors auth.TenantStore.ResolveTenantFromAPIKey's expiry clause
// (auth/tenant_store.go) -- cleat#2352 enforced expiry there but never
// touched this store, so an expired key authenticated against any host that
// wires an engine store directly instead of auth.TenantStore. cleat#2370.
func (s *MSSQLStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	tenantID, _, err := s.ResolveAPIKey(ctx, keyHash)
	return tenantID, err
}

// ResolveAPIKey is ResolveTenantFromAPIKey plus the key's own id (cleat#3623), the one statement both
// answer through. It satisfies auth.KeyResolver, and answers through ResolveAPIKeyGrant, dropping the grant.
func (s *MSSQLStore) ResolveAPIKey(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, err error) {
	tenantID, keyID, _, _, _, _, err = s.ResolveAPIKeyGrant(ctx, keyHash)
	return tenantID, keyID, err
}

// ResolveAPIKeyGrant is ResolveAPIKey plus the key's act_on_behalf grant (cleat#4514 S3), read in the same
// statement. It satisfies auth.GrantResolver; the grant comes back as plain values because auth and engine
// import neither each other. actOnBehalf is false for a key with no grant (a NULL or false flag).
func (s *MSSQLStore) ResolveAPIKeyGrant(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, actOnBehalf bool, issuer, audience string, maxAgeSeconds int64, err error) {
	var (
		tenantIDStr, keyIDStr string
		flag                  sql.NullBool
		gIssuer               sql.NullString
		gAud                  sql.NullString
		gMaxAge               sql.NullInt64
	)
	// BOTH uuid columns are converted in the projection, because SQL Server returns UNIQUEIDENTIFIER in a
	// byte order the uuid package does not scan directly.
	err = s.db.QueryRowContext(ctx,
		`SELECT LOWER(CONVERT(NVARCHAR(36), tenant_id)), LOWER(CONVERT(NVARCHAR(36), key_id)), act_on_behalf, on_behalf_issuer, on_behalf_audience, on_behalf_max_age_seconds FROM admin.tenant_api_keys
		 WHERE key_hash = @p1 AND disabled_at IS NULL AND (expires_at IS NULL OR expires_at > SYSUTCDATETIME())`, keyHash).Scan(&tenantIDStr, &keyIDStr, &flag, &gIssuer, &gAud, &gMaxAge)
	if err != nil {
		return uuid.Nil, uuid.Nil, false, "", "", 0, err
	}
	tenantID, err = uuid.Parse(tenantIDStr)
	if err != nil {
		return uuid.Nil, uuid.Nil, false, "", "", 0, fmt.Errorf("resolve tenant: parse tenant uuid: %w", err)
	}
	keyID, err = uuid.Parse(keyIDStr)
	if err != nil {
		return uuid.Nil, uuid.Nil, false, "", "", 0, fmt.Errorf("resolve tenant: parse key uuid: %w", err)
	}
	return tenantID, keyID, flag.Valid && flag.Bool, gIssuer.String, gAud.String, gMaxAge.Int64, nil
}

// ListWorkflows returns workflow instances filtered by the given filter parameters.
// Supported filters: Status, InputContains, ErrorContains, Search.
// Supports pagination via Offset and Limit (default 100, max 1000).
func (s *MSSQLStore) ListWorkflows(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
	if err := queryStateFilterError(filter); err != nil {
		return nil, err
	}
	if filter.OrderState != "" {
		return s.stateListing().list(ctx, filter)
	}
	if err := listOrderError(filter); err != nil {
		return nil, err
	}
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workflows: begin: %w", err)
	}
	defer tx.Rollback()

	d := s.dialect
	qb := NewQueryBuilder(d,
		"SELECT "+d.workflowInstanceColumns()+listedStateColumn(filter.IncludeState, "")+" FROM workflow_instances WHERE tenant_id = @p1",
	)
	qb.AddArgs(s.tenantID)

	applyWorkflowFilters(qb, d, filter, "id")
	applyWorkflowListPaging(qb, d, filter, "id")

	query, args := qb.SQL()
	//nolint:gosec // G701: query is built by applyWorkflowFilters/applyWorkflowListPaging
	// (workflow_list_query.go) via QueryBuilder. Checked every filter field's path there:
	// Status/DefName/ErrorCode/ConcurrencyKey/the two dates go through AddCondition, which
	// writes only d.placeholder(pos) (a position index -- "$N"/"?"/"@pN", never a value) into
	// the text and the value into qb.args; ExcludeDefNames builds one placeholder per name via
	// d.placeholder(n+i), joined with strings.Join, with the names bound through AddArgs;
	// IDPrefix/InputContains/ErrorContains/ResultContains go through AddLikeCondition, whose
	// pattern argument is bound, never interpolated into the text; Search's one Sprintf
	// interpolates d.likeExpr's own placeholder-index arguments (n, n+1), not the search
	// string, which is bound via AddArgs. Dialect.placeholder/likeExpr (query_builder.go) take
	// only an int position and a column name, never a value. So no filter value is ever
	// concatenated into query -- only placeholder syntax is. gosec's taint tracker cannot see
	// that distinction and flags this line intermittently: cleat#3246 measured the finding
	// non-deterministic across identical, unmodified builds (CI's own two runs on one SHA
	// disagreed), not a real injection path.
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list workflows: %w", err)
	}
	defer rows.Close()

	var workflows []WorkflowInstance
	budget := listedStateBudget{limit: filter.MaxStateBytes}
	for rows.Next() {
		wf, err := s.scanStateListRow(ctx, rows, filter)
		if err != nil {
			return nil, err
		}
		if err := budget.charge(&wf); err != nil {
			return nil, err
		}

		workflows = append(workflows, wf)
	}
	return workflows, rows.Err()
}

func (s *MSSQLStore) scanStateListRow(ctx context.Context, rows *sql.Rows, filter WorkflowFilter) (WorkflowInstance, error) {
	var wf WorkflowInstance
	var nextWakeAt, createdAt sql.NullTime
	var inputStr string
	var assignedTo, errorCode, errorOp, errorMsg sql.NullString
	var traceID, stateRaw sql.NullString
	var stateVersion int64
	dest := []any{&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status, &inputStr,
		&assignedTo, &nextWakeAt, &errorCode, &errorOp, &errorMsg, &createdAt, &wf.Generation, &wf.Priority, &traceID, &wf.ReclaimCount,
		&wf.CancellationRequested, &wf.CompletedBy}
	if filter.IncludeState {
		dest = append(dest, &stateRaw, &stateVersion)
	}
	if err := rows.Scan(dest...); err != nil {
		return WorkflowInstance{}, fmt.Errorf("scan workflow: %w", err)
	}
	if filter.IncludeState {
		wf.StateVersion = &stateVersion
		setListedState(&wf, stateRaw, openPlainQueryState, filter.StateKeys)
	}
	wf.TraceID = traceID.String
	wf.Input = json.RawMessage(inputStr)
	if nextWakeAt.Valid {
		wf.NextWakeAt = nextWakeAt.Time
	}
	if createdAt.Valid {
		wf.CreatedAt = createdAt.Time
	}
	wf.AssignedTo = assignedTo.String
	wf.ErrorCode = errorCode.String
	wf.ErrorOp = errorOp.String
	wf.Error = errorMsg.String
	return wf, nil
}

// GetWorkflowByID returns a single workflow instance by ID.
//
// cleat#2204: this used to read with a plain s.db.QueryRowContext, relying
// on whatever SESSION_CONTEXT the connection's pool happened to have baked
// in at connect time rather than asserting s.tenantID itself. That is
// invisible for a store obtained the normal way (the pool is baked for
// exactly the tenant the store reports), and silently wrong for one
// re-scoped via WithTenant after the fact: WithTenant only mutates
// s.tenantID, so a plain query kept answering as the pool's original
// tenant. The explicit "AND tenant_id = @p2" below never fired the way it
// looked like it would either -- the FILTER PREDICATE evaluates against
// the ambient SESSION_CONTEXT for every row before this query's own WHERE
// clause is reached, so a mismatched context hid the row regardless of
// what this statement asked for. beginTxWithContext, matching
// ClaimWorkflows and (as of cleat#2187) ListVersions.
func (s *MSSQLStore) GetWorkflowByID(ctx context.Context, id string) (*WorkflowInstance, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("get workflow: begin: %w", err)
	}
	defer tx.Rollback()

	var wf WorkflowInstance
	var stateVersion int64
	var nextWakeAt, heartbeatAt, completedAt, startedAt sql.NullTime
	var assignedTo, errorMsg sql.NullString
	var result sql.NullString
	var inputRaw string
	var errorCode, errorOp sql.NullString
	var continuedFrom, parentWorkflowID sql.NullString

	err = tx.QueryRowContext(ctx, `
		SELECT id, def_name, def_version, status, input,
		       assigned_to, heartbeat_at, next_wake_at, completed_at, started_at, CAST(result AS NVARCHAR(MAX)), error_msg, error_code, error_op,
		       generation, COALESCE(priority, 0) AS priority,
		       COALESCE(trace_id, ''),
		       -- CONVERT, not the raw column: go-mssqldb scans UNIQUEIDENTIFIER
		       -- into a Go string as 16 raw storage bytes. Same workaround as
		       -- the claim queries, and TestMSSQLUUIDColumnsAreConvertedInProjections
		       -- fails the build without it.
		       LOWER(CONVERT(NVARCHAR(36), tenant_id)) AS tenant_id,
		       continued_from, reclaim_count, parent_workflow_id,
		       created_at, COALESCE(pending_terminal_status, ''),
		       -- CONVERT to BIT, not the raw column: SQL Server has no boolean,
		       -- so cancellation_requested is a BIT and go-mssqldb scans it into
		       -- a Go bool directly. COALESCE keeps a NULL from a pre-migration
		       -- row reading as cancelled.
		       COALESCE(cancellation_requested, 0), COALESCE(cancellation_reason, ''),
		       COALESCE(completed_by, ''), query_state_version
		FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2
	`, id, s.tenantID).Scan(&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status, &inputRaw,
		&assignedTo, &heartbeatAt, &nextWakeAt, &completedAt, &startedAt, &result, &errorMsg, &errorCode, &errorOp,
		&wf.Generation, &wf.Priority,
		&wf.TraceID, &wf.TenantID, &continuedFrom, &wf.ReclaimCount, &parentWorkflowID,
		&wf.CreatedAt, &wf.PendingTerminalStatus,
		&wf.CancellationRequested, &wf.CancellationReason, &wf.CompletedBy, &stateVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow: %w", err)
	}
	wf.StateVersion = &stateVersion
	wf.Input = json.RawMessage(inputRaw)
	wf.AssignedTo = assignedTo.String
	wf.Result = result.String
	wf.Error = errorMsg.String
	wf.ErrorCode = errorCode.String
	wf.ErrorOp = errorOp.String
	wf.ContinuedFrom = continuedFrom.String
	if nextWakeAt.Valid {
		wf.NextWakeAt = nextWakeAt.Time
	}
	if completedAt.Valid {
		wf.CompletedAt = &completedAt.Time
	}
	if startedAt.Valid {
		wf.StartedAt = &startedAt.Time
	}
	if parentWorkflowID.Valid {
		wf.ParentWorkflowID = &parentWorkflowID.String
	}
	return &wf, nil
}

// ---- Version Management methods ----

// DeployWorkflowDef inserts or updates a workflow definition.
func (s *MSSQLStore) DeployWorkflowDef(ctx context.Context, def *WorkflowDef) error {
	keys, err := CanonicalSortableStateKeys(def.SortableStateKeys)
	if err != nil {
		return err
	}
	return withRollbackGuaranteedRetry(ctx, "deploy workflow def", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.deployWorkflowDefOnce(ctx, def, keys)
	})
}

func (s *MSSQLStore) deployWorkflowDefOnce(ctx context.Context, def *WorkflowDef, keys []string) error {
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

	// entry_point_schemas is nullable with no default (migrations/mssql/001_schema.sql,
	// folded in from 005_entry_point_schemas.sql, cleat#3349).
	// A Go nil interface value binds to SQL NULL; a non-nil one must be a
	// Go string, not []byte -- go-mssqldb binds []byte as VARBINARY, and the
	// implicit conversion into this NVARCHAR(MAX) column reinterprets the
	// UTF-8 bytes as UTF-16, mangling them exactly as decodePluginDeps'
	// doc comment records happening to plugin_deps before that write path was
	// fixed. Passing a string here instead of fixing it after the fact.
	var entryPointSchemasParam any
	if len(def.EntryPointSchemas) > 0 {
		raw, err := json.Marshal(def.EntryPointSchemas)
		if err != nil {
			return fmt.Errorf("deploy workflow def: marshal entry point schemas: %w", err)
		}
		entryPointSchemasParam = string(raw)
	}

	// Refuse to deploy over a definition owned by another tenant, and record
	// this tenant as the owner.
	//
	// The MERGE below used to name neither tenant_id in its INSERT column list
	// nor in its UPDATE, so every definition took the column default -- the
	// default tenant -- and the (name, version) primary key turned a second
	// tenant's deploy of the same name into an overwrite of the first's WASM
	// bytes. SQL Server's security policies filter on the tenant column, so an
	// unset column is also an unfenced row. IMPROVEMENT-PLAN 3.12.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return atDeployStage(DeployStageBegin, fmt.Errorf("deploy workflow def: begin: %w", err))
	}
	defer tx.Rollback()

	if keys != nil {
		if err := checkMSSQLSortableStateKeysDeploy(ctx, tx); err != nil {
			return atDeployStage(DeployStageReplacementCheck, err)
		}
	}

	// cleat#3497: see engine/workflow_def_replacement.go.
	if err := s.checkWorkflowDefReplacement(ctx, tx, def, keys); err != nil {
		return atDeployStage(DeployStageReplacementCheck, err)
	}

	// No ownership check: under (tenant_id, name, version) another tenant's
	// definition of the same name is a different row. IMPROVEMENT-PLAN 3.77.
	//
	// HOLDLOCK preserves the MERGE's serializable match and insert semantics.
	queueInsert, queueUpdate := workflowDefTaskQueueParams(def.TaskQueue)
	const merge = `
		MERGE workflow_defs WITH (HOLDLOCK) AS target
		USING (VALUES (@p1, @p2)) AS source(name, version)
		ON target.tenant_id = @p8 AND target.name = source.name AND target.version = source.version
		WHEN MATCHED THEN UPDATE SET
			wasm_bytes = @p3,
			abi_version = @p4,
			min_version = @p5,
			plugin_deps = @p6,
			disabled_at = CASE WHEN @p16 = 1 THEN target.disabled_at ELSE @p7 END,
			gc_eligible = CASE WHEN @p16 = 1 THEN target.gc_eligible ELSE @p10 END,
			max_history_length = @p9,
			max_memory_mb = @p17,
			entry_point_schemas = @p11,
			input_validation_disabled = CASE WHEN @p16 = 1 THEN target.input_validation_disabled ELSE @p12 END,
			exposure = CASE WHEN @p16 = 1 THEN target.exposure ELSE @p13 END,
			task_queue = COALESCE(@p15, target.task_queue)`
	const insert = `
		WHEN NOT MATCHED THEN INSERT (name, version, wasm_bytes, abi_version, min_version, plugin_deps, disabled_at, tenant_id, max_history_length, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb)
		     VALUES (@p1, @p2, @p3, @p4, @p5, @p6, @p7, @p8, @p9, @p10, @p11, @p12, @p13, @p14, @p17);`
	const insertWithDeclaration = `
		WHEN NOT MATCHED THEN INSERT (name, version, wasm_bytes, abi_version, min_version, plugin_deps, disabled_at, tenant_id, max_history_length, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb, sortable_state_keys)
		     VALUES (@p1, @p2, @p3, @p4, @p5, @p6, @p7, @p8, @p9, @p10, @p11, @p12, @p13, @p14, @p17, @p18);`
	query := merge + insert
	args := []any{def.Name, def.Version, def.WASMBytes, def.ABIVersion, def.MinVersion, string(pluginDepsJSON), def.DisabledAt, s.tenantID, def.MaxHistoryLength, def.GCEligible, entryPointSchemasParam, def.InputValidationDisabled, def.Exposure.OrDefault(), queueInsert, queueUpdate, def.CarryForwardOnConflict, def.MaxMemoryMB}
	if keys != nil {
		query = merge + insertWithDeclaration
		var declaration any
		if len(keys) > 0 {
			raw, err := json.Marshal(keys)
			if err != nil {
				return atDeployStage(DeployStageInsert, fmt.Errorf("deploy workflow def: marshal sortable state keys: %w", err))
			}
			declaration = string(raw)
		}
		args = append(args, declaration)
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return atDeployStage(DeployStageInsert, fmt.Errorf("deploy workflow def: %w", err))
	}
	if keys != nil {
		stored, err := s.readSortableStateKeys(ctx, tx, def.Name, def.Version)
		if err != nil {
			return atDeployStage(DeployStageInsert, err)
		}
		if err := checkSortableStateKeysVersion(def.Name, def.Version, stored, keys); err != nil {
			return atDeployStage(DeployStageInsert, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return atDeployStage(DeployStageCommit, fmt.Errorf("deploy workflow def: commit: %w", err))
	}
	return nil
}

// ListWorkflowDefs returns all versions of a workflow, ordered by version DESC.
func (s *MSSQLStore) ListWorkflowDefs(ctx context.Context, name string) ([]WorkflowDef, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workflow defs: begin: %w", err)
	}
	defer tx.Rollback()

	var rows *sql.Rows
	if name == "" {
		rows, err = tx.QueryContext(ctx, `
			SELECT name, version, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
			FROM workflow_defs WHERE tenant_id = @p1 ORDER BY name, version DESC
		`, s.tenantID)
	} else {
		rows, err = tx.QueryContext(ctx, `
			SELECT name, version, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
			FROM workflow_defs WHERE name = @p1 AND tenant_id = @p2 ORDER BY version DESC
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
	return defs, rows.Err()
}

// GetWorkflowDef returns a single workflow definition by name and version.
func (s *MSSQLStore) GetWorkflowDef(ctx context.Context, name string, version int) (*WorkflowDef, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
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
		FROM workflow_defs WHERE name = @p1 AND version = @p2 AND tenant_id = @p3
	`, name, version, s.tenantID).Scan(&def.Name, &def.Version, &wasmBytes, &library, &def.ABIVersion,
		&def.MinVersion, &pluginDepsRaw, &createdAt, &def.DisabledAt, &def.GCEligible, &entryPointSchemasRaw, &def.InputValidationDisabled, &def.Exposure, &def.TaskQueue, &def.MaxMemoryMB)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow def: %w", err)
	}
	if library.Valid {
		// WorkflowDef.WASMBytes is the code the definition RUNS, wherever it is
		// stored (see PostgresStore.GetWorkflowDef for why an empty slice is not safe).
		if err := tx.QueryRowContext(ctx,
			`SELECT wasm_bytes FROM library.members WHERE library = @p1 AND name = @p2 AND version = @p3`,
			library.String, name, version).Scan(&wasmBytes); err != nil {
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
	return &def, nil
}

// MarkVersionDeprecated retires a workflow version, or restores it.
//
// Writes BOTH columns in one statement -- see the PostgresStore method for why
// a partial write here would leave a version live and collectable, a state
// neither column can express alone (cleat#1702).
func (s *MSSQLStore) MarkVersionDeprecated(ctx context.Context, name string, version int, deprecated bool) error {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("mark version deprecated: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_defs
		   SET disabled_at = CASE WHEN @p3 = 1 THEN COALESCE(disabled_at, SYSUTCDATETIME()) ELSE NULL END,
		       gc_eligible = @p3
		 WHERE name = @p1 AND version = @p2 AND tenant_id = @p4
	`, name, version, deprecated, s.tenantID); err != nil {
		return fmt.Errorf("mark version deprecated: %w", err)
	}
	return tx.Commit()
}

// PurgeWorkflowDef permanently deletes a workflow definition.
func (s *MSSQLStore) PurgeWorkflowDef(ctx context.Context, name string, version int) error {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("purge workflow def: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM workflow_defs WHERE name = @p1 AND version = @p2 AND tenant_id = @p3
	`, name, version, s.tenantID); err != nil {
		return fmt.Errorf("purge workflow def: %w", err)
	}
	return tx.Commit()
}

// CountActiveInstances returns the number of instances of a version that are not settled:
// ready, running or terminating (cleat#3506).
func (s *MSSQLStore) CountActiveInstances(ctx context.Context, name string, version int) (int, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("count active instances: begin: %w", err)
	}
	defer tx.Rollback()

	var count int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_instances
		WHERE def_name = @p1 AND def_version = @p2 AND tenant_id = @p3
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
	`, name, version, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count active instances: %w", err)
	}
	return count, nil
}

// ResolveLatestVersion resolves the latest version for a named definition.
func (s *MSSQLStore) ResolveLatestVersion(ctx context.Context, defName string) (int, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("resolve latest version: begin: %w", err)
	}
	defer tx.Rollback()

	var version int
	err = tx.QueryRowContext(ctx, `
		SELECT ISNULL(MAX(version), 0) FROM workflow_defs
		WHERE name = @p1 AND disabled_at IS NULL AND tenant_id = @p2
	`, defName, s.tenantID).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("resolve latest version: %w", err)
	}
	if version == 0 {
		return 0, fmt.Errorf("resolve latest version: no non-deprecated version found for %s", defName)
	}
	return version, nil
}

// ValidateVersion checks whether the given version is valid.
func (s *MSSQLStore) ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return false, fmt.Errorf("validate version: begin: %w", err)
	}
	defer tx.Rollback()

	var exists bool
	err = tx.QueryRowContext(ctx, `
		SELECT CASE WHEN EXISTS (
			SELECT 1 FROM workflow_defs
			WHERE name = @p1 AND version = @p2 AND tenant_id = @p3 AND disabled_at IS NULL
		) THEN 1 ELSE 0 END
	`, defName, defVersion, s.tenantID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("validate version: %w", err)
	}
	return exists, nil
}

// GetActiveInstanceCountsByVersion returns a map of "name:version" -> count.
func (s *MSSQLStore) GetActiveInstanceCountsByVersion(ctx context.Context) (map[string]int, error) {
	var out map[string]int
	err := withRollbackGuaranteedRetry(ctx, "get active instance counts", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		out, err = s.getActiveInstanceCountsByVersionOnce(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *MSSQLStore) getActiveInstanceCountsByVersionOnce(ctx context.Context) (map[string]int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("get active instance counts: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT def_name, def_version, COUNT(*) as cnt
		FROM workflow_instances
		WHERE status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND tenant_id = @p1
		GROUP BY def_name, def_version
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

// ---------------------------------------------------------------------------
// Tag methods (deployment channels)
// ---------------------------------------------------------------------------

// SetWorkflowTag assigns a tag to a specific version.
// Uses MERGE so reassigning a tag updates in place.
//
// `AND target.tenant_id` in the ON clause is load-bearing, and this is the
// quietest of the five statements 3.86 covers on this table. Without it the
// MERGE MATCHES another tenant's row and updates it: nothing is inserted,
// nothing errors, and that tenant's "stable" now points at a version they
// never promoted -- a tag decides which code a run executes, so this changes
// what somebody else's workflows do.
//
// Not visible from a tenant-scoped connection, which is why it survived. There
// dbo.fn_tenant_filter hides the other tenant's row, the MERGE falls through
// to WHEN NOT MATCHED, and the INSERT trips the primary key. Loud, and the
// opposite conclusion. It is only on a dbo.cleat_admin login -- which a
// multi-tenant deployment must use -- that the filter is off and the match
// succeeds. See the note above ClaimDueSchedule in mssql_schedules.go.
//
// WITH (HOLDLOCK) on the target (cleat#2904/#2915): two concurrent tag
// assignments for the same new (tenant_id, workflow_name, tag) -- a deploy
// pipeline retried, or two operators promoting at once -- can otherwise both
// evaluate WHEN NOT MATCHED true and one takes a duplicate-key error instead
// of the UPDATE branch.
//
// Shaped like DeployWorkflowDef's MERGE on purpose: the tenant is compared to
// a BOUND PARAMETER (`target.tenant_id = @p4`) rather than to a projected
// source column. The first version of this wrote
// `USING (SELECT ... CAST(@p4 AS UNIQUEIDENTIFIER) AS tenant_id) ... ON
// target.tenant_id = source.tenant_id`, which is equivalent SQL but trips
// TestMSSQLUUIDColumnsAreConvertedInProjections -- that guard is a textual
// scan and reads `tenant_id = ... tenant_id` in a join predicate as a
// projection. It is a false positive (nothing is scanned into Go from an ON
// clause), and the fix is to match the existing form rather than to weaken a
// guard that exists because two real bugs got past review.
func (s *MSSQLStore) SetWorkflowTag(ctx context.Context, workflowName string, version int, tag string) error {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("set workflow tag: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		MERGE workflow_tags WITH (HOLDLOCK) AS target
		USING (VALUES (@p1, @p2)) AS source(workflow_name, tag)
		ON target.tenant_id = @p4
		   AND target.workflow_name = source.workflow_name
		   AND target.tag = source.tag
		WHEN MATCHED THEN UPDATE SET
			version = @p3,
			created_at = SYSUTCDATETIME()
		WHEN NOT MATCHED THEN INSERT (workflow_name, version, tag, tenant_id)
			VALUES (@p1, @p3, @p2, @p4);
	`, workflowName, tag, version, s.tenantID); err != nil {
		return fmt.Errorf("set workflow tag: %w", err)
	}
	return tx.Commit()
}

// RemoveWorkflowTag deletes a tag assignment.
func (s *MSSQLStore) RemoveWorkflowTag(ctx context.Context, workflowName string, tag string) error {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("remove workflow tag: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM workflow_tags WHERE workflow_name = @p1 AND tag = @p2 AND tenant_id = @p3
	`, workflowName, tag, s.tenantID); err != nil {
		return fmt.Errorf("remove workflow tag: %w", err)
	}
	return tx.Commit()
}

// GetWorkflowTag returns the version for a given tag.
func (s *MSSQLStore) GetWorkflowTag(ctx context.Context, workflowName string, tag string) (int, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("get workflow tag: begin: %w", err)
	}
	defer tx.Rollback()

	var version int
	err = tx.QueryRowContext(ctx, `
		SELECT version FROM workflow_tags WHERE workflow_name = @p1 AND tag = @p2 AND tenant_id = @p3
	`, workflowName, tag, s.tenantID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("get workflow tag: tag %q not found for workflow %s", tag, workflowName)
	}
	if err != nil {
		return 0, fmt.Errorf("get workflow tag: %w", err)
	}
	return version, nil
}

// GetWorkflowTags returns all tag -> version mappings for a workflow.
func (s *MSSQLStore) GetWorkflowTags(ctx context.Context, workflowName string) (map[string]int, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("get workflow tags: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT tag, version FROM workflow_tags WHERE workflow_name = @p1 AND tenant_id = @p2
	`, workflowName, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("get workflow tags: %w", err)
	}
	defer rows.Close()

	tags := make(map[string]int)
	for rows.Next() {
		var tag string
		var version int
		if err := rows.Scan(&tag, &version); err != nil {
			return nil, fmt.Errorf("get workflow tags: scan: %w", err)
		}
		tags[tag] = version
	}
	return tags, rows.Err()
}

// ---------------------------------------------------------------------------
// Routing methods (A/B traffic splitting)
// ---------------------------------------------------------------------------

// SetRoutingRule creates a routing rule for a workflow version.
func (s *MSSQLStore) SetRoutingRule(ctx context.Context, workflowName string, targetVersion int, weight float64) error {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("set routing rule: begin: %w", err)
	}
	defer tx.Rollback()

	id := uuid.New()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO workflow_routing (id, workflow_name, target_version, weight, tenant_id)
		VALUES (@p1, @p2, @p3, @p4, @p5)
	`, id, workflowName, targetVersion, weight, s.tenantID); err != nil {
		return fmt.Errorf("set routing rule: %w", err)
	}
	return tx.Commit()
}

// RemoveRoutingRule deletes a routing rule by ID, scoped to workflowName --
// cleat#3168. A ruleID that belongs to a different workflow matches nothing
// and is reported the same as a ruleID that does not exist.
func (s *MSSQLStore) RemoveRoutingRule(ctx context.Context, workflowName, ruleID string) error {
	id, err := uuid.Parse(ruleID)
	if err != nil {
		return fmt.Errorf("remove routing rule: invalid rule id %q: %w", ruleID, err)
	}
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("remove routing rule: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		DELETE FROM workflow_routing WHERE id = @p1 AND workflow_name = @p2 AND tenant_id = @p3
	`, id, workflowName, s.tenantID)
	if err != nil {
		return fmt.Errorf("remove routing rule: %w", err)
	}
	// See the PostgreSQL implementation for why rows-affected is checked.
	if n, rErr := res.RowsAffected(); rErr == nil && n == 0 {
		return ErrRoutingRuleNotFound
	}
	return tx.Commit()
}

// GetRoutingRules returns all routing rules for a workflow.
func (s *MSSQLStore) GetRoutingRules(ctx context.Context, workflowName string) ([]RoutingRule, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("get routing rules: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT LOWER(CONVERT(NVARCHAR(36), id)), workflow_name, target_version, weight
		FROM workflow_routing WHERE workflow_name = @p1 AND tenant_id = @p2
	`, workflowName, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("get routing rules: %w", err)
	}
	defer rows.Close()

	var rules []RoutingRule
	for rows.Next() {
		var r RoutingRule
		if err := rows.Scan(&r.ID, &r.WorkflowName, &r.TargetVersion, &r.Weight); err != nil {
			return nil, fmt.Errorf("get routing rules: scan: %w", err)
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// PickVersionByRouting performs weighted random version selection.
// Returns 0 if no routing rules exist.
func (s *MSSQLStore) PickVersionByRouting(ctx context.Context, workflowName string) (int, error) {
	rules, err := s.GetRoutingRules(ctx, workflowName)
	if err != nil {
		return 0, err
	}
	if len(rules) == 0 {
		return 0, nil
	}

	total := 0.0
	for _, r := range rules {
		total += r.Weight
	}
	if total <= 0 {
		return 0, nil
	}

	// Use crypto/rand for weighted selection.
	scale := int64(1_000_000_000)
	scaledTotal := int64(total * float64(scale))
	if scaledTotal <= 0 {
		return 0, nil
	}

	n, err := rand.Int(rand.Reader, big.NewInt(scaledTotal))
	if err != nil {
		return 0, fmt.Errorf("pick version by routing: random: %w", err)
	}
	pick := n.Int64()

	cumulative := int64(0)
	for _, r := range rules {
		cumulative += int64(r.Weight * float64(scale))
		if pick < cumulative {
			return r.TargetVersion, nil
		}
	}
	return rules[len(rules)-1].TargetVersion, nil
}

// ---------------------------------------------------------------------------
// Version Resolution
// ---------------------------------------------------------------------------

// ResolveVersionByTag resolves a tag to a version number.
// If tag is "latest", returns the highest non-deprecated version.
func (s *MSSQLStore) ResolveVersionByTag(ctx context.Context, workflowName string, tag string) (int, error) {
	if tag == "latest" {
		return s.ResolveLatestVersion(ctx, workflowName)
	}
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as LoadWASM above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("resolve version by tag: begin: %w", err)
	}
	defer tx.Rollback()

	var version int
	err = tx.QueryRowContext(ctx, `
		SELECT version FROM workflow_tags WHERE workflow_name = @p1 AND tag = @p2 AND tenant_id = @p3
	`, workflowName, tag, s.tenantID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("resolve version by tag: tag %q not found for workflow %s", tag, workflowName)
	}
	if err != nil {
		return 0, fmt.Errorf("resolve version by tag: %w", err)
	}
	return version, nil
}
