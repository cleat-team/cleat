package backendkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type rotationTransport func(*http.Request) (*http.Response, error)

func (f rotationTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fakeRotationKey struct {
	KeyInfo
	secret  string
	expires time.Time
}

type rotationCall struct {
	replica, method, target, caller string
}

type rotationWorker struct {
	t                   *testing.T
	mu                  sync.Mutex
	keys                map[string]fakeRotationKey
	history             []string // newest first
	calls               []rotationCall
	legacy              bool
	mints               int
	clock               func() time.Time
	allowDeadRecoveryID string
}

func (w *rotationWorker) add(id, status, description string, provisional bool) fakeRotationKey {
	if provisional && status == "active" {
		status = "provisional"
	}
	k := fakeRotationKey{KeyInfo: KeyInfo{KeyID: id, Status: status, Description: description, Provisional: provisional}, secret: "test-credential-" + id}
	w.keys[id] = k
	w.history = append([]string{id}, w.history...)
	return k
}

func (k fakeRotationKey) live() bool {
	return k.Status == "active" || k.Status == "provisional"
}

func rotationResponse(status int, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(body))), Header: make(http.Header)}, nil
}

func (w *rotationWorker) serve(replica string, req *http.Request, refusal int) (*http.Response, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireRecoveryKeys()
	if req.URL.Query().Has("force") {
		w.t.Error("rotation sent force")
	}
	id := strings.TrimPrefix(req.URL.Path, "/api/keys/")
	var caller string
	live := 0
	for _, k := range w.keys {
		if req.Header.Get("Authorization") == "Bearer "+k.secret {
			caller = k.KeyID
		}
		if k.live() {
			live++
		}
	}
	w.calls = append(w.calls, rotationCall{replica, req.Method, id, caller})
	if refusal != 0 {
		reason := ""
		if refusal == http.StatusConflict {
			reason = "last_key"
		}
		return rotationResponse(refusal, map[string]string{"reason": reason})
	}
	if !w.keys[caller].live() {
		return rotationResponse(http.StatusUnauthorized, nil)
	}
	switch req.Method {
	case http.MethodGet:
		if req.URL.RawQuery == "" && caller != "A" {
			// Verification depends only on authentication and status.
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("unreadable list"))}, nil
		}
		page := KeyList{Keys: []KeyInfo{}, LiveOnly: !w.legacy && req.URL.Query().Get("live") == "true"}
		for _, id := range w.history {
			k := w.keys[id]
			if page.LiveOnly && !k.live() {
				continue
			}
			page.Keys = append(page.Keys, k.KeyInfo)
			if !page.LiveOnly && len(page.Keys) == 200 {
				break
			}
		}
		return rotationResponse(http.StatusOK, page)
	case http.MethodPost:
		if live >= 25 {
			return rotationResponse(http.StatusConflict, map[string]string{"reason": "key_limit"})
		}
		var mint MintKeyRequest
		if err := json.NewDecoder(req.Body).Decode(&mint); err != nil {
			w.t.Error("invalid mint request")
			return rotationResponse(http.StatusBadRequest, nil)
		}
		w.mints++
		k := w.add(fmt.Sprintf("mint-%d", w.mints), "active", mint.Description, false)
		return rotationResponse(http.StatusCreated, struct {
			Key any `json:"key"`
		}{struct {
			KeyInfo
			Secret string `json:"secret"`
		}{k.KeyInfo, k.secret}})
	case http.MethodDelete:
		k, exists := w.keys[id]
		if !exists {
			return rotationResponse(http.StatusNotFound, nil)
		}
		already := k.Status == "revoked"
		if live == 1 && k.live() {
			return rotationResponse(http.StatusConflict, map[string]string{"reason": "last_key"})
		}
		k.Status = "revoked"
		w.keys[id] = k
		return rotationResponse(http.StatusOK, RevokeKeyResult{KeyID: id, Revoked: true, AlreadyRevoked: already})
	default:
		w.t.Error("unexpected key request method")
		return rotationResponse(http.StatusMethodNotAllowed, nil)
	}
}

type rotationStore struct {
	*memoryKeyStore
	worker *rotationWorker
	before func(uint64, KeyRecord) (bool, error)
	after  func(KeyRecord) error
	load   func(context.Context) error
}

func (s *rotationStore) Load(ctx context.Context, id string) (KeyRecord, error) {
	if s.load != nil {
		if err := s.load(ctx); err != nil {
			return KeyRecord{}, err
		}
	}
	return s.memoryKeyStore.Load(ctx, id)
}

func (s *rotationStore) CompareAndSwap(ctx context.Context, id string, expect uint64, next KeyRecord) (bool, error) {
	if s.before != nil {
		proceed, err := s.before(expect, next)
		if !proceed {
			return false, err
		}
	}
	won, err := s.memoryKeyStore.CompareAndSwap(ctx, id, expect, next)
	if won {
		s.worker.assertCurrent(next)
		if s.after != nil {
			return won, s.after(next)
		}
	}
	return won, err
}

