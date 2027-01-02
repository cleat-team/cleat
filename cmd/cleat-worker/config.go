package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"

	"github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/cleat-team/cleat/migration"
)

// Config holds structured configuration for the cleat worker.
type Config struct {
	DBURL               string
	Concurrency         int
	HeartbeatInterval   time.Duration
	PollInterval        time.Duration
	APIAddr             string
	TaskQueues          []string
	CompactionThreshold int
	CompactionInterval  time.Duration
	ShardsFile          string
	PluginConfigFile    string
	RequireAuth         bool
	RequireSignalAuth   bool
	MaxBodySize         int64
	MaxAttempts         int
	WASMCacheMaxEntries int
	WASMCacheMaxBytes   int64
	RedactPatternsFile  string
	DBMaxOpenConns      int
	DBMaxIdleConns      int
	LogLevel            string
	LogFormat           string
	OTelEndpoint        string
	OTelDisabled        bool
}

// Package-level flag variables used across the worker.
var (
	dbURL = flag.String("db", "", "Database connection URL (required). For Postgres: postgres://... For MySQL: user:pass@tcp(host:port)/dbname?parseTime=true For MSSQL: sqlserver://user:pass@host:port?database=dbname")

	// migrateDBURL exists so that --db can be an unprivileged role.
	//
	// The role cleat should run as (cleat_app) owns
	// nothing and has no DDL rights -- that is what makes it subject to
	// row-level security, and RLS is the only tenant isolation the plain workflow
	// listings and counts have. But migrations obviously do need
	// DDL rights, and workers run them at boot. Two DSNs is the way out:
	// privileged for the schema, unprivileged for everything after.
	//
	// Defaults to --db, so a deployment that has not been split keeps working
	// exactly as before.
	migrateDBURL = flag.String("migrate-db", "",
		"Database URL used only for schema migrations, which need DDL rights (default: --db). "+
			"Set this when --db is an unprivileged role such as cleat_app.")

	tenantRoleProvisionDBFile = flag.String("tenant-role-provision-db-file", "",
		"Path to a file containing a privileged PostgreSQL URL for role-mode HTTP tenant creation. "+
			"Requires the admin API and the same database as --db. No fallback.")

	// rlsCheck decides what happens when the runtime connection turns out not
	// to be subject to row-level security.
	// "when --require-auth is set" was the old wording here too, and it reads
	// as "if you pass the flag" -- which made the warning arm look like the
	// default. --require-auth defaults TRUE, so the refusing arm is what a
	// worker takes unless someone opts out. See the note on requireAuth below.
	rlsCheck = flag.String("rls-check", "auto",
		"Row-level security enforcement check on startup. \"auto\" (the default) REFUSES "+
			"to start on a connection that bypasses RLS, because --require-auth defaults "+
			"true; it only warns if --require-auth=false. \"require\" always refuses, "+
			"\"off\" skips the warning. Whatever it says, a connection that bypasses RLS "+
			"and would serve more than one tenant (more than one row in admin.tenants, suspended "+
			"ones counted) refuses to start, and POST /api/admin/tenants will not create a second "+
			"tenant on one (cleat#3772). PostgreSQL only.")
	driver      = flag.String("driver", "postgres", "Database driver: postgres, mysql, or mssql")
	concurrency = flag.Int("concurrency", 10, "Max workflow executions running at once. A run held on the worker through a wait (--resident-max-runs) does not count; when its wait ends it waits for a free slot before it runs again (cleat#4684)")
	// 200 is twenty workers' worth at the default --concurrency of 10, per
	// tick, and the reaper ticks at most every 10s -- so an ordinary failure
	// (one worker, or several) is reclaimed in a single tick and never
	// notices this. It binds only when the stale set is far larger than any
	// plausible number of simultaneous worker deaths, which is the signature
	// of a stall rather than of workers dying. cleat#1320.
	maxReclaimPerTick = flag.Int("max-reclaim-per-tick", 200,
		"Max stale instances the reaper reclaims per tick, PER TENANT STORE: the worker's own tenant and each other tenant are counted separately, so the worst case is (1 + other tenants) x this per tick (0 = unbounded; see --help for why bounding matters)")
	maxQueued         = flag.Int("max-queued", 0, "Max queued (ready and due to be claimed) workflows before rejecting new starts (0 = unlimited)")
	shutdownGrace     = flag.Duration("shutdown-grace", 20*time.Second, "How long SIGTERM/SIGINT waits for in-flight runs to finish before the worker cancels them. During the wait the worker stops claiming, keeps heartbeating, and reports /readyz 503 (draining); a run that ends in time is finalized normally, and any run cut off at the end is RELEASED for another worker to replay (at-least-once), never recorded as failed (cleat#2285). Keep it below the orchestrator's kill deadline (the chart sets terminationGracePeriodSeconds above it); a second signal cancels immediately.")
	heartbeatInterval = flag.Duration("heartbeat", 5*time.Second, "How often a worker proves it is alive. This ALSO sets two expiry windows unless --reclaim-timeout overrides the first: a run is reclaimable after heartbeat + a 30s tolerated-stall margin + 2x the database-call deadline + a fixed SQL Server reconnect allowance + the retry interval + 1s of slack (about 47s at the default -- raised from ~14.5s, cleat#3258, to actually cover a real multi-second database-network stall rather than only one up to one heartbeat interval long), and a worker's membership lease expires on a related shape. Raising --heartbeat to survive a longer database outage therefore also delays how quickly a genuinely dead worker's runs are picked up -- use --reclaim-timeout to separate those. It must stay below 150s: past that a stalled worker can be invisible to a secret writer and not know it (cleat#2167), so the worker refuses to start.")
	reclaimTimeout    = flag.Duration("reclaim-timeout", 0, "How long a run may go without a heartbeat before another worker may claim it. 0 (the default) derives it from --heartbeat (about 47s at the 5s default; see --heartbeat's own help for the formula), which is the historical behaviour and changes nothing. Set it to decouple the two: the heartbeat is how often a live worker checks in, this is how long a DEAD one's work stays stranded, and a database outage stops the heartbeat without the worker being dead. Sizing it to a failover window (tens of seconds for streaming replication, longer for managed Multi-AZ) buys outage tolerance at the cost of that much extra delay before a crashed worker's runs are recovered. Refused if below the derived default for the current --heartbeat, which would reap runs whose workers are heartbeating normally. Does NOT move the worker-membership lease, which is a different question -- which workers exist, for shard distribution -- and still follows --heartbeat.")
	pollInterval      = flag.Duration("poll", 500*time.Millisecond, "Poll interval when no work. Also how often a run held through a store-driven wait (a signal or a promise; --resident-max-runs) checks the store, which is what bounds how long a signal, or a promise settlement, can wait on a held run")
	idlePassPeriod    = flag.Duration("idle-pass-period", 30*time.Second, "How long an idle worker that claims across tenants sleeps after a completed empty pass over every tenant it claims for (its own tenant included, and a deployment with one tenant too). A pass that is not finished goes straight on to the next --claim-tenants-per-tick tenants with no sleep unless --idle-pass-chunk-gap is set. The first five completed empty passes sleep 1x..5x --poll; from the sixth on the sleep is this period. 0 restores the per-tick backoff (up to 6x --poll). A negative value stops the worker at startup. A period at or below --poll makes an idle worker sweep every tenant almost continuously. --idle-pass-period applies to PostgreSQL and SQL Server. It has no effect on MySQL, which is single-tenant and claims only its own tenant. The cost: on SQL Server, and on PostgreSQL when its NOTIFY listener is down or disabled, a new run in an idle tenant waits up to one period (cleat#3552)")
	notifyChannel     = flag.String("notify-channel", "cleat_dispatch", "PostgreSQL NOTIFY channel for dispatch wake-up (empty disables)")
	apiAddr           = flag.String("api-addr", "", "HTTP API listen address (e.g., :8080)")
	// Off by default (empty) -- cleat#2345. A browser-based caller holding a
	// tenant API key is a deployment choice with real risk (the key is
	// readable by any script on that origin); the recommended default is
	// the same-origin proxy pattern (#2344), not a CORS allowlist. See
	// docs/reference/worker-config.md's note on this flag before enabling
	// it. Comma-separated, exact origins only -- never "*" -- see
	// newCORSMiddleware's own doc comment (cors.go) for why that is
	// enforced by construction rather than validated here.
	corsAllowedOrigins = flag.String("cors-allowed-origins", "", "Comma-separated list of exact origins (e.g. https://app.example.com) allowed to make cross-origin requests to this worker's HTTP API. Empty (default) disables CORS entirely -- no preflight handling, no Access-Control-* response headers. Never \"*\"; origins are matched by exact string equality. See docs/reference/worker-config.md before enabling this on a deployment that is not behind the recommended same-origin proxy (#2344)")
	pprofAddr          = flag.String("pprof-addr", "", "Go pprof HTTP listen address (e.g., :6060)")
	// workerServiceName names a headless Kubernetes Service (clusterIP: None)
	// that selects this worker's pods, matching the pod spec's own
	// spec.subdomain (see charts/cleat/templates/{service,deployment}.yaml).
	// When set, the worker publishes <hostname>.<this> in its membership
	// registration (engine.WorkerRegistration.Address) as a DNS name another
	// worker can reach it at -- cleat#2196's reaper-to-worker veto channel,
	// per the owner's decision (headless Service + DNS, not a captured pod
	// IP). Empty (the default, and the right value outside Kubernetes, or
	// inside it without this chart's headless Service) means "this worker's
	// address is not known to be resolvable", and nothing currently reads
	// the address this populates -- that is cleat#2196's step 4, not yet
	// built. See podAddress in connection_share.go.
	workerServiceName = flag.String("worker-service-name", "", "Headless Kubernetes Service name selecting this worker's pods, for DNS-based worker-to-worker addressing (empty disables; see cleat#2196)")
	// Shaped exactly like --pprof-addr: its own opt-in address, empty by
	// default, never reachable from the ordinary API port or from ingress.
	// Serves /internal/holds (cleat#2196's reaper-to-worker veto channel) --
	// a reaper asks the worker named in a stale row's assigned_to whether it
	// still holds that run before reclaiming it. Needs --worker-service-name
	// set (step 2, cleat#2196) to be dialable by name at all; set without it,
	// the listener still starts, it is just unreachable by anything that
	// doesn't already know this pod's IP.
	//
	// Authenticated by CLEAT_INTERNAL_AUTH_KEY (env, never a flag -- a flag
	// value is visible in `ps`), a single shared secret every worker in the
	// deployment is given the same value of. Deliberately NOT cleat#2169's
	// future operator credential: that is a per-caller identity for
	// cross-tenant HTTP admin routes, a different and larger problem this
	// does not try to solve. This is narrower and interim -- symmetric
	// (every worker is both a caller and a callee), tenant-blind (a hold
	// query names a run and a generation, nothing about a tenant), and
	// meant to be retired once cleat#2169 lands, not extended.
	internalAddr        = flag.String("internal-addr", "", "Worker-to-worker internal HTTP listen address (e.g., :7070). Serves /internal/holds for cleat#2196's reaper veto channel. Empty disables it (default). Requires CLEAT_INTERNAL_AUTH_KEY to be set, and is refused otherwise.")
	taskQueuesStr       = flag.String("task-queue", "default", "Comma-separated task queues to poll (e.g. \"default,gpu,high-memory\")")
	compactionThreshold = flag.Int("compaction-threshold", 100, "Number of events before history compaction triggers")
	compactionInterval  = flag.Duration("compaction-interval", 5*time.Minute, "Interval between compaction checks")
	retentionInterval   = flag.Duration("retention-interval", 24*time.Hour, "Interval between retention sweeps")
	// cleat#2264: a database restored from an older backup, or rolled back, while
	// workers are already running leaves /readyz answering 200 against a schema the
	// binary does not expect -- the startup check (cleat#2117) only runs once, at
	// boot. 5 minutes matches compactionInterval's scale: cheap enough to run
	// unconditionally, frequent enough that a bad restore is noticed well before an
	// operator would otherwise find out from a query failing on a missing column.
	schemaCheckInterval = flag.Duration("schema-check-interval", 5*time.Minute, "Interval between runtime schema-version checks feeding /readyz's schema_behind reason (cleat#2264)")
	// SEPARATE FROM THE REAPER'S STALE TIMEOUT ON PURPOSE, though they start
	// from the same idea. The reaper asks "has this run missed enough
	// heartbeats that I should take it back", and answers in seconds because
	// reclaiming early is cheap. This asks "has a run been wedged long enough
	// that a human should look", and a human paged every ten seconds stops
	// reading the page. cleat_workflows_stuck has always been described as
	// "stalled beyond the configured stall threshold" and nothing configured
	// it; this is that threshold. cleat#1317.
	stallThreshold = flag.Duration("stall-threshold", 5*time.Minute,
		"How long a running workflow may go without progress before it counts toward cleat_workflows_stuck. "+
			"Independent of the reaper's reclaim timeout, which is --reclaim-timeout or, unset, a multiple of --heartbeat: this one "+
			"is an alerting threshold, not a recovery one.")
	// The window for cleat_concurrency_keys_expiring_soon. Deliberately its own
	// flag rather than a multiple of the sweep interval: it answers "how much
	// does the key sweep still owe", and tying it to how often we LOOK would
	// make the number move when the observer changed rather than when the
	// system did. cleat#1317.
	keyExpiryWindow = flag.Duration("concurrency-key-expiry-window", 5*time.Minute,
		"How far ahead cleat_concurrency_keys_expiring_soon looks. A key inside this window "+
			"is one the sweep owes shortly; a rising count is the leading indicator of a sweep "+
			"falling behind.")
	metricsSweepInterval = flag.Duration("metrics-sweep-interval", 60*time.Second,
		"Interval between database sweeps that publish the gauges nothing else feeds: stuck workflows, "+
			"event-history size and row count, and active concurrency keys. 0 disables the sweep.")
	shardsFile            = flag.String("shards-file", "", "Path to shards JSON config for multi-shard operation")
	pluginConfigFile      = flag.String("plugin-config", "", "path to plugin config JSON file")
	memorySoftLimit       = flag.Float64("memory-soft-limit", 0.80, "Memory soft limit fraction 0.0-1.0 (scale concurrency down toward 1; it claims nothing only at --memory-hard-limit)")
	memoryHardLimit       = flag.Float64("memory-hard-limit", 0.95, "Memory hard limit fraction 0.0-1.0 (reject API workflows and claim nothing)")
	memoryCheckInterval   = flag.Duration("memory-check-interval", 2*time.Second, "Interval between memory readings")
	memorySampleRetention = flag.Int("memory-sample-retention", 1000, "Max samples per workflow definition")

	// Residency (cleat#4162): hold a run on this worker through a wait that is due soon, instead of suspending it and replaying it later. ON by default
	// (--resident-max-runs is 8; 0 turns it off), and a refusal is always the safe answer: the wait suspends exactly as it always has. The measurements behind the
	// defaults are in docs/design/resident-suspended-runs.md; they are for MINIMAL guests and the multiplier, floor and cap are not measured at all
	// (tuning them on real workflows is cleat#4187), so the defaults are deliberately conservative.
	residentMaxRuns          = flag.Int("resident-max-runs", 1024, "ON by default since 0.6.0 (cleat#4162); 0 turns it off. The most runs held at once, a CEILING on the count: the memory budget (--resident-memory-percent) is what normally limits it, and 1024 is the largest count the scheduler was measured at (1053 threads for 1024 parked Go instances), which a share of a large worker is otherwise unbounded above (cleat#4377). It was 8, a conservative guess, until then. Tuning it on real workflows is cleat#4187. IF A WORKER DIES WHILE IT HOLDS RUNS, THEIR WAKES ARE DELAYED until the runs are reclaimed: measured with a real kill at the defaults and no shortened lease (PostgreSQL, three runs, an 8 s sleep between two effects) the second effect came 49 to 50 s after the first without the held-run fast path (as in 0.6.0), against 9.2 to 9.5 s with residency off (cleat-review3, in the test harness, on one loaded machine), and about 19 to 20 s with the fast path, --held-reclaim-after (cleat#4275); a held run is still assigned to the dead worker until the reaper takes it, which the fast path does at that shorter window. Every effect still happens exactly once. Most runs this worker holds in memory through a wait that is due soon, instead of suspending them. 0 turns residency off. A held run keeps its instance and one OS thread, so keep this small. Only Go, Python and C# guests are held (not Java, Rust or JavaScript), and only durable sleeps, signal waits (await_signals) and promise waits (await_promise) so far. A store-driven wait is held only if its own timeout is within the window, so at the defaults only short request/reply waits (timeouts up to about 10s) are held and long approval waits are NOT, by design: polling those to save one replay would cost more than it saves. A held store-driven wait checks the store every --poll, and on PostgreSQL the worker's --notify-channel listener also makes every held wait recheck at once on each NOTIFY (a delivery or a promise RESOLUTION sends one; a rejection does not, because RejectPromise sends no NOTIFY, so it reaches a held run at its next --poll like every settlement on MySQL and SQL Server; that channel carries every dispatch wake-up, so each hold is limited to one such recheck per 50ms), so a signal, or a resolved promise, reaches a held run in milliseconds there and within one --poll on MySQL and SQL Server, which have no NOTIFY. A held run's wall-clock limits (--wasm-wall-clock-ceiling, --max-workflow-duration) and its execution fence (--wasm-instance-timeout) are PAUSED for the hold and START AGAIN when it ends, exactly as a suspended run's next segment gets fresh ones: the work after the wake has a full segment, and the held time is charged to none of them. A held run is sent back, and not resumed, when its wait ends and the store no longer has it assigned to this worker (terminated, cancelled or reclaimed while it was held), or when that cannot be established: it checks before it goes back to the guest, because the heartbeat that would otherwise tell it can be up to --heartbeat late, and a run that wakes first could act after it was terminated. Not held: a wait whose limit has already ended, or one due within 100 ms of a deadline that cannot be paused (a caller's own context), which suspends as it always did. Every --resident-* flag is validated at boot even when this is 0: a value that cannot work stops the worker.")
	residentMemoryBudgetMB   = flag.Int("resident-memory-budget-mb", 0, "Memory in MB the held runs may add up to, charged per held run: a Go core module is charged the linear memory it measured at its wait plus 1 MiB (cleat#4426; about 4.75 MiB for an idle guest), and a component, or a wait that carries no size, a per-language table figure (Python 11 MiB, C# 34 MiB, Go 24 MiB: each the figure measured after a guest had allocated and dropped 256 MiB in 4 MiB chunks, plus 1 MiB for Python and C#, rounded up, based on Python builds with dense data segments (cleat#4387) and C# builds with 8 MiB GC segments and GCConserveMemory=9 (cleat#4440)). Older or opted-out components can cost more at the same charge. The table figures are the cost of the runtime and NOT of what a guest allocates before it blocks, which adds roughly one for one; a Go core module's measured charge is different, because the linear memory it grew before the wait is in the size that is read. Neither includes the compiled component, which the worker's code cache holds whether or not anything is held (--memory-soft-limit guards that). A held run never outlives its code's cache entry: when the cache evicts a module or component, every held run of it is sent back. Java, Rust and JavaScript are not held. 0 (the default) = derive it: --resident-memory-percent of the worker's memory (see that flag); a value above 0 here overrides the percentage. It is a derived bound, NOT unlimited, and not a cap on what real guests allocate. --memory-soft-limit is a second guard: nothing is held while the worker is over it.")
	residentMemoryPercent    = flag.Float64("resident-memory-percent", 20, "The share, in percent, of this worker's memory that held runs may be charged, computed ONCE at start-up and logged with where the memory figure came from (cleat#4377). The memory is the cgroup limit when there is one (cgroup v2 memory.max, or cgroup v1 memory.limit_in_bytes when that is a real limit), else the host's PHYSICAL memory with a warning (/proc/meminfo, or hw.memsize on macOS): on a host shared with other workloads that can be most of what they need, so set a container limit or lower this. It is the LIMIT and not what is free now, so the budget does not shrink as running runs grow; --memory-soft-limit is what reacts to real pressure. If neither can be read the budget falls back to 8 runs of the dearest language and a warning is logged. 20 leaves room under --memory-soft-limit (80%) for the worker's own baseline, which for a component is several hundred MB, and for the runs that are executing, each of which may use up to the per-store limit. 0 turns residency off. Overridden by --resident-memory-budget-mb when that is above 0. A Go core module's charge is READ from its linear memory at the wait (a module with more than one memory keeps the table figure); the 1 MiB for its store and session is an allowance, and a component's charge is an ESTIMATE by language, so a component that allocates more than its charge is caught by --memory-soft-limit and not by this.")
	heldReclaimAfter         = flag.Duration("held-reclaim-after", 0, "How long a HELD run (cleat#4162, --resident-max-runs) may go without a heartbeat before another worker may claim it, which is shorter than --reclaim-timeout because a held run is not executing: its wake is guarded by a fenced claim check, so a falsely reclaimed one costs a replay and not a repeated effect (cleat#4275). 0 (the default) derives it as the reclaim window without its database-stall allowance, about 17s at the default heartbeat; a negative value turns the fast path off, so a held run is reclaimed at --reclaim-timeout like any other. Refused below that derived floor, and ignored (no fast path) when it is not shorter than the reclaim window. The reaper still waits out the full reclaim window after any database trouble of its own, so a database stall does not reclaim every held run at once.")
	residentWindowFloor      = flag.Duration("resident-window-floor", 10*time.Second, "The shortest a run may be held for: a wait due within this is always eligible. UNMEASURED: a starting point.")
	residentWindowCap        = flag.Duration("resident-window-cap", 5*time.Minute, "The longest a run may be held for: a wait due later than this is never held. Also bounded by --wasm-wall-clock-ceiling. UNMEASURED: a starting point.")
	residentReplayMultiplier = flag.Float64("resident-replay-multiplier", 10, "A wait is held if it is due within this many times the estimated cost of replaying the run, clamped to the floor and cap. UNMEASURED: a starting point; with the default per-event cost of 0 the window is the floor for every run.")
	residentReplayFixed      = flag.Duration("resident-replay-fixed", 500*time.Millisecond, "The fixed part of the estimated cost of replaying a run (measured 0.44 to 0.67 s per claim for a minimal guest).")
	residentReplayPerEvent   = flag.Duration("resident-replay-per-event", 0, "The per-recorded-event part of the estimated cost of replaying a run. UNMEASURED, so 0: until it is measured the window does not grow with a run's history.")
	// The help text used to read "(default: true when --api-addr is set)",
	// which describes when auth is APPLIED and reads as a condition on the
	// DEFAULT. It is not one: the value is true whether or not an API is
	// served, and main.go reads that value -- with no --api-addr condition --
	// to decide what -rls-check=auto does. So a worker on a connection that
	// bypasses row-level security REFUSES TO START by default, and the old
	// wording made that look like a warning. It took two sessions and three
	// documents down the wrong path before anyone ran `cleat-worker -h`.
	// cleat#1180, cleat#1204.
	requireAuth = flag.Bool("require-auth", true,
		"Require API key authentication on --api-addr. Also selects the refusing arm "+
			"of -rls-check=auto, whether or not --api-addr is set")
	// Defaults to false. Originally because nothing in the product could write
	// workflow_instances.allowed_signals, so defaulting it on denied every
	// cross-workflow, plugin and external signal on a deployment that had never
	// opted into anything, with no supported way to permit one.
	//
	// That half is fixed -- WorkflowStore.SetAllowedSignalCallers and
	// PUT /api/workflows/:id/allowed-signals exist as of 2026-09-02 -- and the
	// default still stays off, for a reason that outlives it: a workflow starts
	// with an empty list and nothing sets one at start time, so turning this on
	// denies every signal until an operator makes a second call per workflow.
	// It is a per-deployment decision, not yet a safe default.
	// IMPROVEMENT-PLAN 3.15.
	// OFF BY DEFAULT, and it has to be: every existing deployment has zero rows
	// in tenant_domains, so defaulting this on would refuse every
	// authenticated request everywhere. But an opt-in security control is
	// cleat#1581's problem again -- an unconfigured default is
	// indistinguishable from a missing feature -- so when it IS on and no
	// domain is configured, the worker refuses to start rather than refusing
	// every request at runtime. See checkHostBindingConfigured.
	requireHostMatch = flag.Bool("require-host-match", false,
		"Refuse a request whose Host header does not belong to the authenticated tenant, "+
			"per the tenant_domains table (cleat#1568). Per-tenant URLs are not safe without "+
			"it: otherwise one tenant's API key works against another tenant's hostname. "+
			"The worker REFUSES TO START with this set and no domains configured, because "+
			"that configuration refuses every authenticated request.")

	requireSignalAuth = flag.Bool("require-signal-auth", false, "Require signal authorization: checks caller identity against target's allowed_signals (set it with PUT /api/workflows/{id}/allowed-signals). Off by default: workflows start with an empty list, so enabling this denies every signal until callers are granted")
	generateAPIKeyFor = flag.String("generate-api-key", "", "Generate a new API key for the given tenant UUID and exit")
	// --api-key-file exists because a worker with no key printed an auto-generated
	// one into its log, so a compose stack had to mint a key before the worker
	// started and every app grepped the log for it (cleat#4549). The worker owns
	// the file instead: it reads it when it exists, creates it mode 0600 when it
	// does not, and never prints the value.
	//
	// The key belongs to the worker's OWN tenant, which is the default tenant --
	// there is no --tenant-id. Creating it needs a worker that serves an
	// authenticated API: --api-addr (no default) and --require-auth (on by
	// default), because the key exists to authenticate that API.
	apiKeyFile = flag.String("api-key-file", "",
		"Path to the tenant API key: read when the file exists, created mode 0600 when it does not, "+
			"and never printed. A file readable by group or other is refused at startup. "+
			"Applies to the worker's own (default) tenant and needs --api-addr.")
	// --create-tenant is the other half of --generate-api-key, which mints a key
	// for a tenant UUID it does not create. admin.tenant_api_keys.tenant_id
	// REFERENCES admin.tenants(tenant_id), so minting against an id that does not
	// exist fails on the foreign key -- and until this flag there was no command
	// that made one. A test harness wanting a second tenant had to INSERT INTO
	// admin.tenants directly, which puts raw SQL underneath the assertions that
	// exist to test tenant isolation (cleat#1114).
	//
	// PostgreSQL and SQL Server; MySQL is refused, and loudly. MySQL is
	// single-tenant by decision, so auth.CreateTenant gives it no statement, and
	// this flag surfaces that refusal verbatim. It used to refuse SQL Server too,
	// for a reason that was only the statement shape: it asked the database for
	// the new id with RETURNING, which SQL Server spells OUTPUT. The id is now
	// made in Go (cleat#3552).
	createTenantNamed = flag.String("create-tenant", "", "Create a tenant with the given name, print its UUID, and exit (PostgreSQL and SQL Server; MySQL is single-tenant). Requires --org")

	// cleat#1898. admin.tenants.org_id is NOT NULL and immutable once set, so
	// --create-tenant needs an org to put the new tenant under -- there is no
	// implicit default here, matching the schema: the operator names the org
	// explicitly, the same way they name the tenant.
	//
	// --create-org is the other half, mirroring --create-tenant exactly:
	// admin.orgs has to have a row before anything can reference it, and
	// until this flag there was no command that made one.
	createOrgNamed = flag.String("create-org", "", "Create an org with the given name, print its UUID, and exit (PostgreSQL and SQL Server; MySQL is single-tenant)")
	tenantOrgID    = flag.String("org", "", "Org UUID for --create-tenant (required). Create one first with --create-org")

	// Migration.Down finally has a caller. cleat#1290.
	//
	// A one-shot administrative flag, like --create-tenant above and
	// --generate-api-key below, and for the same reason: cleat-worker is the
	// only binary that links the plugin registry, so it is the only one that
	// can read a plugin's Down SQL. `cleat plugin uninstall` deprecates a
	// version and never touches tables, which its own help text says.
	//
	// --dry-run FIRST in the usage text on purpose: this executes SQL that
	// plugin authors wrote to drop their own tables, and nothing in cleat has
	// ever run it before.
	uninstallPlugin = flag.String("uninstall-plugin", "",
		"Reverse a plugin's applied migrations by running its Down SQL, newest first, and "+
			"exit. Refuses rather than partly reversing if an applied version declares no "+
			"Down, or if another loaded plugin declares one of the same tables. Pair with "+
			"--uninstall-dry-run first.")
	uninstallDryRun = flag.Bool("uninstall-dry-run", false,
		"With --uninstall-plugin, report what would be reversed and exit without executing "+
			"any Down SQL.")
	createTenantDisplayName = flag.String("tenant-display-name", "", "Display name for --create-tenant (defaults to the name)")
	maxBodySize             = flag.Int64("max-body-size", 1048576, "Maximum request body size in bytes (default 1 MiB)")
	maxDefinitionBodySize   = flag.Int64("max-definition-body-size", definitionMaxBodySize, "Maximum request body size in bytes for POST /api/definitions, "+
		"which carries a whole workflow component as base64 inside JSON (about a third larger than the component). Separate from --max-body-size. "+
		"A Python component is about 19.5 MB, so it is about 26 MB on the wire (default 64 MiB)")
	pluginMaxBodySize = flag.Int64("plugin-max-body-size", 1048576, "Maximum request body size in bytes for plugin HTTP routes, unless a route "+
		"declares a larger ceiling of its own (e.g. blobstore's PUT, sized by max_blob_size). Separate from --max-body-size, which "+
		"bounds only the core API. cleat#2232 (default 1 MiB)")
	maxPriorityMagnitude = flag.Int("max-priority-magnitude", engine.DefaultMaxPriorityMagnitude,
		"Bound on a caller-supplied workflow `priority`, in either direction: a start request outside "+
			"-N..N is refused with 400. SYMMETRIC because a negative priority is a supported way to put "+
			"work ahead of the default 0 without renumbering (cleat#1051), so a floor of zero would remove "+
			"a feature rather than close a hole. The hole is that the column is a bare INTEGER ordered "+
			"`priority ASC`, so under --claim-across-tenants an unbounded value takes the front of EVERY "+
			"tenant's queue. 0 disables the bound and restores the full int32 range.")
	httpReadTimeout         = flag.Duration("http-read-timeout", 30*time.Second, "HTTP read timeout")
	httpWriteTimeout        = flag.Duration("http-write-timeout", 60*time.Second, "HTTP write timeout")
	httpIdleTimeout         = flag.Duration("http-idle-timeout", 120*time.Second, "HTTP idle timeout")
	tenantResolver          = flag.String("tenant-resolver", "single-tenant", "Tenant resolution mode: 'single-tenant' (default), 'header:<name>' (header-based), 'api-key' (from API key)")
	rateLimit               = flag.Float64("rate-limit", 100, "Requests/second/IP rate limit (only when --api-addr is set)")
	rateLimitBurst          = flag.Int("rate-limit-burst", 200, "Rate limit burst size")
	rateLimitPerTenant      = flag.Float64("rate-limit-per-tenant", 0, "Requests/second per tenant (0 = disabled; requires --require-auth)")
	rateLimitPerTenantBurst = flag.Int("rate-limit-per-tenant-burst", 0, "Burst size for per-tenant rate limit")
	maxRetries              = flag.Int("max-retries", engine.MaxRetryAttempts, "Maximum retry attempts for DurableCallWithRetry")
	// WHAT THIS FLAG ACTUALLY DOES: it clears compaction state, AND -- for
	// 'failed' workflows specifically -- deletes event_history.
	//
	// THIS COMMENT USED TO SAY THE EVENT ARM "CANNOT MATCH ANYTHING"
	// (cleat#1016), reasoning that finalize_workflow_status already purges a
	// terminal workflow's events by the time this sweep looks. That is true
	// for 'done' -- CompleteWorkflow calls finalize_workflow_status, which
	// purges immediately -- and WRONG for 'failed': store.FailWorkflow is the
	// path a real failure takes, and it purges no event_history. So on any
	// deployment that fails workflows, this flag's event arm is not a no-op;
	// it is what removes their history, --retention-days days later. See
	// PostgresStore.DeleteExpiredEvents's doc comment in engine/db.go for the
	// full correction (cleat#2038).
	//
	// AND THE PART AN OPERATOR WILL GET WRONG: this flag does NOT bound
	// event_history for 'terminated' or 'dead_lettered' runs. The arm does not
	// select them, and neither TerminateWorkflow nor MoveToDeadLetterQueue calls
	// finalize_workflow_status -- so their events are deleted only when the
	// workflow row itself is swept, by --completed-workflow-retention-days or
	// --dead-letter-retention-days, both of which default to 0 (off).
	//
	// So on default settings the events of every terminated and dead-lettered
	// run are retained indefinitely, while 'done' and 'failed' events are
	// bounded by this flag (redundantly, for 'done').
	retentionDays                  = flag.Int("retention-days", 30, "Days after which the compaction state of completed/failed workflows is cleared, and a failed workflow's event history is deleted (0 disables). A done workflow's event history is already gone by the time this runs, at finalize -- this arm only does first-hand work for 'failed'. Events of 'terminated' and 'dead_lettered' runs are bounded only by --completed-workflow-retention-days and --dead-letter-retention-days, both off by default. See cleat#1016, cleat#2038.")
	completedWorkflowRetentionDays = flag.Int("completed-workflow-retention-days", 0, "Days to retain workflow_instances rows for terminal workflows (done/failed/terminated/cancelled) before permanently deleting them, along with any remaining event_history. 0 (default) disables this -- unlike --retention-days, this deletes the workflow record itself (status, result, error, def_name), not just its step-by-step history, so it is opt-in rather than on by default. dead_lettered workflows are never touched by this flag.")
	// VERSION GC. Three flags: one switch and two policy knobs. cleat#1315.
	//
	// --version-gc-interval is the switch and defaults to 0 (off), for the same
	// reason --completed-workflow-retention-days does: GC permanently deletes
	// workflow DEFINITIONS, and an in-flight instance whose version is gone
	// cannot find its WASM binary to replay against. That is a materially more
	// destructive thing to ship silently-on than clearing compaction state.
	//
	// Until this flag existed, GC ran only when a person invoked it --
	// `cleatctl versions gc` or POST /api/versions/gc -- and its policy was
	// engine.DefaultGCOptions(), compiled in and unreachable from either
	// surface. So an operator could neither schedule it nor tune it, and
	// docs/troubleshooting.md told them to adjust a retention policy with two
	// flags that did not exist.
	versionGCInterval = flag.Duration("version-gc-interval", 0,
		"Interval between automatic workflow-version garbage collection sweeps. "+
			"0 (default) disables the sweep entirely -- GC then runs only when invoked "+
			"through 'cleatctl versions gc' or POST /api/versions/gc. Opt-in because GC "+
			"deletes workflow definitions permanently, and an in-flight instance whose "+
			"version has been collected cannot replay.")
	versionGCMinVersions = flag.Int("version-gc-min-versions", engine.DefaultMinVersionsToKeep,
		"Minimum number of recent versions to retain per workflow during GC, regardless "+
			"of age or activity. Applies to the scheduled sweep; 'cleatctl versions gc' and "+
			"POST /api/versions/gc take their own overrides.")
	versionGCMaxAge = flag.Duration("version-gc-max-age", engine.DefaultMaxVersionAge,
		"Maximum age of a DEPRECATED version before it becomes eligible for GC. A version "+
			"that is not deprecated is never collected whatever its age.")

	deadLetterRetentionDays   = flag.Int("dead-letter-retention-days", 0, "Days to retain dead-lettered workflow_instances rows before permanently deleting them, along with their event_history, signals and promises. 0 (default) disables this. Separate from --completed-workflow-retention-days, which never touches dead-lettered workflows: a dead-lettered run is the one an operator most wants to inspect afterwards, so it has its own lifecycle and its own knob rather than being swept up with completed work.")
	wasmCacheMaxEntries       = flag.Int("wasm-cache-max-entries", 100, "Max WASM byte cache entries (LRU eviction)")
	wasmCacheMaxMB            = flag.Int("wasm-cache-max-mb", 500, "Max WASM byte cache total size in MB (LRU eviction)")
	wasmModuleCacheMaxEntries = flag.Int("wasm-module-cache-max-entries", engine.DefaultModuleCacheMaxEntries,
		"Max COMPILED-MODULE cache entries (LRU eviction). Distinct from --wasm-cache-max-entries, which "+
			"bounds the WASM BYTE cache: this one bounds compiled native code. It bounds map and list "+
			"overhead independently of artifact size, which is why it survives alongside "+
			"--wasm-module-cache-max-mb rather than being replaced by it. Observe with "+
			"cleat_wasm_compiled_module_cache_entries.")
	wasmModuleCacheMaxMB = flag.Int("wasm-module-cache-max-mb", int(engine.DefaultModuleCacheMaxBytes>>20),
		"Max ESTIMATED size of the compiled-module cache, in MB (LRU eviction). THIS is the bound to size a "+
			"deployment against: the entry count could not say what a hundred modules cost, and measured on "+
			"cleat's own artifacts a hundred is 8.6 MB of AssemblyScript or 4.6 GB of Python -- a ~500x "+
			"spread in what one flag value means.\n"+
			"ESTIMATED, not measured: a compiled wasmtime Module exposes no cheap size, so each entry is "+
			"costed at 4x the wasm it came from -- above the 3.1x maximum measured for a release build, because an estimate that UNDER-counts would let the cache hold more than this bound says. The outliers are tiny "+
			"AssemblyScript artifacts (high ratio, negligible bytes) and debug builds (low ratio, so the "+
			"estimate over-counts and the cache merely holds fewer). Over-counting shrinks the cache; it "+
			"cannot overrun this bound. See engine.CompiledSizeEstimateMultiplier for the measurements.\n"+
			"A COMPONENT (Python, C#) is costed differently: at 3.5x its serialized compiled artifact, because most of a component's wasm is a memory snapshot rather than code, so its length does not predict the cost (a Python component counts about 150 MB). See engine.CompiledComponentSizeEstimate.\n"+
			"Observe with cleat_wasm_compiled_module_cache_bytes. cleat#1907.")
	schemaName                       = flag.String("schema", "public", "PostgreSQL schema for cleat tables (default \"public\"). Sets search_path on connections; CREATE SCHEMA IF NOT EXISTS on startup.")
	disableChecksumVerification      = flag.Bool("disable-checksum-verification", false, "Disable event history checksum verification on replay (default: enabled)")
	wasmMemoryMaxMB                  = flag.Int("wasm-memory-max-mb", int(engine.DefaultWasmtimeMemoryLimitBytes>>20), "Max WASM linear memory per module in MB. A ceiling, not a reservation: a guest may grow up to it and no further, and a small workflow pays nothing for a higher number. The default comes from the engine (256 MB). 0 = the engine's default")
	wasmCumulativeAllocationMaxMB    = flag.Int("wasm-cumulative-allocation-max-mb", 0, "Max cumulative WASM linear memory across all concurrent executions in MB (default 0 = unlimited)")
	wasmInstructionLimit             = flag.Int("wasm-instruction-limit", 0, "Max WASM instructions per invocation (0 = no limit). Enforced via wasmtime fuel (SetConsumeFuel/SetFuel).")
	wasmDeferBudget                  = flag.Duration("wasm-defer-budget", engine.DefaultWasmtimeDeferBudget, "Max wall-clock time for the cleanup pass the host runs on a workflow it killed -- the defers of a workflow stopped by --wasm-instance-timeout, --wasm-instruction-limit, or an unrecoverable guest runtime failure. This is EXTRA execution granted to a workflow the fence already stopped, so the worst case a runaway workflow can occupy a worker is --wasm-instance-timeout, plus the 100ms the soft kill gives the guest to unwind (cleat#3922), plus this. 0 uses the built-in default.")
	wasmInstanceTimeout              = flag.Duration("wasm-instance-timeout", engine.DefaultWasmtimeExecutionTimeout, "Max GUEST EXECUTION time for a single WASM invocation (one fresh execution or one replay pass) before it is forcibly interrupted. Enforced via wasmtime epoch interruption, which bounds even a WASM module stuck in a tight loop that never calls back into the host. Time the guest spends blocked in a host call -- a service call, a plugin call, a retry backoff -- is NOT charged against it; use --wasm-wall-clock-ceiling to bound that. 0 (or unset) uses the default; the timeout cannot be turned off, because the engine reads a value of 0 or less as the default (cleat#4172). A value above 0 and under 250ms is REFUSED at startup: below about 200ms the hard trap beats the soft kill to a poll, so the defers of a killed workflow do not reliably run (ABI.md, \"There is a cliff below about 200 ms\").")
	wasmWallClockCeiling             = flag.Duration("wasm-wall-clock-ceiling", engine.DefaultWasmWallClockCeiling, "Max WALL-CLOCK time for a single WASM invocation, including time spent waiting inside host calls. This is the bound that stops a workflow blocked on an unresponsive service from holding a worker slot indefinitely; --wasm-instance-timeout bounds the guest's own execution and does not cover waiting. Must be >= --wasm-instance-timeout to mean anything. 0 falls back to --wasm-instance-timeout, which is the pre-3.90 behaviour of one value doing both jobs.")
	hostRetryBudget                  = flag.Duration("host-retry-budget", engine.DefaultHostRetryBudget, "CEILING on how much worst-case backoff a retry policy may carry and still be run on the host, inside one segment, holding the worker slot. A policy above this is refused (callErrorCode 6, RetryPolicyTooLong); the guest then runs it itself, suspending between attempts, which releases the slot. A tenant may set a LOWER value in tenant_settings and it is clamped to this; it can never raise it. This is ALSO the boundary at which a backoff survives a worker loss: on the host path the wait is worker-local and a crash discards its remainder (decided, cleat#1111), while the guest's own loop backs off with a durable sleep and resumes. Moving this flag moves policies between those two behaviours as well as between holding a slot and suspending. Keep it well below --wasm-wall-clock-ceiling: that ceiling covers the whole invocation, so a budget near it lets one retry policy consume everything the workflow had. 0 uses the built-in default.")
	noPerStepFlush                   = flag.Bool("no-per-step-flush", false, "Skip per-step event flush; rely on batch finalization for persistence (higher throughput, weaker crash safety)")
	writeAheadIntentOps              = flag.String("write-ahead-intent-ops", "", "Comma-separated service.operation pairs that must use write-ahead call intent: the engine commits a pending event before dispatching, so a crash mid-call is reported as ambiguous on replay instead of silently repeating the side effect. Costs one extra synchronous round trip per call, so declare only operations that are not safe to repeat (a card charge, not a GET). Independent of --no-per-step-flush, which does not defer these writes.")
	ambiguityLookupFlag              = flag.String("ambiguity-lookup", "", "Comma-separated service.operation=service.lookup_operation pairs. When a crash leaves a --write-ahead-intent-ops call's outcome unrecorded, the worker asks the named lookup operation on the SAME service, under the same idempotency key, instead of surfacing [AMBIGUOUS] to every replay forever: a 200 settles the step with the lookup's response, a 404 settles it as a retryable failure (the call never arrived), and anything else (including a timeout) falls back to today's [AMBIGUOUS]. The named operation must also be declared in --write-ahead-intent-ops -- a lookup for an operation that never records a pending intent would be a mechanism wired to nothing, and the worker refuses to start rather than ship one.")
	idempotencyKeyOpsFlag            = flag.String("idempotency-key-ops", "", "Comma-separated service.operation pairs whose service accepts an idempotency key and guarantees a repeated key returns the original outcome (cleat#2897, decision (c) on cleat#1984). This is the DEFAULT path for such a service: when a crash leaves a --write-ahead-intent-ops call's outcome unrecorded, the worker re-dispatches the SAME call under its ORIGINAL idempotency key instead of surfacing [AMBIGUOUS] -- the service's own key table resolves it. A 409 is read as \"a request under this key is still being processed\" and retried a few times before falling back to [AMBIGUOUS]; see --ambiguity-lookup for the alternative for a service that can answer \"what happened to this key\" but does not itself deduplicate a repeated one. An operation here must also be declared in --write-ahead-intent-ops, and must NOT also appear in --ambiguity-lookup -- the two are different capabilities a service either has or does not, and the worker refuses to start on either violation rather than leave the precedence between them unstated.")
	idempotencyKeyRetention          = flag.Duration("idempotency-key-retention", engine.DefaultIdempotencyKeyRetention, "How long after a call's original dispatch --idempotency-key-ops will still re-send it under the original key. Beyond the service's own key-retention window a resend is a NEW call, not a dedupe candidate -- set this to (or below) whatever window the services named in --idempotency-key-ops actually guarantee (Stripe: 24h; Adyen: >=7 days; check your provider). Default matches Stripe's, the shorter of the two this flag's design issue surveyed, because a bound that is too long is unsafe and one that is too short only costs an occasional avoidable [AMBIGUOUS].")
	batchFlushDisabled               = flag.Bool("batch-flush-disabled", false, "Disable adaptive batch flushing (always use direct per-step flush). Batch flushing exists on PostgreSQL only; other drivers always flush directly")
	batchFlushMaxWaitMs              = flag.Int("batch-flush-max-wait-ms", int(engine.DefaultBatchFlushMaxWait/time.Millisecond), "Max milliseconds to wait accumulating events in batch mode")
	batchFlushMaxSize                = flag.Int("batch-flush-max-size", engine.DefaultBatchFlushMaxSize, "Max events per batch flush transaction")
	batchFlushEnterRate              = flag.Int("batch-flush-enter-rate", int(engine.DefaultBatchFlushEnterRate), "Steps/sec threshold to enter adaptive batch mode")
	batchFlushExitRate               = flag.Int("batch-flush-exit-rate", int(engine.DefaultBatchFlushExitRate), "Steps/sec threshold to exit batch mode (hysteresis, must be < enter-rate)")
	batchFlushMaxConns               = flag.Int("batch-flush-max-connections", 50, "Max DB connections for adaptive flusher's dedicated pool")
	flushRetryWindow                 = flag.Duration("flush-retry-window", 0, "How long a failed event flush keeps retrying before the step is reported as unpersisted. 0 (the default) uses the historical 750ms, which is the sleep budget the batch path already had -- so the default changes the batch path not at all and gives the DIRECT path, which made one attempt and no retry, the same budget. Raise it to ride out a database failover: set it to your failover budget (tens of seconds for streaming replication, minutes for managed Multi-AZ). RAISING IT ABOVE --reclaim-timeout BUYS NOTHING BY ITSELF, because an outage that long also stops this worker's heartbeat, so its runs are reclaimable the moment the database returns and the retry that finally succeeds loses its fence -- raise both together. It also bounds how long one unpersisted step can stall a workflow, including during shutdown, and errors the engine does not recognise are retried, so a permanent one costs the whole window.")
	syncCommitOff                    = flag.Bool("synchronous-commit-off", false, "SET LOCAL synchronous_commit = off in finalize transactions (higher throughput, weaker durability)")
	wasmOutputBufferSize             = flag.Int("wasm-output-buffer-size", engine.DefaultOutBufSize, "WASM output buffer size in bytes: the size of the input area and of the output area for a core-module guest's direct export call (default 1 MiB, from the engine). Python and C# components do not use it")
	wasmMaxStringLen                 = flag.Int("wasm-max-string-len", engine.DefaultMaxWasmStringLen, "Maximum WASM string parameter length in bytes, for every guest language (default 2 MiB)")
	wasmMaxResponseBytes             = flag.Int("wasm-max-response-bytes", engine.DefaultMaxHostCallResponseBytes, "Maximum size in bytes of one host call's response for component guests, i.e. Python and C# (default 2 MiB). Over it the call fails with output-truncated. The Go and Rust SDKs size their own buffers and are compiled with the same 2 MiB ceiling. Not --wasm-output-buffer-size, which sizes the entry-point input and result.")
	componentPrecompile              = flag.Bool("component-precompile", true, "ON by default since 0.6.0; --component-precompile=false turns it off. Compile a Component Model component (a Python or C# workflow) OR A CORE MODULE (a Go, Rust, Java or TypeScript workflow) in a short-lived child process of this binary and load the serialized result, instead of compiling in the worker. A core module used to compile in the worker with no time or memory bound; it is now bounded the same way (cleat#5298). Lowers the worker's resident memory after a compile (the compile's ~490 MiB Python scratch goes back to the OS when the child exits, where compiling in the worker keeps for good 198 to 308 MiB for each of the first four further distinct Python components and 44 to 76 for each of the next three (mean 175)); it does NOT lower the compile peak, because the child shares this container's memory limit. A worker compiles ONE component or core module at a time, in the child or in-process. A child killed by the out-of-memory killer is refused, not retried in-process; any other child failure falls back to compiling in-process (counted on cleat_component_precompile_fallbacks_total), and an in-process compile is refused when the container has less than --component-compile-min-headroom-mb left. A child that runs past --component-precompile-timeout is a fallback for a component and a REFUSAL for a core module, because an in-process compile cannot be stopped. A core module the child cannot compile is that module's own compile error, not a fallback. --component-precompile=false: no child for either kind; a core module then compiles in this process with NO time bound, one at a time and behind the headroom check (unless --component-compile-min-headroom-mb is 0, when it compiles with no check and no queue, as before).")
	componentPrecompileTimeout       = flag.Duration("component-precompile-timeout", engine.DefaultComponentPrecompileTimeout, "Bound on one --component-precompile child, for a Component Model component or a core module; a child over it is killed. A component is then compiled in-process; a core module is refused for --component-precompile-refusal-window and the run is released, because an in-process compile cannot be stopped")
	componentPrecompileRefusalWindow = flag.Duration("component-precompile-refusal-window", engine.DefaultComponentPrecompileRefusalWindow, "How long, after a --component-precompile child is OOM-killed compiling a component, this worker refuses to start another child for THAT component or core module (a core module whose child ran past --component-precompile-timeout is refused the same way). A run refused in the window is released for the rest of it and may be served by a worker with more memory; it is not failed, and the worker does not compile the component or module itself, which would need more memory than the child did, or cannot be stopped")
	componentCompileMinHeadroomMB    = flag.Int("component-compile-min-headroom-mb", compileHeadroomFlagDefaultMB, "The most memory, in MB, a container must have left for this worker to compile a Component Model component or a core module IN ITS OWN PROCESS (the need of a Python-sized component; a smaller component, and any core module of ordinary size, needs proportionally less, down to 256 MB): the fallback after a --component-precompile child failed, and every compile when --component-precompile=false. Below it the run is released, not failed (retried after --component-precompile-refusal-window, possibly on another worker), components already compiled keep running, and the worker logs an ERROR and counts cleat_workflow_releases_total{check=\"component_compile_refused\",reason=\"low_headroom\"}. The default, 800, is about 500 MiB of scratch plus about 300 MiB a Python compile keeps (measured 2026-11-23); the memory a compile keeps does not come back without a restart, so a refusal usually lasts until a restart or a larger limit. 0 turns the check off. With no cgroup v2 limit it reads the host's available memory and says so.")
	componentPrecompileParallel      = flag.String("component-precompile-parallel", "auto", "wasmtime parallel_compilation in the --component-precompile CHILD (components and core modules): auto, true or false. auto (default) is parallel unless this worker's memory limit is under 1 GiB, where it is off: off roughly halves the child's memory high-water for several times its compile time. It does not change what the worker can load")
	wasmCacheDir                     = flag.String("wasm-cache-dir", "", "Directory for disk-backed compiled WASM module cache (empty disables)")
	wasmDiskCacheMaxFiles            = flag.Int("wasm-disk-cache-max-files", 100, "Max files in the disk-backed compiled WASM module cache (LRU eviction)")
	redactPatternsFile               = flag.String("redact-patterns-file", "", "Path to file with custom redaction patterns (one per line)")
	childBindingOverride             = flag.String("child-binding-override", "", "Override child binding policy: 'latest' to always use latest child versions (for debugging). Also read from CLEAT_CHILD_BINDING_OVERRIDE env var.")
	dbCredentialProvider             = flag.String("db-credential-provider", "env", "DB credential provider: env, vault, or aws-secrets-manager")
	dbCredentialPath                 = flag.String("db-credential-path", "", "Path/name for credential provider (vault path or AWS secret name)")
	encryptionKeyFile                = flag.String("encryption-key-file", "", "Path to file containing base64-encoded AES-256-GCM encryption key (32 bytes after decode). Every new payload seal uses this key.")
	encryptionKeyFilePrevious        = flag.String("encryption-key-file-previous", "", "Path to a PREVIOUS base64-encoded AES-256-GCM encryption key file, for a rolling key rotation (cleat#1992). Read-only: a payload sealed under this key still opens, but nothing new is ever sealed with it. Requires --encryption-key-file. There is no admin.workers-style gate for this the way tenant-secret rotation has -- a worker still on the old key alone cannot read a row a worker already on the new key wrote, until it restarts with this flag. See docs/how-to/rotate-payload-encryption-key.md.")
	// encryptionKeyFileVersion[Previous][File]: cleat#3203. Give the payload
	// ring the same file-sourced version-number mechanism
	// CLEAT_SECRET_MASTER_KEY_VERSION[_FILE] already gives the secrets ring
	// (engine.SecretKeyRingFromEnv) -- a SIGHUP can only ever ADD a version
	// number the live ring never held, never reuse one under new bytes, and
	// without this the payload side has no version to add: --encryption-key-
	// file-version does not exist today, so every reload sees the same
	// labels (2 and 1) no matter what the key FILES' bytes become (see
	// sighup_reload.go's doc comment). Unset on both sides, these default to
	// today's hardcoded 2/1 -- purely additive, no migration required.
	//
	// The "-file" sibling of each exists for the same reason the KEY path is
	// a file and not an inline flag value: a CLI flag is fixed for the
	// process's lifetime, so a version an operator wants a SIGHUP to pick up
	// has to live somewhere editable, same as the key bytes it labels.
	encryptionKeyFileVersion             = flag.String("encryption-key-file-version", "", "Version number for the key in --encryption-key-file (default 2, matching this flag's long-standing hardcoded value). Set directly or via --encryption-key-file-version-file; not both.")
	encryptionKeyFileVersionFile         = flag.String("encryption-key-file-version-file", "", "Path to a file containing --encryption-key-file-version's value, re-read on every SIGHUP-triggered reload (cleat#3203). Mutually exclusive with --encryption-key-file-version.")
	encryptionKeyFilePreviousVersion     = flag.String("encryption-key-file-previous-version", "", "Version number for the key in --encryption-key-file-previous (default 1, matching this flag's long-standing hardcoded value). Set directly or via --encryption-key-file-previous-version-file; not both.")
	encryptionKeyFilePreviousVersionFile = flag.String("encryption-key-file-previous-version-file", "", "Path to a file containing --encryption-key-file-previous-version's value, re-read on every SIGHUP-triggered reload (cleat#3203). Mutually exclusive with --encryption-key-file-previous-version.")

	// encryptionKeyFileRetired: cleat#4843. A worker used to hold the current
	// key plus at most ONE previous key, so two rotations inside
	// domain_retention_days left the oldest sealed rows (audit-log's
	// record_event details are never re-sealed) unreadable. This names a
	// MANIFEST of '<version> <key-file>' lines rather than a repeatable
	// path flag paired with a repeatable version flag, because pairing two
	// repeatable flags binds path i to version i by position and one
	// reordered flag silently labels every key with another's version; one
	// line carries both halves. And a flag value is fixed for the process's
	// life while a manifest is re-read on every SIGHUP, so a retired key can
	// be added without a restart.
	encryptionKeyFileRetired = flag.String("encryption-key-file-retired", "", "Path to a manifest of RETIRED payload keys, one '<version> <key-file>' per line (relative key paths resolve against the manifest's directory; '#' comments allowed; must list at least one key). Open-only: each still opens what it sealed and nothing is ever sealed with it. Keep every key that sealed rows still inside domain_retention_days, and every key under which audit-log rows must stay readable (they are never re-sealed): a missing retired key is a read failure, not a rotation. Requires --encryption-key-file. The manifest is re-read on SIGHUP, but the flag itself is fixed at start. See docs/how-to/rotate-payload-encryption-key.md.")

	// ROLE-PER-TENANT ISOLATION. cleat#1307.
	//
	// A SEPARATE FLAG, not something --require-auth turns on. The dead branch
	// this replaces was gated on *requireAuth, and --require-auth defaults
	// TRUE -- so reusing it would switch a new isolation mechanism on for every
	// existing deployment at upgrade, silently changing which connection plugin
	// code runs on. That is the trap --completed-workflow-retention-days
	// defaults to 0 to avoid.
	//
	// "rls" is what production does today: set_config('cleat.tenant_id', ...)
	// per transaction on the owner pool, where a path that forgets the call is
	// a cross-tenant read. "role" opens a pool per tenant authenticating AS
	// that tenant's PostgreSQL login role, so the credential carries the
	// identity and there is nothing to forget -- plugin.TenantPools' own
	// comment: "the connection IS the tenant".
	tenantIsolation = flag.String("tenant-isolation", "rls",
		"How tenant isolation is enforced for plugin host functions: 'rls' (default) sets "+
			"cleat.tenant_id per transaction on the shared owner pool; 'role' opens a "+
			"connection per tenant authenticating as that tenant's PostgreSQL login role. "+
			"'role' requires --tenant-role-secret-file and PostgreSQL.")
	tenantRoleSecretFile = flag.String("tenant-role-secret-file", "",
		"Path to a file holding the key that derives tenant role passwords, base64-encoded "+
			"(at least 32 bytes after decode). Required by --tenant-isolation=role. Each "+
			"tenant's password is HMAC-SHA256(key, tenant_id), so nothing per-tenant is "+
			"stored and any worker can open a tenant pool without reading a credential.")
	connectionBudgetFlag = flag.Int("connection-budget", 0,
		"Total database connections this worker may open across ALL its pools "+
			"(0 = unset, no check). The census includes core, plugin, adaptive flusher, shard, "+
			"migration, heartbeat, tenant role provisioning and per-tenant pools where configured. "+
			"When set, the worker logs the breakdown at "+
			"startup and refuses to start if its fixed pools alone exceed it. cleat#1486")
	clusterConnectionBudgetFlag = flag.Int("cluster-connection-budget", 0,
		"Total database connections ALL workers together may open (0 = unset, no sharing). "+
			"Separate from --connection-budget, which bounds one worker: this is the number "+
			"the cluster divides, and each worker takes an equal share of it -- "+
			"budget/live-workers, floor 1. Requires the worker registry, so workers must "+
			"reach the same database. Every worker registers whether or not this is set "+
			"(the registry also carries the secret keys each can open); only a worker that "+
			"has a budget counts toward the division. Set both to mean \"no worker above X, and no more than "+
			"Y between them\": the effective budget is the smaller. A worker shrinks its "+
			"share the moment another joins, and waits before growing when one leaves, "+
			"because a crashed worker's connections outlive its heartbeat. cleat#1487")
	maxStreamReadersFlag = flag.Int("max-stream-readers", 1024,
		"How many live SSE readers of GET /api/workflows/{id}/stream this worker may hold "+
			"at once (0 = unlimited). A reader costs a goroutine, a held HTTP connection "+
			"and a bounded chunk buffer. It HOLDS no database connection, so this is "+
			"separate from --connection-budget, which bounds database pools -- but each "+
			"reader does poll the run's status once per 15s heartbeat. Over the ceiling "+
			"the route answers 503 with Retry-After. "+
			"cleat#1572")
	unservableBackoffFlag = flag.Duration("unservable-release-backoff", defaultUnservableBackoff,
		"How long a run waits before it can be claimed again after a worker released it "+
			"because that worker could not serve it -- its loaded plugins do not satisfy the "+
			"workflow's plugin_deps, or its WASM binary disagrees with the def row. Both are "+
			"WORKER-LOCAL facts, so another worker may serve the run; before cleat#1710 either "+
			"one destroyed it. ReleaseWorkflow writes next_wake_at on the ROW, so this throttles "+
			"the whole pool rather than one worker: a run nothing can serve costs one "+
			"claim-and-release per interval cluster-wide and stays visible as 'ready' rather "+
			"than failing -- for a bounded number of consecutive plugin_check releases, after "+
			"which the run fails naming the unmet plugins (cleat#4857), and likewise for a "+
			"bounded number of consecutive capability_check releases, after which it fails "+
			"naming the required capabilities no claiming worker served (cleat#4946). Lower it "+
			"to shorten the window in which a rolling deploy delays a run "+
			"a sibling could already take. cleat#1710")
	maxStreamPollReadersFlag = flag.Int("max-stream-poll-readers", 1024,
		"How many readers of GET /api/workflows/{id}/stream this worker may hold at once "+
			"that are following a run from event_history rather than from the in-memory "+
			"tail (0 = unlimited). That is every reader of a run this worker is NOT "+
			"executing, which behind a load balancer with N workers is roughly (N-1)/N of "+
			"them. A SEPARATE number from --max-stream-readers because the resource is "+
			"different: these readers hold no chunk buffer and instead issue a steady "+
			"query rate -- four round trips per interval on PostgreSQL, of which one "+
			"carries data. Over the ceiling the route answers 503 with Retry-After. "+
			"cleat#1639")
	streamPollIntervalFlag = flag.Duration("stream-poll-interval", defaultStreamPollInterval,
		"Base gap between two reads of a followed run's chunks from event_history. This is "+
			"latency the reader SEES, so it trades directly against query rate. It is a "+
			"base, not a period: a read that finds nothing backs off to at most "+
			"2s and any chunk resets it, so an idle run costs a fraction of this rate. "+
			"Only reached for readers on a worker not executing the run. cleat#1639")
	egressAllowlistFlag = flag.String("egress-allowlist", "",
		"Hosts THIS DEPLOYMENT may reach, comma-separated. Empty (the default) permits "+
			"every PUBLIC host -- the loopback, link-local and RFC1918 floor still applies, "+
			"so \"all public\" really is all public.\n"+
			"Egress needs BOTH permissions: a destination is reachable only when the "+
			"operator permits it and the requesting tenant permits it (cleatctl "+
			"egress-allow). Either saying no is a refusal, and the refusal names which. "+
			"A tenant can only ever narrow within this list.\n"+
			"It is the ONLY policy for egress that has no tenant at all -- plugin "+
			"background sweeps, and auth-exempt routes such as the OAuth callback, which "+
			"says in its own code that the state parameter identifies the tenant so there "+
			"is none to scope by.\n"+
			"Entry forms: an exact host, or a leading dot for any host ending in it, which "+
			"excludes the apex. cleat#1565")
	pluginEgressAllowPrivate = flag.String("plugin-egress-allow-private", "",
		"Hosts a PLUGIN may reach even though they resolve into private address space, "+
			"comma-separated. Empty (the default) means none, and the floor refuses every "+
			"private address as before.\n"+
			"This exists for a plugin endpoint the operator runs on purpose -- a "+
			"self-hosted model server is the motivating case, since plugins/llm's ollama "+
			"provider defaults to http://localhost:11434 and was otherwise unreachable "+
			"with no way to permit it.\n"+
			"It applies to PLUGIN egress only. A workflow's own fetches and the embedded "+
			"runner are unaffected: a guest is code cleat did not write, and nothing it "+
			"supplies should reach a private address whatever is configured here.\n"+
			"It CANNOT reach link-local (169.254.0.0/16, fe80::/10), the unspecified, "+
			"multicast or reserved ranges. Naming a host in one of those is accepted at "+
			"startup and still refused at call time, saying which range and why -- the "+
			"cloud metadata endpoint is what this whole policy exists to refuse.\n"+
			"Entry forms: an exact host as it appears in the endpoint URL. Matching is on "+
			"the HOST, so \"localhost\" and \"127.0.0.1\" are different entries. cleat#1627")
	enableWorkflowFetch = flag.Bool("enable-workflow-fetch", false,
		"Serve cleat_fetch, the guest's direct outbound HTTP call. Off by default, and while off "+
			"every cleat_fetch fails with an error that names this flag.\n"+
			"Turning it on grants workflows the ability to ATTEMPT an outbound request from this "+
			"worker; it grants no destination. The request goes through the same egress guard as "+
			"DurableCall(\"http\", \"fetch\"): the floor (loopback, link-local, RFC1918) is always "+
			"refused, --egress-allowlist narrows what this deployment may reach, and the "+
			"requesting tenant's own list (cleatctl egress-allow) must permit the host -- an empty "+
			"tenant list permits nothing. See docs/operations/egress-policy.md. cleat#3377")
	workflowFetchMaxResponseBytes = flag.Int64("workflow-fetch-max-response-bytes", defaultWorkflowFetchMaxBody,
		"Largest response body cleat_fetch will return. A larger response fails the call with an "+
			"error that names this cap, rather than being cut. Only read when --enable-workflow-fetch "+
			"is set. cleat#3377")
	encryptSensitivePayloads = flag.Bool("encrypt-sensitive-payloads", false, "Enable encryption of sensitive event payload fields")
	queryStateSearchWindow   = flag.Int("query-state-search-window", defaultQueryStateSearchWindow,
		"With --encrypt-sensitive-payloads on a single PostgreSQL store, state filters and order_by=state.<key> "+
			"examine the tenant's most recent N runs under the other filters. State ordering uses that same window "+
			"in either direction and pages by offset. The response reports how many runs it examined and whether "+
			"older runs remain. 0 turns it off and the request is refused. Ignored without local sealing.")
	migrationLockTimeout = flag.Duration("migration-lock-timeout", migration.DefaultLockTimeout,
		"How long a migration statement waits for a lock before failing. A migration needing ACCESS EXCLUSIVE "+
			"(ALTER TABLE, CREATE INDEX without CONCURRENTLY, DROP) otherwise waits forever behind any conflicting "+
			"lock -- an idle-in-transaction session is enough -- and queues every later reader behind itself. It is "+
			"worse than a slow boot: every worker migrates at boot, a worker stuck in migrations is not heartbeating, "+
			"so its runs go stale and the reaper collects them while the database is mid-DDL. 0 disables the bound and "+
			"restores the historical behaviour of waiting indefinitely, which is a real choice for a first migration "+
			"onto a large busy table. PostgreSQL only: the other dialects have no pinned migration session to set it "+
			"on, and setting it on a pooled handle would leak the bound into application traffic. See cleat#1775.")
	migrateOnly = flag.Bool("migrate-only", false,
		"Apply the core and plugin schema migrations and EXIT: 0 on success, non-zero on any failure, nothing else "+
			"started. This is the deploy step -- a Kubernetes Job or Helm hook, a systemd ExecStartPre or one-shot unit, "+
			"a compose service the workers depend on. Use --migrate-db for a DSN with DDL rights (default: --db). "+
			"Idempotent: a second run on a migrated database changes nothing. Safe to run while another --migrate-only "+
			"or a --migrate-on-start worker migrates the same database: they queue on a named lock on every dialect. "+
			"Exits BEFORE the worker registers or reads the secrets, so it needs no master key. Plugin migrations follow "+
			"the same rule, and a plugin migration that fails fails the run. With --shards-file the core migrations run on EVERY "+
			"shard, plugin migrations on the first (the admin shard), and a shard that cannot be migrated fails the run, naming it. "+
			"If a pending migration is marked stop-first (a \"-- cleat-stop-first:\" line in its leading comment block), it "+
			"REFUSES, before changing anything, while any worker has heartbeated within --live-worker-window, naming them; "+
			"--allow-live-workers overrides. An additive release is never refused. cleat#2117, cleat#3718, cleat#3760")
	liveWorkerWindow = flag.Duration("live-worker-window", engine.SecretKeyLiveWindow,
		"--migrate-only only. How recently a worker must have heartbeated to count as live when a pending migration is "+
			"marked stop-first. A crashed worker's row stops blocking the migration this long after its last heartbeat. "+
			"Keep it at least twice the fleet's --heartbeat (a shorter window can miss a live worker); above 0 and at most 24h. "+
			"The default is the window the secret-key gate already uses for \"could this worker still be serving\". cleat#3760")
	allowLiveWorkers = flag.Bool("allow-live-workers", false,
		"--migrate-only only. Migrate a stop-first release without checking for live workers. Never the default: use it "+
			"once you know every worker is stopped, for instance a crashed worker's row you do not want to wait out. cleat#3760")
	migrateOnStart = flag.Bool("migrate-on-start", false,
		"Let this worker apply pending migrations at startup, as every worker did before cleat#2117. Off by default: a "+
			"normal start VERIFIES the schema and refuses to start, with the remediation in the message, if a migration "+
			"this binary ships is not applied (a schema AHEAD of the binary starts, with a warning: a rolling upgrade "+
			"migrates to N+1 while N workers are still running). For a single-node install or development, where there "+
			"is no deploy step; a fleet should use --migrate-only instead. cleat#2117")
	migrationsDir = flag.String("migrations-dir", "",
		"Directory to read SQL migrations from (a dialect subdirectory -- postgres, mysql or mssql -- must exist "+
			"inside it), overriding the migrations embedded in this binary. Empty (the default) uses the embedded "+
			"copy, which is what makes migrating work regardless of the worker's own working directory. Set this "+
			"only to run migrations newer than the binary, or a locally modified copy. See cleat#1968.")

	// DefaultMaxQuotaEvents bounds how much history one run may write.
	// cleat#1829.
	//
	// WHY THIS QUOTA HAS A DEFAULT AND THE THREE BELOW DO NOT. Exceeding this
	// one is a REFUSAL, not a failure: engine/callerrors.go's
	// eventCapCallError is reported before the call is dispatched, so no side
	// effect happens, the guest unwinds through its entry-point wrapper
	// draining its defers, and the executor records a continue_as_new
	// suspension. The run rolls over. The other three write an error back into
	// the workflow and fail it, so a default there would turn working
	// deployments into failing ones at whatever number was picked.
	//
	// It also costs nothing to enable: setup.go already loads the persisted
	// event count unconditionally -- it was ungated for the replay-tail check
	// in cleat#1507 -- so a cap adds no query.
	//
	// 50,000 is a STARTING POINT, not a measurement, in the same sense as
	// migration.DefaultLockTimeout. Far above any legitimate workflow, far
	// below a runaway, and wrong in the mild direction (one extra
	// continue-as-new) rather than the unbounded one. A distribution of real
	// per-run event counts would beat it.
	DefaultMaxQuotaEvents = 50000

	maxQuotaEvents = flag.Int("max-quota-events", DefaultMaxQuotaEvents,
		"Max events one workflow run may write before the engine continues it as new. This is a "+
			"ROLLOVER, not a failure: the call is refused before dispatch, so no side effect happens, "+
			"defers drain, and the run continues as a fresh one. 0 disables the bound, which leaves a "+
			"looping workflow free to fill event_history -- --retention-days only sweeps TERMINAL runs, "+
			"and a runaway is not terminal. The default is a starting point rather than a measurement; "+
			"see cleat#1829.")
	maxQuotaChildren        = flag.Int("max-quota-children", 0, "Max child workflows per workflow (0 = unlimited). Deliberately unbounded: unlike --max-quota-events, exceeding this FAILS the workflow rather than rolling it over, so a default would break working deployments at whatever number was chosen, and nobody has usage data to choose from. cleat#1829.")
	maxQuotaConcurrencyKeys = flag.Int("max-quota-concurrency-keys", 0, "Max concurrency keys per workflow (0 = unlimited). Deliberately unbounded: unlike --max-quota-events, exceeding this FAILS the workflow rather than rolling it over, so a default would break working deployments at whatever number was chosen, and nobody has usage data to choose from. cleat#1829.")
	maxQuotaSchedules       = flag.Int("max-quota-schedules", 0, "Max cron schedules per tenant (0 = unlimited). Deliberately unbounded: unlike --max-quota-events, exceeding this FAILS the workflow rather than rolling it over, so a default would break working deployments at whatever number was chosen, and nobody has usage data to choose from. cleat#1829.")
	claimAcrossTenants      = flag.Bool("claim-across-tenants", true, "Execute work for every tenant, not only this worker's own. "+
		"DEFAULTS ON: the dispatch loop rotates through admin.tenants -- which carries no row-level "+
		"security -- and then claims and reads due schedules under each tenant's OWN RLS context. "+
		"Nothing is exempt from a policy and nothing has to be granted, on PostgreSQL or SQL Server. "+
		"MySQL and sharded (--shards-file) workers cannot enumerate tenants: they warn once at startup "+
		"and claim their own tenant only.\n"+
		"It was off by default because the only mechanism used to be a widened admin.claim_workflows "+
		"query, whose owner needed BYPASSRLS: a privilege only a superuser can grant, and one managed "+
		"PostgreSQL cannot grant at all. Turning that on had to be a deliberate act. That mechanism, "+
		"and the --claim-strategy flag that selected it, were retired in #1926 once the per-tenant "+
		"rotation proved itself: rotation asks nothing of the deployment, so leaving a non-default "+
		"tenant's work unexecuted by default stopped being caution and became a surprise.\n"+
		"WITH ONE TENANT THIS COSTS ONE QUERY PER TICK -- the tenant list. It also makes the idle backoff count passes over the list (see --idle-pass-period).\n"+
		"Set false to run this worker against its own tenant only. A worker reports on both loops at startup "+
		"whether it can rotate, so a worker that cannot says so rather than running silently "+
		"single-tenant.")
	claimTenantsPerTick = flag.Int("claim-tenants-per-tick", defaultClaimTenantsPerTick,
		"The most tenants one dispatch tick will poll when claiming across tenants. Unserved tenants are "+
			"not skipped -- the rotation cursor resumes past them on the next tick -- so this bounds queries "+
			"per tick rather than which tenants get served. 0 uses the default.")
	maxWorkflowDuration     = flag.Duration("max-workflow-duration", 0, "CEILING on wall-clock duration for ONE workflow execution segment (0 = no limit); a workflow that suspends and resumes gets a fresh deadline each time. Workflows exceeding it are cancelled and fail with a timeout error. A tenant may set a LOWER value in tenant_settings, and a single run a lower one still at start; neither can raise it. With 0 here the operator sets no bound, so a tenant's value stands alone -- which is how a deployment that never set this flag can still give one tenant a deadline. cleat#1117.")
	healthCheckInterval     = flag.Duration("health-check-interval", 30*time.Second, "Interval for background loop health checks (0 disables watchdog)")
	maxPluginConnections    = flag.Int("max-plugin-connections", 10, "Maximum database connections across all plugins (0 = no separate pool)")
	pluginDBURL             = flag.String("plugin-db", "", "Plugin runtime database as a postgres:// or postgresql:// URL with a database name. Must be distinct on the same cluster as --db or the admin shard, and requires --max-plugin-connections > 0. Empty uses the engine/admin database. Startup checks require EXECUTE on pg_catalog.pg_control_system() in each target database. Credentials can appear in process listings. No environment fallback. Not releasable yet (cleat#4879). --migrate-only initialises it. The login must be cleat_app itself; --schema must be a lowercase name.")
	pluginMigrateDBURL      = flag.String("plugin-migrate-db", "", "Migration owner's postgres:// or postgresql:// URL with the same database name as --plugin-db. Use an owner distinct from the runtime role, which lacks DDL rights. Empty defaults to the runtime connection; requires --plugin-db when set. Startup probes the override using its own credentials. Initialisation and every later plugin migration, including each --migrate-on-start boot, need an owner distinct from cleat_app that can SET ROLE cleat_sweep; without this flag such a boot refuses. Credentials can appear in process listings. No environment fallback.")
	coverageControllerURL   = flag.String("coverage-controller-url", "", "Registry-aware mode (cleat#5142): the base URL of the schedule coverage admission controller. Empty (the default; env CLEAT_COVERAGE_CONTROLLER_URL when the flag is empty) leaves the worker unchanged. When set, the worker verifies the coverage evidence schema and that no core migration is pending on every shard, then enrolls its resolved shard set (and plugin target) and stays closed until the controller reports every mark committed. Needs CLEAT_COVERAGE_ENROLLMENT_TOKEN (and, for a co-located worker, CLEAT_COVERAGE_ADMISSION_TOKEN with --coverage-engine-alias). Plain http is accepted only to a loopback host. PostgreSQL and SQL Server only.")
	coverageEngineAlias     = flag.String("coverage-engine-alias", "", "The controller's alias for this worker's engine database. Required with --plugin-db on an unsharded worker; on an unsharded worker without --plugin-db it is the admission alias and needs CLEAT_COVERAGE_ADMISSION_TOKEN (nothing is enrolled); a sharded worker's aliases are its shards-file names. Requires --coverage-controller-url.")
	coveragePluginAlias     = flag.String("coverage-plugin-alias", "", "The controller's alias for this worker's plugin target. Required with --plugin-db when --coverage-controller-url is set; refused without --plugin-db.")
	coverageEnrollTimeout   = flag.Duration("coverage-enrollment-timeout", 5*time.Minute, "How long the worker keeps retrying ONE enrollment request before exiting with status 1; a sharded and split boot sends two requests (shards, then plugin), so it can wait up to twice this. Each restart is a new enrollment. Only used with --coverage-controller-url.")
	heartbeatMaxConnections = flag.Int("heartbeat-max-connections", 3, "Maximum database connections reserved for heartbeat writes, isolated from the execution pool so a burst of long-held connections cannot queue a heartbeat behind them (0 = no separate pool, share the execution pool as before). cleat#2009 investigation. On a sharded deployment (--shards-file), this is a PER-SHARD ceiling: each shard gets its own reserved heartbeat pool of this size (cleat#2195).")
	otelEndpoint            = flag.String("otel-endpoint", "", "OTLP HTTP endpoint for trace export (e.g., localhost:4318)")
	otelDisabled            = flag.Bool("otel-disabled", false, "Disable OpenTelemetry trace export")
	serviceEndpointsFlag    = flag.String("service-endpoints", "",
		"Comma-separated name=url pairs mapping a service to the base URL that serves it, "+
			"e.g. \"billing=https://billing.internal,crm=https://crm.internal\". A workflow's "+
			"h.DurableCall(\"billing\", \"charge\", ...) is POSTed to {url}/call/billing/charge "+
			"with the caller's traceparent and a replay-stable Idempotency-Key. Registering a "+
			"service here needs no plugin and no worker rebuild. Keyed by SERVICE, not "+
			"service.operation: the operation is a route on the service. Every outbound call "+
			"goes through the egress guard, so the host must also satisfy --egress-allowlist "+
			"and the non-overridable floor. A malformed entry stops the worker at boot.")
	servicesFileFlag = flag.String("services-file", "",
		"Path to a JSON file declaring services: {\"services\":{\"<name>\":{\"url\":\"https://...\","+
			"\"grants\":\"required\",\"path_template\":\"/v1/{operation}\",\"operations\":[\"GetCoverage\"]}}}. "+
			"Merged with --service-endpoints; a name in both is refused. url and grants are required "+
			"(grants: \"open\" or \"required\"; \"required\" is default-deny and needs "+
			"`cleatctl service-grant add`); path_template needs operations; an operation "+
			"outside operations is refused before any request is sent. An unknown field is a boot "+
			"error. An entry reaches loopback or private (RFC1918-and-like) space only when it sets "+
			"\"loopback\":true or \"private\":true; both default false, so a file entry is narrower "+
			"than the class-blind exemption of a --service-endpoints entry. It may also set ca_file, "+
			"timeout and max_response_bytes. Every error stops the worker at boot.")

	benchSvcURL        = flag.String("bench-svc-url", "", "Base URL for bench-svc HTTP service (e.g., http://localhost:8080). When set, unknown service calls are forwarded to this endpoint.")
	tenantPoolMaxConns = flag.Int("tenant-pool-max-conns", 25, "Max open connections per tenant pool. "+
		"It governs THREE things, and the help text has twice claimed one of them:\n"+
		"  * PostgreSQL with --tenant-isolation=role: plugin.TenantPools, which authenticates as a "+
		"PostgreSQL login role (cleat#1307).\n"+
		"  * SQL Server, always: MSSQLStoreFactory pools per tenant because RLS reads SESSION_CONTEXT, "+
		"set per CONNECTION, so a shared pool cannot scope a tenant.\n"+
		"  * MySQL, always: MySQLStoreFactory gives each tenant its own database.\n"+
		"An earlier text said MySQL/MSSQL, a later one said `PostgreSQL only` and called the first the "+
		"opposite of the implementation. Both were half right, which is how the connection census came "+
		"to report the per-tenant term as zero on the two dialects that always have it.\n"+
		"A pool with no traffic drains to nothing: every one is built with a 5-minute "+
		"ConnMaxLifetime, so this is a ceiling for a tenant EXECUTING work, not a resting cost.")
	logLevel       = flag.String("log-level", "info", "Log level: debug, info, warn, error")
	enableAdminAPI = flag.Bool("enable-admin-api", false, "Enable the /api/admin/* routes: drain, retention sweep, force-complete, force-fail, re-replay and step resolve. Off by default, and while off every one answers 404. force-complete, force-fail, re-replay and resolve act on the CALLER's tenant only, or on the tenant named in the /api/admin/tenants/<id>/instances/... form, which requires an operator credential. drain, the retention sweep and the capability advertisement act on the WORKER and require an operator credential: a tenant key is refused with 403, and reads only the five public facts from /api/admin/health (cleat#5297). With --require-auth=false there is no credential to check and they are open. See docs/operations/admin-api.md.")
	verifyBackend  = flag.Bool("verify-backend", false, "Report whether this binary has the wasmtime backend and exit (0 = yes, 1 = no). Intended as a build-time gate: see the Dockerfile.")
	listPlugins    = flag.Bool("list-plugins", false, "Print the plugins linked into this binary and exit. A plugin registers via init(), so this reports the import block in main.go -- see IMPROVEMENT-PLAN.md 3.315.")
)

