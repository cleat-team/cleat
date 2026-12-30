// Package auth provides tenant-aware API key authentication for cleat's
// cleat execution framework.
//
// It implements Bearer token and header-based auth, tenant ID extraction
// from API keys via PostgreSQL lookup, and context propagation of tenant IDs.
package auth

import (
	"context"
	"crypto/sha256"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/internal/tenantctx"
)

// WithTenantID sets the tenant ID in the context.
//
// Delegates to internal/tenantctx so that engine can read the same value
// without importing this package -- auth's own tests import engine, so that
// direction is a cycle. These two functions stay the way everything outside
// engine refers to the tenant; only the key moved.
func WithTenantID(ctx context.Context, tenantID uuid.UUID) context.Context {
	return tenantctx.With(ctx, tenantID)
}

// TenantIDFromContext extracts the tenant ID from the request context.
func TenantIDFromContext(ctx context.Context) (uuid.UUID, bool) {
	return tenantctx.From(ctx)
}

// TenantIDFromRequest is TenantIDFromContext for the common case of an
// *http.Request, so a plugin route handler does not need its own copy of
// this call.
//
// ok is false exactly when MiddlewareWithMux set no tenant -- an unauthenticated
// request on a route with requireAuth false, or a public path. It is true
// for every authenticated request, INCLUDING one authenticated as the
// seeded default tenant (00000000-0000-0000-0000-000000000000), whose ID
// is the zero uuid.UUID. Comparing the returned UUID to uuid.Nil instead of
// checking ok cannot tell those two apart, and rejects the default tenant's
// own valid API key with a 401 on every route that does it -- cleat#2183.
func TenantIDFromRequest(r *http.Request) (uuid.UUID, bool) {
	return TenantIDFromContext(r.Context())
}

// subjectContextKey is unexported, so a second declaration of an identical
// struct elsewhere is a DIFFERENT key that silently reads nothing -- the same
// reason tenantctx exists as its own package (see WithTenantID above). This
// one does not need that package: nothing outside plugins reads or writes a
// subject, so there is no cross-package cycle to avoid, and a plain
// unexported type here is the whole mechanism.
type subjectContextKey struct{}

// WithSubject sets the authenticated identity string in the context -- the
// end of a durable call chain, not a display name: whatever an authentication
// plugin resolved a request to (an email, a subject claim, an API key's
// owner), for another plugin to attribute an action to without depending on
// which authentication method produced it. cleat#1881.
//
// Deliberately neutral rather than named after OAuth. oauthprovider is the
// only plugin that populates it today, but it is not the only way a request
// could be authenticated -- an API-key caller has nowhere else to put a
// subject, and a helper only OAuth could fill would need replacing the first
// time someone audits an API-key request.
func WithSubject(ctx context.Context, subject string) context.Context {
	return context.WithValue(ctx, subjectContextKey{}, subject)
}

// SubjectFromContext extracts the authenticated identity string set by
// WithSubject. ok is false when nothing set one -- an unauthenticated
// request, or an authentication method that has not been wired to call
// WithSubject yet -- and callers should treat that the same as an empty
// subject rather than an error: recording that a caller's identity was not
// captured is not a reason to refuse the request that revealed it.
func SubjectFromContext(ctx context.Context) (string, bool) {
	subject, ok := ctx.Value(subjectContextKey{}).(string)
	return subject, ok
}

// TenantResolver is the only thing this middleware needs from a store: turning
// an API key hash into a tenant.
//
// Narrowed from engine.WorkflowStore (99 methods) so that the resolver can be
// something that is NOT tenant-scoped. On MySQL it must be: tenant isolation
// there is one database per tenant, so a tenant-scoped store looks for the key
// in the tenant's database while every writer puts it in the base one. Both
// engine.WorkflowStore and auth.TenantStore satisfy this. See cleat#866.
// cleat#2352 enforced expiry in auth.TenantStore's implementation;
// cleat#2370 brought the engine stores' (PostgresStore/MySQLStore/MSSQLStore,
// and ShardedStore via delegation) WHERE clauses into line with it. All five
// implementations now reject an expired key the same way, but this interface
// still does not GUARANTEE that of a future implementation -- nothing short
// of a shared helper or a contract test would.
type TenantResolver interface {
	ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error)
}

