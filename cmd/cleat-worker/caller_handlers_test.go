package main

// cleat#4514, the handlers: an update and a signal each hand the store the caller the request
// authenticated as ({"sub":"<subject>"}, design row 4), and each notes ONE audit document the audit
// row can be joined on (design row 7). This file drives both routes in process, through an audit
// slot, because every property here is about what the HANDLER does with the store's answer -- a
// store-level test cannot see the branch order or the note at all.
//
// The end-to-end proof that the caller reaches the history EVENT is caller_end_to_end_on_a_real_worker_test.go;
// that needs a running engine, because only the poll sites copy the row onto the event.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// callerRecordingMock wraps a *mockStore and records the caller each route hands the store. It
// embeds the CONCRETE *mockStore, so every WorkflowStore method is promoted and the wrapper is the
// store the handler reaches.
//
// It implements BOTH optional interfaces the signal path asserts, deliberately. CallerRecordingStore
// must be preferred over SignalReceiptStore: the latter delivers the same signal but cannot return
// SignalID, so the audit note would silently lose the join. A wrapper implementing only one of the
// two could not observe that branch order at all.
type callerRecordingMock struct {
	*mockStore

	gotUpdateCaller string
	gotSignalCaller string

	updateRequestID string
	updateErr       error

	receipt   engine.SignalReceipt
	signalErr error

	// signalReceiptCalls counts calls to the SignalReceiptStore method. Non-zero when the handler
	// took the wrong branch (or when a test wants to prove the wrapper's own two methods disagree).
	signalReceiptCalls int
}

func (m *callerRecordingMock) CreateUpdateRequestWithCaller(_ context.Context, _, _, _, _, caller string) (string, error) {
	m.gotUpdateCaller = caller
	return m.updateRequestID, m.updateErr
}

func (m *callerRecordingMock) DeliverSignalReceiptWithCaller(_ context.Context, _, _, _, _, caller string) (engine.SignalReceipt, error) {
	m.gotSignalCaller = caller
	return m.receipt, m.signalErr
}

func (m *callerRecordingMock) DeliverSignalReceipt(_ context.Context, _, _, _, _ string) (engine.SignalReceipt, error) {
	m.signalReceiptCalls++
	return engine.SignalReceipt{DeliveredTo: "wf-a"}, nil
}

// callerServer builds the apiServer by hand rather than with newTestAPIServer: that helper takes a
// concrete *mockStore, so it cannot take the wrapper. Both places a handler reads its store from
// (apiServer.store for a request with no tenant, and the factory's fallback for one with) get the
// wrapper, so every route below reaches it.
func callerServer(ms *mockStore, st engine.WorkflowStore) *apiServer {
	return &apiServer{
		store:       st,
		worker:      newTestWorker(ms),
		maxBodySize: 1 << 20,
		factory:     &fakeStoreFactory{fallback: st},
	}
}

// servingCallerRequest serves one request through handleWorkflows inside an audit slot and returns
// the response with the metadata document the handler noted for it.
type callerResponse struct {
	rec      *httptest.ResponseRecorder
	metadata string
}

func serveCallerRequest(api *apiServer, req *http.Request) callerResponse {
	ctx, slot := auth.WithAuditTarget(req.Context())
	rec := httptest.NewRecorder()
	api.handleWorkflows(rec, req.WithContext(ctx))
	return callerResponse{rec: rec, metadata: slot.Metadata()}
}

// decodeNote decodes the audit metadata document. Every note is built by json.Marshal of a
// map[string]any, whose keys marshal SORTED, so an exact-string assertion written in source order
// would fail for a harmless reason. Compare decoded values.
func decodeNote(t *testing.T, metadata string) map[string]any {
	t.Helper()
	if metadata == "" {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(metadata), &doc); err != nil {
		t.Fatalf("the noted metadata is not a JSON object: %q: %v", metadata, err)
	}
	return doc
}

// callerRunningRun is the run every handler below acts on. DefName/DefVersion are empty, which
// definitionIsInternal reads as "not internal" (a nil row).
func callerRunningRun(_ context.Context, id string) (*engine.WorkflowInstance, error) {
	return &engine.WorkflowInstance{ID: id, Status: "running"}, nil
}

func updateRequest(subject string, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/wf-a/update/bump", strings.NewReader(body))
	if subject != "" {
		req = req.WithContext(auth.WithSubject(req.Context(), subject))
	}
	return req
}

