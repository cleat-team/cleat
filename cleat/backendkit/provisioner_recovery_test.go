package backendkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"
)

func (w *rotationWorker) expireRecoveryKeys() {
	if w.clock == nil {
		return
	}
	for id, k := range w.keys {
		if k.Status == "provisional" && !k.expires.IsZero() && !w.clock().Before(k.expires) {
			k.Status = "expired"
			w.keys[id] = k
		}
	}
}

func (w *rotationWorker) issueRecovery(id string) (RecoveryKey, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.expireRecoveryKeys()
	for _, k := range w.keys {
		if k.live() {
			return RecoveryKey{}, errors.New("worker refuses recovery while a key is live")
		}
	}
	k := w.add(id, "active", "", true)
	k.expires = w.clock().Add(15 * time.Minute)
	w.keys[id] = k
	return RecoveryKey{KeyID: id, Secret: k.secret}, nil
}

func newRecoveryFixture(t *testing.T) *rotationFixture {
	f := newRotationFixture(t, false)
	f.revokeAll()
	f.clock = func() time.Time { return f.now }
	return f
}

func (f *rotationFixture) revokeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, key := range f.keys {
		if key.live() {
			key.Status = "revoked"
			f.keys[id] = key
		}
	}
}

func (f *rotationFixture) recovery(id string) RecoveryKey {
	f.t.Helper()
	key, err := f.issueRecovery(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return key
}

func (f *rotationFixture) adopt(replica string, key RecoveryKey, hook rotationRequestHook) error {
	return (&Provisioner{}).adoptRecoveryKey(f.ctx, "tenant", f.store, f.client(replica, hook), key,
		RotateOptions{Lease: time.Second}, f.clock)
}

func (f *rotationFixture) seed(next KeyRecord) {
	f.t.Helper()
	mustStoreKeyRecord(f.t, f.store.memoryKeyStore, "tenant", f.record().Version, next)
}

func asStored(key fakeRotationKey) *StoredKey {
	return &StoredKey{KeyID: key.KeyID, Secret: key.secret, Confirmed: !key.Provisional, Recovery: key.Provisional}
}

func (f *rotationFixture) requireUnchanged(before KeyRecord) {
	f.t.Helper()
	if after := f.record(); !sameKeyRecord(before, after) {
		f.t.Errorf("record changed from %+v to %+v", before, after)
	}
}

func (f *rotationFixture) requireAdopted(rk, current string) {
	f.t.Helper()
	rec := f.record()
	if storedKeyID(rec.Current) != current || !rec.Current.Confirmed || rec.Current.Recovery ||
		rec.Pending != nil || rec.Retiring != "" || rec.RetiringRecovery || rec.Rotation != nil ||
		!slices.Contains(rec.Consumed, rk) || f.keys[rk].live() {
		f.t.Errorf("adoption did not finish with %s and consume %s: %+v", current, rk, rec)
	}
	live := 0
	for _, k := range f.keys {
		if k.live() {
			live++
		}
	}
	if live != 1 || !f.keys[current].live() {
		f.t.Errorf("live keys = %d, want only %s (live: %t)", live, current, f.keys[current].live())
	}
}

func TestAdoptRecoveryKeyInstall(t *testing.T) {
	for _, name := range []string{"9a_dead_record", "9e_missing_row", "9e_seeded"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			rk := f.recovery("rk")
			var wantHistory, prefix []string
			if name == "9e_missing_row" {
				f.store.loseRow("tenant")
			} else {
				pending := f.add("dead-pending", "revoked", "", false)
				f.seed(KeyRecord{Current: asStored(f.keys["A"]), Pending: asStored(pending),
					Retiring: "old-recovery", RetiringRecovery: true, Consumed: []string{"prior"},
					Rotation: &RotationIntent{ID: "old", Expires: f.now.Add(time.Hour)}})
				wantHistory = []string{"prior", "old-recovery"}
				prefix = []string{listWithA, "GET /api/keys with dead-pending"}
			}
			start := f.record()
			installed := false
			f.store.after = func(next KeyRecord) error {
				if installed {
					return nil
				}
				installed = true
				if next.Version != start.Version+1 || storedKeyID(next.Current) != rk.KeyID ||
					!next.Current.Recovery || next.Current.Confirmed || next.Pending != nil ||
					next.Retiring != "" || next.RetiringRecovery || next.Rotation != nil ||
					!slices.Equal(next.Consumed, wantHistory) {
					t.Errorf("bad install: %+v", next)
				}
				f.requireCalls("app", append(prefix, "GET /api/keys with rk")...)
				return nil
			}
			if err := f.adopt("app", rk, nil); err != nil {
				t.Fatal(err)
			}
			if !installed || f.keys[rk.KeyID].Status != "revoked" {
				t.Error("install must commit before mint and the recovery key must be revoked")
			}
			f.requireAdopted(rk.KeyID, "mint-1")
		})
	}
}

