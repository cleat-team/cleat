package main

// Direct deployment on MySQL and SQL Server (cleat#4878 S5, design §7).
//
// `cleat deploy --db` used to refuse both. It now takes the store path `deploy-workflow` already
// exercises, in-process: engine.MySQLStoreFactory / MSSQLStoreFactory open a store scoped to the
// resolved tenant, and DeployWorkflowDef writes the row under the same replacement rule every
// store-backed deploy applies. This file holds what is specific to those two dialects:
// resolving and normalising the connection string, the tenant rules, and the target itself.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Fixed texts. None is derived from the connection string, so none can carry a credential.
const (
	errPGParseText    = fixedCause("the PostgreSQL connection string could not be parsed; write it as a postgres:// URL (postgres://user:password@host:5432/database) or as host=... user=... dbname=... keywords")
	errMySQLParseText = fixedCause("the MySQL connection string could not be parsed; write it in the native form user:password@tcp(host:3306)/database?params")
	errMSSQLParseText = fixedCause("the SQL Server connection string could not be parsed; write it as sqlserver://user:password@host:1433?database=name, or as an ADO string starting with server=")
	errMySQLNoDB      = fixedCause("the MySQL connection string names no database; write it as user:password@tcp(host:3306)/database")
	errMSSQLNoDB      = fixedCause("the SQL Server connection string names no database; add ?database=name to the URL, or database=name to the ADO string")
	errMySQLNormalise = fixedCause("the MySQL connection string could not be rewritten safely (its user, password, address or database changes when it is re-read); percent-encode special characters in the database name only (the MySQL driver does not decode the user name or password, so a credential with such characters must be changed, not escaped)")
	errMySQLNoUser    = fixedCause("the MySQL connection string has a password but no user name; add the user name before the colon")
	errChangePassword = fixedCause(`the SQL Server connection string sets "change password"; cleat deploy does not change a login's password, so it does not connect with that key set; remove it and run again`)
	errEmptyQueue     = fixedCause("--task-queue was given an empty queue name; omit --task-queue to keep the definition's queue (a new definition gets \"default\"), or name a queue")
)

// directTarget is a connection string resolved for one dialect.
type directTarget struct {
	Dialect dbDialect
	ConnStr string // trimmed
	// MySQLDSN is the DSN opened for the registry read and the precheck, with parseTime forced on
	// (MySQLStore.ListWorkflowDefs scans created_at into time.Time); MySQLBaseDSN is the same
	// with the database removed, as the store factory expects; MySQLDB is the database named.
	MySQLDSN, MySQLBaseDSN, MySQLDB string
	red                             *credRedactor
}

func targetRefusal(stage deployStage, cause error) *deployError {
	return &deployError{Class: errTargetUnsupportedFlag, Stage: stage, Cause: cause}
}

// resolveDirectTarget parses connStr for its dialect and refuses what a deploy cannot use. It is
// pure: it connects to nothing, so it runs before the artefact is read. A parse failure prints
// FIXED text and never the parser's message, which can echo the string.
func resolveDirectTarget(connStr string) (directTarget, *deployError) {
	s := strings.TrimSpace(connStr)
	c := classifyDSN(s)
	if c.Refused != "" {
		return directTarget{}, targetRefusal(stageSelect, fixedCause(c.Refused))
	}
	dt := directTarget{Dialect: c.Dialect, ConnStr: s}
	switch c.Dialect {
	case dialectPostgres:
		cfg, err := pq.NewConfig(s)
		if err != nil {
			return directTarget{}, targetRefusal(stageConnect, errPGParseText)
		}
		dt.red = newCredentialRedactor(c.Dialect, s, cfg.Password, true, c)
	case dialectMySQL:
		cfg, err := mysql.ParseDSN(s)
		if err != nil {
			return directTarget{}, targetRefusal(stageConnect, errMySQLParseText)
		}
		if cfg.DBName == "" {
			return directTarget{}, targetRefusal(stageSelect, errMySQLNoDB)
		}
		if cfg.User == "" && cfg.Passwd != "" {
			// FormatDSN writes no userinfo for an empty user and would drop the password.
			return directTarget{}, targetRefusal(stageSelect, errMySQLNoUser)
		}
		cfg.ParseTime = true
		full := cfg.FormatDSN()
		baseCfg := cfg.Clone()
		baseCfg.DBName = ""
		base := baseCfg.FormatDSN()
		if !mysqlRoundTrips(cfg, full, base) {
			return directTarget{}, targetRefusal(stageSelect, errMySQLNormalise)
		}
		dt.MySQLDSN, dt.MySQLBaseDSN, dt.MySQLDB = full, base, cfg.DBName
		dt.red = newCredentialRedactor(c.Dialect, s, cfg.Passwd, true, c)
	case dialectMSSQL:
		cfg, err := mssqlConfig(s)
		if err != nil {
			return directTarget{}, targetRefusal(stageConnect, errMSSQLParseText)
		}
		if cfg.Database == "" {
			return directTarget{}, targetRefusal(stageSelect, errMSSQLNoDB)
		}
		if cfg.ChangePassword != "" {
			return directTarget{}, targetRefusal(stageSelect, errChangePassword)
		}
		dt.red = newCredentialRedactor(c.Dialect, s, cfg.Password, true, c)
	}
	return dt, nil
}