// The flags that shape an idle worker's pass over the tenants (cleat#4712). A block of their own, beside the
// one above, so adding them does not realign its columns.
var (
	idlePassChunkGap        = flag.Duration("idle-pass-chunk-gap", 0, "The least time an idle worker waits between two chunks of one pass over the tenants it claims for, when the pass is not finished (--claim-tenants-per-tick tenants a chunk). 0 (the default) goes straight on, so a pass over N tenants is about N/--claim-tenants-per-tick back-to-back chunks (63 at N=1,000 and 626 at N=10,000 with the default 16), which measured 1.3-1.9 s and 19-53 s of continuous queries on an idle database. A positive value spaces them out. The cost is the pass length: a pass takes (chunks-1) x this longer, which is how late a run in a tenant late in the rotation is first reached (625 x 20ms = 12.5 s at N=10,000), on every dialect, a wake or none. A NOTIFY, timer, signal or reclaim wake ends only the gap it lands in: it names no tenant, so the pass carries on from where it was and takes its remaining gaps. A pass of one chunk never waits. Must be below --idle-pass-period, which must be positive; a negative value stops the worker at startup. It applies to PostgreSQL and SQL Server and has no effect on MySQL, which is single-tenant and claims only its own tenant (cleat#4712)")
	idlePassPeriodPerTenant = flag.Duration("idle-pass-period-per-tenant", 0, "Makes the sleep after a completed empty pass grow with the tenant count: from the sixth such pass the worker sleeps the longer of --idle-pass-period and this duration x the number of tenants it saw in its last pass. 0 (the default) is the flat --idle-pass-period. 189ms is the shape 1s/5.3 per tenant: 189 s at N=1,000 and 1,890 s at N=10,000. It holds the per-tenant claims an idle worker issues each second flat as tenants are added (per-tick calls to list the tenants and claim sticky runs are not scaled, so total statements fall more slowly). The cost is the same number as the revisit interval: on a dialect with no wake a new run in an idle tenant can wait up to the whole sleep (up to this duration x N), and a suspended timer due more than 15 minutes out is claimed up to that late. Needs a positive --idle-pass-period; a negative value stops the worker at startup. It applies to PostgreSQL and SQL Server and has no effect on MySQL, which is single-tenant and claims only its own tenant (cleat#4712)")
)

