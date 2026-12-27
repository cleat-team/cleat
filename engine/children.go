package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero/api"
)

func (s *execSession) ChildWorkflow(ctx context.Context, m api.Module, name, inputJSON string, runIDPtr, runIDMaxLen uint32) int64 {
	return s.childWorkflowWithVersion(ctx, m, name, inputJSON, 0, 0, "", runIDPtr, runIDMaxLen)
}

func (s *execSession) ChildWorkflowWithOptions(ctx context.Context, m api.Module, name, inputJSON string, version int64, priority int64, parentClosePolicy string, runIDPtr, runIDMaxLen uint32) int64 {
	return s.childWorkflowWithVersion(ctx, m, name, inputJSON, int(version), int(priority), parentClosePolicy, runIDPtr, runIDMaxLen)
}

// resolveChildVersion resolves the child workflow version by priority:
//  1. Explicit version from ChildWorkflowOptions (version > 0 from WASM ABI)
//  2. Runtime override (engine.childBindingOverride)
//  3. Binding policy from WASM metadata (engine.childBindingPolicy)
//  4. Fallback: 0 means DB resolves to MAX(version)
func (s *execSession) resolveChildVersion(ctx context.Context, name string, explicitVersion int) int {
	if explicitVersion > 0 {
		return explicitVersion
	}

	// Check runtime override first (env var or worker flag for debugging).
	// An override completely bypasses the compiled-in policy.
	override := s.engine.childBindingOverride
	if override != "" {
		if override == "latest" {
			return 0 // DB resolves to MAX; skip metadata policy
		}
		if strings.HasPrefix(override, "tag:") {
			tag := strings.TrimPrefix(override, "tag:")
			if s.engine.childWfStore != nil {
				if v, err := s.engine.childWfStore.ResolveVersionByTag(ctx, name, tag); err == nil && v > 0 {
					s.engine.log().InfoContext(ctx, "child version resolved by runtime override",
						"name", name, "tag", tag, "version", v)
					return v
				}
			}
		}
	}

	// If no override resolved, apply metadata policy
	if s.engine.state != nil {
		policy := s.engine.childBindingPolicy // from metadata, set by worker
		if policy == "" {
			// Backwards compat: if pinned versions exist, use frozen; else latest
			if _, ok := s.engine.state.ChildVersion(name); ok {
				policy = "frozen"
			} else {
				policy = "latest"
			}
		}

		switch {
		case policy == "frozen":
			if pinnedVersion, ok := s.engine.state.ChildVersion(name); ok && pinnedVersion > 0 {
				s.engine.log().InfoContext(ctx, "child version resolved by frozen policy",
					"name", name, "version", pinnedVersion)
				return pinnedVersion
			}
			s.engine.log().InfoContext(ctx, "child version: frozen policy, no pinned version",
				"name", name)
		case policy == "stable":
			if s.engine.childWfStore != nil {
				if v, err := s.engine.childWfStore.ResolveVersionByTag(ctx, name, "stable"); err == nil && v > 0 {
					s.engine.log().InfoContext(ctx, "child version resolved by stable policy",
						"name", name, "version", v)
					return v
				}
			}
			s.engine.log().InfoContext(ctx, "child version: stable policy resolution failed",
				"name", name)
		case policy == "latest":
			s.engine.log().InfoContext(ctx, "child version: latest policy",
				"name", name)
			// Leave childVersion = 0, DB resolves to MAX
		case strings.HasPrefix(policy, "tag:"):
			tag := strings.TrimPrefix(policy, "tag:")
			if s.engine.childWfStore != nil {
				if v, err := s.engine.childWfStore.ResolveVersionByTag(ctx, name, tag); err == nil && v > 0 {
					s.engine.log().InfoContext(ctx, "child version resolved by tag policy",
						"name", name, "tag", tag, "version", v)
					return v
				}
			}
			s.engine.log().InfoContext(ctx, "child version: tag policy resolution failed",
				"name", name, "tag", tag)
		}
	}

	return 0
}

