package main

// Deploy separates target selection, deployment and rendering.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	mssql "github.com/microsoft/go-mssqldb"
)

// deployTarget does one deploy. Implementations return a *deployError for a failure they
// classify, and render nothing themselves except the warnings the command always printed.
type deployTarget interface {
	Deploy(ctx context.Context, req deployRequest) (deployResult, error)
}

// deployRequest carries resolved inputs and records explicit queue and tenant flags.
type deployRequest struct {
	Name string
	// WASMPath: the sidecar is WASMPath+".schema.json"; each target reads it with
	// readDeploySchemas at its own point (PostgreSQL: after the ping, as before).
	WASMPath                 string
	WASMBytes                []byte
	Meta                     *wasm.Metadata // nil when ReadMetadata failed
	TaskQueue                string         // resolved value; the parser default "default" when not passed
	TaskQueueSet             bool
	MaxHistory               int
	MaxMemoryMB              int
	Tenant                   string // resolveDeployTenant(global --tenant, CLEAT_TENANT_ID)
	TenantSet                bool   // the global --tenant was passed
	Force                    bool
	AllowMissingPlugins      bool
	AllowMissingCapabilities bool
	AllowNoEntryPoint        bool
	// TenantFlag is the raw global --tenant value, before the environment and the default fill
	// in: MySQL's single-tenant rule is decided by what the operator typed.
	TenantFlag string
}

type deployOutcome int

const (
	deployCreated deployOutcome = iota + 1 // zero is "unset"
	deployUpdated
	deployUnchanged
)

func (o deployOutcome) String() string {
	switch o {
	case deployCreated:
		return "created"
	case deployUpdated:
		return "updated"
	case deployUnchanged:
		return "unchanged"
	}
	return "unset"
}

type deployResult struct {
	Version int
	Outcome deployOutcome
	// Dialect is the database a MySQL or SQL Server deploy wrote to; the success line names it.
	// Zero for PostgreSQL, whose text is unchanged.
	Dialect dbDialect
	// TaskQueue is the queue the write path established, meaningful only when QueueRead. The
	// success line names a queue it did not establish never: QueueUnknown drops the clause, and
	// without QueueRead it falls back to the request's value (written by this deploy).
	TaskQueue    string
	QueueRead    bool
	QueueUnknown bool
	// NoOp is set only with deployUnchanged from a direct target.
	NoOp   *engine.WorkflowDefUnchangedError
	Worker *deployWorkerReceipt
	// Replaced is set only with deployUpdated from the PostgreSQL direct target: the row existed
	// holding different bytes and this deploy overwrote them (cleat#3792). Outcome stays
	// deployUpdated, because a metadata-only update shares it.
	Replaced bool
}

// Error classes (design §6).
var (
	errTargetUnsupportedFlag = errors.New("unsupported target option")
	errTargetUnreachable     = errors.New("target unreachable")
	errTargetAuthRefused     = errors.New("target refused the credential")
	errTargetConflict        = errors.New("target conflict")
	errDeployRefused         = errors.New("deploy refused")
	errTargetServerFault     = errors.New("target fault")
	errTargetTooLarge        = errors.New("request too large")
	errTargetRateLimited     = errors.New("target rate limited")
)

type deployStage int

const (
	stageSelect deployStage = iota + 1
	stageConnect
	stagePing
	stageSchemas
	stagePluginGate
	stageBegin
	stageTenantContext
	stageMaxVersion
	stageReplacementCheck
	stageInsert
	stageCommit
	stageOpenStore
	stageQueueRead
	stageWorkerSchema
	stageWorkerUpload
	stageMemoryValidation
)

