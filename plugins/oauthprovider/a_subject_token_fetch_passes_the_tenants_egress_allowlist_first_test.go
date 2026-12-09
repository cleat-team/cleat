package oauthprovider

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// cleat#4514 S3, the re-cut's requirement. The grant's issuer is chosen by whoever mints a key, and the
// discovery document it names chooses the JWKS URL, so neither host is operator-chosen. The verifier asks the
// REQUESTING tenant's egress allowlist about each host BEFORE it starts a request for it. "Not permitted" is
// 401, starts no request, and spends no refetch budget; only a SUCCESSFUL fetch fills the shared cache; and the
// budget is per (tenant, issuer). Every request counter below is the fake IdP's own, per hostname.

func TestSubjectTokenUnallowlistedIssuerStartsNoFetch(t *testing.T) {
	e := newSubjectEnv(t)
	a := allowing("jwks.test") // the JWKS host is allowed; the ISSUER host is not
	_, err := e.verify("tenant-a", e.token(nil), a)
	if !errors.Is(err, ErrSubjectTokenEgressDenied) {
		t.Fatalf("err = %v, want ErrSubjectTokenEgressDenied", err)
	}
	for _, h := range []string{"idp.test", "jwks.test", "elsewhere.test"} {
		if n := e.idp.requests(h); n != 0 {
			t.Errorf("%d request(s) reached %s for a tenant that may not reach the issuer", n, h)
		}
	}
	if e.entry(testIssuer) != nil {
		t.Error("the shared cache was touched by a refused request")
	}
	if r := e.fetchRecord("tenant-a", testIssuer); r != nil {
		t.Error("a budget record was reserved by a refused request")
	}
}

// The measure of "consumes no budget": the same tenant and the SAME issuer is refused, then allowlisted, and
// succeeds on the very next call with no clock advance. The budget is per (tenant, issuer), so a second call
// naming any other issuer would fetch regardless and prove nothing. Mutant M7 (reserve before the issuer
// pre-check) answers a retry on the second call.
func TestSubjectTokenRefusalConsumesNoBudget(t *testing.T) {
	e := newSubjectEnv(t)
	a := allowing() // nothing allowed yet
	if _, err := e.verify("tenant-a", e.token(nil), a); !errors.Is(err, ErrSubjectTokenEgressDenied) {
		t.Fatalf("first call: err = %v, want ErrSubjectTokenEgressDenied", err)
	}
	a.allow("idp.test")
	a.allow("jwks.test")
	if _, err := e.verify("tenant-a", e.token(nil), a); err != nil {
		t.Fatalf("the very next call, now allowlisted: %v", err)
	}
	if e.idp.discovery() != 1 || e.idp.jwks() != 1 {
		t.Errorf("discovery %d, jwks %d; want exactly 1 and 1", e.idp.discovery(), e.idp.jwks())
	}
}

// The cold JWKS-host case (D7). The JWKS host is learnable only from the discovery document, so request 1
// makes ONE discovery request and spends the budget; the document is cached on its own; request 2, inside the
// interval, is refused from the cached document with no request and no new reservation.
func TestSubjectTokenUnallowlistedJWKSHostIsRefusedFromTheCachedDocument(t *testing.T) {
	e := newSubjectEnv(t)
	a := allowing("idp.test") // the tenant allows the issuer host and refuses the JWKS host
	if _, err := e.verify("tenant-a", e.token(nil), a); !errors.Is(err, ErrSubjectTokenEgressDenied) {
		t.Fatalf("request 1: err = %v, want ErrSubjectTokenEgressDenied", err)
	}
	if e.idp.discovery() != 1 || e.idp.requests("jwks.test") != 0 {
		t.Fatalf("request 1: discovery %d, jwks.test %d; want 1 and 0", e.idp.discovery(), e.idp.requests("jwks.test"))
	}
	ent := e.entry(testIssuer)
	if ent == nil || ent.byKid != nil {
		t.Fatalf("after request 1 the entry is %+v; want the document cached with no keys", ent)
	}
	rec1 := e.fetchRecord("tenant-a", testIssuer)
	if rec1 == nil {
		t.Fatal("request 1 spent no budget; the one discovery request is the documented cost")
	}
	askedJWKS := a.times("jwks.test")

	if _, err := e.verify("tenant-a", e.token(nil), a); !errors.Is(err, ErrSubjectTokenEgressDenied) {
		t.Fatalf("request 2: err = %v, want ErrSubjectTokenEgressDenied (not a 503)", err)
	}
	if e.idp.discovery() != 1 || e.idp.requests("jwks.test") != 0 {
		t.Errorf("request 2 made requests: discovery %d, jwks.test %d", e.idp.discovery(), e.idp.requests("jwks.test"))
	}
	if rec2 := e.fetchRecord("tenant-a", testIssuer); rec2 != rec1 || rec2.startedAt != rec1.startedAt {
		t.Error("request 2 reserved a new budget record")
	}
	if a.times("jwks.test") <= askedJWKS {
		t.Error("request 2 did not ask the allowlist about the JWKS host: it was answered from somewhere else")
	}
}

