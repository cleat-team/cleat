package oauthprovider

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/golang-jwt/jwt/v5"
)

// cleat#4514 S3, docs/design/attested-actor.md row 13: each case here is a KNOWN POSITIVE -- a token or a grant
// that must be refused -- and each runs beside a positive control (the same token, unmodified, verifies in the
// same environment), so a refusal measures the thing named and not a broken fixture.

func TestSubjectTokenVerifiesAGoodToken(t *testing.T) {
	e := newSubjectEnv(t)
	got, err := e.verify("tenant-a", e.token(nil), bothHosts())
	if err != nil {
		t.Fatalf("a good token was refused: %v", err)
	}
	if got.Issuer != testIssuer || got.Subject != "user-1" {
		t.Errorf("verified = %+v", got)
	}
	if e.idp.discovery() != 1 || e.idp.jwks() != 1 {
		t.Errorf("requests: discovery %d, jwks %d; want 1 and 1", e.idp.discovery(), e.idp.jwks())
	}
}

func TestSubjectTokenKnownPositivesAreRefused(t *testing.T) {
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	notAKey := "not-a-key"
	cases := []struct {
		name   string
		over   func(e *subjectEnv) map[string]any
		opts   *signOpts
		grant  func(*SubjectTokenGrant)
		advice time.Duration // advance the verifier's clock before verifying
		reason string        // a substring of the error: it was refused for THIS reason
	}{
		{name: "ForgedSignatureIsRefused", opts: &signOpts{key: otherKey}, reason: "signature"},
		{name: "WrongIssuerIsRefused", over: lit(map[string]any{"iss": "https://evil.test"}), reason: "issuer is not the grant's"},
		{name: "IssuerWithAnotherPathIsRefused", over: lit(map[string]any{"iss": testIssuer + "/x"}), reason: "issuer is not the grant's"},
		{name: "GrantWithoutIssuerIsRefused", grant: func(g *SubjectTokenGrant) { g.Issuer = "" }, reason: "grant is incomplete"},
		{name: "GrantWithoutAudienceIsRefused", grant: func(g *SubjectTokenGrant) { g.Audience = "" }, reason: "grant is incomplete"},
		{name: "WrongAudienceIsRefused", over: lit(map[string]any{"aud": "another-app-of-the-tenant"}), reason: "audience"},
		{name: "ExpiredTokenIsRefused", over: func(e *subjectEnv) map[string]any {
			return map[string]any{"exp": e.clock.Now().Add(-time.Hour).Unix(), "iat": e.clock.Now().Add(-2 * time.Hour).Unix()}
		}, reason: "expired"},
		{name: "IatOlderThanMaxAgeIsRefused", over: func(e *subjectEnv) map[string]any {
			return map[string]any{"iat": e.clock.Now().Add(-time.Hour).Unix()}
		}, reason: "older than the grant allows"},
		{name: "WithoutIatIsRefused", over: lit(map[string]any{"iat": nil}), reason: "no iat"},
		{name: "WithoutExpIsRefused", over: lit(map[string]any{"exp": nil}), reason: "exp"},
		{name: "AlgNoneIsRefused", opts: &signOpts{method: jwt.SigningMethodNone, key: jwt.UnsafeAllowNoneSignatureType}, reason: "signing method"},
		{name: "HMACSignedWithThePublicKeyIsRefused", opts: &signOpts{method: jwt.SigningMethodHS256, key: []byte("anything")}, reason: "signing method"},
		{name: "OverlongSubIsRefused", over: lit(map[string]any{"sub": strings.Repeat("a", 256)}), reason: "sub"},
		{name: "NewlineInSubIsRefused", over: lit(map[string]any{"sub": "a\nb"}), reason: "sub"},
		{name: "NonASCIISubIsRefused", over: lit(map[string]any{"sub": "café"}), reason: "sub"},
		{name: "EmptySubIsRefused", over: lit(map[string]any{"sub": ""}), reason: "sub"},
		{name: "UnknownKidAfterAFreshFetchIsRefused", opts: &signOpts{kid: &notAKey}, advice: subjectTokenRefetchInterval, reason: "kid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newSubjectEnv(t)
			// The positive control, in the same environment: it also warms the cache, so the refusal below
			// is answered from it and not from a fetch that happened to fail.
			if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
				t.Fatalf("positive control refused: %v", err)
			}
			var over map[string]any
			if c.over != nil {
				over = c.over(e)
			}
			tok := e.tokenWith(over, c.opts)
			g := e.grant("tenant-a")
			if c.grant != nil {
				c.grant(&g)
			}
			if c.advice > 0 {
				e.clock.advance(c.advice)
			}
			_, err := e.p.VerifySubjectToken(testCtx(t), tok, g, bothHosts().fn)
			if !errors.Is(err, ErrSubjectTokenRejected) {
				t.Fatalf("err = %v, want ErrSubjectTokenRejected", err)
			}
			if !strings.Contains(err.Error(), c.reason) {
				t.Errorf("refused for the wrong reason: %v (want it to mention %q)", err, c.reason)
			}
			// A refusal of a token never costs the IdP another request: the cache answered it. The one case
			// that is a fetch is the one whose kid is absent from the cache.
			wantJWKS := int64(1)
			if c.name == "UnknownKidAfterAFreshFetchIsRefused" {
				wantJWKS = 2
			}
			if e.idp.discovery() != 1 || e.idp.jwks() != wantJWKS {
				t.Errorf("requests: discovery %d, jwks %d; want 1 and %d", e.idp.discovery(), e.idp.jwks(), wantJWKS)
			}
		})
	}
}