// prefix is the literal text today's `cleat deploy` printed for the stage.
func (s deployStage) prefix() string {
	switch s {
	case stageConnect:
		return "Error connecting to database"
	case stagePing:
		return "Error pinging database"
	case stageMemoryValidation:
		return "Error validating --max-memory-mb"
	case stageSchemas:
		return "Error encoding entry point schemas"
	case stageBegin:
		return "Error starting deploy transaction"
	case stageTenantContext:
		return "Error setting tenant context"
	case stageMaxVersion:
		return "Error querying max version"
	case stageInsert:
		return "Error inserting workflow definition"
	case stageCommit:
		return "Error committing deploy transaction"
	case stageOpenStore:
		return "Error opening the workflow store"
	case stageWorkerSchema:
		return "Error checking worker deploy compatibility"
	case stageWorkerUpload:
		return "Error uploading workflow definition"
	case stageQueueRead:
		return "Error reading the deployed task queue"
	}
	// select, plugin gate and the replacement check's own refusals
	return "Error"
}

const deployDBAdvice = "Check that CLEAT_DATABASE_URL is correct and the database is running."

// deployError is a failure with the stage that produced it and the class design §6 gives it.
type deployError struct {
	Class  error
	Stage  deployStage
	Cause  error
	Advice string // printed on its own line after the error; "" for none
}

func (e *deployError) Error() string {
	if e.Cause == nil {
		return e.Stage.prefix()
	}
	return e.Stage.prefix() + ": " + e.Cause.Error()
}

// Unwrap returns the class and the cause; errors.Is skips a nil entry.
func (e *deployError) Unwrap() []error { return []error{e.Class, e.Cause} }

func classifyPingError(err error) error {
	if isAuthRefusal(err) {
		return errTargetAuthRefused
	}
	return errTargetUnreachable
}

// classifyDBError is the one classifier both direct paths use: a credential or permission refusal
// is errTargetAuthRefused, anything else is fallback. Only the class changes, never the text.
func classifyDBError(err error, fallback error) error {
	if isAuthRefusal(err) {
		return errTargetAuthRefused
	}
	return fallback
}

// isAuthRefusal recognises the credential and permission refusals of the three drivers by their
// error numbers: PostgreSQL class 28 and 42501, MySQL 1044/1045/1130/1142/1143/1227/1370, SQL
// Server 18452/18456/18470/18487/18488 and 916/229/230/262, and 4060 (the login's database is not
// reachable, which the server also returns for a database that does not exist; the diagnostic
// names the database).
func isAuthRefusal(err error) bool {
	var pqe *pq.Error
	if errors.As(err, &pqe) {
		return pqe.Code.Class() == "28" || pqe.Code == "42501"
	}
	var mye *mysql.MySQLError
	if errors.As(err, &mye) {
		switch mye.Number {
		case 1044, 1045, 1130, 1142, 1143, 1227, 1370:
			return true
		}
		return false
	}
	var mse mssql.Error
	if errors.As(err, &mse) {
		switch mse.Number {
		case 18452, 18456, 18470, 18487, 18488, 916, 229, 230, 262, 4060:
			return true
		}
		return false
	}
	var msp *mssql.Error
	if errors.As(err, &msp) && msp != nil {
		switch msp.Number {
		case 18452, 18456, 18470, 18487, 18488, 916, 229, 230, 262, 4060:
			return true
		}
	}
	return false
}

func classifyReplacementError(err error) error {
	var inUse *engine.WorkflowDefInUseError
	var member *engine.WorkflowDefIsLibraryMemberError
	var prefix *engine.WorkflowNameUnderLibraryPrefixError
	if errors.As(err, &inUse) || errors.As(err, &member) || errors.As(err, &prefix) {
		return errTargetConflict
	}
	return errTargetServerFault
}

// ---------------------------------------------------------------------------
// Selection, validation and dispatch
// ---------------------------------------------------------------------------