func TestAdoptRecoveryKeyInterruptedMint(t *testing.T) {
	for _, name := range []string{"9b_lost_reply", "9c_crash", "9d_lapse"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			rk := f.recovery("rk")
			lost := errors.New("mint response lost")
			hook := func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
				resp, err := send(0)
				if req.Method == http.MethodPost {
					_ = resp.Body.Close()
					if name == "9c_crash" {
						panic(rotationCrash{})
					}
					return nil, lost
				}
				return resp, err
			}
			if name == "9c_crash" {
				if !crashRotation(func() error { return f.adopt("first", rk, hook) }) {
					t.Fatal("expected crash after worker mint")
				}
				rec := f.record()
				if storedKeyID(rec.Current) != rk.KeyID || !rec.Current.Recovery || rec.Pending != nil {
					t.Errorf("replica has no saved recovery key to resume with: %+v", rec)
				}
			} else if err := f.adopt("first", rk, hook); !errors.Is(err, lost) {
				t.Fatalf("first attempt = %v, want lost mint response", err)
			}
			f.now = f.now.Add(time.Second)
			switch name {
			case "9c_crash":
				if err := f.rotate("second", 0, nil); err != nil {
					t.Fatal(err)
				}
			case "9d_lapse":
				f.now = f.now.Add(15 * time.Minute)
				before := f.record()
				if err := f.adopt("lapsed", rk, nil); !errors.Is(err, ErrRecoveryKeyLapsed) {
					t.Errorf("lapse error = %v, want ErrRecoveryKeyLapsed", err)
				}
				f.requireUnchanged(before)
				f.requireCalls("lapsed", "GET /api/keys with rk")
				if _, err := f.issueRecovery("blocked"); err == nil {
					t.Fatal("worker issued recovery with orphan still live")
				}
				f.revokeAll()
				rk = f.recovery("fresh")
				if err := f.adopt("second", rk, nil); err != nil {
					t.Fatal(err)
				}
			default:
				if err := f.adopt("second", rk, nil); err != nil {
					t.Fatal(err)
				}
				f.requireCalls("second", "GET /api/keys with rk", "GET /api/keys with rk",
					"DELETE mint-1 with rk", "POST /api/keys with rk", "GET /api/keys with mint-2", "DELETE rk with mint-2")
			}
			if f.keys["mint-1"].Status != "revoked" {
				t.Error("orphan mint-1 remained unrevoked")
			}
			f.requireAdopted(rk.KeyID, "mint-2")
		})
	}
}