// A warm cache does not waive the tenant's own allowlist. One token, valid for the grant, is presented by four
// tenants; D is the positive control that proves the token is otherwise good.
func TestSubjectTokenWarmCacheStillAsksTheTenantsAllowlist(t *testing.T) {
	e := newSubjectEnv(t)
	tok := e.token(nil)
	if _, err := e.verify("tenant-a", tok, bothHosts()); err != nil {
		t.Fatalf("tenant A warming the cache: %v", err)
	}
	baseDisc, baseJWKS := e.idp.discovery(), e.idp.jwks()

	b := allowing("idp.test") // allows the issuer host, refuses the JWKS host
	if _, err := e.verify("tenant-b", tok, b); !errors.Is(err, ErrSubjectTokenEgressDenied) {
		t.Errorf("tenant B: err = %v, want ErrSubjectTokenEgressDenied", err)
	}
	if b.times("jwks.test") == 0 {
		t.Error("tenant B's allowlist was never asked about the JWKS host")
	}
	c := allowing("jwks.test") // refuses the issuer host, allows the JWKS host
	if _, err := e.verify("tenant-c", tok, c); !errors.Is(err, ErrSubjectTokenEgressDenied) {
		t.Errorf("tenant C: err = %v, want ErrSubjectTokenEgressDenied", err)
	}
	if c.times("idp.test") == 0 {
		t.Error("tenant C's allowlist was never asked about the issuer host: the issuer check is only on the fetch path")
	}
	for _, tenant := range []string{"tenant-b", "tenant-c"} {
		if r := e.fetchRecord(tenant, testIssuer); r != nil {
			t.Errorf("%s has a budget record after a refusal", tenant)
		}
	}
	// The positive control, last, so it cannot warm anything B or C read.
	got, err := e.verify("tenant-d", tok, bothHosts())
	if err != nil || got.Subject != "user-1" {
		t.Fatalf("tenant D (allows both hosts) refused the same token: %v", err)
	}
	if e.idp.discovery() != baseDisc || e.idp.jwks() != baseJWKS {
		t.Errorf("requests moved after the cache was warm: discovery %d->%d, jwks %d->%d",
			baseDisc, e.idp.discovery(), baseJWKS, e.idp.jwks())
	}
}

func TestSubjectTokenOnlyASuccessfulFetchFillsTheCache(t *testing.T) {
	t.Run("a JWKS that answers 500", func(t *testing.T) {
		e := newSubjectEnv(t)
		e.idp.set(func(f *subjectIDP) { f.jwksStatus = 500 })
		if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); !errors.Is(err, ErrSubjectTokenUnverifiable) {
			t.Fatalf("err = %v, want ErrSubjectTokenUnverifiable", err)
		}
		if ent := e.entry(testIssuer); ent == nil || ent.byKid != nil || len(ent.all.Keys) != 0 {
			t.Errorf("a failed fetch filled the cache: %+v", ent)
		}
		e.idp.set(func(f *subjectIDP) { f.jwksStatus = 0 })
		e.clock.advance(subjectTokenRefetchInterval)
		if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
			t.Fatalf("after the interval, with the IdP healthy: %v", err)
		}
		if ent := e.entry(testIssuer); ent == nil || ent.byKid == nil {
			t.Error("a successful fetch did not fill the cache")
		}
	})
	t.Run("a JWKS with no usable key", func(t *testing.T) {
		e := newSubjectEnv(t)
		e.idp.set(func(f *subjectIDP) { f.jwksOctOnly = true })
		if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); !errors.Is(err, ErrSubjectTokenUnverifiable) {
			t.Fatalf("err = %v, want ErrSubjectTokenUnverifiable", err)
		}
		if ent := e.entry(testIssuer); ent == nil || ent.byKid != nil {
			t.Errorf("a JWKS with no usable key was cached as a success: %+v", ent)
		}
		e.idp.set(func(f *subjectIDP) { f.jwksOctOnly = false })
		e.clock.advance(subjectTokenRefetchInterval)
		if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
			t.Fatalf("after the interval: %v", err)
		}
	})
}

