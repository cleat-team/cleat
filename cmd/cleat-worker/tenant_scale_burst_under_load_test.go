//go:build tenantscale

package main

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"runtime"
	"sort"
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

// ---- pure statistics (unit-tested below, no database) ----

type ulInterval struct{ s, e time.Time }

// ulOverlap is the fraction of a's total tick time during which some tick of b was also running. Ticks
// within one worker do not overlap each other.
func ulOverlap(a, b []ulInterval) float64 {
	var tot, ov time.Duration
	for _, x := range a {
		tot += x.e.Sub(x.s)
		for _, y := range b {
			s, e := x.s, x.e
			if y.s.After(s) {
				s = y.s
			}
			if y.e.Before(e) {
				e = y.e
			}
			if e.After(s) {
				ov += e.Sub(s)
			}
		}
	}
	if tot <= 0 {
		return 0
	}
	return float64(ov) / float64(tot)
}

const ulMinOverlap = 0.5 // an M window counts only if at least half of one worker's tick time overlapped the other's

type ulV struct {
	Verdict, Attribution string
	ShapeSupport         bool
	Spread, Diff         time.Duration
}

// ulVerdict decides one arm against the controls. ctrl and treat are per-window p99s; pooledC and pooledT the
// pooled p99s. kpOK is the instrument gate: a known-positive that did not rise above the control spread makes
// every verdict UNMEASURED, whatever the numbers say. hostShared (host CPU busy in most treatment windows)
// is attribution only: it can never support a shape.
func ulVerdict(arm string, kpOK bool, ctrl, treat []time.Duration, pooledC, pooledT time.Duration, hostShared, interleaved bool) ulV {
	if !kpOK {
		return ulV{Verdict: "UNMEASURED", Attribution: "instrument_gate_failed"}
	}
	if arm == "M" && !interleaved {
		return ulV{Verdict: "UNMEASURED", Attribution: "workers_not_interleaved"}
	}
	if len(ctrl) < 3 || len(treat) < 3 {
		return ulV{Verdict: "UNMEASURED", Attribution: "fewer_than_3_windows"}
	}
	mn := func(v []time.Duration) time.Duration {
		m := v[0]
		for _, x := range v {
			if x < m {
				m = x
			}
		}
		return m
	}
	mx := func(v []time.Duration) time.Duration {
		m := v[0]
		for _, x := range v {
			if x > m {
				m = x
			}
		}
		return m
	}
	r := ulV{Spread: mx(ctrl) - mn(ctrl), Diff: pooledT - pooledC}
	switch {
	case mn(treat) > mx(ctrl) && r.Diff > r.Spread:
		r.Verdict = "harm_shown" // every treatment window's p99 above every control window's, and the pooled gap above the spread
	case r.Diff > r.Spread || mx(treat) > mx(ctrl):
		// weak by construction: with 4 windows a side, one treatment window above every baseline window
		// happens by chance about half the time under no effect, so most possible_harm rows carry no information
		r.Verdict = "possible_harm"
	default:
		r.Verdict = "none_shown"
	}
	r.Attribution = "database_or_shared_host_or_same_process_client_upper_bound"
	if hostShared {
		r.Attribution = "host_cpu_shared"
	}
	r.ShapeSupport = r.Verdict == "harm_shown" && !hostShared
	return r
}

func TestULoadOverlapZeroAndFull(t *testing.T) {
	t0 := time.Unix(100, 0)
	iv := func(a, b int) ulInterval {
		return ulInterval{t0.Add(time.Duration(a) * time.Millisecond), t0.Add(time.Duration(b) * time.Millisecond)}
	}
	a := []ulInterval{iv(0, 10), iv(20, 30)}
	if got := ulOverlap(a, []ulInterval{iv(10, 20), iv(30, 40)}); got != 0 {
		t.Fatalf("back-to-back non-overlapping workers: overlap %v, want 0", got)
	}
	if got := ulOverlap(a, a); got != 1 {
		t.Fatalf("identical intervals: overlap %v, want 1", got)
	}
	if got := ulOverlap(a, []ulInterval{iv(5, 25)}); got != 0.5 {
		t.Fatalf("half-covered: overlap %v, want 0.5", got)
	}
}

