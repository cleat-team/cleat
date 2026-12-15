package main

// The deploy target interface (cleat#4878, slice S3 of docs/design/deploy-targets.md §5).
//
// `cleat deploy` used to be one function that opened PostgreSQL, wrote the row and printed
// the result. This file separates the three things that function did: choosing a target
// (selectDeployTarget), doing the deploy (deployTarget.Deploy), and rendering the outcome
// (renderDeploy). The PostgreSQL path is the only target in S3 and its messages and exit
// codes are the ones runDeploy had.
//
// Seams for the slices that follow are marked "S4 seam:" (the worker/HTTP target) and
// "S5 seam:" (MySQL and SQL Server direct) where they sit.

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
	"github.com/lib/pq"
)

// deployTarget does one deploy. Implementations return a *deployError for a failure they
// classify, and render nothing themselves except the warnings the command always printed.
type deployTarget interface {
	Deploy(ctx context.Context, req deployRequest) (deployResult, error)
}

// deployRequest carries resolved inputs. The *Set fields record whether a flag was on the
// command line. Nothing in S3 reads them except tests: S4 refuses an explicit --tenant on the
// worker target and omits task_queue unless TaskQueueSet; S1/S5 write the queue only when
// TaskQueueSet.
type deployRequest struct {
	Name string
	// WASMPath: the sidecar is WASMPath+".schema.json"; each target reads it with
	// readDeploySchemas at its own point (PostgreSQL: after the ping, as before).
	WASMPath            string
	WASMBytes           []byte
	Meta                *wasm.Metadata // nil when ReadMetadata failed
	TaskQueue           string         // resolved value; the parser default "default" when not passed
	TaskQueueSet        bool
	MaxHistory          int
	Tenant              string // resolveDeployTenant(global --tenant, CLEAT_TENANT_ID)
	TenantSet           bool   // the global --tenant was passed
	Force               bool
	AllowMissingPlugins bool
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
	// NoOp is set only with deployUnchanged from a direct target.
	NoOp *engine.WorkflowDefUnchangedError
}

// Error classes (design §6). Read by nothing in S3 except tests: they are the keys S4's HTTP
// status mapping uses, not handled behaviour today.
var (
	errTargetUnsupportedFlag = errors.New("unsupported target option")
	errTargetUnreachable     = errors.New("target unreachable")
	errTargetAuthRefused     = errors.New("target refused the credential")
	errTargetConflict        = errors.New("target conflict")
	errDeployRefused         = errors.New("deploy refused")
	errTargetServerFault     = errors.New("target fault")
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
)

