//go:build chaos && bench

package chaos

// The resident-run latency rows (residency_bench_common_test.go) measured on MySQL and SQL Server (cleat#4187). The PostgreSQL rows live in
// residency_bench_test.go, and these are the same rows — start, signal (held and suspended), timer, history (the signal row at K prior calls) and
// queries — on the two dialects that have no NOTIFY and no workflow_leases table. The rows, the arms, the path checks, the noise marking and the
// report are the common file's; this file supplies the store underneath and the cell's own database.
//
// Why a new file rather than a parameterised old one: every helper in residency_bench_test.go that touches the database is PostgreSQL-shaped —
// $1 placeholders, workflow_leases, workflow_payloads, ARRAY[] and ON CONFLICT in the deploy — and the precedent for porting a row is a separate
// file with its own helpers (signal_wake_dialects_bench_test.go:22). The PostgreSQL file keeps its SQL byte-identical so its rows stay comparable
// with the published ones.
//
// What is different here, and why:
//
//   - There is no workflow_leases table on either dialect: the lease columns are on workflow_instances, so the parked probe reads that (and on MySQL
//     names the tenant's database, because the base database carries the same schema with no rows and an unqualified read returns a silent zero).
//   - The rows run as the OWNER (root on MySQL, sa on SQL Server). The engine's RLS startup refusal is PostgreSQL-only, so a cell here does not get
//     an app role; the header records db_role and rls_applied, and the PR says so.
//   - On SQL Server every table is under an RLS policy keyed on SESSION_CONTEXT('tenant_id'), and a connection without it sees zero rows even as sa.
//     Every statement here runs on one pinned connection with the tenant set (swPin), so a run that is parked is SEEN to be parked.
//   - `done` is the worker's own API (GET /api/workflows/{id}) rather than a store query: awaitStatus joins workflow_leases and workflow_payloads,
//     neither of which exists here, and the API is dialect-independent and already proven on both by the signal-wake precedent.
//   - The queries row counts what each dialect can count (see dlDialect): statements from MySQL's Questions, batches from SQL Server's
//     Batch Requests/sec. A batch may carry more than one statement, so the units are named per dialect and never equated; both are instance-wide,
//     which is why the row measures the WAKE WINDOW and not a whole run cycle (the harness's parked probe polls the store every 10 ms).
//
// Run (one cell per invocation; it FAILS, and does not skip, when the DSN it was asked for is unset or unreachable):
//
//	CLEAT_TEST_MYSQL='root:<pw>@tcp(127.0.0.1:<port>)/mysql?tls=false&parseTime=true&multiStatements=true' \
//	CLEAT_BENCH_DIALECTS=mysql CLEAT_BENCH_IMAGE='mysql@sha256:…' CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-mysql-go.jsonl \
//	  go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyAcrossDialects$' -count=1 -timeout 170m -v
//
// Knobs: CLEAT_BENCH_DIALECTS (mysql, mssql; default: every dialect whose DSN is set; with CLEAT_BENCH_OUT set, exactly one cell must be selected —
// more than one is refused, because each cell creates its own output file and a second would truncate the first's rows), CLEAT_BENCH_IMAGE
// (required: the image and digest the server runs, recorded in the header), and every knob the common harness reads (CLEAT_BENCH_TRIALS, _REPS,
// _ROWS, _K, _OUT, _POLL, _NOISY_LOAD) plus CLEAT_CHAOS_GUEST (python needs CLEAT_CHAOS_GUEST_WASM as well, see env_test.go).
// CLEAT_CHAOS_RESIDENT_MAX_RUNS is NOT applied here: the arm's own flags are the only thing that decides residency, so a stale knob cannot turn
// the "on" arm into something other than the product default. The header records its value either way.

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/microsoft/go-mssqldb"
)