// childWorkflowWithVersion is the shared implementation for creating child workflows.
// If version <= 0, the parent's version is used as the default.
func (s *execSession) childWorkflowWithVersion(ctx context.Context, m api.Module, name, inputJSON string, version int, priority int, parentClosePolicy string, runIDPtr, runIDMaxLen uint32) int64 {
	if s.isReplay {
		if s.stepCount < len(s.history) {
			rec := s.history[s.stepCount]
			if rec.EventType == EventTypeChildWorkflow {
				if !s.advanceReplayStep(ctx, &rec) {
					return 0
				}

				written, writtenEC := s.writeOut(ctx, m, runIDPtr, rec.RunID, runIDMaxLen)
				return packSimpleResult(writtenEC, written)
			}
			// Event type mismatch -- replay divergence. Report it rather than
			// falling through.
			//
			// This block used to fall into the s.exitReplay() below, which
			// merged two conditions that are not the same thing. Reaching the
			// END of the history is how replay NORMALLY finishes -- a workflow
			// with N events replays 0..N-1 and then runs on -- so the shared
			// path had to be silent, and a divergence inherited that silence.
			// The cost is specific: the child is started A SECOND TIME and the
			// run continues as though nothing happened. AwaitChild, AwaitAnyChild
			// and replayCall all report this; the spawn did not, and a spawn is
			// the one where the duplicate is a whole workflow rather than a
			// re-read.
			//
			// Not retryable, for the same reason as replayCall: a divergence is
			// a bug in the workflow code, and running it again diverges again.
			if s.engine.Metrics != nil {
				s.engine.Metrics.RecordReplayFailure(ctx)
			}
			errMsg := fmt.Sprintf("replay divergence at step %d: expected child_workflow, got %s.\n  child name: %s\nRun 'cleat vet' on your workflow code to check for common non-determinism issues (time.Now(), random values, map iteration, goroutines).",
				rec.Step, rec.EventType, name)
			errWritten, _ := s.writeResult(ctx, m, runIDPtr, errMsg, runIDMaxLen)
			return int64(uint64(errWritten)<<32 | 1)
		}
		s.exitReplay()
	}

	// Refuse an unrecognised parent close policy (cleat#936).
	//
	// AFTER the replay block, deliberately. A run whose child_workflow event is
	// already recorded replays out of history and never reaches here, so
	// tightening the rule cannot retroactively fail an in-flight workflow that
	// was started under the old one. Only a FRESH child start is refused.
	//
	// Before stopBeforeNewWork, also deliberately: this is a deterministic
	// property of the arguments, not of the segment, so a defer segment should
	// report the bad policy rather than suspend and rediscover it next time.
	if err := ValidateParentClosePolicy(parentClosePolicy); err != nil {
		errMsg := fmt.Sprintf("child workflow %q: %v", name, err)
		s.engine.log().ErrorContext(ctx, errMsg,
			"workflow_id", s.workflowID, "tenant_id", s.tenantID,
			"parent_close_policy", parentClosePolicy)
		errWritten, _ := s.writeResult(ctx, m, runIDPtr, errMsg, runIDMaxLen)
		return int64(uint64(errWritten)<<32 | 4)
	}

	// Past the frontier in a defer segment: starting a child workflow is new
	// work, and unlike a durable call it leaves a row behind that outlives the
	// segment. See IMPROVEMENT-PLAN 3.84.
	if s.stopBeforeNewWork() {
		return callSuspendSentinel
	}
	if res, ok := s.refuseIfSuspended("ChildWorkflow", callSuspendSentinel); ok {
		return res
	}

	// Resolve child version by priority:
	//   1. Explicit version from ChildWorkflowOptions (version > 0 from WASM ABI)
	//   2. Runtime override (engine.childBindingOverride)
	//   3. Binding policy from WASM metadata:
	//      - "frozen": use pinned ChildVersions from metadata
	//      - "stable": resolve against "stable" tag via store
	//      - "latest": resolve MAX(version) via store
	//      - "tag:X": resolve against tag X via store
	//      - "" (empty): use EffectivePolicy() logic
	//   4. Fallback: DB resolves version <= 0 to MAX(version) via CASE in INSERT
	childVersion := s.resolveChildVersion(ctx, name, version)

	// Fresh execution: create child workflow atomically with event.
	var runID string
	parentID := s.workflowID
	if parentID == "" {
		parentID = fmt.Sprintf("unknown-%s-%d", name, s.guestStepAt(s.stepCount))
	}

	s.engine.log().InfoContext(ctx, "childWorkflowWithVersion",
		"name", name, "version", version, "child_version", childVersion,
		"parent_id", parentID, "is_replay", s.isReplay, "step_count", s.stepCount,
		"child_wf_store_nil", s.engine.childWfStore == nil)

	if s.engine.childWfStore != nil {
		// Check child workflow quota before creating the child.
		if s.engine.maxQuotaChildren > 0 && s.engine.workflowStore != nil {
			count, err := s.engine.workflowStore.GetChildCount(context.Background(), s.workflowID)
			if err != nil {
				errMsg := fmt.Sprintf("workflow %s: failed to check child quota: %v", s.workflowID, err)
				s.engine.log().ErrorContext(ctx, errMsg, "workflow_id", s.workflowID, "tenant_id", s.tenantID)
				errWritten, _ := s.writeResult(ctx, m, runIDPtr, errMsg, runIDMaxLen)
				return int64(uint64(errWritten)<<32 | 4)
			}
			if count >= s.engine.maxQuotaChildren {
				errMsg := fmt.Sprintf("workflow %s: child workflow quota exceeded (current %d, max %d)", s.workflowID, count, s.engine.maxQuotaChildren)
				s.engine.log().ErrorContext(ctx, errMsg, "workflow_id", s.workflowID, "tenant_id", s.tenantID)
				errWritten, _ := s.writeResult(ctx, m, runIDPtr, errMsg, runIDMaxLen)
				return int64(uint64(errWritten)<<32 | 4)
			}
		}

		// Build the event record before the store call so the store can
		// INSERT it atomically with the child row.
		rec := EventRecord{
			Step:              s.stepCount,
			EventType:         EventTypeChildWorkflow,
			ChildName:         name,
			ChildInput:        inputJSON,
			ParentWorkflowID:  s.workflowID,
			ParentClosePolicy: parentClosePolicy,
			TimestampMs:       time.Now().UnixMilli(),
		}

		// AN ORPHAN CHILD MEANS REPLAY COULD NOT SEE A CHILD WE ALREADY
		// STARTED, and we are about to start a duplicate. cleat#1661.
		//
		// Checked HERE and not at replay entry, deliberately. This is the
		// instant the defect acts, and it is the only instant where the cost is
		// proportionate: most workflows never start a child, and a check at
		// replay entry would charge every one of them for a question that
		// cannot apply to them. This path is already opening a transaction.
		//
		// WHY AN ORPHAN IS ANOMALOUS RATHER THAN A RACE. The child row and the
		// parent's child_workflow event are written by ONE transaction --
		// StartChildWorkflowAtomic, both INSERTs, on all three dialects -- so
		// "the child exists but the event does not" is not a window that
		// ordinary crash timing can open. Something removed it.
		s.reportOrphanChildren(ctx, parentID)

		var err error
		s.engine.log().InfoContext(ctx, "calling StartChildWorkflowAtomic",
			"name", name, "parent_id", parentID, "child_version", childVersion)
		runID, err = s.engine.childWfStore.StartChildWorkflowAtomic(context.Background(), "", parentID, name, inputJSON, childVersion, parentClosePolicy, rec, priority)
		if err != nil {
			s.engine.log().ErrorContext(ctx, "StartChildWorkflowAtomic failed",
				"error", err, "name", name, "parent_id", parentID, "child_version", childVersion)
			errMsg := fmt.Sprintf("child workflow %q: start failed: %v", name, err)
			s.engine.log().ErrorContext(ctx, errMsg, "workflow_id", s.workflowID, "tenant_id", s.tenantID)
			errWritten, _ := s.writeResult(ctx, m, runIDPtr, errMsg, runIDMaxLen)
			return int64(uint64(errWritten)<<32 | 3) // errCode 3 = not_found
		}
		// Append event to in-memory history for same-execution replay.
		// The store already wrote it to event_history atomically;
		// the later flush will skip it via ON CONFLICT DO NOTHING.
		rec.RunID = runID

		// Advance the checksum chain. The store computed exactly this value
		// when it wrote the row; this path replicates recordEvent's other
		// bookkeeping (history, nowMs, stepCount) and used to omit the chain,
		// so the next event recorded chained from a stale predecessor.
		s.lastChecksum = computeEventChecksum(rec, s.lastChecksum)

		s.history = append(s.history, rec)
		s.nowMs = rec.TimestampMs
		s.stepCount++
	} else {
		runID = fmt.Sprintf("child-%s-%d", name, s.guestStepAt(s.stepCount))
		rec := EventRecord{
			Step:              s.stepCount,
			EventType:         EventTypeChildWorkflow,
			ChildName:         name,
			ChildInput:        inputJSON,
			RunID:             runID,
			ParentWorkflowID:  s.workflowID,
			ParentClosePolicy: parentClosePolicy,
		}
		s.recordEvent(rec)
	}

	written, writtenEC := s.writeOut(ctx, m, runIDPtr, runID, runIDMaxLen)
	return packSimpleResult(writtenEC, written)
}