// lit is a claim override that does not depend on the clock.
func lit(m map[string]any) func(*subjectEnv) map[string]any {
	return func(*subjectEnv) map[string]any { return m }
}

// The verifier's clock, not the wall clock, decides expiry: the same clock as the budget and the age check.
func TestSubjectTokenExpiryIsJudgedOnTheCachesClock(t *testing.T) {
	e := newSubjectEnv(t)
	tok := e.token(map[string]any{"exp": e.clock.Now().Add(time.Minute).Unix()})
	if _, err := e.verify("tenant-a", tok, bothHosts()); err != nil {
		t.Fatalf("a token inside its lifetime was refused: %v", err)
	}
	e.clock.advance(2 * time.Minute) // past exp + the 30 s skew; the wall clock has barely moved
	_, err := e.verify("tenant-a", tok, bothHosts())
	if !errors.Is(err, ErrSubjectTokenRejected) || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("after the clock moved past exp, err = %v, want a rejection saying expired", err)
	}
	if e.idp.jwks() != 1 {
		t.Errorf("an expired token fetched keys: jwks = %d", e.idp.jwks())
	}
}

func TestSubjectTokenSkewIsSmallAndFixed(t *testing.T) {
	e := newSubjectEnv(t)
	now := e.clock.Now()
	// 20 s past exp is inside the 30 s skew; 40 s past is outside it.
	if _, err := e.verify("tenant-a", e.token(map[string]any{"exp": now.Add(-20 * time.Second).Unix()}), bothHosts()); err != nil {
		t.Errorf("a token 20 s past exp was refused: %v", err)
	}
	if _, err := e.verify("tenant-a", e.token(map[string]any{"exp": now.Add(-40 * time.Second).Unix()}), bothHosts()); !errors.Is(err, ErrSubjectTokenRejected) {
		t.Errorf("a token 40 s past exp: err = %v, want a rejection", err)
	}
	// An iat in the future beyond the skew is refused too.
	if _, err := e.verify("tenant-a", e.token(map[string]any{"iat": now.Add(5 * time.Minute).Unix()}), bothHosts()); !errors.Is(err, ErrSubjectTokenRejected) {
		t.Errorf("a token issued 5 minutes in the future: err = %v, want a rejection", err)
	}
}