func (w *rotationWorker) assertCurrent(rec KeyRecord) {
	w.mu.Lock()
	defer w.mu.Unlock()
	k := w.keys[storedKeyID(rec.Current)]
	allowedDead := rec.Current != nil && rec.Current.Recovery && rec.Current.KeyID == w.allowDeadRecoveryID
	if rec.Current == nil || (!k.live() && !allowedDead) || k.secret != rec.Current.Secret || (k.Provisional && !rec.Current.Recovery) {
		w.t.Errorf("Current %q does not hold a live permanent credential", storedKeyID(rec.Current))
	}
}

type rotationFixture struct {
	*rotationWorker
	store *rotationStore
	ctx   context.Context
	now   time.Time
}

func newRotationFixture(t *testing.T, recovery bool) *rotationFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	worker := &rotationWorker{t: t, keys: make(map[string]fakeRotationKey)}
	a := worker.add("A", "active", "", recovery)
	store := &rotationStore{memoryKeyStore: &memoryKeyStore{}, worker: worker}
	_, err := store.CompareAndSwap(ctx, "tenant", 0, KeyRecord{Current: &StoredKey{KeyID: a.KeyID, Secret: a.secret, Confirmed: !recovery, Recovery: recovery}})
	if err != nil {
		t.Fatal(err)
	}
	return &rotationFixture{rotationWorker: worker, store: store, ctx: ctx, now: time.Unix(1000, 0)}
}

type rotationRequestHook func(*http.Request, func(int) (*http.Response, error)) (*http.Response, error)

func (f *rotationFixture) rotate(replica string, offset time.Duration, hook rotationRequestHook) error {
	return f.run(f.ctx, replica, offset, RotateOptions{Lease: time.Second}, hook)
}

func (f *rotationFixture) run(ctx context.Context, replica string, offset time.Duration, opt RotateOptions, hook rotationRequestHook) error {
	return (&Provisioner{}).rotateKey(ctx, "tenant", f.store, f.client(replica, hook), opt, func() time.Time { return f.now.Add(offset) })
}

func (f *rotationFixture) client(replica string, hook rotationRequestHook) *Client {
	return &Client{BaseURL: "http://worker.test", HTTPClient: &http.Client{Transport: rotationTransport(func(req *http.Request) (*http.Response, error) {
		send := func(refusal int) (*http.Response, error) { return f.serve(replica, req, refusal) }
		if hook != nil {
			return hook(req, send)
		}
		return send(0)
	})}}
}

func (f *rotationFixture) record() KeyRecord {
	f.t.Helper()
	rec, err := f.store.Load(f.ctx, "tenant")
	if err != nil {
		f.t.Fatal(err)
	}
	return rec
}

func (f *rotationFixture) finished(want string) {
	f.t.Helper()
	rec := f.record()
	f.assertCurrent(rec)
	if rec.Current.KeyID != want || !rec.Current.Confirmed || rec.Current.Recovery || rec.Pending != nil ||
		rec.Retiring != "" || rec.Rotation != nil || f.keys["A"].Status != "revoked" {
		f.t.Errorf("rotation did not finish with %s and retire A (Current %s, A %s, version %d)", want, rec.Current.KeyID, f.keys["A"].Status, rec.Version)
	}
}

func (f *rotationFixture) requireCalls(replica string, want ...string) {
	f.t.Helper()
	var got []string
	for _, call := range f.calls {
		if call.replica == replica {
			got = append(got, call.method+" "+call.target+" with "+call.caller)
		}
	}
	if !reflect.DeepEqual(got, want) {
		f.t.Errorf("%s requests = %v, want %v", replica, got, want)
	}
}

const (
	listWithA       = "GET /api/keys with A"
	mintWithA       = "POST /api/keys with A"
	verifyFirst     = "GET /api/keys with mint-1"
	retireWithFirst = "DELETE A with mint-1"
)

type rotationCrash struct{}

func crashRotation(run func() error) (crashed bool) {
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(rotationCrash); !ok {
				panic(v)
			}
			crashed = true
		}
	}()
	_ = run()
	return false
}

