package oauthprovider

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/golang-jwt/jwt/v5"
)

// The fixture for the subject-token verifier (cleat#4514 S3). It is NOT newFakeIDP/pluginFor, for two
// reasons: pluginFor leaves dialect empty, so every verifier call would answer Unavailable, and
// fakeIDP.jwksCalls is a plain int that races under -race in the concurrent test.
//
// One TLS server answers for three HOSTNAMES. The client dials the server's address whatever host the URL
// names, and verifies the certificate against the name httptest issues it for, so `idp.test`, `jwks.test`
// and `elsewhere.test` are three different hosts to an allowlist and three different counters here.

const (
	testIssuer   = "https://idp.test"
	testAudience = "client-app"
)

type subjectIDP struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client

	mu          sync.Mutex
	hits        map[string]*atomic.Int64 // "host path"
	key         *rsa.PrivateKey
	kid         string
	jwksURI     string
	jwksStatus  int  // 0 = 200
	discStatus  int  // 0 = 200
	jwksOctOnly bool // a 200 whose only key is an `oct` key: no usable key
	discRedir   bool
	jwksRedir   bool
	issuerSlash bool          // discovery reports the issuer with a trailing slash
	jwksBlock   chan struct{} // when non-nil, the JWKS handler waits for it to close
	jwksArrived chan struct{} // receives one value per JWKS request that reached the handler
}

func newSubjectIDP(t *testing.T) *subjectIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	f := &subjectIDP{t: t, key: key, kid: "kid-1", jwksURI: "https://jwks.test/keys",
		hits: map[string]*atomic.Int64{}, jwksArrived: make(chan struct{}, 64)}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)

	tr := f.srv.Client().Transport.(*http.Transport).Clone()
	addr := f.srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	tr.TLSClientConfig.ServerName = "example.com" // the httptest certificate's DNS name
	tr.DisableKeepAlives = true
	f.client = &http.Client{Transport: tr, Timeout: 30 * time.Second}
	return f
}

func (f *subjectIDP) counter(host, path string) *atomic.Int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := host + " " + path
	c := f.hits[k]
	if c == nil {
		c = &atomic.Int64{}
		f.hits[k] = c
	}
	return c
}

// requests is the number of requests that reached the server for host, whatever the path.
func (f *subjectIDP) requests(host string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for k, c := range f.hits {
		if strings.HasPrefix(k, host+" ") {
			n += c.Load()
		}
	}
	return n
}

// discovery and jwks count the requests for the discovery document and the JWKS, on any host.
func (f *subjectIDP) discovery() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for k, c := range f.hits {
		if strings.HasSuffix(k, "/.well-known/openid-configuration") {
			n += c.Load()
		}
	}
	return n
}

func (f *subjectIDP) jwks() int64 { return f.counter("jwks.test", "/keys").Load() }

func (f *subjectIDP) serve(w http.ResponseWriter, r *http.Request) {
	f.counter(r.Host, r.URL.Path).Add(1)
	f.mu.Lock()
	key, kid, jwksURI := f.key, f.kid, f.jwksURI
	jwksStatus, discStatus, oct := f.jwksStatus, f.discStatus, f.jwksOctOnly
	discRedir, jwksRedir, slash := f.discRedir, f.jwksRedir, f.issuerSlash
	block := f.jwksBlock
	f.mu.Unlock()

	switch {
	case strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration"):
		if discRedir {
			http.Redirect(w, r, "https://elsewhere.test/x", http.StatusFound)
			return
		}
		if discStatus != 0 {
			http.Error(w, "no", discStatus)
			return
		}
		prefix := strings.TrimSuffix(r.URL.Path, "/.well-known/openid-configuration")
		iss := testIssuer + prefix
		if slash {
			iss += "/"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": iss, "jwks_uri": jwksURI,
			"authorization_endpoint": testIssuer + "/authorize", "token_endpoint": testIssuer + "/token"})
	case r.URL.Path == "/keys" || r.URL.Path == "/keys2":
		select {
		case f.jwksArrived <- struct{}{}:
		default:
		}
		if block != nil {
			select {
			case <-block:
			case <-r.Context().Done():
				return
			}
		}
		if jwksRedir {
			http.Redirect(w, r, "https://elsewhere.test/x", http.StatusFound)
			return
		}
		if jwksStatus != 0 {
			http.Error(w, "no", jwksStatus)
			return
		}
		if oct {
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "oct", "kid": "sym", "k": "c2VjcmV0"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{jwkFor(&key.PublicKey, kid)}})
	default:
		http.NotFound(w, r)
	}
}