// KeyResolver is a TenantResolver that can also say WHICH key it resolved (cleat#3623).
//
// It is a separate, optional interface so a resolver that cannot return a key id still works: it
// simply yields no subject, which is what every API-key request did before. Every production
// resolver implements it (auth.TenantStore, and the engine's Postgres, MySQL, MSSQL and sharded
// stores), and a test asserts that, because an optional interface that a resolver quietly fails to
// satisfy is a mechanism that exists and is wired to nothing.
//
// The method returns plain uuid values and not a shared struct, because auth and the engine
// package import neither each other.
type KeyResolver interface {
	TenantResolver
	// ResolveAPIKey is ResolveTenantFromAPIKey plus the key's own id. It applies exactly the same
	// rules (not disabled, not expired), because the engine stores and auth.TenantStore each answer
	// ResolveTenantFromAPIKey by calling it: one statement per store, so the two cannot drift.
	ResolveAPIKey(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, err error)
}

// GrantResolver is a KeyResolver that also loads the key's act_on_behalf grant (cleat#4514 S3) in the SAME
// statement that resolves the key, so the disabled and expired clauses are written once and no second query
// exists to fail into "no grant".
//
// It is a separate, optional interface, for the reason KeyResolver is, and it has the same weakness: no
// compiler finds a store that lacks it, and a resolver that does not implement it simply carries no grant,
// which is today's behaviour. TestEveryRealStoreLoadsAnOnBehalfGrant is what finds one. The method returns
// plain values and not OnBehalfGrant, because auth and the engine import neither each other.
type GrantResolver interface {
	KeyResolver
	// ResolveAPIKeyGrant is ResolveAPIKey plus the four grant columns. actOnBehalf is false for a key with
	// no grant (a NULL or false flag), whatever the other three hold.
	ResolveAPIKeyGrant(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, actOnBehalf bool, issuer, audience string, maxAgeSeconds int64, err error)
}

type onBehalfGrantContextKey struct{}

// WithOnBehalfGrant records the grant of the key that authenticated the request. Only this package's
// middleware calls it in production: a request cannot carry its own grant.
func WithOnBehalfGrant(ctx context.Context, g OnBehalfGrant) context.Context {
	return context.WithValue(ctx, onBehalfGrantContextKey{}, g)
}

// OnBehalfGrantFromContext returns the grant of the key that authenticated the request. ok is false when
// no key resolved or the key has no grant; both are the same answer (HTTP 403 when a subject token is
// presented).
func OnBehalfGrantFromContext(ctx context.Context) (OnBehalfGrant, bool) {
	g, ok := ctx.Value(onBehalfGrantContextKey{}).(OnBehalfGrant)
	return g, ok
}

// ResolvedKey is everything one resolution of an API key says: the tenant and the key, the four grant
// columns, and the incarnation of the tenant row the key resolved to. It is a struct so that
// ResolveAPIKeyGrant's seven-value tuple does not widen again.
//
// Incarnation is the tenant row's, read in the SAME statement as the key (cleat#3552 S5e): a request that
// authenticated as incarnation I1 keeps naming I1 for as long as it lives, whatever happens to the tenant
// meanwhile. HasIncarnation is false when the resolver cannot say (MySQL, D41) or the tenant row has no
// incarnation; both mean "no incarnation", and a route that needs one refuses.
type ResolvedKey struct {
	TenantID       uuid.UUID
	KeyID          uuid.UUID
	ActOnBehalf    bool
	Issuer         string
	Audience       string
	MaxAgeSeconds  int64
	Incarnation    int64
	HasIncarnation bool
}