// The budget is per (tenant, issuer): tenant A spending its own does not stop tenant B's first fetch.
func TestSubjectTokenFetchBudgetIsPerTenant(t *testing.T) {
	e := newSubjectEnv(t)
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatal(err)
	}
	unknown := "unknown-kid"
	tok := e.tokenWith(nil, &signOpts{kid: &unknown})
	var retry *SubjectTokenRetryError
	if _, err := e.verify("tenant-a", tok, bothHosts()); !errors.As(err, &retry) {
		t.Fatalf("tenant A, budget spent by its warm-up: err = %v, want a retry answer", err)
	}
	before := e.idp.jwks()
	if _, err := e.verify("tenant-b", tok, bothHosts()); !errors.Is(err, ErrSubjectTokenRejected) {
		t.Fatalf("tenant B's first unknown-kid request: err = %v, want a 401 after its own fetch", err)
	}
	if got := e.idp.jwks(); got != before+1 {
		t.Errorf("jwks %d -> %d; tenant B's first request must fetch exactly once", before, got)
	}
}

// The fetch-state cap is per tenant: tenant A reaching its cap is refused, and tenant B still fetches.
func TestSubjectTokenFetchStateCapIsPerTenant(t *testing.T) {
	e := newSubjectEnv(t)
	e.p.cache().perTenantCap = 3
	e.idp.set(func(f *subjectIDP) { f.discStatus = 404 }) // each fetch fails fast; it still reserves its record
	for _, path := range []string{"/a1", "/a2", "/a3"} {
		g := e.grant("tenant-a")
		g.Issuer = testIssuer + path
		if _, err := e.p.VerifySubjectToken(testCtx(t), e.token(nil), g, bothHosts().fn); !errors.Is(err, ErrSubjectTokenUnverifiable) {
			t.Fatalf("%s: err = %v", path, err)
		}
	}
	disc := e.idp.discovery()
	g := e.grant("tenant-a")
	g.Issuer = testIssuer + "/a4"
	var retry *SubjectTokenRetryError
	if _, err := e.p.VerifySubjectToken(testCtx(t), e.token(nil), g, bothHosts().fn); !errors.As(err, &retry) {
		t.Fatalf("tenant A over its cap: err = %v, want a retry answer", err)
	}
	if e.idp.discovery() != disc {
		t.Error("a request over the cap made a discovery request")
	}
	gb := e.grant("tenant-b")
	gb.Issuer = testIssuer + "/b1"
	if _, err := e.p.VerifySubjectToken(testCtx(t), e.token(nil), gb, bothHosts().fn); !errors.Is(err, ErrSubjectTokenUnverifiable) || errors.As(err, &retry) {
		t.Fatalf("tenant B: err = %v, want its own failed fetch and not A's cap", err)
	}
	if e.idp.discovery() != disc+1 {
		t.Errorf("discovery %d -> %d; tenant B's first request must still fetch", disc, e.idp.discovery())
	}
}

