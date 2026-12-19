//go:build chaos && bench

package chaos

// A repeatable latency benchmark for the resident-run path (cleat#4187, the BENCHMARK half; the tuning half is not here and no residency constant is changed by anything in this file).
//
// Real cleat-worker binary, real PostgreSQL, the recording guest service of this harness, one worker at a time, --concurrency 1 and the production --poll of 500 ms. Each worker runs with
// residency ON at the product defaults ("on"), with residency OFF (--resident-max-runs 0, "off"), and ON a second time ("on2"): on2 is the same configuration as "on" run at
// another point in the same run. Its gap to "on" is printed as a DESCRIPTION of how far two runs of one thing differ here, and is not a threshold: under no effect off and on2 are exchangeable.
// What is claimed is the separation of the per-rep medians (do all R off reps lie on one side of all 2R on/on2 reps? p = 2/C(3R,R) under no effect, 1/42 at R = 3).
//
// Rows (each one a table below, one line per arm):
//
//	start     the API start's request to the guest's first call arriving at the service.
//	signal    the signal's HTTP commit to the guest's next call, after the run has parked: held (a wait inside the 10 s window, ON) and suspended (a wait past it, ON; every wait, OFF).
//	timer     a sleep of D: the next call's arrival minus the previous one's, minus D.
//	history   the signal row again, with K calls in the history before the wait: what replay costs as a run grows, and what holding it saves.
//	queries   statements the worker's role executes per WAKE, from pg_stat_statements (the counter is read just before the signal and again at the guest's next step), with the
//	          older per-run-cycle figures kept beside them. Without the extension the row is UNMEASURED, and says so; it is never a zero.
//
// How noise is kept visible: trial 0 of every cell is discarded (it compiles the module); the arms are rotated across reps, never run all-ON then all-OFF, so drift lands on every arm;
// the per-rep medians and their range are printed beside the pooled percentiles; the load average is read before and after every cell and a cell above the core count is marked NOISY; a
// trial whose run did not take the path the cell is about (held when it should be suspended, or the reverse; read per trial in EVERY row, never assumed) is EXCLUDED and counted, never averaged in; a cell that cannot establish its
// precondition is UNMEASURED with the reason. A p99 over fewer than 100 samples is a maximum, and the line says so.
//
// The rows, the arms and the report are in residency_bench_common_test.go, shared with the MySQL and SQL Server rows (residency_bench_dialects_test.go); this file keeps the
// PostgreSQL store — every SQL literal it ran before the extraction, byte-identical, so the rows stay comparable with the 2026-11-26 ones — and the run.
//
// Run:
//
//	CLEAT_CRASH_DB='postgres://…' go test -tags 'chaos bench' ./tests/chaos -run TestBenchResidencyLatencyOnPostgres -count=1 -timeout 180m -v
//
// The knob parser, the percentile and median, and the rank-separation rule, with their tests, are in residency_bench_units_test.go behind `chaos` alone, so the Chaos jobs compile
// them (cleat#4493); this file keeps the benchmark itself.
//
// Knobs (environment): CLEAT_BENCH_TRIALS (default 30, per fast cell, after the discarded first), CLEAT_BENCH_REPS (default 3), CLEAT_BENCH_ROWS (default "start,signal,timer,history,queries"),
// CLEAT_BENCH_K (default "0,10,100,500"), CLEAT_BENCH_OUT (a file; one JSON object per cell and rep, plus a header with the configuration), CLEAT_BENCH_NOISY_LOAD (default: the core count),
// CLEAT_BENCH_IMAGE (the PostgreSQL image and digest, for the header; required — a row that does not name its server is refused). CLEAT_CHAOS_GUEST=python runs the same rows with the Python
// guest and CLEAT_CHAOS_GUEST=csharp with the C# one (tests/chaos/README.md, "The C# guest"), as the rest of this harness does.

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