func TestSubjectTokenWithNoKidVerifiesAgainstTheWholeSetAndNeverFetchesForIt(t *testing.T) {
	e := newSubjectEnv(t)
	empty := ""
	if _, err := e.verify("tenant-a", e.tokenWith(nil, &signOpts{kid: &empty}), bothHosts()); err != nil {
		t.Fatalf("a token with no kid was refused: %v", err)
	}
	// Warm now; a second no-kid token (even a forged one) is answered from the cache.
	otherKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	for i := 0; i < 5; i++ {
		_, err := e.verify("tenant-a", e.tokenWith(nil, &signOpts{kid: &empty, key: otherKey}), bothHosts())
		if !errors.Is(err, ErrSubjectTokenRejected) {
			t.Fatalf("a forged no-kid token: err = %v", err)
		}
	}
	if e.idp.jwks() != 1 {
		t.Errorf("no-kid tokens fetched keys: jwks = %d, want 1", e.idp.jwks())
	}
}

func TestSubjectTokenRotatedKeyVerifies(t *testing.T) {
	e := newSubjectEnv(t)
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatal(err)
	}
	if e.idp.jwks() != 1 {
		t.Fatalf("jwks = %d, want 1", e.idp.jwks())
	}
	e.idp.rotate("kid-2")
	e.clock.advance(subjectTokenRefetchInterval + time.Second) // inside discoveryTTL, past the interval
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatalf("a token under the rotated-in key was refused: %v", err)
	}
	if e.idp.jwks() != 2 {
		t.Errorf("jwks = %d after the rotation, want exactly 2", e.idp.jwks())
	}
}

// D17: the grant's issuer and the token's are compared after the trailing slash is trimmed. jwt.WithIssuer
// compares exactly and would refuse an IdP whose iss ends in "/".
func TestSubjectTokenTrailingSlashIssuerVerifies(t *testing.T) {
	e := newSubjectEnv(t)
	e.idp.set(func(f *subjectIDP) { f.issuerSlash = true })
	got, err := e.verify("tenant-a", e.token(map[string]any{"iss": testIssuer + "/"}), bothHosts())
	if err != nil {
		t.Fatalf("a token whose iss ends in a slash was refused: %v", err)
	}
	if got.Issuer != testIssuer {
		t.Errorf("issuer = %q, want the normalised %q", got.Issuer, testIssuer)
	}
}

func TestSubjectTokenOffPostgresIsUnavailable(t *testing.T) {
	e := newSubjectEnv(t)
	e.p.dialect = plugin.DialectMySQL
	_, err := e.verify("tenant-a", e.token(nil), bothHosts())
	if !errors.Is(err, ErrSubjectTokenUnavailable) {
		t.Fatalf("err = %v, want ErrSubjectTokenUnavailable", err)
	}
	if e.idp.requests("idp.test")+e.idp.requests("jwks.test") != 0 {
		t.Error("an unavailable verifier made a request")
	}
	// The same plugin on PostgreSQL verifies the same token: the 501 is the dialect and nothing else.
	e.p.dialect = plugin.DialectPostgres
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatalf("on postgres: %v", err)
	}
	// And a nil allowlist function is unavailable, not a panic.
	if _, err := e.p.VerifySubjectToken(testCtx(t), e.token(nil), e.grant("tenant-a"), nil); !errors.Is(err, ErrSubjectTokenUnavailable) {
		t.Errorf("nil allowHost: err = %v", err)
	}
}

func TestSubjectTokenMalformedAndOversizedTokensAreRefused(t *testing.T) {
	e := newSubjectEnv(t)
	for name, tok := range map[string]string{
		"empty":     "",
		"garbage":   "not-a-jwt",
		"oversized": strings.Repeat("a", maxSubjectTokenLen+1),
	} {
		_, err := e.verify("tenant-a", tok, bothHosts())
		if !errors.Is(err, ErrSubjectTokenRejected) {
			t.Errorf("%s: err = %v, want ErrSubjectTokenRejected", name, err)
		}
	}
	if e.idp.requests("idp.test")+e.idp.requests("jwks.test") != 0 {
		t.Error("a malformed token caused a request")
	}
}

