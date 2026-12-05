package eventstore

// The per-tenant quota (design row 11): over quota writes nothing and stores no
// token, and a re-execution after the tenant crossed the bound still answers
// its stored sequence rather than an error for a write that happened (D3).

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine/testutil"
)

// TestAnOverQuotaAppendWritesNothingAndStoresNoToken lowers the event quota to
// two, fills it, and asserts the third append is refused with quota: while the
// event count stays at two and no token row exists for the refused step.
//
// The mutant is to remove the quota check: the third event lands and both the
// count and the no-token assertions go red.
func TestAnOverQuotaAppendWritesNothingAndStoresNoToken(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)

			oldQuota := appendEventQuota
			appendEventQuota = 2
			t.Cleanup(func() { appendEventQuota = oldQuota })

			tid := uuid.New()
			streamID := "quota-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			for step := 1; step <= 2; step++ {
				if _, err := p.append(dedupCtx(tid, "wf-quota", "run-quota", step),
					AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)}); err != nil {
					t.Fatalf("append %d within quota: %v", step, err)
				}
			}
			refusedToken := appendToken(tid, "append", "wf-quota", "run-quota", 3)
			_, err := p.append(dedupCtx(tid, "wf-quota", "run-quota", 3),
				AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err == nil || !strings.Contains(err.Error(), "quota:") {
				t.Fatalf("error = %v, want a quota: refusal", err)
			}
			if n := countESEvents(t, p, tid, streamID); n != 2 {
				t.Errorf("%d event rows, want 2 (an over-quota append must write nothing)", n)
			}
			if n := countESDedupToken(t, p, tid, refusedToken); n != 0 {
				t.Errorf("the refused step stored a token row (%d); an over-quota append must store none", n)
			}
		})
	}
}

// TestARefusedOverQuotaAppendReplaysAStoredToken is D3's test: a re-execution
// whose first call committed must answer its stored sequence even though the
// tenant is now over quota.
//
// The mutant is to skip the replayIfStored read on the quota refusal path: the
// call errors instead of answering and this is red. Without this test,
// replayIfStored could be called by nothing and every other test would stay
// green -- the "mechanism wired to nothing" class.
func TestARefusedOverQuotaAppendReplaysAStoredToken(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)

			tid := uuid.New()
			streamID := "quota-replay-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })
			ctx := dedupCtx(tid, "wf-quota-replay", "run-quota-replay", 1)

			first, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("first append: %v", err)
			}

			oldQuota := appendEventQuota
			appendEventQuota = 0 // the tenant is now over quota
			t.Cleanup(func() { appendEventQuota = oldQuota })

			second, err := p.append(ctx, AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err != nil {
				t.Fatalf("a re-execution over quota errored instead of answering its stored result: %v", err)
			}
			if second != first {
				t.Errorf("re-execution answered %+v, want the stored %+v", second, first)
			}
			if n := countESEvents(t, p, tid, streamID); n != 1 {
				t.Errorf("%d event rows, want 1", n)
			}
			if n := countESDedupRows(t, p, tid); n != 1 {
				t.Errorf("%d dedup token rows, want 1", n)
			}
		})
	}
}
