package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

func waitMSSQLStateBlocked(t *testing.T, ctx context.Context, db *sql.DB, holder *sql.Tx, done <-chan error) int {
	t.Helper()
	var spid int
	if err := holder.QueryRowContext(ctx, `SELECT @@SPID`).Scan(&spid); err != nil {
		t.Fatal(err)
	}
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys.dm_exec_requests WHERE blocking_session_id = @p1`, spid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return spid
		}
		select {
		case err := <-done:
			t.Fatalf("operation completed before blocking on session %d: %v", spid, err)
		case <-ctx.Done():
			t.Fatalf("waiting for a request blocked by session %d: %v", spid, ctx.Err())
		case <-poll.C:
		}
	}
}

func TestMSSQLSortableStateReconcilesAfterRCSIWait(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_rcsi", withRCSI())
	ctx, cancel := context.WithTimeout(rig.ctx, 20*time.Second)
	defer cancel()
	store := rig.storeFor(rig.tenantA)
	conn := rig.appConn(rig.tenantA)
	deployMSSQLState(t, store, 1, nil)
	execMSSQLState(t, conn, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, assigned_to)
		VALUES (N'run', N'sortable', 1, @p1, N'worker')`, rig.tenantA)

	for _, scenario := range []struct {
		name string
		hold string
		next map[string]string
		want map[string][]byte
	}{
		{
			name: "declaration",
			hold: `INSERT INTO dbo.workflow_defs (tenant_id, name, version, wasm_bytes, sortable_state_keys)
			       SELECT tenant_id, name, 2, wasm_bytes, N'["rank"]' FROM dbo.workflow_defs WHERE name = N'sortable' AND version = 1;
			       UPDATE dbo.workflow_instances SET def_version = 2 WHERE id = N'run'`,
			next: map[string]string{"rank": "a"},
			want: map[string][]byte{"rank": []byte("a")},
		},
		{
			name: "reconcile",
			hold: `UPDATE dbo.workflow_instances SET query_state = N'{"rank":"b"}' WHERE id = N'run'`,
			next: map[string]string{"other": "now absent"},
		},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			defer func() {
				if t.Failed() {
					cancel()
				}
			}()
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, scenario.hold); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- store.PublishQueryState(ctx, "run", "worker", 0, scenario.next) }()
			waitMSSQLStateBlocked(t, ctx, rig.admin, tx, done)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			requireMSSQLProjection(t, conn, "run", scenario.want)
		})
	}
}