// ---- the refetch bound ----

// An expired token, with a known kid, is answered from the cache: N of them cause no request beyond the one
// that warmed it. validateIDToken's refetch-on-any-error policy would make every one a JWKS fetch.
func TestSubjectTokenExpiredTokensCauseNoFetch(t *testing.T) {
	e := newSubjectEnv(t)
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatal(err)
	}
	if e.idp.jwks() != 1 {
		t.Fatalf("warm-up: jwks = %d", e.idp.jwks())
	}
	expired := e.token(map[string]any{"exp": e.clock.Now().Add(-time.Hour).Unix(), "iat": e.clock.Now().Add(-2 * time.Hour).Unix()})
	for i := 0; i < 20; i++ {
		if _, err := e.verify("tenant-a", expired, bothHosts()); !errors.Is(err, ErrSubjectTokenRejected) {
			t.Fatalf("expired token %d: err = %v", i, err)
		}
	}
	if got := e.idp.jwks(); got != 1 {
		t.Errorf("jwks = %d after 20 expired tokens, want exactly 1", got)
	}
	if got := e.idp.discovery(); got != 1 {
		t.Errorf("discovery = %d after 20 expired tokens, want exactly 1", got)
	}
}

// An unknown kid refetches, at most once per interval per (tenant, issuer); the rest are told to retry.
func TestSubjectTokenUnknownKidFetchesOncePerInterval(t *testing.T) {
	e := newSubjectEnv(t)
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatal(err)
	}
	unknown := "not-in-the-set"
	tok := e.tokenWith(nil, &signOpts{kid: &unknown})

	e.clock.advance(subjectTokenRefetchInterval)
	var rejectedN, retryN int
	for i := 0; i < 20; i++ {
		_, err := e.verify("tenant-a", tok, bothHosts())
		var retry *SubjectTokenRetryError
		switch {
		case errors.As(err, &retry):
			retryN++
			if retry.After <= 0 || !errors.Is(err, ErrSubjectTokenUnverifiable) {
				t.Errorf("retry error = %+v / %v", retry, err)
			}
		case errors.Is(err, ErrSubjectTokenRejected):
			rejectedN++
		default:
			t.Fatalf("unknown-kid token %d: err = %v", i, err)
		}
	}
	if got := e.idp.jwks(); got != 2 {
		t.Errorf("jwks = %d after one interval of unknown-kid tokens, want exactly 2", got)
	}
	// The first fetched, and its kid was still unknown against the fresh set: 401. The other 19 were told to
	// retry (503) and made no request.
	if rejectedN != 1 || retryN != 19 {
		t.Errorf("answers: %d rejected, %d retry; want 1 and 19", rejectedN, retryN)
	}
	// Without moving the clock, the same tokens make no more calls.
	for i := 0; i < 20; i++ {
		_, _ = e.verify("tenant-a", tok, bothHosts())
	}
	if got := e.idp.jwks(); got != 2 {
		t.Errorf("jwks = %d with the clock unmoved, want exactly 2", got)
	}
	// One more interval, one more token: exactly one more.
	e.clock.advance(subjectTokenRefetchInterval)
	_, _ = e.verify("tenant-a", tok, bothHosts())
	if got := e.idp.jwks(); got != 3 {
		t.Errorf("jwks = %d after a second interval, want exactly 3", got)
	}
}

// A cache entry older than discoveryTTL counts as absent (D6): a key the IdP removed does not verify forever.
func TestSubjectTokenAnEntryOlderThanTheTTLIsRefetched(t *testing.T) {
	e := newSubjectEnv(t)
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatal(err)
	}
	e.clock.advance(discoveryTTL + time.Second)
	if _, err := e.verify("tenant-a", e.token(nil), bothHosts()); err != nil {
		t.Fatal(err)
	}
	if e.idp.discovery() != 2 || e.idp.jwks() != 2 {
		t.Errorf("after the TTL: discovery %d, jwks %d; want 2 and 2", e.idp.discovery(), e.idp.jwks())
	}
}
