package kvstore

// Task item 8(iii): an empty RunID means NO dedup (design row 7a). Two calls at
// one Step are two writes, no token is stored, and the write is COMMITTED --
// which is the assertion that catches a Commit moved inside `if dedup`.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func TestAnEmptyRunIDWritesWithoutDedup(t *testing.T) {
	// PostgreSQL only: this asserts the write is visible, which is not a
	// dialect-specific property. The token's absence is checked with the same
	// statement the other dialects use.
	p := newDialectTestPlugin(t, testutil.DialectPostgres)
	tid := uuid.New()
	wf := "wf-" + uuid.NewString()
	k := "no-dedup-" + uuid.NewString()
	t.Cleanup(func() {
		cleanupDialectKV(p, tid, []string{k})
		cleanupDedupTenant(t, p, tid)
	})

	ctx := dedupCtx(tid, wf, "", 1)

	first, err := p.put(ctx, PutInput{Key: k, Value: json.RawMessage(`{"n":1}`)})
	if err != nil {
		t.Fatalf("first put: %v", err)
	}
	if !first.Created || first.Version != 1 {
		t.Fatalf("first put = %+v, want created v1", first)
	}
	second, err := p.put(ctx, PutInput{Key: k, Value: json.RawMessage(`{"n":2}`)})
	if err != nil {
		t.Fatalf("second put: %v", err)
	}
	if !second.Written || second.Created || second.Version != 2 {
		t.Fatalf("second put = %+v, want a real second write at v2 (no dedup)", second)
	}

	// The write is VISIBLE, not merely returned: this is what a Commit inside
	// `if dedup` loses.
	got, err := p.get(callCtx(tid), GetInput{Key: k})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.Found || got.Version != 2 {
		t.Fatalf("get = %+v, want the committed v2", got)
	}

	var n int
	if err := plugin.ScanRow(p.db.QueryRow(plugin.ForTenant(context.Background(), tid),
		`SELECT count(*) FROM kv_dedup WHERE tenant_id = $1`, tid), &n); err != nil {
		t.Fatalf("counting dedup rows: %v", err)
	}
	if n != 0 {
		t.Fatalf("%d dedup row(s) were stored for a call with no RunID; want 0", n)
	}
}