func TestMSSQLSortableStateConcurrentPublishes(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_race", withRCSI())
	ctx, cancel := context.WithTimeout(rig.ctx, 25*time.Second)
	defer cancel()
	store := rig.storeFor(rig.tenantA)
	conn := rig.appConn(rig.tenantA)
	deployMSSQLState(t, store, 1, []string{"rank"})
	execMSSQLState(t, conn, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, assigned_to)
		VALUES (N'run', N'sortable', 1, @p1, N'worker')`, rig.tenantA)
	for round := 0; round < 6; round++ {
		start := make(chan struct{})
		results := make(chan error, 6)
		for worker := 0; worker < cap(results); worker++ {
			go func() {
				<-start
				results <- store.PublishQueryState(ctx, "run", "worker", 0, map[string]string{"rank": fmt.Sprintf("%d/%d", round, worker)})
			}()
		}
		close(start)
		for i := 0; i < cap(results); i++ {
			if err := <-results; err != nil {
				t.Errorf("round %d publish: %v", round, err)
			}
		}
		var rank string
		if err := conn.QueryRowContext(ctx, `SELECT JSON_VALUE(query_state, '$.rank') FROM dbo.workflow_instances WHERE id = N'run'`).Scan(&rank); err != nil {
			t.Fatal(err)
		}
		requireMSSQLProjection(t, conn, "run", map[string][]byte{"rank": []byte(rank)})
	}
}

func TestMSSQLSortableStateRetriesTheDeadlockVictim(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_retry")
	ctx, cancel := context.WithTimeout(rig.ctx, 30*time.Second)
	defer cancel()
	store := rig.storeFor(rig.tenantA)
	app := rig.appConn(rig.tenantA)
	owner := rig.observe(rig.tenantA)
	deployMSSQLState(t, store, 1, []string{"rank"})
	execMSSQLState(t, app, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, assigned_to)
		VALUES (N'run', N'sortable', 1, @p1, N'worker')`, rig.tenantA)
	mssqlFeedExec(t, rig.admin, `CREATE TABLE dbo.sort_retry_gate (id int PRIMARY KEY, touches int NOT NULL);
		INSERT INTO dbo.sort_retry_gate VALUES (1, 0)`)
	mssqlFeedExec(t, rig.admin, `CREATE TRIGGER dbo.sort_retry_run ON dbo.workflow_instances AFTER UPDATE AS
		BEGIN
		    SET NOCOUNT ON;
		    IF UPDATE(query_state) UPDATE dbo.sort_retry_gate SET touches += 1 WHERE id = 1;
		END`)
	mssqlFeedExec(t, rig.admin, `CREATE TRIGGER dbo.sort_retry_def ON dbo.workflow_defs AFTER UPDATE AS
		BEGIN
		    SET NOCOUNT ON;
		    IF UPDATE(max_history_length) UPDATE dbo.sort_retry_gate SET touches += 1 WHERE id = 1;
		END`)

	// Force the public operation to hold its run/definition lock and wait for
	// the test's gate. The holder then requests that first lock, forming a
	// cycle. HIGH priority makes the public operation the victim.
	for _, scenario := range []struct {
		name    string
		cycle   string
		request func() error
	}{
		{"publish", `UPDATE dbo.workflow_instances SET status = N'running' WHERE id = N'run'`,
			func() error {
				return store.PublishQueryState(ctx, "run", "worker", 0, map[string]string{"rank": "retried"})
			}},
		{"stated", `UPDATE dbo.workflow_defs SET min_version = 3 WHERE name = N'sortable' AND version = 1`,
			func() error {
				return store.DeployWorkflowDef(ctx, &WorkflowDef{Name: "sortable", Version: 1, WASMBytes: []byte{0}, MaxHistoryLength: 101, SortableStateKeys: []string{"rank"}})
			}},
		{"omitted", `UPDATE dbo.workflow_defs SET min_version = 3 WHERE name = N'sortable' AND version = 1`,
			func() error {
				return store.DeployWorkflowDef(ctx, &WorkflowDef{Name: "sortable", Version: 1, WASMBytes: []byte{0}, MaxHistoryLength: 102})
			}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			tx, err := owner.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `SET DEADLOCK_PRIORITY HIGH;
				UPDATE dbo.sort_retry_gate SET touches += 1000 WHERE id = 1`); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- scenario.request() }()
			waitMSSQLStateBlocked(t, ctx, rig.admin, tx, done)
			if _, err := tx.ExecContext(ctx, scenario.cycle); err != nil {
				t.Fatalf("high priority holder should survive the cycle: %v", err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("deadlock victim failed to retry: %v", err)
			}
		})
	}
	var touches int
	if err := rig.admin.QueryRowContext(ctx, `SELECT touches FROM dbo.sort_retry_gate WHERE id = 1`).Scan(&touches); err != nil || touches != 3 {
		t.Fatalf("committed gate writes = %d, want one per retried operation: %v", touches, err)
	}
	requireMSSQLProjection(t, app, "run", map[string][]byte{"rank": []byte("retried")})
	if config, err := store.LoadWorkflowConfig(ctx, "sortable", 1); err != nil || config != 102 {
		t.Fatalf("retried definition config = %d: %v", config, err)
	}
	keys, err := WorkflowDefSortableStateKeys(ctx, store, "sortable", 1)
	if err != nil || len(keys) != 1 || keys[0] != "rank" {
		t.Fatalf("retried definition keys = %v: %v", keys, err)
	}
}

