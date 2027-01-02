// Command cleat-worker is a production worker daemon for executing cleat
// workflows. It polls PostgreSQL for runnable workflow instances using
// SELECT ... FOR UPDATE SKIP LOCKED, loads WASM modules, replays event history,
// and drives execution. It handles workflow suspension (sleep, await signals),
// heartbeating, and database failover.
//
// Build:
//
//	go build -o cleat-worker ./cmd/cleat-worker/
//
// Run:
//
//	cleat-worker --db "postgres://user:pass@localhost/cleat?sslmode=disable"
package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	_ "net/http/pprof" //nolint:gosec // G108: registers /debug/pprof on DefaultServeMux, which this worker never serves. The API listener builds its own http.NewServeMux; pprof gets a separate opt-in listener behind --pprof-addr, empty by default. See the comment at the pprof server below.
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	// Embed the IANA timezone database in the binary.
	//
	// workflow_schedules.timezone holds an IANA name and the scheduler resolves
	// it with time.LoadLocation, which reads the SYSTEM zoneinfo database. On an
	// image without tzdata installed, every name except "UTC" and "Local" fails
	// to load -- and the failure is not loud: the schedule falls back to UTC and
	// fires at the wrong wall-clock time, on an image that is otherwise working.
	// A scaled-down base image would reintroduce the exact defect the timezone
	// column was added to remove.
	//
	// Roughly 450KB of binary. Cheap next to a scheduler that cannot be trusted
	// to know what "07:00 America/New_York" means.
	_ "time/tzdata"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/cleat-team/cleat/internal/tenantctx"
	"github.com/cleat-team/cleat/migration"
	"github.com/cleat-team/cleat/migrations"
	"github.com/cleat-team/cleat/monitoring/prometheus"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
	"golang.org/x/time/rate"

	// Database drivers
	_ "github.com/go-sql-driver/mysql"
	_ "github.com/microsoft/go-mssqldb"

	// Plugins
	// Every bundled plugin, blank-imported so its init() registers it.
	//
	// A plugin registers via an init() in its own package, which runs only if
	// the package is LINKED. --plugin-config supplies configuration and cannot
	// change that, so this block is the plugin feature set of the binary --
	// see IMPROVEMENT-PLAN.md 3.315, which found that only llm was here while
	// event-triggers, event-store, webhook-ingest and kafka-connect were built,
	// documented as features, and reachable from nothing. `cleat-worker
	// --list-plugins` prints what this block yields.
	//
	// Adding one here is not free: plugin.RunMigrations is FATAL at boot
	// (cmd/cleat-worker/main.go, os.Exit(1)), so a plugin whose migration
	// cannot run stops the worker starting.
	_ "github.com/cleat-team/cleat/plugins/auditlog"
	_ "github.com/cleat-team/cleat/plugins/blobstore"
	_ "github.com/cleat-team/cleat/plugins/dag"
	_ "github.com/cleat-team/cleat/plugins/datadogexport"
	_ "github.com/cleat-team/cleat/plugins/email"
	_ "github.com/cleat-team/cleat/plugins/eventstore"
	_ "github.com/cleat-team/cleat/plugins/eventtriggers"
	_ "github.com/cleat-team/cleat/plugins/featureflags"
	_ "github.com/cleat-team/cleat/plugins/jobqueue"
	_ "github.com/cleat-team/cleat/plugins/kafkaconnect"
	_ "github.com/cleat-team/cleat/plugins/kvstore"
	_ "github.com/cleat-team/cleat/plugins/llm"
	_ "github.com/cleat-team/cleat/plugins/notifications"
	_ "github.com/cleat-team/cleat/plugins/oauthprovider"
	_ "github.com/cleat-team/cleat/plugins/pagerdutyalert"
	_ "github.com/cleat-team/cleat/plugins/ratelimiter"
	_ "github.com/cleat-team/cleat/plugins/scheduledbackup"
	_ "github.com/cleat-team/cleat/plugins/scheduler"
	_ "github.com/cleat-team/cleat/plugins/slacknotify"
	// WS-1's addition, per WORKSTREAM.md: leaving this unwired is a plugin
	// that exists but never runs, worse than the cross-stream edit.
	// cleat#2534.
	_ "github.com/cleat-team/cleat/plugins/tenantlifecycle"
	_ "github.com/cleat-team/cleat/plugins/tenantquota"
	_ "github.com/cleat-team/cleat/plugins/webhookingest"
	// pgvector was left out of this block until cleat#3890, because its
	// migration created `embedding vector(1536)` and plugin.RunMigrations is
	// FATAL at boot, so linking it would have stopped cleat-worker starting on
	// any PostgreSQL without the vector extension. The migrations are
	// extension-free now (the column is REAL[]), Init never fails for want of the
	// extension, and every call refuses readably instead, so linking it costs a
	// worker nothing it did not have.
	//
	// On MySQL and SQL Server it is linked too and does nothing: Init issues no
	// statement and every call refuses, the proof
	// TestEveryLinkedPluginSupportsEveryDialectTheWorkerRunsOn demands of a
	// plugin with no dialect arm. TestThePluginCatalogueListsExactlyTheLinkedPlugins
	// keeps plugins/index.yaml and this block in agreement.
	_ "github.com/cleat-team/cleat/plugins/pgvector"
)

// migrationsOverrideFS returns the embedded migration tree, unless
// --migrations-dir names a disk directory to read from instead -- in which
// case it returns nil, and Runner.WithFS(nil) is a no-op, leaving the
// NewRunner-supplied disk directory in effect.
//
// A PLAIN VALUE, NOT A RUNNER-BUILDING HELPER: an earlier version of this
// returned a *migration.Runner directly, which moved the .WithSchema(...)
// call at each call site below into a separate function -- and
// TestEveryMigrationRunnerGetsTheConfiguredSchema (cleat#1287) requires
// .WithSchema to be chained onto the SAME migration.NewRunner(...)
// expression, not merely reachable from it. Keeping NewRunner...WithSchema
// as one unbroken chain at each site, with only the FS choice factored out,
// keeps that guard meaningful instead of poking a hole in it.
func migrationsOverrideFS() fs.FS {
	if *migrationsDir != "" {
		return nil
	}
	return migrations.FS
}

// startPluginWorkflow implements plugin.Environment.StartWorkflow for the
// worker's own store. Extracted out of the pluginEnv literal in main() so it
// is unit-testable against a mock engine.WorkflowStore without a live
// server -- the closure it replaced had no test coverage at all.
//
// REJECTED, NOT DEFAULTED. Both req.IdempotencyKey and req.TenantID used to
// be hardcoded at this seam -- the key as `""` and the tenant as
// engine.DefaultTenantUUID -- which is why no plugin start was retry-safe
// (cleat#1555) or correctly attributed (cleat#1580). Substituting a default
// for a missing value would put both failures back, silently, which is the
// whole reason the fields are required.
//
// req.EntryPoint is flat-merged into req.Input via plugin.MergeEntryPoint --
// the same helper handleStartWorkflow (server.go) uses for the public start
// API's entry_point field (cleat#2108) -- so this is the one place that
// shape is implemented, not a second copy. cleat#2114: before this, the
// event-triggers plugin read a subscription's entry_point back out of
// event_subscriptions and never used it, so every event-triggered start
// resolved its entry point implicitly no matter what the subscription
// named. req.EntryPoint == "" is a no-op, so a caller that never sets it
// keeps today's implicit resolution.
func startPluginWorkflow(ctx context.Context, store engine.WorkflowStore, req plugin.StartRequest) (string, error) {
	if req.IdempotencyKey == "" {
		return "", fmt.Errorf("start workflow %s: idempotency key is required; "+
			"derive one from the durable row being acted on", req.DefName)
	}
	if req.TenantID == "" {
		return "", fmt.Errorf("start workflow %s: tenant id is required", req.DefName)
	}

	// store IS THE PROCESS-WIDE STORE -- opened once, for the default
	// tenant, for the worker's whole lifetime (see main()). req.TenantID can
	// legitimately name any tenant: every non-test caller derives it from a
	// durable row it already owns (a schedule, an event subscription, a job
	// queue entry), each stamped with its owning tenant under correctly
	// scoped RLS when that row was created, so req.TenantID itself is
	// trustworthy. The store is not scoped to it, though, and on Postgres
	// and SQL Server tenant scoping is a property of the SESSION, not a
	// query parameter: ListVersions and StartNewRun both decide what they
	// can see and write from the store's own configured tenant. Without
	// re-scoping, ListVersions silently answers about the DEFAULT tenant's
	// deployed versions rather than req.TenantID's, and StartNewRun either
	// gets rejected outright (Postgres: cleat#2187) or succeeds scoped to
	// the wrong session (SQL Server: cleat#2204, cleat#2205 will make that a
	// rejection too, so this must not rely on it staying permissive).
	scoped := scopeToTenant(store, req.TenantID)

	// A suspended tenant starts nothing, from a plugin as from the API.
	// handleStart (server.go) refuses it with a 403; this path used to have no
	// such check, so a suspended tenant's schedules, event subscriptions and
	// job queue kept creating runs. They sat `ready` and unclaimed, because
	// the rotating claim takes its tenants from ListTenantIDs, which omits a
	// suspended one -- unstartable and uncancellable, and enough to make
	// "suspended with no unsettled runs" unsatisfiable (cleat#3594).
	//
	// Asked of the SCOPED store, as handleStart asks its tenant-scoped one. A
	// store that declares engine.NoTenantSuspensionMarker (MySQL, which is
	// single-tenant) is not refused, which is also what handleStart does; a
	// sharded store answers by asking every shard (cleat#3596); a store that
	// answers with an ERROR is refused, because an unreadable flag is not a clear
	// one -- and so is a store that neither answers nor declares the marker,
	// which this path used to skip without a word.
	suspended, err := engine.TenantSuspended(ctx, scoped, req.TenantID)
	if err != nil {
		return "", fmt.Errorf("start workflow %s: %w", req.DefName, err)
	}
	if suspended {
		return "", fmt.Errorf("start workflow %s: tenant %s is suspended or has been dropped; no new workflows may be started "+
			"until an operator resumes it", req.DefName, req.TenantID)
	}

	versions, err := scoped.ListVersions(ctx, req.DefName)
	if err != nil {
		return "", fmt.Errorf("start workflow %s: %w", req.DefName, err)
	}
	if len(versions) == 0 {
		return "", fmt.Errorf("start workflow %s: no versions deployed", req.DefName)
	}
	in, err := plugin.MergeEntryPoint(req.Input, req.EntryPoint)
	if err != nil {
		return "", fmt.Errorf("start workflow %s: %w", req.DefName, err)
	}
	runID, _, err := scoped.StartNewRun(ctx, "", req.DefName, versions[0], in,
		req.IdempotencyKey, req.TenantID, 0)
	return runID, err
}

// pluginInitSeverity is how main()'s per-plugin Init loop should react to an
// error Init returned.
type pluginInitSeverity int

const (
	// pluginInitDisabledQuiet is plugin.ErrNotConfigured: the plugin is
	// disabled, and it is unremarkable enough to log at INFO.
	pluginInitDisabledQuiet pluginInitSeverity = iota
	// pluginInitFatal is plugin.ErrFatalMisconfiguration: the whole worker
	// refuses to start, not just this one plugin.
	pluginInitFatal
	// pluginInitDisabledLoud is anything else: the plugin is disabled, and
	// it is unexpected enough to log at ERROR.
	pluginInitDisabledLoud
)

// classifyPluginInitError decides pluginInitSeverity for an error a plugin's
// Init returned. Extracted out of the switch in main()'s Init loop -- rather
// than left inline -- so the FATAL case has a call site a test can exercise
// directly, without going through Init and without actually calling os.Exit.
//
// Untested until cleat-review's #2202 re-check: mutating the inline switch's
// `case errors.Is(err, plugin.ErrFatalMisconfiguration):` to `case false:`
// left every test green, because nothing called the switch with a fatal
// error and asserted on the OUTCOME -- the mutated build still ran, and the
// email test at the time only asserted `errors.Is(err,
// plugin.ErrFatalMisconfiguration)` on Init's return value, never on what
// main() does with it. Under that mutation the fatal case falls to the
// default arm: the plugin merely disables (ERROR log, no os.Exit), so a
// worker with a leftover sendgrid_api_key and no email_enabled BOOTS with
// email off -- exactly the silent regression this whole GAP2 mechanism
// exists to prevent, and exactly what the CHANGELOG's upgrade note says
// cannot happen. TestClassifyPluginInitError's fatal case is what catches
// it: it calls this function directly with an error wrapping
// plugin.ErrFatalMisconfiguration and asserts pluginInitFatal, which the
// mutation turns into pluginInitDisabledLoud.
func classifyPluginInitError(err error) pluginInitSeverity {
	switch {
	case errors.Is(err, plugin.ErrNotConfigured):
		return pluginInitDisabledQuiet
	case errors.Is(err, plugin.ErrFatalMisconfiguration):
		return pluginInitFatal
	default:
		return pluginInitDisabledLoud
	}
}

// deploymentSecretsForPlugin returns the plugin.DeploymentSecrets value a
// plugin's Environment should carry: a scoped adapter refusing any name
// outside its own declared prefix if it implements
// plugin.HasDeploymentSecretPrefix, else nil.
//
// Default-deny, not the unscoped adapter every plugin used to share
// regardless of whether it read deployment secrets at all -- cleat-review's
// #2202 re-check GAP 2, found after the first version of
// plugin.HasDeploymentSecretPrefix left every non-declaring plugin (all but
// email and llm) able to read email's and llm's secrets through the one
// adapter they all still received.
//
// Extracted to its own function -- rather than left inline in main()'s
// per-plugin Init loop -- so it has a call site a test can exercise directly
// against the REAL registered plugins (plugin.Discover()), per GAP 3: the
// wiring itself was untested, and deleting this decision (or either
// email's/llm's DeploymentSecretPrefix method) left every test green.
// TestDeploymentSecretsForPluginIsScopedByDeclaredPrefix and
// TestDeploymentSecretsForPluginDefaultsToNilForAPluginThatDeclaresNoPrefix
// (a_deployment_secrets_wiring_test.go) exercise this function; a third test
// there, TestMainWiresDeploymentSecretsForPlugin, asserts main() still calls
// it -- extracting the DECISION into a function a test can call does not by
// itself prove anything calls that function.
func deploymentSecretsForPlugin(p plugin.Plugin, unscoped plugin.DeploymentSecrets) plugin.DeploymentSecrets {
	if dsp, ok := p.(plugin.HasDeploymentSecretPrefix); ok {
		return engine.NewScopedPluginDeploymentSecrets(unscoped, dsp.DeploymentSecretPrefix())
	}
	return nil
}

// scopeToTenant returns a copy of store re-scoped to tenantID, for the
// dialects that support cheap, no-I/O per-call re-scoping (Postgres, SQL
// Server, and a sharded Postgres store, via each store's own WithTenant).
// WithTenant is deliberately not part of the engine.WorkflowStore interface
// -- see PostgresStore.StartNewRunWithConcurrencyKey's doc comment for why:
// it would touch every implementation and every test double for a
// capability not all of them have.
//
// MySQL has no equivalent, and this is not an oversight: tenant isolation
// there is which PHYSICAL DATABASE a connection targets, fixed when that
// pool was opened, not a session-level value a later call can change --
// and per tiers.yaml's D1 decision, MySQL is single-tenant only. A store's
// own tenant is returned unchanged, and startPluginWorkflow above is
// expected to fail for any req.TenantID other than the store's own on this
// dialect; that is what TestStartPluginWorkflow_MySQLIsSingleTenantOnly
// pins, not a gap this function is supposed to close.
func scopeToTenant(store engine.WorkflowStore, tenantID string) engine.WorkflowStore {
	switch s := store.(type) {
	case *engine.PostgresStore:
		return s.WithTenant(tenantID)
	case *engine.MSSQLStore:
		return s.WithTenant(tenantID)
	case *engine.ShardedStore:
		return s.WithTenant(tenantID)
	case *engine.MySQLStore:
		// No per-call scoping exists or is needed -- see the doc comment above.
		return s
	default:
		// A store type this function does not recognize. Returning it
		// unscoped without saying so would repeat cleat#2187/#2204 for
		// whatever dialect or wrapper this is the first time anyone adds
		// one -- log it so the gap is visible before an incident finds it.
		slog.Default().Warn("scopeToTenant: unrecognized store type, returning it unscoped",
			"type", fmt.Sprintf("%T", store), "tenant_id", tenantID)
		return store
	}
}

// signalPluginWorkflow delivers a signal from a plugin to a specific
// workflow run, scoped to the tenant workflowID's own run belongs to.
//
// store is the same process-wide, default-tenant store startPluginWorkflow
// above re-scopes per call -- see its doc comment for why that matters on
// Postgres and SQL Server. The tenant comes from ctx rather than a request
// field: every real caller already carries one there. webhookingest's HTTP
// handler and retry loop, and eventtriggers' publish path, each wrap ctx
// with plugin.ForTenant before calling env.SignalWorkflow. Without this,
// DeliverSignal ran on the default tenant's session regardless of which
// tenant's workflow was named -- on Postgres and SQL Server that wrote the
// signal row under the default tenant and updated zero rows of the actual
// target, silently, so webhookingest and eventtriggers both marked the
// triggering event completed with the signal never delivered (cleat#2209).
//
// No tenant in ctx is left unscoped rather than treated as an error -- the
// same pass-through convention tenantctx.From's other callers in this
// package use (see dbServiceCaller.resolveSecrets,
// hostPluginRegistryAdapter.withSecrets): a caller with no tenant to give
// has no wrong tenant to guard against either, and DeliverSignal now fails
// loudly on its own if the workflow it names cannot be found under
// whatever session it ran under.
func signalPluginWorkflow(ctx context.Context, store engine.WorkflowStore, workflowID, signalName, payload string) error {
	scoped := store
	if tid, ok := tenantctx.From(ctx); ok {
		scoped = scopeToTenant(store, tid.String())
	}
	if err := scoped.DeliverSignal(ctx, workflowID, signalName, payload); err != nil {
		return translateSignalDeliveryError(err)
	}
	return nil
}

// translateSignalDeliveryError maps a store's refusal to the plugin vocabulary. A run that is no longer open (cleat#4340) is TERMINAL for a plugin exactly as a missing one is: nothing will ever
// read a signal sent to it, so a retry cannot succeed and an awaiter registered for it must be dropped (plugins/eventtriggers unregisters on plugin.ErrWorkflowNotFound and retries anything
// else). It therefore wraps plugin.ErrWorkflowNotFound, and keeps the store's own error in the chain so the message still says which state refused.
func translateSignalDeliveryError(err error) error {
	switch {
	case errors.Is(err, engine.ErrWorkflowNotFound):
		return plugin.ErrWorkflowNotFound
	case errors.Is(err, engine.ErrWorkflowNotOpen):
		return fmt.Errorf("%w: %w", plugin.ErrWorkflowNotFound, err)
	}
	return err
}

// signalPluginWorkflowWithAuth is signalPluginWorkflow plus the
// --require-signal-auth check: pluginName must appear (or "*" must appear)
// in the target workflow's own allowed_signals. Scoped once, so the
// authorization check and the delivery it gates read the SAME tenant's row
// -- checking one tenant's allowed_signals and then delivering under
// another's would make the check meaningless, not merely wrong (cleat#2209:
// GetAllowedSignalCallers ran unscoped here exactly like DeliverSignal did).
//
// GetAllowedSignalCallers's own ErrWorkflowNotFound is translated the same
// way DeliverSignal's is, below. Before this fix, a missing workflow read
// back as an empty caller list -- GetAllowedSignalCallers returned (nil,
// nil) for it -- so this function reported the ordinary "signal auth
// denied" for a target that did not exist, while signalPluginWorkflow (auth
// off) reported not-found for the identical id. The two functions
// disagreeing was itself a leak: the shape of the error told a caller
// whether --require-signal-auth was on. And unlike DeliverSignal's own
// not-found case, cleat#2218 never touched this one -- it only reached
// deliverSignalTx, not GetAllowedSignalCallers -- so cleat#2213's awaiter
// leak was live here, continuously, the whole time: signalAwaiters
// unregisters on ErrWorkflowNotFound but not on an ordinary error, and this
// path returned an ordinary "signal auth denied" for a target that was
// never there to be denied.
func signalPluginWorkflowWithAuth(ctx context.Context, store engine.WorkflowStore, workflowID, signalName, payload, pluginName string) error {
	scoped := store
	if tid, ok := tenantctx.From(ctx); ok {
		scoped = scopeToTenant(store, tid.String())
	}
	callers, err := scoped.GetAllowedSignalCallers(ctx, workflowID)
	if err != nil {
		if errors.Is(err, engine.ErrWorkflowNotFound) {
			return plugin.ErrWorkflowNotFound
		}
		return err
	}
	if !signalCallerAllowed(callers, pluginName) {
		return fmt.Errorf("signal auth denied: %s not in allowed_signals of %s: %w", pluginName, workflowID, plugin.ErrSignalNotAllowed)
	}
	if err := scoped.DeliverSignal(ctx, workflowID, signalName, payload); err != nil {
		return translateSignalDeliveryError(err)
	}
	return nil
}

// payloadKeyVersionsFromFlags reads cleat#3203's four --encryption-key-
// file-version flags once into a payloadKeyVersions, so every
// loadPayloadEncryption/loadPayloadKeyRing call site below builds the same
// bundle from the same flags rather than repeating four field names at
// each one -- a mismatch between two call sites here is exactly the
// current/previous mix-up payloadKeyVersions' own doc comment exists to
// rule out.
func payloadKeyVersionsFromFlags() payloadKeyVersions {
	return payloadKeyVersions{
		current:      *encryptionKeyFileVersion,
		currentFile:  *encryptionKeyFileVersionFile,
		previous:     *encryptionKeyFilePreviousVersion,
		previousFile: *encryptionKeyFilePreviousVersionFile,
		retiredFile:  *encryptionKeyFileRetired,
	}
}

// startupFetchDial is set only by the chaos test executable before main.
var startupFetchDial fetchDialFunc

