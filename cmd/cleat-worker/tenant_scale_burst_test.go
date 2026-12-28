//go:build tenantscale

package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4712. Measurements the tenantscale harness (tenant_scale_measure_test.go) does not make, on the
// same rig and with the same row format. Per tenant count N, in this order:
//
//	cold_pass        the first pass, which opens the tenant pools on SQL Server. Reported, not used.
//	burst            three warm passes taken the way dispatchLoop takes them in by-pass mode: ticks
//	                 back to back with no sleep until the rotation reports the pass complete
//	                 (passIncomplete, setup.go). Nothing else runs: no probe and no sampler, so
//	                 statements is the instance counter's delta over the pass, plus at most one or two
//	                 batches of the counter's own reads (the endpoints are the pass's start and end).
//	per_connection   one more such pass, with the per-connection census (see burstDB.perConn).
//	paired           the effect on other work: windows of probe latency on a pool of its own and on
//	                 the worker's own store pool, alternating control (nothing running), burst
//	                 (ticks back to back for TENANTSCALE_WINDOW seconds, 10 by default, and TENANTSCALE_PAIRS
//	                 pairs, 3 by default) and control again, every
//	                 control the same fixed length, 3 s apart, after the same warm-up and a refresh pass.
//	                 pools_warm=false on a row means the window reopened the pools (see logins_in_window).
//	                 paired_summary pools the windows of each kind and reports both kinds' p50, p99
//	                 and max, the difference, and the range of the per-window p99.
//	known_positive   12 CPU-bound queries on a third pool, as a separate window after the pairs, to show
//	                 the probes can see contention at all.
//	idle_cycle       per cycle of "a pass then a sleep of TENANTSCALE_PERIOD" (the flag's 30 s by default,
//	                 as idleSleep does): statements and, on SQL Server, logins, with the seconds since the
//	                 cold pass, so a connection-lifetime cohort can be told from a steady rate.
//	idle_rate        the same over TENANTSCALE_PASSES cycles, beside a quiet window of the same length.
//
//	TENANTSCALE_SKIP_BURST=1 skips everything between cold_pass and idle_cycle, for a run of the idle rows only.
//	TENANTSCALE_SKIP_IDLE=1 skips the idle rows, for a run of the burst rows only.
//
// cleat#4712, harness revision E (D plus the two lists below; both default to the single value 0, which is D):
//
//	TENANTSCALE_GAPS=0,20ms       the burst block (burst, per_connection, refresh_pass, paired, paired_summary,
//	                              known_positive) is run once per gap, in that order: the least wait between two
//	                              chunks of one unfinished pass, --idle-pass-chunk-gap. The gap is slept with
//	                              time.Sleep between continued ticks in onePass AND in the paired burst window's own
//	                              loop, only while the pass is unfinished, as dispatchLoop does. It is NOT dispatchLoop's
//	                              select: this harness measures the database's cost of a gapped pass, not wake
//	                              handling. Every row of the block carries chunk_gap=<configured>, gaps_taken and
//	                              gap_slept_mean_us (time.Sleep wall over gaps taken since the previous row), so a row
//	                              shows the gap it really took. cold_pass runs once, before the arms, with gap 0.
//	                              More than one value is PostgreSQL only: on SQL Server a second arm's windows fall
//	                              outside the 5-minute connection lifetime the refresh pass protects.
//	TENANTSCALE_PER_TENANT=0,189ms the idle block is run once per value of --idle-pass-period-per-tenant: the sleep and
//	                              the quiet and per-tick windows use idlePassPeriodFor(TENANTSCALE_PERIOD, value, N+1),
//	                              the production function. idle_cycle, idle_rate and idle_rate_per_tick_cap rows carry
//	                              per_tenant= and effective_period=. The idle block's passes use gap 0.
//
//	CLEAT_TEST_POSTGRES=<dsn> TENANTSCALE_N=1000,10000 TENANTSCALE_GAPS=0,20ms TENANTSCALE_SKIP_IDLE=1 \
//	  TENANTSCALE_RUN=pg-g1 TENANTSCALE_OUT=/tmp/rows.txt \
//	  go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstPostgres -count=1 -v -timeout 90m
//
//	CLEAT_TEST_MSSQL=<dsn> TENANTSCALE_N=1000,10000 TENANTSCALE_K=16 TENANTSCALE_PASSES=4 TENANTSCALE_PERIOD=30s \
//	  TENANTSCALE_RUN=ms1 TENANTSCALE_OUT=/tmp/rows.txt \
//	  go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstSQLServer -count=1 -v -timeout 90m
//
// (PostgreSQL: CLEAT_TEST_POSTGRES=<dsn> and -run TestTenantScaleBurstPostgres. Set only that one: the
// scratch database and the pg_stat_statements read both go through testutil.PostgresTestDSN.)
// The database is created by this invocation and dropped by it, and nothing else is swept or dropped.
// One test per invocation. Every row carries run=<TENANTSCALE_RUN>.
//
// A tick is dispatchLoop's idle tick: memoryController.Tick, ClaimStickyWorkflows, then claimGeneral
// (setup.go). The harness calls those three and no other part of the loop (no heartbeat, reaper,
// scheduler or metrics). A tenant here has no runs, so every tick is empty and every pass completes:
// this is the idle burst and the idle cost, not the cost of a pass that finds work. One worker, one
// database host. The probes' SELECT 1 is a server round trip, not a cleat statement.