// IncarnationResolver is a GrantResolver that also reports the incarnation of the key's tenant, in the same
// statement. ONLY *TenantStore implements it (a compile assertion in tenant_store.go): the engine's own
// stores (PostgresStore, MSSQLStore, MySQLStore, ShardedStore) resolve a key against the engine's tenant
// tables, are untouched, and stay legacy, which is "no incarnation". It is optional for the reason
// GrantResolver is, with the same weakness: a resolver that lacks it silently carries no incarnation, and a
// guarded route then refuses it with 403 incarnation_unauthenticated, which is the safe direction.
type IncarnationResolver interface {
	GrantResolver
	// ResolveAPIKeyIncarnation is ResolveAPIKeyGrant as a struct, plus the incarnation.
	ResolveAPIKeyIncarnation(ctx context.Context, keyHash []byte) (ResolvedKey, error)
}

type tenantIncarnationContextKey struct{}

// WithTenantIncarnation records the incarnation the authenticating key resolved to. Only this package's
// middleware calls it in production, and only when the resolver reported one: a request cannot carry its
// own, and an operator credential, which reaches the inner handler past the tenant layer, carries none.
func WithTenantIncarnation(ctx context.Context, n int64) context.Context {
	return context.WithValue(ctx, tenantIncarnationContextKey{}, n)
}

// TenantIncarnationFromContext returns the incarnation the authenticating key resolved to. ok is false when
// no key resolved or the resolver reported none; both are the same answer.
func TenantIncarnationFromContext(ctx context.Context) (int64, bool) {
	n, ok := ctx.Value(tenantIncarnationContextKey{}).(int64)
	return n, ok
}

// TenantFromAPIKey looks up a tenant by API key hash.
func TenantFromAPIKey(ctx context.Context, store TenantResolver, keyHash []byte) (uuid.UUID, error) {
	return store.ResolveTenantFromAPIKey(ctx, keyHash)
}

// KeySubjectPrefix begins the subject recorded for a request authenticated by a tenant API key:
// "key:<key id>". The id is the key's own row id, shown by the key-listing routes; it is not derived
// from the secret and reveals nothing that could be used as one. NEVER the secret, and never its hash.
const KeySubjectPrefix = "key:"

// resolveKey resolves an API key hash to its tenant and, when the resolver can say, the key's id, grant and
// incarnation. KeyID is uuid.Nil for a resolver that cannot name one (a TenantResolver that is not a
// KeyResolver). The grant is carried as ActOnBehalf plus its three columns, and is read by the caller only
// when the flag is true. HasIncarnation is true only for an IncarnationResolver whose tenant row had one.
func resolveKey(ctx context.Context, store TenantResolver, keyHash []byte) (ResolvedKey, error) {
	if ir, ok := store.(IncarnationResolver); ok {
		return ir.ResolveAPIKeyIncarnation(ctx, keyHash)
	}
	if gr, ok := store.(GrantResolver); ok {
		tenantID, keyID, flag, issuer, audience, maxAge, err := gr.ResolveAPIKeyGrant(ctx, keyHash)
		if err != nil {
			return ResolvedKey{}, err
		}
		return ResolvedKey{TenantID: tenantID, KeyID: keyID, ActOnBehalf: flag, Issuer: issuer, Audience: audience, MaxAgeSeconds: maxAge}, nil
	}
	if kr, ok := store.(KeyResolver); ok {
		tenantID, keyID, err := kr.ResolveAPIKey(ctx, keyHash)
		return ResolvedKey{TenantID: tenantID, KeyID: keyID}, err
	}
	tenantID, err := TenantFromAPIKey(ctx, store, keyHash)
	return ResolvedKey{TenantID: tenantID}, err
}

// infrastructurePaths are answered without a credential because the things that call them (a kubelet,
// a load balancer, a Prometheus scraper) hold none and address the worker by IP. There used to be
// three hand-kept copies of this list (here, host_binding.go, plugins/oauthprovider) that could drift
// apart, and a new endpoint had to be added to each. cleat#2007 added /livez and /readyz and made it one.
//
// These bodies are public, so what they say is limited to ok, degraded and reason codes
// (cmd/cleat-worker/health.go). The detail is on /api/admin/health, which is NOT in this list.
var infrastructurePaths = map[string]struct{}{
	"/healthz": {}, // alias of /livez
	"/livez":   {},
	"/readyz":  {},
	"/metrics": {},
}

// IsInfrastructurePath reports whether path is answered without authentication.
func IsInfrastructurePath(path string) bool {
	_, ok := infrastructurePaths[path]
	return ok
}

