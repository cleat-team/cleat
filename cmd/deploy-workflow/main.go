// Command deploy-workflow deploys a workflow WASM binary to a cleat database.
// Supports postgres, mysql, and mssql backends. Used by e2e_test.sh.
//
// Build: go build -o deploy-workflow ./test/deploy_workflow.go
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	_ "github.com/microsoft/go-mssqldb"
)

func main() {
	dbURL := flag.String("db", "", "Database connection URL")
	driver := flag.String("driver", "postgres", "Database driver (postgres, mysql, mssql)")
	// cleat#3497: different bytes onto a version that still has open runs are
	// refused unless this is given. The embedded stamp wins here (chooseDeployVersion),
	// and `cleat build` stamps 1 by default, so a rebuild-and-redeploy lands on v1.
	force := flag.Bool("force", false, "replace the WASM of a version that has open runs and different bytes (a deliberate hot-fix: those runs will replay their history under the new code, and a running worker can keep the previous bytes for up to about 5 seconds after a replacement of the same length)")
	// cleat#3600 (owner D52): the explicit override of the plugin-dependency check, for a
	// definition deployed before the first worker carrying its plugin has registered.
	allowMissingPlugins := flag.Bool("allow-missing-plugins", false, "deploy even though a plugin this binary depends on has never been registered by any worker (logged; a run that needs it is released until a worker carrying it registers)")
	flag.Parse()

	args := flag.Args()
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: deploy-workflow [flags] <name> <wasm-file>")
		os.Exit(1)
	}
	if *dbURL == "" {
		*dbURL = os.Getenv("CLEAT_DB_URL")
	}
	if *dbURL == "" {
		fmt.Fprintln(os.Stderr, "error: --db or CLEAT_DB_URL required")
		os.Exit(1)
	}

	name := args[0]
	wasmPath := args[1]

	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error reading %s: %v\n", wasmPath, err)
		os.Exit(1)
	}
	if len(wasmBytes) == 0 {
		fmt.Fprintln(os.Stderr, "error: empty WASM file")
		os.Exit(1)
	}
	hash := sha256.Sum256(wasmBytes)

	ctx := context.Background()
	var store engine.WorkflowStore
	var closer io.Closer
	// registryDB is the connection the plugin-name registry is read through (cleat#3600).
	var registryDB *sql.DB

	switch *driver {
	case "postgres":
		db, err := sql.Open("postgres", *dbURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to open postgres: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()
		registryDB = db
		factory := engine.NewPostgresStoreFactory(db, "public")
		store, closer, err = factory.OpenStore(ctx, "00000000-0000-0000-0000-000000000000", "default")
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to open store: %v\n", err)
			os.Exit(1)
		}
		defer closer.Close()

	case "mysql":
		db, err := sql.Open("mysql", *dbURL)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to open mysql: %v\n", err)
			os.Exit(1)
		}
		defer db.Close()
		registryDB = db
		baseDSN := mysqlBaseDSN(*dbURL)
		factory := engine.NewMySQLStoreFactory(db, baseDSN)
		store, closer, err = factory.OpenStore(ctx, "00000000-0000-0000-0000-000000000000", "default")
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to open store: %v\n", err)
			os.Exit(1)
		}
		defer closer.Close()

	case "mssql":
		// The store factory holds its own pools; the registry read needs a plain connection.
		mdb, merr := sql.Open("sqlserver", *dbURL)
		if merr != nil {
			fmt.Fprintf(os.Stderr, "failed to open mssql: %v\n", merr)
			os.Exit(1)
		}
		defer mdb.Close()
		registryDB = mdb
		factory := engine.NewMSSQLStoreFactory(*dbURL)
		store, closer, err = factory.OpenStore(ctx, "00000000-0000-0000-0000-000000000000", "default")
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to open store: %v\n", err)
			os.Exit(1)
		}
		defer closer.Close()

	default:
		fmt.Fprintf(os.Stderr, "unsupported driver: %s\n", *driver)
		os.Exit(1)
	}

	// The version embedded in the WASM wins, and auto-increment is only the
	// fallback when there is none.
	//
	// This used to auto-increment unconditionally. The engine validates the
	// deployed row's version against the binary's own metadata at run time
	// (error_op "version_check"), so a redeploy of changed bytes wrote
	// def_version 2 for a binary still reporting 1, and every run of that
	// workflow then failed with:
	//
	//	version mismatch: workflow instance <id> expects def_version 2 but
	//	WASM binary metadata reports version 1 (def=<name>). The
	//	workflow_defs row and the deployed WASM binary are out of sync.
	//
	// Not a corner: this is the only multi-dialect deploy path cleat has --
	// cmd/cleat/db.go's openPostgresDB refuses a MySQL or SQL Server DSN and
	// names this binary as the alternative -- so on those two dialects the
	// SECOND deploy of any workflow produced one that could not run. Found by
	// pointing the port harness at this binary and re-running.
	//
	// cmd/cleat's deploy has always read the metadata first and falls back the
	// same way; this makes the two agree.
	version := 0
	// cleat#1986 slice 2c-ii: this binary has no --exposure flag, so the
	// artifact's own source declaration is the only class it can honour. Before
	// this it stored `auth` for every workflow, including one whose source
	// declares `internal` -- a fail-open on a path that reads the metadata
	// already, for the version.
	declared := engine.ExposureClass("")
	if meta, metaErr := wasm.ReadMetadata(wasmBytes); metaErr == nil {
		if meta.WorkflowVersion > 0 {
			version = meta.WorkflowVersion
		}
		declared = engine.ExposureClass(meta.Exposure)
	}
	// cleat#1986, Python half: a language with no wasm.Metadata write path of
	// its own declares exposure through its <wasm>.schema.json sidecar instead
	// (cmd/cleatctl/deploy.go's own read is the reference; see
	// engine.DeclaredExposureFromSchemas's doc comment for the refusal shape).
	// This binary is a test harness for Go workflows on MySQL/SQL Server, not
	// a documented Python deploy path, but the fallback costs nothing to keep
	// in step with cleatctl's -- and leaving it out would silently stop
	// honouring a Python artifact's declaration if one were ever pointed here.
	if declared == "" {
		if schemaBytes, serr := os.ReadFile(wasmPath + ".schema.json"); serr == nil {
			var entryPointSchemas map[string]engine.EntryPointSchema
			if jerr := json.Unmarshal(schemaBytes, &entryPointSchemas); jerr != nil {
				fmt.Fprintf(os.Stderr, "warning: %s.schema.json is not valid JSON, deploying without it: %v\n", wasmPath, jerr)
			} else if schemaDeclared, derr := engine.DeclaredExposureFromSchemas(entryPointSchemas); derr != nil {
				fmt.Fprintf(os.Stderr, "error: %s.schema.json: %v\n", wasmPath, derr)
				os.Exit(1)
			} else {
				declared = schemaDeclared
			}
		}
	}
	// The per-tenant operator opt-in (cleat#1986's enforcement slice). This
	// binary always deploys for engine.DefaultTenantUUID -- every OpenStore
	// call above passes that literal -- so that is the tenant whose grant is
	// checked. A store that does not implement the reader (MySQL; see
	// TenantExposurePolicyReader's own doc comment) is treated as "not opted
	// in", never as "nothing to check".
	tenantAllowsPublic := false
	if reader, ok := store.(engine.TenantExposurePolicyReader); ok {
		allowed, aerr := reader.AllowsPublicExposure(ctx, engine.DefaultTenantUUID)
		if aerr != nil {
			fmt.Fprintf(os.Stderr, "error: checking public exposure opt-in for tenant %s: %v\n", engine.DefaultTenantUUID, aerr)
			os.Exit(1)
		}
		tenantAllowsPublic = allowed
	}

	// requested is "" -- no manifest opinion -- so the declaration stands, and
	// `auth` when the artifact declares nothing. A malformed stamp in the file is
	// refused rather than read as an absence; see engine.ResolveExposure.
	exposure, err := engine.ResolveDeployableExposure(declared, "", tenantAllowsPublic, engine.DefaultTenantUUID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	// Determine next version number.
	existingDefs, _ := store.ListWorkflowDefs(ctx, name)
	nextVersion := 1
	for _, def := range existingDefs {
		if def.Version >= nextVersion {
			nextVersion = def.Version + 1
		}
		if len(def.WASMBytes) > 0 {
			existingHash := sha256.Sum256(def.WASMBytes)
			if existingHash == hash {
				fmt.Printf("WASM unchanged: %s v%d (skipped)\n", name, def.Version)
				return
			}
		}
	}
	version = chooseDeployVersion(version, nextVersion)
	minVersion := version - 1
	if minVersion < 1 {
		minVersion = 1
	}

	def := &engine.WorkflowDef{
		Name:       name,
		Version:    version,
		WASMBytes:  wasmBytes,
		ABIVersion: 1,
		MinVersion: minVersion,
		Exposure:   exposure,
		CreatedAt:  time.Now(),

		ReplaceUnderOpenRuns: *force,
	}
	// cleat#3600. Before the write, so a refusal leaves no row. This command records no
	// plugin_deps on the row, so the binary's embedded deps are the only declaration.
	var pluginReg engine.PluginRegistryAccess
	if registryDB != nil {
		pluginReg = &engine.PluginNameRegistry{DB: registryDB, Dialect: engine.Dialect(*driver)}
	}
	pluginSrc, pluginRec := engine.RegistrySplit(pluginReg)
	if perr := engine.EnforcePluginDeps(ctx, pluginSrc, engine.BinaryPluginDeps(wasmBytes), nil, engine.EnforceOptions{
		AllowMissing: *allowMissingPlugins,
		Log:          slog.Default(),
		Recorder:     pluginRec,
		Override:     engine.PluginDepOverride{TenantID: engine.DefaultTenantUUID, Definition: name, Version: version, Via: "deploy-workflow", Actor: engine.CommandLineActor()},
	}); perr != nil {
		fmt.Fprintf(os.Stderr, "error deploying %s v%d: %v\n", name, version, perr)
		if errors.Is(perr, engine.ErrUnmetPluginDeps) {
			fmt.Fprintln(os.Stderr, engine.UnmetPluginDepsCLIAdvice)
		}
		os.Exit(1)
	}
	if err := store.DeployWorkflowDef(ctx, def); err != nil {
		if reportDeployError(os.Stdout, os.Stderr, err, name, version) {
			return
		}
		os.Exit(1)
	}
	fmt.Printf("Deployed %s v%d (%d bytes, SHA256=%x) to %s\n",
		name, version, len(wasmBytes), hash[:8], *driver)
}