func (f *subjectIDP) set(fn func(*subjectIDP)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// rotate makes the IdP sign with a new key and publish only it.
func (f *subjectIDP) rotate(kid string) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		f.t.Fatalf("generate key: %v", err)
	}
	f.set(func(f *subjectIDP) { f.key, f.kid = key, kid })
}

// A fakeClock is the verifier's clock (oidcCache.now), moved by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// subjectEnv is one verifier under test: a plugin on the fake IdP's client, with a clock of its own.
type subjectEnv struct {
	t     *testing.T
	idp   *subjectIDP
	p     *Plugin
	clock *fakeClock
}

func newSubjectEnv(t *testing.T) *subjectEnv {
	t.Helper()
	idp := newSubjectIDP(t)
	p := &Plugin{
		logger:     slog.New(slog.NewTextHandler(io_Discard{}, nil)),
		httpClient: idp.client,
		dialect:    plugin.DialectPostgres,
	}
	clock := &fakeClock{t: time.Now()}
	p.cache().now = clock.Now
	return &subjectEnv{t: t, idp: idp, p: p, clock: clock}
}

// testCtx is the context EVERY verifier test uses: bounded, so a hang fails with the test's message and
// not the package's timeout.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func (e *subjectEnv) grant(tenant string) SubjectTokenGrant {
	return SubjectTokenGrant{Tenant: tenant, Issuer: testIssuer, Audience: testAudience, MaxAge: 15 * time.Minute}
}

// token signs a token the way the IdP would. over replaces or removes (nil) claims.
func (e *subjectEnv) token(over map[string]any) string {
	return e.tokenWith(over, nil)
}

type signOpts struct {
	method jwt.SigningMethod
	key    any
	kid    *string // nil keeps the IdP's current kid; pointer to "" omits it
}

func (e *subjectEnv) tokenWith(over map[string]any, o *signOpts) string {
	e.t.Helper()
	now := e.clock.Now()
	claims := jwt.MapClaims{"iss": testIssuer, "aud": testAudience, "sub": "user-1",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
	for k, v := range over {
		if v == nil {
			delete(claims, k)
		} else {
			claims[k] = v
		}
	}
	e.idp.mu.Lock()
	key, kid := e.idp.key, e.idp.kid
	e.idp.mu.Unlock()
	method := jwt.SigningMethod(jwt.SigningMethodRS256)
	var signKey any = key
	if o != nil {
		if o.method != nil {
			method = o.method
		}
		if o.key != nil {
			signKey = o.key
		}
		if o.kid != nil {
			kid = *o.kid
		}
	}
	tok := jwt.NewWithClaims(method, claims)
	if kid != "" {
		tok.Header["kid"] = kid
	}
	s, err := tok.SignedString(signKey)
	if err != nil {
		e.t.Fatalf("sign: %v", err)
	}
	return s
}

// allowFake is a tenant's egress allowlist as the verifier sees it, recording what it was asked.
type allowFake struct {
	mu      sync.Mutex
	allowed map[string]bool
	asked   []string
	err     error
}

func allowing(hosts ...string) *allowFake {
	a := &allowFake{allowed: map[string]bool{}}
	for _, h := range hosts {
		a.allowed[h] = true
	}
	return a
}

func (a *allowFake) fn(_ context.Context, host string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, host)
	if a.err != nil {
		return false, a.err
	}
	return a.allowed[host], nil
}

func (a *allowFake) times(host string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, h := range a.asked {
		if h == host {
			n++
		}
	}
	return n
}

func (a *allowFake) allow(host string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.allowed[host] = true
}

func bothHosts() *allowFake { return allowing("idp.test", "jwks.test") }

// verify runs one verification for tenant against the default grant.
func (e *subjectEnv) verify(tenant, tok string, a *allowFake) (VerifiedSubject, error) {
	return e.p.VerifySubjectToken(testCtx(e.t), tok, e.grant(tenant), a.fn)
}

// entry returns the verifier's cache entry for an issuer (nil if none), read under the cache's lock.
func (e *subjectEnv) entry(iss string) *subjectIssuerEntry {
	c := e.p.cache()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subjectIssuers[iss]
}

// fetchRecord returns a tenant's budget record for an issuer, or nil.
func (e *subjectEnv) fetchRecord(tenant, iss string) *subjectFetch {
	c := e.p.cache()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subjectFetches[subjectFetchKey{tenant: tenant, issuer: iss}]
}
