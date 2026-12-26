//go:build cgo

package runner

import (
	"context"
	"errors"
	"sync"

	"github.com/cleat-team/cleat/engine"
)

// SignalStore is a recording fake of the engine's signal store, for the two polls that read it (`poll_signal` and `poll_cancellation`). A delivery
// is seeded by the runner before the run; a poll is a read and is logged as the `signal_store` boundary's `poll`, and a consume would be a write
// (`consume`), which no K3 call makes: `signal_store.consume: []` is what a peek that does not drain looks like.
type SignalStore struct {
	mu         sync.Mutex
	deliveries map[string][]engine.SignalDelivery
	nextID     int64
	cancelled  bool
	reason     string
	// FailAll makes every delivery fail with deliveryErr. It is selected by `host.stores: ["signal-failing"]`, because a `host.stores` entry is a
	// bare name and no case file could key a per-name failure map.
	FailAll bool
	Log     *AccessLog
}

// DeliveryErr is the error FailAll returns. It is deliberately NOT engine.ErrWorkflowNotFound: the not-found classification is a different
// property, and a generic error is the `delivery_failed` (code 3) shape cleat#4102 is about.
var DeliveryErr = errors.New("conformance runner: signal delivery fails by design")

// NewSignalStore creates an empty store.
func NewSignalStore() *SignalStore {
	return &SignalStore{deliveries: make(map[string][]engine.SignalDelivery)}
}

func (s *SignalStore) note(op, key string) {
	if s.Log != nil {
		s.Log.Record("signal_store", op, key)
	}
}

// Deliver queues a delivery the runner made before the run. It is not logged as a guest write.
func (s *SignalStore) Deliver(name, payload string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	s.deliveries[name] = append(s.deliveries[name], engine.SignalDelivery{ID: s.nextID, Payload: payload})
}

// SeedCancel marks the workflow cancelled with a reason.
func (s *SignalStore) SeedCancel(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelled, s.reason = true, reason
}

// DeliverSignal implements engine.SignalStore.
func (s *SignalStore) DeliverSignal(_ context.Context, _, name, payload string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("deliver", name)
	if s.FailAll {
		// The access is recorded BEFORE the failure, so a case asserts the delivery was attempted even though it failed.
		return DeliveryErr
	}
	s.nextID++
	s.deliveries[name] = append(s.deliveries[name], engine.SignalDelivery{ID: s.nextID, Payload: payload})
	return nil
}

// PollSignal implements engine.SignalStore: the oldest delivery with this name, not consumed.
func (s *SignalStore) PollSignal(_ context.Context, _, name string) (engine.SignalDelivery, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("poll", name)
	if q := s.deliveries[name]; len(q) != 0 {
		return q[0], true, nil
	}
	return engine.SignalDelivery{}, false, nil
}

// ConsumeSignal implements engine.SignalStore.
func (s *SignalStore) ConsumeSignal(_ context.Context, _ string, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("consume", "")
	for name, q := range s.deliveries {
		for i, d := range q {
			if d.ID == id {
				s.deliveries[name] = append(q[:i:i], q[i+1:]...)
				return nil
			}
		}
	}
	return nil
}

// PollCancellation implements engine.SignalStore.
func (s *SignalStore) PollCancellation(context.Context, string) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("poll_cancellation", "")
	return s.cancelled, s.reason, nil
}

var _ engine.SignalStore = (*SignalStore)(nil)

// UpdateStore is a recording fake of the engine's update store, which a `durable-poll-update` step needs for its slot: the call refuses in a defer
// segment only when an update store is configured (engine/updater.go:126), so a case crediting that slot selects it with `host.stores: ["update"]`.
// Every read is logged as the `update` boundary's `pending`, every write as `complete`, `resolve` or `reject`.
type UpdateStore struct {
	mu       sync.Mutex
	requests []engine.UpdateRequestInfo
	Log      *AccessLog
}

// NewUpdateStore creates an empty store.
func NewUpdateStore() *UpdateStore { return &UpdateStore{} }

func (s *UpdateStore) note(op, key string) {
	if s.Log != nil {
		s.Log.Record("update", op, key)
	}
}

// Enqueue queues a pending request the runner made before the run.
func (s *UpdateStore) Enqueue(requestID, name, payload string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, engine.UpdateRequestInfo{RequestID: requestID, UpdateName: name, Payload: payload, Status: "pending"})
}

// GetPendingUpdateRequests implements engine.UpdateStore.
func (s *UpdateStore) GetPendingUpdateRequests(_ context.Context, workflowID string) ([]engine.UpdateRequestInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("pending", workflowID)
	out := make([]engine.UpdateRequestInfo, len(s.requests))
	for i, r := range s.requests {
		r.WorkflowID = workflowID
		out[i] = r
	}
	return out, nil
}

// CompleteUpdateRequest implements engine.UpdateStore.
func (s *UpdateStore) CompleteUpdateRequest(_ context.Context, _, requestID, _, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("complete", requestID)
	return nil
}

// ResolvePromise implements engine.UpdateStore.
func (s *UpdateStore) ResolvePromise(_ context.Context, promiseID, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("resolve", promiseID)
	return nil
}

// RejectPromise implements engine.UpdateStore.
func (s *UpdateStore) RejectPromise(_ context.Context, promiseID, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("reject", promiseID)
	return nil
}

var _ engine.UpdateStore = (*UpdateStore)(nil)
