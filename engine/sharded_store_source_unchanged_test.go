package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4545 on the sharded store. Four arms, each pinning one outcome of the pre-pass
// aggregate. Before this issue the mock did not implement defReplacementPreflight, so
// consulted == 0 and none of these could be reached; preflightFn is opt-in and a nil
// one answers "writable", which keeps every pre-existing test in sharded_store_test.go
// on exactly its old path.
func TestDeployWorkflowDef_SourceUnchangedArms(t *testing.T) {
	ctx := context.Background()
	// The incoming artifact must CARRY the digest it claims to share: the aggregate
	// no-op's Digest is sourceDigestOf(def.WASMBytes), so a plain byte stub would make
	// arm 1 fail on Digest == "" for a reason it does not assert.
	base := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	stamped, err := wasm.WriteMetadata(base, &wasm.Metadata{
		WorkflowName: "d", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1,
		SourceDigest: "digest-1",
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	def := &WorkflowDef{Name: "d", Version: 1, WASMBytes: stamped, ABIVersion: 1, MinVersion: 1}

	t.Run("every shard unchanged is a no-op that writes nothing", func(t *testing.T) {
		ss, mocks := makeShardedStore(t, 2)
		for _, m := range mocks {
			m.preflightFn = func(context.Context, *WorkflowDef) error {
				return &WorkflowDefUnchangedError{Name: "d", Version: 1, Digest: "digest-1"}
			}
		}

		err := ss.DeployWorkflowDef(ctx, def)
		if !errors.Is(err, ErrWorkflowDefUnchanged) {
			t.Fatalf("deploy with every shard unchanged returned %v, want ErrWorkflowDefUnchanged", err)
		}
		var unchanged *WorkflowDefUnchangedError
		if !errors.As(err, &unchanged) {
			t.Fatalf("the aggregate is not a *WorkflowDefUnchangedError: %T", err)
		}
		// The aggregate must carry the INCOMING artifact's digest, so an API body can
		// report it (a zero-value error would read as "no digest").
		if unchanged.Digest != "digest-1" {
			t.Errorf("the aggregate's Digest = %q, want digest-1", unchanged.Digest)
		}
		for i, m := range mocks {
			if n := m.CallCount("DeployWorkflowDef"); n != 0 {
				t.Errorf("shard %d was written %d time(s) on a no-op", i, n)
			}
		}
	})

	t.Run("a refusal on one shard outranks a no-op on another", func(t *testing.T) {
		ss, mocks := makeShardedStore(t, 2)
		mocks[0].preflightFn = func(context.Context, *WorkflowDef) error {
			return &WorkflowDefInUseError{Name: "d", Version: 1, OpenRuns: 1}
		}
		mocks[1].preflightFn = func(context.Context, *WorkflowDef) error {
			return &WorkflowDefUnchangedError{Name: "d", Version: 1, Digest: "digest-1"}
		}

		err := ss.DeployWorkflowDef(ctx, def)
		if !errors.Is(err, ErrWorkflowDefInUse) {
			t.Fatalf("deploy with one shard refusing returned %v, want ErrWorkflowDefInUse", err)
		}
		var inUse *WorkflowDefInUseError
		if !errors.As(err, &inUse) || inUse.OpenRuns != 1 {
			t.Fatalf("the refusal does not name the open run: %+v", err)
		}
		for i, m := range mocks {
			if n := m.CallCount("DeployWorkflowDef"); n != 0 {
				t.Errorf("shard %d was written %d time(s) despite the refusal", i, n)
			}
		}
	})

	t.Run("a mixed answer writes every shard and maps the sentinel to success", func(t *testing.T) {
		ss, mocks := makeShardedStore(t, 2)
		mocks[0].preflightFn = func(context.Context, *WorkflowDef) error {
			return &WorkflowDefUnchangedError{Name: "d", Version: 1, Digest: "digest-1"}
		}
		// The same shard's own write answers the sentinel too, as a real store does when
		// the pre-pass and the write agree.
		mocks[0].deployDefFn = func(context.Context, *WorkflowDef) error {
			return &WorkflowDefUnchangedError{Name: "d", Version: 1, Digest: "digest-1"}
		}
		mocks[1].preflightFn = nil // writable
		mocks[1].err = nil         // write succeeds

		if err := ss.DeployWorkflowDef(ctx, def); err != nil {
			t.Fatalf("a mixed unchanged/writable answer failed the deploy: %v", err)
		}
		for i, m := range mocks {
			if n := m.CallCount("DeployWorkflowDef"); n != 1 {
				t.Errorf("shard %d was written %d time(s), want 1 (the fan-out runs on a mixed answer)", i, n)
			}
		}
	})

	t.Run("a shard that cannot be asked prevents a no-op", func(t *testing.T) {
		// Two DISTINCT mocks: one answers the pre-pass, the other's wrapper hides the
		// method (embedding the WorkflowStore INTERFACE exposes only the interface's
		// methods), so consulted is 1 of 2.
		m1 := &mockShardStore{name: "shard-0"}
		m1.preflightFn = func(context.Context, *WorkflowDef) error {
			return &WorkflowDefUnchangedError{Name: "d", Version: 1, Digest: "digest-1"}
		}
		m2 := &mockShardStore{name: "shard-1"}
		plain := &plainShardStore{WorkflowStore: m2}
		ss := makeShardedStoreManual([]*Shard{
			{Config: ShardConfig{Name: "shard-0"}, Store: m1},
			{Config: ShardConfig{Name: "shard-1"}, Store: plain},
		})

		if err := ss.DeployWorkflowDef(ctx, def); err != nil {
			t.Fatalf("deploy with one shard that cannot be asked failed: %v", err)
		}
		// The point of `unchanged == consulted`: a naive `unchanged > 0` would have
		// returned the no-op and written NEITHER shard, including the one that never
		// agreed.
		if n := m1.CallCount("DeployWorkflowDef"); n != 1 {
			t.Errorf("the shard that answered unchanged was written %d time(s), want 1", n)
		}
		if n := m2.CallCount("DeployWorkflowDef"); n != 1 {
			t.Errorf("the shard that could not be asked was written %d time(s), want 1", n)
		}
	})
}

// plainShardStore hides every method it does not get from the WorkflowStore interface,
// which is how a shard that cannot answer the cleat#3497 pre-pass is modelled.
type plainShardStore struct {
	WorkflowStore
}

// lockWorkflowDefFanOut keeps the wrapper a defFanOutLocker. Embedding the WorkflowStore
// interface hides this as well as the preflight, and if this shard happened to be the
// designated one, lockDefFanOut would refuse ("cannot take the cross-shard deploy lock")
// and the arm would go red for a reason it does not assert.
func (p *plainShardStore) lockWorkflowDefFanOut(ctx context.Context, name string, version int, wait time.Duration) (func(), error) {
	return func() {}, nil
}