func TestBenchResidencyLatencyAcrossDialects(t *testing.T) {
	cfg := loadBenchConfig(t)
	want, err := parseBenchDialects(os.Getenv)
	if err != nil {
		t.Fatalf("UNMEASURED: %v. This is a failure of the invocation, not a result.", err)
	}
	cells, err := dlSelectCells(want, os.Getenv)
	if err != nil {
		t.Fatalf("UNMEASURED: %v. This is a failure of the invocation, not a result.", err)
	}
	if err := dlCheckOneOut(cfg.Out, cells); err != nil {
		t.Fatalf("UNMEASURED: %v. This is a failure of the invocation, not a result.", err)
	}
	// The image and digest are a precondition, not a note: a raw row that does not name the server it was measured on cannot be attributed, and
	// these are rows meant to be read by someone else.
	image := strings.TrimSpace(os.Getenv("CLEAT_BENCH_IMAGE"))
	if image == "" {
		t.Fatalf("UNMEASURED: set CLEAT_BENCH_IMAGE to the image and digest the server runs (docker image inspect --format '{{index .RepoTags 0}}@{{index .RepoDigests 0}}'), " +
			"so the rows this cell commits name their server. This is a failure of the invocation, not a result.")
	}
	bin, wasm := build(t) // no database is needed to build them: a dialect cell must not require a PostgreSQL DSN
	for _, d := range cells {
		d := d
		t.Run(fmt.Sprintf("dialect=%s/guest=%s", d.name, guestLanguage()), func(t *testing.T) { dlCell(t, d, cfg, bin, wasm, image) })
	}
}