func TestAdoptRecoveryKeyDuplicate(t *testing.T) {
	for _, name := range []string{"9g_completed", "9h_retirement", "9i_install_loser", "9j_successor_lost", "9m_replaced"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			rk := f.recovery("rk")
			if name == "9i_install_loser" {
				f.store.before = func(uint64, KeyRecord) (bool, error) {
					f.store.before = nil
					if err := f.adopt("winner", rk, nil); err != nil {
						t.Fatal(err)
					}
					// Reload after this rejected CAS may only read.
					f.store.before = func(uint64, KeyRecord) (bool, error) {
						t.Fatal("install loser attempted a further CAS")
						return false, nil
					}
					return false, nil
				}
				if err := f.adopt("loser", rk, nil); err != nil {
					t.Fatal(err)
				}
				f.requireCalls("loser", listWithA, "GET /api/keys with rk")
				f.requireAdopted(rk.KeyID, "mint-1")
				return
			}
			if name == "9m_replaced" || name == "9h_retirement" {
				c := f.add("C", "active", "", false)
				f.seed(KeyRecord{Current: asStored(c), Retiring: rk.KeyID, RetiringRecovery: true,
					Consumed: []string{"prior"}, Rotation: &RotationIntent{ID: "lease"}})
				if name == "9h_retirement" {
					before := f.record()
					if err := f.adopt("retire", rk, nil); err != nil {
						t.Errorf("retirement retry = %v, want nil", err)
					}
					f.requireCalls("retire", "DELETE rk with C")
					f.requireAdopted(rk.KeyID, "C")
					after := f.record()
					if after.Version != before.Version+1 || !slices.Equal(after.Consumed, []string{"prior", rk.KeyID}) {
						t.Errorf("retirement must clear and consume exactly once: %+v", after)
					}
				} else {
					f.revokeAll()
					fresh := f.recovery("fresh")
					if err := f.adopt("replace", fresh, nil); err != nil {
						t.Fatal(err)
					}
				}
			} else if err := f.adopt("first", rk, nil); err != nil {
				t.Fatal(err)
			}
			if name == "9j_successor_lost" {
				f.revokeAll()
			}
			before := f.record()
			f.store.before = func(uint64, KeyRecord) (bool, error) {
				t.Error("completed duplicate attempted CAS")
				return false, errors.New("unexpected CAS")
			}
			if err := f.adopt("duplicate", rk, nil); err != nil {
				t.Errorf("duplicate returned %v, want nil", err)
			}
			f.requireCalls("duplicate")
			f.requireUnchanged(before)
		})
	}
}

func TestAdoptRecoveryKeyInstallFence(t *testing.T) {
	for _, name := range []string{"9k_live_current", "9n_live_pending", "9o_all_dead", "9o_version_race"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			rk := f.recovery("rk0")
			var wantCalls []string
			var hook rotationRequestHook
			want := ErrRotationSuperseded
			switch name {
			case "9k_live_current":
				f.seed(KeyRecord{Current: asStored(f.add("admin", "active", "", false))})
				wantCalls = []string{"GET /api/keys with admin"}
			case "9n_live_pending":
				f.now = f.now.Add(15 * time.Minute)
				rk1 := f.recovery("rk1")
				pending := f.add("B", "active", "", false)
				f.now = f.now.Add(15 * time.Minute)
				f.allowDeadRecoveryID = rk.KeyID
				f.seed(KeyRecord{Current: &StoredKey{KeyID: rk1.KeyID, Secret: rk1.Secret, Recovery: true},
					Pending: asStored(pending), Consumed: []string{"prior"}})
				wantCalls = []string{"GET /api/keys with rk1", "GET /api/keys with B"}
				defer func() {
					if t.Failed() {
						return
					}
					f.allowDeadRecoveryID = rk1.KeyID
					// Supply a different secret to prove the stored attempt
					// resumes via Pending even after rk1 expires.
					rk1.Secret = "unused-input-secret"
					if err := f.adopt("resume", rk1, nil); err != nil {
						t.Fatal(err)
					}
					f.requireCalls("resume", "GET /api/keys with B", "DELETE rk1 with B")
					f.requireAdopted(rk1.KeyID, "B")
				}()
			default:
				f.now = f.now.Add(15 * time.Minute)
				f.allowDeadRecoveryID = rk.KeyID
				wantCalls = []string{listWithA, "GET /api/keys with rk0"}
				if name == "9o_all_dead" {
					want = ErrRecoveryKeyLapsed
				} else {
					wantCalls = append(wantCalls, "GET /api/keys with winner")
					hook = func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
						if req.Header.Get("Authorization") == "Bearer "+rk.Secret {
							f.seed(KeyRecord{Current: asStored(f.add("winner", "active", "", false))})
						}
						return send(0)
					}
				}
			}
			before := f.record()
			err := f.adopt("stale", rk, hook)
			if !errors.Is(err, want) {
				t.Errorf("stale adoption = %v, want %v", err, want)
			}
			f.requireCalls("stale", wantCalls...)
			if name == "9o_version_race" {
				if rec := f.record(); storedKeyID(rec.Current) != "winner" || rec.Version != before.Version+1 {
					t.Errorf("winner was replaced: %+v", rec)
				}
			} else {
				f.requireUnchanged(before)
			}
		})
	}
}

