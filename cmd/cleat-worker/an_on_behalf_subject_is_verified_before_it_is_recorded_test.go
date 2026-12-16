package main

// cleat#4514 S3, design row 13: the failure matrix, case by case, for the two routes that record a caller.
// Each case runs on BOTH routes. The verifier is a fake that records its calls, because what is under test is
// the HANDLER: its order (authorisation, then capability, then the token), the status each answer maps to,
// and that a bad header never proceeds as the service key. The verifier itself is tested in
// plugins/oauthprovider, and the egress allowlist it is handed in the_subject_token_egress_check_reads_the_
// tenants_allowlist_test.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/oauthprovider"
	"github.com/google/uuid"
)

const (
	obKeyID   = "11111111-2222-3333-4444-555555555555"
	obSubject = "key:" + obKeyID
	obIssuer  = "https://idp.example/tenant1"
	obToken   = "header.payload.signature"
)

var obTenant = uuid.MustParse("aaaaaaaa-0000-4000-8000-00000000000a")

// fakeSubjectVerifier answers a fixed result and records what it was asked.
type fakeSubjectVerifier struct {
	calls    int
	gotToken string
	gotGrant oauthprovider.SubjectTokenGrant
	gotAllow func(context.Context, string) (bool, error)
	result   oauthprovider.VerifiedSubject
	err      error
}

func (f *fakeSubjectVerifier) VerifySubjectToken(ctx context.Context, raw string, g oauthprovider.SubjectTokenGrant,
	allow func(context.Context, string) (bool, error)) (oauthprovider.VerifiedSubject, error) {
	f.calls++
	f.gotToken, f.gotGrant, f.gotAllow = raw, g, allow
	return f.result, f.err
}

// obStore is the store the handler reaches: the recording mock, plus counters of how often each recording
// method was called, so "the store was not written" is a count and not an empty string.
type obStore struct {
	*callerRecordingMock
	updateCalls, signalCalls int
}

func (s *obStore) CreateUpdateRequestWithCaller(ctx context.Context, a, b, c, d, caller string) (string, error) {
	s.updateCalls++
	return s.callerRecordingMock.CreateUpdateRequestWithCaller(ctx, a, b, c, d, caller)
}

func (s *obStore) DeliverSignalReceiptWithCaller(ctx context.Context, a, b, c, d, caller string) (engine.SignalReceipt, error) {
	s.signalCalls++
	return s.callerRecordingMock.DeliverSignalReceiptWithCaller(ctx, a, b, c, d, caller)
}

func newOBStore(status string) *obStore {
	return &obStore{callerRecordingMock: &callerRecordingMock{
		mockStore: &mockStore{getWorkflowByIDFn: func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
			return &engine.WorkflowInstance{ID: id, Status: status, TenantID: obTenant.String()}, nil
		}},
		updateRequestID: "req-1",
		receipt:         engine.SignalReceipt{DeliveredTo: "wf-a", SignalID: 7},
	}}
}

// obRoute is one of the two routes, with how to build its request and read what the store was handed.
type obRoute struct {
	name    string
	request func(subject string) *http.Request
	calls   func(*obStore) int
	caller  func(*obStore) string
}

var obRoutes = []obRoute{
	{"update", func(s string) *http.Request { return updateRequest(s, `{"by":1}`) },
		func(s *obStore) int { return s.updateCalls }, func(s *obStore) string { return s.gotUpdateCaller }},
	{"signal", func(s string) *http.Request { return signalRequest(s, "") },
		func(s *obStore) int { return s.signalCalls }, func(s *obStore) string { return s.gotSignalCaller }},
}

// obOpts says what the request context carries, which is what the middleware would have put there.
type obOpts struct {
	grant  *auth.OnBehalfGrant
	tenant bool
	header []string // values of X-Cleat-Subject-Token; nil sends none
}

func obRequest(r obRoute, o obOpts) *http.Request {
	req := r.request(obSubject)
	ctx := req.Context()
	if o.tenant {
		ctx = auth.WithTenantID(ctx, obTenant)
	}
	if o.grant != nil {
		ctx = auth.WithOnBehalfGrant(ctx, *o.grant)
	}
	for _, v := range o.header {
		req.Header.Add(subjectTokenHeader, v)
	}
	return req.WithContext(ctx)
}

