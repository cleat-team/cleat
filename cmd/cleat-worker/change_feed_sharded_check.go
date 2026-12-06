package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const changeFeedShardReadTimeout = 5 * time.Second

// READ (main.go): this runs after migrate-or-verify, with no targets on an unsharded worker.
// READ (engine/sharded_store.go): ShardedStore has neither feed interface.
// MEASURED by TestAChangeFeedSwitchedOnInAShardsDatabaseIsReportedByName: report, then return.
// UNMEASURED: an enable after startup needs a restart to be reported; verify on a running worker.
func reportChangeFeedOnShards(ctx context.Context, logger *slog.Logger, workerID string, targets []shardMigrationTarget) {
	if logger == nil || len(targets) == 0 {
		return // an unsharded worker: main passes a nil slice
	}
	// MEASURED by TestTwoShardsWithTheFeedOnAreReportedInOneErrorWithAStatementEach:
	// keep one disable statement per database even when their schemas have the same name.
	var names, schemas, stmts []string
	for _, t := range targets {
		schema := shardSchema(t)
		enabled, err := changeFeedEnabledIn(ctx, t.db, schema)
		if err != nil {
			logger.WarnContext(ctx, "could not read the change feed's switch in a shard's database, so whether the feed is switched on there is unknown; this worker neither reads nor sweeps the feed and starts anyway",
				"worker_id", workerID, "shard", t.name, "schema", schema, "error", err)
			continue
		}
		if !enabled {
			continue
		}
		names = append(names, t.name)
		schemas = append(schemas, schema)
		stmts = append(stmts, "SELECT admin.change_feed_disable("+pq.QuoteLiteral(schema)+")")
	}
	if len(names) == 0 {
		return
	}
	logger.ErrorContext(ctx,
		"the change feed is switched on in the database of "+shardsPhrase(names)+
			"; a sharded worker does not read or sweep it; switch it off on the database of each shard named here, one statement per database: "+
			strings.Join(stmts, "; ")+"; see docs/operations/change-feed.md",
		"worker_id", workerID, "shards", names, "schemas", schemas, "disable", stmts)
}

// READ (engine.ShardConfig): an empty schema means public.
func shardSchema(t shardMigrationTarget) string {
	if t.schema == "" {
		return "public"
	}
	return t.schema
}

func shardsPhrase(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = strconv.Quote(n)
	}
	if len(q) == 1 {
		return "shard " + q[0]
	}
	return "shards " + strings.Join(q, ", ")
}

// MEASURED by TestTheShardCheckReadsTheSchemaTheShardIsConfiguredWith:
// qualify the table independently of the pool's search_path.
func changeFeedEnabledIn(ctx context.Context, db *sql.DB, schema string) (bool, error) {
	if db == nil {
		return false, errors.New("no connection pool for this shard")
	}
	ctx, cancel := context.WithTimeout(ctx, changeFeedShardReadTimeout)
	defer cancel()
	var enabled bool
	err := db.QueryRowContext(ctx, `SELECT enabled FROM `+pq.QuoteIdentifier(schema)+`.change_feed_meta`).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errors.New("change_feed_meta holds no row, so the switch is unknown rather than off")
	}
	return enabled, err
}
