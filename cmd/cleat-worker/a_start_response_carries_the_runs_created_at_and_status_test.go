package main

// cleat#4548. POST /api/workflows/<name>/start answered `201 {"id": ..., "idempotent_replay": false}`, so an app that
// used the run as its record needed a second GET for the run's creation time. The original now carries `status` and
// `created_at` as a replay already carried `status`, and a replay carries `created_at` too: one shape for both.
//
// What these hold the handler to, each written so the obvious wrong version fails it:
//
//   - created_at is the RUN's, read back, to the nanosecond and in the format the listing and GET /api/workflows/<id> use.
//     A handler that stamped time.Now() would be a different instant from the one the list orders by;
//   - a failed read-back does not fail a start that created the run: 201, `status` "unknown", no `created_at`;
//   - `status` is the run's status when it was read, not a constant, so a run a worker had already claimed says so.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// startReadBack is startWithKey over a store whose GetWorkflowByID answers read, so the run's state is the test's.
func startReadBack(t *testing.T, read func(id string) (*engine.WorkflowInstance, error), key string) (map[string]any, int) {
	t.Helper()
	k := newKeyedRunStarter()
	ms := &mockStore{}
	ms.startNewRunFn = k.start
	ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) { return read(id) }
	rec := startWithKey(newTestAPIServer(ms), key)
	return decodeStart(t, rec), rec.Code
}

// createdAtWire is how the rest of the API spells a run's creation time: the JSON of an engine.WorkflowInstance, which is
// what GET /api/workflows/<id> and the listing send.
func createdAtWire(t *testing.T, at time.Time) string {
	t.Helper()
	b, err := json.Marshal(engine.WorkflowInstance{CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	s, ok := m["created_at"].(string)
	if !ok || s == "" {
		t.Fatalf("UNMEASURED: a WorkflowInstance did not marshal a created_at string: %s", b)
	}
	return s
}

func TestAStartAnswersWithTheRunsStatusAndCreatedAt(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 34, 56, 123456789, time.UTC)
	run := func(status string) func(string) (*engine.WorkflowInstance, error) {
		return func(id string) (*engine.WorkflowInstance, error) {
			return &engine.WorkflowInstance{ID: id, Status: status, CreatedAt: at}, nil
		}
	}

	t.Run("the original carries id, status, created_at and the replay flag", func(t *testing.T) {
		body, code := startReadBack(t, run("ready"), "k-original")
		if code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", code)
		}
		if str(t, body, "id") == "" || str(t, body, "status") != "ready" || replayed(t, body) {
			t.Errorf("body = %v, want an id, status ready and idempotent_replay false", body)
		}
		if got, want := str(t, body, "created_at"), createdAtWire(t, at); got != want {
			t.Errorf("created_at = %q, want the run's own %q, in the format the listing uses", got, want)
		}
	})

	t.Run("created_at is the run's to the nanosecond, not a clock read at the reply", func(t *testing.T) {
		body, _ := startReadBack(t, run("ready"), "k-ns")
		got, err := time.Parse(time.RFC3339Nano, str(t, body, "created_at"))
		if err != nil {
			t.Fatalf("created_at is not RFC 3339: %v", err)
		}
		if !got.Equal(at) {
			t.Errorf("created_at = %s, want %s", got.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
		}
	})

	t.Run("status is the run's at the read, so a run already claimed says running", func(t *testing.T) {
		body, _ := startReadBack(t, run("running"), "k-running")
		if got := str(t, body, "status"); got != "running" {
			t.Errorf("status = %q, want running: it is read from the run and not a constant", got)
		}
	})

	t.Run("a replay carries the same created_at as the original", func(t *testing.T) {
		k := newKeyedRunStarter()
		ms := &mockStore{}
		ms.startNewRunFn = k.start
		ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
			return &engine.WorkflowInstance{ID: id, Status: "done", CreatedAt: at}, nil
		}
		api := newTestAPIServer(ms)
		first := decodeStart(t, startWithKey(api, "k-replay"))
		second := decodeStart(t, startWithKey(api, "k-replay"))
		if replayed(t, first) || !replayed(t, second) {
			t.Fatalf("premise: want an original then a replay, got %v then %v", first, second)
		}
		if a, b := str(t, first, "created_at"), str(t, second, "created_at"); a == "" || a != b {
			t.Errorf("created_at: original %q, replay %q; want the same non-empty value", a, b)
		}
		if str(t, first, "id") != str(t, second, "id") {
			t.Errorf("a replay names another run: %v vs %v", first, second)
		}
	})

	t.Run("a failed read-back does not fail a start that created the run", func(t *testing.T) {
		body, code := startReadBack(t, func(string) (*engine.WorkflowInstance, error) { return nil, errors.New("read failed") }, "k-readfail")
		if code != http.StatusCreated || str(t, body, "id") == "" {
			t.Fatalf("status %d, body %v: the run was created and the reply must say so", code, body)
		}
		if got := str(t, body, "status"); got != "unknown" {
			t.Errorf("status = %q, want \"unknown\", stated and not omitted", got)
		}
		if _, present := body["created_at"]; present {
			t.Errorf("created_at is present (%v) though the run could not be read: it would be a made-up time", body["created_at"])
		}
		if replayed(t, body) {
			t.Error("idempotent_replay is true on an original")
		}
	})

	t.Run("a run that cannot be found reads as unknown with no created_at", func(t *testing.T) {
		body, _ := startReadBack(t, func(string) (*engine.WorkflowInstance, error) { return nil, nil }, "k-gone")
		if str(t, body, "status") != "unknown" {
			t.Errorf("status = %q, want unknown", body["status"])
		}
		if _, present := body["created_at"]; present {
			t.Errorf("created_at present for a run that was not found: %v", body)
		}
	})
}