func TestAdoptRecoveryKeyMovedAndLostWrites(t *testing.T) {
	for _, name := range []string{"9f_unauthorized", "9f_after_lease", "between_gates", "intent_rejected", "lost_install_ack", "stable_401_after_lease"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryFixture(t)
			rk := f.recovery("rk")
			move := func() {
				f.seed(KeyRecord{Current: asStored(f.add("winner", "active", "", false))})
			}
			var hook rotationRequestHook
			loads := 0
			switch name {
			case "9f_unauthorized":
				hook = func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
					move()
					return send(http.StatusUnauthorized)
				}
			case "9f_after_lease", "stable_401_after_lease":
				if name == "stable_401_after_lease" {
					f.allowDeadRecoveryID = rk.KeyID
				}
				hook = func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
					if req.URL.Query().Get("live") == "true" {
						if name == "9f_after_lease" {
							move()
							return send(http.StatusUnauthorized)
						} else {
							f.now = f.now.Add(15 * time.Minute)
						}
					}
					return send(0)
				}
			case "between_gates":
				hook = func(_ *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
					if len(f.calls) == 0 {
						move()
					}
					return send(0)
				}
			case "intent_rejected":
				f.store.before = func(_ uint64, next KeyRecord) (bool, error) {
					if next.Rotation != nil {
						move()
					}
					return true, nil
				}
			case "lost_install_ack":
				f.store.load = func(context.Context) error {
					loads++
					return nil
				}
				f.store.after = func(KeyRecord) error {
					f.store.after = nil
					return errors.New("install acknowledgment lost")
				}
			}
			if name == "9f_unauthorized" || name == "9f_after_lease" || name == "stable_401_after_lease" {
				f.seed(KeyRecord{Current: &StoredKey{KeyID: rk.KeyID, Secret: rk.Secret, Recovery: true}})
			}
			err := f.adopt("app", rk, hook)
			switch name {
			case "lost_install_ack":
				if err != nil {
					t.Fatal(err)
				}
				f.requireAdopted(rk.KeyID, "mint-1")
				if loads != 4 {
					t.Errorf("lost acknowledgement used %d loads, want 3 for adoption and 1 for the final assertion", loads)
				}
			case "stable_401_after_lease":
				f.requireCalls("app", "GET /api/keys with rk", "GET /api/keys with rk")
				if rec := f.record(); !errors.Is(err, ErrRecoveryKeyLapsed) || storedKeyID(rec.Current) != rk.KeyID || rec.Rotation != nil || f.mints != 0 {
					t.Errorf("post-lease lapse = %v, want lapse with restored intent and no mint: %+v", err, rec)
				}
			default:
				switch name {
				case "between_gates":
					f.requireCalls("app", listWithA, "GET /api/keys with winner")
				case "intent_rejected":
					f.requireCalls("app", listWithA, "GET /api/keys with rk", "GET /api/keys with rk")
				}
				if !errors.Is(err, ErrRotationSuperseded) || storedKeyID(f.record().Current) != "winner" || f.mints != 0 {
					t.Errorf("moved adoption = %v, Current = %s, mints = %d", err, storedKeyID(f.record().Current), f.mints)
				}
			}
		})
	}
}

func TestAdoptRecoveryKeyValidatesCredentialBeforeLoad(t *testing.T) {
	f := newRecoveryFixture(t)
	f.store.load = func(context.Context) error {
		t.Fatal("malformed credential reached Load")
		return nil
	}
	for _, key := range []RecoveryKey{{}, {KeyID: "rk"}, {Secret: "input-secret"}} {
		if err := f.adopt("app", key, nil); err == nil || errors.Is(err, ErrRecoveryKeyLapsed) {
			t.Errorf("invalid recovery credential = %v, want validation error", err)
		}
	}
	f.requireCalls("app")
}

