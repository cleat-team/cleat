//go:build tenantscale

package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4712. Two measurements the tenantscale harness (tenant_scale_measure_test.go)
// does not make, on the same rig and with the same row format:
//
//	burst      one empty pass over N tenants taken the way dispatchLoop takes it: claimGeneral
//	           back to back with no sleep until the rotation reports the pass complete
//	           (passIncomplete, setup.go). Wall time, ticks, statements, per-tick latency, and
//	           what a second connection sees meanwhile (SELECT 1 latency, baseline vs during).
//	idle_rate  statements per second of a worker that is idle: TENANTSCALE_PASSES cycles of a
//	           pass then a sleep of TENANTSCALE_PERIOD (the flag's 30s by default, as idleSleep
//	           does), the instance-wide counter read over the whole window. quiet_per_s is the
//	           counter over a quiet window of passes*period, reported beside it, not subtracted
//	           (net_per_s subtracts it).
//	TENANTSCALE_SKIP_BURST=1 skips the burst and the probe, for a run that wants only idle_rate.
//
//	TENANTSCALE_N=1000,10000 TENANTSCALE_K=16 TENANTSCALE_PASSES=2 TENANTSCALE_PERIOD=30s \
//	  TENANTSCALE_RUN=<label> TENANTSCALE_OUT=<file> \
//	  go test -tags tenantscale ./cmd/cleat-worker/ -run 'TestTenantScaleBurstSQLServer' -count=1 -v -timeout 90m
//
// One test per invocation, and -timeout: a SQL Server run at N=10,000 takes 10 to 20 minutes.
// Every row carries run=<TENANTSCALE_RUN>, so rows from several runs can share one file.
//
// A tick is dispatchLoop's idle tick: memoryController.Tick, ClaimStickyWorkflows, then claimGeneral
// (setup.go, "Improvement 2" and "Improvement 1"). The harness calls those three and no other part of
// the loop (no heartbeat, reaper, scheduler or metrics).
//
// A tenant here has no runs, so every tick is empty and every pass completes: this is the
// idle cost and the idle burst, not the cost of a pass that finds work. One worker, one
// database host. The probe's SELECT 1 is a server round trip, not a cleat statement.

// burstDB is what the dialect supplies to runTenantScaleBurst.
type burstDB struct {
	dialect    string
	statements func() int64               // the instance's statement counter (cumulative)
	probePool  func() *sql.DB             // a pool of its own, not the worker's
	sessions   func() (total, active int) // user sessions on the suite database, and requests running now (excluding this call)
	logins     func() int64               // cumulative logins, or -1 where the dialect does not offer a cheap counter
	heavy      string                     // a CPU-bound statement, for the probe's known-positive
}

func TestTenantScaleBurstPostgres(t *testing.T) {
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
		t.Fatal("-tags tenantscale is the request to measure, and neither CLEAT_TEST_POSTGRES nor CLEAT_TEST_DB is set")
	}
	owner := testutil.SuiteTestDB(t, "cleat_ts_burst")
	rlsDB := testutil.OpenPostgresRLSTestDB(t, owner)
	rlsDB.SetMaxOpenConns(40)
	rig := postgresHBRig(t, owner, rlsDB, true, scaleTenant(1))
	var suiteDB string
	if err := owner.QueryRow(`SELECT current_database()`).Scan(&suiteDB); err != nil {
		t.Fatal(err)
	}
	dsn := os.Getenv("CLEAT_TEST_DB")
	if dsn == "" {
		dsn = os.Getenv("CLEAT_TEST_POSTGRES")
	}
	// pg_stat_statements lives in the database CLEAT_TEST_DB names, not in the scratch suite database.
	statsDB, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = statsDB.Close() })
	runTenantScaleBurst(t, rig, burstDB{
		dialect: "postgres",
		statements: func() int64 {
			var n int64
			if err := statsDB.QueryRow(
				`SELECT coalesce(sum(s.calls), 0) FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid WHERE d.datname = $1 AND s.query NOT LIKE '%pg_stat_statements%'`, suiteDB).Scan(&n); err != nil {
				t.Fatalf("reading pg_stat_statements: %v", err)
			}
			return n
		},
		probePool: func() *sql.DB { return rig.newPool(t) },
		sessions: func() (int, int) {
			var n, a int
			_ = owner.QueryRow(`SELECT count(*), count(*) FILTER (WHERE state = 'active' AND pid <> pg_backend_pid()) FROM pg_stat_activity WHERE datname = $1`, suiteDB).Scan(&n, &a)
			return n, a
		},
		logins: func() int64 { return -1 },
		heavy:  `SELECT sum(i) FROM generate_series(1, 30000000) i`,
	})
}

