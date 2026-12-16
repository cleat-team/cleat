package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/migration"
)

// BenchmarkMSSQLSortableState measures 64-row batches on a 250,000-run,
// 4 KiB background corpus. Run with -benchtime=7x on an otherwise idle server.
func BenchmarkMSSQLSortableState(b *testing.B) {
	db, _ := mssqlFeedScratchDB(b, "4647_bench")
	ctx := context.Background()
	if err := migration.NewRunner(db, migration.DialectMSSQL, filepath.Join("..", "migrations")).Run(ctx); err != nil {
		b.Fatal(err)
	}
	conn := mssqlFeedConn(b, db, DefaultTenantUUID)
	exec := func(tb testing.TB, query string, args ...any) {
		tb.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			tb.Fatal(err)
		}
	}
	const (
		population = 250_000
		batch      = 64
	)
	keys := make([]string, 8)
	values := map[string]string{}
	for i := range keys {
		keys[i] = fmt.Sprintf("k%d", i)
		values[keys[i]] = strings.Repeat("x", 200)
	}
	// One of the eight values exercises trimming after UTF-8 encoding.
	values[keys[1]] = strings.Repeat("x", 199) + "\x00"
	docs := make([]string, 2)
	for i := range docs {
		values[keys[0]] = strings.Repeat(fmt.Sprint(i), 200)
		values["pad"] = strings.Repeat("x", 370)
		raw, err := json.Marshal(values)
		if err != nil {
			b.Fatal(err)
		}
		docs[i] = string(raw)
	}
	store := NewMSSQLStore(db)
	for version := 1; version <= 2; version++ {
		def := &WorkflowDef{Name: "sortable", Version: version, WASMBytes: []byte{0}}
		if version == 2 {
			def.SortableStateKeys = keys
		}
		if err := store.DeployWorkflowDef(ctx, def); err != nil {
			b.Fatal(err)
		}
	}

	exec(b, `ALTER DATABASE CURRENT SET RECOVERY SIMPLE`)
	exec(b, `DISABLE TRIGGER dbo.trg_workflow_instances_state_sort ON dbo.workflow_instances`)
	for low := 1; low <= population; low += 5000 {
		exec(b, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, query_state)
		      SELECT RIGHT(CONCAT(N'000000', value), 6), N'sortable', 1, @p1, @p2
		      FROM GENERATE_SERIES(@p3, @p4)`, DefaultTenantUUID, docs[0], low, min(low+4999, population))
	}
	exec(b, `CREATE TABLE #sort_sample (id nvarchar(255) PRIMARY KEY);
	      INSERT INTO #sort_sample SELECT TOP (64) id FROM dbo.workflow_instances ORDER BY id`)

	for _, mode := range []struct {
		name    string
		trigger bool
		version int
	}{
		{"baseline", false, 1},
		{"zero_keys", true, 1},
		{"eight_keys", true, 2},
	} {
		if mode.version == 2 {
			// Seed the eight-key corpus outside the timed workload. Compute each
			// seed value once because every background run has the same document.
			exec(b, `DISABLE TRIGGER dbo.trg_workflow_instances_state_sort ON dbo.workflow_instances`)
			exec(b, `UPDATE w SET query_state = @p1
			      FROM dbo.workflow_instances AS w JOIN #sort_sample AS s ON s.id = w.id`, docs[0])
			values[keys[0]] = strings.Repeat("0", 200)
			for low := 1; low <= population; low += 5000 {
				high := min(low+4999, population)
				exec(b, `UPDATE dbo.workflow_instances SET def_version = 2
				    WHERE id BETWEEN RIGHT(CONCAT(N'000000', @p1), 6) AND RIGHT(CONCAT(N'000000', @p2), 6)`, low, high)
				args := []any{low, high}
				for _, key := range keys {
					args = append(args, bytes.TrimRight([]byte(values[key]), "\x00"))
				}
				exec(b, `INSERT INTO dbo.workflow_state_sort (tenant_id, run_id, state_key, sort_bytes)
				    SELECT w.tenant_id, w.id, k.state_key, k.sort_bytes
				    FROM dbo.workflow_instances AS w
				    CROSS JOIN (VALUES (N'k0', @p3), (N'k1', @p4), (N'k2', @p5), (N'k3', @p6),
				                       (N'k4', @p7), (N'k5', @p8), (N'k6', @p9), (N'k7', @p10)) AS k(state_key, sort_bytes)
				    WHERE w.id BETWEEN RIGHT(CONCAT(N'000000', @p1), 6) AND RIGHT(CONCAT(N'000000', @p2), 6)`, args...)
			}
		}
		if mode.trigger {
			exec(b, `ENABLE TRIGGER dbo.trg_workflow_instances_state_sort ON dbo.workflow_instances`)
		}
		for _, workload := range []string{"publish", "start_empty", "status_heartbeat"} {
			b.Run(mode.name+"/"+workload, func(b *testing.B) {
				if workload == "publish" {
					b.StopTimer()
					exec(b, `UPDATE w SET query_state = @p1
					      FROM dbo.workflow_instances AS w JOIN #sort_sample AS s ON s.id = w.id`, docs[0])
					b.StartTimer()
				}
				b.ReportMetric(batch, "runs/op")
				for i := 0; i < b.N; i++ {
					switch workload {
					case "publish":
						exec(b, `UPDATE w SET query_state = @p1
						      FROM dbo.workflow_instances AS w JOIN #sort_sample AS s ON s.id = w.id`, docs[(i+1)%2])
					case "start_empty":
						exec(b, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id)
						      SELECT CONCAT(N'new-', @p1, N'-', id), N'sortable', @p2, @p3 FROM #sort_sample`,
							fmt.Sprintf("%s-%d-%d", mode.name, b.N, i), mode.version, DefaultTenantUUID)
					case "status_heartbeat":
						exec(b, `UPDATE w SET heartbeat_at = SYSUTCDATETIME(), status = N'running'
						      FROM dbo.workflow_instances AS w JOIN #sort_sample AS s ON s.id = w.id`)
					}
				}
			})
		}
		var projected int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.workflow_state_sort`).Scan(&projected); err != nil {
			b.Fatal(err)
		}
		want := 0
		if mode.version == 2 {
			want = population * len(keys)
		}
		if projected != want {
			b.Fatalf("%s projected %d rows, want %d", mode.name, projected, want)
		}
	}
}
