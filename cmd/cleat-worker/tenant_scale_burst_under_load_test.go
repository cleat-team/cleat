//go:build tenantscale

package main

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4712, the burst under load. tenant_scale_burst_test.go measured the no-sleep pass burst on an
// otherwise idle database, probing with SELECT 1. This file measures what it named as missing: the same
// burst while the database serves a stated concurrent workload (arm B), and with two workers bursting at
// once (arm M). It reuses that file's rigs and helpers and edits none of them.
//
// Per N, after the cold passes and a refresh pass, one series of fixed-length windows, each with the load
// generator running throughout:
//
//	C B S M C B S M ... C     (the order of the four within a round is shuffled, seeded, and recorded in a
//	                          round_order row)  C = nothing else runs (control), S = the harness spins one core and touches no
//	                          database, B = one worker ticks back to back,
//	                          M = two workers tick back to back at once (their tick intervals are recorded,
//	                          and an M window only counts when they overlapped), then a known-positive window
//
// The load generator is open-loop: ULOAD_WORKERS goroutines each issue one query every 1/ULOAD_QPS_EACH s
// from a fixed schedule, and a query's latency is measured from its SCHEDULED start, so a stalled server
// shows as queueing delay and not as a quietly lower offered rate. The mix is 80% read of one row by primary
// key and 20% update of one row, on a table the harness creates (ul_load, 10,000 rows) on a pool of its own.
// The statistic is the load generator's p99 per window and pooled per kind, against the CONTROL SPREAD, the
// range of the per-window p99 of the control windows. Host CPU (this process's CPU time, and the host load
// average) is recorded per window, because the harness, the load generator and the database share one host.
//
//	CLEAT_TEST_POSTGRES=<dsn> (or CLEAT_TEST_MSSQL=<dsn>) ULOAD_RUN=pg1 ULOAD_OUT=rows.txt ULOAD_N=1000,10000 \
//	  go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstUnderLoadPostgres -count=1 -v -timeout 150m
//
// docs/design/idle-pass-burst-under-load.sh starts the database containers and runs this.

type ulDB struct {
	dialect  string
	ddl      []string // creates and seeds ul_load, on the owner connection
	owner    *sql.DB
	loadPool func() *sql.DB
	selQ     string // one row by id
	updQ     string // one row by id
	heavy    string // CPU-bound, for the known-positive
	logins   func() int64
	// secondRig is the rig the second worker uses: its own pool and factory where the dialect allows.
	secondRig func() (r *hbRig, own string)
}

func TestTenantScaleBurstUnderLoadPostgres(t *testing.T) {
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
		t.Fatal("-tags tenantscale is the request to measure, and neither CLEAT_TEST_POSTGRES nor CLEAT_TEST_DB is set")
	}
	owner := testutil.ScratchDatabase(t, testutil.DialectPostgres, "cleat_ts_ul")
	owner.SetMaxOpenConns(16)
	rlsDB := testutil.OpenPostgresRLSTestDB(t, owner)
	rlsDB.SetMaxOpenConns(40)
	rig := postgresHBRig(t, owner, rlsDB, true, scaleTenant(1))
	runUnderLoad(t, rig, ulDB{
		dialect: "postgres", owner: owner,
		ddl: []string{
			`CREATE TABLE ul_load (id bigint PRIMARY KEY, v bigint NOT NULL, pad text NOT NULL)`,
			`INSERT INTO ul_load SELECT i, 0, repeat('x', 80) FROM generate_series(1, 10000) i`,
		},
		loadPool: func() *sql.DB { return nil }, // opened by runUnderLoad as the scratch database's owner
		selQ:     `SELECT v FROM ul_load WHERE id = $1`, updQ: `UPDATE ul_load SET v = v + 1 WHERE id = $1`,
		heavy:  `SELECT sum(i) FROM generate_series(1, 30000000) i`,
		logins: func() int64 { return -1 },
		secondRig: func() (*hbRig, string) {
			return postgresHBRig(t, owner, testutil.OpenPostgresRLSTestDB(t, owner), true, scaleTenant(1)), "own_pool_and_factory"
		},
	})
}

