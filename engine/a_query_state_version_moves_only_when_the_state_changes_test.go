package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// cleat#4552. A run's query_state_version is what lets a reader ask for "state at least this new". The promise it has to keep is narrow and is kept by SQL in about twenty
// statements across three dialects, the stored routine finalize_workflow_status among them, so it is checked by DRIVING each writer on a real database and reading the number back:
//
//   - a write that CHANGES the stored state moves the version by exactly one;
//   - a write that stores what was already stored does not move it (a replayed run publishes the same state again, and that must not look like news);
//   - a write that loses the claim moves nothing.
//
// This is the runtime half of TestEveryQueryStateWriterBumpsTheVersion, which reads the SQL text. Neither is enough alone: a scan cannot see SQL composed in a string or inside a
// routine, and a driven path cannot cover a writer nobody thought to drive. And it is the half that catches a bump written in the wrong place: MySQL evaluates an UPDATE's
// assignments left to right, so a version assigned AFTER query_state compares the new value with itself and never moves, which no scan of the text can tell from a correct one.

// versionReader returns the run's version through the store's own reader, and fails the test if the store has none.
func versionOf(t *testing.T, ctx context.Context, store WorkflowStore, id string) int64 {
	t.Helper()
	r, ok := store.(QueryStateVersionReader)
	if !ok {
		t.Fatalf("%T does not implement QueryStateVersionReader", store)
	}
	info, found, err := r.ReadQueryStateVersion(ctx, id)
	if err != nil {
		t.Fatalf("ReadQueryStateVersion(%s): %v", id, err)
	}
	if !found {
		t.Fatalf("ReadQueryStateVersion(%s): the run is not found", id)
	}
	return info.Version
}

// stateWriter is one way a run's query state reaches the store. run writes `state` as the claim holder; claimEnding says the path ends the claim, so the same run cannot be written
// by it twice.
type stateWriter struct {
	name string
	run  func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error
}

func queryStateWriters() []stateWriter {
	finalize := func(status, result string) func(context.Context, WorkflowStore, string, string, int64, map[string]string) error {
		return func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error {
			return store.FinalizeWorkflowSegment(ctx, id, worker, gen, nil, status, result, "", "", state, time.Now().Add(time.Hour))
		}
	}
	return []stateWriter{
		{"PublishQueryState", func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error {
			return store.PublishQueryState(ctx, id, worker, gen, state)
		}},
		{"FinalizeWorkflowSegment (ready)", finalize("ready", "")},
		{"FinalizeWorkflowSegment (done)", finalize("done", `{}`)},
		{"CompleteWorkflow", func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error {
			return store.CompleteWorkflow(ctx, id, worker, gen, `{}`, state)
		}},
		{"FailWorkflow", func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error {
			return store.FailWorkflow(ctx, id, worker, gen, "boom", "ERR", "op", state)
		}},
		{"MoveToDeadLetterQueue", func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error {
			return store.MoveToDeadLetterQueue(ctx, id, worker, gen, "boom", "ERR", "op", state)
		}},
		{"ContinueAsNew", func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error {
			_, err := store.ContinueAsNew(ctx, id, worker, gen, "intent-workflow", 1, json.RawMessage(`{}`), nil, `{}`, state, 0)
			return err
		}},
		{"MarkFailureForDeferPhase", func(ctx context.Context, store WorkflowStore, id, worker string, gen int64, state map[string]string) error {
			m, ok := store.(interface {
				MarkFailureForDeferPhase(ctx context.Context, runID, workerID string, generation int64, f DeferPhaseFailure, newEvents []EventRecord) error
			})
			if !ok {
				return errors.New("PRECONDITION FAILED: the store has no MarkFailureForDeferPhase")
			}
			return m.MarkFailureForDeferPhase(ctx, id, worker, gen, DeferPhaseFailure{Status: "failed", ErrorMsg: "boom", ErrorCode: "ERR", ErrorOp: "op", QueryState: state}, nil)
		}},
	}
}