// AwaitChild waits for one child's result. It is a step on the replay dispatcher (cleat#4152, W3a); awaitChildStep says what it records and how it
// replays. Its history is ONE record, [await_child]: recorded EMPTY while the child is still running, and answered OVER that same record (the same step,
// the store's conflict clause reopening it) by the wake that finds the child done, unless an operator's rows follow the pending record: then the answer
// is recorded at the tail instead (cleat#4728), and the history is longer.
func (s *execSession) AwaitChild(ctx context.Context, m api.Module, runID string, resultPtr, resultMaxLen uint32) int64 {
	s.takeWaitCarry() // cleat#4511: a child wait has no deadline to carry, and is still the first wait after the completion, so it clears it
	return s.step(ctx, m, &awaitChildStep, stepArgs{s1: runID, outPtr: resultPtr, outMaxLen: resultMaxLen})
}

// awaitChildStep is AwaitChild. What the move to the dispatcher changed, each row named and pinned by the_child_await_move_tightens_only_these_test.go
// (the rule: identity rows only tighten), and nothing else: a recorded record that names ANOTHER child (an answer or a pending marker) is a
// divergence and consumes nothing, where the old code answered, or re-checked, as though it were this call's.
//
// What it keeps, because the table of the old code pins it (the_child_awaits_behave_as_recorded_before_the_dispatcher_test.go):
//   - never refused (neverRefuse), as before: no stopBeforeNewWork check here, in a segment's body, after a shutdown or after a failed write;
//   - a store error is recorded as the child's ANSWER (cleat#1115), a failed child as an error, a child still running as an EMPTY record and the
//     child-await suspend word (packAwaitChildResultSuspend, 1<<62, NOT callSuspendSentinel: ABI.md 2.22);
//   - a pending record is answered OVER, unless operator rows follow it: then it is superseded and the answer is recorded at the tail (cleat#4728). Later history after it is a divergence when it holds a call the body recorded, and is left unread when it holds only a
//     drain's records or compacted records (cleat#4285: OverPending says so). An operator's admin_action row after it is read past with it when only operator rows and this call's own records follow (cleat#4728), and is a divergence outside a defer segment when anything else follows it (cleat#4535).
var awaitChildStep = stepSpec{
	Name:             "await_child",
	DivergenceDetail: func(a stepArgs, _ *EventRecord) string { return fmt.Sprintf("\n  run ID: %s", a.s1) },
	// The simple layout: errCode in the low bits and the result length from bit 32 (packAwaitChildResult); the suspend word is 1<<62 and is the
	// spec's own, not the durable-call stop bit.
	Result:      layoutSimple,
	Effect:      effectEffect,
	Records:     recordsOne,
	Want:        EventTypeAwaitChild,
	Refuse:      neverRefuse,
	Identity:    awaitChildIdentity,
	OverPending: func(_ stepArgs, rec *EventRecord) bool { return rec.Response == "" && rec.Err == "" },
	// After a suspension this call answers its OWN suspension word, which its decoders test (ABI.md 2.22), and not the generic stop word (cleat#4285).
	AfterSuspend: func(*stepCtx) int64 { return packAwaitChildResultSuspend() },
	Decode: func(c *stepCtx, rec *EventRecord) int64 {
		if rec.Err != "" {
			written, _ := c.s.writeResult(c.ctx, c.m, c.args.outPtr, rec.Err, c.args.outMaxLen)
			return packAwaitChildResult(written, 1)
		}
		written, writtenEC := c.s.writeOut(c.ctx, c.m, c.args.outPtr, rec.Response, c.args.outMaxLen)
		return packAwaitChildResult(written, uint32(writtenEC))
	},
	// Fresh runs for a first call AND for a wake that found its own pending record (OverPending), and is the same either way: the answer, or
	// another empty record and a suspension.
	Fresh: func(c *stepCtx) int64 {
		s, ctx, m, runID := c.s, c.ctx, c.m, c.args.s1
		resultPtr, resultMaxLen := c.args.outPtr, c.args.outMaxLen
		if s.engine.childWfStore != nil {
			out, err := s.engine.childWfStore.GetChildResult(context.Background(), runID)
			// A child that FAILED and a store that could not answer are both
			// errors to the guest, and they were the same value until cleat#1115:
			// `err` is a store error, and a failed child arrived as an empty
			// success. They are now separate conditions with the same handling,
			// which is deliberate -- the guest can act on neither differently,
			// and a failed child's message is the more useful of the two.
			if err != nil || out.Failed {
				msg := out.Error
				if err != nil {
					msg = err.Error()
				}
				c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitChild, RunID: runID, Err: msg})
				written, _ := s.writeResult(ctx, m, resultPtr, msg, resultMaxLen)
				return packAwaitChildResult(written, 1)
			}
			if out.Completed {
				c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitChild, RunID: runID, Response: out.Result})
				written, writtenEC := s.writeOut(ctx, m, resultPtr, out.Result, resultMaxLen)
				return packAwaitChildResult(written, uint32(writtenEC))
			}
		}

		// Child not completed -- record the await EMPTY and suspend. The empty record is what a later wake finds and answers over.
		c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitChild, RunID: runID})
		s.suspendErr = &SuspendError{
			Reason:    fmt.Sprintf("await_child(%s)", runID),
			ChildWake: newChildWake([]string{runID}, false), // cleat#3782: the finalize checks this child before it sleeps the fallback
		}
		return packAwaitChildResultSuspend()
	},
}

func init() { registerStepSpec(&awaitChildStep) }

// awaitChildIdentity: the record must name the child being awaited. A record with NO run id is not another child's (it names nothing), so it is not
// a divergence: a record that cannot say which child it was for is read as this call's, as the old code read every one.
func awaitChildIdentity(a stepArgs, rec *EventRecord) string {
	if rec.RunID != "" && rec.RunID != a.s1 {
		return fmt.Sprintf("child %q, recorded %q", a.s1, rec.RunID)
	}
	return ""
}