func applyChildBindingOverrideEnv() {
	if *childBindingOverride == "" {
		if env := os.Getenv("CLEAT_CHILD_BINDING_OVERRIDE"); env != "" {
			childBindingOverride = &env
		}
	}
}

// resolveDBURL falls back to the environment when --db is absent.
//
// CLEAT_DATABASE_URL, NOT THE GENERIC DATABASE_URL, and the two binaries used
// to disagree: cmd/cleat read CLEAT_DATABASE_URL while cmd/cleat-worker and
// cmd/cleat-bench read DATABASE_URL. Same flag name, same repo, different
// variable -- and both names appear in the SAME operations documents
// (troubleshooting.md, deploying-to-production.md, zero-downtime-deploy.md,
// disaster-recovery.md, upgrading.md), so a reader had to work out which
// binary took which.
//
// Unified on the NAMESPACED name rather than the conventional one, which is
// the direction that costs more doc churn and is still right: DATABASE_URL is
// what every other service in a shared pod or container also sets, so a
// generic name means an unrelated application's database can silently become
// cleat's. That is a correctness hazard, not a style preference -- and the
// failure is quiet, because connecting to the wrong database succeeds.
//
// No fallback to the generic name. A fallback would reintroduce exactly the
// collision the namespace exists to prevent, and the refusal below names the
// variable so nobody has to guess.
func resolveDBURL() {
	if *dbURL == "" {
		*dbURL = os.Getenv("CLEAT_DATABASE_URL")
	}
}