func main() {
	// The precompile child. Matched on os.Args[1] BEFORE flag parsing and before anything else main does, so no flag, workflow, HTTP route or environment reaches it: only an exec of this binary with
	// exactly this first argument does, and the parent that does it is a worker with --component-precompile (see engine.ComponentPrecompile), for a component or, with --kind=core, a core module.
	if len(os.Args) > 1 && os.Args[1] == engine.SerializeComponentArg {
		os.Exit(engine.RunSerializeComponentChild(os.Args[2:], os.Stdout, os.Stderr))
	}

	flag.Parse()

	// The residency policy, validated where an operator reads it. On by default (--resident-max-runs is 8; 0 turns it off), and a nonsense policy is refused either way.
	residencyCfg, residencyErr := residencyConfigFromFlags()
	if residencyErr != nil {
		fmt.Fprintln(os.Stderr, residencyErr)
		os.Exit(1)
	}

	if err := validateHeldReclaimAfter(*heldReclaimAfter, *heartbeatInterval); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateReclaimTimeout(*reclaimTimeout, *heartbeatInterval); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateHeartbeat(*heartbeatInterval); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateHeartbeatMaxConnections(*heartbeatMaxConnections); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateQueryStateSearchWindow(*queryStateSearchWindow); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateWasmInstanceTimeout(*wasmInstanceTimeout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateIdlePassPeriod(*idlePassPeriod); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateIdlePassChunkGap(*idlePassChunkGap, *idlePassPeriod); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := validateIdlePassPeriodPerTenant(*idlePassPeriodPerTenant, *idlePassPeriod); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// Before anything else, and before any database is needed: --verify-backend
	// answers "does this binary have the wasmtime backend?" and exits.
	if *verifyBackend {
		os.Exit(runVerifyBackend(os.Stdout))
	}

	// Likewise --list-plugins: a plugin is registered by an init() in a linked
	// package, so this answers "what does this binary actually have" without a
	// database, a config file, or reading the source. See IMPROVEMENT-PLAN 3.315.
	if *listPlugins {
		os.Exit(runListPlugins(os.Stdout))
	}

	// --api-key-file is validated here, after the two modes that answer without a
	// database or configuration and before anything that opens one. Refusing
	// before the logger and before any database work is what makes "refused at
	// startup" true: the create arm registers a live key before it writes the
	// file, so a bookkeeping error found later would mint an unreachable key on
	// every boot.
	//
	// An existing file is checked whenever the flag names it, because the
	// operator asked for it to be used -- including without --api-addr. The
	// directory checks belong to the create arm, which needs a worker serving an
	// authenticated API (see the flag's own comment), so they are gated on the
	// same condition.
	var apiKeyFromFile string
	if *apiKeyFile != "" {
		k, err := readAPIKeyFile(*apiKeyFile)
		switch {
		case err == nil:
			apiKeyFromFile = k
		case errors.Is(err, fs.ErrNotExist):
			// A dangling symlink stats as absent but cannot be created through:
			// O_CREATE|O_EXCL fails EEXIST on the link, so without this clause
			// every boot registers a key, fails to write, and asks for a restart
			// that fails the same way. Name the link, once.
			if li, lerr := os.Lstat(*apiKeyFile); lerr == nil {
				fmt.Fprintf(os.Stderr, "refusing to start: --api-key-file %q is a symbolic link that does not resolve to a file (mode %s); remove it or point it at the key\n", *apiKeyFile, li.Mode())
				os.Exit(1)
			}
			if *apiAddr != "" && *requireAuth {
				dir := filepath.Dir(*apiKeyFile)
				di, derr := os.Stat(dir)
				switch {
				case derr != nil:
					fmt.Fprintf(os.Stderr, "refusing to start: --api-key-file %q: cannot use its directory %q: %v\n", *apiKeyFile, dir, derr)
					os.Exit(1)
				case !di.IsDir():
					fmt.Fprintf(os.Stderr, "refusing to start: --api-key-file %q: %q is not a directory\n", *apiKeyFile, dir)
					os.Exit(1)
				}
				// A directory the worker cannot write is the same hazard as a
				// missing one: the create arm registers the key first, so EACCES
				// at write time leaves a live key whose value is recorded nowhere,
				// once per boot. Probe it now, with stdlib only, and refuse.
				probe, perr := os.CreateTemp(dir, ".cleat-api-key-probe-*")
				if perr != nil {
					fmt.Fprintf(os.Stderr, "refusing to start: --api-key-file %q: cannot create a file in its directory %q: %v\n", *apiKeyFile, dir, perr)
					os.Exit(1)
				}
				probeName := probe.Name()
				probe.Close()
				os.Remove(probeName)
			}
		default:
			fmt.Fprintf(os.Stderr, "refusing to start: %v\n", err)
			os.Exit(1)
		}
	}

	// Every mode below -- including --migrate-only and --generate-api-key,
	// which need no backend of their own -- belongs to a worker that is about to
	// be used to run workflows, and a binary with no wasmtime backend cannot. It
	// used to find that out much later (the backend is constructed after the
	// migration and the key mint), so the quick-start got three steps in before
	// it failed. Refuse now, with what to do about it. cleat#3787.
	if refuseWithoutWasmtimeBackend(os.Stderr) {
		os.Exit(1)
	}

	// Apply CLEAT_CHILD_BINDING_OVERRIDE env var as fallback when the flag is not set.
	applyChildBindingOverrideEnv()

	// Fall back to CLEAT_DATABASE_URL env var if --db is empty.
	resolveDBURL()
	resolveCoverageControllerURL()

	// Set WASM output buffer size before any Runtime is created.
	applyEngineGlobalsFromFlags()
	if *wasmMaxResponseBytes < 1 || *wasmMaxResponseBytes > 1<<24-1 {
		// A result word carries the response length in 24 bits (packDurableCallResult), so a larger value would wrap and report a short response.
		log.Fatalf("--wasm-max-response-bytes must be between 1 and %d, got %d", 1<<24-1, *wasmMaxResponseBytes)
	}
	engine.MaxHostCallResponseBytes = uint32(*wasmMaxResponseBytes)

	workerID := generateWorkerID()

	var level slog.Level
	switch *logLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	logger.InfoContext(context.Background(), "starting worker", "worker_id", workerID, "concurrency", *concurrency)

	// The block that creates a key lives inside `if *apiAddr != ""` and
	// `if *requireAuth`, so this flag does nothing without both. Say so once,
	// where an operator will see it. The file's shape is still checked above,
	// unconditionally: that half is a refusal, not a behaviour of the API.
	if *apiKeyFile != "" && (*apiAddr == "" || !*requireAuth) {
		logger.WarnContext(context.Background(),
			"--api-key-file has no effect without an authenticated API: the worker only creates or uses the key file under --api-addr and --require-auth (the file's shape is still checked at startup)",
			"worker_id", workerID, "path", *apiKeyFile, "api_addr", *apiAddr, "require_auth", *requireAuth)
	}

	if *disableChecksumVerification {
		logger.InfoContext(context.Background(), "checksum verification disabled", "worker_id", workerID)
	} else {
		logger.InfoContext(context.Background(), "checksum verification enabled", "worker_id", workerID)
	}

	// TENANT ISOLATION IS RESOLVED FIRST, BEFORE ANY ONE-SHOT MODE. cleat#1307.
	//
	// The repo owner's decision was refuse-to-boot, and "boot" includes the
	// administrative modes below. --create-tenant PROVISIONS the tenant's login
	// role when role isolation is configured, so it needs the derivation key --
	// and a --create-tenant that silently created a tenant with no role, under
	// a configuration asking for per-tenant credentials, would leave a tenant
	// that no worker in that deployment can serve: TenantPools.For refuses
	// rather than falling back to the owner pool.
	//
	// Before any connection is opened, so a bad configuration costs nothing.
	tenantMode, tenantSecret, tiErr := resolveTenantIsolation(
		*tenantIsolation, *tenantRoleSecretFile, *driver)
	if tiErr != nil {
		// Surfaced as-is: resolveTenantIsolation's errors name the flag, the
		// value and what to do, and this layer cannot improve on that.
		logger.ErrorContext(context.Background(), "tenant isolation configuration refused",
			"worker_id", workerID, "error", tiErr)
		os.Exit(1)
	}

	if err := validateTenantRoleProvisionConfig(*tenantRoleProvisionDBFile, tenantMode, *apiAddr != "" && *enableAdminAPI); err != nil {
		logger.ErrorContext(context.Background(), "tenant role provisioning configuration refused", "error", err)
		os.Exit(1)
	}

	if err := validatePluginDatabase(*driver, *shardsFile, *pluginDBURL, *pluginMigrateDBURL, *schemaName,
		*maxPluginConnections, *uninstallPlugin != ""); err != nil {
		logger.ErrorContext(context.Background(), "plugin database configuration refused", "worker_id", workerID, "error", err)
		os.Exit(1)
	}
	coverageToken := os.Getenv(coverageEnrollmentTokenEnv)
	coverageAdmissionToken := os.Getenv(coverageAdmissionTokenEnv)
	// A --migrate-only job exits before the gate and never enrolls, so a deploy job that
	// carries the controller's environment is not refused for a registry-aware
	// configuration it will not use.
	if !*migrateOnly {
		if err := validateCoverageConfig(*driver, *shardsFile, *pluginDBURL, *coverageControllerURL, coverageToken, coverageAdmissionToken,
			*coverageEngineAlias, *coveragePluginAlias, *coverageEnrollTimeout); err != nil {
			logger.ErrorContext(context.Background(), "schedule coverage configuration refused", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
	}
	configuredPluginDSN := pluginDatabaseDSN(*pluginDBURL, *schemaName)
	// pluginMigrateDB is the --plugin-migrate-db pool (cleat#4879 S3), opened in
	// the plugin database block; nil when the flag is empty or --plugin-db is unset.
	var pluginMigrateDB *sql.DB
	// checkedMigrateDB is the --migrate-db pool when --plugin-db is set, opened
	// and confirmed to name the engine database before its first use.
	var checkedMigrateDB *sql.DB
	// engineFlag names the engine database in every probe's message.
	engineFlag := "--db"
	if *shardsFile != "" {
		engineFlag = "the admin shard of --shards-file"
	}

	// Handle --uninstall-plugin (standalone mode: reverse migrations and exit).
	//
	// cleat#1290. Migration.Down is populated by 18 plugins across 29 sites and
	// was read by nothing; this is its caller. Placed before --create-tenant
	// only because both are one-shot modes and this one is the most
	// destructive, so a reader scanning for "what can this binary do besides
	// run" meets it first.
	//
	// cleat-worker rather than `cleat plugin uninstall` because this is the
	// only binary that links the plugin registry -- plugin.Discover() returns
	// nothing in the others -- and a plugin's Down SQL lives in its compiled
	// Go, not in the database.
	if *uninstallPlugin != "" {
		dbURL := *dbURL
		if dbURL == "" {
			dbURL = os.Getenv("CLEAT_DATABASE_URL")
		}
		if dbURL == "" {
			logger.ErrorContext(context.Background(), "--db or CLEAT_DATABASE_URL required for --uninstall-plugin", "worker_id", workerID)
			os.Exit(1)
		}
		udb, err := sql.Open(sqlDriverName(*driver), dsnWithSchema(dbURL, *schemaName, *driver))
		if err != nil {
			logger.ErrorContext(context.Background(), "failed to connect to database", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		defer udb.Close()

		all, dErr := plugin.Discover()
		if dErr != nil {
			logger.ErrorContext(context.Background(), "failed to discover plugins", "worker_id", workerID, "error", dErr)
			os.Exit(1)
		}
		var target *plugin.LoadedPlugin
		names := make([]string, 0, len(all))
		for _, lp := range all {
			names = append(names, lp.Plugin.Info().Name)
			if lp.Plugin.Info().Name == *uninstallPlugin {
				target = lp
			}
		}
		if target == nil {
			// The available set is printed because a typo is the likeliest
			// reason to land here, and "not found" alone does not help.
			logger.ErrorContext(context.Background(), "no such plugin", "worker_id", workerID,
				"requested", *uninstallPlugin, "available", strings.Join(names, ", "))
			os.Exit(1)
		}

		// cleat#2306. Measured 2026-09-25: 7 of 18 plugins' uninstall broken on
		// MySQL, 17 of 18 on SQL Server, and a failed reversal is not a no-op --
		// it can leave the schema in neither shape, and on SQL Server that has
		// already left a database PERMANENTLY unmigratable (notifications:
		// "Cannot find the object webhook_delivery (4902)"). Refuse before the
		// dry-run report too: a dry run that reads clean says nothing about
		// whether the real Down SQL does, and printing it first would read as
		// reassurance this plugin has not earned on this dialect.
		if proven := plugin.UninstallProvenOnDialect(*uninstallPlugin, plugin.Dialect(*driver)); !proven {
			verified := plugin.ProvenPluginNamesForDialect(plugin.Dialect(*driver))
			verifiedDesc := "none yet"
			if len(verified) > 0 {
				verifiedDesc = strings.Join(verified, ", ")
			}
			logger.ErrorContext(context.Background(), "uninstall not verified on this dialect", "worker_id", workerID,
				"plugin", *uninstallPlugin, "dialect", *driver, "verified_on_this_dialect", verified)
			fmt.Fprintf(os.Stderr, "\nuninstall is supported on PostgreSQL; on %s it's verified only for: %s\n\n"+
				"%q has no end-to-end test proving its Down chain reverses cleanly on %s (cleat#2306), "+
				"and a broken reversal here is not a no-op -- it can leave the schema in neither shape, "+
				"and on SQL Server that has already left a database permanently unmigratable. Nothing "+
				"has been changed. Add a test in the shape of "+
				"plugins/scheduledbackup/a_v4_down_keeps_uninstall_working_test.go "+
				"(TestUninstallSchedulerBackupOnEveryDialect) and list the plugin in "+
				"plugin.provenPluginDialects to lift this refusal.\n\n",
				*driver, verifiedDesc, *uninstallPlugin, *driver)
			os.Exit(1)
		}

		if *uninstallDryRun {
			// Reports the DECISION without executing, which is the whole point:
			// RunDownMigrations refuses before touching anything, so a dry run
			// that reaches the same refusal tells an operator the real answer.
			fmt.Printf("\n=== DRY RUN: %s ===\n", *uninstallPlugin)
			for _, m := range target.Plugin.(plugin.HasMigrations).Migrations() {
				state := "no Down declared"
				if strings.TrimSpace(m.Down) != "" {
					state = "reversible"
				}
				fmt.Printf("  v%-4d %s\n", m.Version, state)
			}
			fmt.Printf("\nNothing was changed. Re-run without --uninstall-dry-run to reverse.\n\n")
			os.Exit(0)
		}

		res, uErr := plugin.RunDownMigrations(context.Background(), udb,
			plugin.Dialect(*driver), target, all)
		if uErr != nil {
			// Surfaced as-is. RunDownMigrations' errors name which version or
			// which colliding plugin stopped it, and say that nothing changed;
			// this layer cannot improve on that.
			logger.ErrorContext(context.Background(), "uninstall refused", "worker_id", workerID,
				"plugin", *uninstallPlugin, "error", uErr)
			os.Exit(1)
		}
		fmt.Printf("\n=== UNINSTALLED %s ===\n", *uninstallPlugin)
		fmt.Printf("Versions reversed (newest first): %v\n", res.Reversed)
		if len(res.TenantScopedTables) > 0 {
			fmt.Printf("Tables those migrations declared: %s\n", strings.Join(res.TenantScopedTables, ", "))
		}
		fmt.Printf("\n")
		os.Exit(0)
	}

	// Handle --create-org (standalone mode: create an org and exit).
	//
	// Placed before --create-tenant for the same reason that flag is placed
	// before --generate-api-key: admin.tenants.org_id REFERENCES
	// admin.orgs(org_id) and is NOT NULL, so a tenant cannot be created before
	// its org exists. cleat#1898.
	if *createOrgNamed != "" {
		dbURL := *dbURL
		if dbURL == "" {
			dbURL = os.Getenv("CLEAT_DATABASE_URL")
		}
		if dbURL == "" {
			logger.ErrorContext(context.Background(), "--db or CLEAT_DATABASE_URL required for --create-org", "worker_id", workerID)
			os.Exit(1)
		}
		gdb, err := sql.Open(sqlDriverName(*driver), dbURL)
		if err != nil {
			logger.ErrorContext(context.Background(), "failed to connect to database — check the --db flag or CLEAT_DATABASE_URL environment variable", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		defer gdb.Close()
		store, tsErr := auth.NewTenantStoreForDialect(gdb, *driver)
		if tsErr != nil {
			logger.ErrorContext(context.Background(), "cannot create an org", "worker_id", workerID, "error", tsErr)
			os.Exit(1)
		}
		// auth.CreateOrg refuses MySQL for the same reason CreateTenant does
		// (single-tenant by decision) -- surfaced as-is, naming the dialect.
		oid, cErr := store.CreateOrg(context.Background(), *createOrgNamed)
		if cErr != nil {
			logger.ErrorContext(context.Background(), "failed to create org", "worker_id", workerID, "name", *createOrgNamed, "error", cErr)
			os.Exit(1)
		}
		fmt.Printf("\n")
		fmt.Printf("=== CLEAT ORG ===\n")
		fmt.Printf("Org ID: %s\n", oid)
		fmt.Printf("Name:   %s\n", *createOrgNamed)
		fmt.Printf("\n")
		fmt.Printf("Create a tenant under it with:\n")
		fmt.Printf("  cleat-worker --create-tenant <name> --org %s --db \"$DSN\"\n", oid)
		fmt.Printf("\n")
		os.Exit(0)
	}

	// Handle --create-tenant (standalone mode: create a tenant and exit).
	//
	// Placed before --generate-api-key because that is the order they are used
	// in: a key cannot be minted for a tenant that does not exist --
	// admin.tenant_api_keys.tenant_id REFERENCES admin.tenants(tenant_id) -- and
	// before this flag there was no command that created one. See cleat#1114.
	if *createTenantNamed != "" {
		// cleat#1898: admin.tenants.org_id is NOT NULL and immutable once set.
		// No implicit default -- the operator names the org, the same way
		// they already name the tenant. A missing --org is refused here,
		// before any connection is opened, rather than left to surface as a
		// database NOT NULL violation that names a column instead of a flag.
		if *tenantOrgID == "" {
			logger.ErrorContext(context.Background(), "--org is required with --create-tenant", "worker_id", workerID,
				"hint", "create one first with --create-org <name>")
			os.Exit(1)
		}
		orgUUID, uErr := uuid.Parse(*tenantOrgID)
		if uErr != nil {
			logger.ErrorContext(context.Background(), "--org is not a valid UUID", "worker_id", workerID, "org", *tenantOrgID, "error", uErr)
			os.Exit(1)
		}
		dbURL := *dbURL
		if dbURL == "" {
			dbURL = os.Getenv("CLEAT_DATABASE_URL")
		}
		if dbURL == "" {
			logger.ErrorContext(context.Background(), "--db or CLEAT_DATABASE_URL required for --create-tenant", "worker_id", workerID)
			os.Exit(1)
		}
		gdb, err := sql.Open(sqlDriverName(*driver), dbURL)
		if err != nil {
			logger.ErrorContext(context.Background(), "failed to connect to database — check the --db flag or CLEAT_DATABASE_URL environment variable", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		defer gdb.Close()
		store, tsErr := auth.NewTenantStoreForDialect(gdb, *driver)
		if tsErr != nil {
			logger.ErrorContext(context.Background(), "cannot create a tenant", "worker_id", workerID, "error", tsErr)
			os.Exit(1)
		}
		display := *createTenantDisplayName
		if display == "" {
			display = *createTenantNamed
		}
		// cleat#3772, D82 is NOT enforced here, and an earlier draft did. This is an administrative command,
		// and its documented use is an owner or superuser DSN: `--create-org` prints exactly that hint, the
		// tenant-sandbox and B2B scenarios provision this way, and role provisioning below needs it. A
		// refusal here broke all three in CI. The rule is enforced where a connection SERVES -- the worker's
		// startup, and POST /api/admin/tenants on a running worker -- so a second tenant created from here
		// is still refused the moment the same DSN is used to serve.
		// auth.CreateTenant refuses MySQL, which is single-tenant by decision,
		// rather than emitting SQL that cannot succeed. Surfaced as-is: the message names the dialect,
		// which is more useful than anything this layer could add.
		tid, cErr := store.CreateTenant(context.Background(), *createTenantNamed, display, orgUUID)
		if cErr != nil {
			logger.ErrorContext(context.Background(), "failed to create tenant", "worker_id", workerID, "name", *createTenantNamed, "error", cErr)
			os.Exit(1)
		}
		if *driver == "postgres" {
			if warning, wErr := tenantCreatedWarning(context.Background(), gdb); wErr != nil {
				logger.WarnContext(context.Background(), "could not check whether this connection bypasses row-level security after creating the tenant", "worker_id", workerID, "error", wErr)
			} else if warning != "" {
				logger.WarnContext(context.Background(), warning, "worker_id", workerID)
			}
		}
		// PROVISION THE ROLE, when role isolation is configured. cleat#1307.
		//
		// admin.create_tenant_role creates the tenant's PostgreSQL login role,
		// its tenant_<uuid> schema, and the cleat.tenant_id role default that
		// makes the connection self-identifying. Nothing called it: it was
		// reachable only from 002_defaults.sql's backfill, which runs at
		// migration time and cannot know a tenant created afterwards.
		//
		// HERE rather than inside auth.CreateTenant, because the password is
		// DERIVED from the worker's key and auth/ has no access to it -- and
		// because admin.tenant_roles.tenant_id REFERENCES admin.tenants, so the
		// role can only be provisioned once the tenant row exists.
		//
		// Only under --tenant-isolation=role. Creating login roles on a
		// deployment that does not use them would leave credentials nobody
		// asked for.
		if tenantMode == isolationRole {
			password, pErr := plugin.TenantRolePassword(tenantSecret, tid.String())
			if pErr != nil {
				logger.ErrorContext(context.Background(), "failed to derive the tenant role password",
					"worker_id", workerID, "tenant_id", tid, "error", pErr)
				os.Exit(1)
			}
			var roleName sql.NullString
			if rErr := gdb.QueryRowContext(context.Background(),
				`SELECT admin.create_tenant_role($1::uuid, $2)`, tid, password).Scan(&roleName); rErr != nil {
				logger.ErrorContext(context.Background(), "failed to provision the tenant role",
					"worker_id", workerID, "tenant_id", tid, "error", rErr)
				os.Exit(1)
			}
			if !roleName.Valid {
				// create_tenant_role RAISEs a warning and returns NULL when the
				// connection cannot CREATE ROLE. Fatal here rather than a
				// warning: the operator asked for role isolation, and a tenant
				// without a role cannot be served under it -- TenantPools.For
				// refuses rather than falling back to the owner pool.
				logger.ErrorContext(context.Background(),
					"tenant role was not created: this connection cannot CREATE ROLE",
					"worker_id", workerID, "tenant_id", tid,
					"hint", "--tenant-isolation=role needs a superuser or CREATEROLE connection")
				os.Exit(1)
			}
			logger.InfoContext(context.Background(), "provisioned tenant role",
				"worker_id", workerID, "tenant_id", tid, "role", roleName.String)
		}

		fmt.Printf("\n")
		fmt.Printf("=== CLEAT TENANT ===\n")
		fmt.Printf("Tenant ID: %s\n", tid)
		fmt.Printf("Name:      %s\n", *createTenantNamed)
		fmt.Printf("\n")
		fmt.Printf("Mint a key for it with:\n")
		fmt.Printf("  cleat-worker --generate-api-key %s --db \"$DSN\"\n", tid)
		fmt.Printf("\n")
		os.Exit(0)
	}

	// Handle --generate-api-key (standalone mode: generate key and exit).
	if *generateAPIKeyFor != "" {
		tenantID, err := uuid.Parse(*generateAPIKeyFor)
		if err != nil {
			logger.ErrorContext(context.Background(), "invalid tenant UUID for --generate-api-key", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		dbURL := *dbURL
		if dbURL == "" {
			dbURL = os.Getenv("CLEAT_DATABASE_URL")
		}
		if dbURL == "" {
			logger.ErrorContext(context.Background(), "--db or CLEAT_DATABASE_URL required for --generate-api-key", "worker_id", workerID)
			os.Exit(1)
		}
		gdb, err := sql.Open(sqlDriverName(*driver), dbURL)
		if err != nil {
			logger.ErrorContext(context.Background(), "failed to connect to database — check the --db flag or CLEAT_DATABASE_URL environment variable", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		defer gdb.Close()
		store, tsErr := auth.NewTenantStoreForDialect(gdb, *driver)
		if tsErr != nil {
			logger.ErrorContext(context.Background(), "cannot create an API key", "worker_id", workerID, "error", tsErr)
			os.Exit(1)
		}
		key := auth.GenerateAPIKey()
		if err := store.CreateAPIKey(context.Background(), tenantID, "generated by --generate-api-key", key); err != nil {
			logger.ErrorContext(context.Background(), "failed to create API key", "worker_id", workerID, "driver", *driver, "tenant_id", tenantID, "error", err)
			os.Exit(1)
		}
		fmt.Printf("\n")
		fmt.Printf("=== CLEAT API KEY ===\n")
		fmt.Printf("Key:       %s\n", key)
		fmt.Printf("Tenant ID: %s\n", tenantID)
		fmt.Printf("\n")
		fmt.Printf("Store this key securely. It will NOT be shown again.\n")
		fmt.Printf("Use it in the Authorization header: Authorization: Bearer %s\n", key)
		fmt.Printf("\n")
		os.Exit(0)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// hardStopCtx is cancelled at grace expiry (cleat#2287), before cancel(),
	// to abort in-flight durable calls and suspend their runs so another worker
	// reclaims them without overlap. It outlives the call-abort long enough for
	// the suspend to be written back, but fires before ctx so the heartbeat and
	// flusher are still alive while that write happens.
	hardStopCtx, hardStopCancel := context.WithCancel(context.Background())
	defer hardStopCancel()

	shutdownTelemetry := setupTelemetry(ctx, *otelEndpoint, *otelDisabled, workerID)
	defer shutdownTelemetry()

	// Create OTel metrics instance.
	var metricsInstance *prometheus.Metrics
	{
		m, mErr := prometheus.New(prometheus.Config{
			WorkerID: workerID,
		})
		if mErr != nil {
			logger.ErrorContext(context.Background(), "failed to create metrics", "worker_id", workerID, "error", mErr)
			os.Exit(1)
		}
		metricsInstance = m
		// Every worker, residency on or off: these four families exist from the first scrape, at 0, rather than after the first event (cleat#4664).
		metricsInstance.StartReplayAndCompactionCountersAtZero(context.Background())
	}
	defer metricsInstance.Shutdown(context.Background())

	taskQueues := strings.Split(*taskQueuesStr, ",")

	// Plugin state (populated in both sharded and non-sharded paths).
	var (
		pluginRegistry       = engine.NewPluginRegistry()
		pluginStreamRegistry = engine.NewPluginStreamRegistry()
		// The live tail for GET /api/workflows/{id}/stream. Built here rather
		// than inside the API server because the engines this worker executes
		// runs on are what publish to it. cleat#1572.
		streamHub         = engine.NewStreamHub(*maxStreamReadersFlag)
		plugList          []*plugin.LoadedPlugin
		plugHandler       http.Handler
		plugMux           *http.ServeMux
		bgWg              sync.WaitGroup
		bgPlugins         []plugin.HasBackground
		finalizeObservers []plugin.HasFinalizeObserver
		ratelim           *ipRateLimiter
		tenantLim         *keyedRateLimiter
	)

	defaultTenantID := "00000000-0000-0000-0000-000000000000"

	var store engine.WorkflowStore
	var db *sql.DB
	var pluginDB *sql.DB
	var heartbeatCloser io.Closer
	var heartbeatStore engine.WorkflowStore
	var tenantPools *plugin.TenantPools
	// shardPoolCount is captured here rather than read from shardDBs, which is
	// scoped to the sharded branch below. The connection census (cleat#1486)
	// needs it after that scope has closed, and a census that silently omits
	// the shard pools would understate a sharded worker by 15 per shard.
	shardPoolCount := 0

	var factory engine.StoreFactory
	// shardMigrationTargets is every shard's database, in shards-file order, captured
	// where the sharded branch opens them because shardDBs is scoped to that branch and
	// the migration step below is not. Empty for an unsharded worker. cleat#3718.
	var shardMigrationTargets []shardMigrationTarget
	var payloadEncryption *engine.PayloadEncryption
	// payloadRing is the SAME *engine.ReloadableKeyRing payloadEncryption is
	// built around, in whichever of the three branches below actually runs
	// (cleat#2298, PR 2). Kept as its own variable, rather than reached
	// through payloadEncryption, because the SIGHUP handler (main.go, later
	// in this function) needs to call Reload on it directly even when
	// --encryption-key-file is unset and payloadEncryption is nil -- a
	// worker that boots with no payload key configured must still be able
	// to pick one up on reload without a restart.
	var payloadRing *engine.ReloadableKeyRing
	if *shardsFile != "" {
		configs, err := loadShardConfigs(*shardsFile)
		if err != nil {
			logger.ErrorContext(context.Background(), "failed to load shards config — check that the file exists and contains valid JSON", "worker_id", workerID, "file", *shardsFile, "error", err)
			os.Exit(1)
		}
		// Apply --schema flag to shards without an explicit schema.
		for i := range configs {
			if configs[i].Schema == "" {
				configs[i].Schema = *schemaName
			}
		}

		// Load encryption key if configured (sharded path). payloadEncryption
		// here is the OUTER variable declared above -- cleat#2305 found that
		// this block used to shadow it with its own `var payloadEncryption
		// *engine.PayloadEncryption`, so the sharded path's assignment below
		// never reached the shared registry/flusher/plugin.Payloads wiring
		// further down, which all read the outer one. Fixed by removing the
		// shadow, not by adding a second variable to thread through.
		if *encryptSensitivePayloads {
			if *encryptionKeyFile == "" {
				logger.ErrorContext(context.Background(), "--encrypt-sensitive-payloads requires --encryption-key-file", "worker_id", workerID)
				os.Exit(1)
			}
		}
		// loadPayloadEncryption is called unconditionally rather than only
		// when --encryption-key-file is set: it already refuses
		// --encryption-key-file-previous with no --encryption-key-file, and
		// gating the call on *encryptionKeyFile != "" meant that refusal
		// never fired -- the previous-only flag was silently ignored
		// (cleat-review, #2308).
		pe, pring, perr := loadPayloadEncryption(*encryptionKeyFile, *encryptionKeyFilePrevious, payloadKeyVersionsFromFlags())
		if perr != nil {
			logger.ErrorContext(context.Background(), "failed to load encryption key", "worker_id", workerID, "error", perr)
			os.Exit(1)
		}
		payloadEncryption = pe
		payloadRing = pring
		logPayloadEncryption(logger, workerID, payloadEncryption != nil, *encryptSensitivePayloads, *encryptionKeyFilePrevious != "")
		// Build stores, DB connections, and closers for each shard.
		stores := make([]engine.WorkflowStore, len(configs))
		closers := make([]func() error, len(configs))
		shardDBs := make([]*sql.DB, len(configs))
		shardPoolCount = len(configs)
		shardFactories := make([]engine.StoreFactory, 0, len(configs))
		// cleat#2195: one reserved heartbeat pool PER SHARD, built through
		// that shard's own PostgresStoreFactory exactly as #2192's non-sharded
		// arms build theirs -- see the construction loop below and the
		// ShardedStore wrap-up after it.
		var heartbeatStores []engine.WorkflowStore
		var heartbeatClosers []func() error
		if *heartbeatMaxConnections > 0 {
			heartbeatStores = make([]engine.WorkflowStore, len(configs))
			heartbeatClosers = make([]func() error, len(configs))
		}
		for i, cfg := range configs {
			dsn := cfg.ConnStr
			if cfg.Schema != "" && cfg.Schema != "public" && !strings.Contains(dsn, "search_path=") {
				sep := "?"
				if strings.Contains(dsn, "?") {
					sep = "&"
				}
				dsn = dsn + sep + "search_path=" + cfg.Schema
			}
			sdb, err := sql.Open("postgres", dsn)
			if err != nil {
				logger.ErrorContext(context.Background(), "shard open failed", "worker_id", workerID, "shard", cfg.Name, "error", err)
				os.Exit(1)
			}
			if err := sdb.PingContext(ctx); err != nil {
				sdb.Close()
				logger.ErrorContext(ctx, "shard ping failed", "worker_id", workerID, "shard", cfg.Name, "error", err)
				os.Exit(1)
			}
			sdb.SetMaxOpenConns(15)
			sdb.SetMaxIdleConns(5)
			sdb.SetConnMaxLifetime(5 * time.Minute)

			shardDBs[i] = sdb
			shardMigrationTargets = append(shardMigrationTargets, shardMigrationTarget{name: cfg.Name, db: sdb, schema: cfg.Schema})
			f := engine.NewPostgresStoreFactory(sdb, cfg.Schema)
			// WithDSN is required by OpenIsolatedStore below (cleat#2195): it
			// opens its own pool on this DSN rather than reusing sdb, and
			// refuses without one rather than silently falling back to the
			// shared execution pool, which would defeat the whole point of a
			// reserved heartbeat pool. dsn, not cfg.ConnStr: it already has
			// the schema's search_path appended above, matching what sdb
			// itself connects with.
			f.WithDSN(dsn)
			f.WithLogger(logger)
			if payloadEncryption != nil {
				f.WithEncryption(payloadEncryption, *encryptSensitivePayloads)
			}
			shardFactories = append(shardFactories, f)
			s, closer, err := f.OpenStore(ctx, defaultTenantID, taskQueues...)
			if err != nil {
				sdb.Close()
				logger.ErrorContext(context.Background(), "shard open store failed", "worker_id", workerID, "shard", cfg.Name, "error", err)
				os.Exit(1)
			}
			stores[i] = s
			closers[i] = closer.Close

			// Reserved heartbeat pool for THIS shard, same reasoning #2192 gives
			// for the non-sharded arms: built through f (this shard's own
			// factory), so it gets the same database, schema and connector
			// settings as this shard's execution store -- never a bare
			// sql.Open, which is exactly what sent #2192's first MySQL version
			// at the wrong database.
			if *heartbeatMaxConnections > 0 {
				hs, hcloser, err := f.OpenIsolatedStore(ctx, defaultTenantID, *heartbeatMaxConnections, taskQueues...)
				if err != nil {
					sdb.Close()
					logger.ErrorContext(context.Background(), "shard heartbeat pool open failed", "worker_id", workerID, "shard", cfg.Name, "error", err)
					os.Exit(1)
				}
				heartbeatStores[i] = hs
				heartbeatClosers[i] = hcloser.Close
			}
		}

		shardedStore, err := engine.NewShardedStore(configs, stores, closers)
		if err != nil {
			logger.ErrorContext(context.Background(), "failed to create sharded store", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		store = shardedStore

		// Wrapped in a SECOND ShardedStore built from the SAME configs, in the
		// SAME order, as the execution one above. getShard's routing
		// (engine/sharded_store.go) is a pure function of the workflow ID and
		// len(shards) -- same configs, same order, same shard count means
		// identical routing, so a heartbeat for a workflow on shard N lands on
		// shard N's own reserved pool rather than some other shard's.
		if *heartbeatMaxConnections > 0 {
			heartbeatShardedStore, err := engine.NewShardedStore(configs, heartbeatStores, heartbeatClosers)
			if err != nil {
				logger.ErrorContext(context.Background(), "failed to create sharded heartbeat store", "worker_id", workerID, "error", err)
				os.Exit(1)
			}
			heartbeatStore = heartbeatShardedStore
			defer heartbeatShardedStore.Close()
			logger.InfoContext(context.Background(), "sharded heartbeat DB pools configured", "worker_id", workerID, "shards", len(configs), "max_connections_per_shard", *heartbeatMaxConnections)
		}

		// Span every shard, not just the first. This used to be `factory = f`
		// under `if i == 0`, which was harmless while the factory was only used
		// for background work but would have narrowed every tenant-scoped HTTP
		// request to shard 0 once handlers started opening stores from it.
		factory = &shardedStoreFactory{configs: configs, factories: shardFactories}
		defer shardedStore.Close()

		// Use the first shard's database for plugin migrations and
		// administration. Plugin tables (event_subscriptions,
		// webhook_sources, etc.) live on this shard.
		if len(shardDBs) > 0 {
			db = shardDBs[0]
		}
		// Default the plugin pool to the first shard.
		if *maxPluginConnections > 0 && len(configs) > 0 {
			pdb, pErr := sql.Open("postgres", cmp.Or(configuredPluginDSN, configs[0].ConnStr))
			if pErr != nil {
				if configuredPluginDSN != "" {
					logger.ErrorContext(ctx, "--plugin-db: could not open the configured database pool", "worker_id", workerID)
					os.Exit(1)
				}
				logger.WarnContext(context.Background(), "failed to open plugin connection pool", "worker_id", workerID, "error", pErr)
			} else {
				pluginDB = pdb
				pluginDB.SetMaxOpenConns(*maxPluginConnections)
				pluginDB.SetMaxIdleConns(max(1, *maxPluginConnections/2))
				pluginDB.SetConnMaxLifetime(5 * time.Minute)
				metricsInstance.SetPluginConnectionsMax(context.Background(), int64(*maxPluginConnections))
				defer pluginDB.Close()
				logger.InfoContext(context.Background(), "plugin DB pool created", "worker_id", workerID, "max_connections", *maxPluginConnections)
			}
		}
		// heartbeatStore (above, inside the per-shard loop) is now wired for
		// the sharded path too -- cleat#2195, closing the scope limit #2009's
		// comment used to record here. With --heartbeat-max-connections=0 it
		// stays nil and every shard falls back to heartbeating through its own
		// execution store, same as before.
		// Start idempotency key cleanup on each shard. Sharding is a
		// PostgreSQL configuration -- shardDBs come from the postgres
		// connection strings above -- so the driver is named explicitly rather
		// than inherited from *driver, which this branch does not consult.
		for _, sdb := range shardDBs {
			go idempotencyCleanupLoop(ctx, sdb, "postgres", 1*time.Hour)
		}
	} else {
		// Resolve DB connection string via the configured credential provider.
		credProvider, credErr := engine.NewDBCredentialProvider(*dbCredentialProvider, *dbURL, *dbCredentialPath)
		if credErr != nil {
			logger.ErrorContext(context.Background(), "credential provider error — check that the provider is configured correctly", "worker_id", workerID, "provider", *dbCredentialProvider, "error", credErr)
			os.Exit(1)
		}
		resolvedURL, credErr := credProvider.GetConnectionString(ctx)
		if credErr != nil {
			logger.ErrorContext(context.Background(), "failed to resolve database credentials — check the credential path or provider configuration", "worker_id", workerID, "provider", *dbCredentialProvider, "path", *dbCredentialPath, "error", credErr)
			os.Exit(1)
		}
		*dbURL = resolvedURL
		if *dbURL == "" {
			*dbURL = os.Getenv("CLEAT_DATABASE_URL")
		}
		if *dbURL == "" {
			fmt.Fprintln(os.Stderr, "error: the --db flag or CLEAT_DATABASE_URL environment variable must be set to a database connection string")
			os.Exit(1)
		}

		sqlDriver := sqlDriverName(*driver)
		dbDSN := dsnWithSchema(*dbURL, *schemaName, *driver)

		// FOREIGN MIGRATION CHAIN, first pass (cleat#3405). Checked before the
		// per-driver setup below, because on MySQL that setup opens the default
		// tenant's database -- the heartbeat pool (OpenIsolatedStore) and
		// OpenStore both run CREATE DATABASE IF NOT EXISTS -- which on a server
		// with no such database creates one, so a refusal that came after it
		// would not leave the server as it found it. On a pool of its own,
		// opened on the DSN the migration uses, so a split --migrate-db
		// deployment reads schema_migrations with the role that owns it. The
		// full check, which also covers the MySQL tenant database and the
		// sharded path, runs again where the migrator is built below.
		{
			chainDSN := dbDSN
			if *migrateDBURL != "" {
				chainDSN = dsnWithSchema(*migrateDBURL, *schemaName, *driver)
			}
			var chainDB *sql.DB
			if configuredPluginDSN != "" && *migrateDBURL != "" {
				// cleat#4879 S3: with a separate plugin database, --migrate-db
				// must name the engine database, and that is confirmed BEFORE its
				// first use -- this foreign-chain read is that first use, and it
				// prints its error verbatim. The checked pool is the only
				// --migrate-db pool the boot uses (migrateDB below).
				ep, epErr := sql.Open(sqlDriver, dbDSN)
				if epErr != nil {
					logger.ErrorContext(context.Background(), "refusing to start (plugin database)", "worker_id", workerID, "error", "--db: could not open the database pool")
					os.Exit(1)
				}
				ep.SetMaxOpenConns(1)
				cdb, cErr := openCheckedEngineMigrateDB(ctx, sqlDriver, chainDSN, ep, engineFlag)
				ep.Close()
				if cErr != nil {
					logger.ErrorContext(ctx, "refusing to start (plugin database)", "worker_id", workerID, "error", cErr)
					os.Exit(1)
				}
				checkedMigrateDB = cdb
				defer checkedMigrateDB.Close()
				chainDB = cdb
			} else {
				var cErr error
				chainDB, cErr = sql.Open(sqlDriver, chainDSN)
				if cErr != nil {
					logger.ErrorContext(context.Background(), "failed to connect to database", "worker_id", workerID, "error", cErr)
					os.Exit(1)
				}
			}
			err := migration.NewRunner(chainDB, migration.Dialect(*driver), *migrationsDir).
				WithFS(migrationsOverrideFS()).
				WithLockTimeout(*migrationLockTimeout).
				WithSchema(*schemaName).
				CheckChain(ctx)
			if checkedMigrateDB == nil {
				chainDB.Close()
			}
			if err != nil {
				logger.ErrorContext(context.Background(), "refusing to start (database): "+err.Error(), "worker_id", workerID)
				os.Exit(1)
			}
		}

		var err error
		switch *driver {
		case "postgres":
			db, err = sql.Open(sqlDriver, dbDSN)
			if err != nil {
				logger.ErrorContext(context.Background(), "failed to connect to database", "worker_id", workerID, "error", err)
				os.Exit(1)
			}
			defer db.Close()
			db.SetMaxOpenConns(*concurrency + 5)
			db.SetMaxIdleConns(max(10, *concurrency/2))
			db.SetConnMaxLifetime(5 * time.Minute)
			pgFactory := engine.NewPostgresStoreFactory(db, *schemaName).WithNotifyChannel(*notifyChannel).WithLogger(logger).WithDSN(dbDSN)
			factory = pgFactory

			// PER-TENANT POOLS, WHEN --tenant-isolation=role. cleat#1307.
			//
			// This is the decided answer to the question the previous version of
			// this comment left open. What plugin.TenantPools provides is
			// defence in depth: a pool per tenant authenticating AS that
			// tenant's PostgreSQL login role, with cleat.tenant_id set as a
			// ROLE DEFAULT, so the RLS variable arrives with the credential and
			// isolation does not depend on the application remembering to
			// assert who it is. Its own comment: "the connection IS the tenant".
			//
			// POSTGRES ONLY, AND ONLY IN THIS ARM. TenantPools is
			// PostgreSQL-only in its implementation -- plugin/tenant_db.go
			// opens sql.Open("postgres", ...) against a libpq keyword DSN --
			// and resolveTenantIsolation refuses --tenant-isolation=role on any
			// other driver before we get here. Building it inside this arm
			// rather than after the switch is what makes that structural rather
			// than a matter of remembering.
			//
			// WHAT USED TO BE HERE, because the obvious repair was the
			// dangerous one and the next reader will think of it. The block read
			//
			//	if *driver != "postgres" && *requireAuth { tenantPools = ... }
			//
			// inside this `case "postgres":` arm -- so reaching it required
			// *driver == "postgres" while it tested the opposite. Unreachable,
			// and tenantPools was nil on every dialect. Moving it out of the
			// switch, which is what the old comment invited, would have handed a
			// MySQL worker a postgres connection builder.
			//
			// Gated on its own flag rather than on *requireAuth, which is what
			// the dead branch used: --require-auth defaults TRUE, so reusing it
			// would switch a new isolation mechanism on for every existing
			// deployment at upgrade.
			if tenantMode == isolationRole {
				baseDSN := baseDSNFromURL(*dbURL)
				if baseDSN == "" {
					// Refused, not skipped. A nil tenantPools here would fall
					// back to the owner pool for every tenant -- the silent
					// downgrade TenantPools.For was changed to refuse.
					logger.ErrorContext(context.Background(),
						"--tenant-isolation=role could not derive a base DSN from --db",
						"worker_id", workerID)
					os.Exit(1)
				}
				tenantPools = plugin.NewTenantPools(db, baseDSN, *tenantPoolMaxConns, tenantSecret)
				logger.InfoContext(context.Background(),
					"role-per-tenant isolation enabled for plugin host functions",
					"worker_id", workerID, "max_conns_per_tenant", *tenantPoolMaxConns)
			}

			// Create plugin-dedicated connection pool.
			if *maxPluginConnections > 0 {
				pluginDB, err = sql.Open(sqlDriver, cmp.Or(configuredPluginDSN, dbDSN))
				if err != nil {
					if configuredPluginDSN != "" {
						logger.ErrorContext(ctx, "--plugin-db: could not open the configured database pool", "worker_id", workerID)
						os.Exit(1)
					}
					logger.ErrorContext(context.Background(), "failed to open plugin connection pool", "worker_id", workerID, "error", err)
					os.Exit(1)
				}
				pluginDB.SetMaxOpenConns(*maxPluginConnections)
				pluginDB.SetMaxIdleConns(max(1, *maxPluginConnections/2))
				pluginDB.SetConnMaxLifetime(5 * time.Minute)
				metricsInstance.SetPluginConnectionsMax(context.Background(), int64(*maxPluginConnections))
				defer pluginDB.Close()
				logger.InfoContext(context.Background(), "plugin DB pool configured", "worker_id", workerID, "max_connections", *maxPluginConnections)
			}

			// Create a reserved connection pool for heartbeat writes, isolated
			// from the execution pool. cleat#2009: a saturated execution pool
			// (long-held connections claiming/deferring workflows) starves
			// heartbeats on the shared pool, and a missed heartbeat is what
			// triggers reclaim -- so pool exhaustion looks like a dead worker.
			//
			// Built through the factory, not a bare sql.Open: Postgres isolates
			// tenants with RLS set per-transaction rather than baked into the
			// pool, so this arm was already safe with a bare pool -- but MySQL
			// is not (see the mysql arm below), and going through
			// OpenIsolatedStore keeps all three dialects on one reviewed path
			// instead of three hand-rolled ones that can silently diverge.
			if *heartbeatMaxConnections > 0 {
				hs, closer, err := pgFactory.OpenIsolatedStore(context.Background(), defaultTenantID, *heartbeatMaxConnections, taskQueues...)
				if err != nil {
					logger.ErrorContext(context.Background(), "failed to open heartbeat connection pool", "worker_id", workerID, "error", err)
					os.Exit(1)
				}
				heartbeatCloser = closer
				defer heartbeatCloser.Close()
				heartbeatStore = hs
				logger.InfoContext(context.Background(), "heartbeat DB pool configured", "worker_id", workerID, "max_connections", *heartbeatMaxConnections)
			}
		case "mysql":
			db, err = sql.Open(sqlDriver, *dbURL)
			if err != nil {
				logger.ErrorContext(context.Background(), "failed to connect to database", "worker_id", workerID, "error", err)
				os.Exit(1)
			}
			defer db.Close()
			db.SetMaxOpenConns(*concurrency + 5)
			db.SetMaxIdleConns(5)
			db.SetConnMaxLifetime(5 * time.Minute)
			myFactory := engine.NewMySQLStoreFactory(db, mysqlBaseDSN(*dbURL)).WithTenantPoolMaxConns(*tenantPoolMaxConns).WithLogger(logger)
			factory = myFactory

			// Create plugin-dedicated connection pool.
			if *maxPluginConnections > 0 {
				pluginDB, err = sql.Open(sqlDriver, *dbURL)
				if err != nil {
					logger.ErrorContext(context.Background(), "failed to open plugin connection pool", "worker_id", workerID, "error", err)
					os.Exit(1)
				}
				pluginDB.SetMaxOpenConns(*maxPluginConnections)
				pluginDB.SetMaxIdleConns(max(1, *maxPluginConnections/2))
				pluginDB.SetConnMaxLifetime(5 * time.Minute)
				metricsInstance.SetPluginConnectionsMax(context.Background(), int64(*maxPluginConnections))
				defer pluginDB.Close()
				logger.InfoContext(context.Background(), "plugin DB pool configured", "worker_id", workerID, "max_connections", *maxPluginConnections)
			}

			// Reserved heartbeat connection pool. cleat#2009.
			//
			// MUST go through the factory, unlike a bare sql.Open: MySQL has no
			// RLS and isolates tenants by PHYSICAL DATABASE
			// (MySQLTenantDatabaseName), selected by the DATABASE NAME COMPONENT
			// OF THE DSN. A bare sql.Open(sqlDriver, *dbURL) connects to the base
			// database -- same schema, zero rows for any tenant -- so every
			// heartbeat this pool wrote landed somewhere the reaper could never
			// see, and every run got fenced out and cancelled at its first
			// heartbeat. OpenIsolatedStore opens its own pool on the tenant DSN,
			// the same path OpenStore uses.
			if *heartbeatMaxConnections > 0 {
				hs, closer, err := myFactory.OpenIsolatedStore(context.Background(), defaultTenantID, *heartbeatMaxConnections, taskQueues...)
				if err != nil {
					logger.ErrorContext(context.Background(), "failed to open heartbeat connection pool", "worker_id", workerID, "error", err)
					os.Exit(1)
				}
				heartbeatCloser = closer
				defer heartbeatCloser.Close()
				heartbeatStore = hs
				logger.InfoContext(context.Background(), "heartbeat DB pool configured", "worker_id", workerID, "max_connections", *heartbeatMaxConnections)
			}
		case "mssql":
			mssqlFactory := engine.NewMSSQLStoreFactory(*dbURL).WithTenantPoolMaxConns(*tenantPoolMaxConns).WithLogger(logger)
			factory = mssqlFactory
			// Open a connection to verify and for plugin/migration use.
			db, err = sql.Open(sqlDriver, *dbURL)
			if err != nil {
				logger.ErrorContext(context.Background(), "failed to connect to database", "worker_id", workerID, "error", err)
				os.Exit(1)
			}
			defer db.Close()
			db.SetMaxOpenConns(*concurrency + 5)
			db.SetMaxIdleConns(5)
			db.SetConnMaxLifetime(5 * time.Minute)

			// Create plugin-dedicated connection pool.
			if *maxPluginConnections > 0 {
				pluginDB, err = sql.Open(sqlDriver, *dbURL)
				if err != nil {
					logger.ErrorContext(context.Background(), "failed to open plugin connection pool", "worker_id", workerID, "error", err)
					os.Exit(1)
				}
				pluginDB.SetMaxOpenConns(*maxPluginConnections)
				pluginDB.SetMaxIdleConns(max(1, *maxPluginConnections/2))
				pluginDB.SetConnMaxLifetime(5 * time.Minute)
				metricsInstance.SetPluginConnectionsMax(context.Background(), int64(*maxPluginConnections))
				defer pluginDB.Close()
				logger.InfoContext(context.Background(), "plugin DB pool configured", "worker_id", workerID, "max_connections", *maxPluginConnections)
			}

			// Reserved heartbeat connection pool. cleat#2009.
			//
			// Built through the factory rather than a bare sql.Open, for the
			// same reason as the postgres and mysql arms above: one reviewed
			// path for all three dialects rather than three that can silently
			// diverge. MSSQL sets its RLS session context per-transaction
			// (beginTxWithContext), independent of the pool's own connector, so
			// this arm was not exposed to the mysql arm's bug -- but it shares
			// the fix regardless, and gets the tenantID/logger wiring OpenStore
			// already gives every other store.
			if *heartbeatMaxConnections > 0 {
				hs, closer, err := mssqlFactory.OpenIsolatedStore(context.Background(), defaultTenantID, *heartbeatMaxConnections, taskQueues...)
				if err != nil {
					logger.ErrorContext(context.Background(), "failed to open heartbeat connection pool", "worker_id", workerID, "error", err)
					os.Exit(1)
				}
				heartbeatCloser = closer
				defer heartbeatCloser.Close()
				heartbeatStore = hs
				logger.InfoContext(context.Background(), "heartbeat DB pool configured", "worker_id", workerID, "max_connections", *heartbeatMaxConnections)
			}
		default:
			logger.ErrorContext(context.Background(), "invalid driver", "worker_id", workerID, "driver", *driver)
			os.Exit(1)
		}

		// Load encryption key if configured.
		if *encryptSensitivePayloads {
			if *driver != "postgres" {
				logger.ErrorContext(context.Background(), "--encrypt-sensitive-payloads requires --driver=postgres", "worker_id", workerID)
				os.Exit(1)
			}
			if *encryptionKeyFile == "" {
				logger.ErrorContext(context.Background(), "--encrypt-sensitive-payloads requires --encryption-key-file", "worker_id", workerID)
				os.Exit(1)
			}
		}
		// loadPayloadEncryption is called unconditionally: it already refuses
		// --encryption-key-file-previous with no --encryption-key-file, and
		// gating the call on *encryptionKeyFile != "" meant that refusal
		// never fired -- the previous-only flag was silently ignored
		// (cleat-review, #2308).
		{
			// The ring return value is discarded here: this block's result is
			// unconditionally overwritten by the duplicate block below before
			// payloadRing is ever read, same as payloadEncryption would be if
			// its own nil-check below did not read it first. Keeping both
			// assignments made this one ineffectual (ineffassign/SA4006).
			pe, _, perr := loadPayloadEncryption(*encryptionKeyFile, *encryptionKeyFilePrevious, payloadKeyVersionsFromFlags())
			if perr != nil {
				logger.ErrorContext(context.Background(), "failed to load encryption key", "worker_id", workerID, "error", perr)
				os.Exit(1)
			}
			payloadEncryption = pe
			// Not logged here: the duplicate load below logs the state, and logging
			// in both printed the same line twice (cleat#3589).
		}

		// Propagate encryption to the store factory.
		if pgFactory, ok := factory.(*engine.PostgresStoreFactory); ok && payloadEncryption != nil {
			pgFactory.WithEncryption(payloadEncryption, *encryptSensitivePayloads)
		}

		// This second load-and-propagate is a pre-existing duplicate of the
		// block just above (same flags, same result, run unconditionally
		// right after it) -- not introduced or removed here to keep this
		// change to the rotation flag. Cheap and idempotent: loadPayloadEncryption
		// re-reads the same files and builds an equivalent ring.
		if *encryptSensitivePayloads {
			if *driver != "postgres" {
				log.Fatalf("[worker %s] --encrypt-sensitive-payloads requires --driver=postgres (MySQL and MSSQL are not yet supported for encryption at rest)", workerID)
			}
			if *encryptionKeyFile == "" {
				log.Fatalf("[worker %s] --encrypt-sensitive-payloads requires --encryption-key-file", workerID)
			}
		}
		// loadPayloadEncryption is called unconditionally, for the same
		// reason as the block above: gating on *encryptionKeyFile != ""
		// silently ignored a previous-only flag (cleat-review, #2308).
		{
			pe, pring, perr := loadPayloadEncryption(*encryptionKeyFile, *encryptionKeyFilePrevious, payloadKeyVersionsFromFlags())
			if perr != nil {
				log.Fatalf("[worker %s] failed to load encryption key: %v", workerID, perr)
			}
			payloadEncryption = pe
			payloadRing = pring
			logPayloadEncryption(logger, workerID, payloadEncryption != nil, *encryptSensitivePayloads, *encryptionKeyFilePrevious != "")
		}

		// Propagate encryption to the store factory.
		if pgFactory, ok := factory.(*engine.PostgresStoreFactory); ok && payloadEncryption != nil {
			pgFactory.WithEncryption(payloadEncryption, *encryptSensitivePayloads)
		}

		// THE LEASE IS DELIBERATELY NEVER RELEASED. On MySQL and SQL Server
		// this closer is a lease on the default tenant's connection pool (see
		// engine.TenantPoolReaper), and the store it guards is the worker's
		// own: the dispatch, heartbeat, reaper and scheduler loops all write
		// through it for the life of the process, and none of them calls
		// OpenStore, so nothing would ever stamp the pool as used. Releasing
		// here would leave the one pool the worker always needs looking idle,
		// and the reaper would close it out from under every loop at the first
		// quiet quarter of an hour.
		//
		// Held for the process, released when the process ends. Named rather
		// than assigned to _ so that reads as the decision it is.
		s, processStoreLease, err := factory.OpenStore(ctx, defaultTenantID, taskQueues...)
		if err != nil {
			logger.ErrorContext(context.Background(), "failed to open database store — check that the database is accessible and the schema exists", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		_ = processStoreLease
		store = s

		// Start periodic cleanup of expired idempotency keys. Every dialect:
		// the postgres-only guard that used to stand here left MySQL and SQL
		// Server with nothing that ever removed a key (cleat#1256).
		go idempotencyCleanupLoop(ctx, db, *driver, 1*time.Hour)

	}

	if configuredPluginDSN != "" {
		// cleat#4879 S3: every probe reports the flag for the target it connects to.
		if *pluginMigrateDBURL != "" {
			var mErr error
			pluginMigrateDB, mErr = openPluginMigrateDB(*pluginMigrateDBURL, *schemaName)
			if mErr != nil {
				logger.ErrorContext(ctx, "refusing to start (plugin database)", "worker_id", workerID, "error", mErr)
				os.Exit(1)
			}
		}
		refusePluginDatabase := func(err error) {
			logger.ErrorContext(ctx, "refusing to start (plugin database)", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		id, err := checkPluginDatabaseIdentity(ctx, db, pluginDB, pluginMigrateDB, engineFlag)
		if err != nil {
			refusePluginDatabase(err)
		}
		if err := checkPluginDatabaseNotAShard(ctx, id, shardMigrationTargets); err != nil {
			refusePluginDatabase(err)
		}
		if pluginMigrateDB != nil && !*migrateOnly && !*migrateOnStart {
			// A serving boot's last use of the privileged pool was the identity
			// probe; an idle session would sit outside the connection budget.
			pluginMigrateDB.Close()
			pluginMigrateDB = nil
		}
		if *migrateOnly || *migrateOnStart {
			if err := checkPluginRuntimeRole(ctx, pluginDB, *schemaName, productionRuntimeRoles, true); err != nil {
				refusePluginDatabase(err)
			}
		} else if err := checkPluginRuntimeForServing(ctx, pluginDB, *schemaName, productionRuntimeRoles); err != nil {
			// A boot that serves must not trust the history and registry
			// grants: refuse before anything reads them (D9).
			refusePluginDatabase(err)
		}
		logger.InfoContext(ctx, "plugin database configured and identity-verified",
			"worker_id", workerID, "database", id.databaseName, "max_connections", *maxPluginConnections)
		logger.WarnContext(ctx, "plugin migrations and verification target the plugin database; --plugin-db is not releasable yet (cleat#4879): tenant drop and operator tools do not cover it, and some plugins read engine objects through the plugin pool", "worker_id", workerID)
	}

	// ---- Plugin loading (always, regardless of --api-addr) ----
	if *apiAddr != "" {
		plugMux = http.NewServeMux()
	}

	// SECRETS. Built before plugin host functions are registered, because the
	// adapter captures it -- a store created later would be nil in every
	// wrapper and every ${secret:...} reference would silently reach the plugin
	// as literal text.
	//
	// The master key comes from the ENVIRONMENT and not a flag: a flag value is
	// visible in `ps`, in /proc/<pid>/cmdline to any local user, and in
	// whatever records the command line. See engine.MasterKeyFromEnv.
	//
	// A KEY RING, not a single key (cleat#1991): the current key seals every write
	// and an optional previous key only reads, so a rotation can be rolled out
	// without a moment at which existing secrets stop resolving. Versions are
	// integers the operator declares; the current key defaults to 1, which is what
	// every existing row carries, so a deployment that has never rotated changes
	// nothing. See engine.SecretKeyRingFromEnv for the four variables.
	secretRing, mkErr := engine.SecretKeyRingFromEnv(os.Getenv)
	if mkErr != nil {
		logger.ErrorContext(context.Background(), "the secret master key configuration is unusable",
			"worker_id", workerID, "error", mkErr)
		os.Exit(1)
	}
	if secretRing != nil {
		// Versions only; never key material.
		logger.InfoContext(context.Background(), "secret key ring configured",
			"worker_id", workerID, "current_key_version", secretRing.Current().Version,
			"key_versions", secretRing.Versions())
	}
	// secretsRing is SHARED by secretStore and deploymentSecretStore
	// (cleat#2298, PR 2) -- one Reload call on SIGHUP updates both stores at
	// once, with no window in which they disagree about which key is
	// current. Unlike payloadRing above, this is unconditionally non-nil:
	// NewReloadableKeyRing(nil) is a legal "no master key configured" state
	// a reload can still move out of later (an operator setting
	// CLEAT_SECRET_MASTER_KEY_FILE for the first time), which is why this
	// does not mirror payloadEncryption's == nil convention the way
	// payloadRing does -- secretStore and deploymentSecretStore are already
	// never nil themselves (see their own doc comments), only their master
	// key is optional.
	secretsRing := engine.NewReloadableKeyRing(secretRing)
	secretStore := engine.NewSecretStoreWithReloadableRing(db, string(factory.Dialect()), secretsRing)
	// deployment_secrets shares tenant secrets' ring (cleat#1992 part 1) --
	// domain separation is carried by engine.DeploymentSecretStore's own HKDF
	// info string and AAD, not a second master key.
	deploymentSecretStore := engine.NewDeploymentSecretStoreWithReloadableRing(db, string(factory.Dialect()), secretsRing)
	// checkSecretsUsable runs AFTER the migrations below, not here: it reads
	// tenant_secrets, which does not exist until migration 080 has applied, and a
	// check that has to tolerate a missing table is a check that tolerates every
	// other read failure too (cleat#2123).

	var rawPluginConfig []byte
	if *pluginConfigFile != "" {
		data, ferr := os.ReadFile(*pluginConfigFile)
		if ferr != nil {
			logger.ErrorContext(context.Background(), "failed to read plugin config file", "worker_id", workerID, "file", *pluginConfigFile, "error", ferr)
			os.Exit(1)
		}
		data = []byte(os.ExpandEnv(string(data)))
		if json.Valid(data) {
			rawPluginConfig = data
		} else {
			logger.ErrorContext(context.Background(), "plugin config must be valid JSON", "worker_id", workerID, "file", *pluginConfigFile)
			os.Exit(1)
		}
	}

	// cleat#1565: the per-tenant egress allowlist. Built from the worker's own
	// pool, which carries no tenant -- the reads are scoped by an explicit
	// tenant_id predicate, and admin.tenant_egress_allow deliberately has no
	// row-level policy for that reason (see migration 079).
	//
	// Constructed HERE, above the plugin environment, because the plugin
	// transport needs it too (open question 4) and Go wants it declared before
	// use. It was below, next to the Worker literal, when only the service
	// caller consumed it.
	// PARSED AND VALIDATED AT BOOT, not at the call site. A malformed endpoint is
	// a configuration mistake, and the moment to report one is startup -- not
	// the first time a workflow reaches that service, where it arrives as a
	// failed DurableCall inside a retry rather than as a bad flag.
	serviceEndpoints, seErr := parseServiceEndpoints(*serviceEndpointsFlag)
	if seErr != nil {
		logger.Error("--service-endpoints is not usable", "error", seErr)
		os.Exit(1)
	}
	// --services-file is merged HERE, before any caller is built and before
	// --ambiguity-lookup and --idempotency-key-ops are validated, so every one
	// of them resolves against the merged set.
	if *servicesFileFlag != "" {
		fileDecls, err := loadServicesFile(*servicesFileFlag)
		if err != nil {
			logger.Error("--services-file is not usable", "error", err)
			os.Exit(1)
		}
		merged, err := mergeServiceDecls(serviceEndpoints, fileDecls)
		if err != nil {
			logger.Error("--services-file is not usable", "error", err)
			os.Exit(1)
		}
		serviceEndpoints = merged
	}
	// A per-service timeout may not exceed the worker's own call-timeout cap,
	// which is derived from --heartbeat and is the longest a workflow-blocking
	// call may wait. Unconditional and a top-level statement of main, so it runs
	// whether or not the flag is set; the assignment form is what
	// TestMainChecksTheDeclaredTimeoutCap scans for. (The neighbouring
	// TestMainChecksTheServiceFlagsAgainstTheDeclarations scans for
	// validateServiceFlagsAgainstDecls, a different call.)
	svcLimitsErr := validateServiceDeclLimits(serviceEndpoints, durableCallClientTimeout(*heartbeatInterval))
	if svcLimitsErr != nil {
		logger.Error("a declared service exceeds the call-timeout cap", "error", svcLimitsErr)
		os.Exit(1)
	}
	// ALWAYS LOGGED, zero services included: the hash is what two workers
	// compare to prove they carry the same declarations.
	logger.Info("service declarations", "count", len(serviceEndpoints), "services", serviceDeclsSummary(serviceEndpoints), "hash", serviceDeclsHash(serviceEndpoints))

	// cleat#1984. Parsed and validated at boot, same reasoning as
	// --service-endpoints above: a malformed or wired-to-nothing lookup is a
	// configuration mistake, and the moment to report one is startup, not the
	// first ambiguity a crash produces, possibly days later.
	ambiguityLookup, alErr := parseAmbiguityLookup(*ambiguityLookupFlag)
	if alErr != nil {
		logger.Error("--ambiguity-lookup is not usable", "error", alErr)
		os.Exit(1)
	}
	if len(ambiguityLookup) > 0 {
		if err := validateAmbiguityLookupOps(ambiguityLookup, parseWriteAheadIntentOps(writeAheadIntentOps)); err != nil {
			logger.Error("--ambiguity-lookup is not usable", "error", err)
			os.Exit(1)
		}
		keys := make([]string, 0, len(ambiguityLookup))
		for k := range ambiguityLookup {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		logger.Info("ambiguity lookups registered", "operations", strings.Join(keys, ","))
	}

	// cleat#2897, decision (c) on cleat#1984. Same boot-time reasoning as
	// --ambiguity-lookup above, plus a second validation that the two
	// mechanisms were not both configured for one operation (see
	// validateIdempotencyKeyOps's doc comment for why that is refused rather
	// than given a silent precedence).
	idempotencyKeyOps, ikErr := parseIdempotencyKeyOps(*idempotencyKeyOpsFlag)
	if ikErr != nil {
		logger.Error("--idempotency-key-ops is not usable", "error", ikErr)
		os.Exit(1)
	}
	if len(idempotencyKeyOps) > 0 {
		if err := validateIdempotencyKeyOps(idempotencyKeyOps, ambiguityLookup, parseWriteAheadIntentOps(writeAheadIntentOps)); err != nil {
			logger.Error("--idempotency-key-ops is not usable", "error", err)
			os.Exit(1)
		}
		keys := make([]string, 0, len(idempotencyKeyOps))
		for k := range idempotencyKeyOps {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		logger.Info("idempotency-key replay registered", "operations", strings.Join(keys, ","), "retention", idempotencyKeyRetention.String())
	}

	// After --service-endpoints, --services-file, --ambiguity-lookup and
	// --idempotency-key-ops are ALL parsed. Unconditional and a top-level
	// statement of main, so it runs when either flag is unset; the assignment
	// form is what TestMainChecksTheServiceFlagsAgainstTheDeclarations scans for.
	svcFlagErr := validateServiceFlagsAgainstDecls(serviceEndpoints, ambiguityLookup, idempotencyKeyOps)
	if svcFlagErr != nil {
		logger.Error("service flags are not usable", "error", svcFlagErr)
		os.Exit(1)
	}

	egressAllow := &engine.TenantEgressStore{DB: db, Dialect: engine.Dialect(*driver)}

	// cleat#4515 S4: the per-tenant service-grant lookup. Same construction as
	// egressAllow above, and for the same reason: reads are scoped by an
	// explicit tenant_id predicate, and admin.tenant_service_grants deliberately
	// has no row-level policy.
	serviceGrants := &engine.ServiceGrantStore{DB: db, Dialect: engine.Dialect(*driver)}

	// cleat#1565: egress needs BOTH the operator's permission and the
	// requesting tenant's. This is the operator half, and it is one policy for
	// the whole deployment rather than a per-surface flag -- guest fetches,
	// plugin host-function calls and plugin sweeps all answer to it.
	operatorEgress := engine.NewHostAllowlist(splitCommaList(*egressAllowlistFlag)...)

	// cleat#1627: the operator's private-address exceptions for PLUGIN
	// endpoints. Passed only here. The guest fetch path below builds its own
	// guard and does not receive this, which is asserted by
	// TestOnlyThePluginTransportCarriesThePrivateHostExemption.
	pluginPrivateHosts := newPluginPrivateHosts(splitCommaList(*pluginEgressAllowPrivate))
	pluginPrivateHosts.logStartup(slog.Default())

	// Built here, not down at the auth.HostBindingMiddlewareWithMux call site
	// where the only prior consumer lived, because pluginEnv (below) needs it
	// too, and plugin Init -- which reads pluginEnv -- runs long before that
	// call site does. auth.NewTenantStoreForDialect has no failure mode tied
	// to --require-host-match, so building it unconditionally changes which
	// requests are served by nothing. The one difference is timing: a
	// resolver that cannot be built now fails before any plugin initializes,
	// where it used to fail after they all had. Strictly earlier, and the
	// worker exits either way. cleat#2340.
	authResolver, arErr := auth.NewTenantStoreForDialect(db, *driver)
	if arErr != nil {
		logger.ErrorContext(context.Background(), "cannot build the API key resolver, so no request could be authenticated", "worker_id", workerID, "error", arErr)
		os.Exit(1)
	}

	// WS-4's addition to WS-3's file, declared as WORKSTREAM.md asks: leaving
	// this unwired is worse than the cross-stream edit. The credential exists
	// (migrations/{postgres/010,mysql/008,mssql/009}_operator_api_keys.sql, and
	// `cleatctl operator-key create` mints one), so a worker that could not
	// authenticate one would ship a credential nothing accepts.
	//
	// ON `db`, the same connection authResolver was just built on, and for the
	// reason spelled out at the auth.MiddlewareWithMux call site below: operator
	// keys live in the base database the DSN names, and on MySQL a tenant-scoped
	// pool is a different database entirely. Built on `store` -- which is
	// factory.OpenStore(ctx, defaultTenantID, ...) -- every operator key would
	// 401 on MySQL while its row sat in the base database. cleat#866 for the
	// tenant keys, and the same shape here.
	//
	// The dialect is the same *driver value authResolver was handed, so this
	// cannot fail where that did not. It is still checked rather than ignored:
	// `operatorResolver, _ :=` would put a nil resolver on the request path and
	// turn a startup error into a panic on the first operator request, and a
	// future split (a different driver here, say) would be silent.
	operatorResolver, orErr := auth.NewOperatorStoreForDialect(db, *driver)
	if orErr != nil {
		logger.ErrorContext(context.Background(), "cannot build the operator key resolver, so no operator key could be authenticated", "worker_id", workerID, "error", orErr)
		os.Exit(1)
	}

	// Whether a guarded schedule write can take the tenant's admin.tenants row lock in the database it writes to, decided ONCE, by database identity (cleat#3552 S5e). The assignments
	// below take the results as they are: guardedLockVerdicts is what the tests call.
	guardedCoreColocated, guardedPluginColocated := guardedLockVerdicts(ctx, guardedVerdictInputs{
		Sharded: *shardsFile != "", Driver: *driver, Store: store, DB: db, PluginDB: pluginDB, Log: logger,
	})

	pluginEnv := &plugin.Environment{
		HTTPTransport:             pluginEgressTransport(egressAllow, operatorEgress, pluginPrivateHosts),
		DB:                        getPluginDB(db, pluginDB, plugin.Dialect(factory.Dialect())),
		Mux:                       plugMux,
		Config:                    rawPluginConfig,
		Logger:                    slog.Default(),
		HostResolver:              authResolver,
		RequireHostMatch:          *requireHostMatch,
		GuardedWriteLockColocated: guardedPluginColocated,
		// WS-2's addition to WS-3's file, declared as WORKSTREAM.md asks:
		// leaving this unwired is worse than the cross-stream edit, because a
		// nil here is an OAuth login that cannot mint a credential, and the
		// plugin has no other way to reach a key store at all.
		//
		// THE SAME authResolver as HostResolver above, for the reason that
		// comment gives -- it is built early precisely so pluginEnv can carry
		// it. The HOST owns the key format, the hash and the INSERT; the plugin
		// only asks for a key and gets the plaintext back. cleat#2340.
		MintOAuthAPIKey: func(ctx context.Context, req plugin.MintOAuthAPIKeyRequest) (string, error) {
			rawKey := auth.GenerateAPIKey()
			if err := authResolver.CreateOAuthAPIKey(ctx, req.TenantID, req.Description, rawKey, req.ExpiresAt, req.OAuthIdentity); err != nil {
				return "", err
			}
			return rawKey, nil
		},
		// WS-2's second addition to WS-3's file, same declaration and the same
		// reason as the mint above: oauthprovider's background loop cannot
		// reach admin.tenant_api_keys itself, because a plugin's cross-tenant
		// statement runs as cleat_sweep and that role holds no privilege on the
		// table -- measured, see auth.TenantStore.RevokeExpiredOAuthAPIKeys.
		// The host's own connection is where the grant is, so the write goes
		// here.
		//
		// It disables nothing but expired OAuth-minted keys, so the grant it
		// needs is exactly the one the mint above already needs; a deployment
		// where this fails is a deployment where the mint failed first, and
		// loudly.
		RevokeExpiredOAuthAPIKeys: func(ctx context.Context) (int64, error) {
			return authResolver.RevokeExpiredOAuthAPIKeys(ctx)
		},
		// WS-1's addition to WS-3's file, same declaration WORKSTREAM.md asks
		// for and the same reason as the two grants above: plugins/
		// tenantlifecycle's trial-expiry sweep cannot reach admin.tenants
		// itself (a plugin's cross-tenant statement runs as cleat_sweep,
		// which holds no privilege on that table), so the write goes through
		// the host's own connection, the same authResolver already built for
		// HostResolver. cleat#2534.
		SetTenantSuspended: func(ctx context.Context, tenantID uuid.UUID, suspended bool) error {
			return authResolver.SetTenantSuspended(ctx, tenantID, suspended)
		},
		// READ (plugin.Environment, engine/mysql_store.go): the host must open the
		// requested tenant's store; the plugin pool cannot read its policy.
		// UNMEASURED: the cost of opening a store on each cache miss.
		ReadAuditLevels: func(ctx context.Context, tenantID uuid.UUID) (plugin.AuditReadLevels, error) {
			st, lease, err := factory.OpenStore(ctx, tenantID.String())
			if err != nil {
				return plugin.AuditReadLevels{}, err
			}
			defer func() { _ = lease.Close() }()
			return readAuditLevelsFromStore(ctx, st)
		},
		Done:       ctx.Done(),
		Dialect:    plugin.Dialect(factory.Dialect()),
		EventsLost: pluginEventsLostHook(metricsInstance),
		// cleat#3874: the counters a plugin keeps for an operator, labelled by tenant.
		CountOperation: pluginOperationHook(metricsInstance),
		StartWorkflow: func(ctx context.Context, req plugin.StartRequest) (string, error) {
			return startPluginWorkflow(ctx, store, req)
		},

		SignalWorkflow: func(ctx context.Context, workflowID, signalName, payload string) error {
			return signalPluginWorkflow(ctx, store, workflowID, signalName, payload)
		},

		// cleat#1992. Both adapters are safe on a nil target -- secretStore is
		// never nil (see where it is built, above) but has no usable master key
		// when secretRing is nil, and payloadEncryption is a plain nil
		// *engine.PayloadEncryption when --encryption-key-file is not set. It is
		// NOT nil when only the key file is set: the key loads regardless of
		// --encrypt-sensitive-payloads (cleat#2308), so plugins get a working
		// plugin.Payloads from the key file alone while the engine seals nothing
		// (cleat#3589). When it is nil, every method on both returns a clear "not configured" error
		// rather than panicking, which is what lets these be assigned
		// unconditionally instead of behind an if.
		Secrets:                  engine.NewPluginSecrets(secretStore),
		Payloads:                 engine.NewPluginPayloads(payloadEncryption),
		EncryptSensitivePayloads: *encryptSensitivePayloads,
		DeploymentSecrets:        engine.NewPluginDeploymentSecrets(deploymentSecretStore),
	}

	var err error
	plugList, err = plugin.Discover()
	if err != nil {
		logger.ErrorContext(context.Background(), "plugin initialization failed — check that all plugin binaries are present and compatible", "worker_id", workerID, "error", err)
		os.Exit(1)
	}

	// Run core schema migrations before plugin migrations.
	//
	// On a separate connection when --migrate-db is set: --db may be an
	// unprivileged role (cleat_app), which is
	// what makes it subject to row-level security, and such a role cannot
	// run DDL. Falls back to db so an unsplit deployment behaves as before.
	migrateDB := db
	if checkedMigrateDB != nil {
		migrateDB = checkedMigrateDB
	} else if *migrateDBURL != "" {
		var mdb *sql.DB
		var mErr error
		if configuredPluginDSN != "" {
			// The sharded path: confirm --migrate-db names the engine database
			// (the admin shard) before its first use (cleat#4879 S3).
			mdb, mErr = openCheckedEngineMigrateDB(ctx, sqlDriverName(*driver), dsnWithSchema(*migrateDBURL, *schemaName, *driver), db, engineFlag)
			if mErr != nil {
				logger.ErrorContext(ctx, "refusing to start (plugin database)", "worker_id", workerID, "error", mErr)
				os.Exit(1)
			}
		} else {
			mdb, mErr = sql.Open(sqlDriverName(*driver), dsnWithSchema(*migrateDBURL, *schemaName, *driver))
		}
		if mErr != nil {
			logger.ErrorContext(context.Background(), "failed to connect to the migration database (--migrate-db)", "worker_id", workerID, "error", mErr)
			os.Exit(1)
		}
		// Migrations are serialised by an advisory lock and run once at boot;
		// a couple of connections is plenty, and this pool must not compete
		// with the runtime one.
		mdb.SetMaxOpenConns(2)
		defer mdb.Close()
		migrateDB = mdb
	}

	// WithSchema, or every unqualified CREATE in migrations/postgres/ lands in
	// public while the runtime pool -- opened through dsnWithSchema above --
	// looks in --schema. That was cleat#1287: the migration run did not even
	// finish, because nineteen files pinned public and twenty-five did not.
	migrator := migration.NewRunner(migrateDB, migration.Dialect(factory.Dialect()), *migrationsDir).
		WithFS(migrationsOverrideFS()).
		WithLockTimeout(*migrationLockTimeout).
		WithSchema(*schemaName)

	// FOREIGN MIGRATION CHAIN (cleat#3405, owner decision D18). A database built
	// by a different cleat version's migrations is refused here, at
	// --migrate-only and at boot alike, before anything below changes it: before
	// the core runner's own CREATE and ALTER, before plugin migrations, and
	// before the MySQL tenant database is migrated. 0.5.0 does not convert such
	// a database; the message says what to do instead. An unsharded worker has
	// already checked the shared database once, before opening its stores; this pass
	// repeats it for the sharded path and adds the tenant database. Runner.Run
	// and Runner.Verify refuse the same way.
	refuseForeignChain := func(where string, r *migration.Runner) {
		if err := r.CheckChain(ctx); err != nil {
			logger.ErrorContext(context.Background(), "refusing to start ("+where+"): "+err.Error(), "worker_id", workerID)
			os.Exit(1)
		}
	}
	refuseForeignChain("database", migrator)

	// EVERY SHARD (cleat#3718). The runner above is the admin shard's, or --migrate-db's.
	// A sharded worker has one database per shard and used to migrate only that one, so
	// `--migrate-only` exited 0 with the other shards empty. Each of the others gets its
	// own runner on its own connection and its own schema, and its chain is checked here,
	// with the rest, before anything is changed: a refusal on shard 3 must not leave shard
	// 1 migrated. Plugin migrations stay on the admin shard, where the plugin tables live
	// (docs/reference/worker-config.md, --shards-file).
	type shardRunner struct {
		name string
		r    *migration.Runner
	}
	var otherShards []shardRunner
	for i, t := range shardMigrationTargets {
		if i == 0 {
			continue // the admin shard: migrator, above
		}
		r := migration.NewRunner(t.db, migration.Dialect(factory.Dialect()), *migrationsDir).
			WithFS(migrationsOverrideFS()).
			WithLockTimeout(*migrationLockTimeout).
			WithSchema(t.schema)
		refuseForeignChain("shard "+t.name, r)
		otherShards = append(otherShards, shardRunner{name: t.name, r: r})
	}
	if *migrateDBURL != "" && len(otherShards) > 0 && (*migrateOnly || *migrateOnStart) {
		logger.WarnContext(context.Background(), "--migrate-db names the first shard's migration connection only; the other shards are migrated through their own conn_str in the shards file, so that login needs DDL rights too",
			"worker_id", workerID, "other_shards", len(otherShards))
	}

	// For MySQL, the factory creates a per-tenant database that needs its own
	// copy of the schema, migrated or verified exactly as the shared one is.
	// Its chain is checked here too, before the shared database is migrated, so
	// a refusal leaves both as they were. Opened only after the shared check
	// above, because TenantDB issues CREATE DATABASE IF NOT EXISTS: a no-op on
	// an existing install, and a change on one that has no tenant database yet.
	var tenantDB *sql.DB
	var tenantMigrator *migration.Runner
	if *driver == "mysql" {
		if mf, ok := factory.(*engine.MySQLStoreFactory); ok {
			var terr error
			if tenantDB, terr = mf.TenantDB(ctx, defaultTenantID); terr != nil {
				logger.ErrorContext(context.Background(), "failed to get tenant database", "worker_id", workerID, "error", terr)
				os.Exit(1)
			}
			tenantMigrator = migration.NewRunner(tenantDB, migration.Dialect(factory.Dialect()), *migrationsDir).
				WithFS(migrationsOverrideFS()).
				WithLockTimeout(*migrationLockTimeout).
				WithSchema(*schemaName)
			refuseForeignChain("tenant database", tenantMigrator)
		}
	}

	// STOP-FIRST (cleat#3760). `--migrate-only` refuses, before the migrator below
	// changes anything, when a pending migration is marked stop-first and a worker
	// has heartbeated within --live-worker-window. It follows the tenant block, so
	// the MySQL tenant database is one of the databases whose pending set counts:
	// migrator.Run precedes tenantMigrator.Run, so a failure between them leaves
	// the tenant database behind and a retry must still be refused. Only
	// --migrate-only: --migrate-on-start is a single node's own opt-in.
	if *migrateOnly {
		verifiers := []namedVerifier{{name: "", v: migrator}}
		for _, sh := range otherShards {
			verifiers = append(verifiers, namedVerifier{name: "shard " + sh.name, v: sh.r})
		}
		if tenantMigrator != nil {
			verifiers = append(verifiers, namedVerifier{name: "tenant database", v: tenantMigrator})
		}
		if err := stopFirstPreflight(ctx, verifiers,
			&engine.WorkerRegistry{DB: db, Dialect: engine.Dialect(*driver)},
			*liveWorkerWindow, *allowLiveWorkers,
			func(msg string, args ...any) {
				logger.InfoContext(ctx, msg, append([]any{"worker_id", workerID}, args...)...)
			},
			func(msg string, args ...any) {
				logger.WarnContext(ctx, msg, append([]any{"worker_id", workerID}, args...)...)
			}); err != nil {
			logger.ErrorContext(ctx, "refusing to migrate (stop-first): "+err.Error(), "worker_id", workerID)
			os.Exit(1)
		}
	}

	// MIGRATE OR VERIFY (cleat#2117). Migration is a deploy step: `--migrate-only`
	// applies it and exits; a normal start only VERIFIES that the schema is not
	// behind this binary and refuses, with the remediation, if it is. The old
	// migrate-at-every-start is the explicit opt-in `--migrate-on-start`, for a
	// single node with no deploy step.
	migrating := *migrateOnly || *migrateOnStart
	// The plugin half of verification reads the plugin runtime pool when there is
	// a separate plugin database, and the engine migration pool otherwise. pluginDB
	// is non-nil in one-database mode too, so it is chosen explicitly.
	pluginVerifyDB := migrateDB
	var pluginSchemaDB *sql.DB
	if configuredPluginDSN != "" {
		pluginVerifyDB, pluginSchemaDB = pluginDB, pluginDB
	}
	pluginMigrateLabel := "--plugin-db"
	if pluginMigrateDB != nil {
		pluginMigrateLabel = "--plugin-migrate-db"
	}
	if migrating {
		if configuredPluginDSN != "" {
			// PREFLIGHT, before the core migrator changes anything, so a refusal
			// leaves both databases as they were (cleat#4879 S3).
			if err := pluginDatabasePreflight(ctx, logger, workerID, migrateDB, cmp.Or(pluginMigrateDB, pluginDB), pluginMigrateLabel,
				plugList, *schemaName, *migrateOnly, *migrateOnStart, engineFlag); err != nil {
				logger.ErrorContext(ctx, "refusing to start (plugin database)", "worker_id", workerID, "error", err)
				os.Exit(1)
			}
		}
		if err := migrator.Run(ctx); err != nil {
			logger.ErrorContext(context.Background(), "core database migrations failed — check that the database user has CREATE/ALTER privileges (see --migrate-db)", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		if configuredPluginDSN != "" {
			// cleat#4879 S3: plugin migrations target the plugin database, and
			// nothing plugin-related below runs against the engine database.
			if err := plugin.RunMigrations(ctx, cmp.Or(pluginMigrateDB, pluginDB), plugin.DialectPostgres, nil, plugList,
				plugin.WithSchema(*schemaName), plugin.WithPostgresPluginDatabase()); err != nil {
				logger.ErrorContext(context.Background(), "plugin database migrations failed",
					"worker_id", workerID, "error", describePluginMigrationFailure(err, pluginMigrateLabel))
				os.Exit(1)
			}
			if pluginMigrateDB != nil {
				// Its last use; the privileged pool must not outlive the migration.
				pluginMigrateDB.Close()
			}
		} else if err := plugin.RunMigrations(ctx, migrateDB, plugin.Dialect(factory.Dialect()), nil, plugList,
			// WithSchema, or plugin tables land in public while the runtime pool --
			// opened through dsnWithSchema -- looks in --schema, and every plugin's
			// first query fails with "relation ... does not exist". cleat#1287.
			plugin.WithSchema(*schemaName)); err != nil {
			logger.ErrorContext(context.Background(), "plugin database migrations failed — check plugin logs for details", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		for _, sh := range otherShards {
			if err := sh.r.Run(ctx); err != nil {
				logger.ErrorContext(context.Background(), "core database migrations failed on shard "+sh.name+" — the shards before it are migrated and this one and any after it are not; check that its login has CREATE/ALTER privileges", "worker_id", workerID, "shard", sh.name, "error", err)
				os.Exit(1)
			}
			logger.InfoContext(context.Background(), "shard migrated", "worker_id", workerID, "shard", sh.name)
		}
	} else if err := verifySchema(ctx, migrator, pluginVerifyDB, configuredPluginDSN != "", plugin.Dialect(factory.Dialect()), plugList,
		*schemaName, func(msg string, args ...any) {
			logger.WarnContext(context.Background(), msg, append([]any{"worker_id", workerID}, args...)...)
		}); err != nil {
		logger.ErrorContext(context.Background(), "refusing to start: "+err.Error(), "worker_id", workerID)
		os.Exit(1)
	}

	// The MySQL tenant database, migrated or verified exactly as the shared one
	// is. (This block used to sit further down, after the row-level-security
	// check; nothing there depends on it, and --migrate-only has to finish it
	// before it exits.)
	if tenantMigrator != nil {
		var terr error
		if migrating {
			if terr = tenantMigrator.Run(ctx); terr != nil {
				logger.ErrorContext(context.Background(), "tenant core migrations failed", "worker_id", workerID, "error", terr)
				os.Exit(1)
			}
			if terr = plugin.RunMigrations(ctx, tenantDB, plugin.Dialect(factory.Dialect()), nil, plugList,
				plugin.WithSchema(*schemaName)); terr != nil {
				logger.ErrorContext(context.Background(), "tenant plugin migrations failed", "worker_id", workerID, "error", terr)
				os.Exit(1)
			}
		} else if terr = verifySchema(ctx, tenantMigrator, tenantDB, false, plugin.Dialect(factory.Dialect()), plugList,
			*schemaName, func(msg string, args ...any) {
				logger.WarnContext(context.Background(), msg, append([]any{"worker_id", workerID}, args...)...)
			}); terr != nil {
			logger.ErrorContext(context.Background(), "refusing to start (tenant database): "+terr.Error(), "worker_id", workerID)
			os.Exit(1)
		}
	}

	// --migrate-only ends HERE: the schema is current, and nothing below -- the
	// worker registering, the secrets check, serving -- is part of a deploy step.
	// In particular a migrate job has no reason to hold the master key, so it must
	// not reach checkSecretsUsable.
	if *migrateOnly {
		logger.InfoContext(context.Background(), "migrations complete", "worker_id", workerID)
		os.Exit(0)
	}

	// A --migrate-on-start boot serves after its bootstrap and migrations, so it
	// runs the serving check here, exactly once, before anything serves or any
	// plugin Init. It is not in the pre-DDL block above because a migrating boot
	// must be able to reconcile direct grants first. The bootstrap's own
	// in-transaction check does not cover it: with no migrating plugin the
	// bootstrap is skipped entirely.
	if configuredPluginDSN != "" && *migrateOnStart {
		if err := checkPluginRuntimeForServing(ctx, pluginDB, *schemaName, productionRuntimeRoles); err != nil {
			logger.ErrorContext(ctx, "refusing to start (plugin database)", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
	}

	// REGISTRY-AWARE GATE (cleat#5142 D-I task 3, docs/design/schedule-coverage-guard.md).
	// Off unless --coverage-controller-url is set. It sits after every schema and plugin
	// identity check above and BEFORE reportChangeFeedOnShards, worker registration, plugin
	// Init (which starts the scheduler) and every listener below, so a worker that is not
	// admitted has registered nothing and serves nothing. It exits; it never logs and
	// continues.
	var coverageGate *schedulecoverage.Gate
	if *coverageControllerURL != "" {
		in := coverageStartupInput{
			DB: db, Dialect: coverageDialect(*driver, len(shardMigrationTargets) > 0),
			Split: configuredPluginDSN != "", EngineAlias: *coverageEngineAlias, PluginAlias: *coveragePluginAlias,
			EnrollmentID: uuid.NewString(), WorkerID: workerID, Hostname: hostnameOrEmpty(),
			Timeout: *coverageEnrollTimeout,
			Info: func(msg string, args ...any) {
				logger.InfoContext(ctx, msg, append([]any{"worker_id", workerID}, args...)...)
			},
			Warn: func(msg string, args ...any) {
				logger.WarnContext(ctx, msg, append([]any{"worker_id", workerID}, args...)...)
			},
		}
		for i, t := range shardMigrationTargets {
			r := migrator
			if i > 0 {
				r = otherShards[i-1].r
			}
			in.Shards = append(in.Shards, coverageShard{name: t.name, db: t.db, runner: r})
		}
		client, cerr := schedulecoverage.NewClient(*coverageControllerURL, coverageToken)
		if cerr != nil {
			logger.ErrorContext(ctx, "refusing to start (schedule coverage)", "worker_id", workerID, "error", cerr)
			os.Exit(1)
		}
		in.Client = client
		if err := runCoverageStartup(ctx, in); err != nil {
			logger.ErrorContext(ctx, "refusing to start (schedule coverage): "+err.Error(), "worker_id", workerID)
			os.Exit(1)
		}
		// The runtime coverage predicate and admission gate (cleat#5142 D-I task 5). Until S5e-4 (2026-12-28) nothing
		// served covered access through it and its only caller was the boot readout below. Both schedule listings
		// call it now, through scheduleCoverageAcquirer, to decide X-Cleat-Schedules-Guarded; the readout still runs
		// beside startup, bounded, so a slow controller never delays the worker.
		switch {
		case len(in.Shards) > 0 || in.Split:
			coverageGate = schedulecoverage.WithheldGate(coverageTopologyReason)
		case *coverageEngineAlias != "" && coverageAdmissionToken != "":
			g, gerr := newScheduleCoverageGate(*coverageControllerURL, coverageAdmissionToken, *coverageEngineAlias, db, in.Dialect)
			if gerr != nil {
				logger.ErrorContext(ctx, "refusing to start (schedule coverage): "+gerr.Error(), "worker_id", workerID)
				os.Exit(1)
			}
			coverageGate = g
		}
		if coverageGate != nil {
			go func() {
				defer recoverBackgroundGoroutine(logger, workerID, "schedule-coverage-readout")
				logScheduleCoverageEligibility(ctx, coverageGate, in.Info)
			}()
		}
	}

	reportChangeFeedOnShards(ctx, logger, workerID, shardMigrationTargets)
	if len(shardMigrationTargets) > 0 {
		warnSortableStateIsolation(ctx, logger, shardMigrationTargets)
	} else if *driver == "postgres" {
		warnSortableStateIsolation(ctx, logger, []shardMigrationTarget{{db: db}})
	}

	// cleat#2324: now that the schema is current (migrated or verified
	// above), ask whether this database has ever had payload encryption
	// configured, and refuse to proceed if this worker has no key ring --
	// see checkPayloadEncryptionState's doc comment. Placed AFTER the
	// migrate-or-verify block on purpose: payload_encryption_ever_enabled is
	// itself a migration (008), so checking before the schema is confirmed
	// current would refuse a worker on a legitimately-out-of-date database
	// for the wrong reason, and a --migrate-only job -- which never reaches
	// here -- has no key ring to be keyless about.
	if err := checkPayloadEncryptionState(ctx, store, payloadEncryption); err != nil {
		logger.ErrorContext(context.Background(), err.Error(), "worker_id", workerID)
		os.Exit(1)
	}

	// Publish this worker's secret keys and run the secrets startup check, as
	// ONE span under the shared secret-key gate, now that the schema is current.
	//
	// UNCONDITIONAL. Registration used to be opt-in with
	// --cluster-connection-budget; it is not any more, because the registry is
	// how a writer (cleatctl set-secret, reseal-secrets) learns which keys the
	// live workers can open. The connection share stays opt-in.
	//
	// The order is the model's and it is load-bearing: publish, then read every
	// stored secret, with no writer able to interleave (engine/secret_key_gate.go,
	// specs/CleatKeyRotation.tla). See checkSecretsUsable for why an unreadable
	// table refuses to start rather than passing.
	workerRegistry := &engine.WorkerRegistry{DB: db, Dialect: engine.Dialect(*driver)}
	// This process's served form as rows for the pool capability record (cleat#4946). It is
	// computed here, before the Worker exists, and carried to the &Worker{} literal below; the
	// SIGHUP re-registration reuses it rather than recomputing. An error is REFUSED, not
	// logged and continued: this call performs the first real load of the embedded registry
	// and advertisement, and an empty record would make the deploy check refuse every
	// definition with tier-lacks-capability.
	servedRows, err := servedCalls(store, factory, *enableWorkflowFetch)
	if err != nil {
		logger.ErrorContext(context.Background(),
			"refusing to start: could not build this worker's served capability form",
			"worker_id", workerID, "error", err)
		os.Exit(1)
	}
	servedIDs := servedCallIDsFrom(servedRows)
	// Before the call, not after it: the registry stamps last_heartbeat_at when the
	// INSERT runs inside RegisterUnderKeyGate, which can first wait for the gate lock
	// (up to 45s), and a clock started when the call returns would be short by all of
	// that. See the note on membershipTick's beat. cleat#2167.
	registeredAt := time.Now()
	if err := registerWithKeyCheck(ctx, workerRegistry, secretStore, engine.WorkerRegistration{
		WorkerID:         workerID,
		Hostname:         hostnameOrEmpty(),
		Address:          podAddress(hostnameOrEmpty(), *workerServiceName),
		PID:              os.Getpid(),
		Concurrency:      *concurrency,
		ConnectionBudget: *clusterConnectionBudgetFlag,
		Plugins:          loadedPluginNames(plugList),
		Capabilities:     servedRows,
	}, func(msg string) {
		logger.WarnContext(context.Background(), msg, "worker_id", workerID)
	}); err != nil {
		logger.ErrorContext(context.Background(),
			"refusing to start: could not register in the worker registry and pass the secrets startup check",
			"worker_id", workerID, "error", err)
		os.Exit(1)
	}
	// From here a writer is entitled to count this worker as live for SecretKeyLiveWindow
	// after its last heartbeat, and the first heartbeat is a membership interval away.
	// The rest of boot counts against that, so the clock the membership loop measures a
	// lapse from is registeredAt, taken before the registration -- not the first tick.
	logger.InfoContext(context.Background(), "registered in the worker registry",
		"worker_id", workerID, "secret_key_versions", secretStore.KeyVersions())

	// Reconcile every already-provisioned tenant's role password to the
	// current key, unconditionally, on every boot. cleat#1990: without this, a
	// --tenant-role-secret-file rotation broke every existing tenant's pool
	// until an operator manually re-derived and re-ALTERed each one --
	// --create-tenant only provisions a NEW tenant under whichever key that
	// run has, and nothing revisited a tenant --create-tenant had already
	// provisioned under a prior key. See plugin.ReconcileTenantRolePasswords's
	// doc comment for why this runs every boot rather than only after a
	// detected change, and why a failure here is fatal rather than logged and
	// skipped.
	if tenantMode == isolationRole {
		n, rErr := plugin.ReconcileTenantRolePasswords(ctx, migrateDB, tenantSecret)
		if rErr != nil {
			logger.ErrorContext(context.Background(), "failed to reconcile tenant role passwords — an existing tenant's pool may be unable to authenticate", "worker_id", workerID, "error", rErr)
			os.Exit(1)
		}
		logger.InfoContext(context.Background(), "reconciled tenant role passwords", "worker_id", workerID, "count", n)
	}

	// Now that the schema (and its policies) exist, check that the *runtime*
	// connection is actually subject to them. See engine.CheckRLSEnforced:
	// The plain workflow listing and count are scoped by row-level security
	// alone, so on a connection that bypasses RLS a plain list returns every
	// tenant's data. Every configuration cleat shipped connected as a superuser.
	//
	// cleat#3772, owner decision D82: a connection that is not subject to the policies and would serve
	// MORE THAN ONE tenant refuses to start, whatever --require-auth and -rls-check say. The check runs
	// under -rls-check=off too, because the guard is not the warning that flag silences: it is what stops
	// two tenants sharing a connection that keeps them apart by nothing (cleat#3740). One tenant is the
	// single-tenant laptop configuration the tutorial documents, and still starts.
	// rlsBypassReasons and rlsBypassRole are what the check below found, kept
	// so the dispatch loop can notice a second tenant appearing AFTER startup --
	// the window the startup refusal cannot close (cleat#3773). Empty reasons
	// means this connection is subject to the policies (or that could not be
	// determined), and nothing below may act on that.
	var (
		rlsBypassReasons []engine.RLSBypassReason
		rlsBypassRole    string
	)
	if *driver == "postgres" {
		reasons, rErr := engine.CheckRLSEnforced(ctx, db)
		switch {
		case rErr != nil:
			// Could not tell. Refusing on an inconclusive check would make an
			// unrelated database hiccup fatal, so this is reported and the
			// worker continues.
			logger.WarnContext(context.Background(), "could not verify row-level security enforcement", "worker_id", workerID, "error", rErr)
		case len(reasons) == 0:
			if *rlsCheck != "off" {
				logger.InfoContext(context.Background(), "row-level security is enforced on this connection", "worker_id", workerID)
			}
		default:
			rlsBypassReasons = reasons
			if role, roleErr := engine.CurrentRole(ctx, db); roleErr == nil {
				rlsBypassRole = role
			}
			// FAILS OPEN when the tenants cannot be counted, as the check beside it does when it cannot tell
			// whether the connection bypasses (above), and for the same reason: refusing on an inconclusive
			// read makes a database hiccup fatal. It matters only where nothing below would refuse anyway
			// (--require-auth=false, or -rls-check=off), and only for a role that bypasses row-level security
			// yet cannot read admin.tenants -- a superuser or the table owner can always count. POST
			// /api/admin/tenants fails closed (500) instead, because there a refusal costs one request and
			// not a restart loop. Reviewer's note on #3780, left as a choice rather than an accident.
			if refusal, cErr := multiTenantRefusalFor(ctx, db, reasons, false); cErr != nil {
				logger.WarnContext(context.Background(), "could not count tenants, so the refusal of a bypassing connection that serves more than one was not applied", "worker_id", workerID, "error", cErr)
			} else if refusal != nil {
				logger.ErrorContext(context.Background(), refusal.Message(), "worker_id", workerID)
				os.Exit(1)
			}
			switch {
			case *rlsCheck == "off":
				// Skipped, as it always was, for the single-tenant case.
			case *rlsCheck == "require" || (*rlsCheck == "auto" && *requireAuth):
				logger.ErrorContext(context.Background(), "refusing to start: "+engine.FormatRLSBypass(reasons), "worker_id", workerID)
				os.Exit(1)
			default:
				logger.WarnContext(context.Background(), engine.FormatRLSBypass(reasons), "worker_id", workerID)
			}
		}
	}

	// The schedule listings' coverage observation (cleat#3552 S5e-4). It is set here, after the gate is built and before
	// the loop below copies pluginEnv. Nil, with no controller, never marks.
	pluginEnv.AcquireScheduleCoverage = scheduleCoverageAcquirer(coverageGate)

	// Initialize plugins with per-plugin DB access control.
	// Each plugin receives a copy of the environment with its DB handle
	// wrapped (or nil) according to its declared DatabaseAccess level.
	for _, lp := range plugList {
		if !lp.Healthy {
			continue
		}
		envCopy := *pluginEnv
		envCopy.DeploymentSecrets = deploymentSecretsForPlugin(lp.Plugin, pluginEnv.DeploymentSecrets)
		switch lp.Plugin.Info().DatabaseAccess {
		case plugin.DatabaseAccessNone:
			envCopy.DB = nil
		case plugin.DatabaseAccessReadOnly:
			envCopy.DB = getPluginReadOnlyDB(db, pluginDB, plugin.Dialect(factory.Dialect()))
		default: // DatabaseAccessReadWrite or empty (backward compat)
			envCopy.DB = getPluginDB(db, pluginDB, plugin.Dialect(factory.Dialect()))
		}
		// Wrap SignalWorkflow with signal authorization.
		// The plugin name is the caller identity checked against allowed_signals.
		if *requireSignalAuth {
			pluginName := lp.Plugin.Info().Name
			envCopy.SignalWorkflow = func(ctx context.Context, workflowID, signalName, payload string) error {
				return signalPluginWorkflowWithAuth(ctx, store, workflowID, signalName, payload, pluginName)
			}
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					lp.Healthy = false
					lp.Error = fmt.Errorf("panic during Init: %v", r)
					logger.ErrorContext(context.Background(), "plugin init panicked", "worker_id", workerID, "plugin", lp.Plugin.Info().Name, "error", r)
				}
			}()
			if err := lp.Plugin.Init(ctx, &envCopy); err != nil {
				lp.Healthy = false
				lp.Error = err
				switch classifyPluginInitError(err) {
				case pluginInitDisabledQuiet:
					logger.InfoContext(context.Background(), "plugin not configured, disabled", "worker_id", workerID, "plugin", lp.Plugin.Info().Name)
				case pluginInitFatal:
					// Same severity as checkRequiredDeploymentSecrets below:
					// this is not "disable and continue", it is "the
					// deployment is broken in a way nobody should be allowed
					// to not notice". See ErrFatalMisconfiguration's doc
					// comment (plugin/plugin.go).
					logger.ErrorContext(context.Background(), "refusing to start: "+err.Error(), "worker_id", workerID, "plugin", lp.Plugin.Info().Name)
					os.Exit(1)
				default: // pluginInitDisabledLoud
					logger.ErrorContext(context.Background(), "plugin init failed", "worker_id", workerID, "plugin", lp.Plugin.Info().Name, "error", err)
				}
			}
		}()
	}

	// cleat#1992 part 1: fail closed if an ENABLED plugin's required
	// deployment secret is missing or unopenable, rather than starting and
	// having every call that plugin serves fail individually. See
	// checkRequiredDeploymentSecrets (setup.go) for why this runs after Init
	// rather than folded into it.
	if rErr := checkRequiredDeploymentSecrets(ctx, plugList, pluginEnv.Config, deploymentSecretStore); rErr != nil {
		logger.ErrorContext(context.Background(), "refusing to start: "+rErr.Error(), "worker_id", workerID)
		os.Exit(1)
	}

	// cleat#2232, design A: every plugin route is registered through this
	// adapter rather than directly on plugMux, so a request body is bounded
	// (--plugin-max-body-size, or a route's own larger plugin.MaxBody
	// declaration) before any plugin's own code runs. Core routes, registered
	// separately below via registerRoutes(mux, api), are untouched by this --
	// see the block comment a few lines down for why plugMux is not a
	// plugin-only mux and why that reuse means this wrap must not reach them.
	// cleat#2277: a plugin whose RegisterRoutes has drifted to the
	// pre-#2232 signature, or whose RegisterRoutes call itself errors, used
	// to only log and continue -- silently serving none, or part, of that
	// plugin's routes while /readyz kept answering 200. Both now refuse to
	// start, naming the plugin, the same shape checkRequiredDeploymentSecrets
	// already uses a few lines up.
	if err := checkPluginRouteSignatures(plugList); err != nil {
		logger.ErrorContext(context.Background(), "refusing to start: "+err.Error(), "worker_id", workerID)
		os.Exit(1)
	}
	pluginRouter := &pluginBodyLimitRouter{mux: plugMux, defaultLimit: *pluginMaxBodySize}
	for _, lp := range plugList {
		if !lp.Healthy {
			continue
		}
		if p, ok := lp.Plugin.(plugin.HasRoutes); ok && plugMux != nil {
			pluginRouter.currentPlugin = lp.Plugin.Info().Name
			if rerr := p.RegisterRoutes(pluginRouter); rerr != nil {
				logger.ErrorContext(context.Background(), "refusing to start: plugin route registration failed", "worker_id", workerID, "plugin", lp.Plugin.Info().Name, "error", rerr)
				os.Exit(1)
			}
		}
	}

	// PLUGIN MIDDLEWARE WRAPS THE CORE API, NOT ONLY PLUGIN ROUTES, and the
	// three lines below read like the opposite.
	//
	// plugMux is not a separate mux for plugin routes. It becomes `mux` further
	// down (`mux := plugMux`), registerRoutes(mux, api) puts the CORE route
	// table on it, and `handler := plugHandler` serves the result. So a plugin
	// implementing HasMiddleware sees POST /api/workflows/:name/start exactly as
	// it sees its own routes.
	//
	// Written here because the misreading is expensive in one direction: it
	// makes anything that needs to intercept a core request look like it needs
	// core changes. cleat#1569 (per-tenant consumption quotas) was scoped as
	// three dialect migrations plus per-dialect store methods before this was
	// checked; it is a plugin, modelled on plugins/ratelimiter, which enforces
	// per-tenant rate limits through this same seam.
	//
	// Verified rather than assumed, and it took two passes -- the first
	// concluded plugin middleware did NOT reach core routes, which the
	// `mux := plugMux` line contradicts.
	if plugMux != nil {
		plugHandler = wrapPluginMiddleware(plugMux, plugList)
	}

	for _, lp := range plugList {
		if !lp.Healthy {
			continue
		}
		if p, ok := lp.Plugin.(plugin.HasHostFunctions); ok {
			adapter := &hostPluginRegistryAdapter{
				registry:       pluginRegistry,
				streamRegistry: pluginStreamRegistry,
				pluginName:     lp.Plugin.Info().Name,
				secrets:        secretStore,
			}
			if rerr := p.RegisterHostFunctions(adapter); rerr != nil {
				logger.ErrorContext(context.Background(), "plugin host functions failed", "worker_id", workerID, "plugin", lp.Plugin.Info().Name, "error", rerr)
			}
		}
	}

	for _, lp := range plugList {
		if !lp.Healthy {
			continue
		}
		if p, ok := lp.Plugin.(plugin.HasBackground); ok {
			// COLLECTED HERE, STARTED BY THE WORKER. They used to be spawned
			// on this line -- 124 lines before the *Worker that owns the
			// health tracker, the background-loop metric and
			// withPanicRecovery exists -- so a panicking plugin loop was
			// invisible to /healthz and to monitoring, and an operator
			// learned about it by reading logs. cleat#1347.
			//
			// Nothing between here and the Worker depends on a plugin loop
			// running: the window loads redaction patterns, starts the plugin
			// pool monitor, builds the WASM disk cache, the wasmtime backend,
			// the NOTIFY listener and the flusher registry. The dependency
			// runs the other way and is satisfied either way -- a plugin's
			// Run(ctx) uses the Environment it was handed at Init, which is
			// complete before this point.
			bgPlugins = append(bgPlugins, p)
		}
		// SAME DISCOVERY SHAPE AS HasBackground, ABOVE. cleat#1715: a plugin
		// that starts workflows (jobqueue) wants to know their terminal
		// status; see plugin.HasFinalizeObserver's own doc comment for what
		// this hook is and is not.
		if p, ok := lp.Plugin.(plugin.HasFinalizeObserver); ok {
			finalizeObservers = append(finalizeObservers, p)
		}
	}

	// Load custom redaction patterns from file (if configured).
	if *redactPatternsFile != "" {
		if err := engine.LoadRedactPatterns(*redactPatternsFile); err != nil {
			logger.ErrorContext(context.Background(), "failed to load redact patterns — check that the file exists and contains valid patterns", "worker_id", workerID, "file", *redactPatternsFile, "error", err)
			os.Exit(1)
		}
	}

	// Start plugin connection pool monitor (only when a separate pool exists).
	if pluginDB != nil {
		bgWg.Add(1)
		go func() {
			defer bgWg.Done()
			// cleat#1769. This is newer than the panic-recovery fix it was
			// missing, and sits a few hundred lines from it.
			defer recoverBackgroundGoroutine(logger, workerID, "plugin-pool-monitor")
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					stats := pluginDB.Stats()
					metricsInstance.SetPluginConnectionsInUse(context.Background(), int64(stats.InUse))
					openConns := stats.OpenConnections
					if openConns > 0 && *maxPluginConnections > 0 && float64(openConns) > 0.8*float64(*maxPluginConnections) {
						logger.WarnContext(context.Background(), "plugin DB connections near limit", "worker_id", workerID, "used", openConns, "max", *maxPluginConnections, "pct", 100*float64(openConns)/float64(*maxPluginConnections))
					}
				}
			}
		}()
	}

	// Create disk-backed compiled WASM module cache.
	wasmDiskCache := engine.NewWasmDiskCache(*wasmCacheDir, *wasmDiskCacheMaxFiles)
	if wasmDiskCache != nil {
		logger.InfoContext(context.Background(), "WASM disk cache configured", "worker_id", workerID, "dir", *wasmCacheDir, "max_files", *wasmDiskCacheMaxFiles)
	}

	// Register the wasmtime backend. wasmtime is the only WASM backend cleat
	// has: there is no fallback to fall back to, so a construction failure
	// is fatal. See CLAUDE.md and IMPROVEMENT-PLAN.md 3.30 for why the
	// former wazero fallback was removed rather than kept as a degraded
	// option -- it could not fence a compute-bound guest, so silently
	// running on it was a safety-relevant degradation no operator asked for.
	// The options it is built with are wasmtimeOptionsFromFlags.
	wt, wasmtimeErr := engine.NewWasmtimeBackend(ctx, append(wasmtimeOptionsFromFlags(logger),
		// Counts each component a failed precompile child sent back to this worker to compile itself (cleat_component_precompile_fallbacks_total).
		engine.WithWasmtimeComponentPrecompileFallbackHook(func(reason string) {
			metricsInstance.RecordComponentPrecompileFallback(context.Background(), reason)
		}))...)
	if wasmtimeErr != nil {
		logger.ErrorContext(context.Background(), "wasmtime backend failed to initialize; wasmtime is the only WASM backend cleat has, there is no fallback", "worker_id", workerID, "error", wasmtimeErr)
		os.Exit(1)
	}
	// A ceiling below the instance timeout is a configuration that cannot mean
	// what it says: configureStore clamps the epoch deadline to whatever the
	// context has left, so the guest's execution bound silently becomes the
	// ceiling and --wasm-instance-timeout stops being the number that decides.
	if *wasmWallClockCeiling > 0 && *wasmWallClockCeiling < *wasmInstanceTimeout {
		logger.WarnContext(context.Background(),
			"--wasm-wall-clock-ceiling is below --wasm-instance-timeout, so the guest's execution bound is effectively the ceiling",
			"worker_id", workerID,
			"wall_clock_ceiling", *wasmWallClockCeiling,
			"instance_timeout", *wasmInstanceTimeout)
	}

	var wasmtimeBackend engine.WasmBackend = wt
	logger.InfoContext(context.Background(), "wasmtime backend registered for Go WASM", "worker_id", workerID, "instance_timeout", *wasmInstanceTimeout, "wall_clock_ceiling", *wasmWallClockCeiling, "instruction_limit", *wasmInstructionLimit, "memory_limit_bytes", wasmtimeMemoryLimitBytes(*wasmMemoryMaxMB), "defer_budget", *wasmDeferBudget)

	// Start PostgreSQL NOTIFY listener for low-latency dispatch wake-up.
	var notifyCh chan struct{}
	var closeNotify func()
	var residentForNudge atomic.Pointer[engine.ResidentSet]
	if *driver == "postgres" && *notifyChannel != "" {
		notifyCh = make(chan struct{}, 1)
		// The resident set is built later in main (it needs the worker), so the listener reaches it through a pointer set then. Nil until then, and Nudge is nil-safe.
		closeNotify = startNotifyListener(*dbURL, *notifyChannel, notifyCh, func() { residentForNudge.Load().Nudge() }, logger)
		defer closeNotify()
	}

	// Set up per-tenant adaptive flusher registry if batch flushing is not disabled.
	// PostgreSQL only: see batchFlushEnabled.
	var flusherRegistry *engine.TenantFlusherRegistry
	var flusherDB *sql.DB
	if notice := batchFlushIgnoredNotice(*driver, *batchFlushDisabled, *noPerStepFlush); notice != "" {
		logger.InfoContext(ctx, notice, "worker_id", workerID, "driver", *driver)
	}
	if batchFlushEnabled(*driver, *batchFlushDisabled, *noPerStepFlush) {
		// Open a dedicated DB pool for the adaptive flusher so batch flushes
		// never queue behind workflow claims, history loads, or finalizations.
		flusherDB, err = sql.Open(sqlDriverName(*driver), dsnWithSchema(*dbURL, *schemaName, *driver))
		if err != nil {
			logger.ErrorContext(ctx, "failed to open flusher DB pool", "worker_id", workerID, "error", err)
			os.Exit(1)
		}
		flusherDB.SetMaxOpenConns(*batchFlushMaxConns)
		flusherDB.SetMaxIdleConns(max(1, *batchFlushMaxConns/2))
		flusherDB.SetConnMaxLifetime(5 * time.Minute)
		registry := engine.NewTenantFlusherRegistry(flusherDB, engine.FlusherConfig{
			MaxWait:        time.Duration(*batchFlushMaxWaitMs) * time.Millisecond,
			MaxBatch:       *batchFlushMaxSize,
			EnterThreshold: float64(*batchFlushEnterRate),
			ExitThreshold:  float64(*batchFlushExitRate),
			RetryWindow:    *flushRetryWindow,
		})
		registry.SetEncryption(*encryptSensitivePayloads, payloadEncryption)
		flusherRegistry = registry
		logger.InfoContext(ctx, "adaptive flusher registry enabled", "worker_id", workerID, "max_wait_ms", *batchFlushMaxWaitMs, "max_batch", *batchFlushMaxSize, "enter_rate", *batchFlushEnterRate, "exit_rate", *batchFlushExitRate)
	}
	// Emitted OUTSIDE the registry branch above, because the advice is about
	// the retry window and both flush paths have one -- a deployment running
	// with --batch-flush-disabled is exactly the one whose every step takes the
	// direct path, and it would be the wrong deployment to stay quiet for.
	if advice := flushRetryWindowAdvice(*flushRetryWindow, *reclaimTimeout, *heartbeatInterval); advice != "" {
		logger.WarnContext(ctx, advice, "worker_id", workerID,
			"flush_retry_window", (*flushRetryWindow).String(),
			"reclaim_window", reclaimWindow(*reclaimTimeout, *heartbeatInterval).String())
	}

	// The connection census. cleat#1486.
	//
	// Computed HERE because this is the first point at which every term is
	// known: the shard pools are built from a config file, the flusher pool
	// exists only if both its gates are false, and the plugin pool only if
	// --max-plugin-connections > 0. Any earlier and the numbers would be flag
	// defaults rather than this worker's.
	//
	// Logged unconditionally, checked only when a budget was configured. The
	// log line is most of the value on its own: the documented figure was
	// `concurrency + 5` -- the core pool alone -- for as long as nobody saw the
	// other terms printed beside it.
	budget := connectionBudget{
		Core:          *concurrency + 5,
		TenantPerPool: *tenantPoolMaxConns,
	}
	if *maxPluginConnections > 0 {
		budget.Plugin = *maxPluginConnections
	}
	if batchFlushEnabled(*driver, *batchFlushDisabled, *noPerStepFlush) {
		budget.Flusher = *batchFlushMaxConns
	}
	budget.Shards = shardPoolCount * shardPoolMaxConns
	if *migrateDBURL != "" {
		budget.Migrate = migratePoolMaxConns
	}
	if *tenantRoleProvisionDBFile != "" && *shardsFile == "" {
		budget.TenantRoleProvision = tenantRoleProvisionMaxConns
	}
	// cleat#2195: a sharded deployment now opens one reserved heartbeat pool
	// PER SHARD, so the term is shardPoolCount * the per-shard ceiling here --
	// the same shape as budget.Shards two lines up -- rather than the single
	// pool the non-sharded arms open.
	if *heartbeatMaxConnections > 0 {
		if *shardsFile != "" {
			budget.Heartbeat = shardPoolCount * *heartbeatMaxConnections
		} else {
			budget.Heartbeat = *heartbeatMaxConnections
		}
	}
	// WHO ACTUALLY HAS A POOL PER TENANT, asked rather than assumed.
	//
	// This used to read `if tenantPools == nil { budget.TenantPerPool = 0 }`,
	// and plugin.TenantPools is built only under --tenant-isolation=role,
	// which is PostgreSQL-only. So the census reported the per-tenant term as
	// ZERO on MySQL and SQL Server -- the two dialects that ALWAYS have it,
	// because their factories are constructed with .WithTenantPoolMaxConns()
	// and size a pool per tenant from the same flag.
	//
	// The term was suppressed precisely where it is largest, which is the
	// defect cleat#1486 exists for, recurring in the one term a worker serving
	// many tenants notices first.
	//
	// Two independent sources, and either is enough: the role-isolation pools,
	// and a factory that pools per tenant by construction. On PostgreSQL with
	// --tenant-isolation=role only the first applies; on SQL Server and MySQL
	// only the second; and both read the same flag, so there is nothing to
	// reconcile.
	budget.TenantPerPool = perTenantPoolCeiling(tenantPools, factory, *tenantPoolMaxConns)
	logger.InfoContext(ctx, "database connection budget",
		"worker_id", workerID, "pools", budget.Describe(),
		"configured_budget", *connectionBudgetFlag,
		"tenant_pools_that_fit", budget.TenantHeadroom(*connectionBudgetFlag))
	// Does this worker fit on this server? cleat#1487.
	//
	// The issue opens with "two default workers want 150 and PostgreSQL's
	// default is 100", and nothing detected it -- the only matches for
	// `max_connections` in the tree were log labels for the plugin pool's own
	// flag. This asks the server rather than assuming a default, because the
	// answer is a property of the deployment and the usable figure is not the
	// advertised one: superuser_reserved_connections and (on 16+)
	// reserved_connections come off the top before an ordinary role is
	// admitted.
	//
	// WARNS, never refuses. checkConnectionBudget below refuses because that
	// budget is a number the operator stated, so a contradiction is
	// unambiguously their error. This is the server's ceiling, and a worker
	// that excludes a second may be the only worker there is; refusing to start
	// it would be worse than the problem.
	if limit, ok, reason := queryServerConnectionLimit(ctx, db, *driver); ok {
		logger.InfoContext(ctx, "server connection limit",
			"worker_id", workerID, "usable", limit.Usable(), "detail", limit.Detail,
			"this_worker_needs", budget.Fixed())
		if sev, msg := assessConnectionFit(budget.Fixed(), limit); sev == "error" {
			logger.ErrorContext(ctx, msg, "worker_id", workerID)
		} else if sev == "warn" {
			logger.WarnContext(ctx, msg, "worker_id", workerID)
		}
	} else if reason != "" {
		// Said out loud rather than skipped silently: a silent skip is
		// indistinguishable from a check that passed, which is the failure this
		// whole check exists to end.
		logger.InfoContext(ctx, "server connection limit not checked",
			"worker_id", workerID, "reason", reason)
	}

	if err := checkConnectionBudget(*connectionBudgetFlag, budget); err != nil {
		logger.ErrorContext(ctx, "refusing to start", "worker_id", workerID, "error", err)
		os.Exit(1)
	}

	// Hand the tenant pools whatever the fixed pools leave. cleat#1470.
	//
	// THE FIXED POOLS COME OFF THE TOP, and that is the only defensible split:
	// they are opened at startup and never evicted, so a budget shared with
	// them would be a budget the tenant pools can never actually reach. What is
	// left is genuinely theirs.
	//
	// Zero, or an unset budget, leaves them unbounded -- which is what every
	// deployment had before this and stays the default. The admission control
	// this enables is opt-in for the same reason the check above is: a worker
	// must not start evicting tenant pools because it was upgraded.
	if tenantPools != nil && *connectionBudgetFlag > 0 {
		tenantShare := *connectionBudgetFlag - budget.Fixed()
		tenantPools.SetConnectionBudget(tenantShare)
		logger.InfoContext(ctx, "tenant pools are bounded",
			"worker_id", workerID, "tenant_connection_budget", tenantShare,
			"tenant_pools_that_fit", budget.TenantHeadroom(*connectionBudgetFlag))
	}

	// Cluster-wide budget: this worker is already registered (right after the
	// migrations), so a count taken now includes it, and it takes an equal share
	// of what every budgeted worker divides. cleat#1487.
	//
	// REGISTER BEFORE COUNTING, and the order is load-bearing rather than
	// tidy. A worker that counts first sizes itself to a cluster it is not yet
	// part of, so every joining worker would briefly claim one worker's worth
	// too much -- exactly when the cluster is growing and least able to
	// absorb it.
	var share *connectionShare
	if *clusterConnectionBudgetFlag > 0 {
		share = newConnectionShare(*clusterConnectionBudgetFlag, connectionShareGrowHoldDown, nil)
		logger.InfoContext(ctx, "taking part in the cluster connection budget",
			"worker_id", workerID, "cluster_connection_budget", *clusterConnectionBudgetFlag,
			"grow_hold_down", connectionShareGrowHoldDown)
	}

	// The channel is created here so the Worker's nudger and its dispatch loop hold the same one (cleat#4491).
	timerWakeCh := make(chan struct{}, 1)
	w := &Worker{
		fetchDial:        startupFetchDial,
		Metrics:          metricsInstance,
		id:               workerID,
		logger:           logger,
		store:            store,
		heartbeatStore:   heartbeatStore,
		storeTenantID:    defaultTenantID,
		rlsBypassReasons: rlsBypassReasons,
		rlsBypassRole:    rlsBypassRole,
		exitFunc:         os.Exit,
		countTenantsForIsolation: func(ctx context.Context) (int, error) {
			return engine.CountTenants(ctx, db)
		},
		storeFactory:                     factory,
		taskQueues:                       taskQueues,
		claimAcrossTenants:               *claimAcrossTenants,
		claimTenantsPerTick:              *claimTenantsPerTick,
		idlePassPeriod:                   *idlePassPeriod,
		idlePassChunkGap:                 *idlePassChunkGap,
		idlePassPeriodPerTenant:          *idlePassPeriodPerTenant,
		concurrency:                      *concurrency,
		maxReclaimPerTick:                *maxReclaimPerTick,
		unservableBackoff:                *unservableBackoffFlag,
		bgPlugins:                        bgPlugins,
		finalizeObservers:                finalizeObservers,
		bgWg:                             &bgWg,
		maxQueued:                        *maxQueued,
		heartbeatInterval:                *heartbeatInterval,
		membershipLastBeat:               registeredAt,
		reclaimTimeout:                   *reclaimTimeout,
		heldReclaimFlag:                  *heldReclaimAfter,
		flushRetryWindow:                 *flushRetryWindow,
		privateHosts:                     pluginPrivateHosts,
		serviceEndpoints:                 serviceEndpoints,
		ambiguityLookup:                  ambiguityLookup,
		idempotencyKeyOps:                idempotencyKeyOps,
		idempotencyKeyRetention:          *idempotencyKeyRetention,
		egressAllow:                      egressAllow,
		serviceGrants:                    serviceGrants,
		secrets:                          secretStore,
		deploymentSecrets:                deploymentSecretStore,
		secretsRing:                      secretsRing,
		payloadRing:                      payloadRing,
		payloadKeyFile:                   *encryptionKeyFile,
		payloadKeyFilePrevious:           *encryptionKeyFilePrevious,
		payloadKeyVersions:               payloadKeyVersionsFromFlags(),
		operatorEgress:                   operatorEgress,
		workflowFetch:                    *enableWorkflowFetch,
		workflowFetchMaxBody:             *workflowFetchMaxResponseBytes,
		servedCapabilityRows:             servedRows,
		servedCallIDs:                    servedIDs,
		workerRegistry:                   workerRegistry,
		internalAuthSecret:               os.Getenv("CLEAT_INTERNAL_AUTH_KEY"),
		connectionShare:                  share,
		connectionBudgetParts:            budget,
		clusterConnectionBudget:          *clusterConnectionBudgetFlag,
		perWorkerConnectionBudget:        *connectionBudgetFlag,
		pollInterval:                     *pollInterval,
		ctx:                              ctx,
		cancel:                           cancel,
		hardStopCtx:                      hardStopCtx,
		hardStopCancel:                   hardStopCancel,
		wasmCache:                        newWasmLRUCache(*wasmCacheMaxEntries, *wasmCacheMaxMB),
		scheduleInterval:                 15 * time.Second,
		compactionThreshold:              *compactionThreshold,
		compactionInterval:               *compactionInterval,
		stallThreshold:                   *stallThreshold,
		metricsSweepInterval:             *metricsSweepInterval,
		keyExpiryWindow:                  *keyExpiryWindow,
		retentionInterval:                *retentionInterval,
		schemaMigrator:                   migrator,
		pluginSchemaDB:                   pluginSchemaDB,
		pluginDatabase:                   configuredPluginDSN != "",
		schemaCheckInterval:              *schemaCheckInterval,
		versionGCInterval:                *versionGCInterval,
		versionGCMinVersions:             *versionGCMinVersions,
		versionGCMaxAge:                  *versionGCMaxAge,
		pluginRegistry:                   pluginRegistry,
		pluginStreamRegistry:             pluginStreamRegistry,
		streamHub:                        streamHub,
		plugList:                         plugList,
		dbDialect:                        string(factory.Dialect()),
		tenantPools:                      tenantPools,
		memorySampleRetention:            *memorySampleRetention,
		retentionDays:                    *retentionDays,
		deadLetterRetentionDays:          *deadLetterRetentionDays,
		completedWorkflowRetentionDays:   *completedWorkflowRetentionDays,
		schemaName:                       *schemaName,
		disableChecksumVerification:      disableChecksumVerification,
		requireSignalAuth:                requireSignalAuth,
		maxRetries:                       *maxRetries,
		wasmMemoryMaxMB:                  wasmMemoryMaxMB,
		wasmInstructionLimit:             wasmInstructionLimit,
		wasmInstanceTimeout:              *wasmInstanceTimeout,
		wasmCumulativeAllocationMaxBytes: int64(*wasmCumulativeAllocationMaxMB) * 1024 * 1024,
		wasmDiskCache:                    wasmDiskCache,
		wasmtimeBackend:                  wasmtimeBackend,
		maxQuotaEvents:                   *maxQuotaEvents,
		maxQuotaChildren:                 *maxQuotaChildren,
		maxQuotaConcurrencyKeys:          *maxQuotaConcurrencyKeys,
		maxQuotaSchedules:                *maxQuotaSchedules,
		maxWorkflowDuration:              *maxWorkflowDuration,
		wasmWallClockCeiling:             *wasmWallClockCeiling,
		hostRetryBudget:                  *hostRetryBudget,
		childBindingOverride:             *childBindingOverride,
		healthCheckInterval:              *healthCheckInterval,
		encryption:                       payloadEncryption,
		encryptSensitivePayloads:         *encryptSensitivePayloads,
		drainCh:                          make(chan struct{}),
		parentWakeCh:                     make(chan struct{}, 1),
		timerWakeCh:                      timerWakeCh,
		timerNudge:                       newDispatchNudger(timerWakeCh),
		reclaimWakeCh:                    make(chan struct{}, 1),
		slotFreedCh:                      newSlotFreedChannel(),
		notifyCh:                         notifyCh,
		flusherRegistry:                  flusherRegistry,
		db:                               db,
	}
	// cleat#2008 decision 2: seed to now, not the atomic.Int64 zero value --
	// a fresh worker has not yet proven its heartbeat is failing, and
	// leaving this at the Unix epoch would presume every worker's heartbeat
	// lost from the instant it starts, before heartbeatLoop has ticked even
	// once.
	w.lastHeartbeatOK.Store(time.Now().UnixNano())
	// cleat#2005: also seed to now, but for the OPPOSITE reason -- see
	// lastDBTrouble's doc. A fresh worker has not yet PROVEN a clean window
	// of database contact either, and its reaper must not act on anyone
	// else's staleness until it has.
	w.lastDBTrouble.Store(time.Now().UnixNano())
	w.startedAt = time.Now()

	// Initialize memory-aware concurrency controller.
	monitor := NewMemoryMonitor(*memoryCheckInterval)
	monitor.logger = logger
	// Say what the backstop is measuring against, once: --memory-soft-limit and --memory-hard-limit are fractions of this total (cleat#4431).
	if mi := monitor.Read(); mi.Source != "" {
		logger.Info("memory monitor", "source", mi.Source, "total_mib", mi.TotalBytes>>20, "used_mib", mi.UsedBytes>>20,
			"soft_limit", *memorySoftLimit, "hard_limit", *memoryHardLimit)
	}
	// A host whose only readable source is the Go heap cannot see the memory a wasm guest allocates, so the two limits above are blind to workflow
	// memory there. Say so rather than doing nothing (cleat#4196).
	if msg := monitor.BlindWarning(); msg != "" {
		logger.Warn(msg, "worker_id", workerID)
	}
	mc := NewMemoryController(monitor, store, workerID, *concurrency, *memorySoftLimit, *memoryHardLimit)
	mc.logger = logger
	// At most one COUNT(*) over the ready leases per --poll, however often the dispatch loop passes (cleat#4311).
	mc.queueDepthEvery = *pollInterval
	if err := mc.LoadEstimates(ctx, defaultTenantID); err != nil {
		logger.WarnContext(context.Background(), "failed to load memory estimates", "worker_id", workerID, "error", err)
	}
	w.memoryController = mc
	residencyCfg.Pressure = mc.Pressure
	residencyCfg.Metrics = metricsInstance
	resident, residentErr := engine.NewResidentSet(residencyCfg)
	if residentErr != nil {
		logger.ErrorContext(context.Background(), "residency is misconfigured", "worker_id", workerID, "error", residentErr)
		os.Exit(1)
	}
	w.resident = resident
	residentForNudge.Store(resident)
	// A held run pins the compiled code it executes even after the cache evicts it, so when the cache evicts a module or component every held run of it is sent back:
	// a hold never outlives its code's cache entry (engine.ResidentSet.EvictCode). Backends made per execution share the cache, so the root backend is enough.
	resident.AttachToCodeCache(wt)
	metricsInstance.RecordDesiredConcurrency(context.Background(), int64(*concurrency))
	globalWorker = w

	// Set metrics on the store factory so stores created during workflow
	// execution inherit the OTel metrics instance.
	//
	// The worker's OWN store is not made by the factory, and neither are the
	// shard stores, so they need the same wiring: without it every store-level
	// counter is silently a no-op -- cleat_decryption_errors_total never moved
	// while a run was being released for a history this worker could not
	// decrypt (cleat#2311).
	wireStoreMetrics(store, factory, metricsInstance)
	if pf, ok := factory.(*engine.PostgresStoreFactory); ok {
		if syncCommitOff != nil && *syncCommitOff {
			pf.WithSyncCommitOff(true)
		}
	}
	// Start HTTP API server if configured.

	// cleat#3772, D82: POST /api/admin/tenants refuses to create a tenant on a connection that is not
	// subject to row-level security. PostgreSQL only: it is the one dialect where the connection can
	// bypass the policies (SQL Server's apply to every principal, and MySQL is tenant-per-database).
	var creationGuard tenantCreationGuard
	if *driver == "postgres" && db != nil {
		creationGuard = newTenantCreationGuard(db)
	}

	// cleat#4946 slice 1: validate the embedded capability advertisement against the
	// embedded registry before serving anything. R1/R3/R4/R7/R10 refuse start (D6); R2
	// is logged and start continues, because a tier under construction must be able
	// to run.
	if err := serveCapabilityAdvertisement(w, store, factory, *maxBodySize, *maxPriorityMagnitude); err != nil {
		logger.ErrorContext(ctx, "the capability advertisement was refused; refusing to start", "error", err)
		os.Exit(1)
	}

	if *apiAddr != "" {
		provisioner := tenantProvisionerFor(*driver, store, authResolver)
		var adminQuota adminQuotaStore
		if *shardsFile == "" {
			quotaDialect := plugin.Dialect(factory.Dialect())
			adminQuota.metadata = getPluginDB(db, nil, quotaDialect)
			for _, lp := range plugList {
				if lp.Healthy && lp.Plugin.Info().Name == "tenant-quota" {
					adminQuota.quota = getPluginDB(db, pluginDB, quotaDialect)
					break
				}
			}
		}
		var roleCreate tenantRoleCreate
		if tenantMode == isolationRole && provisioner != nil && *enableAdminAPI {
			var closeRoleProvision func()
			roleCreate, closeRoleProvision = configureTenantRoleCreate(ctx, db, *tenantRoleProvisionDBFile, *schemaName, tenantSecret)
			defer closeRoleProvision()
		}
		subjectVerifier := subjectTokenVerifierFrom(plugList)
		slog.Info("subject-token verifier", "available", subjectVerifier != nil)
		api := &apiServer{
			store:                   store,
			guardedNoTenantTable:    *driver == "mysql",
			guardedLockColocated:    guardedCoreColocated,
			acquireScheduleCoverage: scheduleCoverageAcquirer(coverageGate),
			worker:                  w,
			maxBodySize:             *maxBodySize,
			maxDefinitionBodySize:   *maxDefinitionBodySize,
			maxPriorityMagnitude:    *maxPriorityMagnitude,
			queryStateSearchWindow:  *queryStateSearchWindow,
			db:                      db,
			factory:                 factory,
			taskQueues:              taskQueues,
			requireAuth:             *requireAuth,
			streamHub:               streamHub,
			tenantIsolation:         tenantMode,
			provisioner:             provisioner,
			adminQuota:              adminQuota,
			roleCreate:              roleCreate,
			tenantCreationGuard:     creationGuard,
			schema:                  *schemaName,
			readChangeFeedSwitch:    changeFeedSwitchReader(db, *schemaName),
			keys:                    authResolver,
			subjectVerifier:         subjectVerifier,

			maxStreamPollReaders: *maxStreamPollReadersFlag,
			streamPollInterval:   *streamPollIntervalFlag,
		}

		// Use plugin mux if available, otherwise create a fresh one.
		mux := plugMux
		if mux == nil {
			mux = http.NewServeMux()
		}

		api.plugins = http.HandlerFunc(api.servePluginStatuses)

		// Embedded SPA for non-API paths. registerRoutes wraps it so that an
		// unmatched /api/ path is a JSON 404 instead of index.html.
		webFS, fsErr := fs.Sub(webDist, "web/dist")
		if fsErr != nil {
			logger.WarnContext(context.Background(), "web/dist not found in embedded FS", "worker_id", workerID, "error", fsErr)
		} else {
			fileServer := http.FileServer(http.FS(webFS))
			api.spa = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, "/")
				f, ferr := webFS.Open(path)
				if ferr != nil {
					r.URL.Path = "/"
				} else {
					f.Close()
				}
				fileServer.ServeHTTP(w, r)
			})
		}

		// One route table, shared with the tests. See registerRoutes.
		registerRoutes(mux, api)

		// Use plugin middleware chain if available.
		handler := plugHandler
		if handler == nil {
			handler = mux
		}

		if msg := adminAPIExposure(*enableAdminAPI, *requireAuth); msg != "" {
			logger.WarnContext(context.Background(), msg, "worker_id", workerID)
		}

		// Wrap with auth middleware if --require-auth is true.
		var chain *authChain // set under --require-auth; nil means authentication is off
		if *requireAuth {
			// S6: these plugin endpoints are meant to be called by
			// parties who cannot present a cleat API key -- an external
			// webhook sender (plugins/webhookingest, verifies its own
			// HMAC signature), a third-party IdP's OAuth redirect
			// (plugins/oauthprovider), and Slack's own interactive-callback
			// POST (plugins/slacknotify, cleat#2172) -- so they must stay
			// reachable without one even though --require-auth wraps the
			// same mux/plugHandler every other plugin route goes through.
			// See auth.MiddlewareWithMux's doc comment for why this is a
			// hand-maintained list rather than something plugins declare
			// themselves.
			//
			// Slack carries no cleat API key and no Host binding either, so
			// /slack/interactive needs both exemptions below, the same
			// shape as ingest and the OAuth callback -- and with this
			// route now reachable, its own HMAC verification against
			// "slacknotify.signing_secret" (interactive.go) becomes the
			// ONLY gate. That check refuses unconditionally (missing,
			// unreadable, or retired secret; missing or bad signature) --
			// there is no path here that accepts an unsigned request, which
			// is what makes exempting it from cleat's own auth safe.
			// authResolver is built once, above, on `db` -- the connection
			// the DSN names -- and NOT on `store`, which is
			// factory.OpenStore(ctx, defaultTenantID, ...) and therefore
			// tenant-scoped.
			//
			// Resolving an API key is what tells you which tenant's store
			// to open, so it cannot run through a store that already
			// knows the tenant. On PostgreSQL and SQL Server that
			// distinction costs nothing -- one database, isolation by RLS
			// or session context, so either connection reaches the table.
			// On MySQL tenant isolation IS a database boundary, so the
			// tenant-scoped store looked in cleat_<tenant> while every
			// writer put the key in the base database, and the API
			// answered 401 to every request with no key that could work.
			// cleat#866.
			//
			// HOST BINDING GOES ON FIRST, so that after auth.MiddlewareWithMux wraps
			// it below the order is auth OUTSIDE, host binding INSIDE.
			//
			// That order is the whole correctness argument. Installed the other
			// way round, the check would run before any credential had been
			// resolved and would read whatever the tenant-resolver middleware
			// had put in the context -- which on some paths is a value the
			// CLIENT supplied. It would then be comparing a header against a
			// header. cleat#1568.
			if *requireHostMatch {
				if err := checkHostBindingConfigured(ctx, authResolver); err != nil {
					logger.ErrorContext(context.Background(),
						"--require-host-match is set but no tenant domains are configured",
						"worker_id", workerID, "error", err)
					os.Exit(1)
				}
			}

			// The order the layers go in, and why, is composeAuthChain's doc comment
			// (auth_chain.go). It is a function so that the chain a worker runs is the chain a
			// test runs: until cleat#3555 it was written out here, and an operator key was
			// authenticated by the outermost layer and then refused by the tenant layer behind it.
			// Installed under --require-auth: with authentication off nothing is gated, so there is
			// no decision for the operator layer to make.
			//
			// Only DESCRIBED here; composeRequestChain installs it below, together with the
			// --tenant-resolver wrapper that must go outside it (cleat#3577).
			chain = &authChain{
				Tenants:          authResolver,
				Operators:        operatorResolver,
				Domains:          authResolver,
				RequireHostMatch: *requireHostMatch,
			}

			// If no API keys exist, auto-generate one for the default tenant.
			//
			// The table is admin.tenant_api_keys on PostgreSQL, and this was
			// the one site that named it unqualified -- every other Postgres
			// caller (engine/store_deployment.go, auth/tenant_store.go) gets
			// it right. The default search_path does not include admin, so
			// this always failed with 42P01 and the only trace was a warning:
			// no startup key was ever generated on a fresh PostgreSQL
			// deployment, while --require-auth defaults to true.
			//
			// SQL Server is the same case, and the previous version of this
			// comment had it wrong: it said "MySQL and SQL Server keep the
			// unqualified name; there the table is not in a separate schema."
			// True of MySQL, which puts each tenant in its own database. Not
			// true of SQL Server -- migrations/mssql/001_schema.sql creates
			// BOTH admin.tenant_api_keys and dbo.tenant_api_keys, an
			// unqualified name resolves to dbo, and dbo is the one nothing
			// writes. So this counted rows in an always-empty table and
			// concluded a key needed generating on every start.
			// The flag path takes over both arms: use the file when it exists,
			// create and register one when it does not. The count query exists
			// only for the legacy arm's gate, so it is not run when the flag is
			// set -- otherwise its failure message would claim no key is being
			// generated while the create arm is about to generate one.
			tenantID := uuid.MustParse(defaultTenantID)
			if *apiKeyFile != "" {
				if apiKeyFromFile != "" {
					// Never registers: the value came from the file, and
					// re-inserting it would resurrect a deliberately revoked key
					// (ResolveAPIKey cannot tell revoked from never-existed) and
					// CreateAPIKey has no UNIQUE on key_hash.
					reportAPIKeyFileLiveness(ctx, *apiKeyFile, apiKeyFromFile, workerID, tenantID,
						authResolver.ResolveTenantFromAPIKey, logger)
				} else if _, err := createStartupAPIKeyFile(ctx, *apiKeyFile, auth.GenerateAPIKey,
					func(ctx context.Context, k string) error {
						return authResolver.CreateAPIKey(ctx, tenantID, "created by --api-key-file", k)
					}, os.Stdout); err != nil {
					// The value is never printed in this mode, so a failed insert
					// leaves nothing recoverable: continuing would hand every app
					// a key that 401s.
					logger.ErrorContext(ctx,
						"cannot create the API key file; the worker will not start with a key it cannot register",
						"worker_id", workerID, "path", *apiKeyFile, "error", err)
					os.Exit(1)
				}
			} else {
				keyCountQuery := liveAPIKeyCountQuery(*driver)
				var keyCount int
				if err := db.QueryRowContext(ctx, keyCountQuery).Scan(&keyCount); err != nil {
					// ERROR, not WARN: if this query fails the auth middleware
					// reads the same table on every request, so the API is
					// unusable rather than merely missing a convenience.
					logger.ErrorContext(context.Background(),
						"cannot read the API key table; authentication will not work and no startup key will be generated",
						"worker_id", workerID, "query", keyCountQuery, "error", err)
				} else if keyCount == 0 {
					key := auth.GenerateAPIKey()
					if err := authResolver.CreateAPIKey(ctx, tenantID, "auto-generated startup key", key); err != nil {
						logger.WarnContext(context.Background(), "failed to auto-generate API key", "worker_id", workerID, "error", err)
					} else {
						printAutoGeneratedKeyBanner(os.Stdout, key, tenantID)
					}
				}
			}
		} else {
			logger.WarnContext(context.Background(), "authentication disabled", "worker_id", workerID)
		}

		// Authentication, then the tenant resolver OUTSIDE it. One function, so the order a worker
		// runs is the order the tests measure (cleat#3577); see composeRequestChain.
		handler = composeRequestChain(handler, mux, chain, *tenantResolver, api)

		// Create rate limiters and wrap handler.
		// A rate-limit of 0 disables IP-based rate limiting.
		if *rateLimit > 0 {
			ratelim = newIPRateLimiter(rate.Limit(*rateLimit), *rateLimitBurst)
		}
		if *rateLimit > 0 || *rateLimitPerTenant > 0 {
			tenantLim = newKeyedRateLimiter()
			handler = rateLimitMiddleware(ratelim, tenantLim, rate.Limit(*rateLimitPerTenant), *rateLimitPerTenantBurst)(handler)
		}

		// CORS allowlist -- cleat#2345. OUTERMOST: wraps every middleware
		// above, including auth and rate limiting, not merely runs before
		// them. See newCORSMiddleware's own doc comment (cors.go) for why --
		// in short, a browser preflight must never reach auth, and an
		// ordinary request's CORS response header must be set whether every
		// inner layer succeeds or fails. Empty *corsAllowedOrigins (the
		// default) makes this the identity middleware, so a deployment that
		// never sets the flag gets byte-identical behavior to before this
		// existed.
		var corsOrigins []string
		for _, o := range strings.Split(*corsAllowedOrigins, ",") {
			if o = strings.TrimSpace(o); o != "" {
				corsOrigins = append(corsOrigins, o)
			}
		}
		handler = newCORSMiddleware(corsOrigins)(handler)

		// No Addr field: this server is bound by the explicit net.Listen
		// below, not by srv.ListenAndServe, so an Addr here would be read by
		// nothing and would put *apiAddr in two places with only one of them
		// honoured (cleat#3136).
		srv := &http.Server{
			Handler:      handler,
			ReadTimeout:  *httpReadTimeout,
			WriteTimeout: *httpWriteTimeout,
			IdleTimeout:  *httpIdleTimeout,
		}
		go func() {
			defer recoverBackgroundGoroutine(logger, workerID, "http-api-listener")
			// Listen explicitly, then Serve on the listener, so the log can
			// report the address the socket ACTUALLY bound rather than the one
			// that was configured. srv.ListenAndServe did the listen
			// internally, so `--api-addr ":0"` logged `addr=:0` -- not an
			// address any caller can connect to, while the kernel had already
			// chosen the real port and the only record of it was a socket
			// nobody read. A caller that asks for an ephemeral port needs to
			// read the bound one back, and this is where it is published: the
			// quick-start tests (cleat#3131) can then start the worker on ":0"
			// and stop pre-choosing a number, which is the race they had.
			//
			// This is a behaviour change to a working path in WS-3's zone
			// (cmd/cleat-worker/, WORKSTREAM.md), so it was requested from
			// WS-3 rather than taken under the "unwired mechanism" exception,
			// and recorded on cleat#3136.
			ln, err := net.Listen("tcp", *apiAddr)
			if err != nil {
				logger.ErrorContext(context.Background(), "HTTP server listen error", "worker_id", workerID, "addr", *apiAddr, "error", err)
				return
			}
			logger.InfoContext(context.Background(), "HTTP API listening", "worker_id", workerID, "addr", ln.Addr().String())
			if err := srv.Serve(ln); err != http.ErrServerClosed {
				logger.ErrorContext(context.Background(), "HTTP server error", "worker_id", workerID, "error", err)
			}
		}()
		go func() {
			defer recoverBackgroundGoroutine(logger, workerID, "http-api-shutdown")
			<-ctx.Done()
			srv.Shutdown(context.Background())
		}()
	}

	// Start pprof server on a separate port for CPU profiling.
	if *pprofAddr != "" {
		go func() {
			defer recoverBackgroundGoroutine(logger, workerID, "pprof-listener")
			// An explicit Server rather than http.ListenAndServe, for the
			// ReadHeaderTimeout (gosec G114/G112): the convenience function
			// cannot set one, so a client that opens a connection and sends
			// headers slowly pins a goroutine forever.
			//
			// Handler stays nil, i.e. DefaultServeMux, which is where the
			// blank net/http/pprof import registers /debug/pprof. That is
			// deliberate and is why this is on its own opt-in address
			// (--pprof-addr, empty by default) rather than on the API port:
			// the API server above is built with its own mux, so profiling
			// endpoints are not reachable there. Worth keeping that way --
			// a heap profile from this process contains workflow payloads.
			//
			// No Addr field, and net.Listen before Serve: with ListenAndServe
			// the bind happened internally, so `--pprof-addr ":0"` logged
			// `addr=:0` -- an address no caller can connect to -- while the
			// kernel had already chosen the real port. Same defect cleat#3136
			// fixed for the API listener (cleat#3139).
			pprofSrv := &http.Server{
				ReadHeaderTimeout: 10 * time.Second,
			}
			ln, err := net.Listen("tcp", *pprofAddr)
			if err != nil {
				logger.ErrorContext(context.Background(), "pprof server listen error", "worker_id", workerID, "addr", *pprofAddr, "error", err)
				return
			}
			logger.InfoContext(context.Background(), "pprof listening", "worker_id", workerID, "addr", ln.Addr().String())
			if err := pprofSrv.Serve(ln); err != nil {
				logger.ErrorContext(context.Background(), "pprof server error", "worker_id", workerID, "error", err)
			}
		}()
	}

	// Start the internal-holds listener for cleat#2196's reaper-to-worker
	// veto channel. Shaped like --pprof-addr above: its own opt-in address,
	// off by default, never on the API port and never in k8s/service.yaml
	// or the Helm chart's Service. Unlike pprof, it IS wired into graceful
	// shutdown (the api-addr pattern above, not the pprof one) -- a reaper
	// mid-query during a rolling restart should see a clean connection
	// close rather than an abrupt reset, and (unlike the API server) there
	// is no in-flight work for this listener to wait on, so it can shut
	// down the moment ctx is cancelled rather than needing --shutdown-grace.
	if *internalAddr != "" {
		// Read from the Worker rather than the environment a second time: the
		// reaper's half of this channel (cleat#2196 step 4) needs the same
		// secret to ASK with, on a worker that may never serve this listener,
		// and one read means the two halves cannot be configured to disagree.
		internalSecret := w.internalAuthSecret
		if internalSecret == "" {
			logger.ErrorContext(context.Background(), "--internal-addr is set but CLEAT_INTERNAL_AUTH_KEY is not -- "+
				"the internal holds listener would authenticate no caller at all, which is worse than not starting it",
				"worker_id", workerID)
			os.Exit(1)
		}
		internalSrv := newInternalHoldsServer(internalSecret, w)
		go func() {
			defer recoverBackgroundGoroutine(logger, workerID, "internal-holds-listener")
			// net.Listen before Serve so the log names the BOUND address rather
			// than the configured one: `--internal-addr ":0"` would otherwise
			// log `addr=:0`, which no caller can connect to (cleat#3139, same
			// defect cleat#3136 fixed for the API listener).
			ln, err := net.Listen("tcp", *internalAddr)
			if err != nil {
				logger.ErrorContext(context.Background(), "internal holds listen error", "worker_id", workerID, "addr", *internalAddr, "error", err)
				return
			}
			logger.InfoContext(context.Background(), "internal holds listening", "worker_id", workerID, "addr", ln.Addr().String())
			if err := internalSrv.Serve(ln); err != http.ErrServerClosed {
				logger.ErrorContext(context.Background(), "internal holds server error", "worker_id", workerID, "error", err)
			}
		}()
		go func() {
			defer recoverBackgroundGoroutine(logger, workerID, "internal-holds-shutdown")
			<-ctx.Done()
			internalSrv.Shutdown(context.Background())
		}()
	}

	// Handle shutdown signals.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		// A panic here would leave the worker running with no path to a clean
		// shutdown: cancel() never fires, so nothing drains. cleat#1769.
		defer recoverBackgroundGoroutine(logger, workerID, "signal-handler")
		<-sigCh
		// Drain, then cancel (cleat#2285). Cancelling here, on the signal, aborted every in-flight durable
		// call and wrote the run FAILED; a rolling deploy lost the runs it interrupted.
		logger.InfoContext(context.Background(), "shutting down: draining in-flight runs", "worker_id", workerID, "grace", shutdownGrace.String())
		force := make(chan struct{})
		go func() {
			defer recoverBackgroundGoroutine(logger, workerID, "signal-handler-force")
			<-sigCh
			close(force)
		}()
		why := w.gracefulShutdown(*shutdownGrace, force)
		logger.InfoContext(context.Background(), "shutdown: cancelling the worker", "worker_id", workerID, "because", why)
		if ratelim != nil {
			ratelim.stop()
		}
		if tenantLim != nil {
			tenantLim.stop()
		}
		// cleat#2147: after the drain, beside the worker's own components
		// stopping. Stop() was documented as running here for four docs' worth
		// of releases and nothing called it. See plugin_stop.go for why the
		// deadline is shared, why this is after the drain, why a plugin whose
		// Init FAILED is not stopped, and what the budget does not bound.
		if stopped, failed := stopStoppablePlugins(context.Background(), plugList, pluginStopDeadline, logger); stopped > 0 || failed > 0 {
			logger.InfoContext(context.Background(), "shutdown: plugin Stop() complete",
				"worker_id", workerID, "stopped", stopped, "failed", failed)
		}
	}()

	// SIGHUP reloads the secret and payload key rings, with no restart
	// (cleat#2298, PR 2; the ReloadableKeyRing mechanism itself is PR 1,
	// #3198). Go's default action for SIGHUP is TERMINATE, so this handler
	// still has to exist even where a reload ends up being a no-op (neither
	// ring configured) -- an operator sending `kill -HUP` must never find
	// out the hard way that nothing was listening. A SEPARATE channel from
	// sigCh above: SIGHUP must never enter the drain-then-cancel shutdown
	// path SIGINT/SIGTERM do.
	sighupCh := make(chan os.Signal, 1)
	signal.Notify(sighupCh, syscall.SIGHUP)
	go func() {
		defer recoverBackgroundGoroutine(logger, workerID, "sighup-handler")
		for range sighupCh {
			logger.InfoContext(context.Background(), "received SIGHUP: reloading secret and payload key rings", "worker_id", workerID)
			w.reloadKeyRingsOnSIGHUP(context.Background())
		}
	}()

	metricsInstance.SetWorkerCount(context.Background(), 1)
	defer func() {
		metricsInstance.SetWorkerCount(context.Background(), 0)
	}()
	w.Run()

	// Drain the flusher and close its dedicated pool AFTER the engine
	// has stopped so in-flight events are not lost.
	if flusherRegistry != nil {
		flusherRegistry.Shutdown()
	}
	if flusherDB != nil {
		flusherDB.Close()
	}

	// Wait for background workers to finish.
	bgDone := make(chan struct{})
	go func() {
		defer recoverBackgroundGoroutine(logger, workerID, "background-waiter")
		bgWg.Wait()
		close(bgDone)
	}()
	select {
	case <-bgDone:
		logger.InfoContext(context.Background(), "all background workers stopped", "worker_id", workerID)
	case <-time.After(30 * time.Second):
		logger.WarnContext(context.Background(), "timed out waiting for background workers after 30s", "worker_id", workerID)
	}
	logger.InfoContext(context.Background(), "shutdown complete", "worker_id", workerID)
}

// validateReclaimTimeout refuses a --reclaim-timeout that would reap runs from
// workers that are alive and heartbeating normally.
//
// REFUSED, NOT CLAMPED. Clamping would mean the operator asked for one recovery
// window and silently got another, and this flag exists precisely to stop the
// window being derived behind their back -- the same argument the rate limiter
// makes for refusing a cluster-wide limit it cannot honour (cleat#1581) rather
// than quietly serving a per-process one.
//
// A SEPARATE FUNCTION so it can be tested. Inline in main() the only way to
// exercise it is to run the binary, which is why the condition it replaced had
// no test. cleat#1717.
func validateReclaimTimeout(reclaim, heartbeat time.Duration) error {
	if reclaim <= 0 {
		return nil // derive from the heartbeat, as before
	}
	// This floor is minimumReclaimAfter(heartbeat) -- ONE function, shared
	// with reclaimWindow's default derivation and the regression tests that
	// pin the arithmetic, per cleat-review's third-round ask on cleat#2005:
	// state the invariant once and have startup and the tests both use it,
	// rather than restating the formula here and letting it drift the way
	// the previous `heartbeat + 2*dbCallDeadlineFor(heartbeat)` did. See
	// minimumReclaimAfter's doc for the derivation and the measured case
	// that raised it from 2*deadline to 3*deadline.
	if floor := minimumReclaimAfter(heartbeat); reclaim < floor {
		return fmt.Errorf(
			"--reclaim-timeout %v is below the minimum safe window for --heartbeat %v (%v).\n"+
				"A run is considered stale when it misses that window, so this would reclaim "+
				"runs from workers that are alive and checking in normally.\n"+
				"Raise --reclaim-timeout to at least %v, or lower --heartbeat.",
			reclaim, heartbeat, floor, floor)
	}
	return nil
}

// validateHeldReclaimAfter refuses a --held-reclaim-after below minimumHeldReclaimAfter(heartbeat): shorter than that, a worker whose heartbeat was merely late (one failed and
// retried call) would have its held runs reclaimed. 0 derives it and a negative value turns the fast path off; neither is checked. Refused, not clamped, for the reason
// validateReclaimTimeout gives.
func validateHeldReclaimAfter(held, heartbeat time.Duration) error {
	if held <= 0 {
		return nil
	}
	if floor := minimumHeldReclaimAfter(heartbeat); held < floor {
		return fmt.Errorf(
			"--held-reclaim-after %v is below the minimum safe window for --heartbeat %v (%v).\n"+
				"Raise --held-reclaim-after to at least %v, lower --heartbeat, or pass a negative value to turn the held-run fast path off.",
			held, heartbeat, floor, floor)
	}
	return nil
}

// flushRetryWindowAdvice returns what an operator should be told about a
// --flush-retry-window that outlasts the window in which this worker's runs stay
// its own, or "" when there is nothing to say.
//
// ADVICE RATHER THAN A REFUSAL, unlike validateReclaimTimeout, and the
// difference is that this configuration is merely usually pointless rather than
// always wrong. The reasoning: an outage long enough to need a long retry also
// stops the heartbeat loop's HeartbeatBatchFenced call, which writes to the
// same database, so every run in the fleet is past its stale window the
// moment the database returns. The reaper
// then reclaims them and the retry that finally succeeds loses its fence. A
// deployment running one worker has no other reaper and can legitimately want
// this, so it is not refused -- but nothing in the flag's own units says so, and
// an operator who sets 5m against a 10s reclaim window has almost certainly not
// realised the two are related.
func flushRetryWindowAdvice(flushWindow, reclaim, heartbeat time.Duration) string {
	if flushWindow <= 0 {
		return ""
	}
	window := reclaimWindow(reclaim, heartbeat)
	if flushWindow <= window {
		return ""
	}
	return fmt.Sprintf(
		"--flush-retry-window %v outlasts the reclaim window (%v): an outage that long also stops "+
			"this worker's heartbeat, so its runs become reclaimable as soon as the database returns "+
			"and a retry that succeeds after that loses its fence. Raise --reclaim-timeout to at least "+
			"%v to make the extra retrying reachable, or ignore this if nothing else reaps for this deployment.",
		flushWindow, window, flushWindow)
}

// applyEngineGlobalsFromFlags sets the engine's two package-level knobs from their flags: the WASM output buffer and the maximum string length. They have no
// option path (the engine reads them from package variables), so this is the only place a worker applies them. It is a function, called unconditionally from
// main, so that a test can run the same code main runs: until cleat#4212 these were two bare assignments in a function no test executes, which is how a
// 32 KiB override of the engine's 1 MiB survived unnoticed (cleat#4171).
func applyEngineGlobalsFromFlags() {
	engine.OutBufSize = uint32(*wasmOutputBufferSize)
	engine.MaxWasmStringLen = uint32(*wasmMaxStringLen)
}

// wasmtimeOptionsFromFlags is every option the worker builds its wasmtime backend with, taken from the flags.
//
// Bound wasmtime execution: epoch interruption (wall-clock, primary defense against a runaway workflow hanging the worker -- see IMPROVEMENT-PLAN.md 1.5)
// and StoreLimits (memory/table/instance ceilings), plus optional fuel-based instruction metering when --wasm-instruction-limit is set.
// The memory limit is the flag's value, or the engine's default (256 MiB) for 0: see wasmtimeMemoryLimitBytes.
//
// Each option below is observed by a test that builds a real backend from this function (cleat#4219), so deleting or hard-coding one turns a test red:
//
//	ExecutionTimeout       TestAWorkersBackendStopsASpinningGuestWithTheFlagsInstanceTimeout (the fence's error prints the configured duration; the stock 30s is not
//	                       run because it would hold the test 30s, and its value is compared with the engine's constant by every_engine_default_has_one_owner_test.go)
//	InstructionLimit       TestAWorkersBackendEndsALoopWithTheFuelErrorOnlyWhenItsInstructionLimitFlagIsSet
//	MemoryLimits           TestAStockWorkersBackendEnforcesA256MiBMemoryLimit (its 512 row is what catches a deleted option: the stock row alone cannot,
//	                       because the backend's own fallback is the same 256 MiB)
//	DeferBudget, Logger    TestAWorkersBackendBoundsAKilledGuestsDefersByItsDeferBudgetFlagAndLogsToTheWorkersLogger
//	ModuleCacheMaxEntries  TestAWorkersBackendKeepsNoMoreCompiledModulesThanItsCacheEntriesFlag
//	ModuleCacheMaxBytes    TestAWorkersBackendEvictsPastItsCacheMegabytesFlag
//
// The options componentPrecompileOptionFromFlags builds are covered by a_component_precompile_is_on_by_default_test.go; compileHeadroomOptionFromFlags had no
// test of its own when this was written, and is outside the seven this comment covers.
func wasmtimeOptionsFromFlags(logger *slog.Logger) []engine.WasmtimeOption {
	return append(append(componentPrecompileOptionFromFlags(logger), compileHeadroomOptionFromFlags(logger)...), []engine.WasmtimeOption{
		engine.WithWasmtimeExecutionTimeout(*wasmInstanceTimeout),
		engine.WithWasmtimeInstructionLimit(uint64(*wasmInstructionLimit)),
		engine.WithWasmtimeMemoryLimits(wasmtimeMemoryLimitBytes(*wasmMemoryMaxMB), 0, 0),
		engine.WithWasmtimeDeferBudget(*wasmDeferBudget),
		engine.WithWasmtimeModuleCacheMaxEntries(*wasmModuleCacheMaxEntries),
		engine.WithWasmtimeModuleCacheMaxBytes(int64(*wasmModuleCacheMaxMB) << 20),
		// Without this the backend writes to slog.Default(), and this worker's
		// configured handler never sees the one record that says whether a
		// KILLED workflow's defers ran. See WithWasmtimeLogger.
		engine.WithWasmtimeLogger(logger),
	}...)
}

// componentPrecompileOptionFromFlags compiles components in a child process unless --component-precompile=false (ON by default since 0.6.0). The child is THIS binary, found with
// os.Executable and resolved once, here, to an absolute path: never a PATH lookup, so it is guaranteed to be the same build and the same engine-config code. If the path cannot be resolved the
// feature is left off and says so; the worker compiles in-process, as it always did.
func componentPrecompileOptionFromFlags(logger *slog.Logger) []engine.WasmtimeOption {
	if !*componentPrecompile {
		return nil
	}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil || !filepath.IsAbs(exe) {
		logger.Warn("--component-precompile is on but the worker's own executable could not be resolved to an absolute path; compiling in-process", "error", err)
		return nil
	}
	if msg := oomGroupWarning(readOOMGroup()); msg != "" {
		logger.Warn(msg)
	}
	var total uint64
	if mi := NewMemoryMonitor(*memoryCheckInterval).Read(); mi.Source != "" {
		total = mi.TotalBytes
	}
	parallel, reason, err := resolvePrecompileParallel(*componentPrecompileParallel, total)
	if err != nil {
		logger.Warn("--component-precompile is on but its parallel setting is not usable; compiling in-process", "error", err)
		return nil
	}
	logger.Info("component and core module precompile in a child process is ON", "parallel_compilation", parallel, "why", reason, "child", exe)
	return []engine.WasmtimeOption{engine.WithWasmtimeComponentPrecompile(engine.ComponentPrecompile{
		Executable:          exe,
		Timeout:             *componentPrecompileTimeout,
		RefusalWindow:       *componentPrecompileRefusalWindow,
		MemoryLimitBytes:    total,
		ParallelCompilation: parallel,
	})}
}

// cgroupOOMGroupPath says whether an out-of-memory kill takes the whole cgroup (1) or one process (0).
const cgroupOOMGroupPath = "/sys/fs/cgroup/memory.oom.group"

func readOOMGroup() (string, error) {
	b, err := os.ReadFile(cgroupOOMGroupPath)
	return string(b), err
}

// oomGroupWarning is the warning --component-precompile owes when the container's out-of-memory kill is per-cgroup. The refusal path assumes the kernel kills the child and leaves the worker;
// under memory.oom.group=1 it kills every process in the cgroup, the worker included, so the child's death is not survivable and nothing in the worker can protect it. Measured on Docker, where the
// file reads 0 (cleat-review3 on #4398); that Kubernetes sets it to 1 by default on cgroup v2 (and that the kubelet's singleProcessOOMKill restores per-process kills) is from its documentation and
// was NOT measured here. An unreadable file (no cgroup v2, not Linux) says nothing: the caller gets "".
func oomGroupWarning(content string, readErr error) string {
	if readErr != nil || strings.TrimSpace(content) != "1" {
		return ""
	}
	return "--component-precompile is on, and this container's memory.oom.group is 1: an out-of-memory kill takes EVERY process in the cgroup, this worker included, so a killed " +
		"compile child is not survivable and the worker's refusal cannot protect it. The flag lowers the steady state only; the memory limit must hold the compile peak"
}

// precompileParallelFloorBytes is the memory limit under which the precompile child compiles with parallel_compilation off. Measured on one machine (cleat-77,
// component-compile-config-2026-11-23): the Python compile's high-water was +490 MiB parallel and +265 MiB not, so under 1 GiB the parallel peak plus the worker's
// baseline leaves little headroom. It is a default for a judgement, not a measured threshold; --component-precompile-parallel overrides it.
const precompileParallelFloorBytes = 1 << 30

// resolvePrecompileParallel turns --component-precompile-parallel into the child's setting and says why, so the log names the reason. totalBytes is the worker's memory limit as the
// memory monitor reads it (the cgroup limit, else the host's), 0 if it could not be read.
func resolvePrecompileParallel(mode string, totalBytes uint64) (parallel bool, why string, err error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "true":
		return true, "set by --component-precompile-parallel=true", nil
	case "false":
		return false, "set by --component-precompile-parallel=false", nil
	case "auto", "":
		switch {
		case totalBytes == 0:
			return true, "auto: the memory limit could not be read, so the default (parallel) applies", nil
		case totalBytes < precompileParallelFloorBytes:
			return false, fmt.Sprintf("auto: the memory limit is %d MiB, under 1 GiB, so the child compiles without parallelism to lower its peak", totalBytes>>20), nil
		default:
			return true, fmt.Sprintf("auto: the memory limit is %d MiB, at least 1 GiB", totalBytes>>20), nil
		}
	}
	return false, "", fmt.Errorf("--component-precompile-parallel=%q: want auto, true or false", mode)
}

// wasmtimeMemoryLimitBytes is the per-store memory limit to hand the wasmtime backend, in bytes: the flag's value, or the engine's own default
// for 0 (so what is logged and what is enforced are the same number, never an ambiguous 0).
//
// A stock worker passes the flag's default, which is engine.DefaultWasmtimeMemoryLimitBytes (256 MiB, cleat#4171). This used to pass
// a limit only when the flag was explicitly SET, because the flag's old default (32) was not a decision and passing it would have pinned
// a C# guest to 32 MiB, under the 52 MiB it needs to start; the engine raised the default for C# through a per-language floor. The
// default is now above every runtime's minimum, so the floor and the gate were both removed.
func wasmtimeMemoryLimitBytes(mb int) int64 {
	if mb > 0 {
		return int64(mb) * 1024 * 1024
	}
	return engine.DefaultWasmtimeMemoryLimitBytes
}