// MiddlewareWithMux authenticates requests using a cleat API key.
// Supports: Authorization: Bearer cleat_sk_<key>
// Also supports: X-Cleat-API-Key: <key>
// When requireAuth is true, requests without a valid API key are rejected with 401,
// except for public paths (IsInfrastructurePath, and any additional patterns passed via
// publicPatterns).
//
// It decides whether a request is public by asking mux -- the real,
// fully-registered *http.ServeMux that will go on to serve it -- which
// pattern it resolves to. Always pass the real serving mux; see
// isPublicRoute's doc comment (public_route.go) for why that distinction
// matters: a literal same-method sibling of a public wildcard, registered
// anywhere on mux ("POST /ingest/sources" beside the public "POST
// /ingest/{source_id}"), is what makes the difference. A nil mux falls back
// to a throwaway mux built from only publicPatterns, which has no such
// sibling to lose to and so wrongly reports the sibling itself as public --
// cleat#2274. There used to be a mux-less Middleware wrapper that always
// took this fallback; every plugin test that called it was therefore
// testing pre-#2274 route matching regardless of what it claimed to cover,
// and it was removed for exactly that reason -- cleat#2320. The nil path
// still exists here, for this package's own tests of the fallback itself.
//
// publicPatterns is a hand-maintained allowlist, not a generic plugin-declared
// mechanism. It exists for endpoints that are meant to be called by parties who cannot
// present a cleat API key -- an inbound webhook receiver with its own HMAC check
// (plugins/webhookingest), an anonymous browser starting an OAuth login and the
// third-party IdP's redirect back that completes it (plugins/oauthprovider,
// cleat#2319) -- and would otherwise 401 before that endpoint's own
// verification ever runs. Each entry is a Go 1.22+ http.ServeMux pattern
// ("POST /ingest/{source_id}"), matched with the exact same method+wildcard semantics
// the real mux uses.
//
// A plugin-declared version of this (a PublicRoutes() method plugins implement
// themselves) would need changes to plugin/plugin.go and to each plugin, which are
// outside this package's ownership; wiring the list by hand in
// cmd/cleat-worker/main.go is the option available without those changes. Anyone
// adding a new externally-triggered plugin endpoint must add it here too -- nothing
// enforces that the two stay in sync.
func MiddlewareWithMux(store TenantResolver, requireAuth bool, mux *http.ServeMux, publicPatterns ...string) func(http.Handler) http.Handler {
	publicMatcher := buildPublicMatcher(publicPatterns)
	patternSet := publicPatternSet(publicPatterns)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Public paths are always accessible without authentication.
			path := r.URL.Path
			if IsInfrastructurePath(path) {
				next.ServeHTTP(w, r)
				return
			}
			if isPublicRoute(mux, publicMatcher, patternSet, r) {
				// Say so to whatever runs inside this layer: a plugin's middleware must not
				// authenticate, or refuse, a request that core auth waived (cleat#3654).
				next.ServeHTTP(w, r.WithContext(withMatchedExemptRoute(r.Context())))
				return
			}

			key := extractAPIKey(r)
			if key == "" {
				if requireAuth {
					http.Error(w, `{"error":"authentication required: provide an API key via Authorization: Bearer <key> or X-Cleat-API-Key: <key>"}`, http.StatusUnauthorized)
					return
				}
				// If not required, proceed without tenant — handler decides if that's OK.
				next.ServeHTTP(w, r)
				return
			}
			keyHash := sha256Hash(key)
			rk, err := resolveKey(r.Context(), store, keyHash)
			if err != nil {
				http.Error(w, `{"error":"invalid or revoked API key"}`, http.StatusUnauthorized)
				return
			}
			tenantID, keyID := rk.TenantID, rk.KeyID
			ctx := tenantctx.With(r.Context(), tenantID)
			// The incarnation the key resolved to, from the key's own resolution statement. Only when the
			// resolver reported one: "no incarnation" leaves the slot empty, never a zero.
			if rk.HasIncarnation {
				ctx = WithTenantIncarnation(ctx, rk.Incarnation)
			}
			// WHO made the request, for anything that attributes an action (the audit log's user_id, a
			// library install's installed_by, a plugin-dependency override's actor). Before cleat#3623
			// an API-key caller, which is the normal way a request authenticates, carried no subject
			// and those columns recorded nothing.
			//
			// ONLY WHEN NOTHING HAS SET ONE. WithSubject overwrites, so this layer must not replace an
			// identity that a layer OUTSIDE it already established with the weaker fact that a key was
			// presented. cleat-worker has no such layer: plugin middleware, oauthprovider included,
			// runs INSIDE this one (composeAuthChain wraps the plugin handler), so there an OAuth
			// email set later wins by overwriting the key's subject, and this guard decides nothing.
			// It is kept for a host that puts an identity layer outside this one. The two do not
			// overlap on a successful request in the worker either way -- a cleat API key carries a
			// cleat_sk_ prefix and a session token does not -- which is a property of two token
			// formats, not something this line should lean on.
			if keyID != uuid.Nil {
				if existing, ok := SubjectFromContext(ctx); !ok || existing == "" {
					ctx = WithSubject(ctx, KeySubjectPrefix+keyID.String())
				}
				// The grant rides with the key it belongs to: a resolver that named no key (keyID is Nil)
				// can have named no grant either. Only a TRUE flag puts anything on the context, so "no key
				// resolved" and "a key with no grant" leave the same empty slot (design row 13: both 403).
				if rk.ActOnBehalf {
					ctx = WithOnBehalfGrant(ctx, OnBehalfGrant{Issuer: rk.Issuer, Audience: rk.Audience, MaxAge: time.Duration(rk.MaxAgeSeconds) * time.Second})
				}
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// buildPublicMatcher builds a ServeMux containing only the given patterns, used purely
// for its Handler(r) pattern-matching -- never for actually serving anything. This
// reuses net/http's own method + wildcard matching (the same rules the real route mux
// registered these patterns with) instead of reimplementing it, so a pattern like
// "POST /ingest/{source_id}" matches only a POST to that exact shape and not, say, a
// GET to the same path or a request to a same-prefixed but different route such as
// "/ingest/sources". Returns nil when there is nothing to match, so the hot path in
// MiddlewareWithMux can skip the check entirely for the common case (no publicPatterns).
func buildPublicMatcher(patterns []string) *http.ServeMux {
	if len(patterns) == 0 {
		return nil
	}
	mux := http.NewServeMux()
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, p := range patterns {
		mux.HandleFunc(p, noop)
	}
	return mux
}

func extractAPIKey(r *http.Request) string {
	// Support Authorization: Bearer <key>
	auth := r.Header.Get("Authorization")
	if auth != "" {
		parts := strings.SplitN(auth, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
			return parts[1]
		}
	}
	// Support X-Cleat-API-Key: <key>
	return r.Header.Get("X-Cleat-API-Key")
}

// sha256Hash hashes an API key for lookup, not for password-style
// verification. CodeQL flags this (go/weak-sensitive-data-hashing,
// alert #13) because SHA-256 is not a computationally expensive KDF and
// would be a poor choice for a low-entropy, human-chosen secret. It is a
// reasonable choice here because the input is never that: every key
// reaching this function was produced by GenerateAPIKey (tenant_store.go),
// which is 32 bytes from crypto/rand — 256 bits of entropy, hex-encoded.
// SHA-256 over a secret with that much entropy is not brute-forceable
// offline even given the hash, so a slow KDF buys no additional
// protection; its only job here is to avoid storing the plaintext key and
// to give the DB an equality-indexable lookup value (ResolveTenantFromAPIKey
// does `WHERE key_hash = $1`, not a constant-time password comparison).
// If a future caller ever stores a lower-entropy, user-chosen credential
// through this same path, this reasoning no longer holds and the hash
// needs to move to bcrypt/scrypt/argon2 (golang.org/x/crypto is already a
// dependency) with a versioned-hash migration for existing rows.
// Dismissed: see alert #13.
func sha256Hash(s string) []byte {
	h := sha256.Sum256([]byte(s))
	return h[:]
}
