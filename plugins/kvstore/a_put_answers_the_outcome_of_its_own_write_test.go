package kvstore

// put answers the outcome of its own write: created vs updated, a conditional
// match, a conflict and what the current version is (design 4.2, 5.5).
//
// The row-7c assertions at the end are load bearing: a NON-WRITING outcome must
// leave no dedup token. If it did, a re-execution after a crash would replay
// the stored conflict forever, inverting design 5.5's "a put that conflicts,
// crashes and re-runs may succeed on the second run".

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

func TestAPutAnswersTheOutcomeOfItsOwnWrite(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)
			tid := uuid.New()
			wf := "wf-" + uuid.NewString()
			run := "run-" + uuid.NewString()
			suffix := uuid.NewString()
			kUncond := "uncond-" + suffix
			kCond := "cond-" + suffix
			kSame := "same-" + suffix
			kMismatch := "mismatch-" + suffix
			kMissing := "missing-" + suffix
			kNull := "null-" + suffix
			keys := []string{kUncond, kCond, kSame, kMismatch, kMissing, kNull}
			t.Cleanup(func() {
				cleanupDialectKV(p, tid, keys)
				cleanupDedupTenant(t, p, tid)
			})

			t.Run("an unconditional first write is created v1", func(t *testing.T) {
				out, err := p.put(dedupCtx(tid, wf, run, 1), PutInput{Key: kUncond, Value: json.RawMessage(`{"a":1}`)})
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				want := PutOutput{Written: true, Created: true, Version: 1, Found: true}
				if out != want {
					t.Fatalf("put = %+v, want %+v", out, want)
				}
			})

			t.Run("a second unconditional write updates and is not created", func(t *testing.T) {
				out, err := p.put(dedupCtx(tid, wf, run, 2), PutInput{Key: kUncond, Value: json.RawMessage(`{"a":2}`)})
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				want := PutOutput{Written: true, Created: false, Version: 2, Found: true}
				if out != want {
					t.Fatalf("put = %+v, want %+v", out, want)
				}
			})

			t.Run("a conditional write that matches takes the next version", func(t *testing.T) {
				seedDialectKV(t, p, tid, kCond, `{"v":1}`)
				out, err := p.put(dedupCtx(tid, wf, run, 3),
					PutInput{Key: kCond, Value: json.RawMessage(`{"v":2}`), ExpectedVersion: intPtr(1)})
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				want := PutOutput{Written: true, Version: 2, Found: true}
				if out != want {
					t.Fatalf("put = %+v, want %+v", out, want)
				}
			})

			t.Run("a conditional write of the SAME value still succeeds", func(t *testing.T) {
				// Design section 12 item 17: MySQL's affected-rows count for an
				// UPDATE that sets a column to its existing value is 0 unless the
				// version is bumped -- and ours always is, which is what makes
				// rows == 0 mean "no row matched" rather than "nothing changed".
				seedDialectKV(t, p, tid, kSame, `{"v":"same"}`)
				out, err := p.put(dedupCtx(tid, wf, run, 4),
					PutInput{Key: kSame, Value: json.RawMessage(`{"v":"same"}`), ExpectedVersion: intPtr(1)})
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				want := PutOutput{Written: true, Version: 2, Found: true}
				if out != want {
					t.Fatalf("put = %+v, want %+v (a same-value conditional must still be a write)", out, want)
				}
			})

			t.Run("a conditional mismatch answers conflict with the current version and writes nothing", func(t *testing.T) {
				seedDialectKV(t, p, tid, kMismatch, `{"v":"kept"}`)
				out, err := p.put(dedupCtx(tid, wf, run, 5),
					PutInput{Key: kMismatch, Value: json.RawMessage(`{"v":"nope"}`), ExpectedVersion: intPtr(9)})
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				want := PutOutput{Written: false, Conflict: true, CurrentVersion: 1, Found: true}
				if out != want {
					t.Fatalf("put = %+v, want %+v", out, want)
				}
				got, err := p.get(callCtx(tid), GetInput{Key: kMismatch})
				if err != nil {
					t.Fatalf("get after a conflict: %v", err)
				}
				if got.Version != 1 || !strings.Contains(string(got.Value), "kept") {
					t.Fatalf("after a conflict the row is version %d value %s; want the seeded v1", got.Version, got.Value)
				}
			})

			t.Run("a conditional write on a missing key answers found:false and writes nothing", func(t *testing.T) {
				out, err := p.put(dedupCtx(tid, wf, run, 6),
					PutInput{Key: kMissing, Value: json.RawMessage(`{"v":1}`), ExpectedVersion: intPtr(1)})
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				want := PutOutput{Written: false, Found: false}
				if out != want {
					t.Fatalf("put = %+v, want %+v", out, want)
				}
				if got, err := p.get(callCtx(tid), GetInput{Key: kMissing}); err != nil {
					t.Fatalf("get after a missing-key conditional: %v", err)
				} else if got.Found {
					t.Fatalf("a conditional put on a missing key created the key (found=%v)", got.Found)
				}
			})

			t.Run("expected_version 0 is refused before any statement", func(t *testing.T) {
				_, err := p.put(dedupCtx(tid, wf, run, 7),
					PutInput{Key: kMissing, Value: json.RawMessage(`1`), ExpectedVersion: intPtr(0)})
				if err == nil || !strings.Contains(err.Error(), "invalid_input: expected_version must be >= 1") {
					t.Fatalf("error = %v, want the expected_version refusal", err)
				}
			})

			t.Run("an explicit JSON null is stored", func(t *testing.T) {
				// Distinct from an ABSENT value, which T3 refuses. The stored
				// null is a legitimate value and a re-execution replays it.
				out, err := p.put(dedupCtx(tid, wf, run, 8), PutInput{Key: kNull, Value: json.RawMessage(`null`)})
				if err != nil {
					t.Fatalf("put: %v", err)
				}
				if !out.Written || out.Version != 1 {
					t.Fatalf("put = %+v, want a written v1", out)
				}
				got, err := p.get(callCtx(tid), GetInput{Key: kNull})
				if err != nil {
					t.Fatalf("get: %v", err)
				}
				if !got.Found || string(got.Value) != "null" {
					t.Fatalf("get = %+v, want found with value null", got)
				}
			})

			// Row 7c, the put half: a non-writing outcome rolls the token back.
			// Without this, "commit the token before returning the non-writing
			// outcome" is green everywhere and a crash-time re-run replays a
			// conflict that design 5.5 says may succeed on the second run.
			t.Run("a non-writing outcome leaves no dedup token", func(t *testing.T) {
				for _, step := range []int{5, 6} {
					token := writeToken(tid, "put", wf, run, step)
					if n := countDedupTokenRows(t, p, tid, token); n != 0 {
						t.Fatalf("step %d left %d dedup row(s) after a non-writing outcome; want 0 (row 7c)", step, n)
					}
				}
			})

			// Design 5.5, asserted directly rather than through its mechanism:
			// because the conflict stored no token, the SAME step can run again
			// and write. This is the property row 7c's rollback exists for -- the
			// absence above is only interesting because of it.
			t.Run("a conflicted step can write on a re-execution", func(t *testing.T) {
				out, err := p.put(dedupCtx(tid, wf, run, 5),
					PutInput{Key: kMismatch, Value: json.RawMessage(`{"v":"retried"}`), ExpectedVersion: intPtr(1)})
				if err != nil {
					t.Fatalf("re-execution after a conflict: %v", err)
				}
				want := PutOutput{Written: true, Version: 2, Found: true}
				if out != want {
					t.Fatalf("re-execution after a conflict = %+v, want %+v; a stored conflict token "+
						"would replay it forever (design 5.5)", out, want)
				}
			})
		})
	}
}
