//go:build mssqlclaimsmeasure

package engine

// cleat#4553 slice 0, item 4: the claim-throughput measurement the change-feed
// design asks for (docs/design/change-feed.md section 9) -- SQL Server's
// ClaimWorkflows before and after the four OUTPUT ... INTO rewrites.
//
// Build tag mssqlclaimsmeasure: this file is in NO CI build, the gating
// cmd/cleat-worker/held_runs_gate_measure_test.go uses (//go:build heldmeasure,
// documented in its header as "in no CI build"). It FAILS rather than skips
// when CLEAT_TEST_MSSQL is unset, so it has no skip site and needs no
// scripts/skip-ledger.d/ fragment.
//
// Run it with:
//
//	CLEAT_TEST_MSSQL='sqlserver://sa:...@127.0.0.1:PORT?database=cleat' \
//	  go test ./engine/ -tags mssqlclaimsmeasure -run '^TestMSSQLClaimThroughputMeasure$' -v -count=1 -timeout 20m
//
// It seeds N ready runs in a database of its own, then runs W concurrent
// claimers against them, printing one line per configuration:
//
//	MSSCLAIM|workers=W|n=N|claims_per_s=...|p50_us=...|p99_us=...|calls=...|elapsed_ms=...
//
// The numbers are only comparable between two binaries run alternately in the
// SAME container against a freshly reset seed; that is what the A/B procedure
// in the PR body does. A single run is not a result.

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

const (
	// mssqlClaimMeasureRuns is N. 4,000 is enough that a per-claim cost of a
	// few hundred microseconds shows up above the seed and reset costs without
	// making one round take minutes on an emulated SQL Server.
	mssqlClaimMeasureRuns = 4000
	// mssqlClaimMeasureBatch is the claim size each call asks for.
	mssqlClaimMeasureBatch = 10
	// mssqlClaimMeasureDeadline bounds one round. An emulated amd64 SQL Server
	// on an arm64 host is slow; the bound is a hang guard, not a target.
	mssqlClaimMeasureDeadline = 3 * time.Minute
)

func TestMSSQLClaimThroughputMeasure(t *testing.T) {
	dsn := os.Getenv("CLEAT_TEST_MSSQL")
	if dsn == "" {
		t.Fatalf("CLEAT_TEST_MSSQL must be set: this is a measurement, it cannot run without a SQL Server")
	}
	ctx := context.Background()

	db, privateDSN := mssqlPrivateMeasureDB(t, dsn)
	ws, closer, err := NewMSSQLStoreFactory(privateDSN).OpenStore(ctx, DefaultTenantUUID, "default")
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	store, ok := ws.(*MSSQLStore)
	if !ok {
		t.Fatalf("OpenStore returned %T, want *MSSQLStore", ws)
	}

	const defName = "claim-measure"
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{
		Name: defName, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d},
		ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}

	var version string
	if err := db.QueryRowContext(ctx, `SELECT @@VERSION`).Scan(&version); err != nil {
		t.Fatalf("read @@VERSION: %v", err)
	}
	t.Logf("MEASURE|server=%s", strings.SplitN(version, "\n", 2)[0])
	seedMeasureRuns(t, ctx, store, defName, mssqlClaimMeasureRuns)

	for _, workers := range []int{1, 16, 64} {
		resetMeasureRuns(t, ctx, store)
		claimRoundMeasure(t, ctx, store, workers, mssqlClaimMeasureRuns)
	}
}

// claimRoundMeasure runs one round and prints its line.
func claimRoundMeasure(t *testing.T, ctx context.Context, store *MSSQLStore, workers, n int) {
	t.Helper()
	var claimed int64
	type sample struct {
		d   time.Duration
		got int
	}
	var mu sync.Mutex
	var samples []sample

	roundCtx, cancel := context.WithTimeout(ctx, mssqlClaimMeasureDeadline)
	defer cancel()

	var wg sync.WaitGroup
	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			workerID := fmt.Sprintf("measure-w%d", id)
			for atomic.LoadInt64(&claimed) < int64(n) {
				if roundCtx.Err() != nil {
					return
				}
				t0 := time.Now()
				wfs, err := store.ClaimWorkflows(roundCtx, workerID, mssqlClaimMeasureBatch)
				d := time.Since(t0)
				if err != nil {
					// A cancelled round is the deadline; anything else is a
					// failure worth seeing.
					if roundCtx.Err() == nil {
						t.Errorf("ClaimWorkflows: %v", err)
					}
					return
				}
				atomic.AddInt64(&claimed, int64(len(wfs)))
				if len(wfs) > 0 {
					mu.Lock()
					samples = append(samples, sample{d: d, got: len(wfs)})
					mu.Unlock()
				} else {
					// Nothing claimable this instant: another worker holds the
					// rows. Back off a hair rather than spin the pool.
					time.Sleep(2 * time.Millisecond)
				}
			}
		}(w)
	}
	wg.Wait()
	elapsed := time.Since(start)

	mu.Lock()
	defer mu.Unlock()
	if len(samples) == 0 {
		t.Fatalf("workers=%d claimed %d runs and produced no non-empty claim call -- nothing was measured", workers, claimed)
	}
	if int(claimed) < n {
		t.Fatalf("workers=%d claimed %d of %d runs before the round ended -- the numbers below would describe a partial round",
			workers, claimed, n)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i].d < samples[j].d })
	p := func(q float64) time.Duration {
		i := int(q * float64(len(samples)-1))
		return samples[i].d
	}
	perSec := float64(claimed) / elapsed.Seconds()
	t.Logf("MSSCLAIM|workers=%d|n=%d|claims_per_s=%.1f|p50_us=%d|p99_us=%d|calls=%d|elapsed_ms=%d",
		workers, n, perSec, p(0.50).Microseconds(), p(0.99).Microseconds(), len(samples), elapsed.Milliseconds())
}

