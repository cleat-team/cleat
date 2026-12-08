package engine

// cleat#4728, on a real store, every dialect, no guest toolchain.
//
// PART 1. A parent that suspended on a running child holds [await_child pending@0]. An operator then force-fails it and re-replays it, which appends
// [admin_action(force_fail)@1, admin_action(re_replay)@2]. The child finishes and the parent wakes. Before cleat#4728 the await was refused (cleat#4535: its
// answer would have been written over a row that two later rows follow). Now it resumes: the pending row is read as superseded, the operator rows are skipped
// as the guest's other steps skip them, and the answer is recorded at the tail, so no stored row changes and the checksum chain still verifies.
//
// PART 2. A run force-completed or force-failed while it waits on a child and owes defers is replayed as a defer SEGMENT over
// [defer@0, await_child pending@1, admin_action@2]. The segment's re-suspend marker, and the drain records after it, used to be given steps 1 and 2: the
// pending row's step and the AUDIT ROW's step. The store's conflict clause makes a write onto a step that holds an admin_action row a silent no-op, so the first drain
// record was dropped while the caller was told it was recorded. The stored rows are the evidence below, and recordEvent's outcome is not: with no fence
// configured it reports a dropped row as persisted (flush.go, afterFencedInsert).

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// pendingParent is one run on a real store and the means to wake it.
type pendingParent struct {
	t         *testing.T
	ctx       context.Context
	store     WorkflowStore
	db        *sql.DB
	wf        string
	eng       *Engine
	childDone bool
}

func eachRealStore(t *testing.T, fn func(t *testing.T, name string, store WorkflowStore)) {
	t.Helper()
	if testing.Short() {
		t.Skip("no database in -short mode; every per-dialect subtest would skip")
	}
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			fn(t, backend.Name(), store)
		})
	}
}

func newPendingParent(t *testing.T, store WorkflowStore, name, key string) *pendingParent {
	t.Helper()
	p := &pendingParent{t: t, ctx: context.Background(), store: store, db: zzStoreDB(t, store)}
	p.wf = startRealRun(t, store, fmt.Sprintf("%s-%s-%d", key, name, time.Now().UnixNano()))
	p.eng = NewEngine(nil, newRecordingCaller(),
		WithWorkflowStore(store), WithDB(p.db), WithTenantID(DefaultTenantUUID), WithWorkflowID(p.wf),
		WithWorkflowStartTime(time.Now().UnixMilli()-1000))
	p.eng.childWfStore = &mockChildStore{
		getChildResultFn: func(ctx context.Context, runID string) (ChildOutcome, error) {
			if p.childDone {
				return ChildOutcome{Completed: true, Result: `{"ok":true}`}, nil
			}
			return ChildOutcome{}, nil
		},
	}
	return p
}

// wake builds the session an engine builds on a wake: the history is loaded from the store.
func (p *pendingParent) wake() *execSession { return anAnswerOverSession(p.t, p.eng, p.store, p.wf) }

func (p *pendingParent) history() []EventRecord {
	p.t.Helper()
	h, err := p.store.LoadEventHistory(p.ctx, p.wf)
	if err != nil {
		p.t.Fatalf("LoadEventHistory: %v", err)
	}
	return h
}

func (p *pendingParent) verify() error {
	p.t.Helper()
	cv, ok := p.store.(interface {
		VerifyWorkflowEvents(ctx context.Context, workflowID string) error
	})
	if !ok {
		p.t.Fatalf("PRECONDITION FAILED (UNMEASURED): %T has no VerifyWorkflowEvents, so the chain cannot be checked", p.store)
	}
	return cv.VerifyWorkflowEvents(p.ctx, p.wf)
}