// A budget record whose interval has passed is dropped, and the count with it: a tenant is not locked out
// for good by records that never expire. Exactly at the boundary is expired.
func TestSubjectTokenFetchRecordsExpireAtTheInterval(t *testing.T) {
	e := newSubjectEnv(t)
	e.p.cache().perTenantCap = 1
	e.idp.set(func(f *subjectIDP) { f.discStatus = 404 })
	g := e.grant("tenant-a")
	g.Issuer = testIssuer + "/a1"
	if _, err := e.p.VerifySubjectToken(testCtx(t), e.token(nil), g, bothHosts().fn); !errors.Is(err, ErrSubjectTokenUnverifiable) {
		t.Fatal(err)
	}
	g2 := g
	g2.Issuer = testIssuer + "/a2"
	var retry *SubjectTokenRetryError
	if _, err := e.p.VerifySubjectToken(testCtx(t), e.token(nil), g2, bothHosts().fn); !errors.As(err, &retry) {
		t.Fatalf("at the cap: err = %v", err)
	}
	e.clock.advance(subjectTokenRefetchInterval) // exactly one interval
	before := e.idp.discovery()
	if _, err := e.p.VerifySubjectToken(testCtx(t), e.token(nil), g, bothHosts().fn); !errors.Is(err, ErrSubjectTokenUnverifiable) || errors.As(err, &retry) {
		t.Fatalf("the same issuer at exactly one interval: err = %v, want a fresh fetch", err)
	}
	if e.idp.discovery() != before+1 {
		t.Errorf("discovery %d -> %d; the record should have expired exactly at the interval", before, e.idp.discovery())
	}
	c := e.p.cache()
	c.mu.Lock()
	n, per := len(c.subjectFetches), c.subjectPerTenant["tenant-a"]
	c.mu.Unlock()
	if n != per {
		t.Errorf("fetch records %d but tenant count %d: the count leaked", n, per)
	}
}

// A redirect is refused on both fetches, so a host no pre-check asked about is never reached.
func TestSubjectTokenRedirectIsNotFollowed(t *testing.T) {
	t.Run("discovery redirects", func(t *testing.T) {
		e := newSubjectEnv(t)
		e.idp.set(func(f *subjectIDP) { f.discRedir = true })
		if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); !errors.Is(err, ErrSubjectTokenUnverifiable) {
			t.Fatalf("err = %v, want ErrSubjectTokenUnverifiable", err)
		}
		if n := e.idp.requests("elsewhere.test"); n != 0 {
			t.Errorf("%d request(s) reached the redirect target", n)
		}
		if e.entry(testIssuer) != nil {
			t.Error("a redirected discovery cached something")
		}
	})
	t.Run("JWKS redirects", func(t *testing.T) {
		e := newSubjectEnv(t)
		e.idp.set(func(f *subjectIDP) { f.jwksRedir = true })
		if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); !errors.Is(err, ErrSubjectTokenUnverifiable) {
			t.Fatalf("err = %v, want ErrSubjectTokenUnverifiable", err)
		}
		if n := e.idp.requests("elsewhere.test"); n != 0 {
			t.Errorf("%d request(s) reached the redirect target", n)
		}
		if ent := e.entry(testIssuer); ent == nil || ent.byKid != nil {
			t.Errorf("a redirected JWKS cached keys: %+v", ent)
		}
	})
}

// A login's refreshKeys replaces entries[issuer] wholesale after any failed parse. The verifier keeps its own
// state, so a login on the same IdP does not wipe it.
func TestSubjectTokenLoginRefreshDoesNotResetTheVerifierCache(t *testing.T) {
	e := newSubjectEnv(t)
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatal(err)
	}
	if e.idp.jwks() != 1 {
		t.Fatalf("jwks = %d", e.idp.jwks())
	}
	if _, err := e.p.refreshKeys(testCtx(t), testIssuer); err != nil { // the login path
		t.Fatalf("login refreshKeys: %v", err)
	}
	if e.idp.jwks() != 2 {
		t.Fatalf("jwks = %d after the login refresh, want 2", e.idp.jwks())
	}
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatalf("verifying after a login refresh: %v", err)
	}
	if e.idp.jwks() != 2 {
		t.Errorf("jwks = %d: the login refresh wiped the verifier's keys", e.idp.jwks())
	}
}