func TestMSSQLSortableStateRedeployAndPublishWithRCSIOff(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_rcsi_off")
	ctx, cancel := context.WithTimeout(rig.ctx, 25*time.Second)
	defer cancel()
	var rcsi bool
	if err := rig.admin.QueryRowContext(ctx, `SELECT is_read_committed_snapshot_on FROM sys.databases WHERE database_id = DB_ID()`).Scan(&rcsi); err != nil || rcsi {
		t.Fatalf("expected read committed snapshot off: %v, %v", rcsi, err)
	}
	store := rig.storeFor(rig.tenantA)
	conn := rig.appConn(rig.tenantA)
	deployMSSQLState(t, store, 1, []string{"rank"})
	execMSSQLState(t, conn, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, assigned_to)
		VALUES (N'run', N'sortable', 1, @p1, N'worker')`, rig.tenantA)
	for i, def := range []*WorkflowDef{
		{Name: "sortable", Version: 1, WASMBytes: []byte{0}, MaxHistoryLength: 11, SortableStateKeys: []string{"rank"}},
		{Name: "sortable", Version: 1, WASMBytes: []byte{0}, MaxHistoryLength: 12},
		{Name: "sortable", Version: 1, WASMBytes: []byte{1}, MaxHistoryLength: 13},
	} {
		publish := make(chan error, 1)
		deploy := make(chan error, 1)
		rank := fmt.Sprint(i)
		start := make(chan struct{})
		go func() { <-start; deploy <- store.DeployWorkflowDef(ctx, def) }()
		var holder *sql.Tx
		if i == 2 {
			// A changed binary takes the definition lookup lock and then scans
			// the open runs. Hold the run so the lookup's locks can be inspected.
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			holder = tx
			defer holder.Rollback()
			if _, err := holder.ExecContext(ctx, `UPDATE dbo.workflow_instances SET status = N'running' WHERE id = N'run'`); err != nil {
				t.Fatal(err)
			}
			close(start)
			spid := waitMSSQLStateBlocked(t, ctx, rig.admin, holder, deploy)
			var keyLocks string
			err = rig.admin.QueryRowContext(ctx, `SELECT COALESCE(STRING_AGG(l.request_mode, ','), '')
				FROM sys.dm_exec_requests AS r
				JOIN sys.dm_tran_locks AS l ON l.request_session_id = r.session_id
				JOIN sys.partitions AS p ON p.hobt_id = l.resource_associated_entity_id
				WHERE r.blocking_session_id = @p1 AND p.object_id = OBJECT_ID(N'dbo.workflow_defs')
				  AND l.resource_type = N'KEY' AND l.request_status = N'GRANT'`, spid).Scan(&keyLocks)
			if err != nil || keyLocks == "" {
				t.Fatalf("blocked replacement definition key locks = %q: %v", keyLocks, err)
			}
			t.Logf("blocked unforced replacement definition key lock modes %s", keyLocks)
		}
		go func() {
			<-start
			publish <- store.PublishQueryState(ctx, "run", "worker", 0, map[string]string{"rank": rank})
		}()
		if holder != nil {
			if err := holder.Commit(); err != nil {
				t.Fatal(err)
			}
		} else {
			close(start)
		}
		if err := <-publish; err != nil {
			t.Fatal(err)
		}
		err := <-deploy
		wantConfig := def.MaxHistoryLength
		if i == 2 {
			if !errors.Is(err, ErrWorkflowDefInUse) {
				t.Fatalf("changed binary with open runs = %v", err)
			}
			wantConfig = 12
		} else if err != nil {
			t.Fatal(err)
		}
		if got, err := store.LoadWorkflowConfig(ctx, "sortable", 1); err != nil || got != wantConfig {
			t.Fatalf("definition config = %d, want %d: %v", got, wantConfig, err)
		}
		requireMSSQLProjection(t, conn, "run", map[string][]byte{"rank": []byte(rank)})
	}
}
