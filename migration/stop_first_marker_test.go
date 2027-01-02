package migration

// cleat#3760: a migration marks itself stop-first with one line in its leading
// comment block. These tests read migrations through readMigrations, the
// function Run and Verify both use, over an in-memory tree; nothing here opens
// a database.

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cleat-team/cleat/migrations"
)

func readOne(t *testing.T, body string) (migration, error) {
	t.Helper()
	fsys := fstest.MapFS{"postgres/001_x.sql": &fstest.MapFile{Data: []byte(body)}}
	got, err := NewRunner(nil, DialectPostgres, "unused").WithFS(fsys).readMigrations()
	if err != nil {
		return migration{}, err
	}
	if len(got) != 1 {
		t.Fatalf("read %d migrations, want 1", len(got))
	}
	return got[0], nil
}

func TestAStopFirstDirectiveInTheLeadingBlockIsRead(t *testing.T) {
	m, err := readOne(t, "-- Migration 037: drop the old column.\n\n"+
		"-- cleat-stop-first:   the previous release reads widgets.old  \n"+
		"-- more prose\n\nALTER TABLE widgets DROP COLUMN old;\n")
	if err != nil {
		t.Fatal(err)
	}
	if !m.stopFirst || m.stopFirstReason != "the previous release reads widgets.old" {
		t.Fatalf("stopFirst=%v reason=%q", m.stopFirst, m.stopFirstReason)
	}
	// CRLF files read the same.
	m, err = readOne(t, "-- cleat-stop-first: why\r\nSELECT 1;\r\n")
	if err != nil || !m.stopFirst || m.stopFirstReason != "why" {
		t.Fatalf("crlf: %+v, %v", m, err)
	}
}

func TestAFileWithNoLeadingCommentHasNoMarker(t *testing.T) {
	m, err := readOne(t, "ALTER TABLE widgets ADD COLUMN c INT;\n")
	if err != nil || m.stopFirst {
		t.Fatalf("stopFirst=%v err=%v; an unmarked file must parse as additive", m.stopFirst, err)
	}
	m, err = readOne(t, "-- just a header\n\nALTER TABLE widgets ADD COLUMN c INT;\n")
	if err != nil || m.stopFirst {
		t.Fatalf("stopFirst=%v err=%v", m.stopFirst, err)
	}
}

func TestAMisplacedStopFirstDirectiveIsAnError(t *testing.T) {
	_, err := readOne(t, "-- header\nCREATE TABLE t (id INT);\n-- cleat-stop-first: too late\nSELECT 1;\n")
	if err == nil || !strings.Contains(err.Error(), "001_x.sql") || !strings.Contains(err.Error(), "leading comment block") {
		t.Fatalf("want an error naming the file and the leading comment block, got %v", err)
	}
}

func TestAnEmptyStopFirstReasonIsAnError(t *testing.T) {
	_, err := readOne(t, "-- cleat-stop-first:   \nSELECT 1;\n")
	if err == nil || !strings.Contains(err.Error(), "no reason") {
		t.Fatalf("want a no-reason error, got %v", err)
	}
}

func TestAStopFirstDirectiveTwiceIsAnError(t *testing.T) {
	_, err := readOne(t, "-- cleat-stop-first: a\n-- cleat-stop-first: b\nSELECT 1;\n")
	if err == nil || !strings.Contains(err.Error(), "second") {
		t.Fatalf("want a second-directive error, got %v", err)
	}
}

func TestAProseMentionIsNotADirective(t *testing.T) {
	for _, body := range []string{
		"-- see cleat-stop-first: x\nSELECT 1;\n",
		"  -- cleat-stop-first: x\nSELECT 1;\n",
		"-- header\nSELECT 1; -- cleat-stop-first: x\n",
		"SELECT 1;\n  -- cleat-stop-first: indented, after the block\n",
	} {
		m, err := readOne(t, body)
		if err != nil || m.stopFirst {
			t.Errorf("%q: stopFirst=%v err=%v; prose must not be a directive", body, m.stopFirst, err)
		}
	}
}

// TestTheShippedTreeParses reads the real embedded tree on every dialect: a
// parser stricter than the files would refuse every database at --migrate-only.
func TestTheShippedTreeParses(t *testing.T) {
	for _, d := range []Dialect{DialectPostgres, DialectMySQL, DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			got, err := NewRunner(nil, d, "unused").WithFS(migrations.FS).readMigrations()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) == 0 {
				t.Fatal("read no migrations: the test measured nothing")
			}
		})
	}
}