// deployTargetInputs folds deploy's own --db into the global inputs, matching today's resolver
// (`connStr := *dbFlag; if connStr == "" { connStr = getDBConnStr() }`):
//   - DBFlag is replaced only when localDB != "". An explicit `deploy --db ""` keeps the global
//     value, because today an empty local --db falls through to the global --db.
//   - Explicit is a copy of global.Explicit, with "db" set when localDBExplicit. The global map
//     is never mutated.
func deployTargetInputs(localDB string, localDBExplicit bool, localWorker string, localWorkerExplicit bool, global targetInputs) targetInputs {
	in := global
	in.Explicit = make(map[string]bool, len(global.Explicit)+1)
	for k, v := range global.Explicit {
		in.Explicit[k] = v
	}
	if localDB != "" {
		in.DBFlag = localDB
	}
	if localDBExplicit {
		in.Explicit["db"] = true
	}
	if localWorkerExplicit {
		in.WorkerFlag, in.WorkerFlagName = localWorker, "--worker-url"
	}
	return in
}

// selectDeployTarget reads no credential and contacts nothing.
func selectDeployTarget(in targetInputs, stderr io.Writer) (cliTarget, error) {
	// Keep the historical diagnostics for an explicit database selection.
	if in.dbExplicit() {
		stderr = io.Discard
	}
	t, err := selectTarget(in, stderr)
	if err != nil {
		return cliTarget{}, &deployError{Class: errTargetUnsupportedFlag, Stage: stageSelect, Cause: err}
	}
	return t, nil
}

// errNoDeployDatabase is today's literal text; rendered as "Error: %v".
var errNoDeployDatabase = errors.New("no database configured. Set CLEAT_DATABASE_URL or --db to deploy, or pass --dry-run to preview without one.")

// checkDeployDestination requires a database connection string for a direct
// deployment and allows dry runs without one.
func checkDeployDestination(connStr string, dryRun bool) error {
	if connStr == "" && !dryRun {
		return errNoDeployDatabase
	}
	return nil
}

// newDirectDeployTarget chooses the direct deployment implementation by dialect.
func newDirectDeployTarget(connStr string, stderr io.Writer) (deployTarget, error) {
	// The dialect decides the target. A string refused for ambiguity or an unsupported scheme, or
	// one that cannot be parsed, is refused here with the class and stage resolveDirectTarget
	// gives it; runDeploy has already refused it before reading the artefact, so this is the
	// seam for callers that build a target directly.
	dt, derr := resolveDirectTarget(connStr)
	if derr != nil {
		if connStr == "" {
			// No destination: today's PostgreSQL target reports it as a connect failure.
			return &postgresTarget{ConnStr: connStr, Stderr: stderr}, nil
		}
		return nil, derr
	}
	var inner deployTarget
	switch dt.Dialect {
	case dialectPostgres:
		inner = &postgresTarget{ConnStr: dt.ConnStr, Stderr: stderr}
	default:
		inner = &storeTarget{ConnStr: dt.ConnStr, Stderr: stderr}
	}
	return &scrubbingTarget{inner: inner, red: dt.red}, nil
}

// ---------------------------------------------------------------------------
// Building the request
// ---------------------------------------------------------------------------