// mysqlRoundTrips re-reads the rewritten DSNs and checks that nothing a connection depends on
// changed, including through the factory's own rule for inserting a database name (after the LAST
// '/').
func mysqlRoundTrips(orig *mysql.Config, full, base string) bool {
	same := func(a, b *mysql.Config) bool {
		return a.User == b.User && a.Passwd == b.Passwd && a.Net == b.Net && a.Addr == b.Addr
	}
	f, err := mysql.ParseDSN(full)
	if err != nil || !same(orig, f) || f.DBName != orig.DBName {
		return false
	}
	b, err := mysql.ParseDSN(base)
	if err != nil || !same(orig, b) || b.DBName != "" {
		return false
	}
	// engine.MySQLStoreFactory.buildTenantDSN
	const probe = "s5probe"
	slash := strings.LastIndex(base, "/")
	if slash < 0 {
		return false
	}
	p, err := mysql.ParseDSN(base[:slash+1] + probe + base[slash+1:])
	return err == nil && same(orig, p) && p.DBName == probe
}

// directTenant resolves the tenant a direct deploy writes under, per dialect (design §5, D1, D12).
// note is a line for stderr, or "".
func directTenant(d dbDialect, req deployRequest) (tenant, note string, derr *deployError) {
	switch d {
	case dialectMySQL:
		// MySQL holds one tenant, engine.DefaultTenantUUID: a second is refused by the schema.
		// The raw --tenant value decides; an ambient CLEAT_TENANT_ID that names another tenant is
		// ignored with a note, never an error.
		if f := req.TenantFlag; f != "" && !strings.EqualFold(f, engine.DefaultTenantUUID) {
			return "", "", targetRefusal(stageSelect, fixedCause(
				"MySQL has one tenant, "+engine.DefaultTenantUUID+" (engine.DefaultTenantUUID); omit --tenant or pass that value"))
		}
		if req.TenantFlag == "" && req.Tenant != "" && !strings.EqualFold(req.Tenant, engine.DefaultTenantUUID) {
			note = "note: CLEAT_TENANT_ID names another tenant, but MySQL has one tenant; deploying to " + engine.DefaultTenantUUID
		}
		return engine.DefaultTenantUUID, note, nil
	case dialectMSSQL:
		t := strings.TrimSpace(req.Tenant)
		u, err := uuid.Parse(t)
		if err != nil || len(t) != 36 || !strings.EqualFold(u.String(), t) {
			return "", "", targetRefusal(stageSelect, fixedCause(
				"the tenant is not a canonical UUID; write it as 8-4-4-4-12 hexadecimal digits, for example "+engine.DefaultTenantUUID))
		}
		return u.String(), "", nil
	}
	return req.Tenant, "", nil
}

// validateDirectSelection is everything about a database deploy that can be refused without
// reading the artefact or connecting (design §5: "before reading the artefact"). It runs for dry
// runs too.
func validateDirectSelection(connStr string, req deployRequest, taskQueueGiven string, taskQueueSet bool) *deployError {
	if taskQueueSet && strings.TrimSpace(taskQueueGiven) == "" {
		return targetRefusal(stageSelect, errEmptyQueue)
	}
	if strings.TrimSpace(connStr) == "" {
		return nil
	}
	dt, derr := resolveDirectTarget(connStr)
	if derr != nil {
		return derr
	}
	_, _, derr = directTenant(dt.Dialect, req)
	return derr
}

// scrubbingTarget.Deploy makes every cause pass the redactor.
func (t *scrubbingTarget) Deploy(ctx context.Context, req deployRequest) (deployResult, error) {
	res, err := t.inner.Deploy(ctx, req)
	if err == nil {
		return res, nil
	}
	var de *deployError
	if errors.As(err, &de) {
		c := *de
		c.Cause = t.red.causeAt(de.Stage, de.Cause)
		return res, &c
	}
	return res, t.red.cause(err)
}

// storeTarget deploys through an engine store: MySQL and SQL Server.
type storeTarget struct {
	ConnStr string
	Stderr  io.Writer
	// Seams for tests; nil means the production function.
	openDB          func(d dbDialect, dsn string) (*sql.DB, error)
	setDriverLogger func(mysql.Logger) error
	mysqlFactory    func(db *sql.DB, baseDSN string) engine.StoreFactory
	mssqlFactory    func(dsn string) engine.StoreFactory
}