func benchAPIKey(t *testing.T, bin string) string {
	t.Helper()
	var last string
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		out, err := exec.Command(bin, "--driver=postgres", "--db="+appDSN(t), "--generate-api-key="+defaultTenant).CombinedOutput()
		last = string(out)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "Key:") {
				if f := strings.Fields(line); len(f) == 2 {
					return f[1]
				}
			}
		}
	}
	t.Fatalf("UNMEASURED: no API key could be minted:\n%s", last)
	return ""
}

// ---- the PostgreSQL store: every statement the rows run on this dialect, unchanged from before the extraction

// pgBenchStore answers the common rows' questions on PostgreSQL. Its SQL literals are the ones this file ran before the extraction, byte-identical,
// so the published 2026-11-26 rows stay comparable with the ones it produces.
type pgBenchStore struct {
	t      *testing.T
	db     *sql.DB
	app    *sql.DB // the worker's own role, for the known-positive: the counter is role-filtered
	role   string
	ssWhy  string
	appWhy string
	// The store-side history proxy (the `breakdown` row). It is opened lazily, once, through the factory the worker itself would use, and
	// its lease is held for the whole cell: a caller that holds a store for an unbounded time must hold the lease for exactly as long or
	// EvictIdle closes the pool underneath it (engine/mysql_store.go:1308-1327). PostgreSQL's closer is a no-op, but the shape is the same on
	// all three dialects so the row does not have to know which it is talking to.
	hist       engine.WorkflowStore
	histWhy    string
	histCloser io.Closer
}

func newPGBenchStore(t *testing.T, db *sql.DB) *pgBenchStore {
	t.Helper()
	u, err := url.Parse(appDSN(t))
	if err != nil || u.User == nil {
		t.Fatalf("UNMEASURED: cannot tell the worker's database role from the DSN")
	}
	s := &pgBenchStore{t: t, db: db, role: u.User.Username()}
	if why := benchPGSS(db); why != "" {
		s.ssWhy = "pg_stat_statements not available: " + why
	}
	// The counter is filtered to the WORKER's role, so a statement issued as the owner moves nothing: the known-positive has to run as that role,
	// or it would read 0 for a source that works. The connection is opened and pinged here, before any counter read, so its own handshake
	// statements are outside the measured window.
	app, err := sql.Open("postgres", appDSN(t))
	if err != nil {
		s.appWhy = "opening a connection as the worker's own role: " + err.Error()
	} else if err := app.Ping(); err != nil {
		s.appWhy = "connecting as the worker's own role (cleat_app): " + err.Error()
	} else {
		s.app = app
		t.Cleanup(func() { app.Close() })
	}
	return s
}

func (s *pgBenchStore) suspendedNow(id string) (bool, string) {
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM workflow_leases WHERE id = $1 AND status = 'ready' AND assigned_to IS NULL AND next_wake_at > now() + interval '2 seconds'`, id).Scan(&n); err != nil {
		return false, "the parked query: " + err.Error()
	}
	return n > 0, ""
}

func (s *pgBenchStore) dueNow(id string) (bool, string) {
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM workflow_leases WHERE id = $1 AND status = 'ready' AND assigned_to IS NULL AND next_wake_at > now()`, id).Scan(&n); err != nil {
		return false, "the path query: " + err.Error()
	}
	return n > 0, ""
}

func (s *pgBenchStore) state(id string) string {
	var status string
	var assigned sql.NullString
	var wake time.Time
	if err := s.db.QueryRow(`SELECT status, assigned_to, next_wake_at FROM workflow_leases WHERE id = $1`, id).Scan(&status, &assigned, &wake); err != nil {
		return "its lease row could not be read: " + err.Error()
	}
	return fmt.Sprintf("status=%s assigned_to=%q next_wake_at=%s", status, assigned.String, wake.UTC().Format(time.RFC3339Nano))
}