// buildDeployRequest reads deploy's flags by name from the parsed FlagSet, so a value cannot
// land in the wrong field by a positional slip in runDeploy. A name not declared on fs is an
// error (a programming error; the names are pinned against runDeploy's declarations by test).
func buildDeployRequest(fs *flag.FlagSet, name, wasmPath string, wasmBytes []byte,
	meta *wasm.Metadata, metaErr error,
	tenantFlag string, globalExplicit map[string]bool, getenv func(string) string) (deployRequest, error) {

	get := func(n string) (flag.Value, error) {
		f := fs.Lookup(n)
		if f == nil {
			return nil, fmt.Errorf("internal error: deploy flag --%s is not declared", n)
		}
		return f.Value, nil
	}
	str := func(n string) (string, error) {
		v, err := get(n)
		if err != nil {
			return "", err
		}
		return v.String(), nil
	}
	integer := func(n string) (int, error) {
		v, err := get(n)
		if err != nil {
			return 0, err
		}
		g, ok := v.(flag.Getter)
		if !ok {
			return 0, fmt.Errorf("internal error: deploy flag --%s is not readable", n)
		}
		i, ok := g.Get().(int)
		if !ok {
			return 0, fmt.Errorf("internal error: deploy flag --%s is not an int", n)
		}
		return i, nil
	}
	boolean := func(n string) (bool, error) {
		v, err := get(n)
		if err != nil {
			return false, err
		}
		g, ok := v.(flag.Getter)
		if !ok {
			return false, fmt.Errorf("internal error: deploy flag --%s is not readable", n)
		}
		b, ok := g.Get().(bool)
		if !ok {
			return false, fmt.Errorf("internal error: deploy flag --%s is not a bool", n)
		}
		return b, nil
	}

	req := deployRequest{Name: name, WASMPath: wasmPath, WASMBytes: wasmBytes}
	var err error
	if req.TaskQueue, err = str("task-queue"); err != nil {
		return deployRequest{}, err
	}
	if req.MaxHistory, err = integer("max-history-length"); err != nil {
		return deployRequest{}, err
	}
	if req.MaxMemoryMB, err = integer("max-memory-mb"); err != nil {
		return deployRequest{}, err
	}
	if req.Force, err = boolean("force"); err != nil {
		return deployRequest{}, err
	}
	if req.AllowMissingPlugins, err = boolean("allow-missing-plugins"); err != nil {
		return deployRequest{}, err
	}
	if req.AllowMissingCapabilities, err = boolean("allow-missing-capabilities"); err != nil {
		return deployRequest{}, err
	}
	if req.AllowNoEntryPoint, err = boolean("allow-no-entry-point"); err != nil {
		return deployRequest{}, err
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "task-queue" {
			req.TaskQueueSet = true
		}
	})
	if metaErr == nil {
		req.Meta = meta
	}
	// The tenant this deploy belongs to: flag, then environment, then the single-tenant default.
	// Until cleat#1038 the INSERT did not list tenant_id at all, so every deploy landed on the
	// default tenant whatever the configuration said, and a second tenant deploying the same
	// name and version OVERWROTE the first one's binary (the conflict target is
	// (tenant_id, name, version)).
	req.Tenant = resolveDeployTenant(tenantFlag, getenv("CLEAT_TENANT_ID"))
	req.TenantFlag = tenantFlag
	req.TenantSet = globalExplicit["tenant"]
	return req, nil
}

// ---------------------------------------------------------------------------
// The PostgreSQL target
// ---------------------------------------------------------------------------

// postgresDeployUpsert is the write. The INSERT ... SET body and its conflict target are the ones
// `cleat deploy` always used, with one change (cleat#4878 S5): a redeploy keeps the row's queue
// unless --task-queue was passed. $8 is the queue written on INSERT (the flag's value, which is
// "default" when it was not passed); $12 is the queue written on conflict, NULL when the flag was
// not passed, so the existing value stays. It is the rule S1 gave the three stores. It is executed with ExecContext, not read
// back with RETURNING: a BEFORE trigger may suppress the write by returning NULL, so a
// successful Exec with zero affected rows is still a successful deploy (the base `cleat deploy`
// committed and printed success for it). Whether the row existed before this write is read in
// the same transaction first (see Deploy), using only tenant_id, name and version -- columns the
// replacement check has already read. The memory request uses $13 on conflict as well as insert,
// so the deploy role needs no SELECT grant for the new column.
const postgresDeployUpsert = `INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, max_history_length, tenant_id, entry_point_schemas, max_memory_mb)
			 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10, $11, $13)
			 ON CONFLICT (tenant_id, name, version) DO UPDATE SET
			   wasm_bytes = EXCLUDED.wasm_bytes,
			   abi_version = EXCLUDED.abi_version,
			   plugin_deps = EXCLUDED.plugin_deps,
			   min_version = EXCLUDED.min_version,
			   entry_points = EXCLUDED.entry_points,
			   task_queue = COALESCE($12::text, workflow_defs.task_queue),
			   max_history_length = EXCLUDED.max_history_length,
			   max_memory_mb = $13,
			   entry_point_schemas = EXCLUDED.entry_point_schemas`