func TestTenantScaleBurstUnderLoadSQLServer(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Fatal("-tags tenantscale is the request to measure, and CLEAT_TEST_MSSQL is not set")
	}
	rigTenant := fmt.Sprintf("00000001-0000-4000-8000-%012x", (uint64(os.Getpid())<<32|uint64(time.Now().UnixNano())&0xffffffff)&0xffffffffffff)
	rig := mssqlHBRigWith(t, rigTenant, false)
	t.Logf("scratch database for this invocation: cleat_hb_%s_test", rigTenant[len(rigTenant)-12:])
	runUnderLoad(t, rig, ulDB{
		dialect: "sqlserver", owner: rig.db,
		ddl: []string{
			`CREATE TABLE ul_load (id bigint PRIMARY KEY, v bigint NOT NULL, pad varchar(100) NOT NULL)`,
			`INSERT INTO ul_load SELECT TOP 10000 ROW_NUMBER() OVER (ORDER BY (SELECT NULL)), 0, REPLICATE('x', 80) FROM sys.all_objects a, sys.all_objects b`,
		},
		loadPool: func() *sql.DB { return rig.newPool(t) },
		selQ:     `SELECT v FROM ul_load WHERE id = @p1`, updQ: `UPDATE ul_load SET v = v + 1 WHERE id = @p1`,
		heavy: `SELECT COUNT_BIG(*) FROM (SELECT TOP 4000000 1 AS x FROM sys.all_objects a, sys.all_objects b, sys.all_objects c) z`,
		logins: func() int64 {
			var n int64
			if err := rig.db.QueryRow(`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = 'Logins/sec' AND object_name LIKE '%General Statistics%'`).Scan(&n); err != nil {
				return -1
			}
			return n
		},
		// mssqlHBRigWith creates a database per call, so a second rig would be a second database. The
		// second worker shares the rig's factory (and so its per-tenant pools): reported on every row.
		secondRig: func() (*hbRig, string) { return rig, "shared_pools_and_factory" },
	})
}

// ---- measurement ----

// ulLoad is the open-loop load generator.
type ulLoad struct {
	pool          *sql.DB
	sel, upd      string
	workers       int
	qpsEach       int
	rows          int
	writePermille int
	// do issues one query; nil means the pool and the two statements above. A test replaces it.
	do func(ctx context.Context, write bool, id int) error
}

// ulDrain is how long after the arrival horizon an in-flight query may run before its context is cancelled.
var ulDrain = 5 * time.Second

// run starts the generator, calls work (which must itself take the window's length), and returns every
// successful query's latency (from its scheduled start), the failed count and the offered count.
//
// The arrival horizon is fixed: each worker owns the slots t0+offset+i*gap that fall before t0+window. A slot
// is OFFERED whether or not it was issued. A slot still pending when the worker stops (the worker was held up
// by a slow query, or the window ended) is counted as offered AND failed, so a sustained stall shows as a
// failure and censors the percentile (ulCens counts a failure as the slowest), and cannot disappear from it.
// An in-flight query is cancelled ulDrain after the horizon, and counts as failed; the window is therefore
// held open by at most window+ulDrain, never by the outer test timeout.
func (g *ulLoad) run(seed int64, window time.Duration, work func()) (lats []time.Duration, errs, offered int) {
	do := g.do
	if do == nil {
		do = func(ctx context.Context, write bool, id int) error {
			if write {
				_, err := g.pool.ExecContext(ctx, g.upd, id)
				return err
			}
			var v int64
			return g.pool.QueryRowContext(ctx, g.sel, id).Scan(&v)
		}
	}
	var mu sync.Mutex
	stop := make(chan struct{})
	var wg sync.WaitGroup
	t0 := time.Now()
	horizon := t0.Add(window)
	ctx, cancel := context.WithDeadline(context.Background(), horizon.Add(ulDrain))
	defer cancel()
	gap := time.Second / time.Duration(g.qpsEach)
	for i := 0; i < g.workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed + int64(i)))
			next := t0.Add(time.Duration(i) * gap / time.Duration(g.workers))
			var local []time.Duration
			e, off := 0, 0
			stopped := false
			for next.Before(horizon) && !stopped {
				if d := time.Until(next); d > 0 {
					select {
					case <-stop:
						stopped = true
						continue
					case <-time.After(d):
					}
				}
				intended := next
				next = next.Add(gap)
				id := rng.Intn(g.rows) + 1
				err := do(ctx, rng.Intn(1000) < g.writePermille, id)
				off++
				if err != nil {
					e++
				} else {
					local = append(local, time.Since(intended))
				}
			}
			// slots before the horizon that were never issued: offered, and failed
			for ; next.Before(horizon); next = next.Add(gap) {
				off++
				e++
			}
			mu.Lock()
			lats = append(lats, local...)
			errs += e
			offered += off
			mu.Unlock()
		}(i)
	}
	work()
	close(stop)
	wg.Wait()
	return sortedDur(lats), errs, offered
}