func (t *storeTarget) Deploy(ctx context.Context, req deployRequest) (deployResult, error) {
	if err := validateDirectDeployMemory(req.MaxMemoryMB, req.WASMBytes); err != nil {
		return deployResult{}, err
	}
	stderr := t.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	dt, derr := resolveDirectTarget(t.ConnStr)
	if derr != nil {
		return deployResult{}, derr
	}
	tenant, note, derr := directTenant(dt.Dialect, req)
	if derr != nil {
		return deployResult{}, derr
	}
	if note != "" {
		fmt.Fprintln(stderr, note)
	}
	req.Tenant = tenant

	// The MySQL driver logs to stderr by default, and its lines can name the address and user.
	// Installed before the first Open, because sql.Open builds the connector (and so parses the
	// DSN) at Open time. Process-global, which a one-shot CLI can afford.
	if dt.Dialect == dialectMySQL {
		set := t.setDriverLogger
		if set == nil {
			set = mysql.SetLogger
		}
		if err := set(&mysql.NopLogger{}); err != nil {
			return deployResult{}, &deployError{Class: errTargetServerFault, Stage: stageConnect,
				Cause: fixedCause("the MySQL driver's own log output could not be suppressed, so no connection is made")}
		}
	}

	dsn := dt.ConnStr
	if dt.Dialect == dialectMySQL {
		dsn = dt.MySQLDSN
	}
	open := t.openDB
	if open == nil {
		open = openDialectDB
	}
	db, err := open(dt.Dialect, dsn)
	if err != nil {
		return deployResult{}, &deployError{Class: errTargetUnreachable, Stage: stageConnect, Cause: err, Advice: deployDBAdvice}
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return deployResult{}, &deployError{Class: classifyPingError(err), Stage: stagePing, Cause: err, Advice: deployDBAdvice}
	}

	// Opening the MySQL tenant store runs CREATE DATABASE IF NOT EXISTS, so an unprepared server
	// would get an empty database no worker serves. Look first.
	if dt.Dialect == dialectMySQL {
		name := engine.MySQLTenantDatabaseName(tenant)
		if derr := mysqlTenantSchemaPresent(ctx, db, name); derr != nil {
			return deployResult{}, derr
		}
	}

	entryPointSchemasJSON, err := readDeploySchemas(req.WASMPath, stderr)
	if err != nil {
		return deployResult{}, &deployError{Class: errDeployRefused, Stage: stageSchemas, Cause: err}
	}
	var schemas map[string]engine.EntryPointSchema
	if len(entryPointSchemasJSON) > 0 {
		if err := json.Unmarshal(entryPointSchemasJSON, &schemas); err != nil {
			return deployResult{}, &deployError{Class: errDeployRefused, Stage: stageSchemas, Cause: err}
		}
	}

	meta := req.Meta
	abiVersion, minVersion := 1, 1
	var declaredDeps map[string]string
	pluginDepVersion := 0
	if meta != nil {
		abiVersion, minVersion = meta.ABIVersion, meta.MinCompatibleVersion
		declaredDeps = meta.PluginDeps
		if meta.WorkflowVersion > 0 {
			pluginDepVersion = meta.WorkflowVersion
		}
	}
	if de := enforcePluginAdmission(ctx, db, dt.Dialect, req, meta, declaredDeps, pluginDepVersion); de != nil {
		return deployResult{}, de
	}
	reportUnreadablePluginsAndCapabilities(stderr, req)

	var factory engine.StoreFactory
	switch dt.Dialect {
	case dialectMySQL:
		if t.mysqlFactory != nil {
			factory = t.mysqlFactory(db, dt.MySQLBaseDSN)
		} else {
			// The factory logs "creating tenant database" at INFO through slog's default
			// handler, which would put a line on stderr of every deploy; a one-shot CLI reports
			// through its own messages.
			factory = engine.NewMySQLStoreFactory(db, dt.MySQLBaseDSN).WithLogger(quietLogger())
		}
	default:
		if t.mssqlFactory != nil {
			factory = t.mssqlFactory(dt.ConnStr)
		} else {
			factory = engine.NewMSSQLStoreFactory(dt.ConnStr).WithLogger(quietLogger())
		}
	}
	if c, ok := factory.(io.Closer); ok {
		defer c.Close()
	}
	store, closer, err := factory.OpenStore(ctx, tenant, "default")
	if err != nil {
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageOpenStore, Cause: err}
	}
	defer closer.Close()

	// The version in the binary's metadata wins; otherwise the next free number for this tenant's
	// definition of that name.
	defs, err := store.ListWorkflowDefs(ctx, req.Name)
	if err != nil {
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageMaxVersion, Cause: err}
	}
	version := 1
	for _, d := range defs {
		if d.Version >= version {
			version = d.Version + 1
		}
	}
	if meta != nil && meta.WorkflowVersion > 0 {
		version = meta.WorkflowVersion
	}
	existed := false
	for _, d := range defs {
		if d.Version == version {
			existed = true
		}
	}

	def := &engine.WorkflowDef{
		Name: req.Name, Version: version, WASMBytes: req.WASMBytes,
		ABIVersion: abiVersion, MinVersion: minVersion,
		PluginDeps:        declaredDeps,
		EntryPointSchemas: schemas,
		MaxHistoryLength:  req.MaxHistory,
		MaxMemoryMB:       req.MaxMemoryMB,
		CreatedAt:         time.Now(),
		// --force is the store's own override of the open-runs rule.
		ReplaceUnderOpenRuns: req.Force,
		// The payload has no opinion about exposure, disabled_at, gc_eligible or
		// input_validation_disabled, so a redeploy keeps the row's.
		CarryForwardOnConflict: true,
	}
	// The queue is written only when --task-queue was passed; otherwise the store keeps the row's
	// (and a new row gets "default"), which is what S1 gave it.
	if req.TaskQueueSet {
		def.TaskQueue = req.TaskQueue
	}
	res := deployResult{Version: version, Dialect: dt.Dialect}
	if err := store.DeployWorkflowDef(ctx, def); err != nil {
		var unchanged *engine.WorkflowDefUnchangedError
		if errors.As(err, &unchanged) {
			return deployResult{Version: version, Outcome: deployUnchanged, NoOp: unchanged, Dialect: dt.Dialect}, nil
		}
		if classifyReplacementError(err) == errTargetConflict {
			return deployResult{}, &deployError{Class: errTargetConflict, Stage: stageReplacementCheck, Cause: err}
		}
		stage := stageInsert
		var se *engine.DeployStageError
		if errors.As(err, &se) {
			switch se.Stage {
			case engine.DeployStageBegin:
				stage = stageBegin
			case engine.DeployStageTenantContext:
				stage = stageTenantContext
			case engine.DeployStageReplacementCheck:
				stage = stageReplacementCheck
			case engine.DeployStageCommit:
				stage = stageCommit
			}
		}
		return deployResult{}, &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stage, Cause: err}
	}
	res.Outcome = deployCreated
	if existed {
		res.Outcome = deployUpdated
	}
	// The store commits inside DeployWorkflowDef, so the queue is read after the fact. If another
	// client wrote the same (tenant, name, version) in between, that is the value reported; the
	// engine API gives no way to read inside its transaction. A failed read costs the queue
	// clause, never the deploy: it is already durable.
	if !req.TaskQueueSet {
		res.QueueUnknown = true
		if after, err := store.ListWorkflowDefs(ctx, req.Name); err == nil {
			for _, d := range after {
				if d.Version == version {
					res.TaskQueue, res.QueueRead, res.QueueUnknown = d.TaskQueue, true, false
				}
			}
		}
	}
	return res, nil
}