// burstDB is what the dialect supplies to runTenantScaleBurst.
type burstDB struct {
	dialect    string
	statements func() int64   // the instance's statement counter (cumulative)
	probePool  func() *sql.DB // a pool of its own, not the worker's
	sessions   func() int     // user sessions on the suite database
	logins     func() int64   // cumulative logins, or -1 where the dialect does not offer a cheap counter
	heavy      string         // a CPU-bound statement, for the known-positive
	// perConn runs pass (one whole pass, which it must call exactly once) and returns row fields
	// describing how the pass's requests were spread over the database's connections.
	perConn func(pass func()) []any
}

func TestTenantScaleBurstPostgres(t *testing.T) {
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
		t.Fatal("-tags tenantscale is the request to measure, and neither CLEAT_TEST_POSTGRES nor CLEAT_TEST_DB is set")
	}
	// ScratchDatabase creates a database under a name made of this process id and a sequence, fails if
	// CREATE DATABASE does, and drops only that database at the end. SuiteTestDB sweeps other runs'
	// databases, which a measurement must not do.
	owner := testutil.ScratchDatabase(t, testutil.DialectPostgres, "cleat_ts_burst")
	rlsDB := testutil.OpenPostgresRLSTestDB(t, owner)
	rlsDB.SetMaxOpenConns(40)
	rig := postgresHBRig(t, owner, rlsDB, true, scaleTenant(1))
	var suiteDB string
	if err := owner.QueryRow(`SELECT current_database()`).Scan(&suiteDB); err != nil {
		t.Fatal(err)
	}
	// pg_stat_statements lives in the database the DSN names, not in the scratch database. The same
	// function the scratch helper used, so the two cannot name different endpoints.
	statsDB, err := sql.Open("postgres", testutil.PostgresTestDSN())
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
		sessions: func() int {
			var n int
			_ = owner.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = $1`, suiteDB).Scan(&n)
			return n
		},
		logins: func() int64 { return -1 },
		heavy:  `SELECT sum(i) FROM generate_series(1, 30000000) i`,
		// PostgreSQL keeps no per-backend statement count, so this is a SAMPLE: pg_stat_activity every
		// 5 ms during the pass, counting the backends seen running or inside a transaction. It gives the
		// shares of the observed in-use time, not a count of statements.
		perConn: func(pass func()) []any {
			stop := make(chan struct{})
			var wg sync.WaitGroup
			use := map[int]int{}
			seen := map[int]bool{}
			samples := 0
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					case <-time.After(5 * time.Millisecond):
					}
					rows, err := owner.Query(`SELECT pid, state FROM pg_stat_activity WHERE datname = $1 AND backend_type = 'client backend' AND pid <> pg_backend_pid()`, suiteDB)
					if err != nil {
						continue
					}
					samples++
					for rows.Next() {
						var pid int
						var st sql.NullString
						if rows.Scan(&pid, &st) == nil {
							seen[pid] = true
							if st.String == "active" || st.String == "idle in transaction" {
								use[pid]++
							}
						}
					}
					rows.Close()
				}
			}()
			pass()
			close(stop)
			wg.Wait()
			total, top := 0, 0
			for _, c := range use {
				total += c
				if c > top {
					top = c
				}
			}
			share := 0.0
			if total > 0 {
				share = float64(top) / float64(total)
			}
			return []any{"method=pg_stat_activity_sampled_5ms", "samples=" + strconv.Itoa(samples),
				"backends_seen=" + strconv.Itoa(len(seen)), "backends_observed_in_use=" + strconv.Itoa(len(use)),
				"in_use_observations=" + strconv.Itoa(total), fmt.Sprintf("top_backend_share=%.2f", share)}
		},
	})
}

func TestTenantScaleBurstSQLServer(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Fatal("-tags tenantscale is the request to measure, and CLEAT_TEST_MSSQL is not set")
	}
	// The database name comes from the LAST twelve characters of this tenant, so it is made unique per
	// invocation (process id and clock). mssqlHBRigWith(..., false) never drops an existing database:
	// a collision fails the CREATE and leaves the other database alone, and the teardown drops only
	// the database this call created.
	rigTenant := fmt.Sprintf("00000001-0000-4000-8000-%012x", (uint64(os.Getpid())<<32|uint64(time.Now().UnixNano())&0xffffffff)&0xffffffffffff)
	rig := mssqlHBRigWith(t, rigTenant, false)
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
		sessions: func() int {
			var n int
			_ = rig.db.QueryRow(`SELECT count(*) FROM sys.dm_exec_sessions s WHERE s.is_user_process = 1 AND s.database_id = DB_ID()`).Scan(&n)
			return n
		},
		logins: func() int64 {
			return read(`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = 'Logins/sec' AND object_name LIKE '%General Statistics%'`)
		},
		heavy: `SELECT COUNT_BIG(*) FROM (SELECT TOP 4000000 1 AS x FROM sys.all_objects a, sys.all_objects b, sys.all_objects c) z`,
		// sys.dm_exec_connections.num_reads is the packets the server read on each connection, kept
		// per connection by the server: a request is one packet or a few, so it is a per-connection
		// proxy for requests, and is compared below with the batch counter's delta. It is read on
		// one pinned connection, which is excluded.
		perConn: func(pass func()) []any {
			ctx := context.Background()
			c, err := rig.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			// A connection is keyed by its identity (session id and connect time), not by session_id alone:
			// SQL Server reuses session ids, so a replacement could otherwise subtract the old connection's
			// count from its own. Connections that close before the ending snapshot cannot be seen there and are
			// reported as churn (gone_before_end), not counted in the deltas.
			snap := func() map[string]int64 {
				rows, err := c.QueryContext(ctx, `SELECT CAST(c.session_id AS varchar(20)) + '|' + CONVERT(varchar(30), c.connect_time, 126), c.num_reads FROM sys.dm_exec_connections c JOIN sys.dm_exec_sessions s ON s.session_id = c.session_id WHERE s.is_user_process = 1 AND s.database_id = DB_ID() AND c.session_id <> @@SPID`)
				if err != nil {
					t.Fatalf("reading dm_exec_connections: %v", err)
				}
				defer rows.Close()
				m := map[string]int64{}
				for rows.Next() {
					var id string
					var n int64
					if err := rows.Scan(&id, &n); err != nil {
						t.Fatal(err)
					}
					m[id] = n
				}
				return m
			}
			before := snap()
			b0 := read(`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = 'Batch Requests/sec' AND object_name LIKE '%SQL Statistics%'`)
			pass()
			b1 := read(`SELECT cntr_value FROM sys.dm_os_performance_counters WHERE counter_name = 'Batch Requests/sec' AND object_name LIKE '%SQL Statistics%'`)
			after := snap()
			var deltas []int64
			var sum int64
			gone := 0
			for id := range before {
				if _, ok := after[id]; !ok {
					gone++
				}
			}
			for id, n := range after {
				d := n - before[id] // a connection not present before the pass started from 0
				if d > 0 {
					deltas = append(deltas, d)
					sum += d
				}
			}
			sort.Slice(deltas, func(i, j int) bool { return deltas[i] < deltas[j] })
			var mx, p50 int64
			if len(deltas) > 0 {
				mx, p50 = deltas[len(deltas)-1], deltas[len(deltas)/2]
			}
			return []any{"method=dm_exec_connections.num_reads_delta", "sessions_before=" + strconv.Itoa(len(before)), "sessions_after=" + strconv.Itoa(len(after)),
				"connections_captured_with_positive_delta=" + strconv.Itoa(len(deltas)), "connections_gone_before_end=" + strconv.Itoa(gone),
				"max_reads_one_connection=" + fmt.Sprint(mx),
				"p50_reads_among_those=" + fmt.Sprint(p50), "sum_reads=" + fmt.Sprint(sum), "batch_counter_delta=" + fmt.Sprint(b1-b0)}
		},
	})
}

// probe runs op every 20ms until stopped and keeps each successful latency. Failed calls are
// counted, not dropped: a probe that mostly failed must not read as fast.
type probe struct {
	mu   sync.Mutex
	lats []time.Duration
	errs int
	stop chan struct{}
	done sync.WaitGroup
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

// probeFields formats one pool's latency summary.
func probeFields(prefix string, d []time.Duration, errs int) []any {
	return []any{prefix + "_n=" + strconv.Itoa(len(d)), prefix + "_err=" + strconv.Itoa(errs),
		prefix + "_p50_us=" + fmt.Sprint(pct(d, 0.5).Microseconds()), prefix + "_p99_us=" + fmt.Sprint(pct(d, 0.99).Microseconds()),
		prefix + "_max_us=" + fmt.Sprint(pct(d, 1).Microseconds())}
}

func runTenantScaleBurst(t *testing.T, rig *hbRig, db burstDB) {
	dialect, statements := db.dialect, db.statements
	ns := scaleInts(t, "TENANTSCALE_N", []int{1000, 10000})
	k := scaleInts(t, "TENANTSCALE_K", []int{defaultClaimTenantsPerTick})[0]
	passes := scaleInts(t, "TENANTSCALE_PASSES", []int{4})[0]
	pairs := scaleInts(t, "TENANTSCALE_PAIRS", []int{3})[0]
	minWindow := time.Duration(scaleInts(t, "TENANTSCALE_WINDOW", []int{10})[0]) * time.Second
	period := 30 * time.Second
	if v := os.Getenv("TENANTSCALE_PERIOD"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			t.Fatalf("TENANTSCALE_PERIOD=%q is not a positive duration", v)
		}
		period = d
	}
	durList := func(name string) []time.Duration {
		v := os.Getenv(name)
		if v == "" {
			return []time.Duration{0}
		}
		var out []time.Duration
		for _, part := range strings.Split(v, ",") {
			d, err := time.ParseDuration(strings.TrimSpace(part))
			if err != nil || d < 0 {
				t.Fatalf("%s=%q: %q is not a non-negative duration", name, v, part)
			}
			out = append(out, d)
		}
		return out
	}
	gaps, perTenants := durList("TENANTSCALE_GAPS"), durList("TENANTSCALE_PER_TENANT")
	if len(gaps) > 1 && db.logins() >= 0 {
		t.Fatalf("TENANTSCALE_GAPS=%v: more than one gap is PostgreSQL only (on SQL Server a second arm's windows fall outside the connection lifetime the refresh pass protects)", gaps)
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
	// chunkGap is the arm's --idle-pass-chunk-gap. pause sleeps it between two continued chunks and
	// tallies what the sleep really took; armRow prints the tally with the row and starts it again.
	var chunkGap, slept time.Duration
	gapsTaken := 0
	pause := func() {
		if chunkGap <= 0 {
			return
		}
		s := time.Now()
		time.Sleep(chunkGap)
		slept += time.Since(s)
		gapsTaken++
	}
	armRow := func(fields ...any) {
		mean := int64(0)
		if gapsTaken > 0 {
			mean = slept.Microseconds() / int64(gapsTaken)
		}
		row(append(fields, "chunk_gap="+chunkGap.String(), "gaps_taken="+strconv.Itoa(gapsTaken), "gap_slept_mean_us="+strconv.FormatInt(mean, 10))...)
		slept, gapsTaken = 0, 0
	}
	// onePass is dispatchLoop's idle behaviour for one pass: tick, and while the pass is
	// unfinished tick again, after chunkGap when one is set (none: no sleep).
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
			pause()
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
	loginsNow := func() int64 { return db.logins() }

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
		coldEnd := time.Now()
		row("cold_pass", dialect, nlabel, "k="+strconv.Itoa(k), "tenants_listed="+strconv.Itoa(total),
			"ticks="+strconv.Itoa(coldTicks), "wall_ms="+fmt.Sprint(coldEnd.Sub(coldStart).Milliseconds()), "sessions_after="+strconv.Itoa(db.sessions()), "chunk_gap=0s")

		if os.Getenv("TENANTSCALE_SKIP_BURST") == "" {
			for _, armGap := range gaps {
				chunkGap, slept, gapsTaken = armGap, 0, 0
				// The burst: three warm passes, nothing else running. The counter is read at the pass's
				// own start and end, so the delta is the worker's, plus one or two batches of those reads.
				for rep := 1; rep <= 3; rep++ {
					before := statements()
					start := time.Now()
					ticks, lats := onePass()
					wall := time.Since(start)
					stmts := statements() - before
					sl := sortedDur(lats)
					armRow("burst", dialect, nlabel, "k="+strconv.Itoa(k), "rep="+strconv.Itoa(rep),
						"ticks="+strconv.Itoa(ticks), "wall_ms="+fmt.Sprint(wall.Milliseconds()),
						"statements="+fmt.Sprint(stmts), fmt.Sprintf("per_s=%.0f", float64(stmts)/wall.Seconds()),
						fmt.Sprintf("per_tenant=%.2f", float64(stmts)/float64(total)),
						"tick_p50_ms="+fmt.Sprint(pct(sl, 0.5).Milliseconds()), "tick_p95_ms="+fmt.Sprint(pct(sl, 0.95).Milliseconds()), "tick_max_ms="+fmt.Sprint(pct(sl, 1).Milliseconds()),
						"sessions="+strconv.Itoa(db.sessions()))
				}

				// Per-connection census of one more pass.
				var pt int
				var pw time.Duration
				fields := db.perConn(func() {
					s := time.Now()
					pt, _ = onePass()
					pw = time.Since(s)
				})
				armRow(append([]any{"per_connection", dialect, nlabel, "k=" + strconv.Itoa(k), "ticks=" + strconv.Itoa(pt), "wall_ms=" + fmt.Sprint(pw.Milliseconds())}, fields...)...)

				// Paired windows. Probes run only inside a window, so every sample belongs to it.
				otherPool := db.probePool()
				runWindow := func(d time.Duration, work func() (passes, ticks int)) (o, s []time.Duration, oe, se, np, nt int, el time.Duration, lg int64) {
					po, ps := startProbe(selectOne(otherPool)), startProbe(ownPoolOp)
					l0 := loginsNow() // -1 where the dialect has no cheap login counter
					start := time.Now()
					if work != nil {
						np, nt = work()
					} else {
						time.Sleep(d)
					}
					el = time.Since(start)
					o, oe = po.finish()
					s, se = ps.finish()
					lg = -1
					if l0 >= 0 {
						lg = loginsNow() - l0
					}
					return
				}
				runWindow(2*time.Second, nil) // warm-up, discarded
				// Where a pool's connections have a lifetime (SQL Server: 5 minutes, engine/mssql_store.go), the
				// cold pass's connections expire together, 5 minutes after it, and a window that spans that
				// instant measures a login storm instead of a warm pass (the first drafts of this harness did
				// exactly that: logins_in_window of 9,000 to 10,000 in a burst window). So wait until every
				// connection the cold pass opened has expired, then run one unmeasured pass that reopens them
				// all, and take the windows inside the next 5 minutes. logins_in_window says whether it held.
				if db.logins() >= 0 {
					if d := time.Until(coldStart.Add(5*time.Minute + coldEnd.Sub(coldStart) + 5*time.Second)); d > 0 {
						time.Sleep(d)
					}
				}
				refreshStart, refreshLogins := time.Now(), loginsNow()
				onePass()
				armRow("refresh_pass", dialect, nlabel, "wall_ms="+fmt.Sprint(time.Since(refreshStart).Milliseconds()),
					"logins="+fmt.Sprint(loginsNow()-refreshLogins))
				// A burst window is ticks back to back for exactly minWindow (a pass is not finished at the
				// window's end; the rotation carries on in the next one), and a control is the same length.
				// Fixed lengths, and short: a window that waits for a whole pass at N=10,000 on SQL Server
				// is 35 s to 145 s, the block then outlasts the 5-minute connection lifetime, and the later
				// windows reopen pools (the earlier drafts of this harness did exactly that, and logins_in_window
				// shows it).
				ctrlLen := minWindow
				var pooledO, pooledS = map[string][]time.Duration{}, map[string][]time.Duration{}
				var winO, winS = map[string][]int64{}, map[string][]int64{}
				seq := 0
				record := func(kind string, o, s []time.Duration, oe, se, np, nt int, el time.Duration, lg int64) {
					seq++
					pooledO[kind] = append(pooledO[kind], o...)
					pooledS[kind] = append(pooledS[kind], s...)
					winO[kind] = append(winO[kind], pct(o, 0.99).Microseconds())
					winS[kind] = append(winS[kind], pct(s, 0.99).Microseconds())
					f := []any{"paired", dialect, nlabel, "seq=" + strconv.Itoa(seq), "kind=" + kind, "window_ms=" + fmt.Sprint(el.Milliseconds()),
						"passes_completed=" + strconv.Itoa(np), "ticks=" + strconv.Itoa(nt), "logins_in_window=" + fmt.Sprint(lg),
						"pools_warm=" + fmt.Sprint(lg < int64(total)/100)}
					f = append(f, probeFields("other_pool", o, oe)...)
					f = append(f, probeFields("own_pool", s, se)...)
					armRow(f...)
				}
				// control, burst, control, burst, control, burst, control; every control ctrlLen long.
				o, s, oe, se, np, nt, el, lg := runWindow(ctrlLen, nil)
				record("control", o, s, oe, se, np, nt, el, lg)
				for i := 0; i < pairs; i++ {
					time.Sleep(3 * time.Second)
					o, s, oe, se, np, nt, el, lg = runWindow(0, func() (int, int) {
						start := time.Now()
						passesRun, ticksRun := 0, 0
						for time.Since(start) < minWindow {
							if n := tick(); n > 0 {
								t.Fatalf("a tick claimed %d runs: the rig is not idle", n)
							}
							ticksRun++
							if !w.tenantRotation.passIncomplete() {
								passesRun++
							} else {
								pause()
							}
						}
						return passesRun, ticksRun
					})
					record("burst", o, s, oe, se, np, nt, el, lg)
					time.Sleep(3 * time.Second)
					o, s, oe, se, np, nt, el, lg = runWindow(ctrlLen, nil)
					record("control", o, s, oe, se, np, nt, el, lg)
				}
				rng := func(v []int64) string {
					c := append([]int64(nil), v...)
					sort.Slice(c, func(i, j int) bool { return c[i] < c[j] })
					return fmt.Sprintf("%d-%d", c[0], c[len(c)-1])
				}
				us := func(d time.Duration) int64 { return d.Microseconds() }
				for _, pool := range []struct {
					name string
					p    map[string][]time.Duration
					w    map[string][]int64
				}{{"other_pool", pooledO, winO}, {"own_pool", pooledS, winS}} {
					b, c := sortedDur(pool.p["burst"]), sortedDur(pool.p["control"])
					armRow("paired_summary", dialect, nlabel, "pool="+pool.name,
						"burst_n="+strconv.Itoa(len(b)), "control_n="+strconv.Itoa(len(c)),
						fmt.Sprintf("p50_us_burst=%d", us(pct(b, 0.5))), fmt.Sprintf("p50_us_control=%d", us(pct(c, 0.5))), fmt.Sprintf("p50_us_diff=%d", us(pct(b, 0.5))-us(pct(c, 0.5))),
						fmt.Sprintf("p99_us_burst=%d", us(pct(b, 0.99))), fmt.Sprintf("p99_us_control=%d", us(pct(c, 0.99))), fmt.Sprintf("p99_us_diff=%d", us(pct(b, 0.99))-us(pct(c, 0.99))),
						fmt.Sprintf("max_us_burst=%d", us(pct(b, 1))), fmt.Sprintf("max_us_control=%d", us(pct(c, 1))),
						"per_window_p99_us_burst="+rng(pool.w["burst"]), "per_window_p99_us_control="+rng(pool.w["control"]))
				}

				// The known-positive, on its own: 12 CPU-bound queries on a third pool.
				heavyPool := db.probePool()
				heavyLoad := func() (int, int) {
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
								_ = heavyPool.QueryRow(db.heavy).Scan(&x)
							}
						}()
					}
					time.Sleep(10 * time.Second)
					close(stop)
					hw.Wait()
					return 0, 0
				}
				o, s, oe, se, _, _, el, lg = runWindow(0, heavyLoad)
				f := []any{"known_positive", dialect, nlabel, "load=12_cpu_bound_queries", "window_ms=" + fmt.Sprint(el.Milliseconds())}
				f = append(f, probeFields("other_pool", o, oe)...)
				f = append(f, probeFields("own_pool", s, se)...)
				armRow(f...)
			}
		}

		if os.Getenv("TENANTSCALE_SKIP_IDLE") != "" {
			continue
		}
		// The idle block's passes take no chunk gap, and say so: chunk_gap is a burst-block variable.
		for _, perTenant := range perTenants {
			chunkGap = 0
			eff := idlePassPeriodFor(period, perTenant, total)
			// By-pass idle rate. A quiet window of the same length first, because the counter
			// is instance-wide (and on PostgreSQL still sees this harness's own stat reads).
			window := time.Duration(passes) * eff
			q0 := statements()
			qs := time.Now()
			time.Sleep(window)
			quiet := statements() - q0
			quietS := time.Since(qs).Seconds()

			// Each boundary reads logins first at its start and last at its end, so the counter read of
			// the other kind falls inside the window it bounds by at most one batch.
			l0 := loginsNow()
			i0 := statements()
			is := time.Now()
			var passWall time.Duration
			cycleS, cycleL := i0, l0
			cycleStart := is
			for i := 0; i < passes; i++ {
				ps := time.Now()
				onePass()
				pw := time.Since(ps)
				passWall += pw
				// dispatchLoop sleeps a full period AFTER a completed pass (idleSleep), so a cycle is pass + period.
				time.Sleep(eff)
				sNow := statements()
				lNow := int64(-1)
				if l0 >= 0 {
					lNow = loginsNow()
				}
				lg := int64(-1)
				if lNow >= 0 {
					lg = lNow - cycleL
				}
				row("idle_cycle", dialect, nlabel, "cycle="+strconv.Itoa(i+1), fmt.Sprintf("cycle_s=%.1f", time.Since(cycleStart).Seconds()),
					fmt.Sprintf("cycle_ended_s_after_cold_pass=%.0f", time.Since(coldEnd).Seconds()),
					fmt.Sprintf("pass_wall_ms=%d", pw.Milliseconds()),
					"statements="+fmt.Sprint(sNow-cycleS), "logins="+fmt.Sprint(lg), "per_tenant="+perTenant.String(), "effective_period="+eff.String())
				cycleS, cycleL, cycleStart = sNow, lNow, time.Now()
			}
			idle := statements() - i0
			idleS := time.Since(is).Seconds()
			logins := int64(-1)
			if l0 >= 0 {
				logins = loginsNow() - l0
			}
			net := float64(idle)/idleS - float64(quiet)/quietS
			row("idle_rate", dialect, nlabel, "k="+strconv.Itoa(k), "period="+period.String(), "per_tenant="+perTenant.String(), "effective_period="+eff.String(), "passes="+strconv.Itoa(passes),
				fmt.Sprintf("idle_window_s=%.1f", idleS), "idle_statements="+fmt.Sprint(idle), fmt.Sprintf("idle_per_s=%.1f", float64(idle)/idleS),
				"quiet_statements="+fmt.Sprint(quiet), fmt.Sprintf("quiet_window_s=%.1f", quietS),
				fmt.Sprintf("quiet_per_s=%.1f", float64(quiet)/quietS), fmt.Sprintf("net_per_s=%.1f", net),
				fmt.Sprintf("mean_pass_wall_ms=%d", passWall.Milliseconds()/int64(passes)),
				"logins_in_idle_window="+fmt.Sprint(logins),
				fmt.Sprintf("issue_estimate_per_s=%.0f", 7*float64(n)/eff.Seconds()))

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
					"statements="+fmt.Sprint(d), fmt.Sprintf("per_s=%.1f", float64(d)/el), fmt.Sprintf("quiet_per_s=%.1f", float64(quiet)/quietS), "pools=warm", "per_tenant="+perTenant.String(), "effective_period="+eff.String())
				// Leave the rotation at a pass boundary, so the next N's cold pass is a whole pass.
				onePass()
			}
		}
	}
}