func TestTenantScaleBurstSQLServer(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Fatal("-tags tenantscale is the request to measure, and CLEAT_TEST_MSSQL is not set")
	}
	// mssqlHBRig names its scratch database from the LAST twelve characters of this tenant and
	// drops any database already under that name, so a name another invocation can also pick
	// would destroy its data. The tenant is made unique per invocation here (process id and
	// clock), so the database is this invocation's own.
	rigTenant := fmt.Sprintf("00000001-0000-4000-8000-%012x", (uint64(os.Getpid())<<32|uint64(time.Now().UnixNano())&0xffffffff)&0xffffffffffff)
	rig := mssqlHBRig(t, rigTenant)
	t.Logf("scratch database for this invocation: cleat_hb_%s_test", rigTenant[len(rigTenant)-12:])
	read := func(q string) int64 {
		var n int64
		if err := rig.db.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("reading %q: %v", q, err)
		}
		return n
	}
	runTenantScaleBurst(t, rig, burstDB{
		dialect: "sqlserver",
		statements: func() int64 {
			return read(`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = 'Batch Requests/sec' AND object_name LIKE '%SQL Statistics%'`)
		},
		probePool: func() *sql.DB { return rig.newPool(t) },
		sessions: func() (int, int) {
			var n, a int
			_ = rig.db.QueryRow(`SELECT count(*), coalesce(sum(CASE WHEN s.status = 'running' AND s.session_id <> @@SPID THEN 1 ELSE 0 END), 0) FROM sys.dm_exec_sessions s WHERE s.is_user_process = 1 AND s.database_id = DB_ID()`).Scan(&n, &a)
			return n, a
		},
		logins: func() int64 {
			return read(`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = 'Logins/sec' AND object_name LIKE '%General Statistics%'`)
		},
		heavy: `SELECT COUNT_BIG(*) FROM (SELECT TOP 4000000 1 AS x FROM sys.all_objects a, sys.all_objects b, sys.all_objects c) z`,
	})
}

// probe runs op every 20ms until stopped and keeps each successful latency. Failed calls are
// counted, not dropped: a probe that mostly failed must not read as fast. calls counts every
// attempt, so the statements it added to the database's counter can be subtracted.
type probe struct {
	mu    sync.Mutex
	lats  []time.Duration
	errs  int
	calls atomic.Int64
	stop  chan struct{}
	done  sync.WaitGroup
}