// dlCell runs one dialect × guest cell: its own fresh database, three reps of the three arms on a worker each, and the rows the common file defines.
func dlCell(t *testing.T, d dlDialect, cfg benchConfig, bin string, wasm []byte, image string) {
	db, workerDSN := dlFreshDB(t, d)
	owner := swPin(t, d.swDialect, db)
	svc := newService(t)
	tag := fmt.Sprintf("%d", time.Now().Unix())
	store := &dlBenchStore{t: t, d: d, conn: owner, client: &http.Client{Timeout: 30 * time.Second}, workerDSN: workerDSN}
	// The known-positive runs BEFORE any worker exists, and only when the queries row is selected. Both counters are instance-wide, so every
	// statement on the server is in them: with a worker up, its migrations and its poll would sit beside the known statements and the control
	// would measure the machine, not the counter. A known-positive that fails does not kill the cell: rowQueries records the row UNMEASURED
	// with the reading that failed it, and the latency rows still run.
	var kp benchKP
	if cfg.Rows["queries"] {
		kp = benchKnownPositive(store, benchKPStatements)
	}
	sha := ""
	if out, err := exec.Command("git", "-C", tree(t), "rev-parse", "HEAD").Output(); err == nil {
		sha = strings.TrimSpace(string(out))
	}
	role := "owner (root)"
	if d.name == "mssql" {
		role = "owner (sa)"
	}
	// idle_pass_period and claim_across_tenants are the product defaults (cmd/cleat-worker/config.go:94,657): the cells do not pass either flag
	// on the command line. If a default changes, these two header values must be re-read from that file (or read from the worker) — the header
	// records what was in force, and a stale hardcoded copy would say a cell pinned something it did not.
	// The guest's own toolchain: "n/a" for Go and Python, and for a C# row the platform the pinned SDK container built for plus the image and
	// digest it is pinned to (tests/chaos/env_test.go reads the pin from the lock). Required by the guard below only for guest=csharp.
	guestPlatform, guestImage := guestToolchainProvenance(tree(t))
	header := map[string]any{"kind": "config", "tree_sha": sha, "trials": cfg.Trials, "reps": cfg.Reps, "ks": cfg.Ks,
		"guest": guestLanguage(), "dialect": d.name, "sql_driver": d.sqlDriver, "poll": cfg.Poll, "concurrency": 1,
		"noisy_load_threshold": cfg.NoisyLoad, "hardware": benchHardware(), "load_at_start": benchLoad(),
		"db_role": role, "rls_applied": d.name == "mssql",
		"idle_pass_period": "30s", "claim_across_tenants": true,
		"chaos_resident_max_runs_env": envOr("CLEAT_CHAOS_RESIDENT_MAX_RUNS", "unset"),
		"resident_knob_applied_as":    "the arm's own flags only; CLEAT_CHAOS_RESIDENT_MAX_RUNS is never applied here",
		"server_version":              dlServerVersion(t, d, owner), "image": image,
		"guest_build_platform": guestPlatform, "guest_sdk_image": guestImage}
	if cfg.Rows["queries"] {
		q, c := kp.Quantity, kp.Counter
		if q == "" {
			q = d.quantity
		}
		if c == "" {
			c = d.counter
		}
		header["queries_quantity"], header["queries_counter"] = q, c
		header["known_positive_delta"], header["known_positive_want"], header["read_overhead"] = kp.Delta, kp.Want, kp.Overhead
		if kp.Why != "" {
			header["known_positive_why"] = kp.Why
		}
	}
	if cfg.Rows["breakdown"] {
		addBenchBreakdownHeader(header, d.name, cfg)
	}
	// The guard is applied to the header this cell is about to write, not to a fixture: a key dropped here is a row nobody can attribute, and a
	// unit test over a hand-built header would still pass. The five queries keys are required only when the queries row is selected.
	if missing := benchHeaderMissing(header, cfg.Rows["queries"], cfg.Rows["breakdown"]); len(missing) > 0 {
		t.Fatalf("UNMEASURED: this cell's header is missing %v; a row published without it cannot be attributed", missing)
	}
	t.Logf("BENCH config: %v", header)

	var results []*benchSample
	var prev *worker
	key := ""
	launched := false
	breakdownWhy, breakdownDone := "", false
	for rep := 0; rep < cfg.Reps; rep++ {
		// Rotate the arm order each rep so drift in load lands on every arm.
		for i := range benchArms {
			arm := benchArms[(i+rep)%len(benchArms)]
			addr := freeLoopbackAddr(t)
			// Kill the previous arm's worker BEFORE clearing the rows: a run it left parked is claimable by the next worker and would consume one
			// of its --concurrency 1 slots, which would have the arm measuring a machine with another run on it. The first arm has nothing to
			// clear — the database is fresh (MySQL's tenant database is created by this worker's --migrate-on-start, so there is not even a table
			// to address yet).
			if prev != nil {
				prev.kill()
				prev = nil
			}
			if launched {
				if err := store.clearRuns(); err != nil {
					t.Fatalf("UNMEASURED: clearing the run rows before arm %s rep %d: %v", arm.name, rep, err)
				}
			}
			w := swLaunchWith(t, d.swDialect, bin, workerDSN, svc.srv.URL, addr, cfg.Poll, dlArmFlags(arm)...)
			prev = w
			launched = true
			benchAwaitAPI(t, addr, w)
			c := &benchCtx{t: t, svc: svc, store: store, addr: addr, key: key, arm: arm, rep: rep, cfg: cfg, tag: tag,
				client: &http.Client{Timeout: 30 * time.Second}, dialect: d.name, kp: kp, w: w}
			if key == "" {
				// The key is minted after the first start, because the mint needs the migrated schema and the default tenant row; the definition is
				// posted once too, since the database (and so the definition row) outlives every arm of the cell.
				key = swAPIKey(t, d.swDialect, bin, workerDSN, w)
				c.key = key
				dlDeploy(c, wasm)
			}
			store.apiAddr, store.apiKey = addr, key
			// The breakdown row's live-scrape known-positive runs after the definition exists, once, on the first arm; later contexts carry its
			// answer because each arm gets a fresh context.
			if cfg.Rows["breakdown"] {
				if !breakdownDone {
					breakdownWhy, breakdownDone = c.breakdownKnownPositive(), true
				}
				c.breakdownWhy = breakdownWhy
			}
			results = append(results, c.rows()...)
		}
	}
	if n := reportBench(t, cfg, header, results); n > 0 {
		t.Errorf("UNMEASURED: %d cell(s) could not establish their precondition (listed above); this run is not a result", n)
	}
}

