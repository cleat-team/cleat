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

// TestAnOverByteQuotaAppendWritesNothingAndStoresNoToken exercises the BYTE
// half of row 11's quota (256 MiB in production), which the event-count half's
// test cannot: appendEventQuota stays at its default, so only the byte arm can
// refuse. The tenant already holds one ~100-byte event and the byte quota is
// lowered to 50, so the next append crosses it.
//
// The mutant is to delete the `|| used+int64(len(in.Event)) > appendByteQuota`
// arm: the append lands, so the event-count and no-token assertions go red.
// Without this test that arm is exercised by nothing and could be deleted with
// every test still green (CLAUDE.md: a condition that never decides anything
// cannot be observed to be wrong).
func TestAnOverByteQuotaAppendWritesNothingAndStoresNoToken(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)

			// Only the byte arm may refuse: the event count is far under its
			// default quota, and the byte quota is lowered here.
			oldBytes := appendByteQuota
			appendByteQuota = 50
			t.Cleanup(func() { appendByteQuota = oldBytes })

			tid := uuid.New()
			streamID := "quota-bytes-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })

			// One ~100-byte stored event, so the refusal is driven by USED
			// bytes plus the new event's, not by an empty table.
			seedESEvent(t, p, tid, streamID, 1, `"`+strings.Repeat("a", 100)+`"`)

			refusedToken := appendToken(tid, "append", "wf-quota-bytes", "run-quota-bytes", 2)
			_, err := p.append(dedupCtx(tid, "wf-quota-bytes", "run-quota-bytes", 2),
				AppendInput{StreamID: streamID, Event: []byte(`{"n":1}`)})
			if err == nil || !strings.Contains(err.Error(), "quota:") {
				t.Fatalf("error = %v, want a quota: refusal from the byte arm", err)
			}
			if n := countESEvents(t, p, tid, streamID); n != 1 {
				t.Errorf("%d event rows, want 1 (an over-byte-quota append must write nothing)", n)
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
