package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

// cleat#4514 S3, without a database: what the middleware puts on the request context for each kind of
// resolver. The real stores are covered by TestEveryRealStoreLoadsAnOnBehalfGrant.

// grantResolver is a GrantResolver over a fixed answer.
type grantResolver struct {
	tenant, key uuid.UUID
	on          bool
	issuer, aud string
	ageSeconds  int64
	err         error
}

func (r grantResolver) ResolveTenantFromAPIKey(ctx context.Context, h []byte) (uuid.UUID, error) {
	t, _, err := r.ResolveAPIKey(ctx, h)
	return t, err
}

func (r grantResolver) ResolveAPIKey(ctx context.Context, h []byte) (uuid.UUID, uuid.UUID, error) {
	t, k, _, _, _, _, err := r.ResolveAPIKeyGrant(ctx, h)
	return t, k, err
}

func (r grantResolver) ResolveAPIKeyGrant(context.Context, []byte) (uuid.UUID, uuid.UUID, bool, string, string, int64, error) {
	if r.err != nil {
		return uuid.Nil, uuid.Nil, false, "", "", 0, r.err
	}
	return r.tenant, r.key, r.on, r.issuer, r.aud, r.ageSeconds, nil
}

// keyOnlyResolver is a KeyResolver that is not a GrantResolver.
type keyOnlyResolver struct{ tenant, key uuid.UUID }

func (r keyOnlyResolver) ResolveTenantFromAPIKey(context.Context, []byte) (uuid.UUID, error) {
	return r.tenant, nil
}
func (r keyOnlyResolver) ResolveAPIKey(context.Context, []byte) (uuid.UUID, uuid.UUID, error) {
	return r.tenant, r.key, nil
}

func grantSeenBy(t *testing.T, store TenantResolver) (g OnBehalfGrant, have bool, subject string) {
	t.Helper()
	h := MiddlewareWithMux(store, true, nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		g, have = OnBehalfGrantFromContext(r.Context())
		subject, _ = SubjectFromContext(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
	req.Header.Set("Authorization", "Bearer "+GenerateAPIKey())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	return g, have, subject
}

func TestAnOnBehalfGrantReachesTheRequestContextOnlyWhenTheFlagIsTrue(t *testing.T) {
	tenant, key := uuid.New(), uuid.New()
	wantSubject := KeySubjectPrefix + key.String()

	g, have, subject := grantSeenBy(t, grantResolver{tenant: tenant, key: key, on: true, issuer: "https://idp.example", aud: "app", ageSeconds: 90})
	if !have || g.Issuer != "https://idp.example" || g.Audience != "app" || g.MaxAge != 90*time.Second {
		t.Errorf("flag true: grant = %+v, have = %v", g, have)
	}
	if subject != wantSubject {
		t.Errorf("subject = %q, want %q: a grant must not change who the request is attributed to", subject, wantSubject)
	}

	// The flag false: the other three columns are not read as a grant, whatever they hold.
	if _, have, subject := grantSeenBy(t, grantResolver{tenant: tenant, key: key, on: false, issuer: "https://idp.example", aud: "app", ageSeconds: 90}); have {
		t.Error("flag false: a grant reached the context")
	} else if subject != wantSubject {
		t.Errorf("flag false: subject = %q", subject)
	}

	// A resolver that is not a GrantResolver carries no grant, and still names the key.
	if _, have, subject := grantSeenBy(t, keyOnlyResolver{tenant: tenant, key: key}); have {
		t.Error("a KeyResolver that is not a GrantResolver produced a grant")
	} else if subject != wantSubject {
		t.Errorf("KeyResolver subject = %q", subject)
	}

	// A TenantResolver that names no key cannot name a grant.
	if _, have, _ := grantSeenBy(t, tenantOnlyResolver{tenant: tenant}); have {
		t.Error("a resolver that named no key produced a grant")
	}

	// A flag-true grant with a NIL key id (a resolver that cannot say which key) is not put on the context.
	if _, have, _ := grantSeenBy(t, grantResolver{tenant: tenant, key: uuid.Nil, on: true, issuer: "https://idp.example", aud: "app", ageSeconds: 90}); have {
		t.Error("a grant with no key id reached the context")
	}
}

func TestAResolverErrorIsNeverAGrantlessSuccess(t *testing.T) {
	h := MiddlewareWithMux(grantResolver{err: context.DeadlineExceeded}, true, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the handler ran for a key whose resolution failed")
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/anything", nil)
	req.Header.Set("Authorization", "Bearer "+GenerateAPIKey())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
}

func TestValidateOnBehalfGrant(t *testing.T) {
	ok := OnBehalfGrant{Issuer: "https://idp.example/tenant1", Audience: "client", MaxAge: time.Minute}
	if err := ValidateOnBehalfGrant(ok); err != nil {
		t.Fatalf("a good grant was refused: %v", err)
	}
	long := make([]byte, 2049)
	for i := range long {
		long[i] = 'a'
	}
	for name, mut := range map[string]func(*OnBehalfGrant){
		"no issuer":          func(g *OnBehalfGrant) { g.Issuer = "" },
		"http issuer":        func(g *OnBehalfGrant) { g.Issuer = "http://idp.example" },
		"no host":            func(g *OnBehalfGrant) { g.Issuer = "https://" },
		"ipv4 literal":       func(g *OnBehalfGrant) { g.Issuer = "https://10.0.0.1" },
		"ipv6 literal":       func(g *OnBehalfGrant) { g.Issuer = "https://[::1]/x" },
		"userinfo":           func(g *OnBehalfGrant) { g.Issuer = "https://u:p@idp.example" },
		"query":              func(g *OnBehalfGrant) { g.Issuer = "https://idp.example/?a=b" },
		"fragment":           func(g *OnBehalfGrant) { g.Issuer = "https://idp.example/#x" },
		"overlong issuer":    func(g *OnBehalfGrant) { g.Issuer = "https://idp.example/" + string(long) },
		"no audience":        func(g *OnBehalfGrant) { g.Audience = "" },
		"overlong audience":  func(g *OnBehalfGrant) { g.Audience = string(long[:513]) },
		"zero max age":       func(g *OnBehalfGrant) { g.MaxAge = 0 },
		"sub-second max age": func(g *OnBehalfGrant) { g.MaxAge = time.Millisecond },
		"too-large max age":  func(g *OnBehalfGrant) { g.MaxAge = MaxOnBehalfMaxAge + time.Second },
	} {
		g := ok
		mut(&g)
		if err := ValidateOnBehalfGrant(g); err == nil || !errors.Is(err, ErrInvalidOnBehalfGrant) {
			t.Errorf("%s: err = %v, want ErrInvalidOnBehalfGrant", name, err)
		}
	}
	// The boundaries are inclusive.
	for _, d := range []time.Duration{time.Second, MaxOnBehalfMaxAge} {
		g := ok
		g.MaxAge = d
		if err := ValidateOnBehalfGrant(g); err != nil {
			t.Errorf("max age %s refused: %v", d, err)
		}
	}
}
