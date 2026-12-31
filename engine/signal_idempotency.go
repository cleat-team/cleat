package engine

import (
	"context"
	"crypto/sha256"
	"strconv"
)

// SignalIdempotencyStore absorbs a duplicate signal identified by a
// client-supplied token.
//
// A separate interface asserted at run time, rather than a fifth parameter on
// WorkflowStore.DeliverSignal, because that signature has fifty call sites in
// tests and the churn would bury the change. ChildWorkflowStore is the existing
// precedent for this shape.
//
// The cost of an optional interface is that a store which forgets to implement
// it silently loses idempotency, so
// TestEveryRealStoreCanAbsorbADuplicateSignal asserts all three do.
//
// cleat#1121.
type SignalIdempotencyStore interface {
	// DeliverSignalIdempotent delivers a signal unless idempotencyKey has
	// already delivered one, reporting which happened.
	//
	// The key and the delivery are written in ONE transaction. A key recorded
	// outside it would let a crash between the two leave a token claiming a
	// delivery that never happened, which is worse than no key at all: the
	// retry it exists to permit would then be refused.
	//
	// An empty key is the ABSENCE of a token, not a token equal to "". It
	// delivers unconditionally and records nothing, so two callers who both
	// send no header cannot collide.
	DeliverSignalIdempotent(ctx context.Context, workflowID, signalName, payload, idempotencyKey string) (alreadyDelivered bool, err error)
}

// signalIdempotencyHash is the idempotency_keys.key_hash for a signal.
//
// THE OPERATION IS FOLDED INTO THE HASH, and the asymmetry below is deliberate.
//
// idempotency_keys is shared with the start path, and its identity is
// (key_hash, tenant_id). One client request id legitimately produces a start
// AND a signal -- Cadence's dedup table registers exactly that pair under one
// request id, deliberately, because one logical request drives several
// persisted operations. So the two must COEXIST rather than collide, which
// means the operation belongs in the identity.
//
// It is folded into the hash rather than added as a column because a column
// means ALTER TABLE plus a backfill plus a primary-key change on three
// dialects, and because folding makes a collision impossible rather than
// merely refused.
//
// Start keeps sha256(key) with no prefix, and cannot be changed to match: the
// table stores the hash and not the key, so existing rows cannot be rehashed
// and every in-flight key would break on deploy. The encoding is therefore
// asymmetric by necessity, and a third operation must prefix like this one.
//
// Contrast def_name (#1047) and input_digest (#1170), which are columns
// compared on a hit and REFUSE when they differ. That is right for both: a key
// naming a different definition, or carrying a different payload, is a client
// mistake worth reporting. An operation type is not a mistake.
func signalIdempotencyHash(idempotencyKey string) []byte {
	sum := sha256.Sum256([]byte("signal\x00" + idempotencyKey))
	return sum[:]
}

// signalSendKey is the idempotency key of one in-workflow signal send: the send at guestStep of the run senderRunID, to targetRunID, of signalName
// (cleat#4136). It is what lets the replay of a send whose delivery committed and whose event did not be absorbed by the store (SignalIdempotencyStore)
// and not delivered twice.
//
// NAMESPACE. The prefix "wfsend\x00" is what keeps it apart from the only other keyed caller, the HTTP signal endpoint, whose key is the raw
// Idempotency-Key header (cmd/cleat-worker/server.go): a header value cannot carry a NUL, so no client can name this key. The store hashes
// "signal\x00" + key (signalIdempotencyHash), so the two also stay apart from a start's key.
//
// guestStep is the GUEST step (execSession.guestStepAt), the engine's one rule for an identity derived from a step: an operator's audit rows do not
// count, so a send that was in flight when the operator ended the run carries the same key when the run re-replays.
//
// THE TARGET AND THE NAME ARE IN THE KEY, which the (run, step) pair alone would not need. A crash-window replay under a changed definition could send
// to a DIFFERENT target at that step, and a key that did not say so would absorb it: a signal lost without a trace. The target's length precedes it so
// the key is injective even for a target that holds a NUL.
//
// LIFETIME. The row lives for the store's idempotency TTL and is deleted with the run it is recorded against (the target, or the chain's end it
// was forwarded to), so a replay after either delivers again.
func signalSendKey(senderRunID string, guestStep int, targetRunID, signalName string) string {
	return "wfsend\x00" + senderRunID + "\x00" + strconv.Itoa(guestStep) + "\x00" + strconv.Itoa(len(targetRunID)) + ":" + targetRunID + signalName
}