// postgresDeployExistedQuery reads whether the row exists before the write, deciding the
// created/updated label. It names only tenant_id, name and version: columns the replacement
// check has already read in this transaction and a column-grant role may read.
const postgresDeployExistedQuery = `SELECT EXISTS(SELECT 1 FROM workflow_defs WHERE tenant_id = $1 AND name = $2 AND version = $3)`

type postgresTarget struct {
	ConnStr string
	Stderr  io.Writer                     // warnings printed during Deploy; nil means io.Discard
	open    func(string) (*sql.DB, error) // nil means openPostgresDB
	getenv  func(string) string           // nil means os.Getenv
}

// errPQDebugSet is fixed text (see fixedCause): it holds no byte of the string or environment.
var errPQDebugSet = fixedCause("PQGO_DEBUG is set; the PostgreSQL driver's trace prints the connection settings, password included, to stderr, so no connection is made while it is set; unset PQGO_DEBUG and run again")

const directDeployMemoryCapMB = int(engine.DefaultWasmtimeMemoryLimitBytes >> 20)

func validateDirectDeployMemory(requestMB int, artifact []byte) error {
	if err := engine.ValidateWorkflowMaxMemoryMB(requestMB, directDeployMemoryCapMB, artifact); err != nil {
		// The diagnostic contains only policy text and integer limits.
		return &deployError{Class: errDeployRefused, Stage: stageMemoryValidation, Cause: fixedCause(err.Error())}
	}
	return nil
}

