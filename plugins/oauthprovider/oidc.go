// OIDC discovery and ID-token validation for the generic `oidc` provider.
//
// cleat#1582, implementing docs/enterprise-identity-decision.md: cleat speaks
// OIDC and the customer terminates SAML. A SAML proxy presents itself as an
// OIDC provider, so "support any IdP" and "support SAML" are one mechanism.
//
// WHO IS AUTHORITATIVE FOR IDENTITY. The userinfo endpoint is, here as for the
// three named providers -- that path already works and is what the callback
// has always used. The ID token is validated IN ADDITION, whenever the IdP
// returns one, and a token that fails validation is a hard failure rather than
// a fallback to userinfo. The reasoning is the decision document's own: a
// permissive validator is an authentication bypass, which is the failure class
// the decision avoids by not writing SAML. A validator that can be skipped on
// error is exactly that permissive validator.
//
// EVERY FETCH HERE GOES THROUGH p.httpClient, whose Transport is the egress
// guard (cleat#1565, a hard prerequisite of this feature rather than an
// adjacent nicety). The issuer URL is tenant-supplied and cleat fetches it,
// which is textbook SSRF: without the guard a tenant could point it at
// link-local and have the worker fetch cloud credentials.
package oauthprovider

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/golang-jwt/jwt/v5"
)

// discoveryTTL is how long a discovery document and its JWKS are reused.
//
// Short enough that an IdP rotating a signing key recovers without a restart,
// long enough that a login is not two extra round trips. Key rotation is also
// handled directly: an unknown `kid` forces a refetch before the token is
// rejected, so a rotation mid-TTL costs one fetch rather than an outage.
const discoveryTTL = 5 * time.Minute

// maxDiscoveryBody caps what is read from an issuer. A discovery document is a
// small JSON object; a tenant-supplied URL is not trusted to be one.
const maxDiscoveryBody = 1 << 20

// discoveryDoc is the subset of the OpenID Provider Metadata this plugin uses.
type discoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type cachedDiscovery struct {
	doc       *discoveryDoc
	keys      *jwt.VerificationKeySet
	fetchedAt time.Time
}

// oidcCache memoises discovery documents and JWKS by issuer URL.
type oidcCache struct {
	mu      sync.Mutex
	entries map[string]*cachedDiscovery
	now     func() time.Time // overridable in tests

	// The subject-token verifier's OWN state (cleat#4514 S3; see VerifySubjectToken). The login path above
	// never reads or writes these: a login's refreshKeys replaces entries[issuer] wholesale after ANY failed
	// parse, so a key index kept there would be wiped by one tenant's failing login on a shared IdP. The
	// three maps are allocated lazily under mu by the verifier, so newOIDCCache is unchanged.
	subjectIssuers   map[string]*subjectIssuerEntry    // by normaliseIssuer(issuer); replaced, never mutated in place
	subjectFetches   map[subjectFetchKey]*subjectFetch // the refetch budget and the in-flight fetch, per (tenant, issuer)
	subjectPerTenant map[string]int                    // live subjectFetches entries per tenant
	subjectSweepAt   time.Time                         // the last full sweep of subjectFetches
	// subjectWaiters counts requests parked on an in-flight fetch. Atomic, so a test can read it while
	// verifier goroutines change it.
	subjectWaiters atomic.Int64
	// Zero means the constant; tests set them lower.
	perTenantCap, globalCap, issuerCap int
}

func newOIDCCache() *oidcCache {
	return &oidcCache{entries: map[string]*cachedDiscovery{}, now: time.Now}
}

// normaliseIssuer trims the trailing slash so the configured issuer and the
// value inside the discovery document compare equal when they differ only
// there. OIDC Discovery requires them to match exactly; a trailing slash is
// the one difference that is a formatting artefact rather than a mismatch.
func normaliseIssuer(s string) string {
	return strings.TrimRight(strings.TrimSpace(s), "/")
}

