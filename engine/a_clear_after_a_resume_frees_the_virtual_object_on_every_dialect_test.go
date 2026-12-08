package engine

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// cleat#4704. A clear records no event, so the first call a resumed workflow makes can be a clear that arrives while the session is still replaying. It was
// treated as a replayed clear, which forgets the key without releasing it, and nothing later released it: another workflow wanting the same virtual object
// suspended until the run ended or the key's 24-hour TTL expired. This runs the two workflows through SetScope on a real store, on every dialect.
func TestAClearAfterAResumeFreesTheVirtualObjectOnEveryDialect(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			a := seedWorkflowForLock(t, store)
			b := seedWorkflowForLock(t, store)
			// Unique per run: no fixture from another run can hold it, whatever a dialect's cleanup covers.
			inst := fmt.Sprintf("o1-%s-%d", backend.Name(), time.Now().UnixNano())
			key := scopeKeyOf("order", inst)
			sess := func(wf string, history []EventRecord) *execSession {
				eng := NewEngine(nil, nil, WithWorkflowID(wf), WithTenantID(DefaultTenantUUID), WithConcurrencyKeyStore(store))
				return &execSession{engine: eng, workflowID: wf, isReplay: len(history) > 0, history: history,
					deferrals: map[string]string{}, queryState: map[string]string{}, nowMs: time.Now().UnixMilli()}
			}
			// teardown's defer runs before this cleanup and closes the pool, so the releases here may do nothing; teardown clears concurrency_keys itself.
			t.Cleanup(func() {
				_, _ = store.ReleaseConcurrencyKey(ctx, key, a)
				_, _ = store.ReleaseConcurrencyKey(ctx, key, b)
			})

			// Segment 1, fresh: A takes the object and returns as a suspension would. The executor returns before the completed-run release, so the
			// row is still held. The suspension is modelled here, not driven: driving one needs a guest module.
			s1 := sess(a, nil)
			s1.SetScope(ctx, nil, "order", inst, 0, 0)
			if s1.suspendErr != nil || !s1.scopeSet || len(s1.history) != 1 || s1.history[0].ScopeKey != key || s1.history[0].Err != "" {
				t.Fatalf("PRECONDITION: A did not take %s: suspendErr %v, scopeSet %v, history %+v", key, s1.suspendErr, s1.scopeSet, s1.history)
			}

			// Control: while A holds the key, B's SetScope is refused and suspends. This is what B saw after A's clear, before the fix.
			ctl := sess(b, nil)
			ctl.SetScope(ctx, nil, "order", inst, 0, 0)
			if ctl.suspendErr == nil || !strings.Contains(ctl.suspendErr.Reason, "held by another workflow") || ctl.scopeSet {
				t.Fatalf("CONTROL: B was not refused while A holds the key (suspendErr %v, scopeSet %v), so the final assertion cannot show anything", ctl.suspendErr, ctl.scopeSet)
			}

			// Segment 2, the resume: replay A's recorded acquisition, then clear as the first new call.
			s2 := sess(a, append([]EventRecord(nil), s1.history...))
			s2.SetScope(ctx, nil, "order", inst, 0, 0)
			if !(s2.isReplay && s2.stepCount == len(s2.history) && s2.scopeSet && len(s2.heldScopes) == 1) {
				t.Fatalf("PRECONDITION: the resumed session is not replaying at its frontier holding the scope: isReplay %v, stepCount %d of %d, scopeSet %v, held %v",
					s2.isReplay, s2.stepCount, len(s2.history), s2.scopeSet, s2.heldScopes)
			}
			s2.SetScope(ctx, nil, "", "", 0, 0)
			if len(s2.heldScopes) != 0 || s2.scopeSet {
				t.Fatalf("A's clear left held %v, scopeSet %v", s2.heldScopes, s2.scopeSet)
			}

			// The consequence: B's SetScope takes the object now.
			sb := sess(b, nil)
			sb.SetScope(ctx, nil, "order", inst, 0, 0)
			if sb.suspendErr != nil || !sb.scopeSet || len(sb.history) != 1 || sb.history[0].Err != "" {
				t.Fatalf("workflow B's SetScope(order, %s) suspended (%v) after A cleared it on its first call after a resume: A still holds %s, so B waits until "+
					"A's run ends or the 24h TTL expires (cleat#4704)", inst, sb.suspendErr, key)
			}
		})
	}
}