// pollChildIsDeterministic explains why PollChild records no event.
//
// The rule this repo works to is not "everything records an event", it is
// "the answer must be a function of recorded state". DurableSleep is the
// precedent: it stores nothing, and what makes it replayable is time -- the
// timestamp of the last event the workflow recorded, advanced by sleeps.
//
// PollChild meets the same bar without an event:
//
//	the child is completed as of durable time T  <=>  completed_at <= T
//
// where T is s.nowMs, the parent's durable clock. Both operands are stable
// across replays -- nowMs is derived from recorded history, and completed_at
// is written once when the child finalizes -- so the comparison returns the
// same answer on every execution. Before #847 this call queried the child
// live and answered "completed" on replay where the original run had seen
// "running", then let the workflow branch on the difference.
//
// NOTE for anyone sweeping for replay handling: this method deliberately has
// no isReplay check and records no event, and neither does PollSignal. A scan
// that recognises replay handling by name flags both, identically before and
// after their fixes. Read the comparison above -- completed_at against
// s.nowMs here, DeliveredAtMs against s.nowMs in PollSignal -- rather than the
// absence of isReplay. The full warning, including how such a sweep can miss
// seven methods and still look right, is on PollSignal in
// engine/signaller.go.
//
// THE RESIDUAL WINDOW, stated because it is real and small rather than
// hidden. completed_at is the DATABASE clock; nowMs is the WORKER clock.
// They were measured 40ms apart (#804) and ~60ms apart on another machine.
// So a child that completes within the skew of T can still be reported
// completed on replay where the original saw running. The window is
// |skew|, and it closes to zero when the parent has recorded any event
// after the child finished -- which is the ordinary case, because the
// await that wakes the parent records one.
//
// A constant safety margin was considered and REJECTED. To cover the skew it
// would have to exceed it, but to preserve the case #847 itself documents --
// poll, await, poll again, where the second poll must answer completed -- it
// would have to be smaller than the parent's wake latency after the child
// finishes. Those two bounds are the same order of magnitude, so a margin
// large enough to be worth having breaks the behaviour the fix exists to
// provide. The honest fix for the residual window is a single clock, not a
// fudge factor.
func (s *execSession) PollChild(ctx context.Context, m api.Module, runID string, resultPtr, resultMaxLen uint32) int64 {
	// Non-blocking check of a child's status. Never suspends.
	// Returns: {"status":"running|completed|failed", "result":"...", "error":"..."}

	type pollResult struct {
		Status string `json:"status"`
		Result string `json:"result,omitempty"`
		Error  string `json:"error,omitempty"`
	}

	var pr pollResult
	switch {
	case s.engine.childWfStore == nil:
		pr = pollResult{Status: "failed", Error: "no child workflow store"}
	default:
		out, err := s.engine.childWfStore.GetChildResult(context.Background(), runID)
		if err != nil {
			// The store could not answer. That says nothing about the child,
			// so it is a HOST error, not a "failed" status: answering
			// "failed" told a polling parent its child had failed when the
			// database had blinked, and a Selector returned that child as a
			// failed winner (cleat#3387 review).
			written, _ := s.writeResult(ctx, m, resultPtr, "poll_child: "+err.Error(), resultMaxLen)
			return int64(uint64(written)<<32 | 1)
		}
		if !out.Completed && !out.Failed {
			// Not terminal now, so it was not terminal at any earlier durable
			// time either. No second query needed.
			pr = pollResult{Status: "running"}
			break
		}
		// Terminal NOW -- completed OR failed. The replayable question is
		// whether it was terminal as of the parent's durable time, and that
		// applies to a failure exactly as to a success: a failed row has a
		// completed_at too. Until the cleat#3387 review only "completed" was
		// gated, so a child that failed after a parent's recorded wait read
		// "failed" on the replay of the poll before that wait, and the parent
		// branched differently from its own history.
		completedAtMs, ok, cerr := s.engine.childWfStore.GetChildCompletedAtMs(context.Background(), runID)
		switch {
		case cerr != nil:
			written, _ := s.writeResult(ctx, m, resultPtr, "poll_child: "+cerr.Error(), resultMaxLen)
			return int64(uint64(written)<<32 | 1)
		case !ok:
			// Terminal but with no recorded instant. Fail closed rather
			// than guessing: answering "completed" here would reintroduce
			// exactly the non-replayable answer #847 is about, and it
			// would do it silently.
			//
			// THERE IS A KNOWN POPULATION OF SUCH ROWS, so this is not a
			// theoretical branch. Before #864 the first TERMINATE arm of
			// enforceParentClosePolicy set status='failed' with no
			// completed_at, in all three dialects. #864 fixed the write and
			// touched no existing row, and every retention sweep gates on
			// `completed_at IS NOT NULL` -- so those rows are never
			// collected and the population never shrinks (#867).
			//
			// A child terminated that way is genuinely unanswerable here:
			// its status is terminal and stable, but nothing on the row
			// says WHEN it became terminal, so "was it complete at the
			// parent's durable time" has no answer. Naming the cause beats
			// a bare error, because the operator's next question is "which
			// children?" and #867 has the enumeration.
			pr = pollResult{Status: "failed", Error: "child is complete but has no completion timestamp, so poll_child cannot answer deterministically; if this child was terminated by a parent close policy before the #864 fix, its completed_at is permanently NULL -- see #867"}
		case completedAtMs > s.nowMs:
			// Terminal, but AFTER the parent's durable clock. The original
			// execution saw it running, so every replay must too.
			pr = pollResult{Status: "running"}
		case out.Failed:
			// A child that ran and failed. Before cleat#1115 this branch did
			// not exist and the child fell through to "completed", so a
			// polling parent was told its failed child had succeeded.
			pr = pollResult{Status: "failed", Error: out.Error}
		default:
			// An empty result is NOT a failure. Until cleat#1115 this
			// branch guessed -- "child workflow failed (empty result)" --
			// because the store had no way to say whether the child had
			// failed, and the guess is wrong in the other direction: a
			// child that succeeds and returns nothing was reported as
			// failed. `out.Failed` above answers it from the row, so the
			// guess is gone rather than kept alongside an answer it can
			// contradict.
			pr = pollResult{Status: "completed", Result: out.Result}
		}
	}

	out, _ := json.Marshal(pr)
	written, writtenEC := s.writeOut(ctx, m, resultPtr, string(out), resultMaxLen)
	return packSimpleResult(writtenEC, written)
}

// sameRunIDSet reports whether two recorded AwaitAnyChild requests name the
// same set of child run IDs, whatever order they were written in. A request
// that does not parse is compared as text, so a malformed record never
// matches a well-formed one.
func sameRunIDSet(a, b string) bool {
	var ia, ib []string
	if json.Unmarshal([]byte(a), &ia) != nil || json.Unmarshal([]byte(b), &ib) != nil {
		return a == b
	}
	if len(ia) != len(ib) {
		return false
	}
	sort.Strings(ia)
	sort.Strings(ib)
	for i := range ia {
		if ia[i] != ib[i] {
			return false
		}
	}
	return true
}

