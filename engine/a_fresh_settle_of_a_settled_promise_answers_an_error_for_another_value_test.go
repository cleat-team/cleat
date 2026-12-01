package engine

import (
	"context"
	"testing"
)

// settledOncePromiseStore is a promise store that keeps the first outcome, as every SQL store does since cleat#4662: a settle repeating it answers nil, any other settle
// answers ErrPromiseAlreadySettled.
type settledOncePromiseStore struct {
	mockPromiseStore
	status, value string
}

func (f *settledOncePromiseStore) settle(status, value string) error {
	if f.status == "" {
		f.status, f.value = status, value
		return nil
	}
	if f.status == status && f.value == value {
		return nil
	}
	return ErrPromiseAlreadySettled
}

func (f *settledOncePromiseStore) ResolvePromise(_ context.Context, _, v string) error {
	return f.settle("resolved", v)
}

func (f *settledOncePromiseStore) RejectPromise(_ context.Context, _, e string) error {
	return f.settle("rejected", e)
}

// TestAFreshSettleOfAnAlreadySettledPromiseAnswersZeroForTheSameOutcomeAndOneForAnother (cleat#4662): the guest-visible half of the change. A fresh resolve_promise or
// reject_promise on a promise that holds another outcome is told error code 1 and the event records the store's message; one repeating the stored outcome is told 0.
func TestAFreshSettleOfAnAlreadySettledPromiseAnswersZeroForTheSameOutcomeAndOneForAnother(t *testing.T) {
	calls := []struct {
		name  string
		first func(s *execSession) int64
		same  func(s *execSession) int64
		other func(s *execSession) int64
	}{
		{"resolve_promise",
			func(s *execSession) int64 { return s.ResolvePromise(context.Background(), nil, "p-1", `{"v":1}`) },
			func(s *execSession) int64 { return s.ResolvePromise(context.Background(), nil, "p-1", `{"v":1}`) },
			func(s *execSession) int64 { return s.ResolvePromise(context.Background(), nil, "p-1", `{"v":2}`) }},
		{"reject_promise",
			func(s *execSession) int64 { return s.RejectPromise(context.Background(), nil, "p-1", "boom") },
			func(s *execSession) int64 { return s.RejectPromise(context.Background(), nil, "p-1", "boom") },
			func(s *execSession) int64 { return s.RejectPromise(context.Background(), nil, "p-1", "other") }},
	}
	for _, tc := range calls {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			store := &settledOncePromiseStore{}
			newSession := func() *execSession {
				s := promiseSession(&mockPromiseStore{}, nil)
				s.engine = NewEngine(nil, nil, WithPromiseStore(store))
				return s
			}
			if res := tc.first(newSession()); res != 0 {
				t.Fatalf("PRECONDITION FAILED: the first settle answered %#x, want 0", res)
			}
			if res := tc.same(newSession()); res != 0 {
				t.Errorf("a settle repeating the stored outcome answered %#x, want 0", res)
			}
			s := newSession()
			if res := tc.other(s); byte(res) != 1 {
				t.Errorf("a settle with another outcome answered %#x, want error code 1", res)
			}
			if len(s.history) != 1 || s.history[0].Err != ErrPromiseAlreadySettled.Error() {
				t.Errorf("the recorded event is %+v, want one whose Err is %q", s.history, ErrPromiseAlreadySettled.Error())
			}
		})
	}
}