// prefix is the literal text today's `cleat deploy` printed for the stage.
func (s deployStage) prefix() string {
	switch s {
	case stageConnect:
		return "Error connecting to database"
	case stagePing:
		return "Error pinging database"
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
	var pqe *pq.Error
	if errors.As(err, &pqe) && pqe.Code.Class() == "28" {
		return errTargetAuthRefused
	}
	return errTargetUnreachable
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
func deployTargetInputs(localDB string, localDBExplicit bool, global targetInputs) targetInputs {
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
	return in
}

// selectDeployTarget is pure: it reads no credential and contacts nothing. In S3 it returns
// targetNone or targetDatabase only.
func selectDeployTarget(in targetInputs) (cliTarget, error) {
	// S4 seam: delete this rule and main()'s dispatch refusal; selectTarget's empty-value and
	// conflict rules then apply.
	if in.WorkerFlagName != "" {
		return cliTarget{}, &deployError{
			Class: errTargetUnsupportedFlag, Stage: stageSelect,
			Cause: refuseUnhonouredWorkerFlag("deploy", in.Explicit),
		}
	}
	// Notes are discarded on purpose: "note: CLEAT_API is ignored: --db was passed" would be a
	// new stderr line on today's --db path. S4 seam: pass stderr.
	t, err := selectTarget(in, io.Discard)
	if err != nil {
		return cliTarget{}, &deployError{Class: errTargetUnsupportedFlag, Stage: stageSelect, Cause: err}
	}
	// An ambient CLEAT_API alone does not select in S3: today's fall-through to the
	// no-database refusal is kept. S4 seam: return the worker selection.
	if t.Kind == targetWorker && t.Source == "CLEAT_API" {
		return cliTarget{Kind: targetNone}, nil
	}
	return t, nil
}

// errNoDeployDatabase is today's literal text; rendered as "Error: %v".
var errNoDeployDatabase = errors.New("no database configured. Set CLEAT_DATABASE_URL or --db to deploy, or pass --dry-run to preview without one.")

// checkDeployDestination refuses iff !dryRun && connStr == "", for targetNone and
// targetDatabase alike: exactly today's condition. The kind is not consulted for the database
// decision, so neither direction of "none <=> empty connStr" can make it disagree with the
// resolver. S4 seam: a worker kind needs no connStr (add the case with the HTTP target).
func checkDeployDestination(t cliTarget, connStr string, dryRun bool) error {
	_ = t
	if connStr == "" && !dryRun {
		return errNoDeployDatabase
	}
	return nil
}

// newDeployTarget is the dispatch boundary: runDeploy calls Deploy only through the interface
// it returns.
func newDeployTarget(t cliTarget, connStr string, stderr io.Writer) (deployTarget, error) {
	if t.Kind == targetWorker {
		// S4 seam: return the HTTP target.
		return nil, &deployError{
			Class: errTargetUnsupportedFlag, Stage: stageSelect,
			Cause: fmt.Errorf("deploying over a worker is #%d", issueDeployOverWorker),
		}
	}
	// Today any non-empty connStr deploys to PostgreSQL. S5 seam: pick the opener by dialect.
	return &postgresTarget{ConnStr: connStr, Stderr: stderr}, nil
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
	v, err := get("max-history-length")
	if err != nil {
		return deployRequest{}, err
	}
	g, ok := v.(flag.Getter)
	if !ok {
		return deployRequest{}, errors.New("internal error: deploy flag --max-history-length is not readable")
	}
	if req.MaxHistory, ok = g.Get().(int); !ok {
		return deployRequest{}, errors.New("internal error: deploy flag --max-history-length is not an int")
	}
	if req.Force, err = boolean("force"); err != nil {
		return deployRequest{}, err
	}
	if req.AllowMissingPlugins, err = boolean("allow-missing-plugins"); err != nil {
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
	req.TenantSet = globalExplicit["tenant"]
	return req, nil
}

// ---------------------------------------------------------------------------
// The PostgreSQL target
// ---------------------------------------------------------------------------

// postgresDeployUpsert is the write. The INSERT ... SET body, its conflict target and its eleven
// arguments are the ones `cleat deploy` always used. It is executed with ExecContext, not read
// back with RETURNING: a BEFORE trigger may suppress the write by returning NULL, so a
// successful Exec with zero affected rows is still a successful deploy (the base `cleat deploy`
// committed and printed success for it). Whether the row existed before this write is read in
// the same transaction first (see Deploy), using only tenant_id, name and version -- columns the
// replacement check has already read.
const postgresDeployUpsert = `INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, max_history_length, tenant_id, entry_point_schemas)
			 VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9, $10, $11)
			 ON CONFLICT (tenant_id, name, version) DO UPDATE SET
			   wasm_bytes = EXCLUDED.wasm_bytes,
			   abi_version = EXCLUDED.abi_version,
			   plugin_deps = EXCLUDED.plugin_deps,
			   min_version = EXCLUDED.min_version,
			   entry_points = EXCLUDED.entry_points,
			   task_queue = EXCLUDED.task_queue,
			   max_history_length = EXCLUDED.max_history_length,
			   entry_point_schemas = EXCLUDED.entry_point_schemas`

// postgresDeployExistedQuery reads whether the row exists before the write, deciding the
// created/updated label. It names only tenant_id, name and version: columns the replacement
// check has already read in this transaction and a column-grant role may read.
const postgresDeployExistedQuery = `SELECT EXISTS(SELECT 1 FROM workflow_defs WHERE tenant_id = $1 AND name = $2 AND version = $3)`

type postgresTarget struct {
	ConnStr string
	Stderr  io.Writer                     // warnings printed during Deploy; nil means io.Discard
	open    func(string) (*sql.DB, error) // nil means openPostgresDB. S5 seam: the dialect opener
}

func (t *postgresTarget) Deploy(ctx context.Context, req deployRequest) (deployResult, error) {
	stderr := t.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	open := t.open
	if open == nil {
		open = openPostgresDB
	}

	db, err := open(t.ConnStr)
	if err != nil {
		// S5 seam: a non-PostgreSQL DSN is refused here today; S5 selects its dialect instead.
		class := errTargetUnreachable
		if _, nonPG := detectNonPostgresDialect(t.ConnStr); nonPG {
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
	pluginReg := &engine.PluginNameRegistry{DB: db, Dialect: engine.DialectPostgres}
	if perr := engine.EnforcePluginDeps(ctx, pluginReg, declaredDeps, declaredDeps, engine.EnforceOptions{
		AllowMissing: req.AllowMissingPlugins,
		Log:          slog.Default(),
		Recorder:     pluginReg,
		Override:     engine.PluginDepOverride{TenantID: req.Tenant, Definition: req.Name, Version: pluginDepVersion, Via: "cleat-deploy", Actor: engine.CommandLineActor()},
	}); perr != nil {
		de := &deployError{Class: errTargetServerFault, Stage: stagePluginGate, Cause: perr}
		if errors.Is(perr, engine.ErrUnmetPluginDeps) {
			de.Class = errDeployRefused
			de.Advice = engine.UnmetPluginDepsCLIAdvice
		}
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
		return deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageBegin, Cause: err}
	}
	if _, err := tx.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", req.Tenant); err != nil {
		_ = tx.Rollback()
		return deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageTenantContext, Cause: err}
	}

	// Use the version embedded in WASM metadata if available; otherwise auto-increment.
	// Not tenant-predicated, as before. S5 seam: scope the read to the tenant.
	version := 1
	if meta != nil && meta.WorkflowVersion > 0 {
		version = meta.WorkflowVersion
	} else {
		err = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) + 1 FROM workflow_defs WHERE name = $1", req.Name).Scan(&version)
		if err != nil {
			_ = tx.Rollback()
			return deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageMaxVersion, Cause: err}
		}
	}

	// The same rule PostgresStore.DeployWorkflowDef applies, from the same function,
	// so `cleat deploy` and every store-backed deploy path refuse the same thing.
	if cerr := engine.CheckWorkflowDefReplacementPostgres(ctx, tx, req.Tenant, req.Name, version, req.WASMBytes, req.Force); cerr != nil {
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
		return deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageInsert, Cause: err}
	}
	if _, err := tx.ExecContext(ctx, postgresDeployUpsert,
		req.Name, version, req.WASMBytes, abiVersion, pluginDepsJSON, minVersion, []string{}, req.TaskQueue, req.MaxHistory,
		req.Tenant, entryPointSchemasJSON,
	); err != nil {
		_ = tx.Rollback()
		return deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageInsert, Cause: err}
	}
	if err := tx.Commit(); err != nil {
		return deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageCommit, Cause: err}
	}

	outcome := deployCreated
	if existed {
		outcome = deployUpdated
	}
	return deployResult{Version: version, Outcome: outcome}, nil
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
	if res.Outcome == deployUnchanged {
		reportDeployCheckError(stdout, stderr, res.NoOp)
		return 0
	}
	fmt.Fprintf(stdout, "Deployed workflow %q version %d (%d bytes) to queue %q\n", req.Name, res.Version, len(req.WASMBytes), req.TaskQueue)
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
