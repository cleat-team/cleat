package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/tenantctx"
	"github.com/google/uuid"
)

// fakeGrants answers the grant question without a database.
//
// onCall is test 6's fails-if-consulted arm: a path that must not consult the
// store fails loudly if it does, rather than reporting a counter that reads
// zero both when nothing read the store and when the store was never wired in.
type fakeGrants struct {
	allowed map[string]bool // "tenant\x00service"
	err     error
	calls   int
	onCall  func()
}

func (f *fakeGrants) Granted(_ context.Context, tenant, service string) (bool, error) {
	f.calls++
	if f.onCall != nil {
		f.onCall()
	}
	if f.err != nil {
		return false, f.err
	}
	return f.allowed[tenant+"\x00"+service], nil
}

// otherTenantCtx is a second tenant, so the refusals below have a
// known-positive on the SAME worker and service: a refusal that also refused
// the granted tenant would be a broken fixture, not a grant decision.
func otherTenantCtx() context.Context {
	return tenantctx.With(context.Background(),
		uuid.MustParse("22222222-2222-2222-2222-222222222222"))
}

func errCode(t *testing.T, err error) engine.ErrorCode {
	t.Helper()
	var ce *engine.CleatError
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is not a *engine.CleatError, so it carries no retry classification", err)
	}
	return ce.Code
}

// fakeGrantServer is a counting httptest server that answers 200.
func fakeGrantServer(t *testing.T) *countingServer {
	return newCountingServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
}

// fileDecl builds the declaration a services file with grants: required
// produces, pointed at a test server. loopback: true is S2b's exemption; it is
// what makes the known-positive below a test of the GRANT rather than of the
// egress floor.
func fileDecl(base string, grants string) serviceDecl {
	return serviceDecl{base: base, grants: grants, loopback: true}
}

// TestAServiceFileEntryRequiresAGrantAndALegacyEntryDoesNot is the separating
// test for the default options (cleat#4515 S4, design rows 4 and 5).
//
// A file entry saying grants: required is default-deny; the SAME service
// declared through --service-endpoints stays open. Each refusal asserts the
// counting server saw ZERO requests, and each has a known-positive that arrives.
func TestAServiceFileEntryRequiresAGrantAndALegacyEntryDoesNot(t *testing.T) {
	srv := fakeGrantServer(t)
	store := &fakeGrants{allowed: map[string]bool{}}

	c := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants:    store,
	}
	_, err := c.Call(tenantCtx(), "svc", "op", "{}")
	if err == nil {
		t.Fatal("an ungranted tenant's call to a grants: required service succeeded")
	}
	if errCode(t, err) != engine.ErrPermanent {
		t.Errorf("the refusal is not permanent: %v", err)
	}
	if !strings.Contains(err.Error(), "not granted") {
		t.Errorf("the refusal does not say the tenant is not granted: %v", err)
	}
	if got := srv.count(); got != 0 {
		t.Fatalf("the refused call sent %d request(s); a refusal must dial nothing", got)
	}

	// Known-positive (the MODE, not the fixture): the same URL declared through
	// the legacy flag stays open and the same store grants nothing. It arrives.
	legacy, err := parseServiceEndpoints("svc=" + srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	callsBefore := store.calls
	cLegacy := &dbServiceCaller{
		serviceEndpoints: legacy,
		serviceGrants:    store,
		egress:           allowLoopbackForTest(),
	}
	if _, err := cLegacy.Call(tenantCtx(), "svc", "op", "{}"); err != nil {
		t.Fatalf("a legacy --service-endpoints entry was refused by the grant check: %v", err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("the legacy known-positive sent %d requests; want 1", got)
	}
	if store.calls != callsBefore {
		t.Errorf("an open legacy entry consulted the grant store; calls went %d -> %d", callsBefore, store.calls)
	}

	// Cross-tenant known-positive: one required entry and one store, tenant A
	// granted and tenant B not. A arrives, B is refused, and the count stays 1.
	aGranted := &fakeGrants{allowed: map[string]bool{
		tenantCtxTenant() + "\x00svc": true,
	}}
	cCross := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants:    aGranted,
	}
	if _, err := cCross.Call(tenantCtx(), "svc", "op", "{}"); err != nil {
		t.Fatalf("the granted tenant was refused on the required service: %v", err)
	}
	if got := srv.count(); got != 2 {
		t.Fatalf("the granted tenant's call did not arrive (count %d, want 2)", got)
	}
	_, err = cCross.Call(otherTenantCtx(), "svc", "op", "{}")
	if err == nil || !strings.Contains(err.Error(), "not granted") {
		t.Fatalf("the ungranted tenant's call was not refused: %v", err)
	}
	if got := srv.count(); got != 2 {
		t.Fatalf("the ungranted tenant's call sent a request (count %d, want 2)", got)
	}
}

func tenantCtxTenant() string {
	tid, _ := tenantctx.From(tenantCtx())
	return tid.String()
}