func (t *postgresTarget) Deploy(ctx context.Context, req deployRequest) (deployResult, error) {
	if err := validateDirectDeployMemory(req.MaxMemoryMB, req.WASMBytes); err != nil {
		return deployResult{}, err
	}
	stderr := t.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	open := t.open
	if open == nil {
		open = openPostgresDB
	}
	getenv := t.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	// lib/pq prints every connection setting, the password included, to stderr when PQGO_DEBUG
	// is "1", before it dials, and reads the variable once at init. Every PostgreSQL connection
	// `cleat deploy` makes goes through here, so refusing here covers all of them.
	if getenv("PQGO_DEBUG") != "" {
		return deployResult{}, &deployError{Class: errTargetUnsupportedFlag, Stage: stageConnect, Cause: errPQDebugSet}
	}

	db, err := open(t.ConnStr)
	if err != nil {
		// A string for another dialect, or one that reads as more than one, is refused here for
		// a target constructed directly; newDirectDeployTarget never builds a PostgreSQL target for one.
		class := errTargetUnreachable
		if _, nonPG := detectNonPostgresDialect(t.ConnStr); nonPG || classifyDSN(strings.TrimSpace(t.ConnStr)).Refused != "" {
			class = errTargetUnsupportedFlag
		}
		return deployResult{}, &deployError{Class: class, Stage: stageConnect, Cause: err, Advice: deployDBAdvice}
	}
	defer db.Close()

	if err := db.PingContext(ctx); err != nil {
		return deployResult{}, &deployError{Class: classifyPingError(err), Stage: stagePing, Cause: err, Advice: deployDBAdvice}
	}

	meta := req.Meta
	abiVersion := 1
	minVersion := 1
	pluginDepsJSON := "{}"
	if meta != nil {
		abiVersion = meta.ABIVersion
		minVersion = meta.MinCompatibleVersion
		if depsBytes, merr := json.Marshal(meta.PluginDeps); merr == nil {
			pluginDepsJSON = string(depsBytes)
		}
	}

	// The sidecar is read here, after the ping, exactly where it was read before: reading it
	// earlier would print a malformed-sidecar warning that an unreachable database never printed.
	entryPointSchemasJSON, err := readDeploySchemas(req.WASMPath, stderr)
	if err != nil {
		return deployResult{}, &deployError{Class: errDeployRefused, Stage: stageSchemas, Cause: err}
	}

	// cleat#3600. Before the transaction, so a refusal writes nothing. This path writes
	// the binary's plugin_deps to the row, so the two declarations are the same map.
	var declaredDeps map[string]string
	pluginDepVersion := 0 // 0: the next free number, which is not known until the transaction below
	if meta != nil {
		declaredDeps = meta.PluginDeps
		if meta.WorkflowVersion > 0 {
			pluginDepVersion = meta.WorkflowVersion
		}
	}
	if de := enforcePluginAdmission(ctx, db, dialectPostgres, req, meta, declaredDeps, pluginDepVersion); de != nil {
		return deployResult{}, de
	}
	// cleat#4526: the gate above checked only the names the build could read. Say what it could not check.
	if meta != nil && len(meta.PluginDepsUnknown) > 0 {
		fmt.Fprintf(stderr, "Warning: %d plugin call site(s) choose their plugin at run time; deploy checked only the named plugins and cannot check these: %s\n",
			len(meta.PluginDepsUnknown), strings.Join(meta.PluginDepsUnknown, "; "))
	}
	// cleat#4946 §9.10: say when the artefact's required capability set cannot be judged, as the
	// line above does for plugin deps. `cleat deploy` is not capability-gated (the definition
	// POST is), so this is information, not a decision.
	warnUnmeasuredCapabilitySet(stderr, req.WASMBytes)

	// cleat#2065. workflow_defs carries row-level security, so the version query and the write
	// are RLS-scoped: set cleat.tenant_id inside a transaction before any tenant-scoped
	// statement (mirrors engine/db.go's beginTxWithRLS).
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageBegin, Cause: err}
	}
	if _, err := tx.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", req.Tenant); err != nil {
		_ = tx.Rollback()
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageTenantContext, Cause: err}
	}

	// Use the version embedded in WASM metadata if available; otherwise auto-increment.
	// Scoped to the tenant (cleat#4878 S5): before, this saw every tenant's versions on a
	// connection that bypasses row-level security (a superuser, or BYPASSRLS).
	version := 1
	if meta != nil && meta.WorkflowVersion > 0 {
		version = meta.WorkflowVersion
	} else {
		err = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) + 1 FROM workflow_defs WHERE tenant_id = $1 AND name = $2", req.Tenant, req.Name).Scan(&version)
		if err != nil {
			_ = tx.Rollback()
			return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageMaxVersion, Cause: err}
		}
	}

	// The same rule PostgresStore.DeployWorkflowDef applies, from the same function,
	// so `cleat deploy` and every store-backed deploy path refuse the same thing.
	replaced, cerr := engine.CheckWorkflowDefReplacementPostgres(ctx, tx, req.Tenant, req.Name, version, req.WASMBytes, req.Force)
	if cerr != nil {
		_ = tx.Rollback()
		var unchanged *engine.WorkflowDefUnchangedError
		if errors.As(cerr, &unchanged) {
			return deployResult{Version: version, Outcome: deployUnchanged, NoOp: unchanged}, nil
		}
		return deployResult{}, &deployError{Class: classifyReplacementError(cerr), Stage: stageReplacementCheck, Cause: cerr}
	}

	// Whether the row exists before the write decides created vs updated. One plain read in
	// this transaction, not RETURNING: a BEFORE trigger that suppresses the write returns no
	// row from a RETURNING query, which is not an error. The read names only tenant_id, name
	// and version, columns the replacement check has already read.
	var existed bool
	err = tx.QueryRowContext(ctx, postgresDeployExistedQuery, req.Tenant, req.Name, version).Scan(&existed)
	if err != nil {
		_ = tx.Rollback()
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageInsert, Cause: err}
	}
	if _, err := tx.ExecContext(ctx, postgresDeployUpsert,
		req.Name, version, req.WASMBytes, abiVersion, pluginDepsJSON, minVersion, []string{}, req.TaskQueue, req.MaxHistory,
		req.Tenant, entryPointSchemasJSON,
		sql.NullString{String: req.TaskQueue, Valid: req.TaskQueueSet}, req.MaxMemoryMB,
	); err != nil {
		_ = tx.Rollback()
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageInsert, Cause: err}
	}
	res := deployResult{Version: version}
	// Read from the check's own byte comparison under the row lock, before the write, so it has
	// the same basis as existed above.
	res.Replaced = existed && replaced
	// Without --task-queue the row keeps its queue, so say which one it is. Read in this
	// transaction after the write, before the commit: the upsert holds the row's lock until
	// then, so the value read is the one this commit makes durable. With --task-queue both arms
	// of the upsert wrote that value and nothing needs reading.
	if !req.TaskQueueSet {
		var q string
		switch qerr := tx.QueryRowContext(ctx,
			`SELECT task_queue FROM workflow_defs WHERE tenant_id = $1 AND name = $2 AND version = $3`,
			req.Tenant, req.Name, version).Scan(&q); {
		case qerr == nil:
			res.TaskQueue, res.QueueRead = q, true
		case errors.Is(qerr, sql.ErrNoRows):
			// A BEFORE trigger suppressed the write: there is no row to report a queue for.
			res.QueueUnknown = true
		default:
			_ = tx.Rollback()
			return deployResult{}, &deployError{Class: classifyDBError(qerr, errTargetServerFault), Stage: stageQueueRead, Cause: qerr}
		}
	}
	if err := tx.Commit(); err != nil {
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageCommit, Cause: err}
	}

	res.Outcome = deployCreated
	if existed {
		res.Outcome = deployUpdated
	}
	return res, nil
}

