package backendkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

const handshakeTenant = "tenant"
const replayPath = "/api/admin/tenants"
const confirmPath = replayPath + "/" + handshakeTenant + "/confirm"

type handshakeTransport struct {
	role string
	next http.RoundTripper
}

func (r handshakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Test-Transport", r.role)
	return r.next.RoundTrip(req)
}

func handshakeClients(t *testing.T, handler http.HandlerFunc) (*Provisioner, *Client) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			if strings.Contains(strings.ToLower(name), "force") {
				t.Error("unexpected force header")
			}
		}
		if r.URL.RawQuery != "" {
			t.Error("unexpected query")
		}
		role := "tenant"
		if r.Method == http.MethodPost {
			role = "operator"
			if r.Header.Get("Authorization") != "Bearer synthetic-operator" {
				t.Error("incorrect operator credential")
			}
		}
		if r.Header.Get("Test-Transport") != role {
			t.Error("wrong transport")
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client := func(role string) *Client {
		return &Client{BaseURL: server.URL, APIKey: "synthetic-" + role,
			HTTPClient: &http.Client{Transport: handshakeTransport{role, server.Client().Transport}}}
	}
	return NewProvisioner(client("operator")), client("tenant")
}

func runHandshake(t *testing.T, p *Provisioner, base *Client, store KeyStore) (Tenant, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return p.EnsureAndConfirm(ctx, TenantRequest{TenantID: handshakeTenant, OrgName: "org"}, store, base)
}