func TestRotationResumesEveryCrashPoint(t *testing.T) {
	for _, tc := range []struct {
		name          string
		beforeVersion uint64
		mint          string
		retry         []string
	}{
		{"after_acquire", 2, "mint-1", []string{listWithA, mintWithA, verifyFirst, retireWithFirst}},
		{"after_mint", 3, "mint-2", []string{listWithA, "DELETE mint-1 with A", mintWithA, "GET /api/keys with mint-2", "DELETE A with mint-2"}},
		{"after_publish", 0, "mint-1", []string{verifyFirst, retireWithFirst}},
		{"after_verify", 4, "mint-1", []string{verifyFirst, retireWithFirst}},
		{"after_promote", 0, "mint-1", []string{retireWithFirst}},
		{"after_delete", 5, "mint-1", []string{retireWithFirst}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRotationFixture(t, false)
			f.store.before = func(_ uint64, next KeyRecord) (bool, error) {
				if next.Version == tc.beforeVersion && tc.beforeVersion != 2 {
					panic(rotationCrash{})
				}
				return true, nil
			}
			f.store.after = func(next KeyRecord) error {
				if tc.name == "after_acquire" && next.Version == 2 || tc.name == "after_publish" && next.Version == 3 ||
					tc.name == "after_promote" && next.Version == 4 {
					panic(rotationCrash{})
				}
				return nil
			}
			if !crashRotation(func() error { return f.rotate("crash", 0, nil) }) {
				t.Fatal("rotation missed the crash point")
			}
			f.assertCurrent(f.record())
			f.store.before, f.store.after = nil, nil
			if err := f.rotate("retry", time.Second, nil); err != nil {
				t.Fatal(err)
			}
			f.finished(tc.mint)
			f.requireCalls("retry", tc.retry...)
		})
	}
}

// pauseRotation stops one invocation at a worker boundary until the test
// releases it. Cancellation unblocks the transport on a failed test.
func pauseRotation(f *rotationFixture, replica string, match func(*http.Request) bool, after bool) (chan struct{}, chan struct{}, chan error) {
	paused, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		offset := time.Duration(0)
		if replica == "Y" {
			offset = time.Second
		}
		hit := false
		done <- f.rotate(replica, offset, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
			if hit || !match(req) {
				return send(0)
			}
			hit = true
			var resp *http.Response
			var err error
			if after {
				resp, err = send(0)
			}
			close(paused)
			select {
			case <-release:
			case <-f.ctx.Done():
				if resp != nil {
					resp.Body.Close()
				}
				return nil, f.ctx.Err()
			}
			if after {
				return resp, err
			}
			return send(0)
		})
	}()
	return paused, release, done
}

func (f *rotationFixture) waitPause(paused chan struct{}, done chan error) {
	f.t.Helper()
	select {
	case <-paused:
	case err := <-done:
		f.t.Fatalf("rotation stopped before barrier: %v", err)
	case <-f.ctx.Done():
		f.t.Fatal("rotation did not reach barrier")
	}
}

func rotationMethod(method string) func(*http.Request) bool {
	return func(req *http.Request) bool { return req.Method == method }
}

func TestRotationRefusesStalePublish(t *testing.T) {
	f := newRotationFixture(t, false)
	x, releaseX, doneX := pauseRotation(f, "X", rotationMethod(http.MethodPost), true)
	f.waitPause(x, doneX)
	y, releaseY, doneY := pauseRotation(f, "Y", rotationMethod(http.MethodGet), false)
	f.waitPause(y, doneY)
	close(releaseX)
	if err := <-doneX; !errors.Is(err, ErrRotationSuperseded) {
		t.Errorf("stale publish = %v, want superseded", err)
	}
	if rec := f.record(); rec.Pending != nil || rec.Current.KeyID != "A" || rec.Version != 3 {
		t.Errorf("stale publish changed the takeover record at version %d", rec.Version)
	}
	f.requireCalls("X", listWithA, mintWithA, "DELETE mint-1 with A")
	close(releaseY)
	if err := <-doneY; err != nil {
		t.Fatal(err)
	}
	f.finished("mint-2")
}

func TestRotationDisposalUnauthorizedReload(t *testing.T) {
	f := newRotationFixture(t, false)
	f.store.before = func(expect uint64, next KeyRecord) (bool, error) {
		if next.Pending == nil {
			return true, nil
		}
		// Simulate a competing versioned write before the publish CAS.
		won, err := f.store.memoryKeyStore.CompareAndSwap(f.ctx, "tenant", expect, f.record())
		if !won || err != nil {
			t.Fatal("could not advance fixture record")
		}
		return false, nil
	}
	reloadErr := errors.New("disposal reload failed")
	err := f.rotate("first", 0, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			f.store.load = func(context.Context) error { return reloadErr }
			return send(http.StatusUnauthorized)
		}
		return send(0)
	})
	if !errors.Is(err, ErrRotationSuperseded) || !errors.Is(err, reloadErr) || errors.Is(err, ErrTenantKeyLost) {
		t.Errorf("stale disposal = %v, want supersession with the reload error", err)
	}
	f.requireCalls("first", listWithA, mintWithA, "DELETE mint-1 with A")
	f.store.before, f.store.load = nil, nil
	if err := f.rotate("retry", time.Second, nil); err != nil {
		t.Fatal(err)
	}
	f.finished("mint-2")
}