func (s *pgBenchStore) done(id string) bool {
	_, _, _, ok := awaitStatus(s.db, id, 60*time.Second, func(s string) bool { return s != "ready" && s != "running" })
	return ok
}

func (s *pgBenchStore) forget(id string) {
	_, _ = s.db.Exec(`DELETE FROM event_history WHERE workflow_id = $1`, id)
	_, _ = s.db.Exec(`DELETE FROM workflow_instances WHERE id = $1`, id)
}

func (s *pgBenchStore) resetCounter() string {
	if s.ssWhy != "" {
		return s.ssWhy
	}
	if _, err := s.db.Exec(`SELECT pg_stat_statements_reset()`); err != nil {
		return "pg_stat_statements_reset: " + err.Error()
	}
	return ""
}

func (s *pgBenchStore) counterRead() (float64, string, string, string) {
	if s.ssWhy != "" {
		return 0, "", "", s.ssWhy
	}
	var n sql.NullFloat64
	if err := s.db.QueryRow(`SELECT sum(s.calls) FROM pg_stat_statements s JOIN pg_roles r ON r.oid = s.userid WHERE r.rolname = $1`, s.role).Scan(&n); err != nil {
		return 0, "", "", "reading the role-filtered call sum: " + err.Error()
	}
	return n.Float64, "statements", "pg_stat_statements calls by the worker's role", ""
}

// roleFiltered is true: the sum is by the worker's own role, so the harness's polling (which connects as the owner) cannot appear in it.
func (s *pgBenchStore) roleFiltered() bool { return true }

func (s *pgBenchStore) probe(n int) string {
	if s.app == nil {
		return s.appWhy
	}
	for i := 0; i < n; i++ {
		var one int
		if err := s.app.QueryRow(`SELECT 1`).Scan(&one); err != nil {
			return fmt.Sprintf("known statement %d of %d: %v", i+1, n, err)
		}
	}
	return ""
}

// historyStore opens the store the worker itself would use — cleat_app, schema public (cmd/cleat-worker/config.go:393) — once per cell, so the
// proxy's reads run through the RLS path (engine/db.go:356-385) rather than as the owner. Its lease is held for the cell.
func (s *pgBenchStore) historyStore() (engine.WorkflowStore, string) {
	if s.hist != nil {
		return s.hist, ""
	}
	if s.histWhy != "" {
		return nil, s.histWhy
	}
	if s.app == nil {
		s.histWhy = "the cleat_app handle is not open: " + s.appWhy
		return nil, s.histWhy
	}
	st, closer, err := engine.NewPostgresStoreFactory(s.app, "public").OpenStore(context.Background(), defaultTenant)
	if err != nil {
		s.histWhy = "opening a store as cleat_app: " + err.Error()
		return nil, s.histWhy
	}
	s.hist, s.histCloser = st, closer
	s.t.Cleanup(func() { _ = closer.Close() })
	return st, ""
}

// loadHistory is the store-side proxy: the real WorkflowStore.LoadEventHistory against the run's own rows, reps times, while the run is parked.
// It is NOT the worker's read (which has no instrument at all) and it is not the run's cold-path cost: it is a median from the harness's
// connection. The event count is returned so the caller can gate it against K+3 independently — a read through a mis-pointed connection
// returns zero rows with no error.
func (s *pgBenchStore) loadHistory(id string, k, reps int) (time.Duration, []float64, int, string) {
	st, why := s.historyStore()
	if why != "" {
		return 0, nil, 0, why
	}
	var durs []time.Duration
	var vals []float64
	events := -1
	for i := 0; i < reps; i++ {
		start := time.Now()
		hs, err := st.LoadEventHistory(context.Background(), id)
		d := time.Since(start)
		if err != nil {
			return 0, vals, max(events, 0), fmt.Sprintf("the store proxy's LoadEventHistory (postgres): %v", err)
		}
		if events < 0 {
			events = len(hs)
		} else if len(hs) != events {
			return 0, vals, events, fmt.Sprintf("the store proxy's own reads disagree on the history length: %d then %d", events, len(hs))
		}
		durs = append(durs, d)
		vals = append(vals, float64(d.Microseconds())/1000)
	}
	if len(durs) == 0 {
		return 0, nil, 0, "the store proxy took no readings"
	}
	return benchMedian(durs), vals, events, ""
}