// AwaitAnyChild returns the first of a set of children to finish. It is a step on the replay dispatcher (cleat#4152, W3b). Its history is a RUN: any number of
// EMPTY await_any_child records (one per wake that found every child still running; cleat#3391 histories hold two), then the answer, a NON-EMPTY record at a later
// step.
func (s *execSession) AwaitAnyChild(ctx context.Context, m api.Module, runIDsJSON string, resultPtr, resultMaxLen uint32) int64 {
	s.takeWaitCarry() // cleat#4511: a child wait has no deadline to carry, and is still the first wait after the completion, so it clears it
	return s.step(ctx, m, &awaitAnyChildStep, stepArgs{s1: runIDsJSON, outPtr: resultPtr, outMaxLen: resultMaxLen})
}

// awaitAnyChildStep is AwaitAnyChild. The run vocabulary of the dispatcher fits it: an empty await of THIS set is a prefix record, a non-empty one of this set is the
// final, and any other record is foreign. What the move changed, each row named in the_child_await_move_tightens_only_these_test.go: a record that names ANOTHER set
// of children is a divergence that consumes nothing, answered or empty (the old code consumed an answer recorded for another set as this call's, and compared the
// empties that follow a first record with THAT record's set and not with this call's), and the old call's own already-suspended guard is the dispatcher's refusal now,
// which also exempts a guest drain that BEGAN BEFORE the suspension (cleat#3429), as await_child and await_all_children do since W3a (pinned by a row).
//
// It keeps the rest, pinned by the old table: never refused, the set compared as a SET (any order), the child-await suspend word (1<<62), a store error recorded as the
// answer, and the two ways a run ends without an answer. The history ending after the empties resumes fresh with c.Prefix, and a call that resumes records no second
// empty row (cleat#3391). A FOREIGN record after the empties does the same thing (ResumesFreshAtForeign): the call re-checks its children with that record left
// UNREAD. A call the body recorded there is a divergence (cleat#4285 step 3: staleCallAfterPending); a drain's record or a compacted one is left unread, warned about and named in the history-unread guard. An operator's admin_action row is not a foreign record here: the eager skip consumes it before this call sees it (cleat#4535).
//
// WHAT THE EMPTY MARKER RESTS ON is a store invariant and not a rule of this spec: an answer is told from a pending await by its Response being EMPTY, so a finished
// child's answer must never be (the answer is JSON with a run_id, so it never is).
var awaitAnyChildStep = stepSpec{
	Name:               "await_any_child",
	NoDivergenceDetail: "its old message was `expected await_any_child, got <type>`: the step and the event type only; " + divergenceSweepNote,
	// The simple layout, as the other two child awaits (ABI.md 2.24): errCode in the low bits, the length from bit 32; the suspend word is 1<<62 and the spec's own.
	Result:                layoutSimple,
	Effect:                effectEffect,
	Records:               recordsMany,
	Want:                  EventTypeAwaitAnyChild,
	Refuse:                neverRefuse,
	ResumesFreshAtForeign: true,
	// After a suspension this call answers its own suspension word, as the other two child awaits (cleat#4285).
	AfterSuspend: func(*stepCtx) int64 { return packAwaitChildResultSuspend() },
	Identity: func(a stepArgs, rec *EventRecord) string {
		// A record that names NO set cannot name another, so it is still this call's. That is safe to tolerate and not a hole: every await_any_child record the engine writes
		// carries the set (both recording paths below set Request), and compaction carries it in both directions (extractCompactionState and the expansion), so a stored
		// history never lacks it; only a hand-built one does (cleat-review's reading of #4307). It is a tolerance of that case, not a promise: a record that does name a set
		// is compared, whichever position it holds in the run.
		if rec.EventType == EventTypeAwaitAnyChild && rec.Request != "" && !sameRunIDSet(rec.Request, a.s1) {
			return fmt.Sprintf("run IDs %s, recorded %s", truncateWithHash(a.s1, maxPayloadLen), truncateWithHash(rec.Request, maxPayloadLen))
		}
		return ""
	},
	Role: func(_ stepArgs, rec *EventRecord) recordRole {
		switch {
		case rec.EventType != EventTypeAwaitAnyChild:
			return roleForeign
		case rec.Response == "":
			return rolePrefix
		}
		return roleFinal
	},
	DecodeRun: func(c *stepCtx, run []EventRecord) int64 {
		written, writtenEC := c.s.writeOut(c.ctx, c.m, c.args.outPtr, run[len(run)-1].Response, c.args.outMaxLen)
		return packSimpleResult(writtenEC, written)
	},
	Fresh: func(c *stepCtx) int64 {
		s, ctx, m := c.s, c.ctx, c.m
		runIDsJSON := c.args.s1
		var runIDs []string
		if err := json.Unmarshal([]byte(runIDsJSON), &runIDs); err != nil {
			c.RecordsNothing("a request that is not valid JSON answers an error and records no event")
			written, _ := s.writeResult(ctx, m, c.args.outPtr, fmt.Sprintf(`{"error":"invalid runIDs: %v"}`, err), c.args.outMaxLen)
			return int64(uint64(written)<<32 | 1)
		}
		// Sorted, so that a replay after a suspend produces the same answer as the original execution when several children happen to be complete.
		sort.Strings(runIDs)
		type outcome struct {
			RunID  string `json:"run_id"`
			Result string `json:"result,omitempty"`
			Error  string `json:"error,omitempty"`
		}
		if s.engine.childWfStore != nil {
			for _, rid := range runIDs {
				co, err := s.engine.childWfStore.GetChildResult(context.Background(), rid)
				if err != nil || co.Completed {
					var out outcome
					out.RunID = rid
					switch {
					case err != nil:
						out.Error = err.Error()
					case co.Failed:
						// cleat#1115: this filled Error only from the STORE error, so a child that failed was returned to the guest with Error empty and
						// Result "{}" -- a success.
						out.Error = co.Error
					default:
						out.Result = co.Result
					}
					outJSON, _ := json.Marshal(out)
					c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitAnyChild, Request: runIDsJSON, Response: string(outJSON)})
					written, writtenEC := s.writeOut(ctx, m, c.args.outPtr, string(outJSON), c.args.outMaxLen)
					return packSimpleResult(writtenEC, written)
				}
			}
		}

		// No child completed: suspend. A call that has already recorded its suspend does not record another one (cleat#3391): the first wake that finds the
		// children still running writes the empty record, and every later wake replays it (c.Prefix is that run) and has nothing new to say. Recording again
		// put a second empty row at the next step, which the conflict clause that reopens await_child, await_promise and await_all_children does not reopen,
		// so when a child did finish its result was dropped against that second row and each following wake re-ran the parent from here. Left unrecorded, the
		// result lands at the next step as an ordinary insert, and a replay finds it after the one suspend record.
		if len(c.Prefix) == 0 {
			c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitAnyChild, Request: runIDsJSON})
		}
		s.suspendErr = &SuspendError{Reason: fmt.Sprintf("await_any_child(%s)", runIDsJSON), ChildWake: newChildWake(runIDs, false)} // cleat#3782
		return packAwaitChildResultSuspend()
	},
}

