package engine

import (
	"context"
	"testing"
)

// cleat#4552. ReadQueryStateVersion is what a min_state_version wait polls, and it is written four times (PostgreSQL's two-table join under RLS, MySQL's single row, SQL Server's single row
// under the tenant's session context, and the sharded router). The handler tests fake it, so nothing else drives the real thing on every dialect. What is pinned: it returns the version
// and the status of a run that exists, they agree with what GetWorkflowByID reports for the same run (two read paths that must not drift), a run that does not exist is "not found" and
// not an error and not version 0, and a settled run reads as unreachable while a running one does not.
func TestEveryStoreReadsTheQueryStateVersion(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			r, ok := store.(QueryStateVersionReader)
			if !ok {
				t.Fatalf("%T does not implement QueryStateVersionReader", store)
			}

			id := newIntentWorkflow(t, ctx, store, "qsv-reader")
			wf, err := claimSpecific(t, ctx, store, id, "w-reader")
			if err != nil {
				t.Fatalf("PRECONDITION FAILED: claim: %v", err)
			}

			read := func(what string) QueryStateVersionInfo {
				t.Helper()
				info, found, err := r.ReadQueryStateVersion(ctx, id)
				if err != nil || !found {
					t.Fatalf("%s: ReadQueryStateVersion = %+v found=%v err=%v, want the run", what, info, found, err)
				}
				return info
			}
			agrees := func(what string, info QueryStateVersionInfo) {
				t.Helper()
				got, err := store.GetWorkflowByID(ctx, id)
				if err != nil || got == nil {
					t.Fatalf("%s: GetWorkflowByID: %v", what, err)
				}
				if got.StateVersion == nil || *got.StateVersion != info.Version || got.Status != info.Status {
					t.Errorf("%s: ReadQueryStateVersion says version %d status %q, GetWorkflowByID says version %v status %q: the two read paths disagree", what, info.Version, info.Status, got.StateVersion, got.Status)
				}
			}

			info := read("a claimed run that has published nothing")
			if info.Version != 0 || info.Status != "running" || info.Unreachable() {
				t.Errorf("before any publish: %+v, want version 0, status running, reachable", info)
			}
			agrees("before any publish", info)

			if err := store.PublishQueryState(ctx, id, "w-reader", wf.Generation, map[string]string{"status": "open"}); err != nil {
				t.Fatalf("PRECONDITION FAILED: publish: %v", err)
			}
			info = read("after a publish")
			if info.Version != 1 {
				t.Errorf("after one changing publish: version %d, want 1", info.Version)
			}
			agrees("after a publish", info)

			if err := store.CompleteWorkflow(ctx, id, "w-reader", wf.Generation, `{}`, map[string]string{"status": "closed"}); err != nil {
				t.Fatalf("PRECONDITION FAILED: complete: %v", err)
			}
			info = read("after the run completed")
			if info.Version != 2 || !info.Unreachable() {
				t.Errorf("after completing with a different state: %+v, want version 2 and unreachable (a finished run takes no further write)", info)
			}
			agrees("after completion", info)

			if got, found, err := r.ReadQueryStateVersion(ctx, "qsv-reader-no-such-run"); err != nil || found {
				t.Errorf("a run that does not exist: %+v found=%v err=%v, want not found and no error", got, found, err)
			}
		})
	}
}