// discoveryURL builds the well-known URL for an issuer.
//
// Per OIDC Discovery the path is APPENDED to the issuer, including any path
// component the issuer already has -- https://idp.example/tenant1 discovers at
// https://idp.example/tenant1/.well-known/openid-configuration, not at the
// host root. Resolving it as a relative reference would silently drop the
// path and discover the wrong provider.
func discoveryURL(issuer string) (string, error) {
	u, err := url.Parse(normaliseIssuer(issuer))
	if err != nil {
		return "", fmt.Errorf("issuer is not a URL: %w", err)
	}
	if u.Scheme != "https" {
		// Not a style rule. The issuer is tenant-supplied and everything this
		// plugin trusts about the IdP arrives over this connection, so plain
		// http would make the whole flow forgeable by anyone on the path.
		return "", fmt.Errorf("issuer must be https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("issuer has no host: %q", issuer)
	}
	return strings.TrimRight(u.String(), "/") + "/.well-known/openid-configuration", nil
}

// discover fetches and caches an issuer's metadata and signing keys.
func (p *Plugin) discover(ctx context.Context, issuer string) (*discoveryDoc, *jwt.VerificationKeySet, error) {
	key := normaliseIssuer(issuer)

	p.cache().mu.Lock()
	if e, ok := p.cache().entries[key]; ok && p.cache().now().Sub(e.fetchedAt) < discoveryTTL {
		p.cache().mu.Unlock()
		return e.doc, e.keys, nil
	}
	p.cache().mu.Unlock()

	doc, keys, err := p.fetchDiscovery(ctx, key)
	if err != nil {
		return nil, nil, err
	}

	p.cache().mu.Lock()
	p.cache().entries[key] = &cachedDiscovery{doc: doc, keys: keys, fetchedAt: p.cache().now()}
	p.cache().mu.Unlock()
	return doc, keys, nil
}

func (p *Plugin) fetchDiscovery(ctx context.Context, issuer string) (*discoveryDoc, *jwt.VerificationKeySet, error) {
	wellKnown, err := discoveryURL(issuer)
	if err != nil {
		return nil, nil, err
	}

	var doc discoveryDoc
	if err := p.getJSON(ctx, wellKnown, &doc); err != nil {
		return nil, nil, fmt.Errorf("discovery: %w", err)
	}

	// The document must claim the issuer we asked about. Without this an IdP
	// -- or anything that can answer for that host -- could hand back metadata
	// pointing token and userinfo at a third party, and the flow would follow
	// it. OIDC Discovery requires the comparison; it is the one check that
	// makes the rest of the document safe to act on.
	if normaliseIssuer(doc.Issuer) != normaliseIssuer(issuer) {
		return nil, nil, fmt.Errorf("discovery document declares issuer %q, want %q", doc.Issuer, issuer)
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
		return nil, nil, fmt.Errorf("discovery document is missing authorization_endpoint or token_endpoint")
	}

	keys := &jwt.VerificationKeySet{}
	if doc.JWKSURI != "" {
		keys, err = p.fetchJWKS(ctx, doc.JWKSURI)
		if err != nil {
			return nil, nil, err
		}
	}
	return &doc, keys, nil
}

// getJSON performs a guarded GET and decodes a bounded JSON body.
func (p *Plugin) getJSON(ctx context.Context, target string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", target, err)
	}
	req.Header.Set("Accept", "application/json")
	plugin.SetTraceparentFromContext(ctx, req)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", target, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s: status %d", target, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDiscoveryBody)).Decode(into); err != nil {
		return fmt.Errorf("decode %s: %w", target, err)
	}
	return nil
}

// fetchJWKS retrieves an issuer's signing keys.
func (p *Plugin) fetchJWKS(ctx context.Context, jwksURI string) (*jwt.VerificationKeySet, error) {
	var raw struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := p.getJSON(ctx, jwksURI, &raw); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}

	set := &jwt.VerificationKeySet{}
	for _, k := range raw.Keys {
		pub, kid, err := parseJWK(k)
		if err != nil {
			// One unusable key is not a reason to reject the others: a set
			// routinely carries key types this plugin does not verify with.
			p.logger.Debug("oauth: skipping unusable JWK", "error", err)
			continue
		}
		set.Keys = append(set.Keys, jwt.VerificationKey(pub))
		_ = kid
	}
	if len(set.Keys) == 0 {
		return nil, fmt.Errorf("jwks: no usable keys at %s", jwksURI)
	}
	return set, nil
}