func ulCPU() time.Duration {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return -1
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func runUnderLoad(t *testing.T, rig *hbRig, db ulDB) {
	ns := scaleInts(t, "ULOAD_N", []int{1000})
	k := scaleInts(t, "ULOAD_K", []int{defaultClaimTenantsPerTick})[0]
	rounds := scaleInts(t, "ULOAD_ROUNDS", []int{4})[0]
	window := time.Duration(scaleInts(t, "ULOAD_WINDOW", []int{10})[0]) * time.Second
	lworkers := scaleInts(t, "ULOAD_WORKERS", []int{8})[0]
	qpsEach := scaleInts(t, "ULOAD_QPS_EACH", []int{40})[0]
	maxMin := scaleInts(t, "ULOAD_MAX_MINUTES", []int{100000})[0]
	run := os.Getenv("ULOAD_RUN")
	if run == "" {
		run = "unlabelled"
	}
	started := time.Now()
	rows := &scaleRows{t: t}
	if p := os.Getenv("ULOAD_OUT"); p != "" {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		rows.out = f
	}
	row := func(f ...any) { rows.row(append([]any{"run=" + run}, f...)...) }

	for _, q := range db.ddl {
		if _, err := db.owner.Exec(q); err != nil {
			t.Fatalf("creating the load table: %v", err)
		}
	}
	loadPool := db.loadPool()
	if loadPool == nil {
		// PostgreSQL: the load runs on a pool of its own, as the owner of the scratch database.
		var name string
		if err := db.owner.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
			t.Fatal(err)
		}
		p, err := sql.Open("postgres", pgDSNFor(name))
		if err != nil {
			t.Fatal(err)
		}
		p.SetMaxOpenConns(lworkers + 2)
		t.Cleanup(func() { _ = p.Close() })
		loadPool = p
	}
	// database/sql keeps 2 idle connections by default; with more concurrent queries than that the pool closes
	// and reopens connections all window long (the first runs of this harness did: 80 to 90 logins in an idle
	// 10 s window on SQL Server), which made the idle controls slower than the busy windows. Keep them all.
	loadPool.SetMaxOpenConns(lworkers + 2)
	loadPool.SetMaxIdleConns(lworkers + 2)
	gen := &ulLoad{pool: loadPool, sel: db.selQ, upd: db.updQ, workers: lworkers, qpsEach: qpsEach, rows: 10000, writePermille: 200}
	rig2, pools2 := db.secondRig()
	heavyPool := rig.newPool(t) // the known-positive's own pool, so it cannot starve the load generator's connections
	heavyPool.SetMaxOpenConns(16)
	heavyPool.SetMaxIdleConns(16)

	mkWorker := func(r *hbRig, id string) *Worker {
		w := newTestWorkerFromStore(r.ownStore)
		w.id = id
		w.storeTenantID = engine.DefaultTenantUUID
		w.storeFactory = r.factory
		w.claimAcrossTenants = true
		w.claimTenantsPerTick = k
		w.heartbeatInterval = 5 * time.Second
		w.maxReclaimPerTick = 200
		w.pollInterval = 500 * time.Millisecond
		w.idlePassPeriod = 30 * time.Second
		seedRecentlyConfirmedHealthy(w)
		return w
	}
	w1 := mkWorker(rig, "uload-worker-1")
	defer w1.cancel()
	w2 := mkWorker(rig2, "uload-worker-2")
	defer w2.cancel()
	// tickOf is dispatchLoop's idle tick for one worker (as tenant_scale_burst_test.go takes it). It returns
	// an error instead of failing, because the M arm calls it from goroutines.
	tickOf := func(w *Worker) func() error {
		return func() error {
			w.memoryController.Tick(w.ctx)
			sticky, err := w.store.ClaimStickyWorkflows(w.ctx, w.id, 20)
			if err != nil {
				return fmt.Errorf("ClaimStickyWorkflows: %w", err)
			}
			general, err := w.claimGeneral(20)
			if err != nil {
				return fmt.Errorf("claimGeneral: %w", err)
			}
			if len(sticky)+len(general) > 0 {
				return fmt.Errorf("a tick claimed %d runs: the rig is not idle", len(sticky)+len(general))
			}
			return nil
		}
	}
	tick1, tick2 := tickOf(w1), tickOf(w2)
	pass := func(w *Worker, tick func() error) int {
		n := 0
		for {
			if err := tick(); err != nil {
				t.Fatal(err)
			}
			n++
			if !w.tenantRotation.passIncomplete() {
				return n
			}
			if n > 100000 {
				t.Fatalf("a pass did not complete in %d ticks", n)
			}
		}
	}

	registered := 0
	for _, n := range ns {
		for registered < n {
			registered++
			rig.register(t, scaleTenant(registered))
		}
		if listed, err := w1.listTenantsToServe(); err != nil || len(listed) < n {
			t.Fatalf("the worker lists %d tenants with %d registered: %v", len(listed), n, err)
		}
		nl := "N=" + strconv.Itoa(n)
		cold := time.Now()
		pass(w1, tick1)
		pass(w2, tick2)
		coldEnd := time.Now()
		// SQL Server's per-tenant pools expire 5 minutes after they open; wait them out and reopen them in a
		// refresh pass, so the windows run on warm pools (tenant_scale_burst_test.go does the same).
		if db.logins() >= 0 {
			if d := time.Until(cold.Add(5*time.Minute + coldEnd.Sub(cold) + 5*time.Second)); d > 0 {
				time.Sleep(d)
			}
		}
		l0 := db.logins()
		pass(w1, tick1)
		pass(w2, tick2)
		refreshLogins := int64(-1)
		if l0 >= 0 {
			refreshLogins = db.logins() - l0
		}
		// Offset the second worker's rotation by half a pass, so the two do not visit the same tenant at the
		// same moment by construction.
		for i := 0; i < (n/k)/2; i++ {
			if err := tick2(); err != nil {
				t.Fatal(err)
			}
		}
		gen.run(7, 3*time.Second, func() { time.Sleep(3 * time.Second) }) // warm the load pool's connections; discarded
		row("setup", db.dialect, nl, "k="+strconv.Itoa(k), "window_s="+fmt.Sprint(window.Seconds()), "rounds="+strconv.Itoa(rounds),
			fmt.Sprintf("offered_qps=%d", lworkers*qpsEach), "load_mix=80pct_read_by_pk_20pct_update_by_pk_ul_load_10000_rows", "load_workers="+strconv.Itoa(lworkers),
			"second_worker="+pools2, "refresh_logins="+fmt.Sprint(refreshLogins), "ncpu="+strconv.Itoa(runtime.NumCPU()))

		var wins []ulWin
		seq := 0
		orderRng := rand.New(rand.NewSource(int64(n) + 4712))
		var kpErrs int64 // errors from the known-positive stress workload itself, not from the load generator
		timeStop := false
		ncpu := runtime.NumCPU()
		burstFor := func(tick func() error, d time.Duration, ws time.Time, w *Worker, ivs *[]ulInterval, ticks *int) {
			end := time.Now().Add(d)
			for time.Now().Before(end) {
				s := time.Now()
				if err := tick(); err != nil {
					t.Errorf("%v", err)
					return
				}
				e := time.Now()
				*ivs = append(*ivs, ulInterval{S: s.Sub(ws).Microseconds(), E: e.Sub(ws).Microseconds(), PassEnd: !w.tenantRotation.passIncomplete()})
				*ticks++
			}
		}
		oneWindow := func(kind string, round int) {
			seq++
			var work func(ws time.Time)
			var ivs1, ivs2 []ulInterval
			var tk1, tk2 int
			switch kind {
			case "control":
				work = func(time.Time) { time.Sleep(window) }
			case "S":
				// A control that keeps one core of the harness process busy and touches no database: an idle
				// host answered the load slower than a busy one on SQL Server (see the note), so a burst is
				// also compared with a window that is busy for no database reason.
				work = func(time.Time) {
					for end := time.Now().Add(window); time.Now().Before(end); {
					}
				}
			case "B":
				work = func(ws time.Time) { burstFor(tick1, window, ws, w1, &ivs1, &tk1) }
			case "M":
				work = func(ws time.Time) {
					var wg sync.WaitGroup
					wg.Add(2)
					go func() { defer wg.Done(); burstFor(tick1, window, ws, w1, &ivs1, &tk1) }()
					go func() { defer wg.Done(); burstFor(tick2, window, ws, w2, &ivs2, &tk2) }()
					wg.Wait()
				}
			case "KP":
				work = func(time.Time) {
					atomic.StoreInt64(&kpErrs, 0)
					stop := make(chan struct{})
					var hw sync.WaitGroup
					for i := 0; i < 12; i++ {
						hw.Add(1)
						go func() {
							defer hw.Done()
							for {
								select {
								case <-stop:
									return
								default:
								}
								var x int64
								qc, cancel := context.WithTimeout(context.Background(), 30*time.Second)
								err := heavyPool.QueryRowContext(qc, db.heavy).Scan(&x)
								cancel()
								if err != nil {
									atomic.AddInt64(&kpErrs, 1)
									t.Logf("known-positive query error: %v", err)
									return
								}
							}
						}()
					}
					time.Sleep(window)
					close(stop)
					hw.Wait()
				}
			}
			var ms0, ms1 runtime.MemStats
			runtime.ReadMemStats(&ms0)
			cpu0, l0, ws := ulCPU(), db.logins(), time.Now()
			lats, errs, offered := gen.run(int64(seq)*101, window, func() { work(ws) })
			el := time.Since(ws)
			runtime.ReadMemStats(&ms1)
			cpu := ulCPU() - cpu0
			load1, loadKnown := ulLoad1()
			lg := int64(-1)
			if l0 >= 0 {
				lg = db.logins() - l0
			}
			ov := -1.0
			if kind == "M" {
				ov = (ulOverlap(ivs1, ivs2) + ulOverlap(ivs2, ivs1)) / 2
			}
			pe := func(v []ulInterval) int {
				c := 0
				for _, x := range v {
					if x.PassEnd {
						c++
					}
				}
				return c
			}
			warm := lg < int64(n)/100
			cens := ulCens(lats, errs)
			wins = append(wins, ulWin{Round: round, Kind: kind, Warm: warm, Logins: lg, P99: pct(cens, 0.99), Lats: lats, Errs: errs,
				HostBusy: loadKnown && load1 > 0.8*float64(ncpu), LoadKnown: loadKnown, Overlap: ov, PassEnds1: pe(ivs1), PassEnds2: pe(ivs2)})
			loadS := "unknown"
			if loadKnown {
				loadS = fmt.Sprintf("%.2f", load1)
			}
			row("window", db.dialect, nl, "seq="+strconv.Itoa(seq), "round="+strconv.Itoa(round), "kind="+kind, "window_ms="+fmt.Sprint(el.Milliseconds()),
				"ws_unix_ms="+fmt.Sprint(ws.UnixMilli()), "we_unix_ms="+fmt.Sprint(ws.Add(el).UnixMilli()),
				"offered="+strconv.Itoa(offered), "load_n="+strconv.Itoa(len(lats)), "load_err="+strconv.Itoa(errs),
				"load_p50_us="+fmt.Sprint(pct(lats, 0.5).Microseconds()), "load_p99_us="+fmt.Sprint(pct(lats, 0.99).Microseconds()),
				"load_p99_cens_us="+ulUs(pct(cens, 0.99)), "load_max_us="+fmt.Sprint(pct(lats, 1).Microseconds()),
				"ticks_w1="+strconv.Itoa(tk1), "ticks_w2="+strconv.Itoa(tk2), "pass_ends_w1="+strconv.Itoa(pe(ivs1)), "pass_ends_w2="+strconv.Itoa(pe(ivs2)), fmt.Sprintf("overlap=%.4f", ov),
				fmt.Sprintf("parent_cpu_ms=%d", cpu.Milliseconds()), fmt.Sprintf("parent_cpu_cores=%.2f", float64(cpu)/float64(el)),
				"host_load1="+loadS, "logins_in_window="+fmt.Sprint(lg), "pools_warm="+fmt.Sprint(warm),
				"gc_count="+fmt.Sprint(ms1.NumGC-ms0.NumGC), "gc_pause_us="+fmt.Sprint((ms1.PauseTotalNs-ms0.PauseTotalNs)/1000),
				"goroutines="+strconv.Itoa(runtime.NumGoroutine()))
			if kind == "M" {
				row("ticks", db.dialect, nl, "seq="+strconv.Itoa(seq), "round="+strconv.Itoa(round), "worker=1", "n="+strconv.Itoa(len(ivs1)), "iv_us="+ulFormatIvs(ivs1))
				row("ticks", db.dialect, nl, "seq="+strconv.Itoa(seq), "round="+strconv.Itoa(round), "worker=2", "n="+strconv.Itoa(len(ivs2)), "iv_us="+ulFormatIvs(ivs2))
			}
			time.Sleep(3 * time.Second)
		}
		for r := 0; r < rounds && !timeStop; r++ {
			order := []string{"control", "B", "S", "M"}
			orderRng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
			row("round_order", db.dialect, nl, "round="+strconv.Itoa(r), "order="+strings.Join(order, ","))
			for _, kind := range order {
				if time.Since(started) > time.Duration(maxMin)*time.Minute {
					timeStop = true
					row("time_stop", db.dialect, nl, "after_round="+strconv.Itoa(r), "elapsed_min="+fmt.Sprintf("%.1f", time.Since(started).Minutes()))
					break
				}
				oneWindow(kind, r)
			}
		}
		oneWindow("control", -1)
		oneWindow("KP", -1)

		// Verdicts. The known-positive is the instrument gate: its p99 must sit above every warm control window's.
		kpOK, kpP99, ctrlMax := ulKPOK(wins, atomic.LoadInt64(&kpErrs))
		row("instrument_gate", db.dialect, nl, "kp_p99_us="+ulUs(kpP99), "control_max_window_p99_us="+ulUs(ctrlMax),
			"kp_stress_query_err="+fmt.Sprint(atomic.LoadInt64(&kpErrs)), "kp_ok="+fmt.Sprint(kpOK))
		for _, arm := range []string{"B", "M"} {
			// Two baselines: the idle control, and the busy-for-no-database-reason control S. Each gets its
			// own row; shape_support is true on a row only if BOTH baselines gave a supported harm_shown.
			both := true
			type res struct {
				base  string
				p, pi ulPaired
				v, vi ulV
			}
			var rs []res
			for _, base := range []string{"control", "S"} {
				p := ulPair(wins, base, arm, rounds, false)
				pi := ulPair(wins, base, arm, rounds, true)
				v, vi := ulDecide(arm, base, kpOK, p), ulDecide(arm, base, kpOK, pi)
				rs = append(rs, res{base, p, pi, v, vi})
				both = both && v.ShapeSupport
			}
			for _, r := range rs {
				v := r.v
				v.ShapeSupport = both
				pb, pt := pctSorted(r.p.PooledBase), pctSorted(r.p.PooledTreat)
				incl := r.vi.Verdict
				if incl == "UNMEASURED" {
					incl += ":" + r.vi.Attribution
				}
				var pairRounds []string
				for _, x := range r.p.Rounds {
					pairRounds = append(pairRounds, strconv.Itoa(x))
				}
				row("verdict", db.dialect, nl, "arm="+arm, "baseline="+r.base, "verdict="+v.Verdict, "attribution="+v.Attribution, "shape_support="+fmt.Sprint(v.ShapeSupport),
					"pair_rounds="+strings.Join(pairRounds, ","), "pairs="+strconv.Itoa(len(r.p.Rounds)),
					"rounds_dropped_cold="+strconv.Itoa(r.p.DroppedCold), "rounds_dropped_incomplete="+strconv.Itoa(r.p.DroppedMissing),
					"verdict_incl_cold="+incl,
					"baseline_windows="+strconv.Itoa(len(r.p.Base)), "treat_windows="+strconv.Itoa(len(r.p.Treat)), "baseline_n="+strconv.Itoa(r.p.BaseN), "treat_n="+strconv.Itoa(r.p.TreatN),
					"p99_us_baseline="+ulUs(pb), "p99_us_treat="+ulUs(pt), "p99_us_diff="+ulUs(v.Diff), "baseline_spread_us="+ulUs(v.Spread),
					"baseline_err="+strconv.Itoa(r.p.BaseErrs), "treat_err="+strconv.Itoa(r.p.TreatErrs), "treat_err_windows="+strconv.Itoa(r.p.TreatErrWindows),
					"empty_windows="+strconv.Itoa(r.p.Empty), "host_load_unknown_windows="+strconv.Itoa(r.p.TreatUnknownLoad+r.p.BaseUnknownLoad),
					"treat_busy_windows="+strconv.Itoa(r.p.TreatBusy), "base_busy_windows="+strconv.Itoa(r.p.BaseBusy),
					fmt.Sprintf("min_overlap=%.4f", r.p.MinOverlap), "m_eligible="+fmt.Sprint(arm != "M" || (len(r.p.Rounds) > 0 && r.p.MinOverlap >= ulMinOverlap)),
					"m_eligible_rule=every_kept_M_window_tick_overlap>="+fmt.Sprint(ulMinOverlap)+"_over_the_published_ticks_rows",
					"m_pairs_pass_end_both="+strconv.Itoa(r.p.MPassBoth), "second_worker="+pools2)
				for _, d := range r.p.Dropped {
					row("dropped", db.dialect, nl, "round="+strconv.Itoa(d.Round), "arm="+arm, "base="+r.base, "side="+d.Side, "kind="+d.Kind, "reason="+d.Reason,
						"p99_us="+ulUs(d.P99), "logins="+fmt.Sprint(d.Logins))
				}
			}
		}
		pass(w1, tick1) // leave the rotation at a pass boundary
		if timeStop {
			return
		}
	}
}

func firstOr(v []float64, d float64) float64 {
	if len(v) == 0 {
		return d
	}
	return v[0]
}

// pgDSNFor is the test DSN with the database replaced by name.
func pgDSNFor(name string) string {
	dsn := testutil.PostgresTestDSN()
	if i := strings.Index(dsn, "://"); i >= 0 {
		rest := dsn[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 {
			tail := rest[j+1:]
			q := ""
			if k := strings.Index(tail, "?"); k >= 0 {
				q = tail[k:]
			}
			return dsn[:i+3] + rest[:j+1] + name + q
		}
	}
	return dsn
}
