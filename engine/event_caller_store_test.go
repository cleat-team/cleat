package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// eventCallerPrefix is steps 0..5 of the mixed history: a history as it was written BEFORE cleat#4514, with no caller on any row. Its stored checksum chain
// (eventCallerPrefixSums) was MEASURED on develop 307cec13 with a scratch probe run before the first edit of that change, go1.27.4 darwin/arm64
// (`go test ./engine/ -run TestZZEventCallerGoldens -count=1 -v`, then deleted); it is not computed with the code under test. Steps 0 to 3 were measured on
// 307cec13; steps 4 and 5 were re-measured on pristine develop 34ec8c2b in a scratch worktree after step 4 changed from a sleep (which compaction refuses) to a
// call. `git diff 307cec13 34ec8c2b -- engine` is empty.
func eventCallerPrefix() []EventRecord {
	return []EventRecord{
		{Step: 0, EventType: EventTypeSignalReceived, SignalName: "go", SignalPayload: `{"n":1}`},
		{Step: 1, EventType: EventTypeUpdateReceived, UpdateHandlerName: "bump", UpdatePayload: `{"i":0}`, UpdateRequestID: "k"},
		{Step: 2, EventType: EventTypeAwaitSignals, SignalNames: "go,stop"},
		eventCallerGoldenSendAt(3),
		{Step: 4, EventType: EventTypeCall, Service: "svc", Op: "op4", Request: `{"n":4}`, Response: `{"ok":true}`},
		{Step: 5, EventType: EventTypeUpdateReceived, UpdateHandlerName: "bump", UpdatePayload: `{"i":1}`, UpdateRequestID: "k2"},
	}
}

func eventCallerGoldenSendAt(step int) EventRecord {
	r := eventCallerGoldenSend()
	r.Step = step
	return r
}

var eventCallerPrefixSums = []string{"cac909e2f4be3208", "6094b2e9887ac64f", "c0322831ba11f372", "77caaea84e3f035f", "ebd3675f03db834d", "33ffb392b02210b9"}

// eventCallerDocs are caller documents whose key order or spacing a jsonb value would rewrite, plus one with a key the engine knows nothing about.
var eventCallerDocs = []string{`{"sub":"x","obo":"y"}`, `{"zz":1,"a":2}`, `{"sub":"x","future":1}`, `{"sub":"key:k1"}`}

// eventCallerFor is the caller of the event at step, "" for none. Callers alternate with no caller, on both types, on both sides of a compaction at step 30,
// and step 32 always carries a document with the text the tamper step rewrites.
func eventCallerFor(step int) string {
	switch step {
	case 31:
		return `{"sub":"x","obo":"y"}`
	case 32:
		return `{"sub":"key:k1"}`
	}
	if (step/5)%2 == 0 {
		return eventCallerDocs[(step/5)%len(eventCallerDocs)]
	}
	return ""
}

// eventCallerMixedHistory is 40 events: the six pre-change rows, then every kind chainEventMix writes interleaved with deliveries and updates, alternately
// with and without a caller.
func eventCallerMixedHistory() []EventRecord {
	out := eventCallerPrefix()
	for i := len(out); i < 40; i++ {
		ev := EventRecord{Step: i, TimestampMs: int64(1_700_000_000_000 + i*1000)}
		switch i % 5 {
		case 0:
			ev.EventType, ev.Service, ev.Op, ev.Request, ev.Response = EventTypeCall, "svc", fmt.Sprintf("op%d", i), fmt.Sprintf(`{"n":%d}`, i), `{"ok":true}`
		case 1:
			ev.EventType, ev.SignalName, ev.SignalPayload, ev.Caller = EventTypeSignalReceived, "go", fmt.Sprintf(`{"i":%d}`, i), eventCallerFor(i)
		case 2:
			ev.EventType, ev.UpdateHandlerName, ev.UpdatePayload, ev.UpdateRequestID, ev.Caller =
				EventTypeUpdateReceived, "bump", fmt.Sprintf(`{"i":%d}`, i), fmt.Sprintf("k%d", i), eventCallerFor(i)
		case 3:
			ev.EventType, ev.SignalNames, ev.TimeoutMs = EventTypeAwaitSignals, `["__evt:x"]`, 6000
		case 4:
			ev.EventType, ev.PluginName, ev.PluginFunc, ev.PluginInput, ev.PluginOutput = EventTypePluginCall, "p", "f", fmt.Sprintf(`{"i":%d}`, i), `{"found":false}`
		}
		out = append(out, ev)
	}
	return out
}

