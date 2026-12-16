package backendkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryKeyStore struct {
	mu     sync.Mutex
	rows   map[string]KeyRecord
	fences map[string]uint64
}

func (s *memoryKeyStore) Load(ctx context.Context, id string) (KeyRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return KeyRecord{}, err
	}
	rec := copyTestRecord(s.rows[id])
	rec.Version = s.fences[id]
	return rec, nil
}

func (s *memoryKeyStore) CompareAndSwap(ctx context.Context, id string, expect uint64, next KeyRecord) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if s.fences[id] != expect {
		return false, nil
	}
	if expect == math.MaxUint64 {
		return false, errors.New("test key store: version exhausted")
	}
	if s.rows == nil {
		s.rows = make(map[string]KeyRecord)
	}
	if s.fences == nil {
		s.fences = make(map[string]uint64)
	}
	next.Version = expect + 1
	s.rows[id] = copyTestRecord(next)
	s.fences[id] = next.Version
	return true, nil
}

func (s *memoryKeyStore) loseRow(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
}

func copyTestRecord(rec KeyRecord) KeyRecord {
	rec.Consumed = slices.Clone(rec.Consumed)
	if rec.Current != nil {
		key := *rec.Current
		rec.Current = &key
	}
	if rec.Pending != nil {
		key := *rec.Pending
		rec.Pending = &key
	}
	if rec.Rotation != nil {
		intent := *rec.Rotation
		rec.Rotation = &intent
	}
	return rec
}

func TestMemoryKeyStoreFencesAndSnapshots(t *testing.T) {
	ctx := context.Background()
	var store memoryKeyStore
	if rec, err := store.Load(ctx, "tenant"); err != nil || !sameKeyRecord(rec, KeyRecord{}) {
		t.Fatalf("initial record = %v, %v", rec, err)
	}
	next := KeyRecord{Version: 99, Current: &StoredKey{KeyID: "current"}, Pending: &StoredKey{KeyID: "pending"}, Rotation: &RotationIntent{ID: "intent", Expires: time.Now()}}
	var wg sync.WaitGroup
	wins := make(chan bool, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			won, err := store.CompareAndSwap(ctx, "tenant", 0, next)
			if err != nil {
				t.Error(err)
			}
			wins <- won
		}()
	}
	wg.Wait()
	if a, b := <-wins, <-wins; a == b {
		t.Fatal("expected exactly one CAS winner")
	}
	expected := copyTestRecord(next)
	expected.Version = 1
	next.Current.KeyID, next.Pending.KeyID, next.Rotation.ID = "", "", ""
	read, _ := store.Load(ctx, "tenant")
	if !reflect.DeepEqual(read, expected) {
		t.Fatalf("stored snapshot = %v", read)
	}
	read.Current.KeyID, read.Pending.KeyID, read.Rotation.ID = "", "", ""
	read, _ = store.Load(ctx, "tenant")
	if !reflect.DeepEqual(read, expected) {
		t.Fatalf("reloaded snapshot = %v", read)
	}
	for version := uint64(1); version <= 3; version++ {
		store.loseRow("tenant")
		read, _ = store.Load(ctx, "tenant")
		if !sameKeyRecord(read, KeyRecord{Version: version}) {
			t.Fatalf("missing row = %v", read)
		}
		mustStoreKeyRecord(t, &store, "tenant", version, expected)
		if won, err := store.CompareAndSwap(ctx, "tenant", version, KeyRecord{}); won || err != nil {
			t.Fatalf("stale CAS = %t, %v", won, err)
		}
	}
	if other, _ := store.Load(ctx, "other"); !sameKeyRecord(other, KeyRecord{}) {
		t.Fatalf("other tenant = %v", other)
	}
	store.fences["other"] = math.MaxUint64
	if won, err := store.CompareAndSwap(ctx, "other", math.MaxUint64, expected); won || err == nil {
		t.Fatalf("exhausted CAS = %t, %v", won, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.Load(canceled, "tenant"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Load = %v", err)
	}
	if won, err := store.CompareAndSwap(canceled, "tenant", 4, expected); won || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled CAS = %t, %v", won, err)
	}
}

func mustStoreKeyRecord(t *testing.T, store KeyStore, id string, expect uint64, next KeyRecord) {
	t.Helper()
	if won, err := store.CompareAndSwap(context.Background(), id, expect, next); !won || err != nil {
		t.Fatalf("CAS at %d = %t, %v", expect, won, err)
	}
}

func TestStoredKeyRedactionAndPersistence(t *testing.T) {
	key := StoredKey{KeyID: "current", Secret: "synthetic-current-secret", Confirmed: true}
	rec := KeyRecord{Current: &key, Pending: &StoredKey{KeyID: "pending", Secret: "synthetic-pending-secret", Recovery: true}}
	check := func(out string, pending bool) {
		t.Helper()
		if strings.Contains(out, key.Secret) || strings.Contains(out, rec.Pending.Secret) ||
			!strings.Contains(out, "<redacted>") && !strings.Contains(out, `\u003credacted\u003e`) ||
			!strings.Contains(out, key.KeyID) || pending && !strings.Contains(out, rec.Pending.KeyID) {
			t.Fatal("incorrectly redacted key output")
		}
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		check(fmt.Sprintf(verb, key), false)
		check(fmt.Sprintf(verb, rec), true)
	}
	for _, handler := range []func(*bytes.Buffer) slog.Handler{
		func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		var b bytes.Buffer
		logger := slog.New(handler(&b))
		logger.Info("key", "key", key)
		check(b.String(), false)
		b.Reset()
		logger.Info("record", "record", rec)
		check(b.String(), true)
	}
	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var decoded KeyRecord
	if err := json.Unmarshal(data, &decoded); err != nil || !reflect.DeepEqual(decoded, rec) {
		t.Fatal("JSON failed to persist both credentials")
	}
}