func signalRequest(subject, key string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/wf-a/signal",
		strings.NewReader(`{"signal_name":"approve","payload":"{}"}`))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if subject != "" {
		req = req.WithContext(auth.WithSubject(req.Context(), subject))
	}
	return req
}

// TestHandlerCallerAnUpdateRecordsTheSubjectAndTheJoinID is the update half of design rows 4 and 7.
// Mutants that must redden it: (i) requestCaller returns "" unconditionally -- the got-caller
// assertion fails; (ii) delete the NoteAuditMetadata call in handleWorkflowUpdate -- the
// metadata assertion fails.
func TestHandlerCallerAnUpdateRecordsTheSubjectAndTheJoinID(t *testing.T) {
	const subject = "key:11111111-2222-3333-4444-555555555555"
	st := &callerRecordingMock{
		mockStore:       &mockStore{getWorkflowByIDFn: callerRunningRun},
		updateRequestID: "req-1",
	}
	api := callerServer(st.mockStore, st)

	got := serveCallerRequest(api, updateRequest(subject, `{"by":1}`))
	if got.rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", got.rec.Code, got.rec.Body.String())
	}
	if want := `{"sub":"` + subject + `"}`; st.gotUpdateCaller != want {
		t.Errorf("the store was handed caller %q, want %q", st.gotUpdateCaller, want)
	}
	note := decodeNote(t, got.metadata)
	if note == nil || note["update_request_id"] != "req-1" {
		t.Errorf("the audit note = %v (%q), want {\"update_request_id\":\"req-1\"}", note, got.metadata)
	}
	if len(note) != 1 {
		t.Errorf("the audit note carries %d keys (%v); the join is one field and nothing else is known here", len(note), note)
	}
}

// TestHandlerCallerASignalRecordsTheSubjectAndTheJoinID is the signal half, on BOTH delivery paths:
// the keyed one and the keyless one call the same helper and must both hand the caller down.
//
// Mutants: (i) pass "" -- the got-caller assertion fails; (ii) check SignalReceiptStore BEFORE
// CallerRecordingStore -- signal_id disappears from the note, because the wrapper's
// DeliverSignalReceipt returns no id; (iii) delete the NoteAuditMetadata call in noteSignalAudit --
// the metadata assertion fails.
func TestHandlerCallerASignalRecordsTheSubjectAndTheJoinID(t *testing.T) {
	const subject = "key:11111111-2222-3333-4444-555555555555"
	for _, keyed := range []bool{false, true} {
		name := map[bool]string{false: "keyless", true: "Idempotency-Key"}[keyed]
		t.Run(name, func(t *testing.T) {
			st := &callerRecordingMock{
				mockStore: &mockStore{getWorkflowByIDFn: callerRunningRun},
				receipt:   engine.SignalReceipt{DeliveredTo: "wf-a", SignalID: 7},
			}
			api := callerServer(st.mockStore, st)
			key := ""
			if keyed {
				key = "key-1"
			}

			got := serveCallerRequest(api, signalRequest(subject, key))
			if got.rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", got.rec.Code, got.rec.Body.String())
			}
			if st.signalReceiptCalls != 0 {
				t.Errorf("the handler asked SignalReceiptStore %d time(s); CallerRecordingStore must be preferred or the receipt loses SignalID", st.signalReceiptCalls)
			}
			if want := `{"sub":"` + subject + `"}`; st.gotSignalCaller != want {
				t.Errorf("the store was handed caller %q, want %q", st.gotSignalCaller, want)
			}
			note := decodeNote(t, got.metadata)
			if note == nil || note["delivered_to"] != "wf-a" || note["signal_id"] != float64(7) {
				t.Errorf("the audit note = %v (%q), want {\"signal_id\":7,\"delivered_to\":\"wf-a\"}", note, got.metadata)
			}
			if len(note) != 2 {
				t.Errorf("the audit note carries %d keys (%v), want exactly signal_id and delivered_to", len(note), note)
			}
		})
	}
}