func TestRotationStaleCleaner(t *testing.T) {
	for _, retired := range []bool{false, true} {
		t.Run(fmt.Sprintf("already_retired=%t", retired), func(t *testing.T) {
			f := newRotationFixture(t, false)
			x, releaseX, doneX := pauseRotation(f, "X", rotationMethod(http.MethodGet), false)
			f.waitPause(x, doneX)
			if retired {
				if err := f.rotate("Y", time.Second, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				y, releaseY, doneY := pauseRotation(f, "Y", rotationMethod(http.MethodDelete), false)
				f.waitPause(y, doneY)
				defer func() {
					close(releaseY)
					if err := <-doneY; err != nil {
						t.Error(err)
					}
					f.finished("mint-1")
				}()
			}
			close(releaseX)
			if err := <-doneX; !errors.Is(err, ErrRotationSuperseded) {
				t.Errorf("stale cleaner = %v, want superseded", err)
			}
			if retired {
				f.requireCalls("X", listWithA)
				f.finished("mint-1")
			} else {
				f.requireCalls("X", listWithA, mintWithA, "DELETE mint-2 with A")
				f.assertCurrent(f.record())
			}
		})
	}
}

func TestRotationLiveLeaseAndExactExpiry(t *testing.T) {
	f := newRotationFixture(t, false)
	paused, release, done := pauseRotation(f, "X", rotationMethod(http.MethodGet), false)
	f.waitPause(paused, done)
	if err := f.rotate("early", time.Second-time.Nanosecond, nil); !errors.Is(err, ErrRotationInProgress) {
		t.Errorf("unexpired lease = %v, want in progress", err)
	}
	f.requireCalls("early")
	if rec := f.record(); rec.Version != 2 || !rec.Rotation.Expires.Equal(f.now.Add(time.Second)) {
		t.Error("unexpired lease was changed")
	}
	if err := f.rotate("boundary", time.Second, nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrRotationSuperseded) {
		t.Errorf("former lease holder = %v, want superseded", err)
	}
	f.finished("mint-1")
}

func TestRotationCleanupEligibility(t *testing.T) {
	f := newRotationFixture(t, false)
	// Legacy listings include marked history rows, so cleanup must filter them.
	f.legacy = true
	for _, entry := range []struct{ id, status, marker string }{
		{"old", "active", "g1:old"},
		{"missing", "active", "g1:"},
		{"zero", "active", "g0:old"},
		{"overflow", "active", "g18446744073709551616:old"},
		{"malformed", "active", "1:old"},
		{"same", "active", "g2:old"},
		{"newer", "active", "g3:old"},
		{"expired", "expired", "g1:old"},
		{"revoked", "revoked", "g1:old"},
	} {
		f.add(entry.id, entry.status, rotationDescriptionPrefix+entry.marker, false)
	}
	f.add("unmarked", "active", "tenant owned", false)
	f.add("unprefixed", "active", "1:old", false)
	a := f.keys["A"]
	a.Description = rotationDescriptionPrefix + "g1:old"
	f.keys["A"] = a
	rec := KeyRecord{Current: &StoredKey{KeyID: "A"}, Pending: &StoredKey{KeyID: "P"}, Retiring: "R", Rotation: &RotationIntent{Generation: 2}}
	for _, id := range []string{"A", "P", "R", ""} {
		if rotationOrphan(rec, KeyInfo{KeyID: id, Status: "active", Description: a.Description}) {
			t.Errorf("named or empty key %q is cleanup eligible", id)
		}
	}
	if err := f.rotate("rotate", 0, nil); err != nil {
		t.Fatal(err)
	}
	f.requireCalls("rotate", listWithA, "DELETE old with A", mintWithA, verifyFirst, retireWithFirst)
	f.finished("mint-1")
}

func TestRotationRetirementRefusals(t *testing.T) {
	for _, status := range []int{401, 404, 409, 501} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newRotationFixture(t, false)
			err := f.rotate("first", 0, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
				if req.Method == http.MethodDelete {
					if status == 404 {
						f.mu.Lock()
						a := f.keys["A"]
						a.Status = "revoked"
						f.keys["A"] = a
						f.mu.Unlock()
					}
					return send(status)
				}
				return send(0)
			})
			switch status {
			case 401:
				var lost *TenantKeyLostError
				if !errors.As(err, &lost) || !reflect.DeepEqual(lost.KeyIDs, []string{"mint-1", "A"}) {
					t.Errorf("retire 401 = %v, want key loss with replacement and retiring IDs", err)
				}
			case 404:
				if err != nil {
					t.Fatal(err)
				}
			case 409:
				if keyConflictReason(err) != "last_key" {
					t.Errorf("retire 409 = %v, want last_key", err)
				}
			case 501:
				if !errors.Is(err, ErrKeyManagementUnavailable) {
					t.Errorf("retire 501 = %v, want unavailable", err)
				}
			}
			if status != 404 {
				rec := f.record()
				f.assertCurrent(rec)
				if rec.Retiring != "A" || f.keys["A"].Status != "active" {
					t.Fatal("failed retirement removed durable progress or revoked A")
				}
				if err := f.rotate("retry", 0, nil); err != nil {
					t.Fatal(err)
				}
				f.requireCalls("retry", retireWithFirst)
			}
			f.finished("mint-1")
		})
	}
}