func fullGrant() *auth.OnBehalfGrant {
	return &auth.OnBehalfGrant{Issuer: obIssuer, Audience: "client-app", MaxAge: 15 * time.Minute}
}

func goodOpts() obOpts { return obOpts{grant: fullGrant(), tenant: true, header: []string{obToken}} }

func obServer(st engine.WorkflowStore, ms *mockStore, v subjectTokenVerifier) *apiServer {
	api := callerServer(ms, st)
	api.subjectVerifier = v
	return api
}

func TestOnBehalfNoKeyIs403(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st, v := newOBStore("running"), &fakeSubjectVerifier{}
			got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, obOpts{header: []string{obToken}}))
			if got.rec.Code != http.StatusForbidden || v.calls != 0 || r.calls(st) != 0 {
				t.Errorf("status %d, verifier calls %d, store writes %d; want 403, 0, 0: %s", got.rec.Code, v.calls, r.calls(st), got.rec.Body.String())
			}
		})
	}
}

// --require-auth=false installs no auth layer at all, so no key resolves and no grant can be on the context:
// the header is a 403, not a way to name a subject.
func TestOnBehalfUnderRequireAuthFalseThroughTheRealChainIs403(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st, v := newOBStore("running"), &fakeSubjectVerifier{}
			api := obServer(st, st.mockStore, v)
			mux := http.NewServeMux()
			registerRoutes(mux, api)
			h := composeRequestChain(mux, mux, nil, headerMode, api)

			req := r.request("")
			req.Header.Set(subjectTokenHeader, obToken)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || v.calls != 0 || r.calls(st) != 0 {
				t.Errorf("status %d, verifier calls %d, store writes %d; want 403, 0, 0: %s", rec.Code, v.calls, r.calls(st), rec.Body.String())
			}
			// The control: the same chain with no header reaches the store, so the 403 is the header's.
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, r.request(""))
			if r.calls(st) != 1 {
				t.Errorf("the same request without the header made %d store writes (status %d); the chain is not routing it", r.calls(st), rec.Code)
			}
		})
	}
}

func TestOnBehalfKeyWithoutGrantIs403(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st, v := newOBStore("running"), &fakeSubjectVerifier{}
			o := goodOpts()
			o.grant = nil // a key resolved, the tenant is on the context, the key holds no grant
			got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, o))
			if got.rec.Code != http.StatusForbidden || v.calls != 0 || r.calls(st) != 0 {
				t.Errorf("status %d, verifier calls %d, store writes %d; want 403, 0, 0", got.rec.Code, v.calls, r.calls(st))
			}
		})
	}
}

// A grant with no tenant cannot happen through the middleware; the handler fails closed rather than ask an
// empty tenant's allowlist.
func TestOnBehalfGrantWithoutTenantIs403(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st, v := newOBStore("running"), &fakeSubjectVerifier{}
			o := goodOpts()
			o.tenant = false
			got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, o))
			if got.rec.Code != http.StatusForbidden || v.calls != 0 || r.calls(st) != 0 {
				t.Errorf("status %d, verifier calls %d, store writes %d; want 403, 0, 0", got.rec.Code, v.calls, r.calls(st))
			}
		})
	}
}

// A store that cannot record a caller must answer 501 and never fall back to the plain path, which would
// deliver the request as the service key and drop the verified subject.
func TestOnBehalfStoreWithoutCallerRecordingIs501(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			ms := &mockStore{getWorkflowByIDFn: func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
				return &engine.WorkflowInstance{ID: id, Status: "running", TenantID: obTenant.String()}, nil
			}}
			v := &fakeSubjectVerifier{}
			got := serveCallerRequest(obServer(ms, ms, v), obRequest(r, goodOpts()))
			if got.rec.Code != http.StatusNotImplemented || v.calls != 0 {
				t.Errorf("status %d, verifier calls %d; want 501 and 0: %s", got.rec.Code, v.calls, got.rec.Body.String())
			}
		})
	}
}

func TestOnBehalfNoVerifierIs501(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st := newOBStore("running")
			got := serveCallerRequest(obServer(st, st.mockStore, nil), obRequest(r, goodOpts()))
			if got.rec.Code != http.StatusNotImplemented || r.calls(st) != 0 {
				t.Errorf("status %d, store writes %d; want 501 and 0: %s", got.rec.Code, r.calls(st), got.rec.Body.String())
			}
		})
	}
}