// TestHandlerCallerAReplayNotesNothing pins that the replay rule is decided on SignalReceipt.Replay
// and never on the fields being empty.
//
// The second case is the one that matters: the SignalIdempotencyStore fallback (a store with no
// receipt interface) reports DeliveredTo: id with Replay: true, so a rule keyed on "DeliveredTo is
// non-empty" notes a replay. Mutant: replace `if r.Replay` with `if r.DeliveredTo != ""` -- case (b)
// notes {"delivered_to":"wf-a"} and fails.
func TestHandlerCallerAReplayNotesNothing(t *testing.T) {
	t.Run("a caller-recording store reports the replay", func(t *testing.T) {
		st := &callerRecordingMock{
			mockStore: &mockStore{getWorkflowByIDFn: callerRunningRun},
			receipt:   engine.SignalReceipt{Replay: true},
		}
		api := callerServer(st.mockStore, st)
		got := serveCallerRequest(api, signalRequest("key:abc", "key-1"))
		if got.rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", got.rec.Code, got.rec.Body.String())
		}
		if got.metadata != "" {
			t.Errorf("a replayed signal noted %q; a replay delivers nothing, so there is no row to join", got.metadata)
		}
		if !strings.Contains(got.rec.Body.String(), `"idempotent_replay":true`) {
			t.Errorf("the replay reply does not carry idempotent_replay:true: %s", got.rec.Body.String())
		}
	})

	t.Run("the idempotency fallback reports the replay with a non-empty DeliveredTo", func(t *testing.T) {
		ms := &mockStore{
			getWorkflowByIDFn: callerRunningRun,
			deliverSignalIdempotentFn: func(context.Context, string, string, string, string) (bool, error) {
				return true, nil
			},
		}
		api := callerServer(ms, ms)
		got := serveCallerRequest(api, signalRequest("key:abc", "key-1"))
		if got.rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", got.rec.Code, got.rec.Body.String())
		}
		if got.metadata != "" {
			t.Errorf("a replay through the idempotency fallback noted %q; the rule must be Replay, not empty fields", got.metadata)
		}
		if !strings.Contains(got.rec.Body.String(), `"idempotent_replay":true`) {
			t.Errorf("the replay reply does not carry idempotent_replay:true: %s", got.rec.Body.String())
		}
	})
}

// TestHandlerCallerNoSubjectRecordsNoCaller: a request with no authenticated subject hands the store
// "" and records no caller, exactly as before this change.
//
// SCOPE, stated because the in-process harness cannot see either half of it: this asserts only that
// the HANDLER passes "" down. That "" becomes a NULL column is measured by the PostgreSQL store's
// TestPGCallerThePlainPathWritesNoCaller; that the event then carries no `caller` key is measured by
// the poll sites' TestPollCallerNoCallerWritesNoKey. Neither can be observed through a mock store.
//
// Mutant: pass a non-empty caller unconditionally -- the got-caller assertion fails.
func TestHandlerCallerNoSubjectRecordsNoCaller(t *testing.T) {
	st := &callerRecordingMock{
		mockStore:       &mockStore{getWorkflowByIDFn: callerRunningRun},
		updateRequestID: "req-1",
	}
	api := callerServer(st.mockStore, st)

	got := serveCallerRequest(api, updateRequest("", `{"by":1}`))
	if got.rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", got.rec.Code, got.rec.Body.String())
	}
	if st.gotUpdateCaller != "" {
		t.Errorf("the store was handed caller %q for a request with no subject; it must be \"\"", st.gotUpdateCaller)
	}
	// The same on the signal route, whose delivery path is a different call site.
	st.receipt = engine.SignalReceipt{DeliveredTo: "wf-a", SignalID: 7}
	sig := serveCallerRequest(api, signalRequest("", ""))
	if sig.rec.Code != http.StatusOK {
		t.Fatalf("signal status = %d, want 200: %s", sig.rec.Code, sig.rec.Body.String())
	}
	if st.gotSignalCaller != "" {
		t.Errorf("the store was handed caller %q for a signal with no subject; it must be \"\"", st.gotSignalCaller)
	}
	// The join is still noted: it does not depend on there being a caller.
	if note := decodeNote(t, got.metadata); note == nil || note["update_request_id"] != "req-1" {
		t.Errorf("the audit note = %v (%q), want the update_request_id even with no subject", note, got.metadata)
	}
}