func startProbe(op func() error) *probe {
	p := &probe{stop: make(chan struct{})}
	p.done.Add(1)
	go func() {
		defer p.done.Done()
		for {
			select {
			case <-p.stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			start := time.Now()
			err := op()
			p.calls.Add(1)
			p.mu.Lock()
			if err == nil {
				p.lats = append(p.lats, time.Since(start))
			} else {
				p.errs++
			}
			p.mu.Unlock()
		}
	}()
	return p
}

func (p *probe) finish() ([]time.Duration, int) {
	close(p.stop)
	p.done.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	return sortedDur(p.lats), p.errs
}

func runTenantScaleBurst(t *testing.T, rig *hbRig, db burstDB) {
	dialect, statements, sessions := db.dialect, db.statements, db.sessions
	ns := scaleInts(t, "TENANTSCALE_N", []int{1000, 10000})
	k := scaleInts(t, "TENANTSCALE_K", []int{defaultClaimTenantsPerTick})[0]
	passes := scaleInts(t, "TENANTSCALE_PASSES", []int{2})[0]
	period := 30 * time.Second
	if v := os.Getenv("TENANTSCALE_PERIOD"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			t.Fatalf("TENANTSCALE_PERIOD=%q is not a positive duration", v)
		}
		period = d
	}
	run := os.Getenv("TENANTSCALE_RUN")
	if run == "" {
		run = "unlabelled"
	}
	rows := &scaleRows{t: t}
	if p := os.Getenv("TENANTSCALE_OUT"); p != "" {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		rows.out = f
	}
	row := func(fields ...any) { rows.row(append([]any{"run=" + run}, fields...)...) }

	w := newTestWorkerFromStore(rig.ownStore)
	defer w.cancel()
	w.id = "tenantscale-burst-worker"
	w.storeTenantID = engine.DefaultTenantUUID
	w.storeFactory = rig.factory
	w.claimAcrossTenants = true
	w.claimTenantsPerTick = k
	w.heartbeatInterval = 5 * time.Second
	w.maxReclaimPerTick = 200
	w.pollInterval = 500 * time.Millisecond
	w.idlePassPeriod = period
	seedRecentlyConfirmedHealthy(w)

	// tick is dispatchLoop's idle tick, minus the parts that touch no database: the memory
	// controller's tick (its queue-depth read is rate-limited to the poll, as in the loop),
	// the sticky claim, then the general claim.
	tick := func() int {
		w.memoryController.Tick(w.ctx)
		sticky, err := w.store.ClaimStickyWorkflows(w.ctx, w.id, 20)
		if err != nil {
			t.Fatalf("ClaimStickyWorkflows: %v", err)
		}
		general, err := w.claimGeneral(20)
		if err != nil {
			t.Fatalf("claimGeneral: %v", err)
		}
		return len(sticky) + len(general)
	}
	// onePass is dispatchLoop's idle behaviour for one pass: tick, and while the pass is
	// unfinished tick again with no sleep.
	onePass := func() (ticks int, lats []time.Duration) {
		for {
			start := time.Now()
			if n := tick(); n > 0 {
				t.Fatalf("a tick claimed %d runs: the rig is not idle", n)
			}
			lats = append(lats, time.Since(start))
			ticks++
			if !w.tenantRotation.passIncomplete() {
				return
			}
			if ticks > 100000 {
				t.Fatalf("a pass did not complete in %d ticks", ticks)
			}
		}
	}
	selectOne := func(pool *sql.DB) func() error {
		return func() error { var x int; return pool.QueryRow(`SELECT 1`).Scan(&x) }
	}
	// ownPoolOp is a read on the worker's OWN store (its own pool), the pool the reaper, heartbeat
	// and scheduler loops share: the memory controller's queue-depth query.
	ownPoolOp := func() error { _, err := rig.ownStore.QueueDepth(context.Background()); return err }

	registered := 0
	for _, n := range ns {
		for registered < n {
			registered++
			rig.register(t, scaleTenant(registered))
		}
		listed, err := w.listTenantsToServe()
		if err != nil {
			t.Fatalf("listing tenants: %v", err)
		}
		if len(listed) < n {
			t.Fatalf("the worker lists %d tenants with %d registered", len(listed), n)
		}
		total := len(listed)
		nlabel := "N=" + strconv.Itoa(n)

		// Cold pass: on SQL Server it opens a pool per tenant. Reported, not used as the burst.
		coldStart := time.Now()
		coldTicks, _ := onePass()
		a0, ac := sessions()
		_ = ac
		row("cold_pass", dialect, nlabel, "k="+strconv.Itoa(k), "tenants_listed="+strconv.Itoa(total),
			"ticks="+strconv.Itoa(coldTicks), "wall_ms="+fmt.Sprint(time.Since(coldStart).Milliseconds()), "sessions_after="+strconv.Itoa(a0))

		if os.Getenv("TENANTSCALE_SKIP_BURST") == "" {
			// Probes: one on a pool of its own, one on the worker's own store. Warmed for 2 s and
			// discarded, then a 10 s baseline with no burst, then the known-positive (a CPU-bound
			// load on a third pool, so the probes are shown able to see contention), then the burst.
			otherPool := db.probePool()
			window := func(d time.Duration, load func(stop <-chan struct{})) (o, s []time.Duration, oe, se int) {
				po, ps := startProbe(selectOne(otherPool)), startProbe(ownPoolOp)
				var lw sync.WaitGroup
				stopLoad := make(chan struct{})
				if load != nil {
					lw.Add(1)
					go func() { defer lw.Done(); load(stopLoad) }()
				}
				time.Sleep(d)
				close(stopLoad)
				lw.Wait()
				o, oe = po.finish()
				s, se = ps.finish()
				return
			}
			report := func(kind string, o, s []time.Duration, oe, se int, extra ...any) {
				f := append([]any{"probe", dialect, nlabel, "window=" + kind,
					"other_pool_n=" + strconv.Itoa(len(o)), "other_pool_err=" + strconv.Itoa(oe),
					"other_pool_p50_us=" + fmt.Sprint(pct(o, 0.5).Microseconds()), "other_pool_p99_us=" + fmt.Sprint(pct(o, 0.99).Microseconds()), "other_pool_max_us=" + fmt.Sprint(pct(o, 1).Microseconds()),
					"own_pool_n=" + strconv.Itoa(len(s)), "own_pool_err=" + strconv.Itoa(se),
					"own_pool_p50_us=" + fmt.Sprint(pct(s, 0.5).Microseconds()), "own_pool_p99_us=" + fmt.Sprint(pct(s, 0.99).Microseconds()), "own_pool_max_us=" + fmt.Sprint(pct(s, 1).Microseconds())}, extra...)
				row(f...)
			}
			window(2*time.Second, nil) // warm-up, discarded
			o, s, oe, se := window(10*time.Second, nil)
			report("baseline_10s", o, s, oe, se)
			heavyPool := db.probePool()
			heavyLoad := func(stop <-chan struct{}) {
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
							_ = heavyPool.QueryRow(db.heavy).Scan(&x)
						}
					}()
				}
				hw.Wait()
			}
			o, s, oe, se = window(10*time.Second, heavyLoad)
			report("known_positive_12_cpu_bound_queries", o, s, oe, se)

			// Burst, three warm passes; both probes run across all of them, and per pass the
			// statements the probes and the session sampler added are subtracted.
			po, ps := startProbe(selectOne(otherPool)), startProbe(ownPoolOp)
			time.Sleep(200 * time.Millisecond)
			for rep := 1; rep <= 3; rep++ {
				peak, peakActive := 0, 0
				var sampled atomic.Int64
				stopPeak := make(chan struct{})
				var pw sync.WaitGroup
				pw.Add(1)
				go func() {
					defer pw.Done()
					for {
						select {
						case <-stopPeak:
							return
						case <-time.After(250 * time.Millisecond):
							tot, act := sessions()
							sampled.Add(1)
							if tot > peak {
								peak = tot
							}
							if act > peakActive {
								peakActive = act
							}
						}
					}
				}()
				before, p0 := statements(), po.calls.Load()+ps.calls.Load()
				start := time.Now()
				ticks, lats := onePass()
				wall := time.Since(start)
				stmts := statements() - before
				close(stopPeak)
				pw.Wait()
				instr := po.calls.Load() + ps.calls.Load() - p0 + sampled.Load()
				net := stmts - instr
				sl := sortedDur(lats)
				row("burst", dialect, nlabel, "k="+strconv.Itoa(k), "rep="+strconv.Itoa(rep),
					"ticks="+strconv.Itoa(ticks), "wall_ms="+fmt.Sprint(wall.Milliseconds()),
					"statements_raw="+fmt.Sprint(stmts), "instrument_statements="+fmt.Sprint(instr), "statements_net="+fmt.Sprint(net),
					fmt.Sprintf("net_per_s=%.0f", float64(net)/wall.Seconds()),
					fmt.Sprintf("net_per_tenant=%.2f", float64(net)/float64(total)),
					"tick_p50_ms="+fmt.Sprint(pct(sl, 0.5).Milliseconds()), "tick_p95_ms="+fmt.Sprint(pct(sl, 0.95).Milliseconds()), "tick_max_ms="+fmt.Sprint(pct(sl, 1).Milliseconds()),
					"peak_sessions="+strconv.Itoa(peak), "peak_active_requests_excl_sampler="+strconv.Itoa(peakActive))
			}
			o, oe = po.finish()
			s, se = ps.finish()
			report("during_3_passes", o, s, oe, se)
		}

		// By-pass idle rate. A quiet window of the same length first, because the counter
		// is instance-wide (and on PostgreSQL still sees this harness's own probe/stat reads).
		window := time.Duration(passes) * period // the quiet window; the idle window below is longer by the passes' own wall time
		q0 := statements()
		qs := time.Now()
		time.Sleep(window)
		quiet := statements() - q0
		quietS := time.Since(qs).Seconds()

		i0, l0 := statements(), db.logins()
		is := time.Now()
		var passWall time.Duration
		for i := 0; i < passes; i++ {
			ps := time.Now()
			onePass()
			passWall += time.Since(ps)
			// dispatchLoop sleeps a full period AFTER a completed pass (idleSleep), so a cycle is pass + period.
			time.Sleep(period)
		}
		idle := statements() - i0
		idleS := time.Since(is).Seconds()
		logins := int64(-1)
		if l0 >= 0 {
			logins = db.logins() - l0
		}
		net := float64(idle)/idleS - float64(quiet)/quietS
		row("idle_rate", dialect, nlabel, "k="+strconv.Itoa(k), "period="+period.String(), "passes="+strconv.Itoa(passes),
			fmt.Sprintf("idle_window_s=%.1f", idleS), "idle_statements="+fmt.Sprint(idle), fmt.Sprintf("idle_per_s=%.1f", float64(idle)/idleS),
			"quiet_statements="+fmt.Sprint(quiet), fmt.Sprintf("quiet_window_s=%.1f", quietS),
			fmt.Sprintf("quiet_per_s=%.1f", float64(quiet)/quietS), fmt.Sprintf("net_per_s=%.1f", net),
			fmt.Sprintf("mean_pass_wall_ms=%d", passWall.Milliseconds()/int64(passes)),
			"logins_in_idle_window="+fmt.Sprint(logins),
			fmt.Sprintf("issue_estimate_per_s=%.0f", 7*float64(n)/period.Seconds()))

		// Today's flat cost for comparison: the per-tick ladder (--idle-pass-period=0) at its
		// cap, one tick of k tenants every maxIdleTicks*poll, for the same window. The pools it
		// visits are WARM (opened by the passes above); a per-tick worker at this N revisits a
		// tenant about every N/k ticks of 3 s, far longer than a pool's connection lifetime, and
		// that reconnection cost is not in this row.
		{
			gap := time.Duration(maxIdleTicks) * w.pollInterval
			ticks := int(window / gap)
			t0 := statements()
			ts := time.Now()
			for i := 0; i < ticks; i++ {
				if n := tick(); n > 0 {
					t.Fatalf("a tick claimed %d runs: the rig is not idle", n)
				}
				time.Sleep(gap)
			}
			d := statements() - t0
			el := time.Since(ts).Seconds()
			row("idle_rate_per_tick_cap", dialect, nlabel, "k="+strconv.Itoa(k), "gap="+gap.String(), "ticks="+strconv.Itoa(ticks),
				"statements="+fmt.Sprint(d), fmt.Sprintf("per_s=%.1f", float64(d)/el), fmt.Sprintf("quiet_per_s=%.1f", float64(quiet)/quietS), "pools=warm")
			// Leave the rotation at a pass boundary, so the next N's cold pass is a whole pass.
			onePass()
		}
	}
}