// eventCallerRun creates a run of its own for each subtest, so one subtest's compaction never deletes the rows another reads.
func eventCallerRun(t *testing.T, store WorkflowStore, name string) string {
	t.Helper()
	ctx := context.Background()
	id := fmt.Sprintf("evcaller-%s-%d", name, time.Now().UnixNano())
	if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}
	for _, ev := range eventCallerMixedHistory() {
		if err := store.AppendEventHistory(ctx, id, ev); err != nil {
			t.Fatalf("AppendEventHistory step %d: %v", ev.Step, err)
		}
	}
	return id
}

// eventCallerRawPayload reads the stored payload text of one row, outside the engine.
func eventCallerRawPayload(t *testing.T, store WorkflowStore, id string, step int) string {
	t.Helper()
	var (
		raw string
		err error
		ctx = context.Background()
	)
	switch s := store.(type) {
	case *PostgresStore:
		err = s.db.QueryRowContext(ctx, `SELECT payload::text FROM event_history WHERE workflow_id = $1 AND step = $2`, id, step).Scan(&raw)
	case *MySQLStore:
		err = s.db.QueryRowContext(ctx, `SELECT payload FROM event_history WHERE workflow_id = ? AND step = ?`, id, step).Scan(&raw)
	case *MSSQLStore:
		err = s.db.QueryRowContext(ctx, `SELECT payload FROM event_history WHERE workflow_id = @p1 AND step = @p2`, id, step).Scan(&raw)
	default:
		t.Fatalf("eventCallerRawPayload: no statement for %T", store)
	}
	if err != nil {
		t.Fatalf("raw payload of step %d: %v", step, err)
	}
	return raw
}

// eventCallerAssertUnsealed is the precondition on every arm: payload encryption is OFF, so the raw row carries the caller in the clear. A sealed payload
// would make every assertion below about ciphertext. On PostgreSQL the payload is a jsonb OBJECT with a jsonb STRING under "caller" whose text is the exact
// document written, which is also the evidence that a jsonb string keeps its characters.
func eventCallerAssertUnsealed(t *testing.T, store WorkflowStore, id string, step int, want string) {
	t.Helper()
	if s, ok := store.(*PostgresStore); ok {
		var typ, ctyp, text string
		err := s.db.QueryRowContext(context.Background(),
			`SELECT jsonb_typeof(payload), jsonb_typeof(payload->'caller'), payload->>'caller' FROM event_history WHERE workflow_id = $1 AND step = $2`, id, step).
			Scan(&typ, &ctyp, &text)
		if err != nil {
			t.Fatalf("precondition query: %v", err)
		}
		if typ != "object" || ctyp != "string" || text != want {
			t.Fatalf("precondition: payload is %s, caller is %s %q; want object, string %q (payload encryption must be OFF, and the caller a jsonb string)", typ, ctyp, text, want)
		}
		return
	}
	if raw := eventCallerRawPayload(t, store, id, step); !strings.Contains(raw, `"caller":"`) {
		t.Fatalf("precondition: step %d's raw payload has no clear \"caller\":\" string: %s", step, raw)
	}
}

// eventCallerTamper replaces from with to inside one row's payload text, outside the engine, the way editChainState damages a checksum.
func eventCallerTamper(t *testing.T, store WorkflowStore, id string, step int, from, to string) {
	t.Helper()
	ctx := context.Background()
	var err error
	switch s := store.(type) {
	case *PostgresStore:
		_, err = s.db.ExecContext(ctx, `UPDATE event_history SET payload = replace(payload::text, $3, $4)::jsonb WHERE workflow_id = $1 AND step = $2`, id, step, from, to)
	case *MySQLStore:
		_, err = s.db.ExecContext(ctx, `UPDATE event_history SET payload = REPLACE(payload, ?, ?) WHERE workflow_id = ? AND step = ?`, from, to, id, step)
	case *MSSQLStore:
		var tx *sql.Tx
		if tx, err = s.beginTxWithContext(ctx); err == nil {
			defer tx.Rollback()
			if _, err = tx.ExecContext(ctx, `UPDATE event_history SET payload = REPLACE(payload, @p1, @p2) WHERE workflow_id = @p3 AND step = @p4`, from, to, id, step); err == nil {
				err = tx.Commit()
			}
		}
	default:
		t.Fatalf("eventCallerTamper: no statement for %T", store)
	}
	if err != nil {
		t.Fatalf("eventCallerTamper: %v", err)
	}
}