func TestULoadVerdictGates(t *testing.T) {
	ms := func(v ...int) []time.Duration {
		o := make([]time.Duration, len(v))
		for i, x := range v {
			o[i] = time.Duration(x) * time.Millisecond
		}
		return o
	}
	ctrl, harm := ms(10, 11, 12, 10), ms(30, 31, 29, 32)
	cases := []struct {
		name         string
		arm          string
		kp, il, host bool
		treat        []time.Duration
		pooledT      time.Duration
		want         string
		shape        bool
	}{
		{"qualifying harm", "B", true, true, false, harm, 31 * time.Millisecond, "harm_shown", true},
		{"same harm, failed known-positive", "B", false, true, false, harm, 31 * time.Millisecond, "UNMEASURED", false},
		{"M arm, same harm, failed known-positive", "M", false, true, false, harm, 31 * time.Millisecond, "UNMEASURED", false},
		{"B arm, possible harm, failed known-positive", "B", false, true, false, ms(10, 11, 40, 11), 14 * time.Millisecond, "UNMEASURED", false},
		{"M arm, possible harm, failed known-positive", "M", false, true, false, ms(10, 11, 40, 11), 14 * time.Millisecond, "UNMEASURED", false},
		{"harm, host cpu shared never supports a shape", "B", true, true, true, harm, 31 * time.Millisecond, "harm_shown", false},
		{"M arm without interleaving does not qualify", "M", true, false, false, harm, 31 * time.Millisecond, "UNMEASURED", false},
		{"inside the spread", "B", true, true, false, ms(10, 12, 11, 11), 11 * time.Millisecond, "none_shown", false},
		{"one window out, rest within", "B", true, true, false, ms(10, 11, 40, 11), 14 * time.Millisecond, "possible_harm", false},
		{"two windows is too few", "B", true, true, false, ms(30, 31), 30 * time.Millisecond, "UNMEASURED", false},
	}
	for _, c := range cases {
		got := ulVerdict(c.arm, c.kp, ctrl, c.treat, 11*time.Millisecond, c.pooledT, c.host, c.il)
		if got.Verdict != c.want || got.ShapeSupport != c.shape {
			t.Errorf("%s: got verdict=%s shape=%v, want %s/%v", c.name, got.Verdict, got.ShapeSupport, c.want, c.shape)
		}
	}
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
}

// run starts the generator, calls work (which must itself take the window's length), stops the generator, and
// returns every successful query's latency (from its scheduled start), the failed count and the offered count.
func (g *ulLoad) run(seed int64, work func()) (lats []time.Duration, errs, offered int) {
	var mu sync.Mutex
	stop := make(chan struct{})
	var wg sync.WaitGroup
	t0 := time.Now()
	gap := time.Second / time.Duration(g.qpsEach)
	for i := 0; i < g.workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed + int64(i)))
			next := t0.Add(time.Duration(i) * gap / time.Duration(g.workers))
			var local []time.Duration
			e, off := 0, 0
			for {
				if d := time.Until(next); d > 0 {
					select {
					case <-stop:
						goto done
					case <-time.After(d):
					}
				} else {
					select {
					case <-stop:
						goto done
					default:
					}
				}
				intended := next
				next = next.Add(gap)
				id := rng.Intn(g.rows) + 1
				var err error
				if rng.Intn(1000) < g.writePermille {
					_, err = g.pool.Exec(g.upd, id)
				} else {
					var v int64
					err = g.pool.QueryRow(g.sel, id).Scan(&v)
				}
				off++
				if err != nil {
					e++
				} else {
					local = append(local, time.Since(intended))
				}
			}
		done:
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