// seedMeasureRuns inserts n ready runs in one batched statement per 200 rows.
// Raw INSERTs rather than StartNewRun: what is being measured is the claim,
// and 4,000 StartNewRun round trips would add minutes to every round without
// changing the rows the claim sees.
func seedMeasureRuns(t *testing.T, ctx context.Context, store *MSSQLStore, defName string, n int) {
	t.Helper()
	const batch = 200
	tx, err := store.beginTxWithContext(ctx)
	if err != nil {
		t.Fatalf("seed: begin: %v", err)
	}
	defer tx.Rollback()
	for start := 0; start < n; start += batch {
		end := start + batch
		if end > n {
			end = n
		}
		var sb strings.Builder
		sb.WriteString(`INSERT INTO workflow_instances (id, def_name, def_version, status, input, task_queue, tenant_id, priority) VALUES `)
		args := make([]any, 0, (end-start)*2+2)
		for i := start; i < end; i++ {
			if i > start {
				sb.WriteString(", ")
			}
			name := fmt.Sprintf("id%d", i)
			sb.WriteString(fmt.Sprintf(`(@%s, @def_name, 1, 'ready', '{}', 'default', @tenant_id, 0)`, name))
			args = append(args, sql.Named(name, fmt.Sprintf("cleat-4553-measure-%05d", i)))
		}
		args = append(args, sql.Named("def_name", defName), sql.Named("tenant_id", DefaultTenantUUID))
		if _, err := tx.ExecContext(ctx, sb.String(), args...); err != nil {
			t.Fatalf("seed runs [%d:%d]: %v", start, end, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed: commit: %v", err)
	}
}

// resetMeasureRuns returns every seeded row to the state the claim admits.
//
// Through a store transaction, not the plain pool: workflow_instances carries
// an RLS policy with a BLOCK predicate, so an unscoped connection's INSERT or
// UPDATE is refused outright (SQL Server error 33504) rather than filtered.
func resetMeasureRuns(t *testing.T, ctx context.Context, store *MSSQLStore) {
	t.Helper()
	tx, err := store.beginTxWithContext(ctx)
	if err != nil {
		t.Fatalf("reset: begin: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = 'ready', assigned_to = NULL, next_wake_at = SYSUTCDATETIME(),
		    generation = 0, heartbeat_at = NULL, started_at = NULL
		WHERE tenant_id = @p1 AND id LIKE 'cleat-4553-measure-%'
	`, sql.Named("p1", DefaultTenantUUID)); err != nil {
		t.Fatalf("reset the seeded runs: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("reset: commit: %v", err)
	}
}

// mssqlPrivateMeasureDB creates cleat_test_4553_s0_measure, applies the shipped
// migrations and registers a drop. Its own database, not the shared one: the
// name carries this task's id and the round's writes must not meet another
// test's fixtures.
func mssqlPrivateMeasureDB(t *testing.T, base string) (*sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	dbName := "cleat_test_4553_s0_measure"

	admin, err := sql.Open("sqlserver", base)
	if err != nil {
		t.Fatalf("open the admin DSN: %v", err)
	}
	t.Cleanup(func() { admin.Close() })
	if err := admin.PingContext(ctx); err != nil {
		t.Fatalf("ping the server CLEAT_TEST_MSSQL names: %v", err)
	}

	drop := fmt.Sprintf(
		"IF DB_ID('%s') IS NOT NULL BEGIN ALTER DATABASE [%s] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [%s]; END",
		dbName, dbName, dbName)
	if _, err := admin.ExecContext(ctx, drop); err != nil {
		t.Fatalf("drop any %s left by a prior run: %v", dbName, err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE ["+dbName+"]"); err != nil {
		t.Fatalf("create %s: %v", dbName, err)
	}
	t.Cleanup(func() {
		if _, err := admin.ExecContext(context.Background(), drop); err != nil {
			t.Logf("cleanup: drop %s: %v", dbName, err)
		}
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse CLEAT_TEST_MSSQL: %v", err)
	}
	q := u.Query()
	q.Set("database", dbName)
	u.RawQuery = q.Encode()
	dsn := u.String()

	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		t.Fatalf("open %s: %v", dbName, err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping %s: %v", dbName, err)
	}
	testutil.SetupMSSQLFullSchema(t, db)
	return db, dsn
}
