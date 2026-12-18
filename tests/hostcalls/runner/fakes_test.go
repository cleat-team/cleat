//go:build cgo

package runner

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

func TestKeyedPromiseFake(t *testing.T) {
	ctx := context.Background()
	s := NewPromiseStore("w")
	s.Seed("w", "p1", "pending", "", "")
	s.Seed("w", "p2", "pending", "", "")
	if err := s.ResolvePromise(ctx, "p1", "1"); err != nil {
		t.Fatal(err)
	}
	read := func(workflow, id string) string {
		status, result, _, err := s.GetPromise(ctx, workflow, id)
		if err != nil {
			t.Fatal(err)
		}
		return status + ":" + result
	}
	for _, tc := range []struct{ workflow, id, want string }{
		{"w", "p1", "resolved:1"},
		// A fake with one status for every id would resolve all of these: p2 is the id that names it.
		{"w", "p2", "pending:"},
		{"w", "unseeded", "pending:"},
		{"other", "p1", "pending:"},
	} {
		if got := read(tc.workflow, tc.id); got != tc.want {
			t.Errorf("GetPromise(%s, %s) = %s, want %s", tc.workflow, tc.id, got, tc.want)
		}
	}
	if err := s.ResolvePromise(ctx, "unseeded", "x"); !errors.Is(err, engine.ErrPromiseNotFound) {
		t.Errorf("resolving an unseeded promise: %v, want ErrPromiseNotFound", err)
	}
	if err := s.ResolvePromise(ctx, "p1", "2"); !errors.Is(err, engine.ErrPromiseAlreadySettled) {
		t.Errorf("resolving twice: %v, want ErrPromiseAlreadySettled", err)
	}
	if want := []string{"resolve p1", "resolve unseeded", "resolve p1"}; !slices.Equal(s.Writes, want) {
		t.Errorf("write log %v, want %v", s.Writes, want)
	}
}

func TestKeyedChildFake(t *testing.T) {
	ctx := context.Background()
	s := NewChildStore()
	s.SeedRunning("c1")
	s.Complete("c2", false, "r", "", S0-1000)
	out, err := s.GetChildResult(ctx, "c2")
	if err != nil || !out.Completed || out.Failed || out.Result != "r" {
		t.Errorf("c2 = %+v, %v", out, err)
	}
	if at, ok, _ := s.GetChildCompletedAtMs(ctx, "c2"); !ok || at != S0-1000 {
		t.Errorf("GetChildCompletedAtMs(c2) = %d, %t, want S0-1000, true", at, ok)
	}
	// An unseeded id is answered as Postgres answers a missing row: an empty outcome and no error, not "not found".
	for _, id := range []string{"c1", "unseeded"} {
		out, err := s.GetChildResult(ctx, id)
		if err != nil || out.Completed || out.Failed {
			t.Errorf("GetChildResult(%s) = %+v, %v, want an empty outcome with no error", id, out, err)
		}
		if _, ok, err := s.GetChildCompletedAtMs(ctx, id); ok || err != nil {
			t.Errorf("GetChildCompletedAtMs(%s) ok=%t err=%v, want ok=false", id, ok, err)
		}
	}
}

func TestBoundaryAccessLog(t *testing.T) {
	log := &AccessLog{}
	caller := &RecordingCaller{Log: log}
	if _, err := caller.Call(context.Background(), "svc", "after", "{}"); err != nil {
		t.Fatal(err)
	}
	children := NewChildStore()
	children.Log = log
	children.GetChildResult(context.Background(), "c1")
	if got := log.Entries("service"); !slices.Equal(got, []Access{{"service", "call", "svc/after"}}) {
		t.Errorf("service entries %v", got)
	}
	if got := log.Entries("child"); len(got) != 1 || got[0].Op != "get" {
		t.Errorf("child entries %v", got)
	}
	if len(log.Entries("promise")) != 0 {
		t.Error("a boundary nobody touched has accesses")
	}
}