func init() { registerStepSpec(&awaitAnyChildStep) }

// AwaitAllChildren waits for every child in a list. It is a step on the replay dispatcher (cleat#4152, W3a), and like AwaitChild its history is ONE
// record, [await_all_children], recorded EMPTY while any child is running and answered OVER that record by the wake that finds them all done, unless
// an operator's rows follow it: then the answer is recorded at the tail (cleat#4728).
func (s *execSession) AwaitAllChildren(ctx context.Context, m api.Module, runIDsJSON string, resultsPtr, resultsMaxLen uint32) int64 {
	s.takeWaitCarry() // cleat#4511: a child wait has no deadline to carry, and is still the first wait after the completion, so it clears it
	return s.step(ctx, m, &awaitAllChildrenStep, stepArgs{s1: runIDsJSON, outPtr: resultsPtr, outMaxLen: resultsMaxLen})
}

// awaitAllChildrenStep is AwaitAllChildren. What the move changed, each row named in the_child_await_move_tightens_only_these_test.go: a divergence
// CONSUMES NOTHING now (the old code consumed the record BEFORE it checked its type or its request, so a divergence moved the step count by one,
// cleat#4157), and a PENDING record that names other run ids is a divergence where the old code re-checked this call's ids over it. It keeps the rest
// (the old table pins it): never refused, the request compared as TEXT (the same ids in another order are another request), a pending record answered
// OVER (with a call the body recorded after it a divergence, and a drain's records left unread: cleat#4285; superseded, and answered at the tail, when only operator rows follow it: cleat#4728), and the child-await suspend word (1<<62, ABI.md 2.23).
//
// It records MANY by the dispatcher's vocabulary because one of its answers records nothing: a request that is not valid JSON answers an error and
// writes no event, which the shape check reads as declared (RecordsNothing).
var awaitAllChildrenStep = stepSpec{
	Name: "await_all_children",
	DivergenceDetail: func(a stepArgs, rec *EventRecord) string {
		return fmt.Sprintf("\n  actual run IDs: %s\n  expected run IDs: %s", truncateWithHash(a.s1, maxPayloadLen), truncateWithHash(rec.Request, maxPayloadLen))
	},
	// The simple layout: errCode in the low bits and the result length from bit 32 (packAwaitChildResult); the suspend word is 1<<62 and is the
	// spec's own, not the durable-call stop bit.
	Result:  layoutSimple,
	Effect:  effectEffect,
	Records: recordsMany,
	Want:    EventTypeAwaitAllChildren,
	Refuse:  neverRefuse,
	Identity: func(a stepArgs, rec *EventRecord) string {
		// Compared only when the record HAS a request. A history compacted by a build before cleat#4325 lost it (compaction did not carry it for this type), and cannot get it
		// back, so an unguarded comparison failed every replay of such a record (measured on develop: 0x1 where the uncompacted record replays 0x0). The same tolerance as
		// signal_workflow's target and await_any_child's set; every record that has a request is still checked.
		if rec.Request != "" && rec.Request != a.s1 {
			return fmt.Sprintf("run IDs %s, recorded %s", truncateWithHash(a.s1, maxPayloadLen), truncateWithHash(rec.Request, maxPayloadLen))
		}
		return ""
	},
	OverPending: func(_ stepArgs, rec *EventRecord) bool { return rec.Response == "" },
	// As await_child: its own suspension word after a suspension (ABI.md 2.23), cleat#4285.
	AfterSuspend: func(*stepCtx) int64 { return packAwaitChildResultSuspend() },
	Decode: func(c *stepCtx, rec *EventRecord) int64 {
		written, writtenEC := c.s.writeOut(c.ctx, c.m, c.args.outPtr, rec.Response, c.args.outMaxLen)
		return packAwaitChildResult(written, uint32(writtenEC))
	},
	// Fresh runs for a first call AND for a wake that found its own pending record (OverPending), and is the same either way: the answer, or
	// another empty record and a suspension.
	Fresh: func(c *stepCtx) int64 {
		s, ctx, m, runIDsJSON := c.s, c.ctx, c.m, c.args.s1
		resultsPtr, resultsMaxLen := c.args.outPtr, c.args.outMaxLen

		var runIDs []string
		if err := json.Unmarshal([]byte(runIDsJSON), &runIDs); err != nil {
			c.RecordsNothing("a request that is not valid JSON answers an error and records no event")
			written, _ := s.writeResult(ctx, m, resultsPtr, fmt.Sprintf(`[{"error":"invalid runIDs: %v"}]`, err), resultsMaxLen)
			return packAwaitChildResult(written, 1)
		}

		// Concurrently await all children.
		type childOutcome struct {
			RunID  string `json:"run_id"`
			Result string `json:"result,omitempty"`
			Error  string `json:"error,omitempty"`
		}

		outcomes := make([]childOutcome, len(runIDs))
		// pending is tracked beside outcomes rather than as a field on childOutcome
		// because childOutcome is marshalled into the result the guest reads: adding
		// a field there would change the wire format for every caller.
		pending := make([]bool, len(runIDs))
		var wg sync.WaitGroup

		for i, runID := range runIDs {
			wg.Add(1)
			go func(idx int, rid string) {
				defer wg.Done()
				if s.engine.childWfStore != nil {
					// context.Background() rather than ctx, deliberately, and NOT
					// for the usual reason.
					//
					// The usual reason is lifetime -- a goroutine that outlives its
					// caller cannot borrow the caller's context. That is why
					// adaptive_flush.go:474 and scheduledbackup/routes.go:534 use
					// Background(), and it does NOT apply here: wg.Wait() below
					// joins every one of these, so they cannot outlive this call.
					// gosec's G118 flags this site for exactly that mismatch, and
					// on lifetime grounds it would be right.
					//
					// The reason is durability. Whatever these goroutines produce
					// is marshalled into the EventRecord recorded a few lines down,
					// and this step's Decode hands `rec.Response` back to the
					// guest verbatim on every future replay. So cancelling these
					// queries does not abandon work -- it writes
					// "context canceled" into the workflow's permanent history and
					// replays it forever. A transient shutdown would become a
					// durable wrong answer, which is a strictly worse failure than
					// the one cancellation avoids.
					//
					// The cost is real and is accepted: because wg.Wait() joins,
					// an unreachable database makes this call block for as long as
					// the driver takes to give up, and a cancelled ctx will not cut
					// that short. A bounded context would cap the wait but bakes
					// the same wrong history on timeout, just later -- it moves the
					// defect rather than fixing it. Compare
					// cmd/cleat-worker/memory_controller.go:189, which DOES wrap
					// Background() in a timeout: nothing there is replayed, so
					// giving up early loses only a stats row.
					co, err := s.engine.childWfStore.GetChildResult(context.Background(), rid)
					if err != nil {
						outcomes[idx] = childOutcome{RunID: rid, Error: err.Error()}
					} else if co.Failed {
						// cleat#1115, same as AwaitAnyChild above: Error was
						// filled only from the store error, so a failed child
						// arrived here as a result.
						outcomes[idx] = childOutcome{RunID: rid, Error: co.Error}
					} else if co.Completed {
						outcomes[idx] = childOutcome{RunID: rid, Result: co.Result}
					} else {
						// Still running. Not an outcome -- see the suspend below.
						outcomes[idx] = childOutcome{RunID: rid, Error: "child not completed"}
						pending[idx] = true
					}
				} else {
					// No store configured. AwaitChild reaches its suspend on this
					// same condition, so this does too; the two calls disagreeing
					// about it was how IMPROVEMENT-PLAN 3.309 was found.
					outcomes[idx] = childOutcome{RunID: rid, Error: "no child workflow store"}
					pending[idx] = true
				}
			}(i, runID)
		}
		wg.Wait()

		// Any child still running means this call has not been answered yet, so
		// suspend rather than reporting "not completed" as that child's result.
		//
		// Recording an outcome here would be durable, not transient: the outcomes
		// are marshalled into the EventRecord below and the replay of this step
		// (awaitAllChildrenStep's Decode) hands rec.Response back verbatim on every future replay. So "had not
		// finished when I looked" would become the child's permanent answer, and no
		// later replay would ever say otherwise -- exactly the failure the comment
		// above argues against for context cancellation, which is what made this
		// unintentional rather than a design choice. IMPROVEMENT-PLAN 3.309.
		//
		// AwaitChild (awaitChildStep, "Child not completed") and AwaitAnyChild both
		// suspend on this condition; the event is recorded WITHOUT a response so the
		// replay finds it pending (OverPending) and re-checks. ChildResult has no way
		// to express "pending" either -- it is {RunID, Result, Error} -- so a caller
		// could not tell a still-running child from a failed one except by matching
		// the error string.
		for i, isPending := range pending {
			if !isPending {
				continue
			}
			// cleat#3782: every pending id, not only the first the loop reaches, and the wake is due only when ALL of them settled.
			var stillPending []string
			for j, p := range pending {
				if p {
					stillPending = append(stillPending, runIDs[j])
				}
			}
			c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitAllChildren, Request: runIDsJSON})
			s.suspendErr = &SuspendError{
				Reason:    fmt.Sprintf("await_all_children(%s)", runIDs[i]),
				ChildWake: newChildWake(stillPending, true),
			}
			return packAwaitChildResultSuspend()
		}

		// Record event.
		outcomesJSON, _ := json.Marshal(outcomes)
		c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitAllChildren, Request: runIDsJSON, Response: string(outcomesJSON)})

		written, writtenEC := s.writeOut(ctx, m, resultsPtr, string(outcomesJSON), resultsMaxLen)
		return packAwaitChildResult(written, uint32(writtenEC))
	},
}

