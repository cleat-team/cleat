package engine

import (
	"context"
	"encoding/json"
	"testing"
)

// cleat#4136: an in-workflow send's key is written in the SAME transaction as the delivery, so on a sharded store it must land on the target's shard
// and nowhere else. A key on the sender's shard would sit beside no signal: a replay would find it absent on the target's shard, or find it on the
// wrong one and absorb a delivery that never happened.
//
// Two real PostgreSQL databases (newRealShards), read directly: the question is where the row IS, which no store method answers.
func TestAShardedInWorkflowSendKeyLandsOnTheTargetsShardWithItsSignal(t *testing.T) {
	rs := newRealShards(t, []string{"a", "b"})
	ctx := context.Background()

	const defName = "sharded-send-def"
	if err := rs.store.DeployWorkflowDef(ctx, &WorkflowDef{
		Name: defName, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("deploy: %v", err)
	}

	count := func(t *testing.T, shard int, query string, args ...any) int {
		t.Helper()
		var n int
		if err := rs.dbs[shard].QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatalf("%s on shard %q: %v", query, rs.names[shard], err)
		}
		return n
	}

	for owner := range rs.names {
		other := 1 - owner
		target := rs.idOnShard(t, owner, "send-target")
		if _, _, err := rs.store.StartNewRun(ctx, target, defName, 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
			t.Fatalf("StartNewRun on shard %q: %v", rs.names[owner], err)
		}
		// The sender is on the OTHER shard, so a key written where the sender lives is the wrong place.
		sender := rs.idOnShard(t, other, "send-sender")
		const step = 2
		hash := signalIdempotencyHash(signalSendKey(sender, step, target, "approve"))

		send := func() int64 {
			s := newSender(t, rs.store, sender, step)
			return s.SignalWorkflow(ctx, nil, target, "approve", `{}`)
		}
		if got := send(); got != 0 {
			t.Fatalf("PRECONDITION FAILED: the send to a target on shard %q answered %d, want 0", rs.names[owner], got)
		}

		const keys = `SELECT COUNT(*) FROM idempotency_keys WHERE key_hash = $1`
		if n := count(t, owner, keys, hash); n != 1 {
			t.Errorf("the key is on the target's shard %q %d time(s), want 1", rs.names[owner], n)
		}
		if n := count(t, other, keys, hash); n != 0 {
			t.Errorf("the key is on shard %q, which holds neither the target nor its signal: %d row(s), want 0", rs.names[other], n)
		}
		const signals = `SELECT COUNT(*) FROM workflow_signals WHERE workflow_id = $1`
		if n := count(t, owner, signals, target); n != 1 {
			t.Errorf("the target's shard %q holds %d signal row(s), want 1", rs.names[owner], n)
		}

		// A replay of the same step is absorbed on that shard: still one signal.
		if got := send(); got != 0 {
			t.Fatalf("the replayed send answered %d, want 0", got)
		}
		if n := count(t, owner, signals, target); n != 1 {
			t.Errorf("after a replay the target's shard holds %d signal row(s), want 1: the key did not absorb it", n)
		}
		if n := count(t, owner, keys, hash); n != 1 {
			t.Errorf("after a replay the key is on the target's shard %d time(s), want 1", n)
		}
	}
}