func replayReply(w http.ResponseWriter, key string) {
	reply := ensureTenantReply{Outcome: "found"}
	reply.Tenant.TenantID = handshakeTenant
	if key != "" {
		reply.Key = &struct {
			KeyID           string `json:"key_id"`
			Secret          string `json:"secret"`
			ValidForSeconds int64  `json:"valid_for_seconds"`
		}{key, "synthetic-" + key, 60}
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func confirmTarget(t *testing.T, r *http.Request) string {
	t.Helper()
	var req struct {
		KeyID string `json:"key_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		t.Error("invalid confirm body")
	}
	return req.KeyID
}

func recordAfterHandshake(t *testing.T, store KeyStore) KeyRecord {
	t.Helper()
	rec, err := store.Load(context.Background(), handshakeTenant)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestHandshakeTenantKeyRequestsCarryCallerTrace(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	traceparent := regexp.MustCompile("^00-" + traceID + "-[0-9a-f]{16}-01$")
	for _, tc := range []struct {
		name    string
		inbound string
	}{
		{name: "caller trace", inbound: "00-" + traceID + "-00f067aa0ba902b7-01"},
		{name: "no caller trace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var store memoryKeyStore
			mustStoreKeyRecord(t, &store, handshakeTenant, 0, KeyRecord{
				Current:  &StoredKey{KeyID: "current", Secret: "synthetic-current", Confirmed: true},
				Retiring: "retiring",
			})
			var mu sync.Mutex
			var requests []string
			p, base := handshakeClients(t, func(w http.ResponseWriter, r *http.Request) {
				request := r.Method + " " + r.URL.Path
				mu.Lock()
				requests = append(requests, request)
				mu.Unlock()

				switch request {
				case "POST " + replayPath:
					replayReply(w, "")
				case "DELETE /api/keys/retiring", "GET /api/keys":
					headers := r.Header.Values("traceparent")
					if tc.inbound == "" {
						if len(headers) != 0 {
							t.Errorf("%s sent traceparent without a caller trace: %q", request, headers)
						}
					} else if len(headers) != 1 || !traceparent.MatchString(headers[0]) ||
						strings.HasSuffix(headers[0], "-0000000000000000-01") {
						t.Errorf("%s traceparent = %q, want a valid header carrying %s", request, headers, traceID)
					}
					w.WriteHeader(http.StatusOK)
				default:
					t.Errorf("unexpected request %s", request)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if tc.inbound != "" {
				ctx = plugin.WithInboundTraceparent(ctx, tc.inbound)
			}
			if _, err := p.EnsureAndConfirm(ctx, TenantRequest{TenantID: handshakeTenant, OrgName: "org"}, &store, base); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"DELETE /api/keys/retiring", "POST " + replayPath, "GET /api/keys"}; !reflect.DeepEqual(requests, want) {
				t.Fatalf("requests = %v, want %v", requests, want)
			}
		})
	}
}

func TestHandshakeRejectsIncompleteFreshKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		keyID  string
		secret string
	}{
		{name: "missing key ID", secret: "synthetic-fresh"},
		{name: "missing secret", keyID: "fresh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var backing memoryKeyStore
			store := &handshakeStore{KeyStore: &backing, swap: func(context.Context, string, uint64, KeyRecord) (bool, error) {
				t.Error("attempted to publish an incomplete key")
				return false, errors.New("unexpected key store write")
			}}
			p, base := handshakeClients(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != replayPath {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fmt.Fprintf(w, `{"outcome":"created","tenant":{"tenant_id":%q},"key":{"key_id":%q,"secret":%q,"valid_for_seconds":60}}`,
					handshakeTenant, tc.keyID, tc.secret)
			})
			_, err := runHandshake(t, p, base, store)
			if err == nil || err.Error() != "backendkit: provisioning returned an incomplete key" {
				t.Fatalf("EnsureAndConfirm error = %v, want incomplete key error", err)
			}
		})
	}
}

func TestHandshakeRacingReplays(t *testing.T) {
	for _, three := range []bool{false, true} {
		t.Run(fmt.Sprintf("three_way_%t", three), func(t *testing.T) {
			var store memoryKeyStore
			var mu sync.Mutex
			var issued int
			var provisional, permanent string
			var confirms []string
			held := make(chan struct{})
			replayHeld := make(chan struct{})
			replayRelease := make(chan struct{})
			unblockReplay := sync.OnceFunc(func() { close(replayRelease) })
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			p, base := handshakeClients(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case replayPath:
					mu.Lock()
					issued++
					key := strconv.Itoa(issued)
					provisional = key
					mu.Unlock()
					if key == "1" {
						if three {
							close(replayHeld)
							<-replayRelease
						} else {
							close(held)
							<-release
						}
					}
					replayReply(w, key)
				case confirmPath:
					key := confirmTarget(t, r)
					if key == "1" && three {
						close(held)
						<-release
					}
					mu.Lock()
					defer mu.Unlock()
					confirms = append(confirms, key)
					if key == provisional || key == permanent {
						permanent = key
						w.WriteHeader(http.StatusOK)
					} else {
						w.WriteHeader(http.StatusConflict)
						fmt.Fprint(w, `{"reason":"no_provisional_key"}`)
					}
				default:
					t.Error("unexpected route")
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			defer unblock()
			defer unblockReplay()
			first := make(chan error, 1)
			go func() { _, err := runHandshake(t, p, base, &store); first <- err }()
			firstBarrier := held
			if three {
				firstBarrier = replayHeld
			}
			select {
			case <-firstBarrier:
			case <-time.After(3 * time.Second):
				t.Fatal("first request never reached barrier")
			}
			if three {
				// Both contenders load v0 before the first replay publishes.
				// Run their POSTs while the first published key awaits confirm.
				loaded := make(chan struct{}, 2)
				resume := make(chan struct{})
				gate := sync.OnceFunc(func() { close(resume) })
				defer gate()
				wrapped := &handshakeStore{KeyStore: &store, load: func(ctx context.Context, id string) (KeyRecord, error) {
					rec, err := store.Load(ctx, id)
					loaded <- struct{}{}
					<-resume
					return rec, err
				}}
				contenders := make(chan error, 2)
				for range 2 {
					go func() { _, err := runHandshake(t, p, base, wrapped); contenders <- err }()
				}
				for range 2 {
					select {
					case <-loaded:
					case <-time.After(3 * time.Second):
						t.Fatal("contender never loaded")
					}
				}
				unblockReplay()
				select {
				case <-held:
				case <-time.After(3 * time.Second):
					t.Fatal("first confirm never reached barrier")
				}
				gate()
				for range 2 {
					if err := <-contenders; !errors.Is(err, ErrConcurrentProvision) {
						t.Fatalf("contender = %v", err)
					}
				}
				unblock()
				if err := <-first; err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := runHandshake(t, p, base, &store); err != nil {
					t.Fatal(err)
				}
				unblock()
				if err := <-first; !errors.Is(err, ErrConcurrentProvision) {
					t.Fatalf("first replay = %v", err)
				}
			}
			want, version, targets := "2", uint64(2), []string{"2"}
			if three {
				want, version, targets = "4", 3, []string{"1", "4"}
			}
			rec := recordAfterHandshake(t, &store)
			mu.Lock()
			defer mu.Unlock()
			if rec.Version != version || storedKeyID(rec.Current) != want || !rec.Current.Confirmed ||
				permanent != want || !reflect.DeepEqual(confirms, targets) {
				t.Fatalf("record %v, permanent ID %s, confirms %v", rec, permanent, confirms)
			}
		})
	}
}

type handshakeStore struct {
	KeyStore
	load func(context.Context, string) (KeyRecord, error)
	swap func(context.Context, string, uint64, KeyRecord) (bool, error)
}

func (s *handshakeStore) Load(ctx context.Context, id string) (KeyRecord, error) {
	if s.load != nil {
		return s.load(ctx, id)
	}
	return s.KeyStore.Load(ctx, id)
}

func (s *handshakeStore) CompareAndSwap(ctx context.Context, id string, v uint64, next KeyRecord) (bool, error) {
	if s.swap != nil {
		return s.swap(ctx, id, v, next)
	}
	return s.KeyStore.CompareAndSwap(ctx, id, v, next)
}

func TestHandshakeRecoveryAndHistory(t *testing.T) {
	for _, name := range []string{"history", "recovery", "recovery_retiring"} {
		t.Run(name, func(t *testing.T) {
			var store memoryKeyStore
			rec := KeyRecord{Current: &StoredKey{KeyID: "old", Secret: "synthetic-old", Confirmed: name == "history", Recovery: name != "history"}}
			if name == "recovery_retiring" {
				rec.Retiring = "retiring"
			}
			mustStoreKeyRecord(t, &store, handshakeTenant, 0, rec)
			var mu sync.Mutex
			var trace []string
			p, base := handshakeClients(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				trace = append(trace, r.Method+" "+r.URL.Path)
				switch {
				case r.Method == "POST" && r.URL.Path == replayPath:
					replayReply(w, "")
				case r.Method == "GET" && r.URL.Path == "/api/keys":
					if r.Header.Get("Authorization") != "Bearer synthetic-old" {
						t.Error("incorrect probe credential")
					}
					rows := make([]map[string]string, 200)
					for i := range rows {
						rows[i] = map[string]string{"key_id": strconv.Itoa(i)}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"keys": rows})
				default:
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			tenant, err := runHandshake(t, p, base, &store)
			mu.Lock()
			defer mu.Unlock()
			if name == "history" {
				want := []string{"POST " + replayPath, "GET /api/keys"}
				if err != nil || tenant.ID != handshakeTenant || !reflect.DeepEqual(trace, want) {
					t.Fatalf("history replay = %v, %v, trace %v", tenant, err, trace)
				}
			} else if !errors.Is(err, ErrRecoveryInProgress) || len(trace) != 0 {
				t.Fatalf("recovery replay = %v, trace %v", err, trace)
			}
			rec.Version = 1
			if now := recordAfterHandshake(t, &store); !reflect.DeepEqual(now, rec) {
				t.Fatalf("unexpected write: %v", now)
			}
		})
	}
}

type handshakeStep struct {
	method, path string
	status       int
	key          string
	before       func()
}

func scriptedHandshake(t *testing.T, steps []handshakeStep) (*Provisioner, *Client, func()) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	p, base := handshakeClients(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if n >= len(steps) {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		step := steps[n]
		n++
		if r.Method != step.method || r.URL.EscapedPath() != step.path {
			t.Errorf("request %d = %s %s, want %s %s", n, r.Method, r.URL.EscapedPath(), step.method, step.path)
		}
		if step.method != "POST" && r.Header.Get("Authorization") != "Bearer synthetic-"+step.key {
			t.Error("incorrect tenant credential")
		}
		if step.path == confirmPath && confirmTarget(t, r) != step.key {
			t.Error("incorrect confirm target")
		}
		if step.before != nil {
			step.before()
		}
		if step.status != 0 {
			w.WriteHeader(step.status)
			if step.path == confirmPath && step.status == 409 {
				fmt.Fprint(w, `{"reason":"no_provisional_key"}`)
			} else {
				fmt.Fprint(w, `{"error":"scripted refusal"}`)
			}
		} else if step.path == replayPath {
			replayReply(w, step.key)
		}
	})
	return p, base, func() {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if n != len(steps) {
			t.Errorf("observed %d of %d requests", n, len(steps))
		}
	}
}

func TestHandshakeRetirementAndCrashRecovery(t *testing.T) {
	for _, name := range []string{"before_confirm", "after_confirm", "delete_200", "delete_404", "delete_401", "no_current", "clear_race"} {
		t.Run(name, func(t *testing.T) {
			var store memoryKeyStore
			seed := KeyRecord{Current: &StoredKey{KeyID: "old", Secret: "synthetic-old"}, Retiring: "ret/old",
				Pending: &StoredKey{KeyID: "pending", Secret: "synthetic-pending"}, Rotation: &RotationIntent{ID: "rotation"}}
			var steps []handshakeStep
			version := uint64(3)
			key := "fresh"
			if name == "after_confirm" || name == "before_confirm" {
				seed.Retiring = ""
			}
			if name == "no_current" {
				seed.Current = nil
			}
			if status, ok := map[string]int{"delete_200": 200, "delete_404": 404, "delete_401": 401, "clear_race": 200}[name]; ok {
				step := handshakeStep{"DELETE", "/api/keys/ret%2Fold", status, "old", nil}
				if name == "clear_race" {
					step.before = func() {
						next := seed
						next.Retiring = ""
						next.Rotation = nil
						if won, err := store.CompareAndSwap(context.Background(), handshakeTenant, 1, next); !won || err != nil {
							t.Error("competing clear failed")
						}
					}
				}
				steps = append(steps, step)
				if status != 401 {
					version++
				}
			}
			mustStoreKeyRecord(t, &store, handshakeTenant, 0, seed)
			if name == "after_confirm" {
				key = "old"
				version = 2
				steps = append(steps, handshakeStep{"POST", replayPath, 0, "", nil}, handshakeStep{"GET", "/api/keys", 0, "old", nil})
			} else {
				steps = append(steps, handshakeStep{"POST", replayPath, 0, key, func() {
					if version == 4 {
						now, _ := store.Load(context.Background(), handshakeTenant)
						if now.Version != 2 || now.Retiring != "" || now.Rotation != nil ||
							!reflect.DeepEqual(now.Pending, seed.Pending) || !reflect.DeepEqual(now.Current, seed.Current) {
							t.Errorf("retirement clear = %v", now)
						}
					}
				}})
			}
			steps = append(steps, handshakeStep{"POST", confirmPath, 0, key, func() {
				now, _ := store.Load(context.Background(), handshakeTenant)
				if now.Version != version-1 || storedKeyID(now.Current) != key || now.Current.Confirmed {
					t.Errorf("confirm ran before publication: %v", now)
				}
			}})
			p, base, done := scriptedHandshake(t, steps)
			defer done()
			if _, err := runHandshake(t, p, base, &store); err != nil {
				t.Fatal(err)
			}
			now := recordAfterHandshake(t, &store)
			if now.Version != version || storedKeyID(now.Current) != key || !now.Current.Confirmed {
				t.Fatalf("settled record = %v", now)
			}
			if name != "after_confirm" && (now.Pending != nil || now.Retiring != "" || now.Rotation != nil) {
				t.Fatalf("fresh publication retained stale rotation: %v", now)
			}
		})
	}
}

func TestHandshakeTenantRefusalsAndRetries(t *testing.T) {
	for _, test := range []struct {
		name     string
		retiring bool
		steps    []handshakeStep
		want     error
		status   int
		version  uint64
	}{
		{"probe_403", false, []handshakeStep{{"POST", replayPath, 0, "", nil}, {"GET", "/api/keys", 403, "old", nil}}, ErrKeyManagementUnavailable, 403, 1},
		{"probe_501", false, []handshakeStep{{"POST", replayPath, 0, "", nil}, {"GET", "/api/keys", 501, "old", nil}}, ErrKeyManagementUnavailable, 501, 1},
		{"delete_403", true, []handshakeStep{{"DELETE", "/api/keys/retiring", 403, "old", nil}}, ErrKeyManagementUnavailable, 403, 1},
		{"delete_501", true, []handshakeStep{{"DELETE", "/api/keys/retiring", 501, "old", nil}}, ErrKeyManagementUnavailable, 501, 1},
		{"probe_401", false, []handshakeStep{{"POST", replayPath, 0, "", nil}, {"GET", "/api/keys", 401, "old", nil}}, ErrTenantKeyLost, 0, 1},
		{"operator_401", false, []handshakeStep{{"POST", replayPath, 401, "", nil}}, nil, 401, 1},
		{"confirm_401", false, []handshakeStep{{"POST", replayPath, 0, "fresh", nil}, {"POST", confirmPath, 401, "fresh", nil}}, nil, 401, 2},
		{"confirm_lost", false, []handshakeStep{{"POST", replayPath, 0, "", nil}, {"GET", "/api/keys", 0, "old", nil}, {"POST", confirmPath, 409, "old", nil}}, ErrTenantKeyLost, 0, 1},
		{"probe_204", false, []handshakeStep{{"POST", replayPath, 0, "", nil}, {"GET", "/api/keys", 204, "old", nil}}, nil, 204, 1},
		{"same_key_retries", false, []handshakeStep{{"POST", replayPath, 0, "", nil}, {"GET", "/api/keys", 503, "old", nil}, {"GET", "/api/keys", 0, "old", nil}, {"POST", confirmPath, 502, "old", nil}, {"POST", confirmPath, 0, "old", nil}}, nil, 0, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			var store memoryKeyStore
			seed := KeyRecord{Current: &StoredKey{KeyID: "old", Secret: "synthetic-old"}, Pending: &StoredKey{KeyID: "pending"}, Retiring: "retiring"}
			if !test.retiring {
				seed.Retiring = ""
			}
			mustStoreKeyRecord(t, &store, handshakeTenant, 0, seed)
			p, base, done := scriptedHandshake(t, test.steps)
			defer done()
			_, err := runHandshake(t, p, base, &store)
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("got %v, want %v", err, test.want)
			}
			if test.status != 0 {
				var up *UpstreamStatusError
				if !errors.As(err, &up) || up.Status != test.status || test.status != 204 && !strings.Contains(string(up.Body), "scripted refusal") {
					t.Fatalf("wrong upstream refusal: %v", err)
				}
			}
			if test.want == nil && test.status == 0 && err != nil {
				t.Fatal(err)
			}
			if errors.Is(err, ErrTenantKeyLost) {
				var loss *TenantKeyLostError
				if !errors.As(err, &loss) || !reflect.DeepEqual(loss.KeyIDs, []string{"old", "pending"}) || strings.Contains(err.Error(), seed.Current.Secret) {
					t.Fatal("incorrect loss detail")
				}
			}
			if now := recordAfterHandshake(t, &store); now.Version != test.version {
				t.Fatalf("unexpected store version: %v", now)
			}
		})
	}
}

func TestHandshakeUnauthorizedReload(t *testing.T) {
	for _, method := range []string{"GET", "DELETE"} {
		for _, change := range []string{"new_version", "row_loss", "read_error"} {
			t.Run(method+"_"+change, func(t *testing.T) {
				var store memoryKeyStore
				seed := KeyRecord{Current: &StoredKey{KeyID: "old", Secret: "synthetic-old", Confirmed: true}}
				path := "/api/keys"
				if method == "DELETE" {
					seed.Retiring = "retiring"
					path += "/retiring"
				}
				mustStoreKeyRecord(t, &store, handshakeTenant, 0, seed)
				readErr := errors.New("injected reload error")
				wrapped := &handshakeStore{KeyStore: &store}
				loads := 0
				wrapped.load = func(ctx context.Context, id string) (KeyRecord, error) {
					loads++
					if change == "read_error" && loads == 2 {
						return KeyRecord{}, readErr
					}
					return store.Load(ctx, id)
				}
				var steps []handshakeStep
				if method == "GET" {
					steps = append(steps, handshakeStep{"POST", replayPath, 0, "", nil})
				}
				steps = append(steps, handshakeStep{method, path, 401, "old", func() {
					switch change {
					case "new_version":
						next := seed
						next.Retiring = ""
						if won, err := store.CompareAndSwap(context.Background(), handshakeTenant, 1, next); !won || err != nil {
							t.Error("move failed")
						}
					case "row_loss":
						store.loseRow(handshakeTenant)
					}
				}})
				if change != "read_error" {
					steps = append(steps, handshakeStep{"POST", replayPath, 0, "", nil})
				}
				if change == "new_version" {
					steps = append(steps, handshakeStep{"GET", "/api/keys", 0, "old", nil})
				}
				p, base, done := scriptedHandshake(t, steps)
				defer done()
				_, err := runHandshake(t, p, base, wrapped)
				want := map[string]error{"row_loss": ErrTenantKeyLost, "read_error": readErr}[change]
				if !errors.Is(err, want) {
					t.Fatalf("reload result = %v, want %v", err, want)
				}
			})
		}
	}
}

func TestHandshakeReconcilesWrites(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failAt      uint64
		mode        string
		wantVersion uint64
		want        error
		confirm     bool
	}{
		{"publication_before_commit", 0, "before", 0, nil, false},
		{"publication_after_commit", 0, "after", 2, nil, true},
		{"publication_competing_key", 0, "competing", 1, ErrConcurrentProvision, false},
		{"publication_later_version", 0, "later", 2, ErrConcurrentProvision, false},
		{"publication_read_failed", 0, "read_error", 0, nil, false},
		{"mark_before_commit", 1, "before", 1, nil, true},
		{"mark_after_commit", 1, "after", 2, nil, true},
		{"mark_superseded", 1, "competing", 2, nil, true},
		{"mark_row_lost", 1, "lost", 1, nil, true},
		{"mark_known_loss", 1, "known_loss", 2, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var store memoryKeyStore
			storeErr := errors.New("injected write error")
			readErr := errors.New("injected reconciliation error")
			writeFailed := false
			wrapped := &handshakeStore{KeyStore: &store}
			wrapped.load = func(ctx context.Context, id string) (KeyRecord, error) {
				if writeFailed && tc.mode == "read_error" {
					return KeyRecord{}, readErr
				}
				return store.Load(ctx, id)
			}
			wrapped.swap = func(ctx context.Context, id string, v uint64, next KeyRecord) (bool, error) {
				if v != tc.failAt {
					return store.CompareAndSwap(ctx, id, v, next)
				}
				writeFailed = true
				switch tc.mode {
				case "after":
					mustStoreKeyRecord(t, &store, id, v, next)
				case "competing", "later", "known_loss":
					// Same ID with a different secret cannot establish publication.
					other := KeyRecord{Current: &StoredKey{KeyID: "fresh", Secret: "synthetic-other", Confirmed: true}}
					mustStoreKeyRecord(t, &store, id, v, other)
					if tc.mode == "later" {
						mustStoreKeyRecord(t, &store, id, v+1, other)
					}
					if tc.mode == "known_loss" {
						return false, nil
					}
				case "lost":
					store.loseRow(id)
				}
				return false, storeErr
			}
			steps := []handshakeStep{{"POST", replayPath, 0, "fresh", nil}}
			if tc.confirm {
				steps = append(steps, handshakeStep{"POST", confirmPath, 0, "fresh", nil})
			}
			if tc.mode == "lost" {
				steps = append(steps, handshakeStep{"POST", replayPath, 0, "", nil})
			}
			p, base, done := scriptedHandshake(t, steps)
			defer done()
			_, err := runHandshake(t, p, base, wrapped)
			want := tc.want
			if tc.mode == "before" || tc.mode == "lost" || tc.mode == "read_error" {
				want = storeErr
			}
			if !errors.Is(err, want) || tc.mode == "read_error" && !errors.Is(err, readErr) {
				t.Fatalf("write result = %v, want %v", err, want)
			}
			now := recordAfterHandshake(t, &store)
			if now.Version != tc.wantVersion {
				t.Fatalf("unexpected record version: %v", now)
			}
			if tc.mode == "competing" || tc.mode == "later" || tc.mode == "known_loss" {
				if now.Current == nil || now.Current.Secret != "synthetic-other" || !now.Current.Confirmed {
					t.Fatal("competing record overwritten")
				}
			}
			if tc.mode == "lost" {
				if _, err := runHandshake(t, p, base, wrapped); !errors.Is(err, ErrTenantKeyLost) {
					t.Fatalf("retry after row loss = %v", err)
				}
			}
		})
	}
}

func TestHandshakeValidatesBeforeLoad(t *testing.T) {
	for _, name := range []string{"nil_store", "nil_base", "missing_deadline", "reserved", "invalid_tenant"} {
		t.Run(name, func(t *testing.T) {
			p, base, done := scriptedHandshake(t, nil)
			defer done()
			var store KeyStore = &handshakeStore{load: func(context.Context, string) (KeyRecord, error) {
				t.Error("invalid input reached Load")
				return KeyRecord{}, errors.New("unexpected Load")
			}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			req := TenantRequest{TenantID: handshakeTenant, OrgName: "org"}
			switch name {
			case "nil_store":
				store = nil
			case "nil_base":
				base = nil
			case "missing_deadline":
				ctx = context.Background()
			case "reserved":
				req.KeyDescription = rotationDescriptionPrefix + "private"
			case "invalid_tenant":
				req.TenantID = ""
			}
			if _, err := p.EnsureAndConfirm(ctx, req, store, base); err == nil || strings.Contains(err.Error(), "private") {
				t.Fatal("incorrect validation result")
			}
		})
	}
}

func TestHandshakeDeadlineBoundsRepeatedConfirmConflicts(t *testing.T) {
	var store memoryKeyStore
	p, base := handshakeClients(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case replayPath:
			replayReply(w, "fresh")
		case confirmPath:
			if confirmTarget(t, r) != "fresh" {
				t.Error("incorrect confirm target")
			}
			w.WriteHeader(409)
			fmt.Fprint(w, `{"reason":"no_provisional_key"}`)
		default:
			t.Error("unexpected request")
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := p.EnsureAndConfirm(ctx, TenantRequest{TenantID: handshakeTenant, OrgName: "org"}, &store, base)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline result = %v", err)
	}
	if now := recordAfterHandshake(t, &store); now.Version == 0 || now.Current.Confirmed {
		t.Fatalf("unexpected record: %v", now)
	}
}