func TestRecoveryHistoryOnEveryRotationWrite(t *testing.T) {
	f := newRecoveryFixture(t)
	rk := f.recovery("rk")
	history := []string{"one", "two", "three", "four", "five", "six", "seven", "eight"}
	f.seed(KeyRecord{Current: asStored(f.keys["A"]), Consumed: history})
	var writes int
	f.store.after = func(next KeyRecord) error {
		writes++
		want := history
		if writes == 5 {
			want = append(slices.Clone(history[1:]), rk.KeyID)
		}
		if !slices.Equal(next.Consumed, want) || next.RetiringRecovery != (writes == 4) {
			t.Errorf("write %d history = %v, flag = %t, want history %v and flag %t",
				writes, next.Consumed, next.RetiringRecovery, want, writes == 4)
		}
		return nil
	}
	if err := f.adopt("app", rk, nil); err != nil {
		t.Fatal(err)
	}
	if writes != 5 {
		t.Errorf("adoption wrote %d records, want 5", writes)
	}
	snapshot := f.record()
	snapshot.Consumed[0] = "modified"
	if got := f.record().Consumed[0]; got != "two" {
		t.Errorf("store returned aliased history, first entry = %q", got)
	}
	seed := []string{"original"}
	f.seed(KeyRecord{Consumed: seed})
	seed[0] = "modified"
	if got := f.record().Consumed[0]; got != "original" {
		t.Errorf("store retained aliased input history: %q", got)
	}
}

func TestRecoveryHistoryFormatting(t *testing.T) {
	key := RecoveryKey{KeyID: "rk", Secret: "test-secret"}
	if got := fmt.Sprintf("%#v", key); got != "backendkit.RecoveryKey{KeyID:\"rk\", Secret:<redacted>}" {
		t.Error("recovery credential has unexpected formatting")
	}
}

func TestRecoveryHistoryOnHandshakeWrites(t *testing.T) {
	for _, hasCurrent := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing_current_%t", hasCurrent), func(t *testing.T) {
			store := &memoryKeyStore{}
			seed := KeyRecord{Retiring: "rk", RetiringRecovery: true, Consumed: []string{"prior"}}
			var steps []handshakeStep
			if hasCurrent {
				seed.Current = &StoredKey{KeyID: "C", Secret: "synthetic-C"}
				steps = append(steps, handshakeStep{method: "DELETE", path: "/api/keys/rk", key: "C"})
			}
			check := func(wantVersion uint64) {
				t.Helper()
				now := recordAfterHandshake(t, store)
				if now.Version != wantVersion || !slices.Equal(now.Consumed, []string{"prior", "rk"}) ||
					now.Retiring != "" || now.RetiringRecovery {
					t.Errorf("handshake at version %d failed to consume retired recovery key: %+v", wantVersion, now)
				}
			}
			mustStoreKeyRecord(t, store, handshakeTenant, 0, seed)
			version := uint64(2)
			replay := handshakeStep{method: "POST", path: replayPath, key: "fresh"}
			if hasCurrent {
				replay.before = func() { check(2) }
				version++
			}
			steps = append(steps, replay, handshakeStep{method: "POST", path: confirmPath, key: "fresh",
				before: func() { check(version) }})
			p, base, done := scriptedHandshake(t, steps)
			defer done()
			if _, err := runHandshake(t, p, base, store); err != nil {
				t.Fatal(err)
			}
			check(version + 1)
		})
	}
}

func TestAdoptRecoveryKeyLosingRetirementClear(t *testing.T) {
	f := newRecoveryFixture(t)
	rk := f.recovery("rk")
	c := f.add("C", "active", "", false)
	f.seed(KeyRecord{Current: asStored(c), Retiring: rk.KeyID, RetiringRecovery: true})
	before := f.record()
	f.store.before = func(uint64, KeyRecord) (bool, error) {
		f.store.before = nil
		if err := f.adopt("winner", rk, nil); err != nil {
			t.Fatal(err)
		}
		return false, nil
	}
	if err := f.adopt("loser", rk, nil); err != nil {
		t.Errorf("losing retirement clear = %v, want nil", err)
	}
	f.requireCalls("loser", "DELETE rk with C")
	f.requireAdopted(rk.KeyID, "C")
	if rec := f.record(); rec.Version != before.Version+1 || !slices.Equal(rec.Consumed, []string{rk.KeyID}) {
		t.Errorf("losing clear repeated the write or consumption: %+v", rec)
	}
}