// Every verifier answer maps to its status, and none of the refusals reaches the store: a bad token never
// proceeds as the key.
func TestOnBehalfVerifierAnswersMapToTheirStatus(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		want       int
		retryAfter string
	}{
		{"RejectedTokenIs401", fmt.Errorf("%w: forged", oauthprovider.ErrSubjectTokenRejected), http.StatusUnauthorized, ""},
		{"EgressDeniedIs401", fmt.Errorf("%w: idp.example", oauthprovider.ErrSubjectTokenEgressDenied), http.StatusUnauthorized, ""},
		{"UnavailableIs501", oauthprovider.ErrSubjectTokenUnavailable, http.StatusNotImplemented, ""},
		{"UnverifiableIs503", fmt.Errorf("%w: idp down", oauthprovider.ErrSubjectTokenUnverifiable), http.StatusServiceUnavailable, ""},
		{"BudgetSpentIs503WithRetryAfter", &oauthprovider.SubjectTokenRetryError{After: 41500 * time.Millisecond}, http.StatusServiceUnavailable, "42"},
		{"AnUnforeseenErrorIs503NotAnAcceptance", errors.New("something else"), http.StatusServiceUnavailable, ""},
	}
	for _, c := range cases {
		for _, r := range obRoutes {
			t.Run(c.name+"/"+r.name, func(t *testing.T) {
				st, v := newOBStore("running"), &fakeSubjectVerifier{err: c.err}
				got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, goodOpts()))
				if got.rec.Code != c.want {
					t.Fatalf("status = %d, want %d: %s", got.rec.Code, c.want, got.rec.Body.String())
				}
				if r.calls(st) != 0 || r.caller(st) != "" {
					t.Errorf("the store was written (%d call(s), caller %q) after a refusal: a bad header proceeded as the service key", r.calls(st), r.caller(st))
				}
				if ra := got.rec.Header().Get("Retry-After"); ra != c.retryAfter {
					t.Errorf("Retry-After = %q, want %q", ra, c.retryAfter)
				}
				body := got.rec.Body.String()
				for _, secret := range []string{obToken, "forged", "idp down", "idp.example"} {
					if strings.Contains(body, secret) {
						t.Errorf("the body %q repeats %q: it must name the class and nothing the IdP or the token said", body, secret)
					}
				}
			})
		}
	}
}

func TestOnBehalfEmptyOrRepeatedHeaderIs401(t *testing.T) {
	for _, r := range obRoutes {
		for name, header := range map[string][]string{
			"empty":      {""},
			"whitespace": {"   "},
			"repeated":   {obToken, obToken},
		} {
			t.Run(r.name+"/"+name, func(t *testing.T) {
				st, v := newOBStore("running"), &fakeSubjectVerifier{result: oauthprovider.VerifiedSubject{Issuer: obIssuer, Subject: "user-1"}}
				o := goodOpts()
				o.header = header
				got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, o))
				if got.rec.Code != http.StatusUnauthorized || v.calls != 0 || r.calls(st) != 0 {
					t.Errorf("status %d, verifier calls %d, store writes %d; want 401, 0, 0", got.rec.Code, v.calls, r.calls(st))
				}
			})
		}
	}
}

// A grant-holding key with NO header proceeds exactly as today: the history records the key and no end user.
func TestOnBehalfGrantKeyWithoutHeaderRecordsTheKeyOnly(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st, v := newOBStore("running"), &fakeSubjectVerifier{}
			o := goodOpts()
			o.header = nil
			got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, o))
			if got.rec.Code != http.StatusAccepted && got.rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", got.rec.Code, got.rec.Body.String())
			}
			if want := `{"sub":"` + obSubject + `"}`; r.caller(st) != want {
				t.Errorf("the store was handed %q, want %q", r.caller(st), want)
			}
			if v.calls != 0 {
				t.Errorf("the verifier was called %d time(s) for a request with no header", v.calls)
			}
		})
	}
}