func TestQueryStateVersionMovesOnlyWhenTheStateChanges(t *testing.T) {
	stateA := map[string]string{"status": "in_review", "n": "1"}
	stateB := map[string]string{"status": "in_review", "n": "2"}
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			// freshRun is a claimed run that has already published stateA, at version 1.
			freshRun := func(t *testing.T, label string) (string, int64) {
				t.Helper()
				id := newIntentWorkflow(t, ctx, store, "qsv-"+label)
				wf, err := claimSpecific(t, ctx, store, id, "w-qsv")
				if err != nil {
					t.Fatalf("PRECONDITION FAILED: claim: %v", err)
				}
				if v := versionOf(t, ctx, store, id); v != 0 {
					t.Fatalf("PRECONDITION FAILED: a run that has published nothing reads version %d, want 0", v)
				}
				if err := store.PublishQueryState(ctx, id, "w-qsv", wf.Generation, stateA); err != nil {
					t.Fatalf("PRECONDITION FAILED: first publish: %v", err)
				}
				if v := versionOf(t, ctx, store, id); v != 1 {
					t.Fatalf("PRECONDITION FAILED: the first publish moved the version to %d, want 1", v)
				}
				return id, wf.Generation
			}

			for _, w := range queryStateWriters() {
				w := w
				t.Run(w.name+"/a different state moves it by exactly one", func(t *testing.T) {
					id, gen := freshRun(t, "chg")
					if err := w.run(ctx, store, id, "w-qsv", gen, stateB); err != nil {
						t.Fatalf("%s: %v", w.name, err)
					}
					if got := versionOf(t, ctx, store, id); got != 2 {
						t.Errorf("after %s wrote a DIFFERENT state the version is %d, want 2 (one write that changed the state moves it by one)", w.name, got)
					}
				})
				t.Run(w.name+"/the same state does not move it", func(t *testing.T) {
					id, gen := freshRun(t, "same")
					if err := w.run(ctx, store, id, "w-qsv", gen, stateA); err != nil {
						t.Fatalf("%s: %v", w.name, err)
					}
					if got := versionOf(t, ctx, store, id); got != 1 {
						t.Errorf("after %s wrote the state the store already held the version is %d, want it left at 1 (a replay writing the same state must not look like news)", w.name, got)
					}
				})
			}

			t.Run("a writer that lost the claim moves nothing", func(t *testing.T) {
				id, gen := freshRun(t, "fence")
				err := store.PublishQueryState(ctx, id, "intruder", gen, stateB)
				if !errors.Is(err, ErrFenceLost) {
					t.Fatalf("PRECONDITION FAILED: a publish by a worker that does not hold the run = %v, want ErrFenceLost", err)
				}
				if got := versionOf(t, ctx, store, id); got != 1 {
					t.Errorf("a refused write moved the version to %d, want 1", got)
				}
			})
		})
	}
}

