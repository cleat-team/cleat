package engine

// cleat#4553 (SQL Server, producers, part two). Two guards about the outbox's writers.
//
// TestNoCodeInsertsIntoTheChangeFeedOutboxOutsideTheTrigger is pure Go and needs no database, so it never skips. cleat#4789 rewrote four OUTPUT statements to OUTPUT ... INTO and inserted no
// outbox row explicitly; this keeps it that way: any non-test Go source that INSERTs INTO, UPDATEs or MERGEs workflow_changes (with any schema qualifier, bracketed, `%I.`-formatted or built up)
// fails the test, because a second writer beside the trigger is a double write. Retention DELETEs are not writers and are not matched. Comment lines are dropped first, joined continuations
// are handled by `\s+` matching a newline. The known-positive runs the same scanner over a test helper that does insert into the table, so a scanner that cannot see an insert fails here.
//
// TestMSSQLAWriteUnderTheTriggerReportsExactlyItsOwnRowCount measures what mssql_output_into_test.go left UNMEASURED: the caller's rows-affected under a trigger that writes other rows.
// The feed is ON so the trigger runs its whole path. A raw UPDATE, INSERT and DELETE each report exactly 1, a batch's @@ROWCOUNT reads 1, and PublishQueryState still tells a changed state
// (nil), an identical one (nil) and a stale generation (ErrFenceLost) apart.
//
// Mutants (working tree only): remove `SET NOCOUNT ON` from 031 -> the rows-affected test is expected to red with RowsAffected > 1 if go-mssqldb sums a trigger's counts; if it stays green
// that is a finding ("the driver does not report a trigger's counts"). Add a plain `INSERT INTO workflow_changes` to a non-test Go file -> the guard reds.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// DELETE is not here: a retention sweeper legitimately deletes feed rows (engine/store_change_feed_sweep.go); the rule is about who PRODUCES a row.
// Published so a reader can disagree with it. T-SQL makes INTO optional on INSERT and MERGE, and a write can go through an alias: `UPDATE w SET ... FROM dbo.workflow_changes w` names the table
// only after FROM, so the second alternative reads a DML verb, anything up to the next statement terminator, and the table. It over-matches on purpose (a SELECT ... FROM is not a verb here, an UPDATE
// whose FROM names the table is).
var outboxWriterRe = regexp.MustCompile(`(?is)\b(?:INSERT(?:\s+INTO)?|MERGE(?:\s+INTO)?|UPDATE)\s+(?:[\w%"+\[\]]+\.)?\[?workflow_changes\b` +
	`|\bUPDATE\s+\w+\s+SET\b[^;]*?\bFROM\s+(?:[\w%"+\[\]]+\.)?\[?workflow_changes\b`)

func outboxWriters(src string) []string {
	var kept []string
	for _, line := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		kept = append(kept, line)
	}
	return outboxWriterRe.FindAllString(strings.Join(kept, "\n"), -1)
}

func TestNoCodeInsertsIntoTheChangeFeedOutboxOutsideTheTrigger(t *testing.T) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("not in a git checkout: %v", err)
	}
	root := strings.TrimSpace(string(out))
	files, err := exec.Command("git", "-C", root, "ls-files", "*.go").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	// Known-positive: the scanner sees mssqlFeedSeed's insert.
	seed, err := os.ReadFile(filepath.Join(root, "engine", "mssql_change_feed_harness_test.go"))
	if err != nil {
		t.Fatalf("read the known-positive: %v", err)
	}
	if len(outboxWriters(string(seed))) == 0 {
		t.Fatalf("the scanner finds no INSERT INTO workflow_changes in mssql_change_feed_harness_test.go, which has one: it cannot see a writer")
	}
	// Known-positives for the shapes the first pattern missed: INTO omitted, the alias form 031 itself uses, a bracketed schema.
	for _, shape := range []string{
		"INSERT dbo.workflow_changes (a) VALUES (1)",
		"UPDATE w SET kind = 'x'\n  FROM dbo.workflow_changes w",
		"INSERT INTO [dbo].[workflow_changes] (a) VALUES (1)",
		"MERGE workflow_changes AS t USING x",
	} {
		if len(outboxWriters(shape)) == 0 {
			t.Fatalf("the scanner does not see this writer shape: %q", shape)
		}
	}
	if len(outboxWriters("SELECT 1 FROM dbo.workflow_changes w WHERE w.run_id = 'x'")) != 0 {
		t.Fatalf("the scanner reports a plain SELECT as a writer")
	}
	scanned := 0
	for _, f := range strings.Fields(string(files)) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		scanned++
		if w := outboxWriters(string(b)); len(w) > 0 {
			t.Errorf("%s writes the change-feed outbox outside the trigger: %q", f, w)
		}
	}
	if scanned < 100 {
		t.Fatalf("PRECONDITION FAILED: scanned only %d non-test Go files", scanned)
	}
}

func TestMSSQLAWriteUnderTheTriggerReportsExactlyItsOwnRowCount(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "t10")
	A := rig.tenantA
	obs := rig.observe(A)
	store := rig.storeFor(A)
	ctx := context.Background()
	rig.deployDef(A, "feed-count")
	rig.startRun(A, "rc-run", "feed-count")
	rig.startRun(A, "rc-del", "feed-count")
	rig.enable()
	conn := rig.appConn(A)

	exact := func(what, stmt string, args ...any) {
		t.Helper()
		before := rig.countAll(obs, "workflow_changes")
		res, err := conn.ExecContext(ctx, stmt, args...)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			t.Errorf("%s reports RowsAffected %d (err %v), want exactly 1", what, n, err)
		}
		if after := rig.countAll(obs, "workflow_changes"); after != before+1 {
			t.Fatalf("PRECONDITION FAILED: %s added %d feed row(s), want 1: the trigger did not run its full path", what, after-before)
		}
	}
	exact("an UPDATE of a status", `UPDATE dbo.workflow_instances SET status = N'failed' WHERE id = @p1`, "rc-run")
	exact("an INSERT of a run", `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id) VALUES (@p1, N'feed-count', 1, @p2)`, "rc-ins", A)
	exact("a DELETE of a run", `DELETE FROM dbo.workflow_instances WHERE id = @p1`, "rc-del")

	var rc int
	if err := conn.QueryRowContext(ctx, `UPDATE dbo.workflow_instances SET status = N'done' WHERE id = @p1; SELECT @@ROWCOUNT`, "rc-ins").Scan(&rc); err != nil || rc != 1 {
		t.Errorf("@@ROWCOUNT after a qualifying UPDATE reads %d (err %v), want 1", rc, err)
	}

	rig.startRun(A, "rc-pub", "feed-count")
	wf := rig.claim(A, "rc-pub", "w-count")
	if err := store.PublishQueryState(ctx, "rc-pub", "w-count", wf.Generation, map[string]string{"a": "1"}); err != nil {
		t.Errorf("PublishQueryState of a changed state: %v", err)
	}
	if err := store.PublishQueryState(ctx, "rc-pub", "w-count", wf.Generation, map[string]string{"a": "1"}); err != nil {
		t.Errorf("PublishQueryState of an identical state: %v", err)
	}
	if err := store.PublishQueryState(ctx, "rc-pub", "w-count", wf.Generation+1, map[string]string{"a": "2"}); !errors.Is(err, ErrFenceLost) {
		t.Errorf("PublishQueryState at a stale generation returned %v, want ErrFenceLost", err)
	}
}