func TestOnBehalfNoGrantNoHeaderUnchanged(t *testing.T) {
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st, v := newOBStore("running"), &fakeSubjectVerifier{}
			o := obOpts{tenant: true}
			got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, o))
			if got.rec.Code != http.StatusAccepted && got.rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", got.rec.Code, got.rec.Body.String())
			}
			if want := `{"sub":"` + obSubject + `"}`; r.caller(st) != want {
				t.Errorf("the store was handed %q, want %q", r.caller(st), want)
			}
		})
	}
}

// A verified subject is what the store records, and the verifier is asked with the REQUESTING tenant and the
// grant's own values.
func TestOnBehalfVerifiedSubjectIsRecorded(t *testing.T) {
	want := `{"sub":"` + obSubject + `","obo":{"iss":"` + obIssuer + `","sub":"user-1"}}`
	for _, r := range obRoutes {
		t.Run(r.name, func(t *testing.T) {
			st := newOBStore("running")
			v := &fakeSubjectVerifier{result: oauthprovider.VerifiedSubject{Issuer: obIssuer, Subject: "user-1"}}
			got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, goodOpts()))
			if got.rec.Code != http.StatusAccepted && got.rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", got.rec.Code, got.rec.Body.String())
			}
			if r.caller(st) != want {
				t.Errorf("the store was handed %q, want %q", r.caller(st), want)
			}
			if v.calls != 1 || v.gotToken != obToken {
				t.Errorf("verifier calls %d, token %q", v.calls, v.gotToken)
			}
			if g := v.gotGrant; g.Tenant != obTenant.String() || g.Issuer != obIssuer || g.Audience != "client-app" || g.MaxAge != 15*time.Minute {
				t.Errorf("the verifier was handed %+v", g)
			}
			if v.gotAllow == nil {
				t.Error("the verifier was handed no egress check")
			}
			// The audit row records what it recorded before: the join ids, and nothing a token said.
			note := decodeNote(t, got.metadata)
			if r.name == "update" {
				if len(note) != 1 || note["update_request_id"] != "req-1" {
					t.Errorf("the audit note = %v, want exactly update_request_id", note)
				}
			} else if len(note) != 2 || note["signal_id"] != float64(7) || note["delivered_to"] != "wf-a" {
				t.Errorf("the audit note = %v, want exactly signal_id and delivered_to", note)
			}
			for _, leaked := range []string{"user-1", obIssuer, obToken} {
				if strings.Contains(got.metadata, leaked) {
					t.Errorf("the audit row carries %q: a verified claim stays off the plaintext audit row", leaked)
				}
			}
		})
	}
}

// The update route's header check runs BEFORE its terminal-workflow 409, so the state of a workflow is not
// disclosed to a caller whose subject was not verified. Its twin, with no header, is unchanged.
func TestOnBehalfBadHeaderOnATerminalWorkflowIs401NotThe409(t *testing.T) {
	r := obRoutes[0]
	st := newOBStore("done")
	v := &fakeSubjectVerifier{err: oauthprovider.ErrSubjectTokenRejected}
	got := serveCallerRequest(obServer(st, st.mockStore, v), obRequest(r, goodOpts()))
	if got.rec.Code != http.StatusUnauthorized || strings.Contains(got.rec.Body.String(), "workflow_terminal") {
		t.Fatalf("a bad header on a terminal workflow answered %d %s; want 401 and no workflow state", got.rec.Code, got.rec.Body.String())
	}
	// The twin: the same request without the header is the cleat#4551 409, byte for byte.
	o := goodOpts()
	o.header = nil
	got = serveCallerRequest(obServer(newOBStore("done"), st.mockStore, v), obRequest(r, o))
	var body map[string]string
	if err := json.Unmarshal(got.rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the 409 body: %v: %s", err, got.rec.Body.String())
	}
	wantErr := "workflow is done and cannot accept updates; it has no future segment to deliver one in"
	if got.rec.Code != 409 || body["detail"] != "workflow_terminal" || body["error"] != wantErr || body["status"] != "done" || len(body) != 3 {
		t.Errorf("without the header: %d %s; want the unchanged 409 workflow_terminal", got.rec.Code, got.rec.Body.String())
	}
}