func TestSubjectTokenAllowlistReadErrorIs503(t *testing.T) {
	e := newSubjectEnv(t)
	a := bothHosts()
	a.err = errors.New("store down")
	if _, err := e.verify("tenant-a", e.token(nil), a); !errors.Is(err, ErrSubjectTokenUnverifiable) || errors.Is(err, ErrSubjectTokenEgressDenied) {
		t.Fatalf("err = %v, want Unverifiable and not EgressDenied", err)
	}
	if n := e.idp.requests("idp.test") + e.idp.requests("jwks.test"); n != 0 {
		t.Errorf("%d request(s) after an allowlist read error", n)
	}
}

// ---- concurrency ----

// waitFor polls a condition for up to five seconds and fails with what it was waiting for.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// Concurrent cold requests from one tenant share the in-flight fetch: one discovery, one JWKS, and every
// request is answered with the keys it brought back, not with a 503.
func TestSubjectTokenConcurrentColdRequestsShareOneFetch(t *testing.T) {
	e := newSubjectEnv(t)
	release := make(chan struct{})
	e.idp.set(func(f *subjectIDP) { f.jwksBlock = release })
	tok := e.token(nil)

	type result struct {
		sub VerifiedSubject
		err error
	}
	results := make(chan result, 8)
	run := func() {
		sub, err := e.verify("tenant-a", tok, bothHosts())
		results <- result{sub, err}
	}
	go run()
	waitFor(t, "the first request's JWKS fetch to reach the IdP", func() bool { return e.idp.jwks() == 1 })
	for i := 0; i < 7; i++ {
		go run()
	}
	c := e.p.cache()
	waitFor(t, "the other 7 requests to park on the in-flight fetch", func() bool { return c.subjectWaiters.Load() == 7 })
	close(release)
	for i := 0; i < 8; i++ {
		select {
		case r := <-results:
			if r.err != nil || r.sub.Subject != "user-1" {
				t.Errorf("request %d: %+v, %v", i, r.sub, r.err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for the requests to return")
		}
	}
	if e.idp.discovery() != 1 || e.idp.jwks() != 1 {
		t.Errorf("discovery %d, jwks %d; want exactly 1 and 1", e.idp.discovery(), e.idp.jwks())
	}
	if n := c.subjectWaiters.Load(); n != 0 {
		t.Errorf("%d waiters left parked", n)
	}
}

// The request that started the fetch hanging up must not cancel the fetch the others share.
func TestSubjectTokenFirstRequestHangingUpDoesNotCancelTheSharedFetch(t *testing.T) {
	e := newSubjectEnv(t)
	release := make(chan struct{})
	e.idp.set(func(f *subjectIDP) { f.jwksBlock = release })
	tok := e.token(nil)

	ctx1, cancel1 := context.WithCancel(testCtx(t))
	first := make(chan error, 1)
	go func() {
		_, err := e.p.VerifySubjectToken(ctx1, tok, e.grant("tenant-a"), bothHosts().fn)
		first <- err
	}()
	waitFor(t, "the first request's JWKS fetch to reach the IdP", func() bool { return e.idp.jwks() == 1 })

	var wg sync.WaitGroup
	errs := make([]error, 7)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.verify("tenant-a", tok, bothHosts())
		}()
	}
	c := e.p.cache()
	waitFor(t, "the 7 waiters to park", func() bool { return c.subjectWaiters.Load() == 7 })
	cancel1() // the client that started the fetch hangs up while JWKS is blocked
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("waiter %d: %v", i, err)
		}
	}
	select {
	case <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("the first request never returned")
	}
	if e.idp.jwks() != 1 {
		t.Errorf("jwks = %d, want exactly 1", e.idp.jwks())
	}
	if ent := e.entry(testIssuer); ent == nil || ent.byKid == nil {
		t.Error("the shared fetch did not fill the cache after the first client hung up")
	}
}

