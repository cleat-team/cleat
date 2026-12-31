package engine

import (
	"context"
	"errors"
)

// ResetRun routes to the shard that HOLDS the run (shardHoldingRun), not the one its id hashes to: a successor is stored on its predecessor's
// shard (cleat#4500), and the new run lands there too. With more than one shard a lock or scope row lives on the shard its KEY hashes to, so the
// store is told (withResetMultiShard) and refuses a reset that would have to carry one.
func (s *ShardedStore) ResetRun(ctx context.Context, req ResetRunRequest) (ResetRunResult, error) {
	shard, err := s.shardHoldingRun(ctx, "reset", req.WorkflowID)
	if errors.Is(err, ErrWorkflowNotFound) {
		return ResetRunResult{}, adminNotFound(adminActionReset, req.WorkflowID)
	}
	if err != nil {
		return ResetRunResult{}, err
	}
	rr, ok := shard.Store.(RunResetter)
	if !ok {
		return ResetRunResult{}, ErrAdminOpNotImplemented
	}
	s.mu.RLock()
	multi := len(s.shards) > 1
	s.mu.RUnlock()
	if multi {
		ctx = withResetMultiShard(ctx)
	}
	return rr.ResetRun(ctx, req)
}
