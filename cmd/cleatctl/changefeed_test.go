package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4553, slice 3b. `cleatctl change-feed`.

func TestChangeFeedRetentionAcceptsGoDurationsAndDays(t *testing.T) {
	d7, err := parseRetention("7d")
	if err != nil {
		t.Fatal(err)
	}
	h168, err := parseRetention("168h")
	if err != nil {
		t.Fatal(err)
	}
	if d7 != h168 || d7 != 168*time.Hour {
		t.Errorf("7d = %v, 168h = %v, want both 168h", d7, h168)
	}
	for _, bad := range []string{"0", "0d", "-1h", "abc", "1.5d", "1d12h", "99999999d", "500ns", "", "d"} {
		if d, err := parseRetention(bad); err == nil {
			t.Errorf("parseRetention(%q) = %v, want an error", bad, d)
		}
	}
}

func TestChangeFeedRefusesABadRetentionBeforeAnySQL(t *testing.T) {
	for _, bad := range []string{"0", "-1h", "abc"} {
		var code int
		var recovered any
		_, stderr := withExitPanicOutput(t, func() {
			orig := osExit
			defer func() { osExit = orig }()
			osExit = func(c int) { code = c; panic("EXIT") }
			// withExitPanicOutput swallows every panic, a nil-pointer one included, so the value is read here.
			defer func() { recovered = recover(); panic("done") }()
			runChangeFeed(context.Background(), nil, dialectPostgres, []string{"set-retention", bad})
		})
		if recovered != "EXIT" || code != 1 {
			t.Errorf("%q: panic %v, exit code %d, want the stubbed exit 1 (a nil-pointer panic would mean SQL was reached: db is nil)", bad, recovered, code)
		}
		if !strings.Contains(stderr, "error:") {
			t.Errorf("%q: stderr %q does not say what was wrong", bad, stderr)
		}
	}
}

func TestChangeFeedResetEpochWithoutConfirmationDoesNothing(t *testing.T) {
	var out string
	withStdin(t, "no\n", func() {
		out = captureStdout(t, func() { runChangeFeed(context.Background(), nil, dialectPostgres, []string{"reset-epoch"}) })
	})
	if !strings.Contains(out, "cancelled") {
		t.Errorf("output %q does not say the command was cancelled", out)
	}
}

func TestPrintUsageListsTheChangeFeedGroup(t *testing.T) {
	out := captureStderr(t, printUsage)
	for _, want := range []string{"change-feed set-retention", "change-feed reset-epoch"} {
		if !strings.Contains(out, want) {
			t.Errorf("printUsage does not list %q", want)
		}
	}
}

func feedSchemaOf(t *testing.T, db *sql.DB) string {
	t.Helper()
	var schema string
	if err := db.QueryRow(`SELECT n.nspname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname = 'change_feed_meta' AND c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func TestChangeFeedSetRetentionStoresWhatItPrints(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "cf_retention")
	schema := feedSchemaOf(t, db)
	stored := func() string {
		var s string
		if err := db.QueryRow(`SELECT retention::text FROM change_feed_meta`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	var first string
	for _, v := range []string{"7d", "168h", "36h"} {
		out := captureStdout(t, func() {
			runChangeFeed(context.Background(), db, dialectPostgres, []string{"set-retention", v, "--schema=" + schema})
		})
		got := stored()
		if !strings.Contains(out, " is now "+got+" ") {
			t.Errorf("set-retention %s printed %q, stored %q: the printed value is not the stored one", v, out, got)
		}
		if v == "7d" {
			first = got
		}
		if v == "168h" && got != first {
			t.Errorf("168h stored %q, 7d stored %q, want the same", got, first)
		}
	}
}

func TestChangeFeedResetEpochChangesTheEpochAndNotTheSwitch(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "cf_reset")
	schema := feedSchemaOf(t, db)
	if _, err := db.Exec(`SELECT admin.change_feed_enable($1)`, schema); err != nil {
		t.Fatal(err)
	}
	epoch := func() (e string, on bool) {
		if err := db.QueryRow(`SELECT epoch::text, enabled FROM change_feed_meta`).Scan(&e, &on); err != nil {
			t.Fatal(err)
		}
		return
	}
	e0, on0 := epoch()
	if !on0 {
		t.Fatal("PRECONDITION: the feed is not enabled")
	}
	withStdin(t, "no\n", func() {
		captureStdout(t, func() {
			runChangeFeed(context.Background(), db, dialectPostgres, []string{"reset-epoch", "--schema=" + schema})
		})
	})
	if e, _ := epoch(); e != e0 {
		t.Error("an unconfirmed reset-epoch changed the epoch")
	}
	out := captureStdout(t, func() {
		runChangeFeed(context.Background(), db, dialectPostgres, []string{"reset-epoch", "--yes", "--schema=" + schema})
	})
	e1, on1 := epoch()
	if e1 == e0 || !on1 {
		t.Errorf("after reset-epoch --yes: epoch changed = %v, enabled = %v; want a new epoch and the switch still on", e1 != e0, on1)
	}
	if !strings.Contains(out, "enabled = true before, true after") || !strings.Contains(out, e1) {
		t.Errorf("output %q lacks the switch line or the new epoch", out)
	}
}