// mysqlTenantSchemaPresent refuses before OpenStore when the tenant database has no workflow_defs
// table (or this user cannot see one). Cause text names the remedy and the database, which is
// derived from the tenant and so is not a credential.
func mysqlTenantSchemaPresent(ctx context.Context, db *sql.DB, name string) *deployError {
	var n int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = 'workflow_defs'`, name).Scan(&n)
	if err != nil {
		return &deployError{Class: classifyDBError(err, errTargetServerFault), Stage: stageOpenStore, Cause: err}
	}
	if n == 0 {
		return &deployError{Class: errTargetServerFault, Stage: stageOpenStore, Cause: fixedCause(
			"tenant database " + name + " has no workflow_defs table, or this user cannot see it; start a worker once against this database " +
				"(the worker creates and migrates the tenant database), or grant this user SELECT, INSERT and UPDATE on it and CREATE on it " +
				"(opening the tenant store runs CREATE DATABASE IF NOT EXISTS even when it exists), then deploy")}
	}
	return nil
}

// reportUnreadablePluginsAndCapabilities prints the two warnings every direct target prints after
// admission: plugin call sites the build could not name, and an unjudgeable capability set.
func reportUnreadablePluginsAndCapabilities(stderr io.Writer, req deployRequest) {
	if meta := req.Meta; meta != nil && len(meta.PluginDepsUnknown) > 0 {
		fmt.Fprintf(stderr, "Warning: %d plugin call site(s) choose their plugin at run time; deploy checked only the named plugins and cannot check these: %s\n",
			len(meta.PluginDepsUnknown), strings.Join(meta.PluginDepsUnknown, "; "))
	}
	warnUnmeasuredCapabilitySet(stderr, req.WASMBytes)
}

// quietLogger discards what the store factories log.
func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
