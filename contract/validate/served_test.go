package validate

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
)

func servedAdvertisement() contract.ServedAdvertisement {
	return contract.ServedAdvertisement{
		SchemaVersion:   1,
		DeploymentTier:  "test",
		Implementation:  "cleat-worker",
		RegistryVersion: 1,
		Capabilities:    []string{"call.plugin_call", "call.plugin_call_streaming"},
		Disabled:        []contract.StateEntry{},
		Unavailable:     []contract.StateEntry{},
		Limits: contract.Limits{
			MaxBodySize: 1048576, MaxPriorityMagnitude: 1000,
			WasmMemoryMaxMB: 256, WasmInstanceTimeout: "30s", MaxQueued: 0,
		},
	}
}

// newServedServer serves ad at the route slice 1 ships. seen, when non-nil,
// receives the Authorization header the request carried.
func newServedServer(t *testing.T, status int, ad contract.ServedAdvertisement, seen *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/admin/capabilities" {
			http.NotFound(w, r)
			return
		}
		if seen != nil {
			*seen = r.Header.Get("Authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			if err := json.NewEncoder(w).Encode(ad); err != nil {
				t.Errorf("encode served advertisement: %v", err)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCheckServedDisabledNamesItsSource(t *testing.T) {
	ad := servedAdvertisement()
	ad.Capabilities = []string{"call.plugin_call_streaming"}
	ad.Disabled = []contract.StateEntry{{
		ID: "call.plugin_call",
		By: contract.StateSource{Kind: contract.ByFlag, Name: "--enable-plugin-calls"},
	}}
	srv := newServedServer(t, http.StatusOK, ad, nil)

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL})
	mustExit(t, res, 1)
	if len(res.Findings) != 1 || res.Findings[0].Code != contract.DisabledByDeployment {
		t.Fatalf("findings = %v, want one disabled-by-deployment", findingCodes(res))
	}
	d := res.Findings[0].Detail
	if !strings.Contains(d, "flag") || !strings.Contains(d, "--enable-plugin-calls") {
		t.Errorf("detail = %q, want it to name by.kind and by.name", d)
	}
	if res.Preconditions.Target.Source != "worker" || res.Preconditions.Target.Ref != srv.URL {
		t.Errorf("target precondition = %+v, want source=worker ref=%s", res.Preconditions.Target, srv.URL)
	}
}

func TestCheckServedUnavailableIsTierLacksCapabilityNamingTheShape(t *testing.T) {
	ad := servedAdvertisement()
	ad.Capabilities = []string{"call.plugin_call_streaming"}
	ad.Unavailable = []contract.StateEntry{{
		ID: "call.plugin_call",
		By: contract.StateSource{Kind: contract.ByDialect, Name: "postgres"},
	}}
	srv := newServedServer(t, http.StatusOK, ad, nil)

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL})
	mustExit(t, res, 1)
	if len(res.Findings) != 1 || res.Findings[0].Code != contract.TierLacksCapability {
		t.Fatalf("findings = %v, want one tier-lacks-capability", findingCodes(res))
	}
	if d := res.Findings[0].Detail; !strings.Contains(d, "dialect postgres") {
		t.Errorf("detail = %q, want the shape named", d)
	}
}

func TestCheckWorkerErrorsAreUnmeasuredWithTheLikelyCause(t *testing.T) {
	t.Run("404 names --enable-admin-api", func(t *testing.T) {
		srv := newServedServer(t, http.StatusNotFound, servedAdvertisement(), nil)
		res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL})
		mustExit(t, res, 2)
		if !strings.Contains(res.Unmeasured, "404") || !strings.Contains(res.Unmeasured, "--enable-admin-api") {
			t.Errorf("unmeasured = %q, want the status and the likely cause", res.Unmeasured)
		}
		// §9.8's degenerate rule: the URL was supplied, so ref carries it even
		// though the advertisement was never parsed.
		if res.Preconditions.Target.Ref != srv.URL || res.Preconditions.Target.RegistryVersion != 0 {
			t.Errorf("target precondition = %+v, want ref=%s registry_version=0", res.Preconditions.Target, srv.URL)
		}
	})
	t.Run("403 says the route needs an operator key", func(t *testing.T) {
		srv := newServedServer(t, http.StatusForbidden, servedAdvertisement(), nil)
		res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL})
		mustExit(t, res, 2)
		if !strings.Contains(res.Unmeasured, "403") || !strings.Contains(res.Unmeasured, "operator") {
			t.Errorf("unmeasured = %q, want the status and that an operator key is needed", res.Unmeasured)
		}
	})
	t.Run("401 names the credential variables", func(t *testing.T) {
		srv := newServedServer(t, http.StatusUnauthorized, servedAdvertisement(), nil)
		res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL})
		mustExit(t, res, 2)
		if !strings.Contains(res.Unmeasured, "401") || !strings.Contains(res.Unmeasured, "CLEAT_API_KEY") {
			t.Errorf("unmeasured = %q, want the status and the variables", res.Unmeasured)
		}
	})
}