// readDeploySchemas keeps the normalisation `cleat deploy` always had. cleat#3150: `cleat build`
// writes a `<wasm>.schema.json` sidecar next to the binary when it computed one
// (entrypoint_schemas.go's buildEntryPointSchemas); `cleatctl deploy workflow` already reads it
// (cmd/cleatctl/deploy.go), and this mirrors that read so the documented `cleat deploy` path
// does not silently omit it. Absence is not an error -- an older build, or a build from a
// language internal/jsonschema has no emitter for yet, simply has none.
//
// Any read error returns nil, nil with no output. A sidecar that does not unmarshal prints a
// warning and returns nil, nil. An empty map returns nil, nil; otherwise the map is re-marshalled
// (the raw bytes are NOT passed through). entry_point_schemas is nullable with no default
// (migrations/postgres/006): "no schema was computed" is a real state, and a nil []byte binds to
// SQL NULL rather than the literal `null` json.Marshal(nil map) would produce -- mirroring
// engine/store_deployment.go's DeployWorkflowDef. The only error is the marshal failure.
func readDeploySchemas(wasmPath string, stderr io.Writer) ([]byte, error) {
	var entryPointSchemas map[string]engine.EntryPointSchema
	if schemaBytes, serr := os.ReadFile(wasmPath + ".schema.json"); serr == nil {
		if uerr := json.Unmarshal(schemaBytes, &entryPointSchemas); uerr != nil {
			fmt.Fprintf(stderr, "Warning: %s.schema.json is not valid JSON, deploying without entry point schemas: %v\n", wasmPath, uerr)
			entryPointSchemas = nil
		}
	}
	if len(entryPointSchemas) == 0 {
		return nil, nil
	}
	return json.Marshal(entryPointSchemas)
}

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

