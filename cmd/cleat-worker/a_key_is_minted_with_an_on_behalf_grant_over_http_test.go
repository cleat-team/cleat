package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/google/uuid"
)

// cleat#4514 S3: POST /api/keys may carry an act_on_behalf grant, validated before the store is asked, and
// GET /api/keys lists it. A body without one mints exactly the key it always did.

func TestAKeyIsMintedWithAnOnBehalfGrantOverHTTP(t *testing.T) {
	f, fk := buildKeysHTTP(t)
	good := `{"issuer":"https://idp.example/tenant1","audience":"client-app","max_age_seconds":900}`

	// SUCCESS: 201, the grant reaches the store as the validated value, and the response echoes it.
	w := doBody(f, http.MethodPost, "/api/keys", f.tenantAKey, `{"description":"app","act_on_behalf":`+good+`}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("mint = %d %s", w.Code, w.Body.String())
	}
	want := auth.OnBehalfGrant{Issuer: "https://idp.example/tenant1", Audience: "client-app", MaxAge: 15 * time.Minute}
	if fk.gotGrant == nil || *fk.gotGrant != want {
		t.Errorf("the store was handed grant %+v, want %+v", fk.gotGrant, want)
	}
	var minted struct{ Key tenantKeyJSON }
	if err := json.Unmarshal(w.Body.Bytes(), &minted); err != nil {
		t.Fatal(err)
	}
	if g := minted.Key.ActOnBehalf; g == nil || g.Issuer != want.Issuer || g.Audience != want.Audience || g.MaxAgeSeconds != 900 {
		t.Errorf("the mint response's grant = %+v", g)
	}

	// LIST: the grant is returned for the key that holds one and null for the key that does not.
	g := want
	fk.listed = []auth.TenantKey{
		{KeyID: uuid.New(), Description: "with", CreatedAt: time.Now(), OnBehalf: &g},
		{KeyID: uuid.New(), Description: "without", CreatedAt: time.Now()},
		// A grant written by SQL with no issuer lists as an object with an empty issuer.
		{KeyID: uuid.New(), Description: "sql", CreatedAt: time.Now(), OnBehalf: &auth.OnBehalfGrant{Audience: "x", MaxAge: time.Minute}},
	}
	w = doBody(f, http.MethodGet, "/api/keys", f.tenantAKey, ``)
	var list struct{ Keys []tenantKeyJSON }
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Keys) != 3 {
		t.Fatalf("list = %d %s (%v)", w.Code, w.Body.String(), err)
	}
	if a := list.Keys[0].ActOnBehalf; a == nil || a.Issuer != want.Issuer || a.MaxAgeSeconds != 900 {
		t.Errorf("listed grant = %+v", a)
	}
	if list.Keys[1].ActOnBehalf != nil {
		t.Errorf("a key with no grant listed %+v", list.Keys[1].ActOnBehalf)
	}
	if a := list.Keys[2].ActOnBehalf; a == nil || a.Issuer != "" || a.Audience != "x" {
		t.Errorf("a SQL-written grant with no issuer listed %+v", a)
	}
	if !strings.Contains(w.Body.String(), `"act_on_behalf":null`) {
		t.Errorf("a key with no grant must list act_on_behalf as an explicit null: %s", w.Body.String())
	}
}

func TestAnInvalidOnBehalfGrantIsRefusedBeforeTheStoreIsAsked(t *testing.T) {
	for name, grant := range map[string]string{
		"http issuer":              `{"issuer":"http://idp.example","audience":"a","max_age_seconds":60}`,
		"ip literal issuer":        `{"issuer":"https://10.0.0.1","audience":"a","max_age_seconds":60}`,
		"no issuer":                `{"audience":"a","max_age_seconds":60}`,
		"empty audience":           `{"issuer":"https://idp.example","audience":"","max_age_seconds":60}`,
		"max age zero":             `{"issuer":"https://idp.example","audience":"a","max_age_seconds":0}`,
		"max age omitted":          `{"issuer":"https://idp.example","audience":"a"}`,
		"max age 86401":            `{"issuer":"https://idp.example","audience":"a","max_age_seconds":86401}`,
		"max age negative":         `{"issuer":"https://idp.example","audience":"a","max_age_seconds":-5}`,
		"max age that would wrap":  `{"issuer":"https://idp.example","audience":"a","max_age_seconds":9223372036}`,
		"unknown field in grant":   `{"issuer":"https://idp.example","audience":"a","max_age_seconds":60,"scopes":"x"}`,
		"issuer with a fragment":   `{"issuer":"https://idp.example/#x","audience":"a","max_age_seconds":60}`,
		"issuer with credentials":  `{"issuer":"https://u:p@idp.example","audience":"a","max_age_seconds":60}`,
		"issuer is not a string":   `{"issuer":5,"audience":"a","max_age_seconds":60}`,
		"max age is a string":      `{"issuer":"https://idp.example","audience":"a","max_age_seconds":"60"}`,
		"max age is a float":       `{"issuer":"https://idp.example","audience":"a","max_age_seconds":60.5}`,
		"grant is not an object":   `"yes"`,
		"grant is a bare boolean":  `true`,
		"overlong issuer":          `{"issuer":"https://idp.example/` + strings.Repeat("a", 2100) + `","audience":"a","max_age_seconds":60}`,
		"overlong audience":        `{"issuer":"https://idp.example","audience":"` + strings.Repeat("a", 600) + `","max_age_seconds":60}`,
		"max age at int64 maximum": `{"issuer":"https://idp.example","audience":"a","max_age_seconds":9223372036854775807}`,
	} {
		t.Run(name, func(t *testing.T) {
			f, fk := buildKeysHTTP(t)
			w := doBody(f, http.MethodPost, "/api/keys", f.tenantAKey, `{"act_on_behalf":`+grant+`}`)
			if w.Code != http.StatusBadRequest || fk.mintCalls != 0 {
				t.Errorf("status %d, mint calls %d; want 400 and 0: %s", w.Code, fk.mintCalls, w.Body.String())
			}
		})
	}

	// The control: the same body shape with a good grant mints, so the 400s above are the grant's.
	f, fk := buildKeysHTTP(t)
	if w := doBody(f, http.MethodPost, "/api/keys", f.tenantAKey,
		`{"act_on_behalf":{"issuer":"https://idp.example","audience":"a","max_age_seconds":60}}`); w.Code != http.StatusCreated || fk.mintCalls != 1 {
		t.Errorf("control: status %d, mint calls %d", w.Code, fk.mintCalls)
	}
	// A null grant is no grant, and mints the key it always did.
	f, fk = buildKeysHTTP(t)
	if w := doBody(f, http.MethodPost, "/api/keys", f.tenantAKey, `{"description":"plain","act_on_behalf":null}`); w.Code != http.StatusCreated || fk.gotGrant != nil {
		t.Errorf("a null grant: status %d, grant %+v", w.Code, fk.gotGrant)
	}
}