func init() { registerStepSpec(&awaitAllChildrenStep) }

// detachedStartRefused is the error code of a detached start the child-workflow store refused, the same code child_workflow gives for a
// start that failed (not_found). The message is in the run-id buffer for StartDetached; RunDetached has no buffer, so its guest sees the code.
const detachedStartRefused = 3

// RunDetached starts a detached run and returns nothing but a status.
//
// KEPT UNCHANGED, and deliberately. StartDetached below does the same work and
// hands back the run id, which is what cleat#1154 asked for -- but a host call's
// arity is part of its import type, and an arity mismatch is a HARD LINK ERROR
// that stops a module instantiating at all, not a failure of the one call.
// IMPROVEMENT-PLAN 3.55 measured that here, through the production path:
//
//	incompatible import type for `env::cleat_create_promise`
//	types incompatible: expected type `(func (param i32 i32 i32 i32) (result i64))`,
//	                       found type `(func (param i32 i32 i32 i32 i64) (result i64))`
//
// Every workflow binary already deployed imports cleat_run_detached with four
// parameters, including in-flight runs pinned to an older version that
// tests/upgrade exists to protect. Widening this one in place would stop all of
// them loading. So the new capability is a new name, which is also how
// cleat_poll_update and cleat_complete_update arrived (#868).
func (s *execSession) RunDetached(ctx context.Context, m api.Module, name, inputJSON string) int64 {
	_, code := s.runDetached(ctx, m, name, inputJSON, 0, 0, false)
	return code
}

// StartDetached is RunDetached plus the run id, written to the guest buffer.
//
// The two share runDetached below rather than duplicating it, because a detached
// run's REPLAY behaviour has to be identical whichever call the guest used: a
// workflow with run_detached events already in its history, recompiled to call
// this one, must replay against that history. Both record and match
// EventTypeRunDetached, so it does.
func (s *execSession) StartDetached(ctx context.Context, m api.Module, name, inputJSON string, runIDPtr, runIDMaxLen uint32) int64 {
	written, code := s.runDetached(ctx, m, name, inputJSON, runIDPtr, runIDMaxLen, true)
	if code != 0 {
		return code
	}
	return packSimpleResult(0, written)
}