func TestRotationLegacyAndLiveHistory(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			f := newRotationFixture(t, false)
			f.legacy = legacy
			f.add("orphan", "active", rotationDescriptionPrefix+"g1:old", false)
			for i := range 201 {
				f.add(fmt.Sprint(i), "revoked", "", false)
			}
			if err := f.rotate("rotate", 0, nil); err != nil {
				t.Fatal(err)
			}
			if got := f.keys["orphan"].Status == "revoked"; got == legacy {
				t.Errorf("orphan revoked = %t with legacy = %t", got, legacy)
			}
			f.finished("mint-1")
		})
	}
}

func TestRotationKeyCap(t *testing.T) {
	for _, scenario := range []string{"orphan", "no_orphan", "refilled_legacy"} {
		t.Run(scenario, func(t *testing.T) {
			f := newRotationFixture(t, false)
			for i := range 23 {
				f.add(fmt.Sprint(i), "active", "", false)
			}
			if scenario == "refilled_legacy" {
				f.legacy = true
				for i := range 200 {
					f.add(fmt.Sprintf("history-%d", i), "revoked", "", false)
				}
			}
			marker := rotationDescriptionPrefix + "g1:old"
			if scenario == "no_orphan" {
				marker = ""
			}
			f.add("last-slot", "active", marker, false)
			err := f.rotate("first", 0, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
				if scenario == "refilled_legacy" && req.Method == http.MethodPost {
					f.add("refill", "active", "", false)
				}
				return send(0)
			})
			if scenario == "orphan" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				want := RotationKeyLimitError{Live: 25}
				if scenario == "refilled_legacy" {
					want.Revoked, want.Truncated = 1, true
				}
				var got *RotationKeyLimitError
				if !errors.Is(err, ErrRotationKeyLimit) || !errors.As(err, &got) || *got != want {
					t.Fatalf("limit = %+v, want %+v", err, want)
				}
				rec := f.record()
				f.assertCurrent(rec)
				if rec.Current.KeyID != "A" || rec.Pending != nil || rec.Rotation != nil {
					t.Fatal("cap refusal changed credentials or retained the intent")
				}
				extra := f.keys["0"]
				extra.Status = "revoked"
				f.keys["0"] = extra
				if err := f.rotate("retry", 0, nil); err != nil {
					t.Fatal(err)
				}
			}
			f.finished("mint-1")
		})
	}
}

func TestRotationRecoveryCurrent(t *testing.T) {
	f := newRotationFixture(t, true)
	if err := f.rotate("rotate", 0, nil); err != nil {
		t.Fatal(err)
	}
	f.requireCalls("rotate", listWithA, mintWithA, verifyFirst, retireWithFirst)
	f.finished("mint-1")
}

func TestRotationVerifySettlesOnlyStableUnauthorized(t *testing.T) {
	for _, status := range []int{401, 403, 500, 0} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newRotationFixture(t, false)
			err := f.run(f.ctx, "first", 0, RotateOptions{VerifyTimeout: 20 * time.Millisecond, Lease: time.Second}, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
				if req.Method == http.MethodGet && req.URL.RawQuery == "" {
					if status == 0 {
						<-req.Context().Done()
						return nil, req.Context().Err()
					}
					return send(status)
				}
				return send(0)
			})
			rec := f.record()
			f.assertCurrent(rec)
			want := map[int]error{0: context.DeadlineExceeded, 401: ErrRotationFailed, 403: ErrKeyManagementUnavailable}
			if status == 500 {
				if upstreamStatus(err) != 500 {
					t.Errorf("probe = %v, want upstream 500", err)
				}
			} else if !errors.Is(err, want[status]) {
				t.Errorf("probe = %v, want %v", err, want[status])
			}
			if status == 401 {
				if rec.Pending != nil || rec.Rotation != nil {
					t.Fatal("definitive failure did not clear Pending and intent")
				}
			} else if rec.Pending == nil || rec.Rotation == nil {
				t.Fatal("verification refusal lost published progress")
			}
			if err := f.rotate("retry", time.Second, nil); err != nil {
				t.Fatal(err)
			}
			if status == 401 {
				f.finished("mint-2")
			} else {
				f.requireCalls("retry", verifyFirst, retireWithFirst)
				f.finished("mint-1")
			}
		})
	}
}