// predecessor keeps the numbers this row published before the extraction, which are a different quantity over a different window: statements per
// whole RUN CYCLE (start, park, signal, resume and finish), not per wake window. They are kept because rows published against them exist; they are
// never comparable with the per-wake figure beside them, and the text says so. The per-cycle figures are total/waits, which is what this file
// computed before the extraction: it never subtracted the idle rate per cycle then, and inventing a subtraction now would make them incomparable
// with the rows already published against them.
func (s *pgBenchStore) predecessor(q benchQueries) (map[string]any, string) {
	if q.Waits <= 0 {
		return nil, ""
	}
	perCycle := q.Total / float64(q.Waits)
	extra := map[string]any{
		"statements_total":               q.Total,
		"statements_per_wait_raw":        perCycle,
		"idle_statements_per_second":     q.Idle,
		"statements_per_wait_minus_idle": perCycle - q.Idle*q.Wall/float64(q.Waits),
	}
	text := fmt.Sprintf("legacy per RUN CYCLE (not per wake): statements/wait raw %.1f, minus idle %.1f (idle %.1f/s over %.0fs, %d waits) — a different quantity over a different window",
		perCycle, extra["statements_per_wait_minus_idle"], q.Idle, q.Wall, q.Waits)
	return extra, text
}

// ---- row: queries source on this dialect