// runDetached is the shared body. wantID controls only whether the run id is
// written back; everything durable -- the event, its step, the replay match --
// is the same either way.
func (s *execSession) runDetached(ctx context.Context, m api.Module, name, inputJSON string,
	runIDPtr, runIDMaxLen uint32, wantID bool) (written uint32, code int64) {
	if s.isReplay {
		if s.stepCount < len(s.history) {
			rec := s.history[s.stepCount]
			// CHECK BEFORE CONSUMING, and report. cleat#1507.
			//
			// This block used to call advanceReplayStep FIRST and compare
			// afterwards, so a divergence had already consumed the record
			// belonging to some other operation -- every later step then read
			// the wrong history entry. That is the same corruption as
			// DurableSend's (cleat#1532), reached from the other direction:
			// there the type was never checked, here it was checked too late.
			//
			// The old branch also returned a bare `1` with no metric and no
			// message, so an operator saw a failed detached run and had
			// nothing saying it was a replay divergence rather than a refused
			// start. The name is compared as well as the type because a
			// detached run is identified by both.
			if rec.EventType != EventTypeRunDetached || rec.DetachedName != name {
				if s.engine.Metrics != nil {
					s.engine.Metrics.RecordReplayFailure(ctx)
				}
				errMsg := fmt.Sprintf("replay divergence at step %d: expected run_detached %q, got %s %q.\n"+
					"Run 'cleat vet' on your workflow code to check for common non-determinism issues "+
					"(time.Now(), random values, map iteration, goroutines).",
					rec.Step, name, rec.EventType, rec.DetachedName)
				s.engine.log().ErrorContext(ctx, errMsg,
					"workflow_id", s.workflowID, "step", rec.Step)
				n, _ := s.writeResult(ctx, m, runIDPtr, errMsg, runIDMaxLen)
				return n, 1
			}
			if !s.advanceReplayStep(ctx, &rec) {
				return 0, 0
			}
			// A start the store refused on the original execution is refused again here, with the recorded message: the guest was told
			// it failed, and a replay that returned success (or found no event) would be a different history (cleat#4114).
			if rec.Err != "" {
				n, _ := s.writeResult(ctx, m, runIDPtr, rec.Err, runIDMaxLen)
				return n, int64(uint64(n)<<32 | detachedStartRefused)
			}
			// The id comes back from the RECORD on replay, not from a fresh
			// StartChildWorkflow: the run was started on the original
			// execution and starting it again would be a second run.
			if wantID {
				n, _ := s.writeResult(ctx, m, runIDPtr, rec.DetachedRunID, runIDMaxLen)
				return n, 0
			}
			return 0, 0
		}
		s.exitReplay()
	}

	// A detached run is a child workflow by another name: the line below calls
	// the SAME StartChildWorkflow that childWorkflowWithVersion calls, and
	// leaves the same claimable workflow_instances row behind. That one is
	// refused in a defer segment (3.84) and this one was not, so a terminated
	// workflow's cleanup pass could still create live work -- through the same
	// store method, two functions apart in this file. IMPROVEMENT-PLAN 3.111.
	//
	// After the replay return, because a refusal records no event and a replay
	// that reached this would find nothing where an event should be.
	if s.stopBeforeNewWork() {
		return 0, callSuspendSentinel
	}
	if res, ok := s.refuseIfSuspended("RunDetached", callSuspendSentinel); ok {
		return 0, res
	}

	// Resolve child version using the same policy logic as childWorkflowWithVersion.
	childVersion := s.resolveChildVersion(ctx, name, 0)

	var runID string
	if s.engine.childWfStore != nil {
		rid, err := s.engine.childWfStore.StartChildWorkflow(ctx, s.workflowID, name, inputJSON, childVersion, "", 0)
		if err != nil {
			// THE STORE REFUSED, AND THE GUEST IS TOLD (cleat#4114). This used to drop err, record a made-up id and return success: the guest
			// believed a run had started that no store ever issued, and the recorded id looked real to anything reading the history.
			// "Fire and forget" is about not waiting for the run to finish, not about not learning whether it started.
			//
			// The refusal is RECORDED (an event carrying the message and no run id) so a replay refuses again with the same text; recording
			// nothing would leave a guest that handled the error and went on with its next call reading a different event on replay.
			errMsg := fmt.Sprintf("detached run %q: start failed: %v", name, err)
			s.engine.log().ErrorContext(ctx, errMsg, "workflow_id", s.workflowID, "tenant_id", s.tenantID)
			s.recordEvent(EventRecord{
				Step:          s.stepCount,
				EventType:     EventTypeRunDetached,
				DetachedName:  name,
				DetachedInput: inputJSON,
				Err:           errMsg,
			})
			n, _ := s.writeResult(ctx, m, runIDPtr, errMsg, runIDMaxLen)
			return n, int64(uint64(n)<<32 | detachedStartRefused)
		}
		runID = rid
	}
	// No child-workflow store configured: an embedding that has none (dev runners, unit tests) cannot start anything, and child_workflow
	// without a store does the same -- a synthesised id, recorded. Left as it was; whether that should be an error is a separate decision.
	if runID == "" {
		runID = fmt.Sprintf("detached-%s-%d", name, s.guestStepAt(s.stepCount))
	}

	rec := EventRecord{
		Step:          s.stepCount,
		EventType:     EventTypeRunDetached,
		DetachedName:  name,
		DetachedInput: inputJSON,
		DetachedRunID: runID,
	}
	s.recordEvent(rec)
	if wantID {
		n, _ := s.writeResult(ctx, m, runIDPtr, runID, runIDMaxLen)
		return n, 0
	}
	return 0, 0
}

// reportOrphanChildren names a child this parent started whose child_workflow
// event is absent from the history being replayed. cleat#1661.
//
// IT REPORTS AND DOES NOT REFUSE, and that is a decision rather than caution.
// The parent is mid-execution: refusing the start fails a workflow that is
// otherwise healthy, and the orphan is evidence of something that ALREADY
// happened -- the duplicate is a consequence, not the cause. Turning a silent
// wrong answer into a loud one is the whole ask of cleat#1661; turning it into
// a failure is a separate decision with a blast radius nobody has measured.
//
// A FAILED LOOKUP SAYS NOTHING. If the query errors we do not report, because
// "no children found" and "I could not ask" are the same empty slice, and a
// check that cannot tell those apart must not speak -- the same rule
// reportShortReplayHistory follows for an unread event count.
func (s *execSession) reportOrphanChildren(ctx context.Context, parentID string) {
	if s.engine == nil || s.engine.childWfStore == nil {
		return
	}
	lister, ok := s.engine.childWfStore.(interface {
		OriginalChildRunIDs(context.Context, string) ([]string, error)
	})
	if !ok {
		return
	}
	started, err := lister.OriginalChildRunIDs(ctx, parentID)
	if err != nil || len(started) == 0 {
		return
	}

	known := make(map[string]struct{}, len(s.history))
	for _, rec := range s.history {
		if rec.EventType == EventTypeChildWorkflow && rec.RunID != "" {
			known[rec.RunID] = struct{}{}
		}
	}

	var orphans []string
	for _, id := range started {
		if _, ok := known[id]; !ok {
			orphans = append(orphans, id)
		}
	}
	if len(orphans) == 0 {
		return
	}

	if s.engine.Metrics != nil {
		s.engine.Metrics.RecordReplayShortHistory(ctx)
	}
	s.engine.log().ErrorContext(ctx,
		"this parent already started a child that its history does not record, and is about to start another",
		"workflow_id", s.workflowID, "tenant_id", s.tenantID,
		"orphan_child_run_ids", strings.Join(orphans, ","),
		"children_started", len(started),
		"child_events_in_history", len(known),
		"step", s.stepCount,
		"note", "cleat#1661: the child row and the parent's child_workflow event are written in ONE "+
			"transaction, so this is not crash timing -- the event was removed after the fact. The "+
			"duplicate child about to be started is the consequence, not the cause.")
}