func TestRotationUnavailableRestoresExpiredIntent(t *testing.T) {
	for _, phase := range []string{"list", "cleanup", "mint_after_cleanup", "resume_probe"} {
		for _, status := range []int{403, 501} {
			t.Run(fmt.Sprintf("%s/%d", phase, status), func(t *testing.T) {
				f := newRotationFixture(t, false)
				rec := f.record()
				rec.Rotation = &RotationIntent{ID: "expired", Generation: 1, Expires: f.now}
				if phase == "resume_probe" {
					key := f.add("pending", "active", "", false)
					rec.Pending = &StoredKey{KeyID: key.KeyID, Secret: key.secret}
				}
				f.add("abandoned", "active", rotationDescriptionPrefix+"g1:old", false)
				if won, err := f.store.CompareAndSwap(f.ctx, "tenant", rec.Version, rec); !won || err != nil {
					t.Fatal("seed store failed")
				}
				before := f.record()
				method := map[string]string{"list": http.MethodGet, "cleanup": http.MethodDelete, "mint_after_cleanup": http.MethodPost, "resume_probe": http.MethodGet}[phase]
				err := f.rotate("first", 0, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
					if req.Method == method {
						return send(status)
					}
					return send(0)
				})
				if !errors.Is(err, ErrKeyManagementUnavailable) || upstreamStatus(err) != status {
					t.Errorf("refusal = %v, want typed unavailable %d", err, status)
				}
				before.Version += 2
				if !sameKeyRecord(f.record(), before) {
					t.Fatal("refusal failed to restore the prior expired intent and credential slots")
				}
				if phase == "mint_after_cleanup" && f.keys["abandoned"].Status != "revoked" {
					t.Error("fixture did not exercise refusal after cleanup")
				}
				if err := f.rotate("retry", 0, nil); err != nil {
					t.Fatal(err)
				}
				if phase == "resume_probe" {
					f.finished("pending")
				} else {
					f.finished("mint-1")
				}
			})
		}
	}
}

func TestRotationUncertainMintSweepsOrphanOnRetry(t *testing.T) {
	f := newRotationFixture(t, false)
	lost := errors.New("reply lost")
	err := f.rotate("first", 0, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
		resp, err := send(0)
		if err == nil && req.Method == http.MethodPost {
			resp.Body.Close()
			return nil, lost
		}
		return resp, err
	})
	rec := f.record()
	f.assertCurrent(rec)
	if !errors.Is(err, lost) || rec.Pending != nil || rec.Rotation == nil {
		t.Fatal("uncertain mint failed to retain its lease with no Pending")
	}
	f.requireCalls("first", listWithA, mintWithA)
	if err := f.rotate("retry", time.Second, nil); err != nil {
		t.Fatal(err)
	}
	f.requireCalls("retry", listWithA, "DELETE mint-1 with A", mintWithA, "GET /api/keys with mint-2", "DELETE A with mint-2")
	f.finished("mint-2")
}

func TestRotationCASReplyReconciliation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version uint64
		mode    string
	}{
		{"acquire_committed", 2, "committed"},
		{"publish_committed", 3, "committed"},
		{"publish_unknown", 3, "unknown"},
		{"publish_committed_then_row_lost", 3, "row_lost"},
		{"publish_after_takeover", 3, "moved"},
		{"promotion_committed", 4, "committed"},
		{"promotion_rejected", 4, "rejected"},
		{"clear_committed", 5, "committed"},
		{"clear_unknown", 5, "unknown"},
		{"clear_already_settled", 5, "settled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRotationFixture(t, false)
			lost := errors.New("store reply lost")
			f.store.before = func(expect uint64, next KeyRecord) (bool, error) {
				if next.Version != tc.version {
					return true, nil
				}
				switch tc.mode {
				case "unknown":
					return false, lost
				case "rejected":
					return false, nil
				case "moved":
					current := f.record()
					current.Rotation = &RotationIntent{ID: "successor", Generation: expect + 1, Expires: f.now.Add(time.Second)}
					_, _ = f.store.memoryKeyStore.CompareAndSwap(f.ctx, "tenant", expect, current)
					return false, lost
				case "settled":
					_, _ = f.store.memoryKeyStore.CompareAndSwap(f.ctx, "tenant", expect, next)
					return false, nil
				}
				return true, nil
			}
			f.store.after = func(next KeyRecord) error {
				if next.Version == tc.version {
					switch tc.mode {
					case "row_lost":
						f.store.loseRow("tenant")
						return lost
					case "committed":
						return lost
					}
				}
				return nil
			}
			err := f.rotate("first", 0, nil)
			switch tc.mode {
			case "committed", "settled":
				if err != nil {
					t.Fatal(err)
				}
				f.finished("mint-1")
				return
			case "rejected":
				if !errors.Is(err, ErrRotationSuperseded) {
					t.Errorf("lost promotion = %v, want superseded", err)
				}
				f.requireCalls("first", listWithA, mintWithA, verifyFirst)
			default:
				if !errors.Is(err, lost) {
					t.Errorf("write failure = %v, want store error", err)
				}
				if tc.version == 3 {
					f.requireCalls("first", listWithA, mintWithA)
				}
			}
			f.store.before, f.store.after = nil, nil
			rec := f.record()
			if tc.mode == "row_lost" {
				a := f.keys["A"]
				rec.Current = &StoredKey{KeyID: "A", Secret: a.secret, Confirmed: true}
				if won, err := f.store.CompareAndSwap(f.ctx, "tenant", rec.Version, rec); !won || err != nil {
					t.Fatal("could not restore fixture credential")
				}
			} else {
				f.assertCurrent(rec)
			}
			if err := f.rotate("retry", time.Second, nil); err != nil {
				t.Fatal(err)
			}
			if tc.version == 3 {
				f.finished("mint-2")
			} else {
				f.finished("mint-1")
			}
		})
	}
}