// TestHandlerCallerAStoreWithoutTheInterfaceNotesWhatIsKnown: a store that cannot record a caller is
// asked the old way. It returns no request id, so an update notes nothing; a signal's two fallbacks
// always fill DeliveredTo and never a signal id, so the note is exactly {"delivered_to":"<run>"}.
//
// Mutant: note {"signal_id":0,...} anyway, or note an empty update id -- the decoded-shape
// assertions fail.
func TestHandlerCallerAStoreWithoutTheInterfaceNotesWhatIsKnown(t *testing.T) {
	t.Run("update notes nothing", func(t *testing.T) {
		ms := &mockStore{
			getWorkflowByIDFn: callerRunningRun,
			createUpdateRequestFn: func(context.Context, string, string, string, string) error {
				return nil
			},
		}
		api := callerServer(ms, ms)
		got := serveCallerRequest(api, updateRequest("key:abc", `{"by":1}`))
		if got.rec.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202: %s", got.rec.Code, got.rec.Body.String())
		}
		if got.metadata != "" {
			t.Errorf("an update through a store with no caller interface noted %q; it has no request id to join on", got.metadata)
		}
	})

	t.Run("signal notes the run it was delivered to", func(t *testing.T) {
		ms := &mockStore{
			getWorkflowByIDFn: callerRunningRun,
			deliverSignalFn: func(context.Context, string, string, string) error {
				return nil
			},
		}
		api := callerServer(ms, ms)
		got := serveCallerRequest(api, signalRequest("key:abc", ""))
		if got.rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", got.rec.Code, got.rec.Body.String())
		}
		note := decodeNote(t, got.metadata)
		if note == nil || note["delivered_to"] != "wf-a" {
			t.Errorf("the audit note = %v (%q), want {\"delivered_to\":\"wf-a\"}", note, got.metadata)
		}
		if _, has := note["signal_id"]; has {
			t.Errorf("the audit note carries a signal_id (%v) that this store cannot know", note)
		}
		if len(note) != 1 {
			t.Errorf("the audit note carries %d keys (%v), want only delivered_to", len(note), note)
		}
	})
}

// TestHandlerCallerAnErrorPathNotesNothing: a store failure is a 500 and leaves the audit slot empty.
//
// The mutant that reddens this is NOT "move the note before the store call" -- an update's note
// keeps its `requestID != ""` guard, so moving it earlier still notes nothing when the call failed
// and the id was never produced. It is "note unconditionally, including on the error path" (with the
// empty/zero values), which puts a document in a slot that must be empty.
func TestHandlerCallerAnErrorPathNotesNothing(t *testing.T) {
	boom := errors.New("connection refused")
	for _, c := range []struct {
		name string
		st   *callerRecordingMock
		req  *http.Request
	}{
		{
			name: "update",
			st:   &callerRecordingMock{mockStore: &mockStore{getWorkflowByIDFn: callerRunningRun}, updateErr: boom},
			req:  updateRequest("key:abc", `{"by":1}`),
		},
		{
			name: "signal",
			st:   &callerRecordingMock{mockStore: &mockStore{getWorkflowByIDFn: callerRunningRun}, signalErr: boom},
			req:  signalRequest("key:abc", ""),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			api := callerServer(c.st.mockStore, c.st)
			got := serveCallerRequest(api, c.req)
			if got.rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500: %s", got.rec.Code, got.rec.Body.String())
			}
			if got.metadata != "" {
				t.Errorf("a failed %s noted %q; an error path must note nothing", c.name, got.metadata)
			}
		})
	}
}

