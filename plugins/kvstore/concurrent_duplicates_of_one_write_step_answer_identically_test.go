package kvstore

// Task item 8(iv): N executions of one step racing on one write.
//
// SIX ROUNDS, not one. Design 5.8's measured argument (cleat#1755): a
// single round of eight racers caught a comparable race about four times in
// ten; six rounds caught it ten times in ten. A regression test that catches
// its own defect 40% of the time is a green that reads as coverage.
//
// Every racer calls the REGISTERED PluginFunc, so the typed marshal/unmarshal
// pair is part of what is exercised. The dialect subtest is OUTERMOST so the
// mysql and mssql arms yield exactly one skip each.

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

const (
	duplicateRacers = 8
	duplicateRounds = 6
)

func TestConcurrentDuplicatesOfOneWriteStepAnswerIdentically(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)
			putFn := registeredFunc(t, p, "put")
			delFn := registeredFunc(t, p, "delete")

			t.Run("an unconditional put", func(t *testing.T) {
				for round := 1; round <= duplicateRounds; round++ {
					// A FRESH tenant per round: the rate limiter, if it is ever
					// built, could otherwise refuse a later round's racers and
					// turn this into a test of the limiter.
					tid := uuid.New()
					wf := "wf-" + uuid.NewString()
					run := "run-" + uuid.NewString()
					key := fmt.Sprintf("race-uncond-%s-%d", uuid.NewString(), round)
					t.Cleanup(func() {
						cleanupDialectKV(p, tid, []string{key})
						cleanupDedupTenant(t, p, tid)
					})
					ctx := dedupCtx(tid, wf, run, 1)
					in := fmt.Sprintf(`{"key":%q,"value":{"round":%d}}`, key, round)

					got := raceAll(t, duplicateRacers, func() (string, error) { return putFn(ctx, in) })
					assertAllTheSame(t, got)
					var out PutOutput
					if err := json.Unmarshal([]byte(got[0].out), &out); err != nil {
						t.Fatalf("round %d: unmarshal %q: %v", round, got[0].out, err)
					}
					want := PutOutput{Written: true, Created: true, Version: 1, Found: true}
					if out != want {
						t.Fatalf("round %d: put = %+v, want %+v (%s)", round, out, want, got[0].out)
					}
					assertVersionAndRows(t, p, tid, key, 1, 1)
				}
			})

			t.Run("a conditional put", func(t *testing.T) {
				for round := 1; round <= duplicateRounds; round++ {
					tid := uuid.New()
					wf := "wf-" + uuid.NewString()
					run := "run-" + uuid.NewString()
					key := fmt.Sprintf("race-cond-%s-%d", uuid.NewString(), round)
					t.Cleanup(func() {
						cleanupDialectKV(p, tid, []string{key})
						cleanupDedupTenant(t, p, tid)
					})
					seedDialectKV(t, p, tid, key, `{"seeded":true}`)
					ctx := dedupCtx(tid, wf, run, 1)
					in := fmt.Sprintf(`{"key":%q,"value":{"round":%d},"expected_version":1}`, key, round)

					got := raceAll(t, duplicateRacers, func() (string, error) { return putFn(ctx, in) })
					assertAllTheSame(t, got)
					var out PutOutput
					if err := json.Unmarshal([]byte(got[0].out), &out); err != nil {
						t.Fatalf("round %d: unmarshal %q: %v", round, got[0].out, err)
					}
					want := PutOutput{Written: true, Version: 2, Found: true}
					if out != want {
						t.Fatalf("round %d: conditional put = %+v, want %+v. A false conflict here "+
							"means the token was inserted AFTER the write, so the losers raced the "+
							"row instead of blocking on the token (%s)", round, out, want, got[0].out)
					}
					assertVersionAndRows(t, p, tid, key, 2, 1)
				}
			})

			t.Run("a delete", func(t *testing.T) {
				for round := 1; round <= duplicateRounds; round++ {
					tid := uuid.New()
					wf := "wf-" + uuid.NewString()
					run := "run-" + uuid.NewString()
					key := fmt.Sprintf("race-del-%s-%d", uuid.NewString(), round)
					t.Cleanup(func() {
						cleanupDialectKV(p, tid, []string{key})
						cleanupDedupTenant(t, p, tid)
					})
					seedDialectKV(t, p, tid, key, `{"seeded":true}`)
					ctx := dedupCtx(tid, wf, run, 1)
					in := fmt.Sprintf(`{"key":%q}`, key)

					got := raceAll(t, duplicateRacers, func() (string, error) { return delFn(ctx, in) })
					assertAllTheSame(t, got)
					var out DeleteOutput
					if err := json.Unmarshal([]byte(got[0].out), &out); err != nil {
						t.Fatalf("round %d: unmarshal %q: %v", round, got[0].out, err)
					}
					if !out.Deleted {
						t.Fatalf("round %d: delete = %+v, want deleted:true. A false deleted:false "+
							"means the token was inserted AFTER the delete, so the losers each "+
							"tried the DELETE themselves (%s)", round, out, got[0].out)
					}
					if got, err := p.get(callCtx(tid), GetInput{Key: key}); err != nil {
						t.Fatalf("round %d: get: %v", round, err)
					} else if got.Found {
						t.Fatalf("round %d: the key survived %d racers of one delete step", round, duplicateRacers)
					}
					if n := countDedupTokenRows(t, p, tid, writeToken(tid, "delete", wf, run, 1)); n != 1 {
						t.Fatalf("round %d: %d dedup row(s) for the step, want exactly 1", round, n)
					}
				}
			})
		})
	}
}

type raceResult struct {
	out string
	err error
}

// raceAll runs fn n times concurrently and returns every result.
func raceAll(t *testing.T, n int, fn func() (string, error)) []raceResult {
	t.Helper()
	results := make([]raceResult, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start // release every racer together, so they actually collide
			out, err := fn()
			results[i] = raceResult{out: out, err: err}
		}(i)
	}
	close(start)
	wg.Wait()
	return results
}

// assertAllTheSame fails if any racer errored or answered differently from the
// first. Identical answers are the property: one write, N replays.
func assertAllTheSame(t *testing.T, results []raceResult) {
	t.Helper()
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("racer %d failed: %v", i, r.err)
		}
		if r.out != results[0].out {
			t.Fatalf("racer %d answered %s, racer 0 answered %s; duplicates of one step must "+
				"answer identically", i, r.out, results[0].out)
		}
	}
}

// assertVersionAndRows checks the ground truth after a race: the stored version
// and the number of dedup rows at that step.
func assertVersionAndRows(t *testing.T, p *Plugin, tid uuid.UUID, key string, wantVersion, wantRows int) {
	t.Helper()
	got, err := p.get(callCtx(tid), GetInput{Key: key})
	if err != nil {
		t.Fatalf("get %q after the race: %v", key, err)
	}
	if !got.Found || got.Version != wantVersion {
		t.Fatalf("ground truth: found=%v version=%d, want version %d", got.Found, got.Version, wantVersion)
	}
	if n := countDedupRowsForTenant(t, p, tid); n != wantRows {
		t.Fatalf("ground truth: %d dedup row(s) for the tenant, want %d", n, wantRows)
	}
}

func countDedupRowsForTenant(t *testing.T, p *Plugin, tid uuid.UUID) int {
	t.Helper()
	var n int
	if err := plugin.ScanRow(p.db.QueryRow(plugin.ForTenant(context.Background(), tid),
		`SELECT count(*) FROM kv_dedup WHERE tenant_id = $1`, tid), &n); err != nil {
		t.Fatalf("counting dedup rows: %v", err)
	}
	return n
}
