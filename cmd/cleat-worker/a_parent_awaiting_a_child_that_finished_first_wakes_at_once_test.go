package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#3782, through the real worker. A parent that awaits a child suspends with the 30 s fallback wake; a child that finishes while the parent is still `running` wakes
// nothing (finalize_workflow_status wakes the parent only WHERE status IN ('ready', 'suspended')), and the parent used to sleep the fallback for a child long finished.
//
// This drives a REAL guest (testdata/awaitchildwake) through the worker's executeWorkflow against a REAL store, and reproduces the ordering without a race: a store wrapper
// finishes the child, through the unwrapped store, at the moment the parent's first `ready` finalize begins, when the parent is `running` and the guest has already read the child
// as unfinished. What it asserts is what the issue measured and what the engine-level rows cannot see: that the worker hands the store the child set (the seam), the parent's
// stored wake is due at once, the very next claim takes it, the guest then finishes with the child's result, and the worker nudges its own claim loop NOW and not at +30 s.

type childFirstHook struct {
	parent string
	run    func()
	once   sync.Once
}

func (h *childFirstHook) before(runID, finalStatus string) {
	if runID == h.parent && finalStatus == "ready" {
		h.once.Do(h.run)
	}
}

// Each wrapper embeds the concrete store, so every optional interface is still promoted, and overrides only the finalize.
type childFirstPostgres struct {
	*engine.PostgresStore
	hook *childFirstHook
}

func (s *childFirstPostgres) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus, result, errorCode, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	s.hook.before(runID, finalStatus)
	return s.PostgresStore.FinalizeWorkflowSegment(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
}

type childFirstMySQL struct {
	*engine.MySQLStore
	hook *childFirstHook
}

func (s *childFirstMySQL) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus, result, errorCode, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	s.hook.before(runID, finalStatus)
	return s.MySQLStore.FinalizeWorkflowSegment(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
}

type childFirstMSSQL struct {
	*engine.MSSQLStore
	hook *childFirstHook
}

func (s *childFirstMSSQL) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus, result, errorCode, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	s.hook.before(runID, finalStatus)
	return s.MSSQLStore.FinalizeWorkflowSegment(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
}