func TestRotationCapReleasePreservesDiagnostics(t *testing.T) {
	for _, mode := range []string{"unknown", "moved", "rejected", "committed"} {
		t.Run(mode, func(t *testing.T) {
			f := newRotationFixture(t, false)
			for i := range 24 {
				f.add(fmt.Sprint(i), "active", "", false)
			}
			storeErr := errors.New("cap release store error")
			f.store.before = func(expect uint64, next KeyRecord) (bool, error) {
				if next.Rotation != nil {
					return true, nil
				}
				switch mode {
				case "unknown":
					return false, storeErr
				case "moved", "rejected":
					current := f.record()
					current.Rotation = &RotationIntent{ID: "successor", Generation: expect + 1, Expires: f.now.Add(time.Second)}
					_, _ = f.store.memoryKeyStore.CompareAndSwap(f.ctx, "tenant", expect, current)
					if mode == "moved" {
						return false, storeErr
					}
					return false, nil
				default:
					return true, nil
				}
			}
			f.store.after = func(next KeyRecord) error {
				if mode == "committed" && next.Rotation == nil {
					return storeErr
				}
				return nil
			}
			err := f.rotate("first", 0, nil)
			var limit *RotationKeyLimitError
			if !errors.As(err, &limit) || limit.Live != 25 ||
				errors.Is(err, ErrRotationSuperseded) != (mode == "moved" || mode == "rejected") ||
				errors.Is(err, storeErr) != (mode == "unknown" || mode == "moved") {
				t.Errorf("cap release %s = %v", mode, err)
			}
			f.requireCalls("first", listWithA, mintWithA)
			f.assertCurrent(f.record())
			f.store.before, f.store.after = nil, nil
			key := f.keys["0"]
			key.Status = "revoked"
			f.keys["0"] = key
			if err := f.rotate("retry", time.Second, nil); err != nil {
				t.Fatal(err)
			}
			f.finished("mint-1")
		})
	}
}

func TestRotationValidationAndVersionExhaustion(t *testing.T) {
	for _, scenario := range []string{"no_deadline", "overflow", "unconfirmed", "aliased_pending", "aliased_retiring", "acquire_exhausted", "publish_exhausted"} {
		t.Run(scenario, func(t *testing.T) {
			f := newRotationFixture(t, false)
			ctx := f.ctx
			var opt RotateOptions
			rec := f.record()
			want := "version exhausted"
			switch scenario {
			case "no_deadline":
				ctx = context.Background()
				want = "requires a context deadline"
			case "overflow":
				opt.VerifyTimeout = math.MaxInt64
				want = "lease overflows"
			case "unconfirmed":
				rec.Current.Confirmed = false
				want = "requires a confirmed Current"
			case "aliased_pending":
				rec.Pending = rec.Current
				want = "Pending key ID equals Current key ID"
			case "aliased_retiring":
				rec.Retiring = "A"
				want = "Retiring key ID equals Current key ID"
			case "acquire_exhausted":
				f.store.fences["tenant"] = math.MaxUint64
			case "publish_exhausted":
				f.store.fences["tenant"] = math.MaxUint64 - 1
			}
			f.store.rows["tenant"] = rec
			err := f.run(ctx, "first", 0, opt, nil)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("rotation = %v, want %q", err, want)
			}
			f.requireCalls("first")
			if scenario == "publish_exhausted" {
				if rec := f.record(); rec.Version != math.MaxUint64-1 || rec.Rotation != nil || rec.Pending != nil {
					t.Error("exhausted publication changed the record")
				}
			}
		})
	}
}

func TestRotationDeadlineAndDefaults(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newRotationFixture(t, false)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := f.run(ctx, "first", 0, RotateOptions{}, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
				if req.Method == http.MethodGet && req.URL.RawQuery == "" {
					deadline, ok := req.Context().Deadline()
					if remaining := time.Until(deadline); !ok || remaining != 10*time.Second {
						t.Errorf("verify default deadline remaining = %s", remaining)
					}
					if lease := f.record().Rotation.Expires.Sub(f.now); lease != 30*time.Second {
						t.Errorf("default lease = %s", lease)
					}
				}
				return send(0)
			}); err != nil {
				t.Fatal(err)
			}
			f.finished("mint-1")
		})
	})
	t.Run("worker stall", func(t *testing.T) {
		f := newRotationFixture(t, false)
		ctx, cancel := context.WithTimeout(f.ctx, 50*time.Millisecond)
		defer cancel()
		err := f.run(ctx, "first", 0, RotateOptions{}, func(req *http.Request, _ func(int) (*http.Response, error)) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("stalled rotation = %v, want caller deadline", err)
		}
	})
	t.Run("acquire contention", func(t *testing.T) {
		f := newRotationFixture(t, false)
		ctx, cancel := context.WithCancel(f.ctx)
		defer cancel()
		writes := 0
		f.store.before = func(uint64, KeyRecord) (bool, error) {
			writes++
			if writes == 3 {
				cancel()
			}
			return false, nil
		}
		err := f.run(ctx, "first", 0, RotateOptions{}, nil)
		if !errors.Is(err, context.Canceled) || writes != 3 {
			t.Errorf("contended acquire = %v after %d writes", err, writes)
		}
		f.requireCalls("first")
	})
}