// parseWriteAheadIntentOps splits the --write-ahead-intent-ops value into
// "service.operation" keys, dropping empties and surrounding whitespace so a
// trailing comma or a value wrapped across a YAML line does not silently
// declare an operation named "".
//
// It takes the flag pointer rather than reading the global directly so tests
// can exercise it without mutating process-wide flag state.
func parseWriteAheadIntentOps(v *string) []string {
	if v == nil || *v == "" {
		return nil
	}
	var ops []string
	for _, part := range strings.Split(*v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			ops = append(ops, part)
		}
	}
	return ops
}

// validateIdlePassPeriod refuses a negative --idle-pass-period at boot. Zero is valid: it restores the
// per-tick idle backoff. A separate function so a test can exercise it (cleat#3552).
func validateIdlePassPeriod(d time.Duration) error {
	if d < 0 {
		return fmt.Errorf("--idle-pass-period %v is negative; use 0 for the per-tick idle backoff or a positive duration", d)
	}
	return nil
}

// validateIdlePassChunkGap refuses a --idle-pass-chunk-gap no store could act on (cleat#4712): a negative
// gap; a positive gap with --idle-pass-period 0, which turns the by-pass backoff off for every store; and a
// gap at or above a positive period. That last one keeps the dispatch health interval, computed from the
// period (dispatchHealthInterval), covering a gap wait. A store that cannot rotate (MySQL) is accepted:
// the flag then does nothing, as --idle-pass-period does not either.
func validateIdlePassChunkGap(gap, period time.Duration) error {
	switch {
	case gap < 0:
		return fmt.Errorf("--idle-pass-chunk-gap %v is negative; use 0 for no gap or a positive duration below --idle-pass-period", gap)
	case gap > 0 && period == 0:
		return fmt.Errorf("--idle-pass-chunk-gap %v needs a positive --idle-pass-period: with --idle-pass-period 0 the worker keeps the per-tick idle backoff and never continues a pass", gap)
	case period > 0 && gap >= period:
		return fmt.Errorf("--idle-pass-chunk-gap %v is not below --idle-pass-period %v; a gap that long makes the dispatch loop look stale, use a shorter gap", gap, period)
	}
	return nil
}