// The credential is sent and never echoed. Both halves matter: a key that is
// not sent makes every authenticated worker answer 401, and a key that is
// echoed leaks into a terminal, a log and a CI transcript.
func TestTheCredentialIsSentAndNeverEchoed(t *testing.T) {
	var seen string
	srv := newServedServer(t, http.StatusOK, servedAdvertisement(), &seen)
	const key = "super-secret-key-value"
	env := func(k string) string {
		if k == "CLEAT_API_KEY" {
			return key
		}
		return ""
	}

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL, Getenv: env})
	mustExit(t, res, 0)
	if seen != "Bearer "+key {
		t.Errorf("the request carried Authorization %q, want the bearer token", seen)
	}

	var text bytes.Buffer
	WriteText(&text, res)
	var js bytes.Buffer
	if err := WriteJSON(&js, res); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	for _, out := range []string{text.String(), js.String(), res.Unmeasured} {
		if strings.Contains(out, key) {
			t.Errorf("the credential appears in a report:\n%s", out)
		}
	}

	// The 401 path must not echo it either.
	unauth := newServedServer(t, http.StatusUnauthorized, servedAdvertisement(), nil)
	res = Check(Options{ArtifactPath: javaFixture, WorkerURL: unauth.URL, Getenv: env})
	mustExit(t, res, 2)
	if strings.Contains(res.Unmeasured, key) {
		t.Errorf("the credential appears in the 401 message: %q", res.Unmeasured)
	}
}

func TestWorkerURLCarryingUserinfoIsRefusedNotEchoed(t *testing.T) {
	srv := newServedServer(t, http.StatusOK, servedAdvertisement(), nil)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse the test server URL: %v", err)
	}
	u.User = url.UserPassword("user", "pass")
	raw := u.String()

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: raw})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "CLEAT_API_KEY") {
		t.Errorf("unmeasured = %q, want the credential variables named", res.Unmeasured)
	}
	if strings.Contains(res.Unmeasured, "user:pass") || strings.Contains(res.Unmeasured, "pass@") {
		t.Errorf("unmeasured echoes the userinfo: %q", res.Unmeasured)
	}
	if res.Preconditions.Target.Ref != "" {
		t.Errorf("target.ref = %q, want empty: a URL carrying a credential must not reach a report", res.Preconditions.Target.Ref)
	}
}

// The userinfo refusal above runs only when url.Parse SUCCEEDS. A URL that
// carries userinfo and does not parse reaches the parse-error branch instead,
// and net/url's *url.Error string carries the raw URL -- so the credential
// would be echoed through unmeasured.reason, stdout under --json and stderr
// otherwise. These rows are the known-positive for that branch.
func TestAMalformedWorkerURLWithUserinfoIsRefusedNotEchoed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		raw    string
		secret string
	}{
		{"invalid escape in the password", "https://user:pa%ss@worker.example.com", "pa%ss"},
		{"invalid port after the userinfo", "http://user:pass@worker.example.com:badport", "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := Check(Options{ArtifactPath: javaFixture, WorkerURL: tc.raw})
			mustExit(t, res, 2)

			var text, js bytes.Buffer
			WriteText(&text, res)
			if err := WriteJSON(&js, res); err != nil {
				t.Fatalf("WriteJSON: %v", err)
			}
			for _, out := range []string{res.Unmeasured, text.String(), js.String()} {
				if strings.Contains(out, tc.secret) {
					t.Errorf("the credential fragment %q appears in a report:\n%s", tc.secret, out)
				}
			}
			if !strings.Contains(res.Unmeasured, "CLEAT_API_KEY") {
				t.Errorf("unmeasured = %q, want the credential variables named", res.Unmeasured)
			}
			if res.Preconditions.Target.Ref != "" {
				t.Errorf("target.ref = %q, want empty: a URL carrying a credential must not reach a report",
					res.Preconditions.Target.Ref)
			}
		})
	}
}