func TestAParentAwaitingAChildThatFinishedFirstWakesAtOnce(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		dialect := dialect
		t.Run(string(dialect), func(t *testing.T) {
			ctx := context.Background()
			var db *sql.DB
			if dialect == testutil.DialectPostgres {
				db = testutil.SuiteTestDB(t, "cleat_worker") // a database of this run's own
			} else {
				db = testutil.TestDB(t, dialect)
			}
			admin := testutil.AdminDB(t, db, dialect) // sees every tenant's rows (SQL Server applies its security policies to the raw pool)
			hook := &childFirstHook{}
			var store, base engine.WorkflowStore
			switch dialect {
			case testutil.DialectPostgres:
				pg := engine.NewPostgresStore(db)
				base, store = pg, &childFirstPostgres{PostgresStore: pg, hook: hook}
			case testutil.DialectMySQL:
				my := engine.NewMySQLStore(db)
				base, store = my, &childFirstMySQL{MySQLStore: my, hook: hook}
			default:
				s, closer, err := engine.NewMSSQLStoreFactory(os.Getenv("CLEAT_TEST_MSSQL")).OpenStore(ctx, engine.DefaultTenantUUID)
				if err != nil {
					t.Fatalf("opening the SQL Server store: %v", err)
				}
				t.Cleanup(func() { _ = closer.Close() })
				ms, ok := s.(*engine.MSSQLStore)
				if !ok {
					t.Fatalf("the SQL Server factory returned %T, want *engine.MSSQLStore", s)
				}
				base, store = ms, &childFirstMSSQL{MSSQLStore: ms, hook: hook}
			}

			wasmBytes := buildAwaitChildWakeFixture(t)
			meta, err := wasm.ReadMetadata(wasmBytes)
			if err != nil {
				t.Fatalf("ReadMetadata: %v", err)
			}
			const defName = "awaitchildwake" // the guest starts a child of this name
			if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
				Name: defName, Version: meta.WorkflowVersion, WASMBytes: wasmBytes, ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
			}); err != nil {
				t.Fatalf("DeployWorkflowDef: %v", err)
			}

			logs := &syncBuffer{}
			w := newRealDeferPhaseWorker(t, db, store, logs)
			suffix := fmt.Sprintf("%d", time.Now().UnixNano())
			w.id = "acw-" + suffix

			// newRealDeferPhaseWorker leaves timerNudge nil (only main builds one). A REAL clock, so at(time.Now()) is a delay of about nothing; a frozen one would turn it
			// into the segment's run time plus the slack. The delays are recorded and nothing is scheduled.
			var mu sync.Mutex
			var delays []time.Duration
			nudger := newDispatchNudger(make(chan struct{}, 8))
			nudger.afterFunc = func(d time.Duration, _ func()) {
				mu.Lock()
				delays = append(delays, d)
				mu.Unlock()
			}
			w.timerNudge = nudger

			parentID := "acw-parent-" + suffix
			if _, _, err := store.StartNewRun(ctx, parentID, defName, meta.WorkflowVersion, json.RawMessage(`{"__entry_point":"run"}`), "", engine.DefaultTenantUUID, 0); err != nil {
				t.Fatalf("StartNewRun: %v", err)
			}
			hook.parent = parentID

			var finishErr error
			var finished string
			hook.run = func() {
				// The parent is `running` here and its guest has already read the child as unfinished: this is the ordering of cleat#3782. Finish the child through the
				// UNWRAPPED store, keeping only the parent's own child; anything else claimed is put back, as claimOne does.
				// Which run is the child comes from the table: a claimed instance does not carry its parent.
				var childID string
				q := map[testutil.Dialect]string{
					testutil.DialectPostgres: `SELECT id FROM workflow_leases WHERE parent_workflow_id = $1`,
					testutil.DialectMySQL:    `SELECT id FROM workflow_instances WHERE parent_workflow_id = ?`,
					testutil.DialectMSSQL:    `SELECT id FROM workflow_instances WHERE parent_workflow_id = @p1`,
				}[dialect]
				if err := admin.QueryRow(q, parentID).Scan(&childID); err != nil {
					finishErr = fmt.Errorf("find the child of %s: %w", parentID, err)
					return
				}
				claimed, err := base.ClaimWorkflows(ctx, "acw-child-"+suffix, 50)
				if err != nil {
					finishErr = fmt.Errorf("claim the child: %w", err)
					return
				}
				for _, wf := range claimed {
					if wf.ID != childID {
						if err := base.ReleaseWorkflow(ctx, wf.ID, "acw-child-"+suffix, wf.Generation, wf.NextWakeAt); err != nil {
							t.Logf("releasing %s, which this test claimed but does not own: %v", wf.ID, err)
						}
						continue
					}
					if err := base.FinalizeWorkflowSegment(ctx, wf.ID, "acw-child-"+suffix, wf.Generation, nil, "done", `{"leaf":"done"}`, "", "", map[string]string{}, time.Time{}); err != nil {
						finishErr = fmt.Errorf("finalize the child done: %w", err)
						return
					}
					finished = wf.ID
				}
			}

			wf := claimOne(t, ctx, store, w.id, parentID)
			runExecuteWorkflow(w, wf)
			if finishErr != nil || finished == "" {
				t.Fatalf("UNMEASURED: the child was not finished before the parent's finalize (finished=%q, err=%v), so the ordering under test did not occur (logs:\n%s)", finished, finishErr, logs.String())
			}

			got, err := store.GetWorkflowByID(ctx, parentID)
			if err != nil || got == nil {
				t.Fatalf("GetWorkflowByID = (%v, %v)", got, err)
			}
			if got.Status != "ready" {
				t.Fatalf("after the first segment the parent is %q, want ready (suspended on its await) (logs:\n%s)", got.Status, logs.String())
			}
			// (a) The stored wake. The fallback is +30 s from the finalize; the fix brings it to the store's now, which is in the past by the time it is read here. Measured from
			// an instant AFTER the segment, so how long the segment took (wasm load, a cold compile, -race) does not enter: a fixed run reads about zero or negative and an
			// unfixed one reads about +30 s.
			if ahead := time.Until(got.NextWakeAt); ahead > 5*time.Second {
				t.Errorf("(a) the parent's next_wake_at is %s ahead of now, want it due: the child had already finished and the parent sleeps the fallback", ahead.Round(time.Millisecond))
			}
			// (d) The worker polls for it now. The existing nudge for next_wake_at is recorded in the same list at about +30 s, so the smallest delay is the discriminator.
			mu.Lock()
			smallest := time.Duration(1<<62 - 1)
			for _, d := range delays {
				if d < smallest {
					smallest = d
				}
			}
			recorded := append([]time.Duration(nil), delays...)
			mu.Unlock()
			if len(recorded) == 0 || smallest > time.Second {
				t.Errorf("(d) the worker's nudge delays are %v, want one of about nothing: it would poll at +30 s", recorded)
			}

			// (b) The very next claim takes the parent, with no makeDue between: its wake is already due.
			wf2 := claimOne(t, ctx, store, w.id, parentID)
			// (c) And it finishes with the child's result.
			runExecuteWorkflow(w, wf2)
			cs, ok := store.(engine.ChildWorkflowStore)
			if !ok {
				t.Fatalf("%T is not a ChildWorkflowStore", store)
			}
			out, err := cs.GetChildResult(ctx, parentID)
			if err != nil || !out.Completed {
				t.Fatalf("(c) the parent did not finish: GetChildResult = (%+v, %v) (logs:\n%s)", out, err, logs.String())
			}
			res := out.Result
			var unq string
			if json.Unmarshal([]byte(res), &unq) == nil {
				res = unq // a guest's string result is stored as a JSON string
			}
			if strings.ReplaceAll(res, " ", "") != `{"leaf":"done"}` {
				t.Errorf("(c) the parent's result is %q, want the child's {\"leaf\":\"done\"}", out.Result)
			}
		})
	}
}

// buildAwaitChildWakeFixture builds testdata/awaitchildwake the way the other worker tests build theirs.
func buildAwaitChildWakeFixture(t *testing.T) []byte {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	root := filepath.Dir(filepath.Dir(cwd)) // cmd/cleat-worker -> repo root
	out := t.TempDir()
	cmd := exec.Command("go", "run", filepath.Join(root, "cmd", "cleat"), "build", "--target", "go", "-o", out, filepath.Join(root, "testdata", "awaitchildwake"))
	cmd.Dir = root
	cmd.Env = os.Environ()
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cleat build failed:\n%s\n%v", string(b), err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("reading build output: %v", err)
	}
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".wasm") {
			b, err := os.ReadFile(filepath.Join(out, en.Name()))
			if err != nil {
				t.Fatalf("reading %s: %v", en.Name(), err)
			}
			return b
		}
	}
	t.Fatalf("no .wasm in the build output")
	return nil
}