// dlArmFlags is what the arm adds to a worker's command line. "on" and "on2" add NOTHING, which leaves the product default in force; only "off"
// names --resident-max-runs, and it names 0.
func dlArmFlags(arm benchArm) []string { return arm.flags }

// dlDatabaseName names the cell's database; dlDatabaseNameFor holds the sanitizing and the length cap (units file, so it is tested).
func dlDatabaseName() string {
	return dlDatabaseNameFor(os.Getenv("CLEW_SESSION"), time.Now().UnixNano())
}

// dlFreshDB creates the cell's database and returns an owner handle OPENED AGAINST IT (a handle left on mysql or master reads the empty base schema,
// which fails as "the run never parked" after the bound) plus the DSN the worker is given.
func dlFreshDB(t *testing.T, d dlDialect) (*sql.DB, string) {
	t.Helper()
	base := os.Getenv(d.envVar)
	name := dlDatabaseName()
	if !validDatabaseName.MatchString(name) {
		t.Fatalf("bad database name %q", name)
	}
	admin, err := sql.Open(d.sqlDriver, base)
	if err != nil {
		t.Fatalf("UNMEASURED: opening the %s owner DSN: %v", d.name, err)
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		t.Fatalf("UNMEASURED: the %s server is unreachable (%s is set but does not connect): %v", d.name, d.envVar, err)
	}
	if d.name == "mysql" {
		// The tenant database is ONE FIXED NAME, shared by every run against this server, and a parked run another run left there is claimable by
		// this cell's worker. Dropping it makes --migrate-on-start recreate and migrate it fresh (about 2 s).
		if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + dlTenantDatabase); err != nil {
			t.Fatalf("UNMEASURED: dropping the shared tenant database %s before the cell: %v", dlTenantDatabase, err)
		}
	}
	if _, err := admin.Exec(`CREATE DATABASE ` + name); err != nil {
		t.Fatalf("UNMEASURED: creating database %s on %s: %v", name, d.name, err)
	}
	workerDSN := swSwapDatabase(d.swDialect, base, name)
	owner, err := sql.Open(d.sqlDriver, workerDSN)
	if err != nil {
		t.Fatalf("UNMEASURED: opening the new %s database: %v", d.name, err)
	}
	// Cleanups run last-in-first-out: this one is registered before the worker's kill, so the worker is gone when the database is dropped.
	t.Cleanup(func() {
		owner.Close()
		a, err := sql.Open(d.sqlDriver, base)
		if err != nil {
			return
		}
		defer a.Close()
		if d.name == "mssql" {
			_, _ = a.Exec(`ALTER DATABASE ` + name + ` SET SINGLE_USER WITH ROLLBACK IMMEDIATE`)
		}
		_, _ = a.Exec(`DROP DATABASE ` + name)
		if d.name == "mysql" {
			_, _ = a.Exec(`DROP DATABASE IF EXISTS ` + dlTenantDatabase)
		}
	})
	return owner, workerDSN
}

// dlServerVersion is the server's own version string, for the header.
func dlServerVersion(t *testing.T, d dlDialect, conn *sql.Conn) string {
	t.Helper()
	q := `SELECT VERSION()`
	if d.name == "mssql" {
		q = `SELECT @@VERSION`
	}
	var v string
	if err := conn.QueryRowContext(context.Background(), q).Scan(&v); err != nil {
		return "unknown (" + q + " failed: " + err.Error() + ")"
	}
	if i := strings.IndexAny(v, "\n\r"); i > 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v
}

