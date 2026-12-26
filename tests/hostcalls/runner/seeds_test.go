//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

func seedsFor(t *testing.T, raw map[string]string) []SeedSpec {
	t.Helper()
	m := make(map[string]json.RawMessage)
	for k, v := range raw {
		m[k] = json.RawMessage(v)
	}
	seeds, err := ParseSeeds(m)
	if err != nil {
		t.Fatal(err)
	}
	return seeds
}

func assertUnmeasured(t *testing.T, got *Unmeasured, want string) {
	t.Helper()
	if got == nil || !strings.Contains(got.Reason, want) {
		t.Errorf("got %v, want UNMEASURED containing %q", got, want)
	}
}

func TestSeedsReadBackThroughEveryRead(t *testing.T) {
	ctx := context.Background()
	seeds := seedsFor(t, map[string]string{
		"child:c1":   `{"state":"running"}`,
		"child:c2":   `{"state":"completed","result":"r"}`,
		"promise:p1": `{"state":"resolved","result":"1"}`,
	})
	build := func() (*PromiseStore, *ChildStore) {
		p, c := NewPromiseStore("w"), NewChildStore()
		Apply(seeds, p, c, nil)
		return p, c
	}
	p, c := build()
	if u := Verify(ctx, seeds, p, c, nil, ReadBackOptions{}); u != nil {
		t.Fatalf("clean seeds: %v", u)
	}
	t.Run("a fake that drops the write", func(t *testing.T) {
		p, c := NewPromiseStore("w"), NewChildStore()
		c.DropWrites = true
		done := seedsFor(t, map[string]string{"child:c1": `{"state":"completed","result":"r"}`})
		Apply(done, p, c, nil)
		assertUnmeasured(t, Verify(ctx, done, p, c, nil, ReadBackOptions{}), "seed c1 read back running, declared completed")
	})
	t.Run("the completion instant is missing", func(t *testing.T) {
		p, c := NewPromiseStore("w"), NewChildStore()
		c.DropCompletedAt = true
		Apply(seeds, p, c, nil)
		assertUnmeasured(t, Verify(ctx, seeds, p, c, nil, ReadBackOptions{}), "seed c2: GetChildCompletedAtMs ok=false, want S0-1000")
		if u := Verify(ctx, seeds, p, c, nil, ReadBackOptions{SkipInstantCheck: true}); u != nil {
			t.Errorf("with the instant check disabled the run proceeds: %v", u)
		}
	})
	t.Run("the instant is after S0", func(t *testing.T) {
		late := append([]SeedSpec(nil), seeds...)
		for i := range late {
			if late[i].ID == "c2" {
				late[i].InstantMs = S0 + 3600000
			}
		}
		p, c := NewPromiseStore("w"), NewChildStore()
		Apply(late, p, c, nil)
		assertUnmeasured(t, Verify(ctx, late, p, c, nil, ReadBackOptions{}), "seed c2 completes after S0")
	})
	t.Run("a promise the store lost", func(t *testing.T) {
		p, c := NewPromiseStore("w"), NewChildStore()
		Apply(seeds, p, c, nil)
		p2 := NewPromiseStore("w")
		assertUnmeasured(t, Verify(ctx, seeds, p2, c, nil, ReadBackOptions{}), "seed p1 read back pending, declared resolved")
	})
}

func TestParseSeedsRefusesWhatTheRunnerOwns(t *testing.T) {
	for name, raw := range map[string]map[string]json.RawMessage{
		"completed_at": {"child:c1": json.RawMessage(`{"state":"completed","completed_at":1}`)},
		"bad kind":     {"signal:s1": json.RawMessage(`{"state":"pending"}`)},
		"bad state":    {"child:c1": json.RawMessage(`{"state":"pending"}`)},
	} {
		if _, err := ParseSeeds(raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The instant is load-bearing: with the read-back's check disabled so the run proceeds, a completed child with no instant, or one that completes
// after S0, does not read as completed. Never a pass in either form.
func TestCompletionInstantIsLoadBearing(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, pollChildWat)
	seeds := seedsFor(t, map[string]string{"child:c2": `{"state":"completed","result":"r"}`})
	answer := func(t *testing.T, seeds []SeedSpec, drop bool) string {
		t.Helper()
		in := Input{Promises: NewPromiseStore("w"), Children: NewChildStore()}
		in.Children.DropCompletedAt = drop
		Apply(seeds, in.Promises, in.Children, nil)
		out, err := Run(ctx, wasm, in)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range out.Raw {
			if d.Identity == "core:cleat_poll_child" && d.Answer != nil {
				return *d.Answer
			}
		}
		t.Fatalf("no poll_child answer in %+v (engine error %q)", out.Raw, out.Err)
		return ""
	}
	if got := answer(t, seeds, false); got != `{"status":"completed","result":"r"}` {
		t.Errorf("the seed with its instant answers %s", got)
	}
	if got := answer(t, seeds, true); !strings.HasPrefix(got, `{"status":"failed","error":"child is complete but has no completion timestamp`) {
		t.Errorf("without the instant the answer is %s", got)
	}
	late := append([]SeedSpec(nil), seeds...)
	late[0].InstantMs = S0 + 3600000
	if got := answer(t, late, false); got != `{"status":"running"}` {
		t.Errorf("a child completing after S0 answers %s, want running", got)
	}
}

func TestFromOfARaisedStepIsUnmeasured(t *testing.T) {
	steps := []guard.StepResult{{Path: "0", Op: "create_promise", Outcome: guard.Raised}, {Path: "1", Op: "create_promise", Outcome: guard.OK}}
	assertUnmeasured(t, ResolveFrom(steps, "0"), "`$from 0` is not ok")
	assertUnmeasured(t, ResolveFrom(steps, "3"), "`$from 3` names a step that did not run")
	if u := ResolveFrom(steps, "1"); u != nil {
		t.Errorf("an ok step produces a value: %v", u)
	}
}