// checksums returns the stored checksum of every row, in step order.
func (p *pendingParent) checksums() []string {
	p.t.Helper()
	var q string
	switch p.store.(type) {
	case *MySQLStore:
		q = `SELECT step, COALESCE(checksum,'') FROM event_history WHERE workflow_id = ? ORDER BY step`
	case *MSSQLStore:
		q = `SELECT step, COALESCE(checksum,'') FROM event_history WHERE workflow_id = @p1 ORDER BY step`
	default:
		q = `SELECT step, COALESCE(checksum,'') FROM event_history WHERE workflow_id = $1 ORDER BY step`
	}
	rows, err := p.db.QueryContext(p.ctx, q, p.wf)
	if err != nil {
		p.t.Fatalf("reading checksums: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var step int
		var sum string
		if err := rows.Scan(&step, &sum); err != nil {
			p.t.Fatalf("scan: %v", err)
		}
		out = append(out, sum)
	}
	return out
}

// await calls AwaitChild and returns the packed result and the text the guest buffer holds.
func (p *pendingParent) await(s *execSession) (int64, string) {
	buf := make([]byte, 600)
	ctx := contextWithRawMemBuf(p.ctx, buf)
	res := s.AwaitChild(ctx, nil, "c1", 0, 400)
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return res, string(buf[:n])
}

func (p *pendingParent) claim(worker string) *WorkflowInstance {
	p.t.Helper()
	return claimByID(p.t, p.ctx, p.store, worker, p.wf)
}

// failAndReReplay is what an operator does to a run that waits: it is force-failed and then re-replayed, which appends a force_fail and a re_replay row.
func (p *pendingParent) failAndReReplay() {
	p.t.Helper()
	c := p.claim("w-4728-a-" + p.wf)
	if err := p.store.AdminForceFail(p.ctx, p.wf, c.Generation, "boom", "", "test"); err != nil {
		p.t.Fatalf("AdminForceFail: %v", err)
	}
	now := mustGetWorkflow(p.t, p.ctx, p.store, p.wf)
	if now.Status != "failed" {
		p.t.Fatalf("PRECONDITION FAILED: status %q, want failed", now.Status)
	}
	if err := ReReplay(p.ctx, p.store, p.wf, now.Generation, "test"); err != nil {
		p.t.Fatalf("ReReplay: %v", err)
	}
}

func rowsShape(h []EventRecord) string {
	parts := make([]string, len(h))
	for i := range h {
		parts[i] = fmt.Sprintf("%s@%d", h[i].EventType, h[i].Step)
		if h[i].EventType == EventTypeAdminAction {
			parts[i] = fmt.Sprintf("admin_action(%s)@%d", h[i].Op, h[i].Step)
		}
		if h[i].EventType == EventTypeAwaitChild && h[i].Response == "" && h[i].Err == "" {
			parts[i] += "(pending)"
		}
	}
	return strings.Join(parts, " ")
}

// The measurement for Part 1, carried past the fix.
func TestAParentRefusedAtAPendingChildAwaitAfterAnOperatorRowResumesAtTheTailAndVerifies(t *testing.T) {
	eachRealStore(t, func(t *testing.T, name string, store WorkflowStore) {
		for _, childDoneAtWake2 := range []bool{true, false} {
			childDoneAtWake2 := childDoneAtWake2
			sub := "the_child_is_done_at_the_wake"
			if !childDoneAtWake2 {
				sub = "the_child_is_still_running_at_the_wake"
			}
			t.Run(sub, func(t *testing.T) {
				p := newPendingParent(t, store, name, "resume-4728")
				// Wake 1: the child is running, so the await records an empty row and suspends.
				UpdateNowMs()
				s1 := p.wake()
				p.await(s1)
				if s1.suspendErr == nil {
					t.Fatalf("wake 1: the await did not suspend")
				}
				if got := rowsShape(p.history()); got != "await_child@0(pending)" {
					t.Fatalf("PRECONDITION FAILED: wake 1 stored %q", got)
				}
				// The operator acts through the real store, never by inserting the audit rows by hand.
				p.failAndReReplay()
				seeded := p.history()
				if got := rowsShape(seeded); got != "await_child@0(pending) admin_action(force_fail)@1 admin_action(re_replay)@2" {
					t.Fatalf("PRECONDITION FAILED: the operator's calls left %q", got)
				}
				t.Logf("[%s] seeded: %s", name, rowsShape(seeded))
				before := p.checksums()

				// Wake 2.
				time.Sleep(answerGap)
				p.childDone = childDoneAtWake2
				s2 := p.wake()
				res, text := p.await(s2)
				after := p.history()
				t.Logf("[%s] wake 2 (child done=%v): res=%#x buf=%q stepCount=%d isReplay=%v suspend=%v stored=%s verify=%v",
					name, childDoneAtWake2, res, text, s2.stepCount, s2.isReplay, s2.suspendErr != nil, rowsShape(after), p.verify())
				if strings.Contains(text, "replay divergence") {
					t.Fatalf("wake 2 on %s was refused: %s", name, text)
				}
				tail := len(seeded)
				answered := s2
				if len(after) != len(seeded)+1 {
					t.Fatalf("wake 2 stored %d rows, want %d (the pending row, the operator's rows, and one record at the tail): %s", len(after), len(seeded)+1, rowsShape(after))
				}
				if got := after[tail]; got.EventType != EventTypeAwaitChild || got.Step != tail {
					t.Errorf("the record at the tail is %s at Step %d, want an await_child at Step %d", got.EventType, got.Step, tail)
				}
				if childDoneAtWake2 {
					if s2.suspendErr != nil || after[tail].Response == "" {
						t.Errorf("the child was done and the answer was not recorded at the tail: suspend=%v response=%q", s2.suspendErr, after[tail].Response)
					}
				} else if s2.suspendErr == nil || after[tail].Response != "" {
					t.Errorf("the child was running and the pending record was not re-recorded at the tail: suspend=%v response=%q", s2.suspendErr, after[tail].Response)
				}
				if got := s2.stepCount; got != tail+1 {
					t.Errorf("stepCount is %d after the await, want %d", got, tail+1)
				}
				if s2.isReplay {
					t.Errorf("the session is still replaying after the await")
				}
				// The pending row and both audit rows are untouched: same checksums, same content.
				now := p.checksums()
				if len(now) < len(before) {
					t.Fatalf("a stored row was deleted: %d rows before, %d now", len(before), len(now))
				}
				for i := range before {
					if now[i] != before[i] {
						t.Errorf("the stored checksum of row %d changed from %q to %q", i, before[i], now[i])
					}
				}
				if after[0].Response != "" {
					t.Errorf("the pending row was answered over: response %q", after[0].Response)
				}
				if err := p.verify(); err != nil {
					t.Errorf("the checksum chain does not verify: %v", err)
				}

				if !childDoneAtWake2 {
					// Wake 3: the child is done, and the answer is written over the re-recorded pending row at the tail.
					time.Sleep(answerGap)
					p.childDone = true
					s3 := p.wake()
					res3, text3 := p.await(s3)
					h3 := p.history()
					if s3.suspendErr != nil || strings.Contains(text3, "divergence") {
						t.Fatalf("wake 3: suspend=%v res=%#x buf=%q", s3.suspendErr, res3, text3)
					}
					if len(h3) != len(after) || h3[tail].Response == "" {
						t.Errorf("wake 3 stored %s, want the tail answered in place", rowsShape(h3))
					}
					if err := p.verify(); err != nil {
						t.Errorf("wake 3: the chain does not verify: %v", err)
					}
					after = h3
					res, text = res3, text3
					answered = s3
				}

				// A later wake replays that history: the same answer, nothing recorded, the same clock.
				s4 := p.wake()
				res4, text4 := p.await(s4)
				if res4 != res || text4 != text {
					t.Errorf("the replay answered %#x %q, the live run %#x %q", res4, text4, res, text)
				}
				if childDoneAtWake2 || answered != s2 {
					if live, replayed := answered.Now(p.ctx), s4.Now(p.ctx); live != replayed {
						t.Errorf("Now() after the answer: the live run read %d, the replay reads %d", live, replayed)
					}
				}
				if s4.stepCount != len(after) {
					t.Errorf("the replay's stepCount is %d, want %d (every row consumed)", s4.stepCount, len(after))
				}
				if n := len(p.history()); n != len(after) {
					t.Errorf("the replay stored %d rows, want %d", n, len(after))
				}
			})
		}
	})
}

// A run that owes defers, force-resolved while it waits on a child. The configurations are the ones the worker runs a segment in
// (cmd/cleat-worker/setup.go): every pending terminal status gets WithDeferPhase, and a failed one also gets WithStopAtLastStoppable, which acts only for a
// component guest, and only when a stoppable record (a body defer is one) precedes the await.
//
//	R1  force-complete, any guest          the stop is never armed: the segment replays to its frontier
//	R2  force-fail, a core-module guest    the stop is not armed for a core module: the same
//	R3  force-fail, a component guest      NEGATIVE CONTROL: the defer@0 is a stop point before the await, so the segment fast-forwards and the
//	                                       await runs fresh at len(history); it never meets the audit row
func TestADeferSegmentPastAForceResolveStoresItsDrainRecord(t *testing.T) {
	for _, cfg := range []struct {
		name      string
		force     func(p *pendingParent, gen int64) error
		status    string
		component bool
		stop      bool
	}{
		{"R1_force_complete", func(p *pendingParent, gen int64) error {
			return p.store.AdminForceComplete(p.ctx, p.wf, gen, `{"forced":true}`, "test")
		}, "done", false, false},
		{"R2_force_fail_core_module", func(p *pendingParent, gen int64) error {
			return p.store.AdminForceFail(p.ctx, p.wf, gen, "boom", "", "test")
		}, "failed", false, true},
		{"R3_force_fail_component_negative_control", func(p *pendingParent, gen int64) error {
			return p.store.AdminForceFail(p.ctx, p.wf, gen, "boom", "", "test")
		}, "failed", true, true},
	} {
		cfg := cfg
		for _, childDone := range []bool{false, true} {
			childDone := childDone
			if childDone && cfg.name != "R1_force_complete" {
				continue // the child-done variant is measured on R1 only (the answer path reaches the same defect)
			}
			name := cfg.name
			if childDone {
				name += "_child_done"
			}
			t.Run(name, func(t *testing.T) {
				eachRealStore(t, func(t *testing.T, dialect string, store WorkflowStore) {
					p := newPendingParent(t, store, dialect, "seg-4728")
					buf := make([]byte, 128)
					ctx := contextWithRawMemBuf(p.ctx, buf)
					s1 := p.wake()
					if res := s1.DurableDefer(ctx, nil, "release the lock", 0, 64); res < 0 {
						t.Fatalf("PRECONDITION FAILED: DurableDefer answered %#x", res)
					}
					p.await(s1)
					if s1.suspendErr == nil {
						t.Fatalf("wake 1: the await did not suspend")
					}
					if got := rowsShape(p.history()); got != "defer@0 await_child@1(pending)" {
						t.Fatalf("PRECONDITION FAILED: wake 1 stored %q", got)
					}
					c := p.claim("w-4728-seg-" + p.wf)
					if err := cfg.force(p, c.Generation); err != nil {
						t.Fatalf("the operator's force-resolve: %v", err)
					}
					wf := mustGetWorkflow(t, p.ctx, p.store, p.wf)
					seeded := p.history()
					if wf.Status != "terminating" || len(seeded) != 3 || seeded[2].EventType != EventTypeAdminAction {
						t.Fatalf("PRECONDITION FAILED (the force-resolve was not taken through adminForceMark, so this measures nothing): status %q, rows %s", wf.Status, rowsShape(seeded))
					}
					t.Logf("[%s] seeded: %s status=%s", dialect, rowsShape(seeded), wf.Status)
					before := p.checksums()

					// The segment, as the worker builds it.
					p.eng.deferPhase = true
					p.eng.stopAtLastStoppable = cfg.stop
					p.childDone = childDone
					seg := p.wake()
					seg.armStopAtLastStoppable(p.ctx, cfg.component)
					if cfg.component {
						if seg.stepCount != len(seg.history) || seg.isReplay {
							t.Fatalf("R3: the segment did not fast-forward to its frontier (stepCount %d of %d, replay=%v): the §1 reading of the stop arm is wrong", seg.stepCount, len(seg.history), seg.isReplay)
						}
					} else {
						if res := seg.DurableDefer(ctx, nil, "release the lock", 0, 64); res < 0 {
							t.Fatalf("the segment's defer answered %#x", res)
						}
						res, text := p.await(seg)
						t.Logf("[%s] segment await: res=%#x buf=%q stepCount=%d suspend=%v", dialect, res, text, seg.stepCount, seg.suspendErr != nil)
					}
					stepAfterAwait := seg.stepCount
					// The drain: what the host drain sets, and then one call, as a defer body makes it.
					seg.setDeferDrain(true)
					out := opCall(ctx, seg, "release")
					drainStep := seg.stepCount - 1

					after := p.history()
					callStored := -1
					for _, r := range after {
						if r.EventType == EventTypeCall && r.Op == "release" {
							callStored = r.Step
						}
					}
					changed := []int{}
					now := p.checksums()
					for i := range before {
						if i < len(now) && now[i] != before[i] {
							changed = append(changed, i)
						}
					}
					if len(changed) != 0 {
						t.Errorf("rows %v had their stored checksum changed: the segment wrote over a stored row", changed)
					}
					t.Logf("[%s] %s: stepCount after the await=%d, the drain call was told to record at step %d (%s), stored rows: %s, release call stored at step %d, rows whose checksum changed %v, verify=%v",
						dialect, name, stepAfterAwait, drainStep, strings.TrimSpace(out), rowsShape(after), callStored, changed, p.verify())

					// What must hold once the defect is fixed, and holds for the negative control already.
					if callStored != drainStep {
						t.Errorf("the drain's call was reported as recorded at step %d, and the store holds it at step %d (-1: it is not stored at all)", drainStep, callStored)
					}
					if after[2].EventType != EventTypeAdminAction {
						t.Errorf("the audit row at step 2 is %s now", after[2].EventType)
					}
					if err := p.verify(); err != nil {
						t.Errorf("the checksum chain does not verify: %v", err)
					}
				})
			})
		}
	}
}
