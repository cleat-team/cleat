package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/lib/pq"
)

func capturedShardLogger() (*slog.Logger, *bytes.Buffer) {
	buf := new(bytes.Buffer)
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

func shardLogRecords(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode log %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

func shardRecordsAt(records []map[string]any, level string) []map[string]any {
	var out []map[string]any
	for _, rec := range records {
		if rec["level"] == level {
			out = append(out, rec)
		}
	}
	return out
}

func assertShardLogStrings(t *testing.T, rec map[string]any, key string, want []string) {
	t.Helper()
	got, err := json.Marshal(rec[key])
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, expected) {
		t.Errorf("%s = %s, want %s", key, got, expected)
	}
}

func shardFeedDB(t *testing.T, suite string, on bool) (*sql.DB, string) {
	t.Helper()
	db := testutil.SuiteTestDB(t, suite)
	var schema string
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE c.relname='change_feed_meta' AND c.relkind='r'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	fn := "disable"
	if on {
		fn = "enable"
	}
	if _, err := db.Exec(`SELECT admin.change_feed_`+fn+`($1)`, schema); err != nil {
		t.Fatal(err)
	}
	// READ (newFeedPG): ignore cleanup errors for the deliberately closed-pool fixture.
	t.Cleanup(func() { _, _ = db.Exec(`SELECT admin.change_feed_disable($1)`, schema) })
	return db, schema
}

func TestAChangeFeedSwitchedOnInAShardsDatabaseIsReportedByName(t *testing.T) {
	off, offSchema := shardFeedDB(t, "cfshard_aoff", false)
	on, onSchema := shardFeedDB(t, "cfshard_aon", true)
	logger, buf := capturedShardLogger()
	// MEASURED by M3a: the off shard must come first to detect reading only the first target.
	reportChangeFeedOnShards(context.Background(), logger, "worker", []shardMigrationTarget{
		{name: "alpha", db: off, schema: offSchema}, {name: "beta", db: on, schema: onSchema},
	})
	records := shardLogRecords(t, buf)
	if len(records) != 1 || records[0]["level"] != "ERROR" {
		t.Fatalf("want one ERROR, got %s", buf.String())
	}
	rec := records[0]
	assertShardLogStrings(t, rec, "shards", []string{"beta"})
	assertShardLogStrings(t, rec, "schemas", []string{onSchema})
	stmt := "SELECT admin.change_feed_disable(" + pq.QuoteLiteral(onSchema) + ")"
	assertShardLogStrings(t, rec, "disable", []string{stmt})
	msg, _ := rec["msg"].(string)
	for _, text := range []string{"beta", stmt, "does not read or sweep", "docs/operations/change-feed.md"} {
		if !strings.Contains(msg, text) {
			t.Errorf("message %q lacks %q", msg, text)
		}
	}
	if strings.Contains(msg, "alpha") {
		t.Errorf("message names the off shard: %s", msg)
	}
}

func TestAShardedWorkerReportsNothingWhenEveryShardsFeedIsOff(t *testing.T) {
	a, as := shardFeedDB(t, "cfshard_b1", false)
	b, bs := shardFeedDB(t, "cfshard_b2", false)
	logger, buf := capturedShardLogger()
	reportChangeFeedOnShards(context.Background(), logger, "worker", []shardMigrationTarget{
		{name: "alpha", db: a, schema: as}, {name: "beta", db: b, schema: bs},
	})
	if len(shardLogRecords(t, buf)) != 0 {
		t.Fatalf("all feeds off: want no log, got %s", buf.String())
	}
}

func TestTwoShardsWithTheFeedOnAreReportedInOneErrorWithAStatementEach(t *testing.T) {
	a, as := shardFeedDB(t, "cfshard_f1", true)
	b, bs := shardFeedDB(t, "cfshard_f2", true)
	if as != "public" || bs != "public" {
		t.Fatalf("precondition: both schemas must be public, got %q %q", as, bs)
	}
	logger, buf := capturedShardLogger()
	reportChangeFeedOnShards(context.Background(), logger, "worker", []shardMigrationTarget{
		{name: "alpha", db: a, schema: as}, {name: "beta", db: b, schema: bs},
	})
	records := shardLogRecords(t, buf)
	if len(records) != 1 || records[0]["level"] != "ERROR" {
		t.Fatalf("want one ERROR for both shards, got %s", buf.String())
	}
	rec := records[0]
	assertShardLogStrings(t, rec, "shards", []string{"alpha", "beta"})
	assertShardLogStrings(t, rec, "schemas", []string{"public", "public"})
	stmt := "SELECT admin.change_feed_disable('public')"
	assertShardLogStrings(t, rec, "disable", []string{stmt, stmt})
	msg, _ := rec["msg"].(string)
	if !strings.Contains(msg, "alpha") || !strings.Contains(msg, "beta") || strings.Count(msg, stmt) != 2 {
		t.Errorf("message lacks both shards and statements: %s", msg)
	}
}