// The control for the row above: a malformed URL with no userinfo still names
// its cause, so the fix is not "stop reporting parse errors".
func TestAMalformedWorkerURLWithoutUserinfoNamesTheCause(t *testing.T) {
	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: "https://worker.example.com/%zz"})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "invalid URL escape") {
		t.Errorf("unmeasured = %q, want the underlying parse cause", res.Unmeasured)
	}
	if strings.Contains(res.Unmeasured, "https://worker.example.com/%zz") {
		t.Errorf("unmeasured echoes the raw URL: %q", res.Unmeasured)
	}
}

// The default client refuses a cross-host redirect: otherwise a worker could
// bounce the capability fetch to a different server, and the report would
// attribute that server's advertisement to the --worker-url. A same-host
// redirect is the control -- the policy refuses the wrong hop, not all hops.
func TestTheDefaultClientRefusesACrossHostRedirect(t *testing.T) {
	target := newServedServer(t, http.StatusOK, servedAdvertisement(), nil)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(other.Close)

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: other.URL})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "different host") {
		t.Errorf("unmeasured = %q, want the cross-host refusal", res.Unmeasured)
	}
}

func TestTheDefaultClientFollowsASameHostRedirect(t *testing.T) {
	ad := servedAdvertisement()
	same := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/base/api/admin/capabilities" {
			http.Redirect(w, r, "/api/admin/capabilities", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(ad); err != nil {
			t.Errorf("encode served advertisement: %v", err)
		}
	}))
	t.Cleanup(same.Close)

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: same.URL + "/base"})
	mustExit(t, res, 0)
}

// R4(i)'s source clause refuses a served state that names no source, so an
// entry with the zero-value `by` makes the whole target invalid rather than a
// per-id verdict: the validator cannot say what decided the state, and a
// disabled-by-deployment claim would invent one.
func TestAServedEntryWithNoSourceMakesTheTargetInvalid(t *testing.T) {
	ad := servedAdvertisement()
	ad.Capabilities = []string{"call.plugin_call_streaming"}
	ad.Disabled = []contract.StateEntry{{ID: "call.plugin_call"}} // By is the zero value
	srv := newServedServer(t, http.StatusOK, ad, nil)

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, contract.InvalidTierSet) {
		t.Errorf("unmeasured = %q, want it to name %q", res.Unmeasured, contract.InvalidTierSet)
	}
	if len(res.Findings) != 1 || res.Findings[0].Code != contract.InvalidTierSet {
		t.Errorf("findings = %v, want one %q for the sourceless entry",
			findingCodes(res), contract.InvalidTierSet)
	}
}

func TestWorkerURLCarryingAQueryIsRefusedNotEchoed(t *testing.T) {
	srv := newServedServer(t, http.StatusOK, servedAdvertisement(), nil)
	raw := srv.URL + "/?api_key=top-secret-token"

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: raw})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "query") {
		t.Errorf("unmeasured = %q, want the query refusal", res.Unmeasured)
	}
	if strings.Contains(res.Unmeasured, "top-secret-token") {
		t.Errorf("unmeasured echoes the token: %q", res.Unmeasured)
	}
	if res.Preconditions.Target.Ref != "" {
		t.Errorf("target.ref = %q, want empty", res.Preconditions.Target.Ref)
	}
}

func TestAnUnreadableKeyFileNamesTheVariableNotItsPath(t *testing.T) {
	srv := newServedServer(t, http.StatusOK, servedAdvertisement(), nil)
	const keyPath = "/very/secret/key-file"
	env := func(k string) string {
		if k == "CLEAT_API_KEY_FILE" {
			return keyPath
		}
		return ""
	}
	read := func(p string) ([]byte, error) {
		if p == keyPath {
			return nil, os.ErrPermission
		}
		return os.ReadFile(p)
	}

	res := Check(Options{ArtifactPath: javaFixture, WorkerURL: srv.URL, Getenv: env, ReadFile: read})
	mustExit(t, res, 2)
	if !strings.Contains(res.Unmeasured, "CLEAT_API_KEY_FILE") {
		t.Errorf("unmeasured = %q, want the variable named", res.Unmeasured)
	}
	if strings.Contains(res.Unmeasured, keyPath) {
		t.Errorf("unmeasured names the credential path: %q", res.Unmeasured)
	}
}
