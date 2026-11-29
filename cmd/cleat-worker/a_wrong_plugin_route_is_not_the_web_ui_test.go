package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cleat#4517. Plugin routes are mounted at the ROOT of the core API's mux (a plugin's routes are not under /api/), so a wrong plugin path reached the
// SPA catch-all and got the web UI's index.html with 200. `POST /plugins/notifications/webhooks` (the real route is `POST /webhooks`) and
// `GET /notifications/webhooks` both did, and a client that checks only the status concluded the call had worked. apiAware404 already answered
// /api/ paths with a 404; it now answers the same for any request a browser does not make (isUILoad).
//
// Through the real route table (registerRoutes, which mounts the real apiAware404 whenever api.spa is set), with a plugin-style route on the same mux
// to show that a path somebody claims still reaches its handler, and with the browser requests that must keep reaching the UI as controls.

const pluginRouteMarker = "plugin-route-reached"

func newCatchAllMux() *http.ServeMux {
	mux := http.NewServeMux()
	api := &apiServer{
		store:  &mockStore{},
		worker: newTestWorker(&mockStore{}),
		spa: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(spaMarker))
		}),
	}
	registerRoutes(mux, api)
	// A plugin route, mounted the way a plugin mounts it: on the same mux, at the root.
	mux.HandleFunc("/webhooks", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(pluginRouteMarker))
	})
	return mux
}

func serveCatchAll(mux *http.ServeMux, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(`{"url":"https://example.invalid"}`))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAWrongPluginRouteIsA404AndNotTheWebUI(t *testing.T) {
	mux := newCatchAllMux()
	bearer := map[string]string{"Authorization": "Bearer cleat_sk_0123456789abcdef"}
	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
	}{
		{"the issue's POST, with a key", http.MethodPost, "/plugins/notifications/webhooks", bearer},
		{"the issue's GET, with a key", http.MethodGet, "/notifications/webhooks", bearer},
		{"a GET with an operator key", http.MethodGet, "/notifications/webhooks", map[string]string{"Authorization": "bearer CLEAT_OP_0123456789abcdef"}},
		{"a GET with the X-Cleat-API-Key header", http.MethodGet, "/notifications/webhooks", map[string]string{"X-Cleat-API-Key": "cleat_sk_0123456789abcdef"}},
		{"a POST with no key at all", http.MethodPost, "/plugins/notifications/webhooks", nil},
		{"a PUT", http.MethodPut, "/notifications/webhooks", nil},
		{"a DELETE", http.MethodDelete, "/notifications/webhooks", nil},
		{"a GET that asks for JSON", http.MethodGet, "/notifications/webhooks", map[string]string{"Accept": "application/json"}},
		{"a GET that asks for JSON with a quality list", http.MethodGet, "/notifications/webhooks", map[string]string{"Accept": "application/json, text/plain;q=0.5"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := serveCatchAll(mux, c.method, c.path, c.headers)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s = %d, want 404 (a wrong route answered with the web UI reads as success to a client that checks only the status): %.80q",
					c.method, c.path, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), spaMarker) {
				t.Fatalf("%s %s was answered with the web UI", c.method, c.path)
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "not found" {
				t.Errorf("the 404 body is %q, want the same {\"error\":\"not found\"} an unmatched /api/ path gets", rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
		})
	}
}

// CONTROLS: the web UI must keep working, or a 404 for everything would pass the test above.
func TestTheWebUIStillLoadsForABrowser(t *testing.T) {
	mux := newCatchAllMux()
	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
	}{
		{"a client-side route, browser Accept", http.MethodGet, "/workflows/wf-1", map[string]string{"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"}},
		{"a client-side route, no Accept", http.MethodGet, "/workflows/wf-1", nil},
		{"the root, as a probe or a browser", http.MethodGet, "/", nil},
		{"an asset request that accepts anything", http.MethodGet, "/assets/index.js", map[string]string{"Accept": "*/*"}},
		{"an Accept naming both JSON and HTML", http.MethodGet, "/workflows/wf-1", map[string]string{"Accept": "application/json, text/html"}},
		{"HEAD of a client-side route", http.MethodHead, "/workflows/wf-1", nil},
		// Behind a proxy that does basic auth (nginx auth_basic, Traefik basicauth) the BROWSER resends Authorization: Basic on every navigation and
		// asset; behind oauth2-proxy with --pass-authorization-header the proxy adds a Bearer JWT to every upstream request. Neither is a cleat key,
		// and a 404 for either would take the whole UI down.
		{"a client-side route behind basic auth", http.MethodGet, "/workflows/wf-1", map[string]string{"Authorization": "Basic dXNlcjpwYXNz", "Accept": "text/html"}},
		{"an asset behind basic auth", http.MethodGet, "/assets/index.js", map[string]string{"Authorization": "Basic dXNlcjpwYXNz", "Accept": "*/*"}},
		{"a client-side route behind a proxy that forwards a JWT", http.MethodGet, "/workflows/wf-1", map[string]string{"Authorization": "Bearer eyJhbGciOiJSUzI1NiJ9.e30.sig", "Accept": "text/html"}},
		{"the root behind a proxy that forwards a JWT", http.MethodGet, "/", map[string]string{"Authorization": "Bearer eyJhbGciOiJSUzI1NiJ9.e30.sig"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := serveCatchAll(mux, c.method, c.path, c.headers)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s = %d, want 200 from the web UI", c.method, c.path, rec.Code)
			}
			if c.method != http.MethodHead && !strings.Contains(rec.Body.String(), spaMarker) {
				t.Fatalf("%s %s did not reach the web UI: %q", c.method, c.path, rec.Body.String())
			}
		})
	}
}

// And the plugin's own route, claimed by a handler, still wins over the catch-all, with and without a key, so the 404 above is about the PATH.
func TestARealPluginRouteStillReachesItsHandler(t *testing.T) {
	mux := newCatchAllMux()
	for _, headers := range []map[string]string{nil, {"Authorization": "Bearer cleat_sk_0123456789abcdef"}, {"Accept": "application/json"}} {
		rec := serveCatchAll(mux, http.MethodPost, "/webhooks", headers)
		if rec.Code != http.StatusOK || rec.Body.String() != pluginRouteMarker {
			t.Errorf("POST /webhooks with headers %v = %d %q, want the plugin's handler", headers, rec.Code, rec.Body.String())
		}
	}
}
