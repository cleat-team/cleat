//go:build tenantscale

package main

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"sync"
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
//	go test -tags tenantscale ./cmd/cleat-worker/ -run 'TestTenantScaleBurst' -count=1 -v \
//	  TENANTSCALE_N=1000,10000 TENANTSCALE_K=16 TENANTSCALE_PASSES=2 TENANTSCALE_PERIOD=30s
//
// A tenant here has no runs, so every tick is empty and every pass completes: this is the
// idle cost and the idle burst, not the cost of a pass that finds work. One worker, one
// database host. The probe's SELECT 1 is a server round trip, not a cleat statement.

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
	counter := func() int64 {
		var n int64
		if err := statsDB.QueryRow(
			`SELECT coalesce(sum(s.calls), 0) FROM pg_stat_statements s JOIN pg_database d ON d.oid = s.dbid WHERE d.datname = $1 AND s.query NOT LIKE '%pg_stat_statements%'`, suiteDB).Scan(&n); err != nil {
			t.Fatalf("reading pg_stat_statements: %v", err)
		}
		return n
	}
	// The owner pool is the stats reader; the probe gets its own pool so it is not queued behind the claim's.
	runTenantScaleBurst(t, rig, "postgres", counter, func() *sql.DB { return rig.newPool(t) }, func() int {
		var n int
		_ = owner.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = $1`, suiteDB).Scan(&n)
		return n
	}, true)
}

func TestTenantScaleBurstSQLServer(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Fatal("-tags tenantscale is the request to measure, and CLEAT_TEST_MSSQL is not set")
	}
	rig := mssqlHBRig(t, scaleTenant(1))
	counter := func() int64 {
		var n int64
		if err := rig.db.QueryRow(
			`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = 'Batch Requests/sec' AND object_name LIKE '%SQL Statistics%'`).Scan(&n); err != nil {
			t.Fatalf("reading Batch Requests: %v", err)
		}
		return n
	}
	runTenantScaleBurst(t, rig, "sqlserver", counter, func() *sql.DB { return rig.newPool(t) }, func() int {
		var n int
		_ = rig.db.QueryRow(`SELECT count(*) FROM sys.dm_exec_sessions WHERE is_user_process = 1 AND database_id = DB_ID()`).Scan(&n)
		return n
	}, false)
}

// probe runs SELECT 1 every 20ms on its own pool until stopped and keeps each latency.
type probe struct {
	mu   sync.Mutex
	lats []time.Duration
	stop chan struct{}
	done sync.WaitGroup
}

func startProbe(db *sql.DB) *probe {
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
			var x int
			if err := db.QueryRow(`SELECT 1`).Scan(&x); err == nil {
				p.mu.Lock()
				p.lats = append(p.lats, time.Since(start))
				p.mu.Unlock()
			}
		}
	}()
	return p
}

func (p *probe) finish() []time.Duration {
	close(p.stop)
	p.done.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	return sortedDur(p.lats)
}

func runTenantScaleBurst(t *testing.T, rig *hbRig, dialect string, statements func() int64, probePool func() *sql.DB, sessions func() int, hasNotify bool) {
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
	rows := &scaleRows{t: t}
	if p := os.Getenv("TENANTSCALE_OUT"); p != "" {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		rows.out = f
	}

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

	// onePass is dispatchLoop's idle behaviour for one pass: tick, and while the pass is
	// unfinished tick again with no sleep.
	onePass := func() (ticks int, lats []time.Duration) {
		for {
			start := time.Now()
			wfs, err := w.claimGeneral(20)
			if err != nil {
				t.Fatalf("claimGeneral: %v", err)
			}
			if len(wfs) > 0 {
				t.Fatalf("a tick claimed %d runs: the rig is not idle", len(wfs))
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
		ns := "N=" + strconv.Itoa(n)

		// Cold pass: on SQL Server it opens a pool per tenant. Reported, not used as the burst.
		coldStart := time.Now()
		coldTicks, _ := onePass()
		rows.row("cold_pass", dialect, ns, "k="+strconv.Itoa(k), "tenants_listed="+strconv.Itoa(total),
			"ticks="+strconv.Itoa(coldTicks), "wall_ms="+fmt.Sprint(time.Since(coldStart).Milliseconds()), "sessions_after="+strconv.Itoa(sessions()))

		if os.Getenv("TENANTSCALE_SKIP_BURST") == "" {
			// Baseline for the probe: no burst.
			pool := probePool()
			pb := startProbe(pool)
			time.Sleep(3 * time.Second)
			base := pb.finish()

			// Burst, three warm passes; the probe runs across all of them.
			pb = startProbe(pool)
			time.Sleep(200 * time.Millisecond)
			for rep := 1; rep <= 3; rep++ {
				peak := 0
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
							if s := sessions(); s > peak {
								peak = s
							}
						}
					}
				}()
				before := statements()
				start := time.Now()
				ticks, lats := onePass()
				wall := time.Since(start)
				stmts := statements() - before
				close(stopPeak)
				pw.Wait()
				sl := sortedDur(lats)
				rows.row("burst", dialect, ns, "k="+strconv.Itoa(k), "rep="+strconv.Itoa(rep),
					"ticks="+strconv.Itoa(ticks), "wall_ms="+fmt.Sprint(wall.Milliseconds()),
					"statements="+fmt.Sprint(stmts), fmt.Sprintf("statements_per_s=%.0f", float64(stmts)/wall.Seconds()),
					fmt.Sprintf("statements_per_tenant=%.2f", float64(stmts)/float64(total)),
					"tick_p50_ms="+fmt.Sprint(pct(sl, 0.5).Milliseconds()), "tick_p95_ms="+fmt.Sprint(pct(sl, 0.95).Milliseconds()), "tick_max_ms="+fmt.Sprint(pct(sl, 1).Milliseconds()),
					"peak_sessions="+strconv.Itoa(peak))
			}
			during := pb.finish()
			rows.row("probe_select1", dialect, ns, "base_n="+strconv.Itoa(len(base)), "base_p50_us="+fmt.Sprint(pct(base, 0.5).Microseconds()), "base_p99_us="+fmt.Sprint(pct(base, 0.99).Microseconds()),
				"during_n="+strconv.Itoa(len(during)), "during_p50_us="+fmt.Sprint(pct(during, 0.5).Microseconds()), "during_p99_us="+fmt.Sprint(pct(during, 0.99).Microseconds()), "during_max_us="+fmt.Sprint(pct(during, 1).Microseconds()))
		}

		// By-pass idle rate. A quiet window of the same length first, because the counter
		// is instance-wide (and on PostgreSQL still sees this harness's own probe/stat reads).
		window := time.Duration(passes) * period // the quiet window; the idle window below is longer by the passes' own wall time
		q0 := statements()
		qs := time.Now()
		time.Sleep(window)
		quiet := statements() - q0
		quietS := time.Since(qs).Seconds()

		i0 := statements()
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
		net := float64(idle)/idleS - float64(quiet)/quietS
		rows.row("idle_rate", dialect, ns, "k="+strconv.Itoa(k), "period="+period.String(), "passes="+strconv.Itoa(passes),
			fmt.Sprintf("idle_window_s=%.1f", idleS), "idle_statements="+fmt.Sprint(idle), fmt.Sprintf("idle_per_s=%.1f", float64(idle)/idleS),
			fmt.Sprintf("quiet_per_s=%.1f", float64(quiet)/quietS), fmt.Sprintf("net_per_s=%.1f", net),
			fmt.Sprintf("mean_pass_wall_ms=%d", passWall.Milliseconds()/int64(passes)),
			fmt.Sprintf("issue_estimate_per_s=%.0f", 7*float64(n)/period.Seconds()))

		// Today's flat cost for comparison: the per-tick ladder (--idle-pass-period=0) at its
		// cap, one claimGeneral of k tenants every maxIdleTicks*poll, for the same window.
		{
			gap := time.Duration(maxIdleTicks) * w.pollInterval
			ticks := int(window / gap)
			t0 := statements()
			ts := time.Now()
			for i := 0; i < ticks; i++ {
				if _, err := w.claimGeneral(20); err != nil {
					t.Fatalf("claimGeneral: %v", err)
				}
				time.Sleep(gap)
			}
			d := statements() - t0
			el := time.Since(ts).Seconds()
			rows.row("idle_rate_per_tick_cap", dialect, ns, "k="+strconv.Itoa(k), "gap="+gap.String(), "ticks="+strconv.Itoa(ticks),
				"statements="+fmt.Sprint(d), fmt.Sprintf("per_s=%.1f", float64(d)/el), fmt.Sprintf("quiet_per_s=%.1f", float64(quiet)/quietS))
		}
	}
}