// The migration that adds the column also BACKFILLS it: a run that published before the migration holds state and would otherwise read as version 0, so a client that waits for
// "the first publish" would wait on a run that had already published. The backfill is checked on rows the store itself wrote, and, because migrations are applied again when a
// tracking row is missing, it is applied TWICE with a version moved by hand in between: the second pass must not touch a run that is no longer at 0.
func TestTheMigrationBackfillsTheVersionOfRunsThatAlreadyHoldState(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			var (
				db      *sql.DB
				table   string
				apply   func(src string) error
				fileDir string
			)
			switch s := store.(type) {
			case *PostgresStore:
				db, table, fileDir = s.db, "workflow_payloads", "postgres/013_query_state_carries_a_version.sql"
				// 013 recreates the ten-argument finalize_workflow_status, which migration 016 DROPs and replaces with an eleven-argument one. Left beside it, every ten-argument
				// call is ambiguous (MEASURED 2026-12-01: SQLSTATE 42725 in TestFinalizeWorkflowStatus_SQLFenceGuard, in a full run), so 016 is applied after it, as the runner would.
				apply = func(src string) error {
					if _, err := db.ExecContext(ctx, src); err != nil {
						return err
					}
					later, err := os.ReadFile(filepath.Join("..", "migrations", "postgres", "016_the_change_feed_is_written_by_triggers.sql"))
					if err != nil {
						return err
					}
					_, err = db.ExecContext(ctx, string(later))
					return err
				}
			case *MySQLStore:
				db, table, fileDir = s.db, "workflow_instances", "mysql/014_query_state_carries_a_version.sql"
				apply = func(src string) error {
					for _, stmt := range splitMySQLDelimited(src) {
						if strings.TrimSpace(stmt) == "" {
							continue
						}
						if _, err := db.ExecContext(ctx, stmt); err != nil {
							return fmt.Errorf("%w\nstatement:\n%s", err, stmt)
						}
					}
					return nil
				}
			case *MSSQLStore:
				// This arm applies the file through the harness's own pool, which holds the cross-tenant ('admin') predicate form and so sees every row. That is NOT what a
				// migration run sees (a session with no tenant context, on the plain form, which the tenant filter hides every row from), and an arm like this one passed
				// against a backfill that matched nothing there: see TestTheSQLServerBackfillReachesRowsFromASessionWithNoTenantContext, which is the production-shaped one.
				db, table, fileDir = s.db, "workflow_instances", "mssql/022_query_state_carries_a_version.sql"
				apply = func(src string) error {
					for _, batch := range splitOnGo(src) {
						if _, err := db.ExecContext(ctx, batch); err != nil {
							return fmt.Errorf("%w\nbatch:\n%s", err, batch)
						}
					}
					return nil
				}
			default:
				t.Fatalf("PRECONDITION FAILED: unexpected store type %T", store)
			}
			raw, err := fs.ReadFile(os.DirFS(filepath.Join("..", "migrations")), fileDir) // DirFS cannot leave the migrations directory
			if err != nil {
				t.Fatalf("read migration: %v", err)
			}
			src := string(raw)

			withState := newIntentWorkflow(t, ctx, store, "bf-state")
			wf, err := claimSpecific(t, ctx, store, withState, "w-bf")
			if err != nil {
				t.Fatalf("PRECONDITION FAILED: claim: %v", err)
			}
			if err := store.PublishQueryState(ctx, withState, "w-bf", wf.Generation, map[string]string{"status": "in_review"}); err != nil {
				t.Fatalf("PRECONDITION FAILED: publish: %v", err)
			}
			empty := newIntentWorkflow(t, ctx, store, "bf-empty") // never publishes anything

			// Put both back to the state of a database that predates the column's use: version 0, state as it was written.
			if _, err := db.ExecContext(ctx, "UPDATE "+table+" SET query_state_version = 0"); err != nil {
				t.Fatalf("PRECONDITION FAILED: zero the versions: %v", err)
			}
			if a, b := versionOf(t, ctx, store, withState), versionOf(t, ctx, store, empty); a != 0 || b != 0 {
				t.Fatalf("PRECONDITION FAILED: versions after zeroing are %d and %d, want 0 and 0", a, b)
			}

			if err := apply(src); err != nil {
				t.Fatalf("apply the migration: %v", err)
			}
			if got := versionOf(t, ctx, store, withState); got != 1 {
				t.Errorf("a run that holds state reads version %d after the backfill, want 1", got)
			}
			if got := versionOf(t, ctx, store, empty); got != 0 {
				t.Errorf("a run that holds no state reads version %d after the backfill, want 0", got)
			}

			if _, err := db.ExecContext(ctx, "UPDATE "+table+" SET query_state_version = 7 WHERE id = "+quotedID(backend.Name(), withState)); err != nil {
				t.Fatalf("PRECONDITION FAILED: move one version by hand: %v", err)
			}
			if err := apply(src); err != nil {
				t.Fatalf("apply the migration a second time: %v", err)
			}
			if got := versionOf(t, ctx, store, withState); got != 7 {
				t.Errorf("a second application moved a run at version 7 to %d: the backfill must leave a run that is no longer at 0 alone", got)
			}
		})
	}
}

// quotedID is a string literal for a run id of this test's own making (letters, digits and hyphens), in the dialect's spelling.
func quotedID(dialect, id string) string {
	return "'" + strings.ReplaceAll(id, "'", "''") + "'"
}

// A state that differs only in the CASE of a key or a value is a different state. SQL Server's default collation is case-insensitive, so a plain `=` between the old and new text
// calls these equal and the write would not move the version; the comparison there is BINARY (Latin1_General_100_BIN2) for exactly this, and nothing else in this file would notice
// the difference. PostgreSQL's jsonb and MySQL's JSON compare case-sensitively already, and are in the loop so the answer is the same on every dialect.
func TestAWriteThatDiffersOnlyInCaseMovesTheVersion(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			id := newIntentWorkflow(t, ctx, store, "qsv-case")
			wf, err := claimSpecific(t, ctx, store, id, "w-case")
			if err != nil {
				t.Fatalf("PRECONDITION FAILED: claim: %v", err)
			}
			steps := []struct {
				state map[string]string
				want  int64
				what  string
			}{
				{map[string]string{"status": "open"}, 1, "the first state"},
				{map[string]string{"Status": "open"}, 2, "the same key spelled with a capital"},
				{map[string]string{"Status": "OPEN"}, 3, "the same value in capitals"},
				{map[string]string{"Status": "OPEN"}, 3, "the same state again (must not move)"},
			}
			for _, s := range steps {
				if err := store.PublishQueryState(ctx, id, "w-case", wf.Generation, s.state); err != nil {
					t.Fatalf("PRECONDITION FAILED: publish %v: %v", s.state, err)
				}
				if got := versionOf(t, ctx, store, id); got != s.want {
					t.Errorf("after %s the version is %d, want %d", s.what, got, s.want)
				}
			}
		})
	}
}