func TestAdoptRecoveryKeyProbeRefusals(t *testing.T) {
	for _, input := range []bool{false, true} {
		for _, status := range []int{http.StatusForbidden, http.StatusNotImplemented, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("input_%t_status_%d", input, status), func(t *testing.T) {
				f := newRecoveryFixture(t)
				rk := f.recovery("rk")
				before := f.record()
				bearer := "Bearer " + f.keys["A"].secret
				calls := []string{listWithA}
				if input {
					bearer = "Bearer " + rk.Secret
					calls = append(calls, "GET /api/keys with rk")
				}
				base := f.client("refusal", func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
					if req.Header.Get("Authorization") == bearer {
						return send(status)
					}
					return send(0)
				})
				err := (&Provisioner{}).AdoptRecoveryKey(f.ctx, "tenant", f.store, base, rk, RotateOptions{})
				if upstreamStatus(err) != status || errors.Is(err, ErrKeyManagementUnavailable) != (status != http.StatusServiceUnavailable) ||
					errors.Is(err, ErrRecoveryKeyLapsed) {
					t.Errorf("probe refusal = %v, want upstream status %d", err, status)
				}
				f.requireCalls("refusal", calls...)
				f.requireUnchanged(before)
			})
		}
	}
}

func TestRecoveryHistoryOnRotationFailureWrites(t *testing.T) {
	for _, resume := range []bool{true, false} {
		t.Run(fmt.Sprintf("resume_%t", resume), func(t *testing.T) {
			f := newRecoveryFixture(t)
			rk := f.recovery("rk")
			history := []string{"prior"}
			seed := KeyRecord{Current: asStored(f.keys[rk.KeyID]), Consumed: history}
			if resume {
				seed.Pending = asStored(f.add("dead-pending", "revoked", "", false))
			}
			f.seed(seed)
			f.store.after = func(next KeyRecord) error {
				if !slices.Equal(next.Consumed, history) {
					t.Errorf("rotation failure write lost history: %+v", next)
				}
				return nil
			}
			want := ErrRotationFailed
			hook := rotationRequestHook(nil)
			if !resume {
				want = ErrKeyManagementUnavailable
				hook = func(req *http.Request, send func(int) (*http.Response, error)) (*http.Response, error) {
					if req.URL.Query().Get("live") == "true" {
						return send(http.StatusForbidden)
					}
					return send(0)
				}
			}
			if err := f.adopt("app", rk, hook); !errors.Is(err, want) {
				t.Errorf("rotation failure = %v, want %v", err, want)
			}
			if rec := f.record(); rec.Pending != nil || rec.Rotation != nil || rec.Version != 4 {
				t.Errorf("failure cleanup did not clear the intent and Pending: %+v", rec)
			}
		})
	}
}

func TestAdoptRecoveryKeyNamedCredentialProbes(t *testing.T) {
	t.Run("same_id_in_current_and_pending", func(t *testing.T) {
		f := newRecoveryFixture(t)
		rk := f.recovery("rk")
		dead := asStored(f.keys["A"])
		f.seed(KeyRecord{Current: dead, Pending: dead, Retiring: dead.KeyID})
		if err := f.adopt("app", rk, nil); err != nil {
			t.Fatal(err)
		}
		f.requireCalls("app", listWithA, "GET /api/keys with rk", "GET /api/keys with rk",
			"GET /api/keys with rk", "POST /api/keys with rk", verifyFirst, "DELETE rk with mint-1")
	})
	t.Run("input_can_authenticate_unflagged_retiring", func(t *testing.T) {
		f := newRecoveryFixture(t)
		rk := f.recovery("rk")
		f.seed(KeyRecord{Retiring: rk.KeyID})
		before := f.record()
		if err := f.adopt("app", rk, nil); !errors.Is(err, ErrRotationSuperseded) {
			t.Errorf("live named Retiring = %v, want superseded", err)
		}
		f.requireCalls("app", "GET /api/keys with rk")
		f.requireUnchanged(before)
	})
	t.Run("named_key_missing_secret", func(t *testing.T) {
		f := newRecoveryFixture(t)
		rk := f.recovery("rk")
		f.seed(KeyRecord{Current: &StoredKey{KeyID: "A"}})
		before := f.record()
		if err := f.adopt("app", rk, nil); err == nil || errors.Is(err, ErrRecoveryKeyLapsed) {
			t.Errorf("incomplete stored key = %v, want a probe error", err)
		}
		f.requireCalls("app")
		f.requireUnchanged(before)
	})
}