// A waiter whose own context is cancelled gives up with Unverifiable; the shared fetch carries on.
func TestSubjectTokenAWaiterThatHangsUpAnswersUnverifiable(t *testing.T) {
	e := newSubjectEnv(t)
	release := make(chan struct{})
	e.idp.set(func(f *subjectIDP) { f.jwksBlock = release })
	tok := e.token(nil)
	first := make(chan error, 1)
	go func() {
		_, err := e.verify("tenant-a", tok, bothHosts())
		first <- err
	}()
	waitFor(t, "the first request's JWKS fetch to reach the IdP", func() bool { return e.idp.jwks() == 1 })

	ctx, cancel := context.WithCancel(testCtx(t))
	waiter := make(chan error, 1)
	go func() {
		_, err := e.p.VerifySubjectToken(ctx, tok, e.grant("tenant-a"), bothHosts().fn)
		waiter <- err
	}()
	waitFor(t, "the waiter to park", func() bool { return e.p.cache().subjectWaiters.Load() == 1 })
	cancel()
	select {
	case err := <-waiter:
		if !errors.Is(err, ErrSubjectTokenUnverifiable) || !errors.Is(err, context.Canceled) {
			t.Errorf("waiter err = %v, want Unverifiable wrapping context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancelled waiter never returned")
	}
	close(release)
	if err := <-first; err != nil {
		t.Errorf("the request that owned the fetch: %v", err)
	}
}

// Keys attach only to the document they came from: if the entry names another jwks_uri when the fetch ends,
// the keys are discarded.
func TestSubjectTokenKeysAttachOnlyToTheDocumentTheyCameFrom(t *testing.T) {
	e := newSubjectEnv(t)
	release := make(chan struct{})
	e.idp.set(func(f *subjectIDP) { f.jwksBlock = release })
	done := make(chan error, 1)
	go func() {
		_, err := e.verify("tenant-a", e.token(nil), bothHosts())
		done <- err
	}()
	waitFor(t, "the JWKS fetch to reach the IdP", func() bool { return e.idp.jwks() == 1 })
	c := e.p.cache()
	c.mu.Lock()
	c.subjectIssuers[testIssuer] = &subjectIssuerEntry{jwksURI: "https://jwks2.test/keys", jwksHost: "jwks2.test", docAt: c.now()}
	c.mu.Unlock()
	close(release)
	if err := <-done; !errors.Is(err, ErrSubjectTokenUnverifiable) {
		t.Fatalf("err = %v, want ErrSubjectTokenUnverifiable", err)
	}
	if ent := e.entry(testIssuer); ent == nil || ent.jwksURI != "https://jwks2.test/keys" || ent.byKid != nil {
		t.Errorf("the entry after the fetch = %+v; the keys must not attach to a document naming another host", ent)
	}
}

// If the entry was evicted while the keys were being fetched, the keys have no document to attach to: 503.
func TestSubjectTokenAnEntryEvictedDuringTheFetchIs503(t *testing.T) {
	e := newSubjectEnv(t)
	release := make(chan struct{})
	e.idp.set(func(f *subjectIDP) { f.jwksBlock = release })
	done := make(chan error, 1)
	go func() {
		_, err := e.verify("tenant-a", e.token(nil), bothHosts())
		done <- err
	}()
	waitFor(t, "the JWKS fetch to reach the IdP", func() bool { return e.idp.jwks() == 1 })
	c := e.p.cache()
	c.mu.Lock()
	delete(c.subjectIssuers, testIssuer)
	c.mu.Unlock()
	close(release)
	if err := <-done; !errors.Is(err, ErrSubjectTokenUnverifiable) {
		t.Fatalf("err = %v, want ErrSubjectTokenUnverifiable", err)
	}
}

// The issuer cache evicts and never refuses: with a cap of 2, a third issuer verifies and the oldest goes.
func TestSubjectTokenIssuerCacheEvictsAndNeverRefuses(t *testing.T) {
	e := newSubjectEnv(t)
	e.p.cache().issuerCap = 2
	for i, path := range []string{"/i1", "/i2", "/i3"} {
		g := e.grant(fmt.Sprintf("tenant-%d", i)) // a tenant each, so no budget is shared
		g.Issuer = testIssuer + path
		tok := e.token(map[string]any{"iss": testIssuer + path})
		if _, err := e.p.VerifySubjectToken(testCtx(t), tok, g, bothHosts().fn); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		e.clock.advance(time.Second)
	}
	c := e.p.cache()
	c.mu.Lock()
	n := len(c.subjectIssuers)
	_, oldest := c.subjectIssuers[testIssuer+"/i1"]
	c.mu.Unlock()
	if n != 2 || oldest {
		t.Errorf("issuer cache holds %d entries, oldest still present = %v; want 2 and false", n, oldest)
	}
}
