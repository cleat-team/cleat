package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestMySQLSortableStateWriterRetries(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	var retries atomic.Int64
	store.lockConflictRetries = &retries
	const name = "sort-retry"
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1,
		WASMBytes: []byte{1}, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	// The session variable survives rollback. Fail the first projection DML
	// in each case and let the second attempt write normally.
	if _, err := db.Exec(`CREATE TRIGGER test_projection_timeout BEFORE INSERT ON workflow_state_sort
		FOR EACH ROW BEGIN
			IF @test_projection_error IS NOT NULL THEN
				SET @test_projection_errno = @test_projection_error;
				SET @test_projection_error = NULL;
				SIGNAL SQLSTATE 'HY000' SET MYSQL_ERRNO = @test_projection_errno,
					MESSAGE_TEXT = 'injected projection failure';
			END IF;
		END`); err != nil {
		t.Fatal(err)
	}
	state := map[string]string{"rank": "committed"}
	events := []EventRecord{{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op",
		Response: `{}`, TimestampMs: 1000}}
	for _, tc := range []struct {
		id, status string
		events     int
		write      func(string, int64) error
	}{
		{"publish", "running", 0, func(id string, gen int64) error {
			return store.PublishQueryState(ctx, id, "writer", gen, state)
		}},
		{"complete", "done", 0, func(id string, gen int64) error {
			return store.CompleteWorkflow(ctx, id, "writer", gen, "{}", state)
		}},
		{"fail", "failed", 0, func(id string, gen int64) error {
			return store.FailWorkflow(ctx, id, "writer", gen, "failure", "", "", state)
		}},
		{"dead-letter", "dead_lettered", 0, func(id string, gen int64) error {
			return store.MoveToDeadLetterQueue(ctx, id, "writer", gen, "failure", "", "", state)
		}},
		{"continue", "done", 1, func(id string, gen int64) error {
			successor, err := store.ContinueAsNew(ctx, id, "writer", gen, name, 1, []byte("{}"), events, "{}", state, 0)
			if err != nil {
				return err
			}
			var count int
			err = db.QueryRow(`SELECT COUNT(*) FROM workflow_instances WHERE continued_from = ? AND id = ?`, id, successor).Scan(&count)
			if err != nil || count != 1 {
				return fmt.Errorf("returned successor %q, found %d: %v", successor, count, err)
			}
			return nil
		}},
		{"defer", "terminating", 1, func(id string, gen int64) error {
			return store.MarkFailureForDeferPhase(ctx, id, "writer", gen,
				DeferPhaseFailure{Status: "failed", QueryState: state}, events)
		}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if _, _, err := store.StartNewRun(ctx, tc.id, name, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
				t.Fatal(err)
			}
			claim, err := claimSpecific(t, ctx, store, tc.id, "writer")
			if err != nil {
				t.Fatal(err)
			}
			before := retries.Load()
			if err := tc.write(tc.id, claim.Generation+1); !errors.Is(err, ErrFenceLost) || retries.Load() != before {
				t.Fatalf("lost fence: %v, retry delta %d", err, retries.Load()-before)
			}
			for _, number := range []int{1644, 1205} {
				if _, err := db.Exec(`SET @test_projection_error = ?`, number); err != nil {
					t.Fatal(err)
				}
				err := tc.write(tc.id, claim.Generation)
				if number == 1644 {
					if err == nil || retries.Load() != before {
						t.Fatalf("ordinary SQL failure: %v, retry delta %d", err, retries.Load()-before)
					}
				} else if err != nil || retries.Load() != before+1 {
					t.Fatalf("lock conflict: %v, retry delta %d", err, retries.Load()-before)
				}
			}
			var status, doc, projected string
			err = db.QueryRow(`SELECT w.status, JSON_UNQUOTE(JSON_EXTRACT(w.query_state, '$.rank')), s.sort_bytes
				FROM workflow_instances w JOIN workflow_state_sort s ON s.run_id = w.id
				WHERE w.id = ? AND s.state_key = 'rank'`, tc.id).Scan(&status, &doc, &projected)
			if err != nil || status != tc.status || doc != state["rank"] || projected != doc {
				t.Fatalf("status=%s document=%q projection=%q: %v", status, doc, projected, err)
			}
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM event_history WHERE workflow_id = ?`, tc.id).Scan(&count); err != nil || count != tc.events {
				t.Fatalf("event count = %d: %v", count, err)
			}
			wantSuccessors := 0
			if tc.id == "continue" {
				wantSuccessors = 1
			}
			if err := db.QueryRow(`SELECT COUNT(*) FROM workflow_instances WHERE continued_from = ?`, tc.id).Scan(&count); err != nil || count != wantSuccessors {
				t.Fatalf("successor count = %d: %v", count, err)
			}
		})
	}
}

func TestMySQLSortableStateConcurrentPublishes(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	ctx := context.Background()
	const name = "sort-concurrent"
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1,
		WASMBytes: []byte{1}, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	const runs = 32
	for round := 0; round < 6; round++ {
		start := make(chan struct{})
		var writers sync.WaitGroup
		claims := make([]*WorkflowInstance, 0, runs)
		for i := 0; i < runs; i++ {
			id := fmt.Sprintf("sort-%02d-%02d", round, i)
			if _, _, err := store.StartNewRun(ctx, id, name, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
				t.Fatal(err)
			}
			claim, err := claimSpecific(t, ctx, store, id, "writer")
			if err != nil {
				t.Fatal(err)
			}
			claims = append(claims, claim)
		}
		for i, claim := range claims {
			id := claim.ID
			writers.Go(func() {
				<-start
				for _, rank := range []string{fmt.Sprintf("%02d", i), fmt.Sprintf("%02d", i+1)} {
					if err := store.PublishQueryState(ctx, id, "writer", claim.Generation, map[string]string{"rank": rank}); err != nil {
						t.Errorf("publish %s: %v", id, err)
						return
					}
					if ok, err := store.Heartbeat(ctx, id, "writer", claim.Generation); err != nil || !ok {
						t.Errorf("heartbeat %s: %t, %v", id, ok, err)
						return
					}
				}
				if err := store.CompleteWorkflow(ctx, id, "writer", claim.Generation, "{}", map[string]string{"rank": id}); err != nil {
					t.Errorf("complete %s: %v", id, err)
				}
			})
		}
		close(start)
		writers.Wait()
	}
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM workflow_instances w JOIN workflow_state_sort s ON s.run_id = w.id
		WHERE w.status = 'done' AND s.state_key = 'rank' AND s.sort_bytes = CAST(w.id AS BINARY)
		AND s.sort_bytes = CAST(JSON_UNQUOTE(JSON_EXTRACT(w.query_state, '$.rank')) AS BINARY)`).Scan(&count)
	if err != nil || count != 6*runs {
		t.Fatalf("consistent terminal projections = %d: %v", count, err)
	}
}

func TestMySQLSortableStateRetriesAfterInnoDBTimeout(t *testing.T) {
	db, store, name := mysqlChangeFeedDB(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var retries atomic.Int64
	cfg, err := mysql.ParseDSN(os.Getenv("CLEAT_TEST_MYSQL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = name
	if cfg.Params == nil {
		cfg.Params = make(map[string]string)
	}
	cfg.Params["innodb_lock_wait_timeout"] = "1"
	pool, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	writer := NewMySQLStore(pool)
	writer.lockConflictRetries = &retries

	const id = "sort-innodb-timeout"
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: id, Version: 1,
		WASMBytes: []byte{1}, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.StartNewRun(ctx, id, id, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}
	claim, err := claimSpecific(t, ctx, store, id, "writer")
	if err != nil {
		t.Fatal(err)
	}
	// Lock the projected key and its referenced run. The writer must roll
	// back the entire attempt, including any event append, before retrying.
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.ExecContext(ctx, `INSERT INTO workflow_state_sort VALUES (?, ?, 'rank', 'uncommitted')`, DefaultTenantUUID, id); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		result <- writer.MarkFailureForDeferPhase(ctx, id, "writer", claim.Generation,
			DeferPhaseFailure{Status: "failed", QueryState: map[string]string{"rank": "committed"}},
			[]EventRecord{{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op", Response: `{}`, TimestampMs: 1000}})
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for retries.Load() == 0 {
		select {
		case err := <-result:
			t.Fatalf("writer returned before retrying the lock timeout: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	var status, pending, projected string
	var events int
	err = db.QueryRow(`SELECT w.status, w.pending_terminal_status, s.sort_bytes,
		(SELECT COUNT(*) FROM event_history WHERE workflow_id = w.id)
		FROM workflow_instances w JOIN workflow_state_sort s ON s.run_id = w.id AND s.state_key = 'rank'
		WHERE w.id = ?`, id).Scan(&status, &pending, &projected, &events)
	if err != nil || status != "terminating" || pending != "failed" || projected != "committed" || events != 1 {
		t.Fatalf("status=%s/%s projection=%q events=%d: %v", status, pending, projected, events, err)
	}
}
