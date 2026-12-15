package engine

// cleat#4691, old histories. A history written by the code BEFORE the cancel poll became a step holds no cancellation_observed anywhere, and must replay on the
// new code exactly as it replayed on the old. Every literal below was MEASURED on the characterization commit (1ac9a90e, the tree with the old PollCancellation),
// with a scratch probe in a git worktree there, and is inlined: nothing here is computed with the code under test (the precedent is
// TestRecordsWrittenBeforeTheseKeysStillMatchTheirStoredChecksums).

import (
	"reflect"
	"testing"
)

// (a) polls interleaved with recorded calls and no cancel. Measured on 1ac9a90e: the fresh answers were [0 0 0], the history [update_handler update_handler] with the
// checksum chain below, and the replay answered [0 0 0] with 0 divergences. ONE thing differs and is a consequence the PR states: the old replay ended with isReplay
// still true (the last poll was at the end of history and stayed in replay), and the new one leaves replay there.
func TestAnOldHistoryWithPollsAndNoCancelReplaysAsItDid(t *testing.T) {
	history := []EventRecord{
		{Step: 0, EventType: EventTypeUpdateHandler, UpdateHandlerName: "a", TimestampMs: 1_700_000_000_000},
		{Step: 1, EventType: EventTypeUpdateHandler, UpdateHandlerName: "b", TimestampMs: 1_700_000_000_001},
	}
	wantChain := []string{"a6e317cd031f2e95", "1e64c65509f91cfd"}
	prev := ""
	for i, r := range history {
		prev = computeEventChecksum(r, prev)
		if prev != wantChain[i] {
			t.Errorf("checksum of step %d = %s, want %s (measured on the old tree)", i, prev, wantChain[i])
		}
	}
	// The store says NOT cancelled, as the original run's did.
	store := &flagStore{}
	s := cancelTestSession(t, store, append([]EventRecord(nil), history...), 0, true)
	ctx := cancelCtx()
	var got []int64
	got = append(got, pollOnce(s, ctx))
	s.RegisterUpdateHandler(ctx, nil, "a")
	got = append(got, pollOnce(s, ctx))
	s.RegisterUpdateHandler(ctx, nil, "b")
	got = append(got, pollOnce(s, ctx))
	if want := []int64{0, 0, 0}; !reflect.DeepEqual(got, want) {
		t.Errorf("replay answers %v, want %v (measured on the old tree)", got, want)
	}
	if n := replayFailureCount(t, s.engine.Metrics); n != 0 || s.stepCount != 2 {
		t.Errorf("%d divergence(s) and stepCount %d, want 0 and 2 (measured on the old tree)", n, s.stepCount)
	}
	if s.isReplay {
		t.Errorf("the poll at the end of history did not leave replay (the old tree stayed in replay here: a stated consequence of cleat#4691)")
	}
}

// (b) A guest that BRANCHES on the poll, run fresh on the old tree with the store cancelled and the segment ending after the cancel branch's record. The old poll
// recorded nothing, so the history is [update_handler "c"] with the checksum below: the cancel branch's record with nothing in front of it. Measured on 1ac9a90e,
// replaying that with the store cancelled: the poll answered 0, the guest took the ELSE branch, DurableCall("y") met update_handler at step 0 and diverged once.
// The new tree must give the same answer, the same branch and the same count: a run in flight across the upgrade whose pre-upgrade poll answered true is NOT made
// replay-safe by it, and this row is the measured form of that statement. A guest that ignored the answer would make "nothing diverges" pass vacuously.
func TestAnOldHistoryWhoseCancelPollAnsweredTrueReplaysAsItDid(t *testing.T) {
	history := []EventRecord{{Step: 0, EventType: EventTypeUpdateHandler, UpdateHandlerName: "c", TimestampMs: 1_700_000_000_000}}
	if got, want := computeEventChecksum(history[0], ""), "68545d9a58615f22"; got != want {
		t.Errorf("checksum = %s, want %s (measured on the old tree)", got, want)
	}
	s := cancelTestSession(t, &flagStore{cancelled: true, reason: "stop"}, history, 0, true)
	ctx := cancelCtx()
	answer := pollOnce(s, ctx)
	branch := "cancel"
	if answer&1 == 0 {
		branch = "else"
		s.DurableCall(ctx, nil, "svc", "y", "{}", 1024, 256)
	}
	if answer != 0 || branch != "else" {
		t.Errorf("answered %#x and took the %q branch, want 0 and \"else\" (measured on the old tree)", answer, branch)
	}
	if n := replayFailureCount(t, s.engine.Metrics); n != 1 || s.stepCount != 0 {
		t.Errorf("%d divergence(s) and stepCount %d, want 1 and 0 (measured on the old tree)", n, s.stepCount)
	}
}