// The nested obo document survives the history route byte for byte, and a secret-named key INSIDE it is
// redacted: the known positive that says the document is classified as egress data and not skipped.
func TestOnBehalfDocumentSurvivesTheHistoryRouteByteForByte(t *testing.T) {
	doc := onBehalfCallerDocument(obSubject, oauthprovider.VerifiedSubject{Issuer: obIssuer, Subject: "user-1"})
	secretDoc := `{"sub":"x","obo":{"iss":"i","sub":"s","client_secret":"abc"}}`
	if doc == "" || engine.Redact(secretDoc) == secretDoc {
		t.Fatalf("control: doc %q, Redact left %s unchanged", doc, secretDoc)
	}
	ms := &mockStore{
		getWorkflowByIDFn:   callerRunningRun,
		countEventHistoryFn: func(context.Context, string) (int, error) { return 2, nil },
		loadEventHistoryPaginatedFn: func(context.Context, string, int, int) ([]engine.EventRecord, error) {
			return []engine.EventRecord{
				{Step: 1, EventType: engine.EventTypeUpdateReceived, UpdateHandlerName: "bump", Caller: doc},
				{Step: 2, EventType: engine.EventTypeSignalReceived, SignalName: "approve", Caller: secretDoc},
			}, nil
		},
	}
	api := callerServer(ms, ms)
	rec := httptest.NewRecorder()
	api.handleWorkflows(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-a/history", nil))
	var events []struct {
		Caller string `json:"caller"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil || len(events) != 2 {
		t.Fatalf("history body: %v: %s", err, rec.Body.String())
	}
	if events[0].Caller != doc {
		t.Errorf("event 1's caller = %q, want byte for byte %q", events[0].Caller, doc)
	}
	if !strings.Contains(events[1].Caller, "[REDACTED]") || strings.Contains(events[1].Caller, `"abc"`) {
		t.Errorf("event 2's caller = %q: a secret inside obo was not redacted", events[1].Caller)
	}
}

func TestOnBehalfCallerDocument(t *testing.T) {
	v := oauthprovider.VerifiedSubject{Issuer: obIssuer, Subject: "user-1"}
	want := `{"sub":"` + obSubject + `","obo":{"iss":"` + obIssuer + `","sub":"user-1"}}`
	if got := onBehalfCallerDocument(obSubject, v); got != want {
		t.Errorf("document = %q, want %q", got, want)
	}
	// The same guard as engine.Caller.Document: empty or NUL records no caller.
	for name, args := range map[string][3]string{
		"empty subject": {"", obIssuer, "u"}, "empty issuer": {obSubject, "", "u"}, "empty sub": {obSubject, obIssuer, ""},
		"NUL subject": {"key:\x00", obIssuer, "u"}, "NUL issuer": {obSubject, "https://a\x00", "u"}, "NUL sub": {obSubject, obIssuer, "u\x00"},
	} {
		if got := onBehalfCallerDocument(args[0], oauthprovider.VerifiedSubject{Issuer: args[1], Subject: args[2]}); got != "" {
			t.Errorf("%s: document = %q, want \"\"", name, got)
		}
	}
	// It must agree with engine.Caller.Document on the flat part, so the two writers cannot drift on escaping.
	flat := engine.Caller{Subject: `key:"<&>`}.Document()
	nested := onBehalfCallerDocument(`key:"<&>`, v)
	var a, b struct{ Sub string }
	if json.Unmarshal([]byte(flat), &a) != nil || json.Unmarshal([]byte(nested), &b) != nil || a.Sub != b.Sub {
		t.Errorf("the flat part differs: %q vs %q", flat, nested)
	}
	if !strings.HasPrefix(nested, strings.TrimSuffix(flat, "}")+",") {
		t.Errorf("the nested document does not extend the flat one byte for byte: %q vs %q", nested, flat)
	}
}

func TestSubjectTokenVerifierFrom(t *testing.T) {
	healthy := &plugin.LoadedPlugin{Plugin: oauthprovider.New(), Healthy: true}
	unhealthy := &plugin.LoadedPlugin{Plugin: oauthprovider.New(), Healthy: false}
	if subjectTokenVerifierFrom(nil) != nil {
		t.Error("no plugins produced a verifier")
	}
	if subjectTokenVerifierFrom([]*plugin.LoadedPlugin{nil, unhealthy}) != nil {
		t.Error("an unhealthy plugin produced a verifier")
	}
	if subjectTokenVerifierFrom([]*plugin.LoadedPlugin{unhealthy, healthy}) == nil {
		t.Error("a healthy oauth-provider plugin produced no verifier")
	}
}
