package main

// cleat#4691, on the real worker binary, a real guest and PostgreSQL: a cancel poll made after a resume sees the cancel, and the run it is part of replays without a
// divergence when it is resumed AGAIN. The guest is testdata/cancelpollreplay, which starts a long child L, sleeps (so the run resumes and replays), polls, and awaits
// L on the cancel branch or makes a durable call on the other. The worker runs with --resident-max-runs=0, so every resume replays.
//
// Three segments. (1) Starts L and sleeps; the test requests the cancel once L's row exists, which is during the sleep. (2) Resumes, replays [child_workflow], and
// polls AT the end of recorded history: with the change it sees the cancel, records a cancellation_observed, and awaits L (an await_child, and a suspension). (3) Wakes
// when L ends and replays [child_workflow, cancellation_observed, await_child]: the poll is now mid-history and must answer true from the record.
//
// The expected result is the cancel branch, no divergence line in the worker's output, and one child row. The assertions below pin that clean case and nothing else.
//
// cleat#4708 ran this test (2026-12-01) on two trees where the poll records nothing for its answer: the develop that preceded cleat#4708, and a frontier-only change
// (the poll reads the store at the end of history but still records nothing). Both failed with `replay divergence at step 1: expected call, got await_child`. How,
// read from the code rather than re-run: the sleep records no event and is served by the clock (engine/durablecalls.go DurableSleep), but the Go SDK's
// DurableSleepMs first calls DispatchUpdates (cleat/runtime_workflow.go), and in segment 2 its cleat_poll_update is a step at the end of recorded history, which ends
// replay (engine/step_dispatcher.go step calls leaveReplay; pollUpdateStep does not set StaysInReplayAtFrontier). So on those trees segment 2's cancel poll ran live,
// saw the cancel, recorded nothing, and the guest awaited L. Their segment 3 replays [child_workflow, await_child]: cleat_poll_update meets the await_child and
// answers nothing without leaving replay (pollUpdateStep's ForeignFirst), and the poll, now mid-history with no record, answers false (before cleat#4708 the poll
// answered 0 for as long as it was replaying). So the guest takes the else branch, and that branch's durable call meets the recorded await_child. That is the
// divergence: `expected` names what the call asks for and `got` what was recorded (engine/replay_divergence.go divergenceMessageWith).
//
// The engine-side counterpart is engine/a_cancel_poll_after_a_resume_sees_the_cancel_and_replays_test.go. Its guest is a script over a scripted session with no sleep, so its
// first replay is its segment 2, and cleat#4708 reports its record-less mutants as taking the else branch with a divergence there.
//
// PostgreSQL only; skips when no PostgreSQL DSN is set (CLEAT_TEST_POSTGRES, or CLEAT_TEST_DB, which test-go/commands sets).

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func (w *dagRunWorker) startRun(t *testing.T, name, entry string, in map[string]any) string {
	t.Helper()
	in["__entry_point"] = entry
	body, _ := json.Marshal(map[string]any{"input": in})
	_, sb := w.do("POST", "/api/workflows/"+name+"/start", string(body))
	var st map[string]any
	_ = json.Unmarshal([]byte(sb), &st)
	id, _ := st["id"].(string)
	if id == "" {
		t.Fatalf("UNMEASURED: start answered %s", sb)
	}
	return id
}

// rawResult waits for the run to end and returns its lease status and its result as the guest returned it.
func (e *dagRunEnv) rawResult(t *testing.T, id string, within time.Duration) (status, result string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		var res sql.NullString
		var done sql.NullTime
		err := e.owner.QueryRow(`SELECT l.status, p.result::text, p.completed_at FROM workflow_leases l JOIN workflow_payloads p ON p.id = l.id WHERE l.id = $1`, id).Scan(&status, &res, &done)
		if err == nil && done.Valid {
			result = res.String
			var s string
			if json.Unmarshal([]byte(result), &s) == nil { // a guest's string result is stored as a JSON string
				result = s
			}
			return status, result
		}
		if time.Now().After(deadline) {
			t.Fatalf("UNMEASURED: run %s did not end within %v (status %q, err %v)", id, within, status, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestACancelPollAfterAResumeReplaysOnARealWorker(t *testing.T) {
	env := newRealWorkerEnv(t, "cancelpollreplay", "cleat_poll_cancellation", "cleat_await_child", "cleat_child_workflow_with_options", "cleat_call")
	w := env.start(t, "--resident-max-runs=0")
	// The sleep is long enough that the test's cancel, sent as soon as L's row exists, lands well inside it; L is long enough that segment 3 is a separate resume.
	id := w.startRun(t, env.fixture, "run", map[string]any{"leaf_ms": 15000, "sleep_ms": 6000})
	env.waitForChild(t, id, "L")
	if code, b := w.do("POST", "/api/workflows/"+id+"/cancel", `{"reason":"test"}`); code != http.StatusOK {
		t.Fatalf("cancel = %d %s", code, b)
	}
	status, result := env.rawResult(t, id, 120*time.Second)
	kids := env.children(t, id)
	t.Logf("parent=%s result=%s child rows=%d divergence lines=%d", status, result, len(kids), w.divergences())

	var got struct {
		Branch string `json:"branch"`
		Reason string `json:"reason"`
		Err    string `json:"err"`
	}
	if err := json.Unmarshal([]byte(result), &got); err != nil {
		t.Fatalf("the guest's result %q is not its report: %v", result, err)
	}
	if status != "done" || got.Branch != "cancel" || got.Reason != "test" {
		t.Errorf("parent=%s branch=%q reason=%q err=%q; want done, the cancel branch and the reason \"test\": the poll after the resume did not see the cancel, or segment 3 answered it differently", status, got.Branch, got.Reason, got.Err)
	}
	if len(kids) != 1 {
		t.Errorf("%d child rows, want 1 (only L)", len(kids))
	}
	if n := w.divergences(); n != 0 {
		t.Errorf("%d divergence lines in the worker's output:\n%s", n, w.out.String())
	}
}