// TestATenantlessCallToARequiredServiceIsRefused: a context with no tenant
// cannot satisfy a per-tenant grant, and guessing a default tenant would be the
// worse answer. Refused permanently, before any request.
func TestATenantlessCallToARequiredServiceIsRefused(t *testing.T) {
	srv := fakeGrantServer(t)
	c := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants:    &fakeGrants{allowed: map[string]bool{}},
	}
	_, err := c.Call(context.Background(), "svc", "op", "{}")
	if err == nil {
		t.Fatal("a tenantless call to a grants: required service succeeded")
	}
	if errCode(t, err) != engine.ErrPermanent {
		t.Errorf("the tenantless refusal is not permanent: %v", err)
	}
	if !strings.Contains(err.Error(), "no tenant") {
		t.Errorf("the refusal does not say there is no tenant: %v", err)
	}
	if got := srv.count(); got != 0 {
		t.Fatalf("the tenantless call sent %d request(s)", got)
	}

	// Known-positive: the same caller and service with a tenant AND a grant.
	granted := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants: &fakeGrants{allowed: map[string]bool{
			tenantCtxTenant() + "\x00svc": true,
		}},
	}
	if _, err := granted.Call(tenantCtx(), "svc", "op", "{}"); err != nil {
		t.Fatalf("the same call with a tenant and a grant was refused: %v", err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("the tenant known-positive sent %d requests; want 1", got)
	}
}

// TestAGrantReadFailureIsTransientAndNamesTheRead: an outage is not a grant
// decision. It must be retryable, and the message must name the read so an
// operator can tell it from a refusal.
func TestAGrantReadFailureIsTransientAndNamesTheRead(t *testing.T) {
	srv := fakeGrantServer(t)
	c := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants:    &fakeGrants{err: errors.New("connection refused")},
	}
	_, err := c.Call(tenantCtx(), "svc", "op", "{}")
	if err == nil {
		t.Fatal("a grant-read failure was reported as a decision")
	}
	if errCode(t, err) != engine.ErrTransient {
		t.Errorf("a grant-read failure is not transient: %v", err)
	}
	if !strings.Contains(err.Error(), "reading the tenant's service grants") {
		t.Errorf("the error does not name the read: %v", err)
	}
	if got := srv.count(); got != 0 {
		t.Fatalf("a call that could not read the grants sent %d request(s)", got)
	}

	// Known-positive: the same required entry and the same URL with a store
	// that answers. Without it a required entry silently read as open would
	// also "pass" this test for the wrong reason.
	ok := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants: &fakeGrants{allowed: map[string]bool{
			tenantCtxTenant() + "\x00svc": true,
		}},
	}
	if _, err := ok.Call(tenantCtx(), "svc", "op", "{}"); err != nil {
		t.Fatalf("the known-positive with a working store was refused: %v", err)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("the working-store known-positive sent %d requests; want 1", got)
	}
}

// TestARevokedGrantMakesTheReplayCannotSay: a revoke between the first attempt
// and the replay must not re-send the request under the original key. The call
// stays ambiguous until the operator re-grants or resolves it.
func TestARevokedGrantMakesTheReplayCannotSay(t *testing.T) {
	srv := fakeGrantServer(t)
	c := &dbServiceCaller{
		serviceEndpoints:  map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants:     &fakeGrants{allowed: map[string]bool{}},
		idempotencyKeyOps: map[string]bool{"svc.op": true},
	}
	_, outcome, err := c.ReplayUnderOriginalKey(tenantCtx(), "svc", "op", "{}", "key-1")
	if err == nil {
		t.Fatal("a replay under a revoked grant succeeded")
	}
	if outcome != engine.IdempotencyReplayCannotSay {
		t.Errorf("outcome = %v; want IdempotencyReplayCannotSay", outcome)
	}
	if !strings.Contains(err.Error(), "not granted") {
		t.Errorf("the replay refusal does not say the tenant is not granted: %v", err)
	}
	if got := srv.count(); got != 0 {
		t.Fatalf("the refused replay sent %d request(s)", got)
	}

	// Known-positive: the same replay with the grant in place arrives.
	granted := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants: &fakeGrants{allowed: map[string]bool{
			tenantCtxTenant() + "\x00svc": true,
		}},
		idempotencyKeyOps: map[string]bool{"svc.op": true},
	}
	_, outcome, err = granted.ReplayUnderOriginalKey(tenantCtx(), "svc", "op", "{}", "key-1")
	if err != nil {
		t.Fatalf("the granted replay was refused: %v", err)
	}
	if outcome != engine.IdempotencyReplayResolved {
		t.Errorf("outcome = %v; want IdempotencyReplayResolved", outcome)
	}
	if got := srv.count(); got != 1 {
		t.Fatalf("the granted replay sent %d requests; want 1", got)
	}
}

// TestARefusedServiceCallResolvesNoSecret: the grant check runs BEFORE
// resolveSecrets, so a refused call reads no secret and dials nothing.
//
// nilDBSecretStore fails on ANY attempted resolution, which is stronger than a
// read counter: a counter reports zero both when nothing read the store and
// when the store was never wired in, whereas "the error is the grant refusal,
// not ErrNoSecretDB" is a positive proof no resolution was attempted.
func TestARefusedServiceCallResolvesNoSecret(t *testing.T) {
	srv := fakeGrantServer(t)
	c := &dbServiceCaller{
		serviceEndpoints: map[string]serviceDecl{"svc": fileDecl(srv.URL, serviceGrantsRequired)},
		serviceGrants:    &fakeGrants{allowed: map[string]bool{}},
		secrets:          nilDBSecretStore(t),
	}
	_, err := c.Call(tenantCtx(), "svc", "op", `{"k":"${secret:token}"}`)
	if err == nil {
		t.Fatal("a refused call carrying a secret reference succeeded")
	}
	if !strings.Contains(err.Error(), "not granted") {
		t.Fatalf("the error is not the grant refusal, so a secret may have been resolved first: %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the error mentions the secret store: the grant check ran after resolveSecrets: %v", err)
	}
	if got := srv.count(); got != 0 {
		t.Fatalf("the refused call sent %d request(s)", got)
	}
}