func benchPGSS(db *sql.DB) string {
	if _, err := db.Exec(`CREATE EXTENSION IF NOT EXISTS pg_stat_statements`); err != nil {
		return "CREATE EXTENSION pg_stat_statements: " + err.Error()
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pg_stat_statements`).Scan(&n); err != nil {
		return "reading pg_stat_statements (is it in shared_preload_libraries?): " + err.Error()
	}
	return ""
}

// pgServerVersion is the server's own version string, for the header: a row that does not name the server it was measured on is a number without a
// provenance.
func pgServerVersion(db *sql.DB) string {
	var v string
	if err := db.QueryRow(`SELECT version()`).Scan(&v); err != nil {
		return "unknown (SELECT version() failed: " + err.Error() + ")"
	}
	if i := strings.Index(v, " on "); i > 0 {
		v = v[:i]
	}
	return v
}

func TestBenchResidencyLatencyOnPostgres(t *testing.T) {
	cfg := loadBenchConfig(t)
	env := newEnv(t)
	store := newPGBenchStore(t, env.db)
	// The known-positive is the queries row's precondition, run only when that row is selected. A failed one does not kill the cell: rowQueries
	// records the row UNMEASURED with the reading that failed it, and the start/signal/timer/history rows still run (the behaviour this harness
	// had before the extraction).
	var kp benchKP
	if cfg.Rows["queries"] {
		kp = benchKnownPositive(store, benchKPStatements)
	}
	tag := fmt.Sprintf("%d", time.Now().Unix())
	gitSHA := ""
	if out, err := exec.Command("git", "-C", tree(t), "rev-parse", "HEAD").Output(); err == nil {
		gitSHA = strings.TrimSpace(string(out))
	}
	// idle_pass_period and claim_across_tenants are the product defaults (cmd/cleat-worker/config.go:94,657); the cells do not pass either flag.
	// The guest's own toolchain is "n/a" for Go and Python and, for a C# row, the platform the pinned SDK container built for and the image and
	// digest it is pinned to (tests/chaos/env_test.go reads them from the lock); the guard below requires both only for guest=csharp.
	guestPlatform, guestImage := guestToolchainProvenance(tree(t))
	header := map[string]any{"kind": "config", "tree_sha": gitSHA, "trials": cfg.Trials, "reps": cfg.Reps, "ks": cfg.Ks, "guest": guestLanguage(), "dialect": "postgres",
		"sql_driver": "postgres", "poll": cfg.Poll, "concurrency": 1, "noisy_load_threshold": cfg.NoisyLoad, "hardware": benchHardware(), "load_at_start": benchLoad(),
		"chaos_resident_max_runs_env": envOr("CLEAT_CHAOS_RESIDENT_MAX_RUNS", "unset"),
		"db_role":                     "cleat_app (the worker's own role; the harness's reads are outside the counter)",
		"rls_applied":                 true, "idle_pass_period": "30s", "claim_across_tenants": true,
		"server_version": pgServerVersion(env.db), "image": os.Getenv("CLEAT_BENCH_IMAGE"),
		"guest_build_platform": guestPlatform, "guest_sdk_image": guestImage}
	if cfg.Rows["queries"] {
		q, c := kp.Quantity, kp.Counter
		if q == "" {
			q = "statements"
		}
		if c == "" {
			c = "pg_stat_statements calls by the worker's role"
		}
		header["queries_quantity"], header["queries_counter"] = q, c
		header["known_positive_delta"], header["known_positive_want"], header["read_overhead"] = kp.Delta, kp.Want, kp.Overhead
		if kp.Why != "" {
			header["known_positive_why"] = kp.Why
		}
	}
	if cfg.Rows["breakdown"] {
		addBenchBreakdownHeader(header, "postgres", cfg)
	}
	// The header guard, which until now only the dialect cell called: a PostgreSQL row is the FIRST cell in the campaign order and the one most
	// likely to be published, so a pg row that omitted the platform and image its guest was built from had no guard at all. It is applied to
	// the header this cell is about to write, not to a fixture, and it touches no SQL.
	if missing := benchHeaderMissing(header, cfg.Rows["queries"], cfg.Rows["breakdown"]); len(missing) > 0 {
		t.Fatalf("UNMEASURED: this cell's header is missing %v; a row published without it cannot be attributed", missing)
	}
	t.Logf("BENCH config: %v", header)

	var results []*benchSample
	// The breakdown row's live-scrape known-positive, measured once on the first arm and carried into every later context: a scrape that cannot
	// see a fresh run's claims, WASM load, replay and finalize cannot measure a wake's either.
	breakdownWhy, breakdownDone := "", false
	for rep := 0; rep < cfg.Reps; rep++ {
		// Rotate the arm order each rep so drift in load lands on every arm.
		for i := range benchArms {
			arm := benchArms[(i+rep)%len(benchArms)]
			queue := fmt.Sprintf("bench-%s-%s-r%d", tag, arm.name, rep)
			addr := freeLoopbackAddr(t)
			deploy(t, env.db, env.wasm, queue)
			w := startWorker(t, env.bin, queue, env.svc.srv.URL, append([]string{"--api-addr", addr, "--poll", cfg.Poll}, arm.flags...)...)
			benchAwaitAPI(t, addr, w)
			c := &benchCtx{t: t, svc: env.svc, store: store, addr: addr, key: benchAPIKey(t, env.bin), arm: arm, rep: rep, cfg: cfg, tag: tag,
				client: &http.Client{Timeout: 30 * time.Second}, dialect: "postgres", kp: kp, w: w}
			if cfg.Rows["breakdown"] {
				if !breakdownDone {
					breakdownWhy, breakdownDone = c.breakdownKnownPositive(), true
				}
				c.breakdownWhy = breakdownWhy
			}
			results = append(results, c.rows()...)
			w.kill()
		}
	}
	if n := reportBench(t, cfg, header, results); n > 0 {
		t.Errorf("UNMEASURED: %d cell(s) could not establish their precondition (listed above); this run is not a result", n)
	}
}