// eventCallerCompact compacts with the worker's threshold: 40 events over 20 keep the last 10, so the boundary is step 30, with callers on both sides of it.
func eventCallerCompact(t *testing.T, store WorkflowStore, id string) *CompactionState {
	t.Helper()
	ctx := context.Background()
	if err := CompactWorkflowHistory(ctx, store, id, 20, nil); err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	cs, err := store.LoadCompactionState(ctx, id)
	if err != nil || cs == nil {
		t.Fatalf("LoadCompactionState = %v, %v; compaction did not run", cs, err)
	}
	if cs.CompactedStep != 30 {
		t.Fatalf("CompactedStep = %d, want 30", cs.CompactedStep)
	}
	return cs
}

func TestEventCallerSurvivesTheStoreAndCompactionAndReplaysAMixedHistory(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store WorkflowStore) {
		ctx := context.Background()
		setupTestData(t, store)
		truncateAll(t, store)
		want := eventCallerMixedHistory()

		// Test 2: it survives the store and compaction, for both types.
		t.Run("survives the store and compaction, on both types", func(t *testing.T) {
			id := eventCallerRun(t, store, "survive")
			eventCallerAssertUnsealed(t, store, id, 32, `{"sub":"key:k1"}`)
			if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
				t.Fatalf("control: the intact mixed history failed verification: %v", err)
			}
			original, err := store.LoadEventHistory(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range want {
				if got := original[w.Step].Caller; got != w.Caller {
					t.Errorf("step %d (%s): Caller read back = %q, want %q", w.Step, w.EventType, got, w.Caller)
				}
			}
			cs := eventCallerCompact(t, store, id)
			if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
				t.Fatalf("a compacted mixed history failed verification: %v", err)
			}
			tail, err := store.LoadEventHistory(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			full := buildFullHistoryFromCompaction(tail, cs)
			if len(full) != len(original) {
				t.Fatalf("the rebuilt history has %d events, the original %d", len(full), len(original))
			}
			sawSignal, sawUpdate := false, false
			for i := range full {
				// Compared with what the store gave back BEFORE compaction, not with the constructed slice: TimestampMs is the row's created_at.
				if d := diffEventFields(original[i], full[i]); len(d) > 0 {
					t.Errorf("step %d (%s): rebuilt history differs from the original on %v", i, full[i].EventType, d)
				}
				if full[i].Caller != want[i].Caller {
					t.Errorf("step %d (%s): Caller after compaction = %q, want %q", i, full[i].EventType, full[i].Caller, want[i].Caller)
				}
				if full[i].Caller != "" {
					sawSignal = sawSignal || full[i].EventType == EventTypeSignalReceived
					sawUpdate = sawUpdate || full[i].EventType == EventTypeUpdateReceived
				}
			}
			if !sawSignal || !sawUpdate {
				t.Fatalf("control: the compacted prefix carries a caller on signal_received=%v update_received=%v; the test would prove nothing for the missing type", sawSignal, sawUpdate)
			}

			// A tampered caller on a retained row must not verify.
			eventCallerTamper(t, store, id, 32, "key:k1", "key:evil")
			err = store.VerifyWorkflowEvents(ctx, id)
			if err == nil || !strings.Contains(err.Error(), "step 32: checksum mismatch") {
				t.Fatalf("a rewritten caller verified: %v", err)
			}
		})

		// Test 3: opaque, byte for byte, in an order jsonb rewrites.
		t.Run("is opaque, byte for byte, on every read path and after compaction", func(t *testing.T) {
			id := eventCallerRun(t, store, "opaque")
			for _, w := range want {
				if w.Caller != "" && w.Step < 30 {
					eventCallerAssertUnsealed(t, store, id, w.Step, w.Caller)
					break
				}
			}
			check := func(label string, h []EventRecord) {
				t.Helper()
				for _, ev := range h {
					w := want[ev.Step]
					if ev.Caller != w.Caller {
						// Print both, and whether they differ only in spacing, so a reorder is told apart from a re-space.
						t.Errorf("%s: step %d (%s): Caller = %q, want %q (equal once spaces are removed: %v)", label, ev.Step, ev.EventType, ev.Caller, w.Caller,
							eventCallerEqualBesideSpaces(ev.Caller, w.Caller))
					}
				}
			}
			for name, h := range readAllPaths(t, ctx, store, id) {
				check(name, h)
			}
			cs := eventCallerCompact(t, store, id)
			tail, err := store.LoadEventHistory(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			check("rebuilt after compaction", buildFullHistoryFromCompaction(tail, cs))
			if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
				t.Fatalf("verification after compaction: %v", err)
			}
		})

		// Test 4: a mixed history replays identically.
		t.Run("a mixed history replays identically", func(t *testing.T) {
			id := eventCallerRun(t, store, "replay")
			reader, ok := store.(EventChecksumReader)
			if !ok {
				t.Fatalf("%T does not implement EventChecksumReader", store)
			}
			// Rows written without a caller keep the stored checksums measured on 307cec13: this is read BEFORE compaction, which deletes steps 0..5.
			for step, w := range eventCallerPrefixSums {
				got, err := reader.StoredEventChecksum(ctx, id, step)
				if err != nil {
					t.Fatalf("StoredEventChecksum(%d): %v", step, err)
				}
				if got != w {
					t.Errorf("step %d: stored checksum %s, want %s (measured on 307cec13): a row with no caller changed its checksum", step, got, w)
				}
			}
			cs := eventCallerCompact(t, store, id)
			tail, err := store.LoadEventHistory(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			full := buildFullHistoryFromCompaction(tail, cs)
			e := NewEngine(nil, nil, WithCompactionState(cs))
			s := &execSession{chainAnchor: e.chainAnchor()}
			for i := range full {
				s.advanceReplayStep(ctx, &full[i])
			}
			last, err := reader.StoredEventChecksum(ctx, id, 39)
			if err != nil {
				t.Fatal(err)
			}
			if s.lastChecksum != last {
				t.Fatalf("lastChecksum after replaying the rebuilt history = %q, want the stored checksum of the last row %q", s.lastChecksum, last)
			}
			// The replay path reads the caller (cleat#4514, engine/updater.go Decode): it is the ONE field that moves when the record's caller is cleared. Every
			// other field the guest is handed must not, which is what this arm still proves -- and the caller it is handed must be the record's, verbatim.
			updates := 0
			for _, ev := range full {
				switch ev.EventType {
				case EventTypeUpdateReceived:
					updates++
					cleared := ev
					cleared.Caller = ""
					clock := intT
					a, _ := intPoll(t, intSession(t, []EventRecord{ev}, &fakeUpdateStore{}, &clock))
					b, _ := intPoll(t, intSession(t, []EventRecord{cleared}, &fakeUpdateStore{}, &clock))
					if a.Name != b.Name || a.Payload != b.Payload || a.RequestID != b.RequestID {
						t.Errorf("step %d: a replayed delivery changed a field other than the caller when the record's caller was cleared: %+v vs %+v", ev.Step, a, b)
					}
					// encoding/json compacts a json.RawMessage, and these documents are already compact, so the comparison is byte for byte.
					if string(a.Caller) != ev.Caller {
						t.Errorf("step %d: the guest was handed caller %q, want the record's %q", ev.Step, a.Caller, ev.Caller)
					}
					if len(b.Caller) != 0 {
						t.Errorf("step %d: a record with no caller produced envelope caller %q, want none", ev.Step, b.Caller)
					}
				case EventTypeSignalReceived:
					if ev.Op == "" && (ev.SignalName != want[ev.Step].SignalName || ev.SignalPayload != want[ev.Step].SignalPayload) {
						t.Errorf("step %d: the delivery's name or payload changed across the store and compaction", ev.Step)
					}
				}
			}
			if updates == 0 {
				t.Fatal("control: no update was replayed")
			}
		})
	})
}

// eventCallerEqualBesideSpaces reports whether two documents are equal once their spaces are removed: it tells a jsonb re-spacing from a reordering.
func eventCallerEqualBesideSpaces(a, b string) bool {
	return strings.ReplaceAll(a, " ", "") == strings.ReplaceAll(b, " ", "")
}
