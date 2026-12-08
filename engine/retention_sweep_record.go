package engine

import (
	"context"
	"time"
)

const (
	RetentionArmEvents       = "events"
	RetentionArmCompleted    = "completed"
	RetentionArmDeadLettered = "dead_lettered"
)

// RetentionSweepRecord identifies an arm and its cutoff. READ: store_retention_sweep.go
// commits it independently; the worker writes it before deletion. It is not tamper-evident.
type RetentionSweepRecord struct {
	Arm     string
	Cutoff  time.Time
	SweptAt time.Time
}

// RetentionSweepCounts holds best-effort counts. READ: the separate UPDATE in
// store_retention_sweep.go matches SweptAt so a superseded sweep cannot attach its counts.
type RetentionSweepCounts struct {
	Arm     string
	SweptAt time.Time
	Deleted int64
	Cleared *int64
}

// RetentionSweepRecorder is optional, like ChangeFeedSweeper. READ: ShardedStore
// deliberately does not implement it: one shard's cutoff cannot represent all shards.
type RetentionSweepRecorder interface {
	RecordRetentionSweep(context.Context, RetentionSweepRecord) error
	RecordRetentionSweepCounts(context.Context, RetentionSweepCounts) error
}

func retentionSweepTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }
