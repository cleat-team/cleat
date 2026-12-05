package kvstore

// delete answers the outcome of its own delete, and a missing key is a
// NON-WRITING outcome that stores no dedup token (row 7c).

import (
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

func TestADeleteAnswersTheOutcomeOfItsOwnDelete(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)
			tid := uuid.New()
			wf := "wf-" + uuid.NewString()
			run := "run-" + uuid.NewString()
			suffix := uuid.NewString()
			k := "del-" + suffix
			t.Cleanup(func() {
				cleanupDialectKV(p, tid, []string{k})
				cleanupDedupTenant(t, p, tid)
			})

			seedDialectKV(t, p, tid, k, `{"v":"here"}`)

			// STEP 1 deletes. STEP 2 must be a DIFFERENT step: the same
			// (RunID, Step, "delete") would reuse the token and replay the
			// stored {"deleted":true}, so the assertion below would never
			// reach the delete at all.
			out, err := p.delete(dedupCtx(tid, wf, run, 1), DeleteInput{Key: k})
			if err != nil {
				t.Fatalf("delete: %v", err)
			}
			if !out.Deleted {
				t.Fatalf("delete = %+v, want deleted:true", out)
			}
			if got, err := p.get(callCtx(tid), GetInput{Key: k}); err != nil {
				t.Fatalf("get after delete: %v", err)
			} else if got.Found {
				t.Fatalf("the key survived a deleted:true delete (version %d)", got.Version)
			}
			if n := countDedupTokenRows(t, p, tid, writeToken(tid, "delete", wf, run, 1)); n != 1 {
				t.Fatalf("a deleted:true delete left %d token row(s), want 1", n)
			}

			out, err = p.delete(dedupCtx(tid, wf, run, 2), DeleteInput{Key: k})
			if err != nil {
				t.Fatalf("second delete: %v", err)
			}
			if out.Deleted {
				t.Fatalf("deleting a missing key answered deleted:true")
			}
			if n := countDedupTokenRows(t, p, tid, writeToken(tid, "delete", wf, run, 2)); n != 0 {
				t.Fatalf("a deleted:false delete left %d token row(s), want 0 (row 7c): "+
					"a crash and re-run would then replay the false answer", n)
			}

			// Design 5.5, asserted directly: because the missing-key delete
			// stored no token, the same step can legitimately answer deleted:true
			// on a re-execution once the key exists.
			seedDialectKV(t, p, tid, k, `{"v":"back"}`)
			out, err = p.delete(dedupCtx(tid, wf, run, 2), DeleteInput{Key: k})
			if err != nil {
				t.Fatalf("re-execution of a deleted:false step: %v", err)
			}
			if !out.Deleted {
				t.Fatalf("re-execution of a step that answered deleted:false answered deleted:false again; "+
					"a stored false answer would replay forever (design 5.5): %+v", out)
			}

			if n := countDedupTokenRows(t, p, tid, writeToken(tid, "delete", wf, run, 2)); n != 1 {
				t.Fatalf("the re-execution's deleted:true left %d token row(s), want 1", n)
			}
		})
	}
}