// dlDeploy posts the script guest as a definition through the worker's API, the way a client does. The direct INSERT the PostgreSQL harness uses
// cannot work here: MSSQL's entry_points is an nvarchar(max) and there is no ON CONFLICT, and the INSERT is refused by the RLS block predicate
// without a session context.
func dlDeploy(c *benchCtx, wasm []byte) {
	c.t.Helper()
	body, _ := json.Marshal(map[string]any{"name": "chaosscript", "wasm_bytes_base64": base64.StdEncoding.EncodeToString(wasm), "entry_points": []string{entryPoints()}})
	resp, raw, err := c.request(http.MethodPost, "/api/definitions", string(body))
	if err != nil {
		c.t.Fatalf("UNMEASURED: deploying the script guest on %s: %v", c.dialect, err)
	}
	if resp.StatusCode/100 != 2 {
		c.t.Fatalf("UNMEASURED: deploying the script guest on %s: HTTP %d: %s", c.dialect, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
}

// dlBenchStore answers the common rows' questions on MySQL and SQL Server. Every statement runs on ONE pinned connection (see swPin): on SQL Server
// the tables are RLS-filtered and a connection without SESSION_CONTEXT('tenant_id') sees zero rows even as sa, which would read as "not parked".
type dlBenchStore struct {
	t      *testing.T
	d      dlDialect
	conn   *sql.Conn
	client *http.Client
	// apiAddr and apiKey are set once the cell's worker is up: `done` asks the worker's own API, because awaitStatus joins workflow_leases and
	// workflow_payloads, which these dialects do not have.
	apiAddr, apiKey string
	// workerDSN names the CELL's database. The SQL Server store factory opens its per-tenant pool from this string
	// (engine/mssql_store.go:492-514), so a base server DSN naming master would read zero rows with no error.
	workerDSN string
	// The store-side history proxy (`breakdown` row), opened lazily through the factory the worker itself would use and held for the cell: the
	// closer is a LEASE, and EvictIdle closes the pool under a caller that does not hold it (engine/mysql_store.go:1308-1327).
	hist       engine.WorkflowStore
	histWhy    string
	histCloser io.Closer
	histMaster *sql.DB
}

// historyStore opens the store the worker itself would use, once, and keeps its lease for the cell.
//
//   - MySQL: the factory appends a per-tenant DATABASE name to the base DSN (engine/mysql_store.go:1049-1057), and the tenant's tables live in
//     cleat_00000000_… (dlTenantDatabase), not in the cell's own database. The pinned *sql.Conn this store probes with is on the cell's
//     database and cannot reach them, so a master handle plus the database-less DSN is required.
//   - SQL Server: the connStr selects the database, so this is the cell's own worker DSN, not the base server DSN whose default is master.
func (s *dlBenchStore) historyStore() (engine.WorkflowStore, string) {
	if s.hist != nil {
		return s.hist, ""
	}
	if s.histWhy != "" {
		return nil, s.histWhy
	}
	ctx := context.Background()
	var factory engine.StoreFactory
	switch s.d.name {
	case "mysql":
		base := os.Getenv(s.d.envVar)
		if strings.TrimSpace(base) == "" {
			s.histWhy = s.d.envVar + " is not set, so there is no store to open"
			return nil, s.histWhy
		}
		master, err := sql.Open(s.d.sqlDriver, base)
		if err != nil {
			s.histWhy = "opening the MySQL master handle: " + err.Error()
			return nil, s.histWhy
		}
		if err := master.Ping(); err != nil {
			_ = master.Close()
			s.histWhy = "connecting the MySQL master handle: " + err.Error()
			return nil, s.histWhy
		}
		s.histMaster = master
		factory = engine.NewMySQLStoreFactory(master, benchMySQLBaseDSN(base))
	case "mssql":
		if strings.TrimSpace(s.workerDSN) == "" {
			s.histWhy = "no worker DSN was recorded for this cell, and the SQL Server factory opens its pool from it"
			return nil, s.histWhy
		}
		factory = engine.NewMSSQLStoreFactory(s.workerDSN)
	default:
		s.histWhy = "no history proxy for dialect " + s.d.name
		return nil, s.histWhy
	}
	st, closer, err := factory.OpenStore(ctx, defaultTenant)
	if err != nil {
		if s.histMaster != nil {
			_ = s.histMaster.Close()
		}
		s.histWhy = "opening the " + s.d.name + " store for the history proxy: " + err.Error()
		return nil, s.histWhy
	}
	s.hist, s.histCloser = st, closer
	s.t.Cleanup(func() {
		_ = closer.Close()
		if s.histMaster != nil {
			_ = s.histMaster.Close()
		}
	})
	return st, ""
}

// loadHistory is the store-side proxy: the real WorkflowStore.LoadEventHistory against the run's own rows, reps times, while the run is parked.
// It is NOT the worker's read (which has no instrument anywhere) and not the run's cold-path cost: it is a median from the harness's own
// connection. The event count comes back so the caller gates it against K+3 independently — a mis-pointed connection returns 0 rows with no
// error on both of these dialects.
func (s *dlBenchStore) loadHistory(id string, k, reps int) (time.Duration, []float64, int, string) {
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
			return 0, vals, max(events, 0), fmt.Sprintf("the store proxy's LoadEventHistory (%s): %v", s.d.name, err)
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

func (s *dlBenchStore) suspendedNow(id string) (bool, string) {
	var n int
	if err := s.conn.QueryRowContext(context.Background(), dlParkedSQL(s.d), id).Scan(&n); err != nil {
		return false, "the parked query: " + err.Error()
	}
	return n > 0, ""
}

func (s *dlBenchStore) dueNow(id string) (bool, string) {
	var n int
	if err := s.conn.QueryRowContext(context.Background(), dlPathNowSQL(s.d), id).Scan(&n); err != nil {
		return false, "the path query: " + err.Error()
	}
	return n > 0, ""
}

// state is what a run that never parked looked like, in the precedent's shape: the status, who held it, its wake time and the server's clock. A
// probe that fails is returned, not swallowed: "the run never parked" and "the probe could not answer" are different findings.
func (s *dlBenchStore) state(id string) string {
	var status string
	var assigned sql.NullString
	var wake, now string
	q := `SELECT status, assigned_to, CAST(next_wake_at AS CHAR(40)), CAST(` + s.d.nowExpr + ` AS CHAR(40)) FROM ` + s.d.instances + ` WHERE id = ` + s.d.ph1
	ctx := context.Background()
	if err := s.conn.QueryRowContext(ctx, q, id).Scan(&status, &assigned, &wake, &now); err != nil {
		var seen []string
		rows, qerr := s.conn.QueryContext(ctx, `SELECT id, status FROM `+s.d.instances)
		if qerr != nil {
			seen = append(seen, "listing error: "+qerr.Error())
		} else {
			defer rows.Close()
			for rows.Next() {
				var id2, st2 string
				if rows.Scan(&id2, &st2) == nil {
					seen = append(seen, id2+"="+st2)
				}
			}
		}
		return fmt.Sprintf("its row could not be read: %v (instances in this database: %v)", err, seen)
	}
	return fmt.Sprintf("status=%s assigned_to=%q next_wake_at=%s now=%s", status, assigned.String, wake, now)
}

// done waits for the run to leave ready/running through the worker's own API, bounded at 90 s.
func (s *dlBenchStore) done(id string) bool {
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		req, err := http.NewRequest(http.MethodGet, "http://"+s.apiAddr+"/api/workflows/"+id, nil)
		if err != nil {
			return false
		}
		req.Header.Set("Authorization", "Bearer "+s.apiKey)
		resp, err := s.client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			continue
		}
		var out struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(body, &out) == nil && out.Status != "" && out.Status != "ready" && out.Status != "running" {
			return true
		}
	}
	return false
}

func (s *dlBenchStore) forget(id string) {
	for _, q := range dlForgetSQL(s.d) {
		_, _ = s.conn.ExecContext(context.Background(), q, id)
	}
}

// clearRuns deletes every run row at an arm start. A failure is returned: a DELETE that does not run leaves a claimable run behind, and the arm
// would measure a machine with somebody else's run on it.
func (s *dlBenchStore) clearRuns() error {
	for _, q := range dlClearRunsSQL(s.d) {
		if _, err := s.conn.ExecContext(context.Background(), q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

// resetCounter answers why it did not: neither dialect can zero its counter, and both are cumulative since server start. Every figure this row
// publishes is a DELTA between two reads, so a cumulative counter is what it wants — the answer is recorded in the row and is not a failure.
func (s *dlBenchStore) resetCounter() string {
	return "no reset on " + s.d.name + ": " + s.d.counter + " is cumulative since server start; every figure here is a delta between two reads"
}

func (s *dlBenchStore) counterRead() (float64, string, string, string) {
	ctx := context.Background()
	switch s.d.name {
	case "mysql":
		var name, val string
		if err := s.conn.QueryRowContext(ctx, `SHOW GLOBAL STATUS LIKE 'Questions'`).Scan(&name, &val); err != nil {
			return 0, "", "", "SHOW GLOBAL STATUS LIKE 'Questions': " + err.Error()
		}
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return 0, "", "", "Questions returned " + strconv.Quote(val) + ", which is not a number: " + err.Error()
		}
		return f, s.d.quantity, s.d.counter, ""
	case "mssql":
		var n sql.NullInt64
		if err := s.conn.QueryRowContext(ctx, `SELECT SUM(CAST(cntr_value AS bigint)) FROM sys.dm_os_performance_counters
			WHERE counter_name = 'Batch Requests/sec' AND object_name LIKE '%SQL Statistics%'`).Scan(&n); err != nil {
			return 0, "", "", "reading Batch Requests/sec (needs VIEW SERVER STATE): " + err.Error()
		}
		if !n.Valid {
			return 0, "", "", "Batch Requests/sec returned no row: this instance does not expose the SQL Statistics counters"
		}
		return float64(n.Int64), s.d.quantity, s.d.counter, ""
	}
	return 0, "", "", "no counter is defined for dialect " + s.d.name
}

// roleFiltered is false on both: these counters cover the whole instance, so the harness's own statements are in them and the row must say so. That
// is why it measures the wake window and reads both the counter's own cost and the idle rate out of it rather than publishing a total.
func (s *dlBenchStore) roleFiltered() bool { return false }

func (s *dlBenchStore) probe(n int) string {
	for i := 0; i < n; i++ {
		var one int
		if err := s.conn.QueryRowContext(context.Background(), `SELECT 1`).Scan(&one); err != nil {
			return fmt.Sprintf("known statement %d of %d: %v", i+1, n, err)
		}
	}
	return ""
}

// predecessor is nil: this dialect published no row before this file, so there are no older numbers to keep beside the per-wake figure.
func (s *dlBenchStore) predecessor(benchQueries) (map[string]any, string) { return nil, "" }

// A queries row whose known-positive failed is UNMEASURED with the reading that failed it: it is never a zero, and it does not kill the cell's
// latency rows (the callers do not Fatalf on kp.Why; they pass kp through to the row). This exercises the branch that the callers used to make
// unreachable by failing before any row ran.
func TestRowQueriesReportsAnUnreadableKnownPositiveAsUnmeasured(t *testing.T) {
	why := "the known-positive failed: 20 statements were issued and Questions rose by 0, want 20 to 20"
	c := &benchCtx{t: t, cfg: benchConfig{Rows: benchKnownRows}, kp: benchKP{Want: benchKPStatements, Why: why}}
	s := c.rowQueries(2)
	if s.Unmeasured == "" || !strings.Contains(s.Unmeasured, why) {
		t.Errorf("unreadable known-positive: Unmeasured = %q, want the reason %q", s.Unmeasured, why)
	}
	if len(s.MS) != 0 {
		t.Errorf("unreadable known-positive published samples %v, want none", s.MS)
	}
	if s.Summary != "" {
		t.Errorf("unreadable known-positive rendered a summary %q, want none", s.Summary)
	}
}