// parseJWK converts one JSON Web Key into a public key.
//
// RSA and the three NIST EC curves, which is what an OIDC provider signs with
// in practice. Symmetric keys are deliberately absent: an `oct` key in a
// published JWKS would be a shared secret, and accepting HMAC here is how a
// validator becomes an authentication bypass (see validMethods below).
func parseJWK(raw json.RawMessage) (crypto.PublicKey, string, error) {
	var k struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		N   string `json:"n"`
		E   string `json:"e"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}
	if err := json.Unmarshal(raw, &k); err != nil {
		return nil, "", fmt.Errorf("malformed JWK: %w", err)
	}
	// "enc" keys are for encryption, not signatures. Using one to verify would
	// be a category error rather than a weakness, but it is still wrong.
	if k.Use != "" && k.Use != "sig" {
		return nil, k.Kid, fmt.Errorf("JWK use=%q is not a signing key", k.Use)
	}

	switch k.Kty {
	case "RSA":
		n, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, k.Kid, fmt.Errorf("RSA modulus: %w", err)
		}
		e, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, k.Kid, fmt.Errorf("RSA exponent: %w", err)
		}
		if len(e) == 0 || len(e) > 8 {
			return nil, k.Kid, fmt.Errorf("RSA exponent is %d bytes", len(e))
		}
		var exp int
		for _, b := range e {
			exp = exp<<8 | int(b)
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exp}
		// A short modulus is not merely weak, it is forgeable with commodity
		// hardware. Rejecting it here is cheaper than explaining it later.
		if pub.N.BitLen() < 2048 {
			return nil, k.Kid, fmt.Errorf("RSA key is %d bits, want >= 2048", pub.N.BitLen())
		}
		return pub, k.Kid, nil

	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, k.Kid, fmt.Errorf("unsupported EC curve %q", k.Crv)
		}
		x, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, k.Kid, fmt.Errorf("EC x: %w", err)
		}
		y, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, k.Kid, fmt.Errorf("EC y: %w", err)
		}
		// ecdsa.ParseUncompressedPublicKey, not a struct literal plus IsOnCurve: it is the API the standard
		// library names for turning a point into a key (setting X and Y directly is deprecated), it also refuses
		// the point at infinity, and it is what the rest of crypto/ecdsa is tested against (cleat#2300).
		//
		// A coordinate is read as a NUMBER, exactly as before: RFC 7518 wants full-size coordinates, some providers
		// strip the leading zero byte, and a few pad extra ones, so a value that fits the curve is accepted however
		// it is padded. What does not fit is refused before it can be truncated into a different point.
		size := (curve.Params().BitSize + 7) / 8
		xi, yi := new(big.Int).SetBytes(x), new(big.Int).SetBytes(y)
		if xi.BitLen() > size*8 || yi.BitLen() > size*8 {
			return nil, k.Kid, fmt.Errorf("EC point is not on %s: a coordinate is larger than the curve's %d bytes", k.Crv, size)
		}
		point := make([]byte, 1+2*size)
		point[0] = 4 // SEC 1 uncompressed
		xi.FillBytes(point[1 : 1+size])
		yi.FillBytes(point[1+size:])
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return nil, k.Kid, fmt.Errorf("EC point is not on %s: %w", k.Crv, err)
		}
		return pub, k.Kid, nil

	default:
		return nil, k.Kid, fmt.Errorf("unsupported key type %q", k.Kty)
	}
}

// validMethods is an ALLOWLIST of signature algorithms, and it is the single
// most important line in this file.
//
// Without it a token header saying {"alg":"none"} parses as a valid token with
// no signature at all, and {"alg":"HS256"} invites the classic confusion where
// an RSA public key -- which is public -- is used as an HMAC secret, letting
// anyone who can read the JWKS mint tokens. Both are authentication bypasses,
// and both are what "a permissive validator" means in
// docs/enterprise-identity-decision.md.
var validMethods = []string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "PS256", "PS384", "PS512"}

// idTokenClaims is the part of an ID token this plugin reads itself. Issuer,
// audience and expiry are checked by the parser via the options below, not
// here, so that the comparison is the library's rather than a hand-rolled one.
//
// EmailVerified is a verificationFlag rather than a *bool so that the string
// form some issuers emit ("true") reads as verified instead of failing the
// parse, and so that anything unreadable reads as UNVERIFIED -- the direction
// that cannot admit anyone. Subject comes from jwt.RegisteredClaims, which
// already carries `sub`; it is not redeclared here.
type idTokenClaims struct {
	Nonce         string           `json:"nonce"`
	Email         string           `json:"email"`
	EmailVerified verificationFlag `json:"email_verified"`
	jwt.RegisteredClaims
}

// validateIDToken verifies an ID token against the issuer's discovered keys.
//
// Returns an error for every failure. There is deliberately no path that
// downgrades a failed check into a warning: the caller treats any error here
// as a failed login, which is what keeps this from being the permissive
// validator the decision document warns about.
func (p *Plugin) validateIDToken(ctx context.Context, rawToken, issuer, clientID, wantNonce string) (*idTokenClaims, error) {
	doc, keys, err := p.discover(ctx, issuer)
	if err != nil {
		return nil, err
	}
	if doc.JWKSURI == "" || len(keys.Keys) == 0 {
		return nil, fmt.Errorf("issuer %s publishes no signing keys, so its ID token cannot be verified", issuer)
	}

	claims := &idTokenClaims{}
	parse := func(ks *jwt.VerificationKeySet) error {
		_, err := jwt.ParseWithClaims(rawToken, claims,
			func(*jwt.Token) (any, error) { return *ks, nil },
			jwt.WithValidMethods(validMethods),
			jwt.WithIssuer(normaliseIssuer(issuer)),
			jwt.WithAudience(clientID),
			jwt.WithExpirationRequired(),
		)
		return err
	}

	err = parse(keys)
	if err != nil {
		// A rotated signing key is the ordinary reason a known-good issuer
		// stops verifying, and it is indistinguishable here from a forged
		// token. Refetch ONCE and retry: a rotation costs one fetch, and a
		// forgery still fails on the second attempt.
		if fresh, ferr := p.refreshKeys(ctx, issuer); ferr == nil {
			claims = &idTokenClaims{}
			err = parse(fresh)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("ID token verification failed: %w", err)
	}

	// The nonce is the replay check, and it is ours to make: the parser has no
	// opinion about it. It ties this token to the login that started THIS
	// flow, so a token captured from another session cannot be replayed here.
	if wantNonce != "" && claims.Nonce != wantNonce {
		return nil, fmt.Errorf("ID token nonce does not match the one issued for this login")
	}
	return claims, nil
}

// refreshKeys forces a refetch of an issuer's JWKS, bypassing the TTL.
func (p *Plugin) refreshKeys(ctx context.Context, issuer string) (*jwt.VerificationKeySet, error) {
	doc, keys, err := p.fetchDiscovery(ctx, normaliseIssuer(issuer))
	if err != nil {
		return nil, err
	}
	p.cache().mu.Lock()
	p.cache().entries[normaliseIssuer(issuer)] = &cachedDiscovery{doc: doc, keys: keys, fetchedAt: p.cache().now()}
	p.cache().mu.Unlock()
	return keys, nil
}

// ---------------------------------------------------------------------------------------------------------
// The subject-token verifier (cleat#4514 S3, docs/design/attested-actor.md rows 9-14).
//
// A key that carries an act_on_behalf grant may present an end-user token in X-Cleat-Subject-Token. This is
// the function the worker's two handlers call to decide whether that token is real. It sits beside
// validateIDToken and differs from it on purpose:
//
//   - It checks `iat` and applies a small fixed skew, and refuses a token older than the GRANT's maximum.
//   - It refetches the issuer's keys ONLY when the token's `kid` is absent from the cache, at most once per
//     interval per (tenant, issuer). validateIDToken refetches after ANY failed parse, so a stream of
//     expired tokens would turn every request into an outbound fetch. Here an expired token, a wrong
//     audience and a forged signature under a known kid are all answered from the cache.
//   - It asks the REQUESTING TENANT's egress allowlist about each host before anything is fetched. The grant's
//     issuer is chosen by whoever mints a key, and the discovery document it names chooses the JWKS URL, so
//     neither host is operator-chosen the way an OAuth login's issuer is. See docs/operations/egress-policy.md,
//     "Verifying an on-behalf-of token".
//
// The fetch stays tenant-less in what it fills: the key cache is shared across tenants, because an issuer's
// keys are public and the same for everyone, and only a SUCCESSFUL fetch fills it. What is per tenant is the
// permission to ask (the allowlist) and the right to cost the IdP a request (the budget).
// ---------------------------------------------------------------------------------------------------------

const (
	subjectTokenSkew            = 30 * time.Second           // a small fixed skew on exp, nbf and iat; a proposal
	subjectTokenRefetchInterval = time.Minute                // per (tenant, issuer); a proposal
	subjectFetchPerTenantCap    = 4 * auth.MaxLiveTenantKeys // fetch-state entries one tenant may hold at once
	subjectFetchGlobalCap       = 1 << 16                    // a memory backstop only
	subjectIssuerCacheCap       = 4096                       // evicts the oldest; never refuses
	subjectTokenFetchTimeout    = 10 * time.Second           // the detached fetch's own bound
	maxSubjectLen               = 255                        // OIDC Core section 2
	maxSubjectTokenLen          = 16 << 10                   // no real ID token is larger
	subjectSweepEvery           = time.Second                // the full sweep of the fetch state is rate limited
)

// subjectIssuerEntry is what the verifier keeps for one issuer. It is replaced, never changed in place, so a
// reader that took the pointer under the lock may use it after releasing it.
type subjectIssuerEntry struct {
	jwksURI  string // from a validated discovery document
	jwksHost string
	docAt    time.Time
	byKid    map[string]crypto.PublicKey // nil until a JWKS fetch from jwksURI has succeeded
	all      jwt.VerificationKeySet      // the same keys, for a token with no kid
	keysAt   time.Time
}

type subjectFetchKey struct{ tenant, issuer string }

// subjectFetch is one (tenant, issuer) budget record. It stays after its fetch ends, which is what makes it
// a budget: it is dropped only once the interval has passed AND its fetch has finished.
type subjectFetch struct {
	startedAt time.Time
	done      chan struct{} // closed when the fetch that reserved this ends, success or not
}

func (f *subjectFetch) finished() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

// SubjectTokenGrant is what the verifier needs from the key's grant, and who is asking.
type SubjectTokenGrant struct {
	Tenant   string // the requesting tenant; keys the fetch budget
	Issuer   string
	Audience string
	MaxAge   time.Duration
}

// VerifiedSubject is what a token that verified says: the grant's (normalised) issuer and the token's sub.
type VerifiedSubject struct{ Issuer, Subject string }

var (
	// ErrSubjectTokenUnavailable: this worker cannot verify subject tokens (HTTP 501).
	ErrSubjectTokenUnavailable = errors.New("oauth: subject-token verification is unavailable")
	// ErrSubjectTokenRejected: the token, or the grant it was presented under, is not acceptable (401).
	ErrSubjectTokenRejected = errors.New("oauth: subject token rejected")
	// ErrSubjectTokenEgressDenied: a host the verification needed is not on the egress allowlist (401).
	ErrSubjectTokenEgressDenied = errors.New("oauth: a host is not on the egress allowlist")
	// ErrSubjectTokenUnverifiable: the token cannot be verified NOW -- a store or IdP outage, or a spent
	// fetch budget -- which says nothing about the token (503).
	ErrSubjectTokenUnverifiable = errors.New("oauth: subject token cannot be verified now")
)

// SubjectTokenRetryError is an Unverifiable answer caused by the fetch budget, and says how long to wait.
// errors.Is(err, ErrSubjectTokenUnverifiable) holds.
type SubjectTokenRetryError struct{ After time.Duration }

func (e *SubjectTokenRetryError) Error() string {
	return fmt.Sprintf("%s: retry in %s", ErrSubjectTokenUnverifiable, e.After.Round(time.Second))
}

func (e *SubjectTokenRetryError) Unwrap() error { return ErrSubjectTokenUnverifiable }

func unverifiable(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSubjectTokenUnverifiable, fmt.Sprintf(format, args...))
}

func rejected(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSubjectTokenRejected, fmt.Sprintf(format, args...))
}

// refuseRedirect makes a client refuse every redirect. A discovery document and a JWKS have no reason to
// redirect, and a redirect would reach a host no allowlist pre-check asked about.
func refuseRedirect(req *http.Request, _ []*http.Request) error {
	return fmt.Errorf("refusing a redirect to %s", req.URL.Host)
}

// getSubjectJSON is getJSON with the client chosen by the caller, so the verifier can use a copy that
// refuses redirects. It is the trace-guard site for the verifier's outbound calls, and it is written out
// rather than getJSON being changed, which stays as login uses it.
func (p *Plugin) getSubjectJSON(ctx context.Context, c *http.Client, target string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", target, err)
	}
	req.Header.Set("Accept", "application/json")
	plugin.SetTraceparentFromContext(ctx, req)

	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", target, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s: status %d", target, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDiscoveryBody)).Decode(into); err != nil {
		return fmt.Errorf("decode %s: %w", target, err)
	}
	return nil
}

// fetchJWKSKeyed is fetchJWKS that keeps the kid, which fetchJWKS discards. A JWK with an empty kid goes
// into `all` only. A set with NO usable key is an error (fetchJWKS has the same rule): it must not be
// cached as a success, or every request would fail until the TTL.
func (p *Plugin) fetchJWKSKeyed(ctx context.Context, c *http.Client, jwksURI string) (map[string]crypto.PublicKey, jwt.VerificationKeySet, error) {
	var raw struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := p.getSubjectJSON(ctx, c, jwksURI, &raw); err != nil {
		return nil, jwt.VerificationKeySet{}, fmt.Errorf("jwks: %w", err)
	}
	byKid := map[string]crypto.PublicKey{}
	var all jwt.VerificationKeySet
	for _, k := range raw.Keys {
		pub, kid, err := parseJWK(k)
		if err != nil {
			continue // one unusable key is not a reason to reject the others
		}
		all.Keys = append(all.Keys, jwt.VerificationKey(pub))
		if kid != "" {
			if _, dup := byKid[kid]; !dup {
				byKid[kid] = pub
			}
		}
	}
	if len(all.Keys) == 0 {
		return nil, jwt.VerificationKeySet{}, fmt.Errorf("jwks: no usable keys at %s", jwksURI)
	}
	return byKid, all, nil
}

func (e *subjectIssuerEntry) hasKid(kid string) bool {
	if kid == "" {
		return len(e.all.Keys) > 0
	}
	_, ok := e.byKid[kid]
	return ok
}

func (c *oidcCache) perTenantLimit() int {
	if c.perTenantCap > 0 {
		return c.perTenantCap
	}
	return subjectFetchPerTenantCap
}

func (c *oidcCache) globalLimit() int {
	if c.globalCap > 0 {
		return c.globalCap
	}
	return subjectFetchGlobalCap
}

func (c *oidcCache) issuerLimit() int {
	if c.issuerCap > 0 {
		return c.issuerCap
	}
	return subjectIssuerCacheCap
}

// putSubjectIssuer stores an entry, evicting if the cache is full. It never refuses. mu must be held.
func (c *oidcCache) putSubjectIssuer(iss string, e *subjectIssuerEntry, now time.Time) {
	if c.subjectIssuers == nil {
		c.subjectIssuers = map[string]*subjectIssuerEntry{}
	}
	if _, exists := c.subjectIssuers[iss]; !exists && len(c.subjectIssuers) >= c.issuerLimit() {
		var oldestKey string
		var oldest time.Time
		for k, v := range c.subjectIssuers {
			if now.Sub(v.docAt) >= discoveryTTL {
				delete(c.subjectIssuers, k)
				continue
			}
			if oldestKey == "" || v.docAt.Before(oldest) {
				oldestKey, oldest = k, v.docAt
			}
		}
		if len(c.subjectIssuers) >= c.issuerLimit() && oldestKey != "" {
			delete(c.subjectIssuers, oldestKey)
		}
	}
	c.subjectIssuers[iss] = e
}

// dropSubjectFetch removes one budget record. mu must be held.
func (c *oidcCache) dropSubjectFetch(k subjectFetchKey) {
	delete(c.subjectFetches, k)
	if c.subjectPerTenant[k.tenant]--; c.subjectPerTenant[k.tenant] <= 0 {
		delete(c.subjectPerTenant, k.tenant)
	}
}

// sweepSubjectFetches drops every record whose interval has passed and whose fetch has finished, and returns
// how long until the soonest of tenant's remaining records frees. It is O(records), so the caller rate
// limits it. mu must be held.
func (c *oidcCache) sweepSubjectFetches(now time.Time, tenant string) time.Duration {
	c.subjectSweepAt = now
	soonest := time.Duration(0)
	for k, f := range c.subjectFetches {
		if f.finished() && now.Sub(f.startedAt) >= subjectTokenRefetchInterval {
			c.dropSubjectFetch(k)
			continue
		}
		if k.tenant == tenant {
			if left := subjectTokenRefetchInterval - now.Sub(f.startedAt); soonest == 0 || left < soonest {
				soonest = left
			}
		}
	}
	return soonest
}

func retryAfter(d time.Duration) *SubjectTokenRetryError {
	if d < time.Second {
		d = time.Second
	}
	return &SubjectTokenRetryError{After: d}
}

// checkSubjectHost asks the requesting tenant's allowlist about one host. An error from the allowlist
// is Unverifiable (a store outage is not a bad token); "not permitted" is EgressDenied.
func checkSubjectHost(ctx context.Context, allowHost func(context.Context, string) (bool, error), host string) error {
	ok, err := allowHost(ctx, host)
	if err != nil {
		return unverifiable("the egress allowlist could not be read: %v", err)
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrSubjectTokenEgressDenied, host)
	}
	return nil
}

// VerifySubjectToken verifies an end-user token presented under an act_on_behalf grant.
//
// allowHost is the requesting tenant's egress check, supplied by the worker (the plugin must not import it).
// It is asked about the issuer host before anything is requested and about the JWKS host before the JWKS is
// requested, on EVERY call, a cache hit included, so every tenant gets the same answer whoever warmed the
// cache. "Not permitted" starts no request and spends no budget.
//
// The one exception is a cold (or older than discoveryTTL) discovery document whose issuer host is allowed
// and whose JWKS host is not: the JWKS host is learnable only from that document, so ONE discovery request is
// made and that tenant's budget for the issuer is spent. The document is then cached on its own, so every
// later refusal is answered from it with no request and no budget.
//
// It never logs or wraps the token. Errors map to ErrSubjectToken*; see their docs.
func (p *Plugin) VerifySubjectToken(ctx context.Context, rawToken string, g SubjectTokenGrant,
	allowHost func(ctx context.Context, host string) (bool, error)) (VerifiedSubject, error) {

	if p.dialect != plugin.DialectPostgres || p.httpClient == nil || allowHost == nil {
		return VerifiedSubject{}, ErrSubjectTokenUnavailable
	}
	if g.Issuer == "" || g.Audience == "" || g.MaxAge <= 0 {
		return VerifiedSubject{}, rejected("the key's grant is incomplete")
	}
	disc, err := discoveryURL(g.Issuer)
	if err != nil {
		return VerifiedSubject{}, rejected("the key's grant names no usable issuer")
	}
	discURL, err := url.Parse(disc)
	if err != nil {
		return VerifiedSubject{}, rejected("the key's grant names no usable issuer")
	}
	iss := normaliseIssuer(g.Issuer)

	// The issuer host, before anything else. No request, no change to any cache or budget either way.
	if err := checkSubjectHost(ctx, allowHost, discURL.Hostname()); err != nil {
		return VerifiedSubject{}, err
	}

	if rawToken == "" || len(rawToken) > maxSubjectTokenLen {
		return VerifiedSubject{}, rejected("the token is empty or too large")
	}
	unverified, _, err := jwt.NewParser().ParseUnverified(rawToken, &jwt.RegisteredClaims{})
	if err != nil {
		return VerifiedSubject{}, rejected("the token is malformed")
	}
	kid, _ := unverified.Header["kid"].(string)

	e, err := p.subjectKeysFor(ctx, g, iss, disc, kid, allowHost)
	if err != nil {
		return VerifiedSubject{}, err
	}
	return p.verifySubjectClaims(rawToken, e, g, iss)
}

// subjectKeysFor returns an issuer entry holding usable keys that include kid, fetching if that is allowed
// and needed. Every non-fetch path (steps 5-7 of the design in the plan) returns from the cache.
func (p *Plugin) subjectKeysFor(ctx context.Context, g SubjectTokenGrant, iss, disc, kid string,
	allowHost func(context.Context, string) (bool, error)) (*subjectIssuerEntry, error) {

	c := p.cache()
	k := subjectFetchKey{tenant: g.Tenant, issuer: iss}
	checkedJWKS := ""
	mayWait := true

	// Bounded: a round either returns, or makes one more fact true (the JWKS host checked, one wait done),
	// and a concurrent writer can only make the document fresher.
	for round := 0; round < 4; round++ {
		c.mu.Lock()
		now := c.now()
		e := c.subjectIssuers[iss]
		docFresh := e != nil && now.Sub(e.docAt) < discoveryTTL
		usable := docFresh && e.byKid != nil && now.Sub(e.keysAt) < discoveryTTL

		// The JWKS host comes from the CACHED document, so it is checked on a warm cache too.
		if docFresh && e.jwksHost != checkedJWKS {
			host := e.jwksHost
			c.mu.Unlock()
			if err := checkSubjectHost(ctx, allowHost, host); err != nil {
				return nil, err
			}
			checkedJWKS = host
			continue
		}
		// Nothing but an absent kid ever triggers a fetch: an expired token, a wrong audience and a bad
		// signature under a known kid all verify against the cache and fail there.
		if usable && e.hasKid(kid) {
			c.mu.Unlock()
			return e, nil
		}

		// A fetch is needed. The budget is read and reserved under one hold of the lock.
		if c.subjectFetches == nil {
			c.subjectFetches = map[subjectFetchKey]*subjectFetch{}
			c.subjectPerTenant = map[string]int{}
		}
		f := c.subjectFetches[k]
		if f != nil && f.finished() && now.Sub(f.startedAt) >= subjectTokenRefetchInterval {
			c.dropSubjectFetch(k) // its interval has passed
			f = nil
		}
		if f != nil {
			if !f.finished() {
				// A fetch for this very (tenant, issuer) is in flight: share it rather than answer 503.
				if !mayWait {
					c.mu.Unlock()
					return nil, retryAfter(subjectTokenRefetchInterval - now.Sub(f.startedAt))
				}
				c.subjectWaiters.Add(1)
				c.mu.Unlock()
				var werr error
				select {
				case <-f.done:
				case <-ctx.Done():
					// This request gives up; the shared fetch is detached and carries on for the others.
					werr = fmt.Errorf("%w: waiting for a fetch already in flight: %w", ErrSubjectTokenUnverifiable, ctx.Err())
				}
				c.subjectWaiters.Add(-1)
				if werr != nil {
					return nil, werr
				}
				mayWait = false
				continue // re-read once
			}
			c.mu.Unlock()
			return nil, retryAfter(subjectTokenRefetchInterval - now.Sub(f.startedAt))
		}
		if c.subjectPerTenant[g.Tenant] >= c.perTenantLimit() || len(c.subjectFetches) >= c.globalLimit() {
			after := time.Duration(0)
			if now.Sub(c.subjectSweepAt) >= subjectSweepEvery {
				after = c.sweepSubjectFetches(now, g.Tenant)
			}
			if c.subjectPerTenant[g.Tenant] >= c.perTenantLimit() {
				c.mu.Unlock()
				return nil, retryAfter(after) // this tenant only
			}
			if len(c.subjectFetches) >= c.globalLimit() {
				c.mu.Unlock()
				return nil, unverifiable("the fetch state is full")
			}
		}
		f = &subjectFetch{startedAt: now, done: make(chan struct{})}
		c.subjectFetches[k] = f
		c.subjectPerTenant[g.Tenant]++
		c.mu.Unlock()
		defer close(f.done)

		return p.fetchSubjectKeys(ctx, g, iss, disc, e, docFresh, allowHost)
	}
	return nil, unverifiable("the issuer's keys changed while they were being read")
}

// fetchSubjectKeys does the (reserved) fetch. e is the entry as read under the reservation and docFresh says
// whether its discovery document may be reused. It runs under a context detached from the request that
// started it, with its own timeout: other requests share it, and one client hanging up must not cancel it
// and spend the budget on a fetch that never finished. WithoutCancel keeps the context's values, so the
// tenant the dial guard reads is still there as the second layer behind the explicit pre-check.
func (p *Plugin) fetchSubjectKeys(ctx context.Context, g SubjectTokenGrant, iss, disc string, e *subjectIssuerEntry, docFresh bool,
	allowHost func(context.Context, string) (bool, error)) (*subjectIssuerEntry, error) {

	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), subjectTokenFetchTimeout)
	defer cancel()
	client := *p.httpClient
	client.CheckRedirect = refuseRedirect
	c := p.cache()

	jwksURI := ""
	if docFresh {
		jwksURI = e.jwksURI // its host was pre-checked before this fetch was reserved
	} else {
		var doc discoveryDoc
		if err := p.getSubjectJSON(fctx, &client, disc, &doc); err != nil {
			return nil, unverifiable("discovery: %v", err)
		}
		if normaliseIssuer(doc.Issuer) != iss {
			return nil, unverifiable("the discovery document declares a different issuer")
		}
		ju, err := url.Parse(doc.JWKSURI)
		if err != nil || ju.Scheme != "https" || ju.Hostname() == "" {
			return nil, unverifiable("the discovery document names no usable jwks_uri")
		}
		jwksURI = doc.JWKSURI
		// Cache the validated document on its own, before the JWKS host is asked about: a refusal then costs
		// no further request for any tenant until the document ages out.
		c.mu.Lock()
		now := c.now()
		fresh := &subjectIssuerEntry{jwksURI: jwksURI, jwksHost: ju.Hostname(), docAt: now}
		if old := c.subjectIssuers[iss]; old != nil && old.jwksURI == jwksURI {
			fresh.byKid, fresh.all, fresh.keysAt = old.byKid, old.all, old.keysAt
		}
		c.putSubjectIssuer(iss, fresh, now)
		c.mu.Unlock()
		if err := checkSubjectHost(fctx, allowHost, ju.Hostname()); err != nil {
			return nil, err
		}
	}

	byKid, all, err := p.fetchJWKSKeyed(fctx, &client, jwksURI)
	if err != nil {
		return nil, unverifiable("%v", err)
	}

	// Attach the keys only to the document they came from. A concurrent refresh may have replaced the entry
	// with one naming another jwks_uri, or the issuer cap may have evicted it; either way the keys are not
	// paired with a document that another allowlist check was asked about, and the answer is 503.
	c.mu.Lock()
	defer c.mu.Unlock()
	cur := c.subjectIssuers[iss]
	if cur == nil || cur.jwksURI != jwksURI {
		return nil, unverifiable("the issuer's discovery document changed while its keys were being fetched")
	}
	next := *cur
	next.byKid, next.all, next.keysAt = byKid, all, c.now()
	c.subjectIssuers[iss] = &next
	return &next, nil
}

// verifySubjectClaims verifies the token against an entry's keys and the grant.
func (p *Plugin) verifySubjectClaims(rawToken string, e *subjectIssuerEntry, g SubjectTokenGrant, iss string) (VerifiedSubject, error) {
	c := p.cache()
	claims := &jwt.RegisteredClaims{}
	_, err := jwt.ParseWithClaims(rawToken, claims,
		func(t *jwt.Token) (any, error) {
			if kid, _ := t.Header["kid"].(string); kid != "" {
				pub, ok := e.byKid[kid]
				if !ok {
					return nil, errors.New("the token's kid is not one of the issuer's keys")
				}
				return pub, nil
			}
			return e.all, nil
		},
		jwt.WithValidMethods(validMethods),
		jwt.WithAudience(g.Audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(subjectTokenSkew),
		// The same clock as the budget and the age check below, so a test that moves it moves all three.
		jwt.WithTimeFunc(c.now),
		// NOT jwt.WithIssuer: it compares exactly, and iss is normalised (the trailing slash trimmed), so an
		// IdP whose iss ends in "/" would never verify. The comparison below is on normalised values.
	)
	if err != nil {
		return VerifiedSubject{}, rejected("%v", err)
	}
	if normaliseIssuer(claims.Issuer) != iss {
		return VerifiedSubject{}, rejected("the token's issuer is not the grant's")
	}
	if claims.IssuedAt == nil {
		return VerifiedSubject{}, rejected("the token has no iat")
	}
	if c.now().Sub(claims.IssuedAt.Time) > g.MaxAge+subjectTokenSkew {
		return VerifiedSubject{}, rejected("the token is older than the grant allows")
	}
	if !validSubject(claims.Subject) {
		return VerifiedSubject{}, rejected("the token's sub is empty, too long or not printable ASCII")
	}
	return VerifiedSubject{Issuer: iss, Subject: claims.Subject}, nil
}

// validSubject: 1 to 255 bytes, every one printable ASCII. The subject is recorded in the history and read by
// workflow code, so it must not carry a newline, a NUL or a control byte.
func validSubject(sub string) bool {
	if sub == "" || len(sub) > maxSubjectLen {
		return false
	}
	for i := 0; i < len(sub); i++ {
		if sub[i] < 0x20 || sub[i] > 0x7E {
			return false
		}
	}
	return true
}
