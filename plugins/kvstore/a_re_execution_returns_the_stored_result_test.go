package kvstore

// Task item 8(i): a re-execution of one step returns the stored result, with
// one write and no false conflict.
//
// This is a TWO-CALL RE-EXECUTION: it proves the token answers a repeated call.
// It does NOT place a fault between the plugin function's commit and the
// engine's history record -- that window is UNMEASURED (design section 12; the
// PR says so rather than claiming the crash window is closed).

import (
	"encoding/json"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

func TestAReExecutionReturnsTheStoredResult(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)
			tid := uuid.New()
			wf := "wf-" + uuid.NewString()
			run := "run-" + uuid.NewString()
			suffix := uuid.NewString()
			kPut := "reexec-put-" + suffix
			kDel := "reexec-del-" + suffix
			t.Cleanup(func() {
				cleanupDialectKV(p, tid, []string{kPut, kDel})
				cleanupDedupTenant(t, p, tid)
			})

			t.Run("put", func(t *testing.T) {
				ctx := dedupCtx(tid, wf, run, 1)
				first, err := p.put(ctx, PutInput{Key: kPut, Value: json.RawMessage(`{"n":1}`)})
				if err != nil {
					t.Fatalf("first put: %v", err)
				}
				if !first.Created || first.Version != 1 {
					t.Fatalf("first put = %+v, want created v1", first)
				}
				second, err := p.put(ctx, PutInput{Key: kPut, Value: json.RawMessage(`{"n":2}`)})
				if err != nil {
					t.Fatalf("second put: %v", err)
				}
				if second != first {
					t.Fatalf("second put = %+v, want the stored result %+v", second, first)
				}
				got, err := p.get(callCtx(tid), GetInput{Key: kPut})
				if err != nil {
					t.Fatalf("get: %v", err)
				}
				if got.Version != 1 {
					t.Fatalf("version = %d after two calls of one step, want 1 (the second must not write)", got.Version)
				}
				if n := countDedupTokenRows(t, p, tid, writeToken(tid, "put", wf, run, 1)); n != 1 {
					t.Fatalf("%d dedup row(s) for the step, want exactly 1", n)
				}
			})

			t.Run("delete", func(t *testing.T) {
				seedDialectKV(t, p, tid, kDel, `{"v":"gone soon"}`)
				ctx := dedupCtx(tid, wf, run, 2)
				first, err := p.delete(ctx, DeleteInput{Key: kDel})
				if err != nil {
					t.Fatalf("first delete: %v", err)
				}
				if !first.Deleted {
					t.Fatalf("first delete = %+v, want deleted:true", first)
				}
				second, err := p.delete(ctx, DeleteInput{Key: kDel})
				if err != nil {
					t.Fatalf("second delete: %v", err)
				}
				if !second.Deleted {
					t.Fatalf("second delete = %+v, want the STORED deleted:true, not a fresh deleted:false", second)
				}
				if n := countDedupTokenRows(t, p, tid, writeToken(tid, "delete", wf, run, 2)); n != 1 {
					t.Fatalf("%d dedup row(s) for the step, want exactly 1", n)
				}
			})
		})
	}
}