// TestHandlerCallerHistoryReturnsTheCallerByteForByte: the history route writes EventRecords through
// writeJSON, which redacts each one at egress. A caller document with no secret-named key comes back
// byte for byte; one with a secret-named key is redacted, and that second case is the known-positive
// -- an identity assertion with no redacted control cannot tell "left alone" from "never classified".
//
// The assertion DECODES the response body. EventRecord.Caller is a Go string holding JSON, so the
// encoder escapes the document's own quotes: the raw body carries `"caller":"{\"sub\":\"x\",...}"`,
// and a strings.Contains over the raw body would be false by construction and misread as a redaction
// bug. The control key is client_secret, not api_key: substringPatterns matches the single word
// "apikey", and api_key splits into "api" + "key".
func TestHandlerCallerHistoryReturnsTheCallerByteForByte(t *testing.T) {
	const openDoc = `{"sub":"x","obo":"y"}`
	const secretDoc = `{"sub":"x","client_secret":"abc"}`
	if engine.Redact(secretDoc) == secretDoc {
		t.Fatalf("CONTROL: Redact left %s unchanged, so this test cannot tell data from metadata", secretDoc)
	}

	ms := &mockStore{
		getWorkflowByIDFn: callerRunningRun,
		countEventHistoryFn: func(context.Context, string) (int, error) {
			return 2, nil
		},
		loadEventHistoryPaginatedFn: func(context.Context, string, int, int) ([]engine.EventRecord, error) {
			return []engine.EventRecord{
				{Step: 1, EventType: engine.EventTypeUpdateReceived, UpdateHandlerName: "bump", Caller: openDoc},
				{Step: 2, EventType: engine.EventTypeSignalReceived, SignalName: "approve", Caller: secretDoc},
			}, nil
		},
	}
	api := callerServer(ms, ms)
	req := httptest.NewRequest(http.MethodGet, "/api/workflows/wf-a/history", nil)
	rec := httptest.NewRecorder()
	api.handleWorkflows(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	var events []struct {
		Caller string `json:"caller"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatalf("the history body is not a JSON array of event records: %v: %s", err, rec.Body.String())
	}
	if len(events) != 2 {
		t.Fatalf("history returned %d events, want 2", len(events))
	}
	if events[0].Caller != openDoc {
		t.Errorf("event 1's caller = %q, want byte for byte %q", events[0].Caller, openDoc)
	}
	if !strings.Contains(events[1].Caller, "[REDACTED]") || strings.Contains(events[1].Caller, `"abc"`) {
		t.Errorf("event 2's caller = %q: client_secret's value was not redacted, so Caller is not classified as egress data", events[1].Caller)
	}
	if !strings.Contains(events[1].Caller, `"sub":"x"`) {
		t.Errorf("event 2's caller = %q: the subject was lost to redaction", events[1].Caller)
	}
}

// TestHandlerCallerTenantBCannotReachTenantAsRequest is the cross-tenant known-positive. Tenant B's
// request for tenant A's run is a 404 before any read, with tenant A's own request as the control --
// without it a handler that 404'd everything would pass.
//
// The store-level half (a seeded tenant-A row carrying a caller returns nothing to tenant B's
// PollSignal/GetPendingUpdateRequests) needs a real two-tenant PostgreSQL and is UNMEASURED here;
// the tenant-scoped round trip it would extend is engine's TestPGCallerRoundTripsThroughTheInterface,
// and the exclusion itself is the RLS policy's, covered by engine's tenant-isolation suites.
func TestHandlerCallerTenantBCannotReachTenantAsRequest(t *testing.T) {
	api, storeA, _, _ := twoTenantServer(t, true)
	storeA.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: id, Status: "running", TenantID: tenantA}, nil
	}
	storeA.countEventHistoryFn = func(context.Context, string) (int, error) { return 1, nil }
	storeA.loadEventHistoryPaginatedFn = func(context.Context, string, int, int) ([]engine.EventRecord, error) {
		return []engine.EventRecord{{Step: 1, EventType: engine.EventTypeUpdateReceived, Caller: `{"sub":"key:tenant-a"}`}}, nil
	}

	historyFor := func(tenant string) *httptest.ResponseRecorder {
		req := asTenant(httptest.NewRequest(http.MethodGet, "/api/workflows/wf-a/history", nil), tenant)
		rec := httptest.NewRecorder()
		api.handleWorkflows(rec, req)
		return rec
	}
	signalFor := func(tenant string) *httptest.ResponseRecorder {
		req := asTenant(httptest.NewRequest(http.MethodPost, "/api/workflows/wf-a/signal",
			strings.NewReader(`{"signal_name":"approve","payload":"{}"}`)), tenant)
		rec := httptest.NewRecorder()
		api.handleWorkflows(rec, req)
		return rec
	}

	// The control: tenant A reaches its own run.
	if rec := historyFor(tenantA); rec.Code != http.StatusOK {
		t.Fatalf("CONTROL: tenant A's history = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec := signalFor(tenantA); rec.Code != http.StatusOK {
		t.Fatalf("CONTROL: tenant A's signal = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// Tenant B sees neither: 404, the same bytes a run that does not exist produces.
	if rec := historyFor(tenantB); rec.Code != http.StatusNotFound {
		t.Errorf("tenant B's history for tenant A's run = %d, want 404: %s", rec.Code, rec.Body.String())
	} else if strings.Contains(rec.Body.String(), "tenant-a") {
		t.Errorf("tenant B's 404 discloses tenant A's caller: %s", rec.Body.String())
	}
	if rec := signalFor(tenantB); rec.Code != http.StatusNotFound {
		t.Errorf("tenant B's signal to tenant A's run = %d, want 404: %s", rec.Code, rec.Body.String())
	}
}