// validateIdlePassPeriodPerTenant refuses a negative --idle-pass-period-per-tenant, and a positive one with
// --idle-pass-period 0 (the per-tick backoff has no period to scale). Zero is the flat period (cleat#4712).
func validateIdlePassPeriodPerTenant(perTenant, period time.Duration) error {
	switch {
	case perTenant < 0:
		return fmt.Errorf("--idle-pass-period-per-tenant %v is negative; use 0 for the flat --idle-pass-period or a positive duration", perTenant)
	case perTenant > 0 && period == 0:
		return fmt.Errorf("--idle-pass-period-per-tenant %v needs a positive --idle-pass-period: with --idle-pass-period 0 the worker keeps the per-tick idle backoff", perTenant)
	}
	return nil
}

// resolveCoverageControllerURL fills --coverage-controller-url from its environment
// variable when the flag is empty, as resolveDBURL does for the database URL.
func resolveCoverageControllerURL() {
	if *coverageControllerURL == "" {
		*coverageControllerURL = os.Getenv("CLEAT_COVERAGE_CONTROLLER_URL")
	}
}

// coverageEnrollmentTokenEnv names the bearer the worker presents to the controller. It
// is environment only, so it never appears in a process listing, and it is not
// CLEAT_INTERNAL_AUTH_KEY, which is the hold-veto secret.
const coverageEnrollmentTokenEnv = "CLEAT_COVERAGE_ENROLLMENT_TOKEN" //nolint:gosec // G101: the NAME of an environment variable, not a credential; the token is read from the environment at run time and is never held in source.