// renderDeploy is the one place the post-selection text lives. It returns the exit code.
func renderDeploy(stdout, stderr io.Writer, req deployRequest, res deployResult, err error) int {
	if err != nil {
		var de *deployError
		if errors.As(err, &de) {
			if de.Stage == stageReplacementCheck {
				reportDeployCheckError(stdout, stderr, de.Cause)
				return 1
			}
			fmt.Fprintf(stderr, "%s\n", de.Error())
			if de.Advice != "" {
				fmt.Fprintln(stderr, de.Advice)
			}
			return 1
		}
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if res.Worker != nil {
		res.Worker.render(stdout, stderr, req, res)
		return 0
	}
	if res.Outcome == deployUnchanged {
		reportDeployCheckError(stdout, stderr, res.NoOp)
		return 0
	}
	fmt.Fprintf(stdout, "Deployed workflow %q version %d (%d bytes)%s%s\n", req.Name, res.Version, len(req.WASMBytes), queueClause(req, res), dialectSuffix(res.Dialect))
	if res.Replaced {
		fmt.Fprintf(stdout, "  Replaced the existing definition: version %d held different bytes.\n", res.Version)
	}
	if meta := req.Meta; meta != nil {
		fmt.Fprintf(stdout, "  Metadata: %s v%d (ABI: %d, min ver: %d, plugins: %s)\n",
			meta.WorkflowName, meta.WorkflowVersion,
			meta.ABIVersion, meta.MinCompatibleVersion, formatPluginDeps(meta))
		if meta.SourceDigest != "" {
			fmt.Fprintf(stdout, "  Source digest: %s\n", meta.SourceDigest)
		}
	}
	return 0
}

// queueClause names the queue only when this deploy established it: the value it wrote
// (--task-queue, or the default on a first insert) or a value read back in the write path. A deploy
// that could not establish one prints no clause rather than a guess. An empty queue that WAS read
// prints as "" and never as "default": presence is QueueRead, not the string.
func queueClause(req deployRequest, res deployResult) string {
	switch {
	case res.QueueUnknown:
		return ""
	case res.QueueRead:
		return fmt.Sprintf(" to queue %q", res.TaskQueue)
	}
	return fmt.Sprintf(" to queue %q", req.TaskQueue)
}

// dialectSuffix is ` (mysql)` / ` (mssql)` for those dialects and nothing for PostgreSQL, whose
// success text is unchanged.
func dialectSuffix(d dbDialect) string {
	if d == dialectMySQL || d == dialectMSSQL {
		return " (" + d.String() + ")"
	}
	return ""
}

// enforcePluginAdmission is the plugin-dependency gate all three direct targets run before they
// write (cleat#3600). The registry is read in the detected dialect: MySQL's table is
// registered_plugins, PostgreSQL's and SQL Server's admin.registered_plugins. It returns nil to
// proceed.
func enforcePluginAdmission(ctx context.Context, db *sql.DB, d dbDialect, req deployRequest, meta *wasm.Metadata, declaredDeps map[string]string, version int) *deployError {
	pluginReg := &engine.PluginNameRegistry{DB: db, Dialect: d.engineDialect()}
	if perr := engine.EnforcePluginDeps(ctx, pluginReg, declaredDeps, declaredDeps, engine.EnforceOptions{
		AllowMissing: req.AllowMissingPlugins,
		Log:          slog.Default(),
		Recorder:     pluginReg,
		Override:     engine.PluginDepOverride{TenantID: req.Tenant, Definition: req.Name, Version: version, Via: "cleat-deploy", Actor: engine.CommandLineActor()},
	}); perr != nil {
		de := &deployError{Class: classifyDBError(perr, errTargetServerFault), Stage: stagePluginGate, Cause: perr}
		if errors.Is(perr, engine.ErrUnmetPluginDeps) {
			de.Class = errDeployRefused
			de.Advice = engine.UnmetPluginDepsCLIAdvice
		}
		return de
	}
	return nil
}