// reportDeployError prints what `deploy-workflow` says about a failed deploy. It
// returns true when the error is cleat#4545's no-op -- a SUCCESS, so the caller returns
// 0 having written nothing -- and false when it is a refusal, which the caller reports
// with exit 1.
//
// A function returning a bool, so the branch is testable without a database: an
// errors.As arm after the refusal's os.Exit is unreachable, and a forgotten branch
// still compiles and still exits 1.
func reportDeployError(stdout, stderr io.Writer, err error, name string, version int) bool {
	var unchanged *engine.WorkflowDefUnchangedError
	if errors.As(err, &unchanged) {
		fmt.Fprintln(stdout, engine.WorkflowDefUnchangedCLIOutput(unchanged))
		// This command takes --force; cleatctl deploy does not and prints no such line.
		fmt.Fprintln(stdout, "Pass --force to deploy the new bytes anyway.")
		return true
	}
	fmt.Fprintf(stderr, "error deploying %s v%d: %v\n", name, version, err)
	if errors.Is(err, engine.ErrWorkflowDefInUse) {
		fmt.Fprintln(stderr, engine.WorkflowDefInUseCLIAdvice)
	}
	return false
}

func mysqlBaseDSN(dsn string) string {
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	afterSlash := dsn[slash+1:]
	qIdx := strings.IndexByte(afterSlash, '?')
	if qIdx < 0 {
		return dsn[:slash+1]
	}
	return dsn[:slash+1] + afterSlash[qIdx:]
}

// chooseDeployVersion picks the version a deploy writes: the one embedded in
// the WASM when there is one, otherwise the next free number.
//
// A function so it can be tested. The rule is one line, and it was still worth
// extracting -- getting it wrong does not fail the deploy, it produces a
// workflow_defs row the engine rejects at RUN time, on a code path only the
// second deploy of a given workflow reaches.
func chooseDeployVersion(embedded, next int) int {
	if embedded > 0 {
		return embedded
	}
	return next
}