// coverageAdmissionTokenEnv names the per-lineage credential a co-located worker presents to
// the controller's admission routes (cleat#5142 D-I task 5). It is environment only, like the
// enrollment token, and is a different credential from it: the controller refuses to start
// when the two are equal, and so does this worker.
const coverageAdmissionTokenEnv = "CLEAT_COVERAGE_ADMISSION_TOKEN" //nolint:gosec // G101: the NAME of an environment variable, not a credential; the token is read from the environment at run time and is never held in source.

// validateCoverageConfig refuses an inconsistent registry-aware configuration at boot.
// An empty url is off: it accepts every combination except an alias that names a mode
// that is not on. The timeout is not checked while the url is empty: it carries a
// non-zero default, so "was it set" is not observable (see the PR's Deviations). It
// never echoes the url or the token.
func validateCoverageConfig(driver, shardsFile, pluginDSN, url, token, admissionToken, engineAlias, pluginAlias string, timeout time.Duration) error {
	if url == "" {
		switch {
		case engineAlias != "":
			return errors.New("--coverage-engine-alias requires --coverage-controller-url")
		case pluginAlias != "":
			return errors.New("--coverage-plugin-alias requires --coverage-controller-url")
		}
		return nil
	}
	if timeout <= 0 {
		return errors.New("--coverage-enrollment-timeout must be positive")
	}
	if driver == "mysql" {
		return errors.New("--coverage-controller-url is not supported with --driver=mysql: there is no coverage evidence schema for MySQL")
	}
	if _, err := schedulecoverage.NewClient(url, token); err != nil {
		if token == "" {
			return fmt.Errorf("--coverage-controller-url requires %s", coverageEnrollmentTokenEnv)
		}
		return fmt.Errorf("--coverage-controller-url: %w", err)
	}
	split := pluginDSN != ""
	switch {
	case split && pluginAlias == "":
		return errors.New("--plugin-db with --coverage-controller-url requires --coverage-plugin-alias")
	case !split && pluginAlias != "":
		return errors.New("--coverage-plugin-alias requires --plugin-db")
	case split && shardsFile == "" && engineAlias == "":
		return errors.New("an unsharded --plugin-db worker with --coverage-controller-url requires --coverage-engine-alias")
	case shardsFile != "" && engineAlias != "":
		return errors.New("--coverage-engine-alias is for an unsharded worker: a sharded worker's aliases are its shards-file names")
	case admissionToken != "" && (split || shardsFile != ""):
		return fmt.Errorf("%s is for a co-located worker (unsharded, no --plugin-db): a sharded or split worker can never hold positive coverage", coverageAdmissionTokenEnv)
	case admissionToken != "" && admissionToken == token:
		return fmt.Errorf("%s must differ from %s", coverageAdmissionTokenEnv, coverageEnrollmentTokenEnv)
	case !split && shardsFile == "" && (engineAlias != "") != (admissionToken != ""):
		return fmt.Errorf("a co-located worker names its lineage with --coverage-engine-alias and proves it with %s: set both or neither", coverageAdmissionTokenEnv)
	}
	return nil
}