// ulLoad1 is the host's one-minute load average, or -1.
func ulLoad1() float64 {
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			v, _ := strconv.ParseFloat(f[0], 64)
			return v
		}
	}
	out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		return -1
	}
	f := strings.Fields(strings.Trim(strings.TrimSpace(string(out)), "{}"))
	if len(f) == 0 {
		return -1
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return -1
	}
	return v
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
		gen.run(7, func() { time.Sleep(3 * time.Second) }) // warm the load pool's connections; discarded
		row("setup", db.dialect, nl, "k="+strconv.Itoa(k), "window_s="+fmt.Sprint(window.Seconds()), "rounds="+strconv.Itoa(rounds),
			fmt.Sprintf("offered_qps=%d", lworkers*qpsEach), "load_mix=80pct_read_by_pk_20pct_update_by_pk_ul_load_10000_rows", "load_workers="+strconv.Itoa(lworkers),
			"second_worker="+pools2, "refresh_logins="+fmt.Sprint(refreshLogins), "ncpu="+strconv.Itoa(runtime.NumCPU()))

		type kindStats struct {
			win    []time.Duration // per-window p99
			pooled []time.Duration
			shared int // windows with host load1 above 0.8*ncpu
			n      int
			errs   int
			cold   int // windows excluded because the pools were not warm
			overl  []float64
		}
		stats := map[string]*kindStats{"control": {}, "S": {}, "B": {}, "M": {}, "KP": {}}
		seq := 0
		orderRng := rand.New(rand.NewSource(int64(n) + 4712))
		var kpErrs int64 // errors from the known-positive stress workload itself, not from the load generator
		timeStop := false
		busy := func(l float64) bool { return l >= 0 && l > 0.8*float64(runtime.NumCPU()) }
		burstFor := func(w *Worker, tick func() error, d time.Duration, ivs *[]ulInterval, ticks *int) {
			end := time.Now().Add(d)
			for time.Now().Before(end) {
				s := time.Now()
				if err := tick(); err != nil {
					t.Errorf("%v", err)
					return
				}
				if ivs != nil {
					*ivs = append(*ivs, ulInterval{s, time.Now()})
				}
				*ticks++
			}
		}
		oneWindow := func(kind string) {
			seq++
			var work func()
			var ivs1, ivs2 []ulInterval
			var tk1, tk2 int
			switch kind {
			case "control":
				work = func() { time.Sleep(window) }
			case "S":
				// A control that keeps one core of the harness process busy and touches no database: the
				// run-1 windows showed an idle host answering the load slower than a busy one (see the
				// note), so a burst is also compared with a window that is busy for no database reason.
				work = func() {
					for end := time.Now().Add(window); time.Now().Before(end); {
					}
				}
			case "B":
				work = func() { burstFor(w1, tick1, window, &ivs1, &tk1) }
			case "M":
				work = func() {
					var wg sync.WaitGroup
					wg.Add(2)
					go func() { defer wg.Done(); burstFor(w1, tick1, window, &ivs1, &tk1) }()
					go func() { defer wg.Done(); burstFor(w2, tick2, window, &ivs2, &tk2) }()
					wg.Wait()
				}
			case "KP":
				work = func() {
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
			lats, errs, offered := gen.run(int64(seq)*101, work)
			el := time.Since(ws)
			runtime.ReadMemStats(&ms1)
			cpu := ulCPU() - cpu0
			load1 := ulLoad1()
			lg := int64(-1)
			if l0 >= 0 {
				lg = db.logins() - l0
			}
			ov := -1.0
			if kind == "M" {
				ov = (ulOverlap(ivs1, ivs2) + ulOverlap(ivs2, ivs1)) / 2
			}
			warm := lg < int64(n)/100
			s := stats[kind]
			if warm || kind == "KP" {
				s.win = append(s.win, pct(lats, 0.99))
				s.pooled = append(s.pooled, lats...)
				s.n += len(lats)
				s.errs += errs
				if busy(load1) {
					s.shared++
				}
				if ov >= 0 {
					s.overl = append(s.overl, ov)
				}
			} else {
				s.cold++ // a window with pool logins in it is recorded in its row and left out of every statistic
			}
			row("window", db.dialect, nl, "seq="+strconv.Itoa(seq), "kind="+kind, "window_ms="+fmt.Sprint(el.Milliseconds()),
				"offered="+strconv.Itoa(offered), "load_n="+strconv.Itoa(len(lats)), "load_err="+strconv.Itoa(errs),
				"load_p50_us="+fmt.Sprint(pct(lats, 0.5).Microseconds()), "load_p99_us="+fmt.Sprint(pct(lats, 0.99).Microseconds()), "load_max_us="+fmt.Sprint(pct(lats, 1).Microseconds()),
				"ticks_w1="+strconv.Itoa(tk1), "ticks_w2="+strconv.Itoa(tk2), fmt.Sprintf("overlap=%.2f", ov),
				fmt.Sprintf("parent_cpu_ms=%d", cpu.Milliseconds()), fmt.Sprintf("parent_cpu_cores=%.2f", float64(cpu)/float64(el)),
				fmt.Sprintf("host_load1=%.2f", load1), "logins_in_window="+fmt.Sprint(lg), "pools_warm="+fmt.Sprint(warm),
				"gc_count="+fmt.Sprint(ms1.NumGC-ms0.NumGC), "gc_pause_us="+fmt.Sprint((ms1.PauseTotalNs-ms0.PauseTotalNs)/1000),
				"goroutines="+strconv.Itoa(runtime.NumGoroutine()))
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
				oneWindow(kind)
			}
		}
		oneWindow("control")
		oneWindow("KP")

		// Verdicts. The known-positive is the instrument gate: its p99 must sit above every control window's.
		maxD := func(v []time.Duration) time.Duration {
			var m time.Duration
			for _, x := range v {
				if x > m {
					m = x
				}
			}
			return m
		}
		kpOK := len(stats["KP"].win) == 1 && stats["KP"].win[0] > maxD(stats["control"].win) && stats["KP"].errs == 0 && atomic.LoadInt64(&kpErrs) == 0
		c := stats["control"]
		row("instrument_gate", db.dialect, nl, "kp_p99_us="+fmt.Sprint(stats["KP"].win[0].Microseconds()), "control_max_window_p99_us="+fmt.Sprint(maxD(c.win).Microseconds()),
			"kp_err="+strconv.Itoa(stats["KP"].errs), "kp_stress_query_err="+fmt.Sprint(atomic.LoadInt64(&kpErrs)), "kp_ok="+fmt.Sprint(kpOK))
		for _, arm := range []string{"B", "M"} {
			s := stats[arm]
			if len(s.win) == 0 {
				row("verdict", db.dialect, nl, "arm="+arm, "verdict=UNMEASURED", "reason=no_windows")
				continue
			}
			sort.Float64s(s.overl)
			interleaved := arm != "M" || (len(s.overl) > 0 && s.overl[0] >= ulMinOverlap)
			tp99 := pct(sortedDur(s.pooled), 0.99)
			// Two baselines: the idle control, and the busy-for-no-database-reason control S. Each gets its
			// own row with its own verdict; shape_support is true on a row only if BOTH baselines gave
			// harm_shown (and the host was not shared), so the two rows of an arm always agree on it.
			both := true
			var vs []ulV
			for _, base := range []string{"control", "S"} {
				c := stats[base]
				cp99 := pct(sortedDur(c.pooled), 0.99)
				v := ulVerdict(arm, kpOK, c.win, s.win, cp99, tp99, s.shared*2 > len(s.win), interleaved)
				vs = append(vs, v)
				both = both && v.ShapeSupport
			}
			for bi, base := range []string{"control", "S"} {
				c := stats[base]
				cp99 := pct(sortedDur(c.pooled), 0.99)
				v := vs[bi]
				v.ShapeSupport = both
				row("verdict", db.dialect, nl, "arm="+arm, "baseline="+base, "verdict="+v.Verdict, "attribution="+v.Attribution, "shape_support="+fmt.Sprint(v.ShapeSupport),
					"baseline_windows="+strconv.Itoa(len(c.win)), "treat_windows="+strconv.Itoa(len(s.win)), "baseline_cold_windows_excluded="+strconv.Itoa(c.cold), "treat_cold_windows_excluded="+strconv.Itoa(s.cold), "baseline_n="+strconv.Itoa(c.n), "treat_n="+strconv.Itoa(s.n),
					"p99_us_baseline="+fmt.Sprint(cp99.Microseconds()), "p99_us_treat="+fmt.Sprint(tp99.Microseconds()), "p99_us_diff="+fmt.Sprint(v.Diff.Microseconds()),
					"baseline_spread_us="+fmt.Sprint(v.Spread.Microseconds()), fmt.Sprintf("host_busy_windows=%d_of_%d", s.shared, len(s.win)),
					fmt.Sprintf("min_overlap=%.2f", firstOr(s.overl, -1)))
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