func TestRotationLostPromotionDoesNotRevoke(t *testing.T) {
	f := newRotationFixture(t, false)
	x, releaseX, doneX := pauseRotation(f, "X", func(req *http.Request) bool {
		return req.Method == http.MethodGet && req.URL.RawQuery == ""
	}, true)
	f.waitPause(x, doneX)
	if err := f.rotate("Y", time.Second, nil); err != nil {
		t.Fatal(err)
	}
	f.requireCalls("Y", verifyFirst, retireWithFirst)
	close(releaseX)
	if err := <-doneX; !errors.Is(err, ErrRotationSuperseded) {
		t.Errorf("stale promotion = %v, want superseded", err)
	}
	f.requireCalls("X", listWithA, mintWithA, verifyFirst)
	f.finished("mint-1")
}

func TestRotationUnauthorizedReload(t *testing.T) {
	for _, scenario := range []string{"probe_moved", "probe_load_failed", "retire_moved", "list_stable"} {
		t.Run(scenario, func(t *testing.T) {
			f := newRotationFixture(t, false)
			loadErr := errors.New("reload failed")
			want := map[string]error{
				"probe_moved": ErrRotationSuperseded, "probe_load_failed": loadErr,
				"retire_moved": ErrRotationSuperseded, "list_stable": ErrTenantKeyLost,
			}[scenario]
			loads := 0
			err := f.rotate("first", 0, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
				switch {
				case scenario == "list_stable" && req.Method == http.MethodGet && req.URL.RawQuery != "":
				case scenario == "retire_moved" && req.Method == http.MethodDelete:
				case strings.HasPrefix(scenario, "probe_") && req.Method == http.MethodGet && req.URL.RawQuery == "":
				default:
					return send(0)
				}
				if strings.HasSuffix(scenario, "_moved") {
					rec := f.record()
					if won, err := f.store.CompareAndSwap(f.ctx, "tenant", rec.Version, rec); !won || err != nil {
						t.Fatal("could not advance fixture record")
					}
				}
				f.store.load = func(ctx context.Context) error {
					loads++
					if ctx != f.ctx {
						t.Error("401 reconciliation did not use the outer context")
					}
					if scenario == "probe_load_failed" {
						return loadErr
					}
					return nil
				}
				return send(401)
			})
			if !errors.Is(err, want) || loads != 1 {
				t.Errorf("401 returned %v after %d reloads, want %v after one reload", err, loads, want)
			}
			f.store.load = nil
			f.assertCurrent(f.record())
			if err := f.rotate("retry", time.Second, nil); err != nil {
				t.Fatal(err)
			}
			f.finished("mint-1")
		})
	}
}

func TestRotationContradictoryMintDoesNotPublish(t *testing.T) {
	for _, id := range []string{"A", "mint-1"} {
		t.Run(id, func(t *testing.T) {
			f := newRotationFixture(t, false)
			err := f.rotate("first", 0, func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
				resp, err := send(0)
				if err != nil || req.Method != http.MethodPost {
					return resp, err
				}
				resp.Body.Close()
				if id == "mint-1" {
					k := f.keys[id]
					k.Provisional = true
					k.Status = "provisional"
					f.keys[id] = k
				}
				return rotationResponse(201, map[string]any{"key": map[string]any{
					"key_id": id, "secret": "contradictory-test-value", "status": "active", "provisional": id != "A",
				}})
			})
			rec := f.record()
			f.assertCurrent(rec)
			if err == nil || !strings.Contains(err.Error(), "invalid replacement metadata") || rec.Pending != nil || rec.Rotation == nil {
				t.Fatal("contradictory mint published a credential or lost the cleanup intent")
			}
			f.requireCalls("first", listWithA, mintWithA)
			if err := f.rotate("retry", time.Second, nil); err != nil {
				t.Fatal(err)
			}
			f.finished("mint-2")
			if id == "mint-1" {
				f.requireCalls("retry", listWithA, mintWithA, "GET /api/keys with mint-2", "DELETE A with mint-2")
				if got := f.keys[id].Status; got != "provisional" {
					t.Errorf("contradictory mint status after retry = %s, want provisional", got)
				}
			}
		})
	}
}