// (d) Every event type that existed before cleat#4691, with every field the probe can set, hashes to what it hashed to on the old tree: the new field and the new
// arm change no existing event's bytes. Measured on 1ac9a90e with the same probe (setProbeValue over every exported field except Step and EventType).
func TestEveryEventTypeThatExistedBeforeKeepsItsChecksum(t *testing.T) {
	want := map[string]string{
		"call":                     "d3a31bac832f6f49",
		"call_attempt_failed":      "5516f8a6e57f8d0a",
		"await_signals":            "eb5abc1d07e254bd",
		"signal_received":          "06a5b7271e227c11",
		"defer":                    "63b09ecf784b361c",
		"child_workflow":           "73f7cf86faac010d",
		"await_child":              "3627bab4e8dffea4",
		"continue_as_new":          "26d4711e3d5e910d",
		"heartbeat":                "d0ad0fe9d97fa998",
		"await_all_children":       "63b084cbd43e45c9",
		"plugin_call":              "489410bccffcffd4",
		"create_promise":           "bc6d4068db75f416",
		"await_promise":            "fbcdced4b748dad7",
		"promise_resolved":         "fbcdced4b748dad7",
		"promise_rejected":         "fbcdced4b748dad7",
		"update_handler":           "4446cd19bfa78028",
		"update_received":          "6ace165dc0a897f9",
		"update_completed":         "639c4e438d480cc5",
		"state_mutation":           "c625cae27e8b0286",
		"run_detached":             "baa551568ef15dbd",
		"plugin_call_stream_chunk": "bec924e77cd68cfa",
		"durable_log":              "e8f25bdefbb8647a",
		"acquire_lock":             "99c5586d4cafaf9d",
		"release_lock":             "5a01094782005ae9",
		"side_effect":              "e6b4c743943a48c1",
		"scope_acquired":           "e323454a10c2ee8c",
		"durable_send":             "69e24f00bda223f6",
		"durable_schedule_invoke":  "a7ae9ff60c76ea1c",
		"fetch":                    "79753222cc90b358",
		"poll_child":               "2b4b2ad036e7fb9b",
		"await_any_child":          "2b4b2ad036e7fb9b",
		"admin_action":             "b911600a9a273aeb",
		"schedule_cron":            "e976a21934335592",
		"delete_cron":              "e976a21934335592",
		"list_crons":               "e976a21934335592",
		"call_retry_refused":       "2b4b2ad036e7fb9b",
	}
	rt := reflect.TypeOf(EventRecord{})
	seen := 0
	for _, et := range allEventTypesForCarrierAudit {
		if et == EventTypeCancellationObserved {
			continue
		}
		rec := EventRecord{Step: 1, EventType: et}
		v := reflect.ValueOf(&rec).Elem()
		for i := 0; i < rt.NumField(); i++ {
			// Caller did not exist on 1ac9a90e, so the record measured there never set it; it was added by cleat#4514, whose own goldens are in
			// engine/event_caller_checksum_test.go. Never re-measure the two goldens above with the new code.
			if !rt.Field(i).IsExported() || rt.Field(i).Name == "Step" || rt.Field(i).Name == "EventType" || rt.Field(i).Name == "Caller" ||
				// cleat#5050: WaitDeadlinesOwed and WaitDeadlineMs did not exist on 1ac9a90e; each is in the payload only when set, so leaving them unset is what shows
				// that no event written before them changed its bytes. Their own checksums are pinned in TestTheCarryFieldsAreInTheChecksumOnlyWhenSet.
				rt.Field(i).Name == "WaitDeadlinesOwed" || rt.Field(i).Name == "WaitDeadlineMs" {
				continue
			}
			setProbeValue(v.Field(i))
		}
		rec.EventType = et
		w, ok := want[string(et)]
		if !ok {
			t.Errorf("event type %q has no golden checksum from the old tree: it was added after cleat#4691, so measure it on its own commit and add it", et)
			continue
		}
		seen++
		if got := computeEventChecksum(rec, ""); got != w {
			t.Errorf("%s: checksum %s, want %s (measured on the old tree)", et, got, w)
		}
	}
	if seen != len(want) {
		t.Errorf("compared %d event types, the goldens hold %d", seen, len(want))
	}
}
