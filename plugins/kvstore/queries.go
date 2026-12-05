package kvstore

import (
	"fmt"

	"github.com/cleat-team/cleat/plugin"
)

// upsertKV creates or overwrites a key's row with per-dialect atomicity.
//
// MSSQL's MERGE needs WITH (HOLDLOCK): without it, two concurrent MERGE
// statements against the SAME not-yet-existing key can both evaluate "WHEN
// NOT MATCHED" true under READ COMMITTED (neither sees the other's
// uncommitted insert) and both attempt the INSERT branch, which collides on
// kv_store's primary key -- the caller (handlePut) has no retry loop around
// this statement, so a losing racer surfaces that as a raw 500 rather than
// self-healing. This is a documented SQL Server MERGE hazard, not a
// cleat-specific one; see TestConcurrentMergesToABrandNewKeyRaceWithoutHoldlock
// for the measurement, and eventstore/queries.go's upsertStreamHead, which
// has the identical shape and was the first of the two fixed (cleat#2268).
// HOLDLOCK takes a serializable-range lock that forces the second session to
// block instead of racing.
//
// cleat#2890 (this fix): filed as a "latent instance of the same hazard"
// during cleat#2268's review, unconfirmed until falsified here -- a
// generic HTTP-level concurrency test (TestConcurrentPutsToABrandNewKeyDoNotRace,
// same package) did NOT reproduce it even at n=60 over 15 rounds, because
// the per-request round trips ahead of the MERGE (BEGIN TRAN,
// sp_set_session_context) stagger concurrent callers enough to usually miss
// the sub-millisecond race window. A tighter, lower-overhead probe did: see
// the test referenced above for both the standalone pre-commit measurement
// (80 of 1200 raw attempts) and the in-tree regression test.
var upsertKV = plugin.Query{
	Default: `INSERT INTO kv_store (tenant_id, key, value)
VALUES ($1, $2, $3)
ON CONFLICT (tenant_id, key) DO UPDATE
SET value = EXCLUDED.value,
    version = kv_store.version + 1,
    updated_at = now()
RETURNING version`,
	MySQL: `INSERT INTO kv_store (tenant_id, ` + "`key`" + `, value)
VALUES ($1, $2, $3)
ON DUPLICATE KEY UPDATE
value = VALUES(value),
version = version + 1,
updated_at = NOW()`,
	MSSQL: `MERGE kv_store WITH (HOLDLOCK) AS target
USING (VALUES ($1, $2, $3)) AS source (tenant_id, [key], value)
ON target.tenant_id = source.tenant_id AND target.[key] = source.[key]
WHEN MATCHED THEN UPDATE SET
    value = source.value,
    version = target.version + 1,
    updated_at = SYSUTCDATETIME()
WHEN NOT MATCHED THEN INSERT (tenant_id, [key], value)
VALUES (source.tenant_id, source.[key], source.value)
OUTPUT INSERTED.version;`,
}

// The three token/write dedup statements. They are plain constants, not a
// plugin.Query, because their text is identical on all three dialects: none
// carries a construct the dialects spell differently (no LIMIT, ON CONFLICT,
// RETURNING, OUTPUT or interval literal). The adapter rebinds $N for MySQL and
// SQL Server, and placeholder numbers run in TEXT ORDER ($1, $2, $3 read left
// to right), because the MySQL rebind maps them to positional ? in the order
// they appear. A numbering that disagreed with that order would bind correctly
// on PostgreSQL and SQL Server and silently swap the arguments on MySQL.
//
// The sweep below is a plugin.Query precisely BECAUSE it carries an interval
// literal, which the dialects spell differently.
const (
	// insertDedupTokenSQL is FIRST statement of a guarded write. `result` is
	// left NULL until the write has an answer; a committed token with a NULL
	// result cannot happen by construction (the token update and the write
	// share one transaction) and replayStoredResult treats it as an error
	// rather than returning a zero answer.
	insertDedupTokenSQL = `INSERT INTO kv_dedup (tenant_id, token) VALUES ($1, $2)` //nolint:gosec // G101: a statement naming a column, not a credential.

	// updateDedupResultSQL stores the whole response struct, not just a
	// version: a replay must answer created/found/conflict as the first call
	// did, and a stored version alone would make a replay of a create answer
	// created:false.
	updateDedupResultSQL = `UPDATE kv_dedup SET result = $1 WHERE tenant_id = $2 AND token = $3`

	// selectDedupResultSQL reads one tenant's token. The tenant predicate is
	// load-bearing on MySQL, where it is the only scoping layer, and a second
	// layer on PostgreSQL and SQL Server.
	selectDedupResultSQL = `SELECT result FROM kv_dedup WHERE tenant_id = $1 AND token = $2`
)

// deleteExpiredDedupTokensSQL is the sweep (background.go).
//
// THE CUTOFF IS A SQL-SIDE INTERVAL, not a bound Go time, and it is per
// dialect. A bound time.Time reaches MySQL as a UTC wall-clock literal, and
// MySQL interprets a TIMESTAMP/DATETIME literal in the SESSION's time zone
// before comparing -- so a Go-bound cutoff shifts the effective age threshold
// by the session offset and can delete a token hours before its retention.
// engine/store_intent.go:592-640 documents that bias and notes nothing in the
// tree pins the MySQL session time_zone. Evaluating NOW() (or the dialect's
// UTC equivalent) in the same session as the column makes the comparison
// session-consistent by construction, which is also the shape
// plugins/eventstore/queries.go:132-134 uses for its retention. The bias is
// READ from engine/store_intent.go; the fix is MEASURED by
// TestTheSweepKeepsTokensByAgeOnEveryDialect -- on PostgreSQL locally, and on
// MySQL and SQL Server in the multi-db CI job, where that test's dialect arms
// run rather than skip.
//
// The retention is built from dedupRetentionDays (background.go), so the SQL
// literal and the Go constant cannot drift.
var deleteExpiredDedupTokensSQL = plugin.Query{
	Default: fmt.Sprintf(`DELETE FROM kv_dedup WHERE created_at < now() - interval '%d days'`, dedupRetentionDays),
	MySQL:   fmt.Sprintf(`DELETE FROM kv_dedup WHERE created_at < NOW(6) - INTERVAL %d DAY`, dedupRetentionDays),
	MSSQL:   fmt.Sprintf(`DELETE FROM kv_dedup WHERE created_at < DATEADD(day, -%d, SYSUTCDATETIME())`, dedupRetentionDays),
}

var updateKVReturning = plugin.Query{
	Default: `UPDATE kv_store
SET value = $1, version = version + 1, updated_at = now()
WHERE tenant_id = $2 AND key = $3 AND version = $4
RETURNING version`,
	MySQL: `UPDATE kv_store
SET value = $1, version = version + 1, updated_at = NOW()
WHERE tenant_id = $2 AND ` + "`key`" + ` = $3 AND version = $4`,
	MSSQL: `UPDATE kv_store
SET value = $1, version = version + 1, updated_at = SYSUTCDATETIME()
OUTPUT INSERTED.version
WHERE tenant_id = $2 AND [key] = $3 AND version = $4`,
}
